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
	"github.com/dingjiai/agent-onboard/internal/state"
)

const (
	// DefaultAntigravityManifestBase is the official Antigravity CLI manifest endpoint base URL.
	DefaultAntigravityManifestBase = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests"
	// InstallKindNativeManifest marks targets installed via native binary manifest + SHA-512 verification.
	InstallKindNativeManifest = "native-manifest"
	maxAntigravityBinaryBytes = 512 << 20 // 512 MiB
)

// AntigravityManifest describes a single platform release from the Antigravity CLI updater.
type AntigravityManifest struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA512  string `json:"sha512"`
}

// AntigravityInstallOptions configures native binary installation of Antigravity CLI.
type AntigravityInstallOptions struct {
	AppHome         string
	ManifestBaseURL string
	TargetOS        string
	TargetArch      string
	IsMusl          *bool
	HTTPClient      *http.Client
	PathStore       PathStore
}

// AntigravityInstallResult summarizes a completed Antigravity CLI installation.
type AntigravityInstallResult struct {
	Version    string
	InstallDir string
	BinaryPath string
}

// AntigravityDefaultDirs returns official default installation directories for agy on targetOS.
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

// DetectLinuxMusl reports whether the current Linux host uses musl libc (e.g., Alpine).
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
	switch goos {
	case "windows", "darwin", "linux":
	default:
		return "", fmt.Errorf(i18n.T("Antigravity CLI 暂不支持该操作系统：%s", "Antigravity CLI does not support OS: %s"), goos)
	}
	switch arch {
	case "amd64", "arm64":
	default:
		return "", fmt.Errorf(i18n.T("Antigravity CLI 暂不支持该 CPU 架构：%s", "Antigravity CLI does not support architecture: %s"), arch)
	}
	key := goos + "_" + arch
	if goos == "linux" && isMusl {
		key += "_musl"
	}
	return key, nil
}

func validateAntigravityURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return fmt.Errorf(i18n.T("无效的 Antigravity 下载地址：%q", "invalid Antigravity download URL: %q"), raw)
	}
	if strings.EqualFold(u.Scheme, "https") {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	if strings.EqualFold(u.Scheme, "http") && (host == "127.0.0.1" || host == "localhost" || host == "::1") {
		return nil
	}
	return fmt.Errorf(i18n.T("拒绝非 HTTPS 的 Antigravity 下载地址：%q", "refusing non-HTTPS Antigravity URL: %q"), raw)
}

func isValidHexSHA512(s string) bool {
	if len(s) != 128 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// FetchAntigravityManifest fetches and validates the Antigravity CLI release manifest.
func FetchAntigravityManifest(
	ctx context.Context,
	client *http.Client,
	baseURL, targetOS, targetArch string,
	isMusl bool,
) (*AntigravityManifest, error) {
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
		client = &http.Client{Timeout: 15 * time.Second}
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
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var m AntigravityManifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf(i18n.T("解析 Antigravity 清单失败：%w", "failed to parse Antigravity manifest: %w"), err)
	}
	m.Version = catalog.NormalizeVersion(m.Version)
	m.URL = strings.TrimSpace(m.URL)
	m.SHA512 = strings.ToLower(strings.TrimSpace(m.SHA512))
	if m.Version == "" || m.URL == "" || !isValidHexSHA512(m.SHA512) {
		return nil, errors.New(i18n.T("Antigravity 清单缺少有效的 version / url / sha512 字段", "Antigravity manifest missing valid version, url, or sha512"))
	}
	if err := validateAntigravityURL(m.URL); err != nil {
		return nil, err
	}
	return &m, nil
}

// InstallAntigravityCLI downloads, verifies SHA-512, and installs agy into <AppHome>/agents/antigravity-cli/bin.
func InstallAntigravityCLI(ctx context.Context, st *state.State, opts AntigravityInstallOptions) (*AntigravityInstallResult, error) {
	if strings.TrimSpace(opts.AppHome) == "" {
		return nil, errors.New("appHome is required")
	}
	targetOS := strings.ToLower(strings.TrimSpace(opts.TargetOS))
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	targetArch := strings.ToLower(strings.TrimSpace(opts.TargetArch))
	if targetArch == "" {
		targetArch = runtime.GOARCH
	}
	isMusl := DetectLinuxMusl()
	if opts.IsMusl != nil {
		isMusl = *opts.IsMusl
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}

	manifest, err := FetchAntigravityManifest(ctx, client, opts.ManifestBaseURL, targetOS, targetArch, isMusl)
	if err != nil {
		return nil, fmt.Errorf(i18n.T("获取 Antigravity CLI 发布清单失败：%w", "failed to fetch Antigravity CLI manifest: %w"), err)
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
	if err := downloadAndVerifySHA512(ctx, client, manifest.URL, dlPath, manifest.SHA512); err != nil {
		return nil, err
	}

	var binPath string
	if targetOS == "windows" {
		binPath = filepath.Join(managedDir, "agy.exe")
		raw, err := os.ReadFile(dlPath)
		if err != nil {
			return nil, err
		}
		if err := fsutil.AtomicWriteFile(binPath, raw, 0o755); err != nil {
			return nil, err
		}
	} else {
		extractDir := filepath.Join(stageDir, "extracted")
		if err := download.ExtractTarGz(dlPath, extractDir, false); err != nil {
			return nil, fmt.Errorf(i18n.T("解压 Antigravity CLI 归档失败：%w", "failed to extract Antigravity CLI archive: %w"), err)
		}
		srcBin, err := findExtractedAntigravityBinary(extractDir)
		if err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(srcBin)
		if err != nil {
			return nil, err
		}
		binPath = filepath.Join(managedDir, "agy")
		if err := fsutil.AtomicWriteFile(binPath, raw, 0o755); err != nil {
			return nil, err
		}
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
		tg.InstallKind = InstallKindNativeManifest
		tg.ManagedInstall = true
		tg.InstallDir = managedDir
		tg.InstalledAt = time.Now().UTC()
		st.AddTargetPathEntry(catalog.ComponentAntigravityCLI, managedDir)
		st.MarkTargetStep(catalog.ComponentAntigravityCLI, "install")
		if err := state.Save(opts.AppHome, st); err != nil {
			return nil, err
		}
	}
	return &AntigravityInstallResult{
		Version:    manifest.Version,
		InstallDir: managedDir,
		BinaryPath: binPath,
	}, nil
}

func downloadAndVerifySHA512(ctx context.Context, client *http.Client, rawURL, destPath, wantSHA512 string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf(i18n.T("下载 Antigravity CLI 失败：HTTP %d", "failed to download Antigravity CLI: HTTP %d"), resp.StatusCode)
	}
	f, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	h := sha512.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxAntigravityBinaryBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n > maxAntigravityBinaryBytes {
		return errors.New(i18n.T("下载的 Antigravity CLI 体积超过安全上限", "downloaded Antigravity CLI exceeds safety size limit"))
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, wantSHA512) {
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
		name := strings.ToLower(d.Name())
		if name == "antigravity" || name == "agy" {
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
