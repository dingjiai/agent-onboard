package redact

import (
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

type hostPortInfo struct {
	hasPort       bool
	isIP          bool
	isLocalhost   bool
	hasDot        bool
	isSingleLabel bool
}

// isStrongPostDelimiterAuthority reports whether an authority parsed after '@'
// can be a real URL authority even when '/', '?', or '#' appeared earlier in
// the userinfo (e.g. slash/query/hash inside a proxy password).
func (h hostPortInfo) isStrongPostDelimiterAuthority() bool {
	return h.isIP || h.isLocalhost || h.hasDot || h.hasPort
}

func parseAuthorityHostPortFull(s string) (hostPortInfo, bool) {
	end, info, ok := parseAuthorityHostPortPrefix(s)
	if !ok || end != len(s) {
		return hostPortInfo{}, false
	}
	return info, true
}

func parseAuthorityHostPortPrefix(s string) (int, hostPortInfo, bool) {
	if s == "" {
		return 0, hostPortInfo{}, false
	}
	var info hostPortInfo
	i := 0
	if s[0] == '[' {
		closeIdx := strings.IndexByte(s, ']')
		if closeIdx <= 1 {
			return 0, hostPortInfo{}, false
		}
		rawIPv6 := s[1:closeIdx]
		// Allow optional RFC 6874 / zone suffix (%25eth0 or %eth0) while validating the IPv6 literal.
		ipPart := rawIPv6
		if pct := strings.IndexByte(rawIPv6, '%'); pct >= 0 {
			zone := rawIPv6[pct+1:]
			if strings.HasPrefix(zone, "25") {
				zone = zone[2:]
			}
			if zone == "" || !isSafeZoneID(zone) {
				return 0, hostPortInfo{}, false
			}
			ipPart = rawIPv6[:pct]
		}
		addr, err := netip.ParseAddr(ipPart)
		if err != nil || !addr.Is6() {
			return 0, hostPortInfo{}, false
		}
		info.isIP = true
		i = closeIdx + 1
	} else {
		start := i
		for i < len(s) {
			c := s[i]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '.' {
				i++
				continue
			}
			break
		}
		host := s[start:i]
		if host == "" || host[0] == '.' || host[0] == '-' || host[len(host)-1] == '.' || host[len(host)-1] == '-' || strings.Contains(host, "..") {
			return 0, hostPortInfo{}, false
		}
		if addr, err := netip.ParseAddr(host); err == nil && addr.Is4() {
			info.isIP = true
		} else if strings.EqualFold(host, "localhost") {
			info.isLocalhost = true
		} else if strings.IndexByte(host, '.') >= 0 {
			if !isValidMultiLabelDNS(host) {
				return 0, hostPortInfo{}, false
			}
			info.hasDot = true
		} else {
			// Single-label RFC 1123 hostname must contain at least one ASCII letter
			// (rejecting pure numbers like "12345" in "http://12345:6789/secret@proxy:8080").
			if !containsASCIILetter(host) {
				return 0, hostPortInfo{}, false
			}
			info.isSingleLabel = true
		}
	}

	if i < len(s) && s[i] == ':' {
		portStart := i + 1
		j := portStart
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if j == portStart || j-portStart > 5 {
			return 0, hostPortInfo{}, false
		}
		portNum, err := strconv.Atoi(s[portStart:j])
		if err != nil || portNum < 1 || portNum > 65535 {
			return 0, hostPortInfo{}, false
		}
		info.hasPort = true
		i = j
	}

	if i < len(s) {
		switch s[i] {
		case '/', '?', '#', ';', ',', ' ', '\t', '\r', '\n', '"', '\'', '`', ')', ']', '}', '\\', '>':
		default:
			return 0, hostPortInfo{}, false
		}
	}
	return i, info, true
}

func isSafeZoneID(z string) bool {
	for i := 0; i < len(z); i++ {
		c := z[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

func isValidMultiLabelDNS(host string) bool {
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}
	for _, lbl := range labels {
		if lbl == "" || len(lbl) > 63 || lbl[0] == '-' || lbl[len(lbl)-1] == '-' {
			return false
		}
	}
	// ICANN / RFC 1123 TLDs (including punycode xn--...) always contain at least one ASCII letter.
	// This prevents semver segments like "react@18.2.0" from being misclassified as FQDNs.
	return containsASCIILetter(labels[len(labels)-1])
}

func containsASCIILetter(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return true
		}
	}
	return false
}

// findCredentialAtIndex locates the authority-separating '@' inside rest (the
// URL or proxy token body after any "scheme://" or "HTTP_PROXY=" prefix).
//
// It implements the Round-2 grammar predicate:
//   - Never strips '[?#]' prior to scanning '@' (preventing bypasses when a
//     password contains '?' or '#', e.g. "http://user:p/a?s#s@127.0.0.1:7890").
//   - Preserves port-qualified and standard scoped package URLs
//     ("https://nexus.corp.local:8443/@openai/codex", "https://registry.npmjs.org/@openai/codex"),
//     PAC query emails ("http://proxy:8080/pac?id=u@corp.com"), and path '@' ("/u@v").
func findCredentialAtIndex(rest string) (atIdx int, hostPortEnd int, found bool) {
	for search := len(rest); search > 0; {
		at := strings.LastIndexByte(rest[:search], '@')
		if at < 0 {
			break
		}
		lhs, afterAt := rest[:at], rest[at+1:]
		if lhs != "" {
			if hpEnd, rhsInfo, ok := parseAuthorityHostPortPrefix(afterAt); ok {
				if isCredentialAtBoundary(lhs, rhsInfo) {
					return at, hpEnd, true
				}
			}
		}
		search = at
	}
	return -1, 0, false
}

func isCredentialAtBoundary(lhs string, rhsInfo hostPortInfo) bool {
	firstDelim := strings.IndexAny(lhs, "/?#")
	if firstDelim < 0 {
		// Standard RFC 3986 authority: zero '/', '?', or '#' before '@'.
		return true
	}

	// '/', '?', or '#' appeared before '@'. Require rhsAuth to be an unambiguous
	// authority ([IPv6], IPv4, localhost, multi-label FQDN, or hostname:port),
	// immediately ruling out single-label scopes like "/@openai/codex" or "/u@v".
	if !rhsInfo.isStrongPostDelimiterAuthority() {
		return false
	}

	// (i) rhsAuth has an explicit ':port', is an IP literal, or is 'localhost'
	// (which "?id=u@corp.com" emails and "/@scope/pkg" paths never have).
	if rhsInfo.hasPort || rhsInfo.isIP || rhsInfo.isLocalhost {
		return true
	}

	// Here rhsAuth is a portless multi-label FQDN (e.g. "proxy.corp" or "corp.com").
	// If lhs ALREADY established an unambiguous "[userinfo@]host[:port]/..." authority
	// whose remainder has no post-delimiter credentials (for example
	// "http://alice:pw@proxy:8080/pac?id=u@corp.com" or "http://user:pa/ss@proxy:8080/pac?id=u@corp.com"),
	// then THIS '@' belongs to the path/query (e.g. "?id=u@corp.com"), not the authority!
	if hasEarlierEstablishedAuthority(lhs) {
		return false
	}

	firstSeg := lhs[:firstDelim]
	afterDelim := lhs[firstDelim:]

	// (ii) The prefix of lhs before its first '[/?#]' is NOT a valid credential-free host[:port]
	// (e.g. "user:pa" in "http://user:pa/ss@proxy.corp/pac").
	if _, ok := parseAuthorityHostPortFull(firstSeg); !ok {
		return true
	}

	// (iii) There is a ':' after the first '[/?#]' in lhs
	// (e.g. "http://DOMAIN/user:secret@proxy.corp").
	if strings.IndexByte(afterDelim, ':') >= 0 {
		return true
	}

	return false
}

func hasEarlierEstablishedAuthority(lhs string) bool {
	for search := len(lhs); search > 0; {
		at := strings.LastIndexByte(lhs[:search], '@')
		if at < 0 {
			break
		}
		earlierLHS, earlierAfter := lhs[:at], lhs[at+1:]
		if earlierLHS != "" {
			if hpEnd, info, ok := parseAuthorityHostPortPrefix(earlierAfter); ok {
				tail := earlierAfter[hpEnd:]
				// If an earlier '@' is followed by a valid authority and immediately enters
				// a path/query/fragment without further ':' credentials before the outer '@',
				// the earlier '@' already closed the authority.
				if len(tail) > 0 && (tail[0] == '/' || tail[0] == '?' || tail[0] == '#') {
					if strings.IndexAny(earlierLHS, "/?#") < 0 || info.hasPort || info.isIP || info.isLocalhost {
						if strings.IndexByte(tail, ':') < 0 {
							return true
						}
					}
				}
			}
		}
		search = at
	}
	return false
}

// StripProxyEndpointCredentials strips embedded credentials, query parameters, and
// fragments from a proxy server endpoint or PAC URL (`HTTP_PROXY`, `HTTPS_PROXY`,
// `ALL_PROXY`, WinINET `ProxyServer` / `AutoConfigURL`).
//
// Security properties:
//   - Never trusts `net/url.Parse` fast-path before checking for credential '@' boundaries
//     across '/', '?', '#', '\', '@', numeric password prefixes ("http://user:123/secret@proxy:8080",
//     "http://12345:6789/secret@proxy:8080"), and domain slashes ("http://DOMAIN/user:secret@proxy:8080").
//   - Preserves clean PAC URLs ("http://proxy:8080/pac?id=u@corp" -> "http://proxy:8080/pac")
//     and scoped package URLs ("https://nexus.corp.local:8443/@openai/codex").
//   - Fails closed to `prefix + "[已脱敏]"` whenever '@' is present and host[:port] is invalid.
func StripProxyEndpointCredentials(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}

	hasScheme := false
	prefix, rest := "", s
	if idx := strings.Index(s, "://"); idx > 0 && isValidURLScheme(s[:idx]) {
		hasScheme = true
		prefix, rest = s[:idx+3], s[idx+3:]
	}

	// 1. Grammar-based right-to-left credential '@' boundary scan (handles '/', '?', '#', '\', '@',
	//    numeric password prefixes, AD domain slashes, schemeless proxies, and IPv6).
	if at, hpEnd, ok := findCredentialAtIndex(rest); ok {
		afterAt := rest[at+1:]
		hostPort := afterAt[:hpEnd]
		tail := afterAt[hpEnd:]
		if qf := strings.IndexAny(tail, "?#"); qf >= 0 {
			tail = tail[:qf]
		}
		return prefix + hostPort + tail
	}

	parseTarget := s
	if !hasScheme {
		parseTarget = "http://" + s
	}

	// 2. No credential '@' boundary matched.
	if strings.IndexByte(rest, '@') < 0 {
		if u, err := url.Parse(parseTarget); err == nil && u.Host != "" && u.User == nil {
			if _, ok := parseAuthorityHostPortFull(u.Host); ok {
				u.ForceQuery, u.RawQuery, u.Fragment = false, "", ""
				out := u.String()
				if !hasScheme {
					out = strings.TrimPrefix(out, "http://")
				}
				return out
			}
		}
		// Malformed query/fragment without '@': strip '[?#]' and validate host[:port].
		cleanRest := rest
		if qf := strings.IndexAny(cleanRest, "?#"); qf >= 0 {
			cleanRest = cleanRest[:qf]
		}
		if hpEnd, _, ok := parseAuthorityHostPortPrefix(cleanRest); ok {
			tail := cleanRest[hpEnd:]
			if tail == "" || tail[0] == '/' {
				return prefix + cleanRest
			}
		}
		return prefix + RedactedPlaceholder
	}

	// 3. '@' is present in rest, but findCredentialAtIndex proved it is NOT userinfo.
	// Allow verified credential-free URLs whose '@' lives strictly in query/fragment
	// (e.g. "http://proxy:8080/pac?id=u@corp") or in a benign path without ':', '..', or '_'
	// (e.g. "https://nexus.corp.local:8443/@openai/codex", "http://proxy:8080/u@v").
	if u, err := url.Parse(parseTarget); err == nil && u.Host != "" && u.User == nil {
		if _, ok := parseAuthorityHostPortFull(u.Host); ok && strings.IndexByte(u.Opaque, '@') < 0 {
			if strings.IndexByte(u.Path, '@') < 0 || isBenignAtPath(u.Path) {
				u.ForceQuery, u.RawQuery, u.Fragment = false, "", ""
				out := u.String()
				if !hasScheme {
					out = strings.TrimPrefix(out, "http://")
				}
				return out
			}
		}
	}

	// 4. Fail-closed whenever '@' is present and host[:port] cannot be validated safely.
	return prefix + RedactedPlaceholder
}

