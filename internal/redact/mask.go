package redact

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// EmptySecretPlaceholder is returned by MaskSecret for empty or whitespace-only inputs.
	EmptySecretPlaceholder = "(空)"

	// Standard path placeholders used by PathMasker.
	PlaceholderHome         = "<HOME>"
	PlaceholderAppHome      = "<APPHOME>"
	PlaceholderTemp         = "<TEMP>"
	PlaceholderUser         = "<USER>"
	PlaceholderLocalAppData = "<LOCALAPPDATA>"
	PlaceholderAppData      = "<APPDATA>"
	PlaceholderAgentHome    = "<AGENT_HOME>"
)

const (
	priorityAgentHome    = 0
	priorityHome         = 1
	priorityAppData      = 2
	priorityLocalAppData = 3
	priorityAppHome      = 4
	priorityTemp         = 5
)

// MaskSecret masks sensitive credentials for terminal display using UTF-8 rune boundaries
// (never slicing mid-rune on multi-byte characters).
// Secrets with <= 16 runes are masked with '*' of equal rune length; longer secrets show
// the first 6 and last 4 runes separated by "...".
func MaskSecret(secret string) string {
	s := strings.TrimSpace(secret)
	if s == "" {
		return EmptySecretPlaceholder
	}
	runes := []rune(s)
	if len(runes) <= 16 {
		return strings.Repeat("*", len(runes))
	}
	return string(runes[:6]) + "..." + string(runes[len(runes)-4:])
}

// PathRule defines a custom directory-prefix to placeholder mapping for PathMasker.
type PathRule struct {
	Path        string
	Placeholder string
	Priority    int
}

// PathMaskerOptions configures a platform-independent, zero-IO PathMasker.
type PathMaskerOptions struct {
	UserHome      string
	UserHomeShort string

	AppHome      string
	AppHomeShort string

	TempDir      string
	TempDirShort string

	LocalAppData      string
	LocalAppDataShort string

	AppData      string
	AppDataShort string

	AgentHomes []string
	ShortPaths []string
	ExtraRules []PathRule

	// Username optionally specifies an explicit OS account name to scrub to `<USER>`
	// in path/account contexts (in addition to automatic extraction from UserHome / 8.3 paths).
	Username string

	// CaseSensitive disables default case-insensitive drive/path matching when true.
	CaseSensitive bool
}

type compiledPathRule struct {
	prefix          string
	normKey         string
	logicalLen      int
	placeholder     string
	priority        int
	startsWithSlash bool
	re              *regexp.Regexp
}

type compiledUserRule struct {
	re          *regexp.Regexp
	replacement string
}

type pathSeedEntry struct {
	slashPath   string
	placeholder string
	priority    int
}

// PathMasker replaces local filesystem paths and OS account identifiers with privacy-preserving
// placeholders (`<HOME>`, `<APPHOME>`, `<TEMP>`, `<USER>`, etc.) across raw Windows `\`,
// forward `/`, JSON-escaped `\\`, doubly-escaped `\\\\`, 8.3 short-path variants, and
// case-insensitive drive/path variants.
type PathMasker struct {
	rules     []compiledPathRule
	userRules []compiledUserRule
}

