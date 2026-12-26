package install

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	DefaultAntigravityManifestBase = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests"
	maxAntigravityBinaryBytes      = 512 << 20
)

type AntigravityManifest struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA512  string `json:"sha512"`
}

type AntigravityInstallOptions struct {
	AppHome         string
	ManifestBaseURL string
	ManifestBases   []string
	TargetOS        string
	TargetArch      string
	IsMusl          bool
	HTTPClient      *http.Client
	PathStore       PathStore
	Progress        download.ProgressFunc
	StatusLog       func(msg string)
}

type AntigravityInstallResult struct {
	Version    string
	InstallDir string
	BinaryPath string
}

// AntigravityDefaultDirs returns official default installation directories for agy.
func AntigravityDefaultDirs(targetOS string) []string {
	if strings.EqualFold(strings.TrimSpace(targetOS), "windows") {
		if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
			return []string{filepath.Join(local, "agy", "bin")}
		}
		return nil
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return []string{filepath.Join(home, ".local", "bin")}
	}
	return nil
}

// DetectLinuxMusl reports whether the current Linux host uses musl libc.
func DetectLinuxMusl() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	if _, err := os.Stat("/etc/alpine-release"); err == nil {
		return true
	}
	matches, _ := filepath.Glob("/lib/ld-musl-*.so.1")
	return len(matches) > 0
}

// AntigravityPlatformKey maps (GOOS, GOARCH, isMusl) to the manifest filename stem.
func AntigravityPlatformKey(targetOS, targetArch string, isMusl bool) (string, error) {
	goos := strings.ToLower(strings.TrimSpace(targetOS))
	if goos == "" {
		goos = runtime.GOOS
	}
	arch := strings.ToLower(strings.TrimSpace(targetArch))
	if arch == "" {
		arch = runtime.GOARCH
	}
	if (goos != "windows" && goos != "darwin" && goos != "linux") || (arch != "amd64" && arch != "arm64") {
		return "", fmt.Errorf(i18n.T("Antigravity CLI 暂不支持该平台：%s/%s", "Antigravity CLI does not support platform: %s/%s"), goos, arch)
	}
	if goos == "linux" && isMusl {
		return goos + "_" + arch + "_musl", nil
	}
	return goos + "_" + arch, nil
}

func isLoopbackAntigravityURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return isLoopbackMacAppHost(u.Hostname())
}

func validateAntigravityURL(raw string, allowLoopbackHTTP bool) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.Opaque != "" {
		return fmt.Errorf(i18n.T("无效的 Antigravity 下载地址：%q", "invalid Antigravity download URL: %q"), raw)
	}
	if strings.EqualFold(u.Scheme, "https") || (allowLoopbackHTTP && strings.EqualFold(u.Scheme, "http") && isLoopbackMacAppHost(u.Hostname())) {
		return nil
	}
	return fmt.Errorf(i18n.T("拒绝非 HTTPS 的 Antigravity 下载地址：%q", "refusing non-HTTPS Antigravity URL: %q"), raw)
}

func wrapAntigravityHTTPClient(base *http.Client, initialURL string) *http.Client {
	c := http.Client{}
	if base != nil {
		c = *base
	}
	u, err := url.Parse(strings.TrimSpace(initialURL))
	startLoopback := isLoopbackAntigravityURL(initialURL)
	startLoopbackHTTP := err == nil && strings.EqualFold(u.Scheme, "http") && startLoopback
	prevRedirect := c.CheckRedirect
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		target := req.URL.String()
		if err := validateAntigravityURL(target, startLoopbackHTTP); err != nil {
			return err
		}
		targetLoopback := isLoopbackAntigravityURL(target)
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
	return &c
}

func resolveAntigravityManifestBases(baseURL string, extraBases []string) []string {
	var raw []string
	if len(extraBases) > 0 {
		raw = extraBases
	} else if trimmed := strings.TrimSpace(baseURL); trimmed != "" {
		raw = []string{trimmed}
	} else if len(catalog.DefaultAntigravityMirrors) > 0 {
		raw = catalog.DefaultAntigravityMirrors
	} else {
		raw = []string{DefaultAntigravityManifestBase}
	}
	var out []string
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		clean := strings.TrimRight(strings.TrimSpace(item), "/")
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	if len(out) == 0 {
		out = []string{DefaultAntigravityManifestBase}
	}
	return out
}

