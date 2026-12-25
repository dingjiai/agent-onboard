package install

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	// MaxMacAppArchiveBytes caps macOS desktop app archive downloads at 2 GiB.
	MaxMacAppArchiveBytes int64 = 2 << 30
	// MaxMacAppUncompressedBytes caps total uncompressed zip entries at 6 GiB (anti-zip-bomb).
	MaxMacAppUncompressedBytes int64 = 6 << 30
	// MaxMacAppZipEntries caps zip entry count to prevent inode-exhaustion archives.
	MaxMacAppZipEntries          = 100_000
	maxMacAppcastBytes     int64 = 2 << 20
	maxMacZipSymlinkTarget       = 4096
)

// extractMacAppFn is a package-level extraction seam so non-darwin unit tests can
// inject a pure-Go extractor while production non-darwin builds stay fail-closed.
var extractMacAppFn = extractMacAppArchive

// MacAppRelease describes a parsed Sparkle appcast release entry for a macOS .app target.
type MacAppRelease struct {
	Version          string
	BuildVersion     string
	DownloadURL      string
	MinSystemVersion string
	Length           int64
}

// MacAppInstallOptions configures rootless macOS .app installation or managed upgrade.
type MacAppInstallOptions struct {
	Spec               catalog.ComponentSpec
	AppHome            string
	UserHome           string
	TargetArch         string
	OSVersion          string
	AppcastURLOverride string
	ExistingManagedDir string
	PrefetchedRelease  *MacAppRelease
	HTTPClient         *http.Client
	Progress           download.ProgressFunc
}

// MacAppInstallResult summarizes a completed macOS .app installation.
type MacAppInstallResult struct {
	Version      string
	BuildVersion string
	BundleID     string
	InstallDir   string
	Channel      string
}

type sparkleRSS struct {
	Items []sparkleItem `xml:"channel>item"`
}

type sparkleItem struct {
	Title                string           `xml:"title"`
	Channel              string           `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle channel"`
	Version              string           `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle version"`
	ShortVersion         string           `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle shortVersionString"`
	MinSystemVersion     string           `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle minimumSystemVersion"`
	HardwareRequirements string           `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle hardwareRequirements"`
	Enclosures           []sparkleEnclose `xml:"enclosure"`
}

type sparkleEnclose struct {
	URL          string `xml:"url,attr"`
	Length       int64  `xml:"length,attr"`
	Version      string `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle version,attr"`
	ShortVersion string `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle shortVersionString,attr"`
	OS           string `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle os,attr"`
}

// ParseSparkleAppcast parses a Sparkle 2 appcast.xml and returns the newest stable release
// matching wantArch, reading direct <item><enclosure> entries only (ignoring nested deltas
// and non-empty <sparkle:channel> beta/canary items).
func ParseSparkleAppcast(data []byte, wantArch string) (MacAppRelease, error) {
	arch := strings.ToLower(strings.TrimSpace(wantArch))
	if arch == "" {
		arch = "arm64"
	}
	var feed sparkleRSS
	if err := xml.Unmarshal(data, &feed); err != nil {
		return MacAppRelease{}, fmt.Errorf(i18n.T("解析 macOS 应用更新清单失败：%w", "failed to parse macOS appcast: %w"), err)
	}
	var (
		best    MacAppRelease
		hasBest bool
	)
	for _, it := range feed.Items {
		// Sparkle 2 spec: non-empty <sparkle:channel> belongs to non-default channels (e.g. beta).
		if strings.TrimSpace(it.Channel) != "" {
			continue
		}
		hw := strings.ToLower(strings.TrimSpace(it.HardwareRequirements))
		if hw != "" && hw != arch && !strings.Contains(hw, arch) {
			continue
		}
		for _, enc := range it.Enclosures {
			dlURL := strings.TrimSpace(enc.URL)
			if dlURL == "" || strings.HasSuffix(strings.ToLower(dlURL), ".delta") {
				continue
			}
			if osAttr := strings.ToLower(strings.TrimSpace(enc.OS)); osAttr != "" && osAttr != "macos" && osAttr != "darwin" {
				continue
			}
			if enc.Length > MaxMacAppArchiveBytes {
				return MacAppRelease{}, fmt.Errorf(i18n.T("安装包体积超出安全上限（%d 字节）", "archive size exceeds safety limit (%d bytes)"), enc.Length)
			}
			shortVer := strings.TrimSpace(it.ShortVersion)
			if shortVer == "" {
				shortVer = strings.TrimSpace(enc.ShortVersion)
			}
			if shortVer == "" {
				shortVer = strings.TrimSpace(it.Title)
			}
			buildVer := strings.TrimSpace(it.Version)
			if buildVer == "" {
				buildVer = strings.TrimSpace(enc.Version)
			}
			if shortVer == "" && buildVer == "" {
				continue
			}
			cand := MacAppRelease{
				Version:          catalog.NormalizeVersion(shortVer),
				BuildVersion:     buildVer,
				DownloadURL:      dlURL,
				MinSystemVersion: strings.TrimSpace(it.MinSystemVersion),
				Length:           enc.Length,
			}
			if !hasBest || EvaluateMacAppUpdate(best.Version, best.BuildVersion, cand.Version, cand.BuildVersion) {
				best = cand
				hasBest = true
			}
		}
	}
	if !hasBest {
		return MacAppRelease{}, errors.New(i18n.T("macOS 应用更新清单中未找到适用于当前架构的安装包", "no macOS app release found for this architecture in appcast"))
	}
	return best, nil
}

// EvaluateMacAppUpdate reports whether latestVer/latestBuild is newer than curVer/curBuild.
// Supports both integer and dot-separated CFBundleVersion strings.
func EvaluateMacAppUpdate(curVer, curBuild, latestVer, latestBuild string) bool {
	cv := catalog.NormalizeVersion(curVer)
	lv := catalog.NormalizeVersion(latestVer)
	if lv != "" && cv != "" {
		if catalog.IsUpdateAvailable(cv, lv) {
			return true
		}
		if catalog.IsUpdateAvailable(lv, cv) {
			return false
		}
	} else if lv != "" && cv == "" {
		return true
	}
	if cmp, ok := detect.CompareDotVersion(curBuild, latestBuild); ok {
		return cmp < 0
	}
	return false
}

func isLoopbackMacAppHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "localhost" {
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return addr.Unmap().IsLoopback()
	}
	return false
}

// IsLoopbackMacAppURL reports whether raw points to a loopback host (localhost, 127.0.0.0/8, ::1, IPv4-mapped IPv6 loopback).
func IsLoopbackMacAppURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return isLoopbackMacAppHost(u.Hostname())
}

// DeriveAllowedHostSuffix derives the official vendor host suffix (last two DNS labels,
// e.g. "oaistatic.com") from a spec's default AppcastURL.
func DeriveAllowedHostSuffix(appcastURL string) string {
	u, err := url.Parse(strings.TrimSpace(appcastURL))
	if err != nil {
		return ""
	}
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "" {
		return ""
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return host
	}
	parts := strings.Split(host, ".")
	if len(parts) < 2 {
		return host
	}
	return parts[len(parts)-2] + "." + parts[len(parts)-1]
}

// ValidateMacAppURL enforces HTTPS-only transport and vendor host suffix pinning for official feeds,
// while permitting strict loopback http:// only when custom override mode is explicitly active.
func ValidateMacAppURL(raw, allowedHostSuffix string, allowCustomHost bool) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || strings.TrimSpace(u.Host) == "" || u.User != nil || u.Opaque != "" {
		return fmt.Errorf(i18n.T("无效的 macOS 应用下载地址：%q", "invalid macOS app URL: %q"), raw)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if scheme == "http" {
		if allowCustomHost && isLoopbackMacAppHost(host) {
			return nil
		}
		return fmt.Errorf(i18n.T("拒绝非 HTTPS 的 macOS 应用下载地址：%q", "refusing non-HTTPS macOS app URL: %q"), raw)
	}
	if scheme != "https" {
		return fmt.Errorf(i18n.T("不支持的协议方案：%q", "unsupported URL scheme: %q"), raw)
	}
	suffix := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(allowedHostSuffix), "."))
	if !allowCustomHost && suffix != "" && host != suffix && !strings.HasSuffix(host, "."+suffix) {
		return fmt.Errorf(i18n.T("拒绝非官方域名的下载地址：%q", "refusing untrusted download host: %q"), raw)
	}
	return nil
}

type maxBytesBody struct {
	rc        io.ReadCloser
	remaining int64
	limit     int64
}

func (m *maxBytesBody) Read(p []byte) (int, error) {
	if m.remaining <= 0 {
		var probe [1]byte
		n, err := m.rc.Read(probe[:])
		if n > 0 {
			return 0, fmt.Errorf(i18n.T("下载流体积超出安全上限（%d 字节）", "download stream exceeds safety limit (%d bytes)"), m.limit)
		}
		if err != nil {
			return 0, err
		}
		return 0, io.EOF
	}
	if int64(len(p)) > m.remaining {
		p = p[:m.remaining]
	}
	n, err := m.rc.Read(p)
	m.remaining -= int64(n)
	return n, err
}

func (m *maxBytesBody) Close() error { return m.rc.Close() }

type macAppGuardedTransport struct {
	base     http.RoundTripper
	maxBytes int64
	mu       sync.Mutex
	finalURL string
}

func (t *macAppGuardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt := t.base
	if rt == nil {
		if def := download.DefaultHTTPClient(); def != nil && def.Transport != nil {
			rt = def.Transport
		} else {
			rt = http.DefaultTransport
		}
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	if req.URL != nil {
		t.finalURL = req.URL.String()
	}
	t.mu.Unlock()
	if t.maxBytes > 0 {
		if resp.ContentLength > t.maxBytes {
			_ = resp.Body.Close()
			return nil, fmt.Errorf(i18n.T("远端文件体积超出安全上限（%d 字节）", "remote archive exceeds safety limit (%d bytes)"), resp.ContentLength)
		}
		resp.Body = &maxBytesBody{rc: resp.Body, remaining: t.maxBytes, limit: t.maxBytes}
	}
	return resp, nil
}

func (t *macAppGuardedTransport) lastURL() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.finalURL
}

// wrapMacAppHTTPClient enforces URL policy on every hop, blocks cross-boundary redirects
// (public -> loopback SSRF AND loopback -> public codesign bypass), tracks the final URL,
// and caps streamed response bytes when maxBytes > 0.
func wrapMacAppHTTPClient(base *http.Client, initialURL, allowedHostSuffix string, allowCustomHost bool, maxBytes int64) (*http.Client, *macAppGuardedTransport) {
	c := http.Client{Timeout: 0}
	if base != nil {
		c = *base
	}
	startLoopback := IsLoopbackMacAppURL(initialURL)
	tr := &macAppGuardedTransport{base: c.Transport, maxBytes: maxBytes, finalURL: initialURL}
	c.Transport = tr
	prevRedirect := c.CheckRedirect
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		target := req.URL.String()
		if err := ValidateMacAppURL(target, allowedHostSuffix, allowCustomHost); err != nil {
			return err
		}
		targetLoopback := IsLoopbackMacAppURL(target)
		if !startLoopback && targetLoopback {
			return errors.New(i18n.T("拒绝公网地址重定向到本机回环地址", "refusing redirect from public URL to loopback host"))
		}
		if startLoopback && !targetLoopback {
			return errors.New(i18n.T("拒绝本机回环测试地址重定向到外部域名", "refusing redirect from loopback URL to external host"))
		}
		if prevRedirect != nil {
			return prevRedirect(req, via)
		}
		return nil
	}
	return &c, tr
}

func resolveMacAppcastOverride(spec catalog.ComponentSpec, explicit string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	if spec.MacApp != nil {
		if envKey := strings.TrimSpace(spec.MacApp.URLOverrideEnv); envKey != "" {
			return strings.TrimSpace(os.Getenv(envKey))
		}
	}
	return ""
}