func isBenignAtPath(p string) bool {
	if !strings.HasPrefix(p, "/") || strings.IndexByte(p, ':') >= 0 || strings.Contains(p, "..") {
		return false
	}
	allScoped := true
	for i := 0; i < len(p); i++ {
		if p[i] == '@' && (i == 0 || p[i-1] != '/') {
			allScoped = false
			break
		}
	}
	if allScoped {
		return true
	}
	return strings.IndexByte(p, '_') < 0
}

func isValidURLScheme(s string) bool {
	if s == "" {
		return false
	}
	c0 := s[0]
	if !((c0 >= 'a' && c0 <= 'z') || (c0 >= 'A' && c0 <= 'Z')) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

// StripURLCredentials scrubs embedded userinfo inside a single URL to `***@` while
// preserving paths, queries, fragments, and benign `@` characters.
func StripURLCredentials(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	return ScrubProxyAndURLCredentials(s)
}

// ScrubProxyAndURLCredentials scrubs embedded userinfo (`***@host`) across:
//   - Full URLs (`http://`, `https://`, `socks5://`, `socks5h://`, etc.) in arbitrary text
//   - Scheme-less proxy env assignments (`HTTP_PROXY=user:pa/ss@10.0.0.1:8080`, JSON/quoted forms)
//   - WinINET `ProxyServer` single-entry and multi-scheme strings
//     (`ProxyServer=http=user:pa/ss@10.0.0.1:8080;https=admin:p?w#1@10.0.0.2:8080;`)
func ScrubProxyAndURLCredentials(text string) string {
	if strings.IndexByte(text, '@') < 0 {
		return text
	}
	out := scrubSchemeURLTokens(text)
	if strings.IndexByte(out, '@') < 0 {
		return out
	}
	out = scrubSchemelessProxyAssignments(out)
	return out
}

func scrubSchemeURLTokens(s string) string {
	var b strings.Builder
	i := 0
	lastWritten := 0
	changed := false
	for i < len(s) {
		rel := strings.Index(s[i:], "://")
		if rel < 0 {
			break
		}
		colonIdx := i + rel
		schemeStart := colonIdx
		for schemeStart > i && isSchemeChar(s[schemeStart-1]) {
			schemeStart--
		}
		if schemeStart == colonIdx || !isASCIILetter(s[schemeStart]) || (schemeStart > 0 && isIdentifierWordChar(s[schemeStart-1])) {
			i = colonIdx + 3
			continue
		}

		restStart := colonIdx + 3
		restEnd := scanURLTokenEnd(s, restStart)
		rest := s[restStart:restEnd]
		if at, _, ok := findCredentialAtIndex(rest); ok && rest[:at] != "***" {
			if !changed {
				b.Grow(len(s))
				changed = true
			}
			b.WriteString(s[lastWritten:restStart])
			b.WriteString("***@")
			b.WriteString(rest[at+1:])
			lastWritten = restEnd
		}
		i = restEnd
	}
	if !changed {
		return s
	}
	b.WriteString(s[lastWritten:])
	return b.String()
}

func scrubSchemelessProxyAssignments(s string) string {
	var b strings.Builder
	i := 0
	lastWritten := 0
	n := len(s)
	changed := false

	for i < n {
		_, valStart, nextPos, ok := findNextProxyAssignment(s, i)
		if !ok {
			break
		}
		valEnd := scanURLTokenEnd(s, valStart)
		val := s[valStart:valEnd]

		// If value starts with a nested WinINET scheme= (e.g. "ProxyServer=http=u:p@h;https=..."),
		// advance the scan cursor to valStart so each "http=..." / "https=..." segment is visited.
		if eq := strings.IndexByte(val, '='); eq > 0 && isWinINETSubScheme(val[:eq]) {
			i = valStart
			continue
		}

		// Skip values that already carry an explicit URL scheme (already handled by scrubSchemeURLTokens).
		if idx := strings.Index(val, "://"); idx > 0 && isValidURLScheme(val[:idx]) {
			i = valEnd
			continue
		}

		if at, _, match := findCredentialAtIndex(val); match && val[:at] != "***" {
			if !changed {
				b.Grow(len(s))
				changed = true
			}
			b.WriteString(s[lastWritten:valStart])
			b.WriteString("***@")
			b.WriteString(val[at+1:])
			lastWritten = valEnd
			i = valEnd
			continue
		}

		i = nextPos
	}

	if !changed {
		return s
	}
	b.WriteString(s[lastWritten:])
	return b.String()
}

func findNextProxyAssignment(s string, from int) (keyStart, valStart, fallbackNext int, ok bool) {
	n := len(s)
	for i := from; i < n; i++ {
		if !isASCIILetter(s[i]) {
			continue
		}
		if i > 0 {
			prev := s[i-1]
			// Reject mid-word matches and URL query keys (?http=... or &https=...).
			if isIdentifierWordChar(prev) || prev == '?' || prev == '&' || prev == '/' {
				continue
			}
		}
		j := i
		for j < n && (isASCIILetter(s[j]) || (s[j] >= '0' && s[j] <= '9') || s[j] == '_' || s[j] == '-') {
			j++
		}
		// If this word is immediately followed by "://", it is a URL scheme token ("http://..."),
		// not a schemeless proxy assignment; skip the entire URL token so hostnames like
		// "http://proxy:8080/..." are never misread as "proxy: ...".
		if j+3 <= n && s[j:j+3] == "://" && isValidURLScheme(s[i:j]) {
			i = scanURLTokenEnd(s, j+3) - 1
			continue
		}

		key := s[i:j]
		isEnvOrCfgProxyKey := isProxyAssignmentKey(key)
		isWinINETSchemeKey := isWinINETSubScheme(key)
		if !isEnvOrCfgProxyKey && !isWinINETSchemeKey {
			i = j - 1
			continue
		}

		k := j
		if isWinINETSchemeKey {
			// WinINET entries use direct "http=<endpoint>" without quotes around the scheme key.
			if k >= n || s[k] != '=' {
				i = j - 1
				continue
			}
			k++
			return i, k, k, true
		}

		// Allow optional closing quote (`"`, `'`, `\"`) around JSON/TOML proxy keys, whitespace, `:` or `=`,
		// and optional opening quote around the value.
		kAfterQuote := skipOptionalClosingQuote(s, k)
		hadKeyQuote := kAfterQuote > k
		k = kAfterQuote
		for k < n && (s[k] == ' ' || s[k] == '\t') {
			k++
		}
		if k >= n || (s[k] != '=' && s[k] != ':') {
			i = j - 1
			continue
		}
		// Bare unquoted `proxy:8080` without spaces is a `host:port`, not a `proxy: value` KV.
		if strings.EqualFold(key, "proxy") && s[k] == ':' && !hadKeyQuote {
			if k+1 < n && s[k+1] >= '0' && s[k+1] <= '9' {
				i = j - 1
				continue
			}
		}
		k++
		for k < n && (s[k] == ' ' || s[k] == '\t') {
			k++
		}
		k = skipOptionalOpeningQuote(s, k)
		return i, k, k, true
	}
	return 0, 0, n, false
}

func isProxyAssignmentKey(key string) bool {
	norm := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(key, "-", ""), "_", ""))
	switch norm {
	case "httpproxy", "httpsproxy", "allproxy", "socksproxy", "socks5proxy", "ftpproxy", "proxyserver", "proxy", "proxyurl", "proxyendpoint":
		return true
	}
	return false
}