func fetchAntigravityManifestFromBase(ctx context.Context, client *http.Client, base, platKey string) (*AntigravityManifest, error) {
	manifestURL := strings.TrimRight(strings.TrimSpace(base), "/") + "/" + platKey + ".json"
	manifestURLParsed, _ := url.Parse(manifestURL)
	manifestLoopback := isLoopbackAntigravityURL(manifestURL)
	manifestLoopbackHTTP := manifestURLParsed != nil && strings.EqualFold(manifestURLParsed.Scheme, "http") && manifestLoopback
	if err := validateAntigravityURL(manifestURL, manifestLoopbackHTTP); err != nil {
		return nil, err
	}
	body, err := download.FetchBytesFromMirrors(ctx, []string{manifestURL}, download.FetchBytesOptions{
		Client:         wrapAntigravityHTTPClient(client, manifestURL),
		MaxBytes:       1 << 20,
		Timeout:        15 * time.Second,
		MaxAttempts:    3,
		RetryBaseDelay: download.RetryBaseDelay,
	})
	if err != nil {
		var se *download.HTTPStatusError
		if errors.As(err, &se) {
			return nil, fmt.Errorf("antigravity manifest %w", err)
		}
		return nil, err
	}
	var m AntigravityManifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf(i18n.T("解析 Antigravity 清单失败：%w", "failed to parse Antigravity manifest: %w"), err)
	}
	m.Version = catalog.NormalizeVersion(m.Version)
	m.URL = strings.TrimSpace(m.URL)
	m.SHA512 = strings.ToLower(strings.TrimSpace(m.SHA512))
	if _, decErr := hex.DecodeString(m.SHA512); m.Version == "" || m.URL == "" || len(m.SHA512) != 128 || decErr != nil {
		return nil, errors.New(i18n.T("Antigravity 清单缺少有效的 version / url / sha512 字段", "Antigravity manifest missing valid version, url, or sha512"))
	}
	if err := validateAntigravityURL(m.URL, manifestLoopbackHTTP); err != nil {
		return nil, err
	}
	if !manifestLoopback && isLoopbackAntigravityURL(m.URL) {
		return nil, errors.New(i18n.T("拒绝远端清单指向本机回环地址", "refusing remote manifest pointing to loopback URL"))
	}
	if manifestLoopback && !isLoopbackAntigravityURL(m.URL) {
		return nil, errors.New(i18n.T("拒绝本机回环清单指向外部下载地址", "refusing loopback manifest pointing to external download URL"))
	}
	return &m, nil
}

// FetchAntigravityManifest fetches and validates the Antigravity CLI release manifest,
// trying configured mirrors in order before falling back to the official upstream.
func FetchAntigravityManifest(ctx context.Context, client *http.Client, baseURL, targetOS, targetArch string, isMusl bool) (*AntigravityManifest, error) {
	platKey, err := AntigravityPlatformKey(targetOS, targetArch, isMusl)
	if err != nil {
		return nil, err
	}
	bases := resolveAntigravityManifestBases(baseURL, nil)
	var errs []error
	for _, base := range bases {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		m, err := fetchAntigravityManifestFromBase(ctx, client, base, platKey)
		if err == nil {
			return m, nil
		}
		errs = append(errs, err)
	}
	if len(errs) == 1 {
		return nil, errs[0]
	}
	return nil, errors.Join(errs...)
}