// FetchLatestMacApp fetches and validates a Sparkle appcast.xml described by spec.
func FetchLatestMacApp(ctx context.Context, client *http.Client, spec catalog.ComponentSpec, appcastOverride, targetArch string) (MacAppRelease, error) {
	if spec.MacApp == nil {
		return MacAppRelease{}, fmt.Errorf("component %q has no macOS app metadata", spec.ID)
	}
	override := resolveMacAppcastOverride(spec, appcastOverride)
	custom := override != ""
	appcastURL := override
	if !custom {
		appcastURL = strings.TrimSpace(spec.MacApp.AppcastURL)
	}
	allowedSuffix := DeriveAllowedHostSuffix(spec.MacApp.AppcastURL)
	if err := ValidateMacAppURL(appcastURL, allowedSuffix, custom); err != nil {
		return MacAppRelease{}, err
	}
	guarded, _ := wrapMacAppHTTPClient(client, appcastURL, allowedSuffix, custom, maxMacAppcastBytes)
	body, err := download.FetchBytesFromMirrors(ctx, []string{appcastURL}, download.FetchBytesOptions{
		Client:   guarded,
		MaxBytes: maxMacAppcastBytes,
		Timeout:  15 * time.Second,
	})
	if err != nil {
		return MacAppRelease{}, err
	}
	rel, err := ParseSparkleAppcast(body, targetArch)
	if err != nil {
		return MacAppRelease{}, err
	}
	if err := ValidateMacAppURL(rel.DownloadURL, allowedSuffix, custom); err != nil {
		return MacAppRelease{}, err
	}
	if !IsLoopbackMacAppURL(appcastURL) && IsLoopbackMacAppURL(rel.DownloadURL) {
		return MacAppRelease{}, errors.New(i18n.T("拒绝远端清单指向本机回环地址", "refusing remote appcast pointing to loopback URL"))
	}
	if IsLoopbackMacAppURL(appcastURL) && !IsLoopbackMacAppURL(rel.DownloadURL) {
		return MacAppRelease{}, errors.New(i18n.T("拒绝本机回环清单指向外部下载地址", "refusing loopback appcast pointing to external download URL"))
	}
	return rel, nil
}