// NewPathMasker constructs a deterministic PathMasker from opts without touching host environment
// variables or performing filesystem syscalls.
func NewPathMasker(opts PathMaskerOptions) *PathMasker {
	caseInsensitive := !opts.CaseSensitive

	var seeds []pathSeedEntry
	addSeed := func(rawDir, placeholder string, priority int) {
		norm := normalizePathToSlash(rawDir)
		if !isMaskWorthyPath(norm) {
			return
		}
		seeds = append(seeds, pathSeedEntry{
			slashPath:   norm,
			placeholder: placeholder,
			priority:    priority,
		})
	}

	addSeed(opts.TempDir, PlaceholderTemp, priorityTemp)
	addSeed(opts.TempDirShort, PlaceholderTemp, priorityTemp)

	addSeed(opts.AppHome, PlaceholderAppHome, priorityAppHome)
	addSeed(opts.AppHomeShort, PlaceholderAppHome, priorityAppHome)

	addSeed(opts.LocalAppData, PlaceholderLocalAppData, priorityLocalAppData)
	addSeed(opts.LocalAppDataShort, PlaceholderLocalAppData, priorityLocalAppData)

	addSeed(opts.AppData, PlaceholderAppData, priorityAppData)
	addSeed(opts.AppDataShort, PlaceholderAppData, priorityAppData)

	addSeed(opts.UserHome, PlaceholderHome, priorityHome)
	addSeed(opts.UserHomeShort, PlaceholderHome, priorityHome)

	for _, sp := range opts.ShortPaths {
		norm := normalizePathToSlash(sp)
		if !isMaskWorthyPath(norm) {
			continue
		}
		// Infer the most specific placeholder when ShortPaths slice is used without per-field short paths.
		ph, prio := inferShortPathTarget(norm)
		seeds = append(seeds, pathSeedEntry{slashPath: norm, placeholder: ph, priority: prio})
	}

	for _, extra := range opts.ExtraRules {
		ph := strings.TrimSpace(extra.Placeholder)
		if ph == "" {
			continue
		}
		addSeed(extra.Path, ph, extra.Priority)
	}

	// Include custom AgentHomes outside already-covered base roots (or all non-duplicate ones).
	isCoveredByBase := func(candSlash string) bool {
		candCmp := candSlash
		if caseInsensitive {
			candCmp = strings.ToLower(candCmp)
		}
		for _, s := range seeds {
			baseCmp := s.slashPath
			if caseInsensitive {
				baseCmp = strings.ToLower(baseCmp)
			}
			if candCmp == baseCmp || strings.HasPrefix(candCmp, baseCmp+"/") {
				return true
			}
		}
		return false
	}
	for _, ah := range opts.AgentHomes {
		norm := normalizePathToSlash(ah)
		if !isMaskWorthyPath(norm) || isCoveredByBase(norm) {
			continue
		}
		seeds = append(seeds, pathSeedEntry{
			slashPath:   norm,
			placeholder: PlaceholderAgentHome,
			priority:    priorityAgentHome,
		})
	}

	// Cross-pollinate `<drive>:/Users/<longUser>` <-> `<drive>:/Users/<short83User>` roots across
	// all registered paths (for example when %TEMP% uses `C:\Users\ZHANGS~1\AppData\Local\Temp`
	// while UserHome is `C:\Users\ZhangSan`, or vice versa).
	userRootAliases := collectWindowsUsersRootAliases(seeds)
	if len(userRootAliases) > 1 {
		origCount := len(seeds)
		for i := 0; i < origCount; i++ {
			sd := seeds[i]
			for _, srcRoot := range userRootAliases {
				if hasSlashPathPrefix(sd.slashPath, srcRoot, caseInsensitive) {
					suffix := sd.slashPath[len(srcRoot):]
					for _, dstRoot := range userRootAliases {
						if strings.EqualFold(srcRoot, dstRoot) {
							continue
						}
						seeds = append(seeds, pathSeedEntry{
							slashPath:   dstRoot + suffix,
							placeholder: sd.placeholder,
							priority:    sd.priority,
						})
					}
				}
			}
		}
	}

	// Expand every normalized slash path into `/`, `\`, `\\`, and `\\\\` variants
	// (plus extended-length `\\?\` / `\\\\?\\` automatically handled via left boundary).
	var rawRules []compiledPathRule
	for _, sd := range seeds {
		logicalLen := len(sd.slashPath)
		for _, variant := range expandSeparatorVariants(sd.slashPath) {
			key := variant
			if caseInsensitive {
				key = strings.ToLower(key)
			}
			rawRules = append(rawRules, compiledPathRule{
				prefix:          variant,
				normKey:         key,
				logicalLen:      logicalLen,
				placeholder:     sd.placeholder,
				priority:        sd.priority,
				startsWithSlash: strings.HasPrefix(variant, "/"),
			})
		}
	}

	// Sort longest logical path first, then longest literal variant (`\\\\` before `\\` before `\`),
	// then specificity priority (`<TEMP>` > `<APPHOME>` > `<LOCALAPPDATA>` > `<APPDATA>` > `<HOME>` > `<AGENT_HOME>`).
	sort.Slice(rawRules, func(i, j int) bool {
		if rawRules[i].logicalLen != rawRules[j].logicalLen {
			return rawRules[i].logicalLen > rawRules[j].logicalLen
		}
		if len(rawRules[i].prefix) != len(rawRules[j].prefix) {
			return len(rawRules[i].prefix) > len(rawRules[j].prefix)
		}
		if rawRules[i].priority != rawRules[j].priority {
			return rawRules[i].priority > rawRules[j].priority
		}
		return rawRules[i].prefix < rawRules[j].prefix
	})

	seen := make(map[string]struct{}, len(rawRules))
	compiled := make([]compiledPathRule, 0, len(rawRules))
	for _, r := range rawRules {
		if _, dup := seen[r.normKey]; dup {
			continue
		}
		seen[r.normKey] = struct{}{}
		pattern := regexp.QuoteMeta(r.prefix)
		if caseInsensitive {
			pattern = "(?i)" + pattern
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			continue
		}
		r.re = re
		compiled = append(compiled, r)
	}

	usernames := collectMaskUsernames(opts, seeds)
	userRules := buildUserMaskRules(usernames, caseInsensitive)

	return &PathMasker{
		rules:     compiled,
		userRules: userRules,
	}
}