// InstallAntigravityCLI downloads, verifies SHA-512, and atomically installs agy with zero heap-copy overhead.
func InstallAntigravityCLI(ctx context.Context, st *state.State, opts AntigravityInstallOptions) (*AntigravityInstallResult, error) {
	if strings.TrimSpace(opts.AppHome) == "" {
		return nil, errors.New("appHome is required")
	}
	targetOS := strings.ToLower(strings.TrimSpace(opts.TargetOS))
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	platKey, err := AntigravityPlatformKey(targetOS, opts.TargetArch, opts.IsMusl)
	if err != nil {
		return nil, err
	}
	dlClient := opts.HTTPClient
	if dlClient == nil {
		dlClient = download.NewHTTPClient(netutil.ResolveProxy(ctx))
		defer dlClient.CloseIdleConnections()
	}

	spec, _ := catalog.GetComponent(catalog.ComponentAntigravityCLI)
	managedDir := ManagedInstallDir(opts.AppHome, spec.ManagedSubdir)
	if _, err := fsutil.EnsureStrictDescendant(opts.AppHome, managedDir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(managedDir, 0o755); err != nil {
		return nil, err
	}
	if entries, rErr := os.ReadDir(managedDir); rErr == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".agy-stage-") {
				_ = os.RemoveAll(filepath.Join(managedDir, e.Name()))
			}
		}
	}
	stageDir, err := os.MkdirTemp(managedDir, ".agy-stage-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stageDir)

	dlPath := filepath.Join(stageDir, "payload")
	bases := resolveAntigravityManifestBases(opts.ManifestBaseURL, opts.ManifestBases)
	var manifest *AntigravityManifest
	var manifestErrs, dlErrs []error
	for i, base := range bases {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		baseHost := urlHostLabel(base)
		m, mErr := fetchAntigravityManifestFromBase(ctx, dlClient, base, platKey)
		if mErr != nil {
			manifestErrs = append(manifestErrs, mErr)
			if opts.StatusLog != nil && i+1 < len(bases) {
				opts.StatusLog(i18n.Tf("Antigravity 镜像源 %s 清单获取失败（%s），正在切换下一个源...", "Antigravity mirror %s manifest failed (%s); trying next source...", baseHost, redact.ScrubText(mErr.Error())))
			}
			continue
		}
		if opts.StatusLog != nil {
			opts.StatusLog(i18n.Tf("正在从 %s 下载 Antigravity CLI %s（多连接分片加速）...", "Downloading Antigravity CLI %s from %s (multi-connection Range)...", m.Version, urlHostLabel(m.URL)))
		}
		_ = os.Remove(dlPath)
		_ = os.Remove(dlPath + ".part")
		if dErr := downloadAndVerifySHA512(ctx, dlClient, m.URL, dlPath, m.SHA512, opts.Progress); dErr != nil {
			dlErrs = append(dlErrs, dErr)
			if opts.StatusLog != nil && i+1 < len(bases) && (ctx == nil || ctx.Err() == nil) {
				opts.StatusLog(i18n.Tf("Antigravity 下载源 %s 失败（%s），正在切换下一个源...", "Antigravity source %s failed (%s); trying next source...", urlHostLabel(m.URL), redact.ScrubText(dErr.Error())))
			}
			continue
		}
		manifest = m
		break
	}
	if manifest == nil {
		if len(dlErrs) > 0 {
			return nil, wrapAntigravityDownloadError(
				i18n.T("下载或校验 Antigravity CLI 安装包失败", "Failed to download or verify Antigravity CLI package"),
				errors.Join(dlErrs...),
			)
		}
		return nil, wrapAntigravityDownloadError(
			i18n.T("获取 Antigravity CLI 发布清单失败", "Failed to fetch Antigravity CLI release manifest"),
			errors.Join(manifestErrs...),
		)
	}

	srcBin, binPath := dlPath, filepath.Join(managedDir, "agy.exe")
	if targetOS != "windows" {
		extractDir := filepath.Join(stageDir, "extracted")
		if err := download.ExtractTarGz(dlPath, extractDir, false); err != nil {
			return nil, fmt.Errorf(i18n.T("解压 Antigravity CLI 归档失败：%w", "failed to extract Antigravity CLI archive: %w"), err)
		}
		if srcBin, err = findExtractedAntigravityBinary(extractDir); err != nil {
			return nil, err
		}
		binPath = filepath.Join(managedDir, "agy")
	}
	if err := os.Chmod(srcBin, 0o755); err != nil {
		return nil, err
	}
	if err := fsutil.ReplaceFile(srcBin, binPath); err != nil {
		return nil, err
	}

	if st != nil {
		st.EnsureTarget(catalog.ComponentAntigravityCLI).InstalledAt = time.Now().UTC()
	}
	if _, err := FinalizeManagedAntigravityCLI(opts.AppHome, st, opts.PathStore); err != nil {
		return nil, err
	}
	return &AntigravityInstallResult{Version: manifest.Version, InstallDir: managedDir, BinaryPath: binPath}, nil
}