// ScanMacAppZipSafety pre-scans a zip archive BEFORE extraction to block:
//  1. path traversal (including mid-path ".." before path.Clean), absolute paths, special file modes,
//     excessive entry counts (> MaxMacAppZipEntries), and zip bombs (> MaxMacAppUncompressedBytes),
//  2. case-insensitive APFS path collisions and top-level .app symlinks,
//  3. S_IFLNK symlink entries escaping <topApp>/ (including targeting "." / stageRoot),
//  4. chained symlink traversal (case-insensitive) where any zip entry traverses through an ancestor symlink.
func ScanMacAppZipSafety(zipPath string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf(i18n.T("打开安装包失败：%w", "failed to open archive: %w"), err)
	}
	defer zr.Close()

	if len(zr.File) > MaxMacAppZipEntries {
		return fmt.Errorf(i18n.T("安装包文件条目过多（%d，上限 %d）", "archive contains too many entries (%d > %d)"), len(zr.File), MaxMacAppZipEntries)
	}

	const forbiddenModes = os.ModeDevice | os.ModeCharDevice | os.ModeNamedPipe | os.ModeSocket | os.ModeSetuid | os.ModeSetgid

	var (
		totalUncompressed uint64
		actualTotal       int64
		topApp            string
		entries           = make([]string, 0, len(zr.File))
		seenCase          = make(map[string]string, len(zr.File))
		symlinks          = map[string]struct{}{}
		symlinkTargets    = map[string]string{}
	)

	for _, f := range zr.File {
		rawName := f.Name
		if rawName == "" || strings.ContainsRune(rawName, 0) || strings.ContainsRune(rawName, '\\') || strings.HasPrefix(rawName, "/") {
			return fmt.Errorf(i18n.T("安装包包含非法路径条目：%q", "archive contains unsafe path entry: %q"), rawName)
		}
		if slices.Contains(strings.Split(rawName, "/"), "..") {
			return fmt.Errorf(i18n.T("安装包包含路径穿越条目：%q", "archive contains path traversal entry: %q"), rawName)
		}
		if f.Mode()&forbiddenModes != 0 {
			return fmt.Errorf(i18n.T("安装包包含非法特殊文件条目：%q", "archive contains forbidden special file mode: %q"), rawName)
		}
		cleaned := path.Clean(rawName)
		if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
			return fmt.Errorf(i18n.T("安装包包含路径穿越条目：%q", "archive contains path traversal entry: %q"), rawName)
		}
		if f.UncompressedSize64 > uint64(MaxMacAppUncompressedBytes) || totalUncompressed > uint64(MaxMacAppUncompressedBytes)-f.UncompressedSize64 {
			return fmt.Errorf(i18n.T("安装包解压总体积超出安全上限（%d 字节）", "archive uncompressed size exceeds safety limit (%d bytes)"), MaxMacAppUncompressedBytes)
		}
		totalUncompressed += f.UncompressedSize64
		if !f.FileInfo().IsDir() {
			rc, oErr := f.Open()
			if oErr != nil {
				return fmt.Errorf(i18n.T("读取安装包条目失败：%w", "failed to read archive entry: %w"), oErr)
			}
			remaining := MaxMacAppUncompressedBytes - actualTotal
			n, cErr := io.Copy(io.Discard, io.LimitReader(rc, remaining+1))
			_ = rc.Close()
			if cErr != nil {
				return fmt.Errorf(i18n.T("校验安装包条目体积失败：%w", "failed to verify archive entry size: %w"), cErr)
			}
			if n > remaining {
				return fmt.Errorf(i18n.T("安装包解压总体积超出安全上限（%d 字节）", "archive uncompressed size exceeds safety limit (%d bytes)"), MaxMacAppUncompressedBytes)
			}
			actualTotal += n
		}

		lower := strings.ToLower(cleaned)
		if prev, dup := seenCase[lower]; dup {
			if prev != cleaned {
				return fmt.Errorf(i18n.T("安装包包含大小写冲突条目：%q 与 %q", "archive contains case-colliding entries: %q and %q"), prev, cleaned)
			}
			return fmt.Errorf(i18n.T("安装包包含重复条目：%q", "archive contains duplicate entry: %q"), cleaned)
		}
		seenCase[lower] = cleaned

		topSeg, _, _ := strings.Cut(cleaned, "/")
		if topSeg != "__MACOSX" && !strings.HasPrefix(topSeg, ".") && strings.HasSuffix(strings.ToLower(topSeg), ".app") {
			if topApp == "" {
				topApp = topSeg
			} else if !strings.EqualFold(topApp, topSeg) {
				return errors.New(i18n.T("安装包包含多个顶层 .app 目录，已拒绝", "archive contains multiple top-level .app bundles"))
			}
		}
		entries = append(entries, cleaned)
		if f.Mode()&os.ModeSymlink != 0 {
			symlinks[lower] = struct{}{}
		}
	}
	if topApp == "" {
		return errors.New(i18n.T("安装包内未找到顶层 .app 目录", "archive does not contain a top-level .app bundle"))
	}
	topAppLower := strings.ToLower(topApp)
	if _, topIsSym := symlinks[topAppLower]; topIsSym {
		return fmt.Errorf(i18n.T("安装包顶层 .app 不能为软链：%q", "archive top-level .app must not be a symlink: %q"), topApp)
	}

	// Verify every symlink resolves strictly inside <topApp>/ (never "." / stageRoot).
	for _, f := range zr.File {
		if f.Mode()&os.ModeSymlink == 0 {
			continue
		}
		cleaned := path.Clean(f.Name)
		cleanedLower := strings.ToLower(cleaned)
		if !strings.HasPrefix(cleanedLower, topAppLower+"/") {
			return fmt.Errorf(i18n.T("安装包包含位于 .app 目录之外的软链：%q", "archive contains symlink outside .app bundle: %q"), f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf(i18n.T("读取安装包软链条目失败：%w", "failed to read archive symlink entry: %w"), err)
		}
		targetBytes, rErr := io.ReadAll(io.LimitReader(rc, maxMacZipSymlinkTarget+1))
		_ = rc.Close()
		if rErr != nil {
			return rErr
		}
		if len(targetBytes) > maxMacZipSymlinkTarget {
			return fmt.Errorf(i18n.T("安装包软链目标过长：%q", "archive symlink target too long: %q"), f.Name)
		}
		target := strings.TrimSpace(string(targetBytes))
		if target == "" || strings.ContainsRune(target, 0) || strings.HasPrefix(target, "/") || strings.ContainsRune(target, '\\') {
			return fmt.Errorf(i18n.T("安装包包含非法绝对软链：%q -> %q", "archive contains unsafe absolute symlink: %q -> %q"), f.Name, target)
		}
		resolved := path.Clean(path.Join(path.Dir(cleaned), target))
		resolvedLower := strings.ToLower(resolved)
		if resolvedLower != topAppLower && !strings.HasPrefix(resolvedLower, topAppLower+"/") {
			return fmt.Errorf(i18n.T("安装包软链目标越界逃逸：%q -> %q", "archive symlink escapes .app bundle: %q -> %q"), f.Name, target)
		}
		relFromApp := strings.TrimPrefix(cleanedLower, topAppLower+"/")
		symlinkTargets[relFromApp] = target
	}

	// Verify chained symlink hops stay strictly inside <topApp>/.
	for relFromApp, target := range symlinkTargets {
		if err := verifyMacAppSymlinkChain(relFromApp, target, func(rel string) (string, bool) {
			t, ok := symlinkTargets[strings.ToLower(rel)]
			return t, ok
		}); err != nil {
			return fmt.Errorf(i18n.T("安装包软链链式解析越界：%q -> %q（%w）", "archive symlink chain escapes .app bundle: %q -> %q (%w)"), relFromApp, target, err)
		}
	}

	// Block chained symlink traversal (case-insensitive for APFS): no entry may have an ancestor path that is a symlink.
	if len(symlinks) > 0 {
		for _, entry := range entries {
			for anc := path.Dir(entry); anc != "." && anc != "/"; anc = path.Dir(anc) {
				if _, isSym := symlinks[strings.ToLower(anc)]; isSym {
					return fmt.Errorf(i18n.T("安装包包含穿越软链目录的危险条目：%q（命中软链 %q）", "archive entry traverses through symlink directory: %q (via %q)"), entry, anc)
				}
			}
		}
	}
	return nil
}

func verifyMacAppSymlinkChain(startRel, target string, lookup func(rel string) (string, bool)) error {
	var curParts []string
	if dir := path.Dir(startRel); dir != "." && dir != "/" && dir != "" {
		curParts = strings.Split(dir, "/")
	}
	queue := strings.Split(target, "/")
	hops := 0
	for steps := 0; len(queue) > 0; steps++ {
		if steps > 4096 || len(queue) > 4096 {
			return errors.New("symlink expansion exceeded safety limit")
		}
		seg := queue[0]
		queue = queue[1:]
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			if len(curParts) == 0 {
				return errors.New("escapes bundle root")
			}
			curParts = curParts[:len(curParts)-1]
			continue
		}
		rel := seg
		if len(curParts) > 0 {
			rel = strings.Join(curParts, "/") + "/" + seg
		}
		if nextTarget, isSym := lookup(rel); isSym {
			hops++
			if hops > 40 {
				return errors.New("symlink chain exceeds maximum depth")
			}
			nt := strings.TrimSpace(nextTarget)
			if nt == "" || strings.ContainsRune(nt, 0) || strings.HasPrefix(nt, "/") || strings.ContainsRune(nt, '\\') {
				return fmt.Errorf("unsafe chained symlink target %q", nextTarget)
			}
			queue = append(strings.Split(nt, "/"), queue...)
			continue
		}
		curParts = append(curParts, seg)
	}
	return nil
}

