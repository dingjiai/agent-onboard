package netutil

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	DefaultMirrorRaceTimeout     = 3 * time.Second
	DefaultMirrorRankTimeout     = 1500 * time.Millisecond
	DefaultMirrorRankGraceWindow = 300 * time.Millisecond
	DefaultMirrorRankCacheTTL    = 2 * time.Minute
)

// DefaultNpmRegistries is the global candidate pool of npm registries shared across detect and install.
var DefaultNpmRegistries = []string{
	"https://registry.npmjs.org",
	"https://registry.npmmirror.com",
	"https://mirrors.cloud.tencent.com/npm",
}

// ProbeResult holds the outcome of a lightweight HTTP reachability and latency probe.
type ProbeResult struct {
	URL        string
	Latency    time.Duration
	DateHeader string
	StatusCode int
	Err        error
}

// RankOptions configures RankMirrors timing and optional in-memory caching.
type RankOptions struct {
	Timeout     time.Duration
	GraceWindow time.Duration
	CacheKey    string
	CacheTTL    time.Duration
}

type mirrorRankCacheEntry struct {
	ranked        []string
	expiresAt     time.Time
	authoritative bool
}

var (
	mirrorRankCacheMu sync.RWMutex
	mirrorRankCache   = map[string]mirrorRankCacheEntry{}
)

// ResetMirrorRankCache clears the process-local mirror ranking cache (for tests).
func ResetMirrorRankCache() {
	mirrorRankCacheMu.Lock()
	mirrorRankCache = map[string]mirrorRankCacheEntry{}
	mirrorRankCacheMu.Unlock()
}

func isCustomMockTransport(client *http.Client) bool {
	if client == nil || client.Transport == nil {
		return false
	}
	_, isStd := client.Transport.(*http.Transport)
	return !isStd
}

func shouldUseMirrorCache(client *http.Client, cacheKey string) bool {
	if strings.TrimSpace(cacheKey) == "" {
		return false
	}
	return !isCustomMockTransport(client)
}