// FinalizeManagedAntigravityCLI idempotently records managed agy state, promotes user PATH, and saves state.json.
func FinalizeManagedAntigravityCLI(appHome string, st *state.State, pathStore PathStore) (string, error) {
	spec, _ := catalog.GetComponent(catalog.ComponentAntigravityCLI)
	managedDir := ManagedInstallDir(appHome, spec.ManagedSubdir)
	if st != nil {
		tg := st.EnsureTarget(catalog.ComponentAntigravityCLI)
		tg.AuthScope, tg.InstallKind, tg.ManagedInstall, tg.InstallDir = catalog.AuthScopeAntigravityCLI, state.InstallKindNativeManifest, true, managedDir
		if tg.InstalledAt.IsZero() {
			tg.InstalledAt = time.Now().UTC()
		}
	}
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}
	if _, err := PromoteUserPathEntries(pathStore, []string{managedDir}); err != nil {
		if st != nil && strings.TrimSpace(appHome) != "" {
			_ = state.Save(appHome, st)
		}
		return managedDir, fmt.Errorf(i18n.T("更新用户级 PATH 失败：%w", "failed to update user PATH: %w"), err)
	}
	if st != nil {
		st.AddTargetPathEntry(catalog.ComponentAntigravityCLI, managedDir)
		st.MarkTargetStep(catalog.ComponentAntigravityCLI, "install")
		if strings.TrimSpace(appHome) != "" {
			if err := state.Save(appHome, st); err != nil {
				return managedDir, StateSaveAfterInstallErr("Antigravity CLI", err)
			}
		}
	}
	return managedDir, nil
}

func urlHostLabel(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err == nil && strings.TrimSpace(u.Host) != "" {
		return u.Host
	}
	return redact.StripURLCredentials(strings.TrimSpace(raw))
}

func downloadAndVerifySHA512(ctx context.Context, client *http.Client, rawURL, destPath, wantSHA512 string, progress download.ProgressFunc) error {
	if err := download.FetchFile(ctx, download.Options{
		URL:         rawURL,
		DestPath:    destPath,
		SkipSHA256:  true,
		HTTPClient:  wrapAntigravityHTTPClient(client, rawURL),
		MaxBytes:    maxAntigravityBinaryBytes,
		MaxRetries:  3,
		IdleTimeout: 30 * time.Second,
		Concurrency: 6,
		Progress:    progress,
	}); err != nil {
		return err
	}
	info, err := os.Stat(destPath)
	if err != nil {
		return err
	}
	if info.Size() > maxAntigravityBinaryBytes {
		_ = os.Remove(destPath)
		return errors.New(i18n.T("下载的 Antigravity CLI 体积超过安全上限", "downloaded Antigravity CLI exceeds safety size limit"))
	}
	f, err := os.Open(destPath)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha512.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, wantSHA512) {
		_ = os.Remove(destPath)
		return fmt.Errorf(i18n.T("Antigravity CLI SHA-512 校验失败（期望 %s，实际 %s）", "Antigravity CLI SHA-512 mismatch (want %s, got %s)"), wantSHA512[:16]+"...", got[:16]+"...")
	}
	return nil
}

func findExtractedAntigravityBinary(dir string) (string, error) {
	var found string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return err
		}
		if name := strings.ToLower(d.Name()); name == "antigravity" || name == "agy" {
			found = p
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if found == "" {
		return "", errors.New(i18n.T("压缩包中未找到 antigravity 可执行文件", "antigravity binary not found in archive"))
	}
	return found, nil
}

func wrapAntigravityDownloadError(cause string, err error) error {
	if err == nil {
		return nil
	}
	var ue *ui.UserError
	if errors.As(err, &ue) {
		return err
	}
	var fix []string
	if _, hint := netutil.ClassifyNetworkError(err, netutil.ProxyConfig{}); strings.TrimSpace(hint) != "" {
		fix = append(fix, hint)
	}
	fix = append(fix, i18n.T(
		"Antigravity CLI 官方安装包托管在 Google 服务器；如当前网络不稳定或受限，请检查代理/VPN 连接后重试。",
		"Antigravity CLI binaries are hosted on Google servers; if your connection is unstable or restricted, check your proxy/VPN and retry.",
	))
	return &ui.UserError{
		Title: i18n.T("下载 Antigravity CLI 失败", "Failed to download Antigravity CLI"),
		Cause: cause,
		Fix:   fix,
		Err:   err,
	}
}