// VerifyExtractedMacAppSymlinks walks an extracted .app bundle and confirms no symlink escapes bundleRoot.
func VerifyExtractedMacAppSymlinks(bundleRoot string) error {
	cleanRoot := filepath.Clean(bundleRoot)
	return filepath.WalkDir(cleanRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink == 0 {
			return nil
		}
		target, lErr := os.Readlink(p)
		if lErr != nil {
			return lErr
		}
		if strings.TrimSpace(target) == "" || strings.ContainsRune(target, 0) || filepath.IsAbs(target) || strings.HasPrefix(target, "/") || strings.ContainsRune(target, '\\') {
			return fmt.Errorf(i18n.T("解压后的应用包含绝对软链：%s -> %s", "extracted app contains absolute symlink: %s -> %s"), p, target)
		}
		relStart, rErr := filepath.Rel(cleanRoot, p)
		if rErr != nil || relStart == ".." || strings.HasPrefix(relStart, ".."+string(filepath.Separator)) {
			return fmt.Errorf(i18n.T("解压后的应用软链越界：%s -> %s", "extracted app symlink escapes bundle root: %s -> %s"), p, target)
		}
		if err := verifyMacAppSymlinkChain(filepath.ToSlash(relStart), target, func(rel string) (string, bool) {
			cand := filepath.Join(cleanRoot, filepath.FromSlash(rel))
			info, sErr := os.Lstat(cand)
			if sErr != nil || info.Mode()&os.ModeSymlink == 0 {
				return "", false
			}
			nt, rdErr := os.Readlink(cand)
			if rdErr != nil {
				return "", false
			}
			return nt, true
		}); err != nil {
			return fmt.Errorf(i18n.T("解压后的应用软链越界：%s -> %s（%w）", "extracted app symlink escapes bundle root: %s -> %s (%w)"), p, target, err)
		}
		return nil
	})
}

// BuildCodesignRequirement constructs an Apple TN3127 designated requirement string
// pinning Apple's Developer ID trust anchor, bundle identifier, and TeamIdentifier.
func BuildCodesignRequirement(bundleID, teamID string) (string, error) {
	id := strings.TrimSpace(bundleID)
	team := strings.TrimSpace(teamID)
	if id == "" || !isSafeCodesignToken(id, true) {
		return "", fmt.Errorf("invalid codesign bundle identifier: %q", bundleID)
	}
	if len(team) != 10 || !isSafeCodesignToken(team, false) {
		return "", fmt.Errorf("invalid codesign team identifier: %q", teamID)
	}
	return fmt.Sprintf(
		`anchor apple generic and identifier "%s" and certificate 1[field.1.2.840.113635.100.6.2.6] exists and certificate leaf[field.1.2.840.113635.100.6.1.13] exists and certificate leaf[subject.OU] = "%s"`,
		id, team,
	), nil
}

func isSafeCodesignToken(s string, allowDots bool) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if allowDots {
			ok = ok || c == '.' || c == '-' || c == '_'
		}
		if !ok {
			return false
		}
	}
	return len(s) > 0
}

func macAppDisplayName(spec catalog.ComponentSpec) string {
	if s := strings.TrimSpace(spec.DisplayName); s != "" {
		return s
	}
	if s := strings.TrimSpace(spec.ID); s != "" {
		return s
	}
	return "macOS App"
}

func validateMacAppBundleNotRunning(dest, displayName string) error {
	if detect.IsMacAppBundleRunning(dest) {
		return &ui.UserError{
			Title: i18n.Tf("检测到 %s 正在运行，请先退出后再继续", "%s is currently running; quit it before continuing", displayName),
			Cause: i18n.T("更新或覆盖正在运行的 macOS 应用会导致进程异常或文件损坏。", "Replacing a running macOS .app bundle can corrupt open app files."),
			Fix:   []string{i18n.Tf("请切换到 %s 并按 ⌘Q 完全退出（确认程序坞无运行小圆点），然后重试。", "Quit %s completely with ⌘Q (no running dot in Dock), then retry.", displayName)},
		}
	}
	return nil
}

// replaceMacAppAtomically swaps stagedApp into dest using a hidden dot-prefixed backup
// (.Codex.app.old-<ts>) so Finder and Spotlight never surface a stray backup bundle.
func replaceMacAppAtomically(stagedApp, dest string) error {
	parent := filepath.Dir(dest)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	oldBackup := filepath.Join(parent, fmt.Sprintf(".%s.old-%d", filepath.Base(dest), time.Now().UnixNano()))
	hadExisting := false
	if _, err := os.Lstat(dest); err == nil {
		hadExisting = true
		if err := fsutil.RenameWithRetry(dest, oldBackup); err != nil {
			_ = fsutil.RemoveAllWithRetry(stagedApp)
			return fmt.Errorf(i18n.T("备份现有应用失败：%w", "failed to back up existing app bundle: %w"), err)
		}
	}
	if err := fsutil.RenameWithRetry(stagedApp, dest); err != nil {
		if hadExisting {
			_ = fsutil.RenameWithRetry(oldBackup, dest)
		}
		_ = fsutil.RemoveAllWithRetry(stagedApp)
		return err
	}
	if hadExisting {
		_ = fsutil.RemoveAllWithRetry(oldBackup)
	}
	return nil
}