func cleanMirrorList(candidates []string) []string {
	out := make([]string, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, raw := range candidates {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func mirrorPoolCacheKey(proxyKey string, candidates []string) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(proxyKey))
	for _, c := range candidates {
		b.WriteByte('\x00')
		b.WriteString(strings.TrimRight(strings.TrimSpace(c), "/"))
	}
	return b.String()
}

// WarmMirrorRankCacheForClient warms the cache only when client uses a standard transport.
func WarmMirrorRankCacheForClient(client *http.Client, cacheKey string, candidates []string, winner string, ttl time.Duration) {
	if !shouldUseMirrorCache(client, cacheKey) {
		return
	}
	WarmMirrorRankCache(cacheKey, candidates, winner, ttl)
}

// WarmMirrorRankCache records a first-winner ordering from a fast race (such as doctor)
// without overwriting an existing non-expired authoritative RankMirrors entry.
func WarmMirrorRankCache(cacheKey string, candidates []string, winner string, ttl time.Duration) {
	if strings.TrimSpace(cacheKey) == "" || strings.TrimSpace(winner) == "" {
		return
	}
	clean := cleanMirrorList(candidates)
	if len(clean) <= 1 {
		return
	}
	normWinner := strings.TrimRight(strings.TrimSpace(winner), "/")
	matched := ""
	rest := make([]string, 0, len(clean))
	for _, c := range clean {
		if matched == "" && strings.TrimRight(c, "/") == normWinner {
			matched = c
			continue
		}
		rest = append(rest, c)
	}
	if matched == "" {
		return
	}
	if ttl <= 0 {
		ttl = DefaultMirrorRankCacheTTL
	}
	ordered := make([]string, 0, len(clean))
	ordered = append(ordered, matched)
	ordered = append(ordered, rest...)

	key := mirrorPoolCacheKey(cacheKey, clean)
	now := time.Now()
	mirrorRankCacheMu.Lock()
	defer mirrorRankCacheMu.Unlock()
	if existing, ok := mirrorRankCache[key]; ok && existing.authoritative && now.Before(existing.expiresAt) {
		return
	}
	mirrorRankCache[key] = mirrorRankCacheEntry{
		ranked:        ordered,
		expiresAt:     now.Add(ttl),
		authoritative: false,
	}
}

func shouldFallbackHeadToGet(statusCode int) bool {
	switch statusCode {
	case http.StatusMethodNotAllowed,
		http.StatusNotImplemented,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusUnavailableForLegalReasons:
		return true
	default:
		return false
	}
}

func isCaptivePortalHTML(targetURL, contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if !strings.Contains(ct, "text/html") && !strings.Contains(ct, "application/xhtml+xml") {
		return false
	}
	if u, err := url.Parse(targetURL); err == nil {
		p := strings.ToLower(strings.TrimSpace(u.Path))
		if strings.HasSuffix(p, ".html") || strings.HasSuffix(p, ".htm") {
			return false
		}
	}
	return true
}

// ProbeURL performs a lightweight reachability and latency probe against targetURL.
// It tries HEAD first and falls back to a 1-byte Range GET when a CDN/WAF rejects HEAD.
// Only 2xx non-captive-portal responses are treated as reachable.
func ProbeURL(ctx context.Context, client *http.Client, targetURL string) ProbeResult {
	if ctx == nil {
		ctx = context.Background()
	}
	targetURL = strings.TrimSpace(targetURL)
	if targetURL == "" {
		return ProbeResult{Err: errors.New("probe URL cannot be empty")}
	}
	if client == nil {
		client = NewHTTPClient(0, ResolveProxy(ctx))
		defer client.CloseIdleConnections()
	}

	doProbe := func(method string, useRange bool) (string, int, string, time.Duration, error) {
		reqCtx, reqCancel := context.WithCancel(ctx)
		defer reqCancel()

		req, err := http.NewRequestWithContext(reqCtx, method, targetURL, nil)
		if err != nil {
			return "", 0, "", 0, err
		}
		if useRange {
			req.Header.Set("Range", "bytes=0-0")
		}
		reqStart := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			return "", 0, "", time.Since(reqStart), err
		}
		dateHdr := resp.Header.Get("Date")
		contentType := resp.Header.Get("Content-Type")
		code := resp.StatusCode

		if method == http.MethodGet {
			if code >= 200 && code < 300 {
				var buf [1]byte
				_, readErr := resp.Body.Read(buf[:])
				if readErr != nil && !errors.Is(readErr, io.EOF) {
					reqCancel()
					_ = resp.Body.Close()
					return dateHdr, code, contentType, time.Since(reqStart), readErr
				}
			}
			// Cancel request context before Close whenever the upstream might stream
			// more than 1 byte so net/http does not block draining a large body.
			if resp.ContentLength != 1 {
				reqCancel()
			}
		}
		_ = resp.Body.Close()
		return dateHdr, code, contentType, time.Since(reqStart), nil
	}

	dateHdr, code, contentType, latency, err := doProbe(http.MethodHead, false)
	if ctx.Err() == nil && ((err != nil && !IsClockSkewTLSError(err)) || (err == nil && shouldFallbackHeadToGet(code))) {
		dateHdr, code, contentType, latency, err = doProbe(http.MethodGet, true)
		if err == nil && ctx.Err() == nil && code == http.StatusRequestedRangeNotSatisfiable {
			dateHdr, code, contentType, latency, err = doProbe(http.MethodGet, false)
		}
	}
	if err != nil {
		return ProbeResult{
			URL:        targetURL,
			Latency:    latency,
			DateHeader: dateHdr,
			StatusCode: code,
			Err:        err,
		}
	}

	switch {
	case code >= 200 && code < 300:
		if isCaptivePortalHTML(targetURL, contentType) {
			return ProbeResult{
				URL:        targetURL,
				Latency:    latency,
				DateHeader: dateHdr,
				StatusCode: code,
				Err:        fmt.Errorf("HTTP %d (unexpected HTML response; possible captive portal)", code),
			}
		}
		return ProbeResult{
			URL:        targetURL,
			Latency:    latency,
			DateHeader: dateHdr,
			StatusCode: code,
		}
	case code == http.StatusProxyAuthRequired:
		return ProbeResult{
			URL:        targetURL,
			Latency:    latency,
			DateHeader: dateHdr,
			StatusCode: code,
			Err:        fmt.Errorf("HTTP %d (proxy authentication required)", code),
		}
	case code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusUnavailableForLegalReasons:
		return ProbeResult{
			URL:        targetURL,
			Latency:    latency,
			DateHeader: dateHdr,
			StatusCode: code,
			Err:        fmt.Errorf("HTTP %d (mirror access denied or blocked by firewall/WAF)", code),
		}
	default:
		return ProbeResult{
			URL:        targetURL,
			Latency:    latency,
			DateHeader: dateHdr,
			StatusCode: code,
			Err:        fmt.Errorf("HTTP %d", code),
		}
	}
}

// RaceFirstReachable probes all candidate URLs concurrently and returns the first
// reachable (2xx) result immediately while canceling all remaining in-flight probes.
func RaceFirstReachable(ctx context.Context, client *http.Client, urls []string, timeout time.Duration) (ProbeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	clean := cleanMirrorList(urls)
	if len(clean) == 0 {
		return ProbeResult{}, errors.New("candidate URL list cannot be empty")
	}
	if timeout <= 0 {
		timeout = DefaultMirrorRaceTimeout
	}
	if client == nil {
		client = NewHTTPClient(0, ResolveProxy(ctx))
		defer client.CloseIdleConnections()
	}

	raceCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ch := make(chan ProbeResult, len(clean))
	for _, u := range clean {
		target := u
		go func() {
			ch <- ProbeURL(raceCtx, client, target)
		}()
	}

	failures := make([]ProbeResult, 0, len(clean))
	for range len(clean) {
		res := <-ch
		if res.Err == nil {
			cancel()
			return res, nil
		}
		failures = append(failures, res)
	}

	best := selectPrimaryProbeFailure(failures)
	return best, best.Err
}