func isWinINETSubScheme(key string) bool {
	switch strings.ToLower(key) {
	case "http", "https", "socks", "socks5", "socks5h":
		return true
	}
	return false
}

func skipOptionalClosingQuote(s string, idx int) int {
	if idx < len(s) && (s[idx] == '"' || s[idx] == '\'') {
		return idx + 1
	}
	j := idx
	for j < len(s) && s[j] == '\\' {
		j++
	}
	if j > idx && j < len(s) && s[j] == '"' {
		return j + 1
	}
	return idx
}

func skipOptionalOpeningQuote(s string, idx int) int {
	if idx < len(s) && (s[idx] == '"' || s[idx] == '\'') {
		return idx + 1
	}
	j := idx
	for j < len(s) && s[j] == '\\' {
		j++
	}
	if j > idx && j < len(s) && s[j] == '"' {
		return j + 1
	}
	return idx
}

// scanURLTokenEnd scans until the end of a URL/proxy token, stopping cleanly at
// whitespace, quotes, JSON-escaped quotes (`\"`, `\\\"`), `;`, `,`, `<`, or `>`,
// while allowing raw/escaped AD domain backslashes (`CORP\alice`, `CORP\\alice`)
// and IPv6 brackets (`[::1]:1080`).
func scanURLTokenEnd(s string, start int) int {
	i := start
	for i < len(s) {
		c := s[i]
		switch c {
		case ' ', '\t', '\r', '\n', '"', '\'', '`', ';', ',', '<', '>':
			return i
		case '\\':
			// If one or more backslashes immediately precede `"`, they form a JSON-escaped
			// string delimiter (`\"`, `\\\"`) rather than an AD domain backslash (`CORP\alice`).
			j := i
			for j < len(s) && s[j] == '\\' {
				j++
			}
			if j < len(s) && s[j] == '"' {
				return i
			}
			i = j
			continue
		}
		i++
	}
	return i
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isSchemeChar(c byte) bool {
	return isASCIILetter(c) || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.'
}

func isIdentifierWordChar(c byte) bool {
	return isASCIILetter(c) || (c >= '0' && c <= '9') || c == '_' || c == '-'
}