// InstallMacApp downloads, verifies (streaming byte cap, chained-symlink Zip-Slip scan,
// Info.plist BundleID match, and Apple TN3127 codesign -R trust-anchor pinning on non-loopback
// final URLs), and atomically installs or updates the macOS desktop app described by opts.Spec.
func InstallMacApp(ctx context.Context, opts MacAppInstallOptions) (MacAppInstallResult, error) {
	spec := opts.Spec
	if spec.MacApp == nil {
		return MacAppInstallResult{}, fmt.Errorf("incomplete macOS app metadata for component %q", spec.ID)
	}
	displayName := macAppDisplayName(spec)
	matchOpts := detect.MacAppMatchOptionsFromSpec(spec)
	if strings.TrimSpace(matchOpts.BundleID) == "" || len(matchOpts.AppNames) == 0 {
		return MacAppInstallResult{}, fmt.Errorf("incomplete macOS app metadata for component %q", spec.ID)
	}

	arch := strings.ToLower(strings.TrimSpace(opts.TargetArch))
	if arch == "" {
		arch = "arm64"
	}
	if !spec.SupportsTarget("darwin", arch) {
		return MacAppInstallResult{}, &ui.UserError{
			Title: i18n.Tf("macOS 版 %s 仅支持 Apple Silicon（arm64）", "%s on macOS requires Apple Silicon (arm64)", displayName),
			Cause: i18n.Tf("当前 Mac 架构为 %s，官方桌面端暂不支持该架构。", "Current Mac architecture is %s, which is not supported by this desktop app.", arch),
			Fix:   []string{i18n.T("请改用对应的命令行 CLI 版本。", "Use the corresponding terminal CLI version instead.")},
		}
	}

	userHome := strings.TrimSpace(opts.UserHome)
	if userHome == "" {
		h, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(h) == "" {
			return MacAppInstallResult{}, fmt.Errorf(i18n.T("无法定位用户主目录：%w", "failed to resolve user home directory: %w"), err)
		}
		userHome = h
	}
	dest := strings.TrimSpace(opts.ExistingManagedDir)
	isFreshInstall := dest == ""
	if isFreshInstall {
		dest = filepath.Join(userHome, "Applications", matchOpts.AppNames[0])
	}
	dest = filepath.Clean(dest)

	// Refuse to silently overwrite an unrelated bundle/file occupying ~/Applications/<AppName>.
	if isFreshInstall {
		if _, statErr := os.Lstat(dest); statErr == nil {
			return MacAppInstallResult{}, &ui.UserError{
				Title: i18n.Tf("目标位置已存在其他文件或应用，已中止安装 %s", "Destination already occupied; refusing to overwrite while installing %s", displayName),
				Cause: i18n.Tf("路径 %s 已存在非本工具托管的文件或应用，为防止误覆盖已停止。", "Path %s already exists and is not managed by agent-onboard.", dest),
				Fix:   []string{i18n.Tf("请先确认并移走 %s，再重新运行安装。", "Inspect or move %s first, then re-run install.", dest)},
			}
		}
	}

	if err := validateMacAppBundleNotRunning(dest, displayName); err != nil {
		return MacAppInstallResult{}, err
	}

	var (
		rel MacAppRelease
		err error
	)
	if opts.PrefetchedRelease != nil {
		rel = *opts.PrefetchedRelease
	} else {
		rel, err = FetchLatestMacApp(ctx, opts.HTTPClient, spec, opts.AppcastURLOverride, arch)
		if err != nil {
			return MacAppInstallResult{}, err
		}
	}

	minVer := strings.TrimSpace(rel.MinSystemVersion)
	if minVer == "" {
		minVer = strings.TrimSpace(spec.MacApp.MinVersion)
	}
	if curOS := strings.TrimSpace(opts.OSVersion); curOS != "" && minVer != "" {
		if cmp, ok := detect.CompareDotVersion(curOS, minVer); ok && cmp < 0 {
			return MacAppInstallResult{}, &ui.UserError{
				Title: i18n.Tf("当前 macOS 版本过低，无法安装 %s（需 macOS %s 及以上）", "macOS version is too old for %s (requires macOS %s+)", displayName, minVer),
				Cause: i18n.Tf("当前检测到 macOS %s，低于官方安装包要求的最低系统版本 %s。", "Detected macOS %s, which is below the minimum required version %s.", curOS, minVer),
				Fix:   []string{i18n.Tf("请升级 macOS 至 %s 或更新版本，或改用对应的终端 CLI 版本。", "Upgrade macOS to %s+ or use the corresponding terminal CLI.", minVer)},
			}
		}
	}

	compSlug := strings.TrimSpace(spec.ID)
	if compSlug == "" {
		compSlug = "macapp"
	}
	cacheDir := filepath.Join(strings.TrimSpace(opts.AppHome), "cache", compSlug)
	if strings.TrimSpace(opts.AppHome) == "" {
		cacheDir = filepath.Join(os.TempDir(), "agent-onboard-"+compSlug)
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return MacAppInstallResult{}, err
	}
	appsDir := filepath.Dir(dest)
	sweepStaleMacAppArtifacts(cacheDir, appsDir, compSlug)
	zipPath := filepath.Join(cacheDir, fmt.Sprintf("%s-%d.zip", compSlug, time.Now().UnixNano()))
	defer func() {
		_ = os.Remove(zipPath)
		_ = os.Remove(zipPath + ".part")
	}()

	custom := resolveMacAppcastOverride(spec, opts.AppcastURLOverride) != ""
	allowedSuffix := DeriveAllowedHostSuffix(spec.MacApp.AppcastURL)
	if err := ValidateMacAppURL(rel.DownloadURL, allowedSuffix, custom); err != nil {
		return MacAppInstallResult{}, err
	}
	dlClient, tr := wrapMacAppHTTPClient(opts.HTTPClient, rel.DownloadURL, allowedSuffix, custom, MaxMacAppArchiveBytes)
	if err := download.FetchFile(ctx, download.Options{
		URL:        rel.DownloadURL,
		DestPath:   zipPath,
		SkipSHA256: true,
		HTTPClient: dlClient,
		Progress:   opts.Progress,
	}); err != nil {
		return MacAppInstallResult{}, err
	}
	fi, sErr := os.Stat(zipPath)
	if sErr != nil {
		return MacAppInstallResult{}, sErr
	}
	if fi.Size() <= 0 || fi.Size() > MaxMacAppArchiveBytes {
		return MacAppInstallResult{}, fmt.Errorf(i18n.T("下载的 macOS 安装包体积异常（%d 字节）", "downloaded macOS archive has invalid size (%d bytes)"), fi.Size())
	}
	if rel.Length > 0 && fi.Size() != rel.Length {
		return MacAppInstallResult{}, fmt.Errorf(i18n.T("下载的安装包大小与清单不一致（期望 %d，实际 %d 字节）", "downloaded archive size mismatch (expected %d, got %d bytes)"), rel.Length, fi.Size())
	}

	if err := ScanMacAppZipSafety(zipPath); err != nil {
		return MacAppInstallResult{}, err
	}

	if err := os.MkdirAll(appsDir, 0o755); err != nil {
		return MacAppInstallResult{}, err
	}
	stageRoot, err := os.MkdirTemp(appsDir, "."+compSlug+"-stage-*")
	if err != nil {
		return MacAppInstallResult{}, err
	}
	defer func() { _ = fsutil.RemoveAllWithRetry(stageRoot) }()

	if err := extractMacAppFn(ctx, zipPath, stageRoot); err != nil {
		return MacAppInstallResult{}, err
	}

	stagedApp, err := findSingleStagedMacApp(stageRoot, matchOpts)
	if err != nil {
		return MacAppInstallResult{}, err
	}
	if err := VerifyExtractedMacAppSymlinks(stagedApp); err != nil {
		return MacAppInstallResult{}, err
	}

	bundleInfo, ok := detect.ReadMacAppBundle(stagedApp)
	if !ok {
		return MacAppInstallResult{}, errors.New(i18n.T("解压后的应用包缺少有效的 Contents/Info.plist 或可执行文件", "extracted .app bundle is missing a valid Contents/Info.plist or executable"))
	}
	if !matchOpts.MatchesBundleID(bundleInfo.BundleID) {
		return MacAppInstallResult{}, fmt.Errorf(i18n.T("拒绝安装身份标识不匹配的应用包（期望 %s，实际 %q）", "refusing bundle with unexpected CFBundleIdentifier (want %s, got %q)"), matchOpts.BundleID, bundleInfo.BundleID)
	}

	// Gate codesign verification on the FINAL resolved download URL after redirects.
	// Test-only loopback overrides (AGENT_ONBOARD_CODEX_APP_URL=http://127.0.0.1:...)
	// serve unsigned mock zips; official feeds and non-loopback URLs always verify codesign.
	finalURL := tr.lastURL()
	if !custom || !IsLoopbackMacAppURL(finalURL) {
		if err := verifyMacAppCodeSignature(ctx, stagedApp, matchOpts.BundleID, spec.MacApp.TeamID); err != nil {
			return MacAppInstallResult{}, err
		}
	}

	if err := validateMacAppBundleNotRunning(dest, displayName); err != nil {
		return MacAppInstallResult{}, err
	}
	if err := replaceMacAppAtomically(stagedApp, dest); err != nil {
		return MacAppInstallResult{}, err
	}

	ver := catalog.NormalizeVersion(bundleInfo.Version)
	if ver == "" {
		ver = rel.Version
	}
	buildVer := strings.TrimSpace(bundleInfo.BuildVersion)
	if buildVer == "" {
		buildVer = rel.BuildVersion
	}
	channel := "sparkle"
	if IsLoopbackMacAppURL(finalURL) {
		channel = "loopback-sparkle"
	}
	return MacAppInstallResult{
		Version:      ver,
		BuildVersion: buildVer,
		BundleID:     bundleInfo.BundleID,
		InstallDir:   dest,
		Channel:      channel,
	}, nil
}