func selectPrimaryProbeFailure(failures []ProbeResult) ProbeResult {
	if len(failures) == 0 {
		return ProbeResult{Err: context.DeadlineExceeded}
	}
	best := failures[0]
	bestScore := probeFailurePriority(best)
	for _, f := range failures[1:] {
		if sc := probeFailurePriority(f); sc > bestScore {
			best = f
			bestScore = sc
		}
	}
	return best
}

func probeFailurePriority(r ProbeResult) int {
	if r.Err == nil {
		return 0
	}
	if IsClockSkewTLSError(r.Err) {
		return 400
	}
	if r.StatusCode == http.StatusProxyAuthRequired {
		return 300
	}
	if r.StatusCode >= 400 {
		return 200
	}
	if !errors.Is(r.Err, context.DeadlineExceeded) && !errors.Is(r.Err, context.Canceled) {
		return 100
	}
	return 10
}

// RankMirrors concurrently probes candidate mirrors within a bounded budget and returns
// reachable mirrors ordered by ascending latency, followed by unfinished/failed mirrors
// in their original relative order.
func RankMirrors(
	ctx context.Context,
	client *http.Client,
	candidates []string,
	buildProbeURL func(base string) string,
	opts RankOptions,
) []string {
	if ctx == nil {
		ctx = context.Background()
	}
	clean := cleanMirrorList(candidates)
	if len(clean) <= 1 {
		return clean
	}

	useCache := shouldUseMirrorCache(client, opts.CacheKey)
	cacheKey := ""
	var warmFallback []string
	if useCache {
		cacheKey = mirrorPoolCacheKey(opts.CacheKey, clean)
		now := time.Now()
		mirrorRankCacheMu.RLock()
		entry, ok := mirrorRankCache[cacheKey]
		mirrorRankCacheMu.RUnlock()
		if ok && now.Before(entry.expiresAt) && len(entry.ranked) == len(clean) {
			if entry.authoritative {
				return append([]string(nil), entry.ranked...)
			}
			warmFallback = append([]string(nil), entry.ranked...)
		}
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultMirrorRankTimeout
	}
	graceWindow := opts.GraceWindow
	if graceWindow <= 0 {
		graceWindow = DefaultMirrorRankGraceWindow
	}
	if graceWindow > timeout {
		graceWindow = timeout
	}
	ttl := opts.CacheTTL
	if ttl <= 0 {
		ttl = DefaultMirrorRankCacheTTL
	}

	if client == nil {
		client = NewHTTPClient(0, ResolveProxy(ctx))
		defer client.CloseIdleConnections()
	}

	rankCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	type indexedProbe struct {
		idx int
		res ProbeResult
	}
	ch := make(chan indexedProbe, len(clean))
	for i, base := range clean {
		probeTarget := base
		if buildProbeURL != nil {
			if built := strings.TrimSpace(buildProbeURL(base)); built != "" {
				probeTarget = built
			}
		}
		go func(index int, target string) {
			ch <- indexedProbe{
				idx: index,
				res: ProbeURL(rankCtx, client, target),
			}
		}(i, probeTarget)
	}

	type okItem struct {
		idx     int
		base    string
		latency time.Duration
	}
	var (
		reachable   []okItem
		reachableAt = make([]bool, len(clean))
		received    int
		graceTimer  *time.Timer
		graceCh     <-chan time.Time
	)
	defer func() {
		if graceTimer != nil {
			graceTimer.Stop()
		}
	}()

collect:
	for received < len(clean) {
		select {
		case item := <-ch:
			received++
			if item.res.Err == nil {
				reachableAt[item.idx] = true
				reachable = append(reachable, okItem{
					idx:     item.idx,
					base:    clean[item.idx],
					latency: item.res.Latency,
				})
				if graceTimer == nil && received < len(clean) {
					graceTimer = time.NewTimer(graceWindow)
					graceCh = graceTimer.C
				}
			}
		case <-graceCh:
			cancel()
			break collect
		case <-rankCtx.Done():
			break collect
		}
	}
	cancel()

	if len(reachable) == 0 {
		if len(warmFallback) == len(clean) {
			return warmFallback
		}
		return clean
	}

	sort.Slice(reachable, func(i, j int) bool {
		if reachable[i].latency == reachable[j].latency {
			return reachable[i].idx < reachable[j].idx
		}
		return reachable[i].latency < reachable[j].latency
	})

	ordered := make([]string, 0, len(clean))
	for _, item := range reachable {
		ordered = append(ordered, item.base)
	}
	for i, base := range clean {
		if !reachableAt[i] {
			ordered = append(ordered, base)
		}
	}

	if useCache {
		mirrorRankCacheMu.Lock()
		mirrorRankCache[cacheKey] = mirrorRankCacheEntry{
			ranked:        append([]string(nil), ordered...),
			expiresAt:     time.Now().Add(ttl),
			authoritative: true,
		}
		mirrorRankCacheMu.Unlock()
	}

	return ordered
}
