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
	TargetOS        string
	TargetArch      string
	IsMusl          bool
	HTTPClient      *http.Client
	PathStore       PathStore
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

func validateAntigravityURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return fmt.Errorf(i18n.T("无效的 Antigravity 下载地址：%q", "invalid Antigravity download URL: %q"), raw)
	}
	host := strings.ToLower(u.Hostname())
	if strings.EqualFold(u.Scheme, "https") || (strings.EqualFold(u.Scheme, "http") && (host == "127.0.0.1" || host == "localhost" || host == "::1")) {
		return nil
	}
	return fmt.Errorf(i18n.T("拒绝非 HTTPS 的 Antigravity 下载地址：%q", "refusing non-HTTPS Antigravity URL: %q"), raw)
}

// FetchAntigravityManifest fetches and validates the Antigravity CLI release manifest.
func FetchAntigravityManifest(ctx context.Context, client *http.Client, baseURL, targetOS, targetArch string, isMusl bool) (*AntigravityManifest, error) {
	platKey, err := AntigravityPlatformKey(targetOS, targetArch, isMusl)
	if err != nil {
		return nil, err
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = DefaultAntigravityManifestBase
	}
	manifestURL := base + "/" + platKey + ".json"
	if err := validateAntigravityURL(manifestURL); err != nil {
		return nil, err
	}
	if client == nil {
		client = netutil.NewHTTPClient(15*time.Second, netutil.ResolveProxy(ctx))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("antigravity manifest HTTP %d", resp.StatusCode)
	}
	var m AntigravityManifest
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&m); err != nil {
		return nil, fmt.Errorf(i18n.T("解析 Antigravity 清单失败：%w", "failed to parse Antigravity manifest: %w"), err)
	}
	m.Version = catalog.NormalizeVersion(m.Version)
	m.URL = strings.TrimSpace(m.URL)
	m.SHA512 = strings.ToLower(strings.TrimSpace(m.SHA512))
	if _, decErr := hex.DecodeString(m.SHA512); m.Version == "" || m.URL == "" || len(m.SHA512) != 128 || decErr != nil {
		return nil, errors.New(i18n.T("Antigravity 清单缺少有效的 version / url / sha512 字段", "Antigravity manifest missing valid version, url, or sha512"))
	}
	if err := validateAntigravityURL(m.URL); err != nil {
		return nil, err
	}
	return &m, nil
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
	manifestClient := opts.HTTPClient
	if manifestClient == nil {
		manifestClient = netutil.NewHTTPClient(15*time.Second, netutil.ResolveProxy(ctx))
		defer manifestClient.CloseIdleConnections()
	}
	manifest, err := FetchAntigravityManifest(ctx, manifestClient, opts.ManifestBaseURL, targetOS, opts.TargetArch, opts.IsMusl)
	if err != nil {
		return nil, wrapAntigravityDownloadError(
			i18n.T("获取 Antigravity CLI 发布清单失败", "Failed to fetch Antigravity CLI release manifest"),
			err,
		)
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
	stageDir, err := os.MkdirTemp(managedDir, ".agy-stage-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stageDir)

	dlPath := filepath.Join(stageDir, "payload")
	if err := downloadAndVerifySHA512(ctx, dlClient, manifest.URL, dlPath, manifest.SHA512); err != nil {
		return nil, wrapAntigravityDownloadError(
			i18n.T("下载或校验 Antigravity CLI 安装包失败", "Failed to download or verify Antigravity CLI package"),
			err,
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

	pathStore := opts.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}
	if _, err := PromoteUserPathEntries(pathStore, []string{managedDir}); err != nil {
		return nil, fmt.Errorf(i18n.T("更新用户级 PATH 失败：%w", "failed to update user PATH: %w"), err)
	}
	if st != nil {
		tg := st.EnsureTarget(catalog.ComponentAntigravityCLI)
		tg.AuthScope = catalog.AuthScopeAntigravityCLI
		tg.InstallKind = state.InstallKindNativeManifest
		tg.ManagedInstall = true
		tg.InstallDir = managedDir
		tg.InstalledAt = time.Now().UTC()
		st.AddTargetPathEntry(catalog.ComponentAntigravityCLI, managedDir)
		st.MarkTargetStep(catalog.ComponentAntigravityCLI, "install")
		if err := state.Save(opts.AppHome, st); err != nil {
			return nil, StateSaveAfterInstallErr("Antigravity CLI", err)
		}
	}
	return &AntigravityInstallResult{Version: manifest.Version, InstallDir: managedDir, BinaryPath: binPath}, nil
}

func downloadAndVerifySHA512(ctx context.Context, client *http.Client, rawURL, destPath, wantSHA512 string) error {
	if err := download.FetchFile(ctx, download.Options{
		URL:        rawURL,
		DestPath:   destPath,
		SkipSHA256: true,
		HTTPClient: client,
		MaxRetries: 3,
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
		if err != nil || d.IsDir() {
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