func findSingleStagedMacApp(stageRoot string, matchOpts detect.MacAppMatchOptions) (string, error) {
	entries, err := os.ReadDir(stageRoot)
	if err != nil {
		return "", err
	}
	var found string
	for _, e := range entries {
		name := e.Name()
		if name == "__MACOSX" || strings.HasPrefix(name, ".") {
			continue
		}
		if !strings.HasSuffix(strings.ToLower(name), ".app") {
			continue
		}
		if !matchOpts.AllowsAppName(name) {
			return "", fmt.Errorf(i18n.T("拒绝未知名称的桌面应用包：%s", "refusing unexpected desktop app bundle name: %s"), name)
		}
		cand := filepath.Join(stageRoot, name)
		st, lErr := os.Lstat(cand)
		if lErr != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf(i18n.T("应用包路径不是合法真实目录：%s", "staged app path is not a real directory: %s"), cand)
		}
		if found != "" {
			return "", errors.New(i18n.T("安装包内包含多个 .app 目录，已拒绝安装", "archive contains multiple .app bundles; refusing install"))
		}
		found = cand
	}
	if found == "" {
		return "", fmt.Errorf(i18n.T("安装包内未找到预期的 .app 应用包（%s）", "expected .app bundle (%s) not found in archive"), strings.Join(matchOpts.AppNames, " / "))
	}
	return found, nil
}

// CheckMacAppBundleWritable performs a read-only full-tree directory writability check
// (parent dir + every directory inside appPath, never following symlinks) before any rename or removal.
func CheckMacAppBundleWritable(appPath string) error {
	clean := filepath.Clean(strings.TrimSpace(appPath))
	if clean == "" || clean == "." {
		return errors.New(i18n.T("应用路径为空", "application path is empty"))
	}
	parent := filepath.Dir(clean)
	if !dirHasWriteExec(parent) {
		return macAppPermissionError(clean, parent)
	}
	var blockedDir string
	err := filepath.WalkDir(clean, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			blockedDir = p
			return fs.SkipAll
		}
		if d.Type()&os.ModeSymlink != 0 || !d.IsDir() {
			return nil
		}
		if !dirHasWriteExec(p) {
			blockedDir = p
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return macAppPermissionError(clean, clean)
	}
	if blockedDir != "" {
		return macAppPermissionError(clean, blockedDir)
	}
	return nil
}