// Mask replaces all configured paths and user-account tokens in s with their placeholders.
func (m *PathMasker) Mask(s string) string {
	if m == nil || s == "" || (len(m.rules) == 0 && len(m.userRules) == 0) {
		return s
	}
	out := s
	for _, rule := range m.rules {
		locs := rule.re.FindAllStringIndex(out, -1)
		if len(locs) == 0 {
			continue
		}
		var b strings.Builder
		last := 0
		changed := false
		for _, loc := range locs {
			start, end := loc[0], loc[1]
			if !isLeftPathBoundary(out, start, rule.startsWithSlash) || !isRightPathBoundary(out, end) {
				continue
			}
			if !changed {
				b.Grow(len(out))
				changed = true
			}
			b.WriteString(out[last:start])
			b.WriteString(rule.placeholder)
			last = end
		}
		if changed {
			b.WriteString(out[last:])
			out = b.String()
		}
	}
	for _, ur := range m.userRules {
		out = ur.re.ReplaceAllString(out, ur.replacement)
	}
	return out
}

func normalizePathToSlash(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, `\`, `/`)
	// Strip Windows extended-length device prefixes (`//?/UNC/...` -> `//...`, `//?/C:/...` -> `C:/...`).
	if strings.HasPrefix(strings.ToLower(s), "//?/unc/") {
		s = "//" + s[len("//?/unc/"):]
	} else if strings.HasPrefix(s, "//?/") && len(s) > 6 && s[5] == ':' {
		s = s[4:]
	}

	isUNC := strings.HasPrefix(s, "//") && !strings.HasPrefix(s, "///")
	for strings.Contains(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	if isUNC {
		s = "/" + s
	}
	if len(s) > 1 {
		s = strings.TrimRight(s, "/")
	}
	return s
}

func isMaskWorthyPath(normSlash string) bool {
	if len(normSlash) < 3 {
		return false
	}
	// Reject bare Windows drive roots like "C:" or "C:/".
	if len(normSlash) == 2 && normSlash[1] == ':' {
		return false
	}
	if len(normSlash) == 3 && normSlash[1] == ':' && normSlash[2] == '/' {
		return false
	}
	return true
}

func inferShortPathTarget(normSlash string) (string, int) {
	lower := strings.ToLower(normSlash)
	switch {
	case strings.HasSuffix(lower, "/temp") || strings.HasSuffix(lower, "/tmp"):
		return PlaceholderTemp, priorityTemp
	case strings.Contains(lower, "/agent-onboard") || strings.Contains(lower, "/agent-~"):
		return PlaceholderAppHome, priorityAppHome
	case strings.HasSuffix(lower, "/appdata/local") || strings.HasSuffix(lower, "/locals~1"):
		return PlaceholderLocalAppData, priorityLocalAppData
	case strings.HasSuffix(lower, "/appdata/roaming"):
		return PlaceholderAppData, priorityAppData
	default:
		return PlaceholderHome, priorityHome
	}
}

func expandSeparatorVariants(normSlash string) []string {
	variants := []string{normSlash}
	if strings.IndexByte(normSlash, '/') >= 0 {
		winSingle := strings.ReplaceAll(normSlash, "/", `\`)
		winDouble := strings.ReplaceAll(normSlash, "/", `\\`)
		winQuad := strings.ReplaceAll(normSlash, "/", `\\\\`)
		variants = append(variants, winSingle, winDouble, winQuad)
	}
	return variants
}

func collectWindowsUsersRootAliases(seeds []pathSeedEntry) []string {
	var roots []string
	seen := make(map[string]struct{})
	for _, sd := range seeds {
		root, ok := extractWindowsUsersRoot(sd.slashPath)
		if !ok {
			continue
		}
		key := strings.ToLower(root)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		roots = append(roots, root)
	}
	return roots
}

func extractWindowsUsersRoot(normSlash string) (string, bool) {
	// Match `<Drive>:/Users/<Username>` at start of normSlash.
	if len(normSlash) < len("C:/Users/x") || !isASCIILetter(normSlash[0]) || normSlash[1] != ':' || normSlash[2] != '/' {
		return "", false
	}
	rest := normSlash[3:]
	if !strings.HasPrefix(strings.ToLower(rest), "users/") {
		return "", false
	}
	afterUsers := rest[len("users/"):]
	if afterUsers == "" {
		return "", false
	}
	userSeg := afterUsers
	if slash := strings.IndexByte(afterUsers, '/'); slash >= 0 {
		userSeg = afterUsers[:slash]
	}
	if userSeg == "" {
		return "", false
	}
	return normSlash[:3+len("users/")+len(userSeg)], true
}

func hasSlashPathPrefix(path, prefix string, caseInsensitive bool) bool {
	if len(path) < len(prefix) {
		return false
	}
	head := path[:len(prefix)]
	if caseInsensitive {
		if !strings.EqualFold(head, prefix) {
			return false
		}
	} else if head != prefix {
		return false
	}
	return len(path) == len(prefix) || path[len(prefix)] == '/'
}

func collectMaskUsernames(opts PathMaskerOptions, seeds []pathSeedEntry) []string {
	var names []string
	seen := make(map[string]struct{})
	add := func(u string) {
		u = strings.TrimSpace(u)
		if len(u) < 2 {
			return
		}
		switch strings.ToLower(u) {
		case "users", "home", "root", "public", "default", "all users", "temp", "tmp", "local", "roaming", "appdata":
			return
		}
		key := strings.ToLower(u)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		names = append(names, u)
	}

	if opts.Username != "" {
		add(opts.Username)
	}
	for _, homeCandidate := range []string{opts.UserHome, opts.UserHomeShort} {
		norm := normalizePathToSlash(homeCandidate)
		if idx := strings.LastIndexByte(norm, '/'); idx >= 0 && idx+1 < len(norm) {
			base := norm[idx+1:]
			if !strings.HasSuffix(base, ":") {
				add(base)
			}
		}
	}
	for _, sd := range seeds {
		if root, ok := extractWindowsUsersRoot(sd.slashPath); ok {
			if idx := strings.LastIndexByte(root, '/'); idx >= 0 && idx+1 < len(root) {
				add(root[idx+1:])
			}
		}
	}
	if len(names) > 1 {
		sort.SliceStable(names, func(i, j int) bool {
			return len(names[i]) > len(names[j])
		})
	}
	return names
}

func buildUserMaskRules(usernames []string, caseInsensitive bool) []compiledUserRule {
	if len(usernames) == 0 {
		return nil
	}
	var rules []compiledUserRule
	flagPrefix := ""
	if caseInsensitive {
		flagPrefix = "(?i)"
	}

	for _, u := range usernames {
		q := regexp.QuoteMeta(u)

		// 1. Remaining path user directories (`/Users/<user>`, `\Users\<user>`, `\\Users\\<user>`, `/home/<user>`)
		//    on alternate drives, WSL `/mnt/c/Users/<user>`, or UNC shares `\\host\c$\Users\<user>`.
		//    Uses explicit path/punctuation boundaries rather than `\b` so CJK usernames (`张三`) match reliably.
		if re, err := regexp.Compile(flagPrefix + `((?:/|\\{1,4})(?:Users|home)(?:/|\\{1,4}))` + q + `($|(?:/|\\{1,4})|["'.,;\s)}\]])`); err == nil {
			rules = append(rules, compiledUserRule{
				re:          re,
				replacement: "${1}" + PlaceholderUser + "${2}",
			})
		}

		// 2. Explicit account environment/KV logs (`USERNAME=<user>`, `USER=<user>`).
		if re, err := regexp.Compile(flagPrefix + `((?:^|[\s,;({\[\"'])(?:USERNAME|USER)\s*[:=]\s*["']?)` + q + `($|["',;\s)}\]])`); err == nil {
			rules = append(rules, compiledUserRule{
				re:          re,
				replacement: "${1}" + PlaceholderUser + "${2}",
			})
		}

		// 3. 8.3 short account tokens containing `~` + digit (e.g. `ZHANGS~1`, `ALICES~1`) never collide
		//    with normal prose and can be scrubbed safely anywhere at path/word boundaries.
		if is83ShortToken(u) {
			if re, err := regexp.Compile(flagPrefix + `((?:^|[/\\="'\s]))` + q + `((?:$|[/\\"'.,;\s]))`); err == nil {
				rules = append(rules, compiledUserRule{
					re:          re,
					replacement: "${1}" + PlaceholderUser + "${2}",
				})
			}
		}
	}
	return rules
}

func is83ShortToken(s string) bool {
	tilde := strings.IndexByte(s, '~')
	if tilde <= 0 || tilde+1 >= len(s) {
		return false
	}
	for i := tilde + 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isLeftPathBoundary(s string, start int, ruleStartsWithSlash bool) bool {
	if start <= 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(s[:start])
	if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.' {
		// Prevent mid-segment false positives such as "foo/tmp/bar" or "https://example.com/tmp/x".
		return false
	}
	if r == '/' && ruleStartsWithSlash {
		// Allow `file:///home/alice` while rejecting `http://` host prefixes (which have ':' before `//`).
		return strings.HasSuffix(strings.ToLower(s[:start]), "file://")
	}
	return true
}

func isRightPathBoundary(s string, idx int) bool {
	if idx >= len(s) {
		return true
	}
	r, size := utf8.DecodeRuneInString(s[idx:])
	if r == '\\' || r == '/' || unicode.IsSpace(r) {
		return true
	}
	if r == '.' {
		next := idx + size
		if next >= len(s) {
			return true
		}
		nr, _ := utf8.DecodeRuneInString(s[next:])
		return unicode.IsSpace(nr)
	}
	if r == '_' || r == '-' || unicode.IsLetter(r) || unicode.IsDigit(r) {
		return false
	}
	return unicode.IsPunct(r) || unicode.IsSymbol(r)
}