func macAppPermissionError(appPath, blockedPath string) error {
	return &ui.UserError{
		Title: i18n.T("卸载该 macOS 应用需要管理员权限", "Administrator privileges required to uninstall this macOS app"),
		Cause: i18n.Tf("当前用户对路径缺少写权限，为避免留下半残应用已提前中止：%s", "Current user lacks write permission on %s; aborted before modifying the bundle to prevent partial deletion.", blockedPath),
		Fix: []string{
			i18n.Tf("请在访达（Finder）中将 %s 拖入废纸篓，或在终端确认后执行 sudo rm -rf %q。", "Drag %s to the Trash in Finder, or run `sudo rm -rf %q` in Terminal after verifying the path.", appPath, appPath),
		},
	}
}

// UninstallMacApp removes a verified macOS .app bundle matching spec after 6 fail-closed guards
// (allowlisted name, allowlisted parent dir, non-symlink dir, exact BundleID match,
// not running, and full-tree writability pre-check) without touching user config or Library data.
func UninstallMacApp(_ context.Context, spec catalog.ComponentSpec, appPath, userHome string) error {
	displayName := macAppDisplayName(spec)
	matchOpts := detect.MacAppMatchOptionsFromSpec(spec)
	clean := filepath.Clean(strings.TrimSpace(appPath))
	if clean == "" || !filepath.IsAbs(clean) {
		return fmt.Errorf(i18n.T("拒绝卸载非绝对路径的 macOS 应用：%q", "refusing non-absolute macOS app path: %q"), appPath)
	}
	if !matchOpts.AllowsAppName(filepath.Base(clean)) {
		return fmt.Errorf(i18n.T("拒绝卸载非白名单名称的应用包：%s", "refusing non-allowlisted app bundle name: %s"), filepath.Base(clean))
	}
	parent := filepath.Dir(clean)
	allowedParent := false
	for _, dir := range detect.MacAppSearchDirs(userHome, "") {
		if fsutil.SamePath(dir, parent) {
			allowedParent = true
			break
		}
	}
	if !allowedParent {
		return fmt.Errorf(i18n.T("拒绝卸载位于受控应用目录之外的路径：%s", "refusing macOS app outside allowed Applications directories: %s"), clean)
	}
	st, err := os.Lstat(clean)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf(i18n.T("拒绝卸载符号链接或非目录路径：%s", "refusing to remove symlink or non-directory path: %s"), clean)
	}
	info, ok := detect.ReadMacAppBundle(clean)
	if !ok || !matchOpts.MatchesBundleID(info.BundleID) {
		return &ui.UserError{
			Title: i18n.Tf("拒绝卸载非 %s 应用包", "Refused to uninstall non-%s bundle", displayName),
			Cause: i18n.Tf("路径 %s 的身份标识为 %q，不符合 %s 白名单（%s），已中止以防止误删其他应用。", "Bundle at %s has CFBundleIdentifier=%q, which does not match %s (%s); aborted.", clean, info.BundleID, displayName, matchOpts.BundleID),
		}
	}
	if detect.IsMacAppBundleRunning(clean) {
		return &ui.UserError{
			Title: i18n.Tf("检测到 %s 正在运行，请先退出后再卸载", "%s is currently running; quit it before uninstalling", displayName),
			Cause: i18n.T("卸载正在运行的应用可能导致文件占用或残留。", "Uninstalling a running macOS app can leave locked files behind."),
			Fix:   []string{i18n.Tf("请先按 ⌘Q 完全退出 %s，然后重新运行卸载。", "Quit %s with ⌘Q first, then retry uninstall.", displayName)},
		}
	}
	if err := CheckMacAppBundleWritable(clean); err != nil {
		return err
	}

	compSlug := strings.TrimSpace(spec.ID)
	if compSlug == "" {
		compSlug = "macapp"
	}
	trashStage := filepath.Join(parent, fmt.Sprintf(".%s-uninstall-%d", compSlug, time.Now().UnixNano()))
	if err := fsutil.RenameWithRetry(clean, trashStage); err != nil {
		return macAppPermissionError(clean, parent)
	}
	if err := fsutil.RemoveAllWithRetry(trashStage); err != nil {
		// Never rename trashStage back over clean after a partial RemoveAllWithRetry failure
		// (e.g. macOS 13+ TCC App Management EPERM mid-removal could leave a broken bundle).
		return fmt.Errorf(i18n.T("移除 %s 失败（若 macOS 拦截了应用管理权限，请在访达或终端手动清理残留 %s）：%w", "failed to remove %s bundle (if blocked by macOS App Management TCC, remove leftover %s manually): %w"), displayName, trashStage, err)
	}
	if _, statErr := os.Lstat(clean); statErr == nil {
		return fmt.Errorf(i18n.T("卸载后应用包仍存在：%s", "app bundle still exists after uninstall: %s"), clean)
	}
	return nil
}

// sweepStaleMacAppArtifacts removes leftover hidden staging directories in appsDir
// and crashed archive downloads in cacheDir before a new InstallMacApp run starts.
func sweepStaleMacAppArtifacts(cacheDir, appsDir, compSlug string) {
	if strings.TrimSpace(compSlug) == "" {
		return
	}
	if strings.TrimSpace(cacheDir) != "" {
		if entries, err := os.ReadDir(cacheDir); err == nil {
			prefix := compSlug + "-"
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				name := e.Name()
				if strings.HasPrefix(name, prefix) && (strings.HasSuffix(name, ".zip") || strings.HasSuffix(name, ".zip.part")) {
					_ = os.Remove(filepath.Join(cacheDir, name))
				}
			}
		}
	}
	if strings.TrimSpace(appsDir) != "" {
		if entries, err := os.ReadDir(appsDir); err == nil {
			stagePrefix := "." + compSlug + "-stage-"
			for _, e := range entries {
				if !e.IsDir() || !strings.HasPrefix(e.Name(), stagePrefix) {
					continue
				}
				_ = fsutil.RemoveStrictDescendant(appsDir, filepath.Join(appsDir, e.Name()))
			}
		}
	}
}
