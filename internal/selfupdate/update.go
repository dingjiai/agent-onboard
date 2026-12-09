package selfupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	DefaultManifestURL = "https://get.dingjiai.com/manifest.json"
	MaxManifestBytes   = 1 << 20
)

var DefaultUpdateBases = []string{
	"https://get.dingjiai.com",
	"https://github.com/dingjiai/agent-onboard/releases/latest/download",
}

var (
	ManifestRetryBaseDelay = time.Second
	ManifestFetchTimeout   = 15 * time.Second
)

type Artifact struct {
	URL    string    `json:"url"`
	URLs   []string  `json:"urls"`
	SHA256 string    `json:"sha256"`
	Zip    *Artifact `json:"zip,omitempty"`
}

func (a Artifact) CandidateURLs() []string {
	var out []string
	seen := make(map[string]struct{}, len(a.URLs)+1)
	for _, raw := range append(append([]string(nil), a.URLs...), a.URL) {
		if u := strings.TrimSpace(raw); u != "" {
			if _, dup := seen[u]; !dup {
				seen[u] = struct{}{}
				out = append(out, u)
			}
		}
	}
	return out
}

type Manifest struct {
	Version   string              `json:"version"`
	Artifacts map[string]Artifact `json:"artifacts"`
}

type Config struct {
	CurrentVersion      string
	ExplicitManifestURL string
	UpdateBaseURL       string
	UpdateManifestURL   string
	UpdateBases         []string
	AllowLoopbackHTTP   bool
	AllowPrerelease     bool
	MaxRedirectHops     int
	HTTPClient          *http.Client
	AppHome             string
	TargetPlatform      string
	ExePathFunc         func() (string, error)
	TempRoots           []string
	Getenv              func(string) string
	Progress            download.ProgressFunc
	OnNewVersion        func(currentVersion, remoteVersion string)

	RenameFunc      func(oldpath, newpath string) error
	ReplaceFunc     func(source, target string) error
	RemoveFunc      func(path string) error
	ForceBackupSwap bool
}

type CheckResult struct {
	CurrentVersion    string
	RemoteVersion     string
	UpdateAvailable   bool
	Manifest          *Manifest
	ManifestURLs      []string
	AllowLoopbackHTTP bool
}

type ApplyResult struct {
	CheckResult
	Applied    bool
	TargetPath string
	BackupPath string
}

func updateUserErr(title, cause, fix string, err error) *ui.UserError {
	return &ui.UserError{Title: title, Cause: cause, Fix: []string{fix}, Err: err}
}

func ManifestURLFromBase(base string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(base), "/")
	if trimmed == "" || strings.HasSuffix(strings.ToLower(trimmed), ".json") {
		return trimmed
	}
	return trimmed + "/manifest.json"
}

func ValidateSHA256Hex(raw string) (string, error) {
	if len(raw) != 64 {
		return "", fmt.Errorf("SHA-256 校验值长度必须为 64 位十六进制字符（实际长度 %d）", len(raw))
	}
	for i := 0; i < 64; i++ {
		c := raw[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return "", fmt.Errorf("SHA-256 校验值包含非十六进制字符")
		}
	}
	return strings.ToLower(raw), nil
}

func ResolveManifestURLs(cfg Config) (urls []string, allowLoopbackHTTP bool) {
	getenv := cfg.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	for _, explicit := range []string{
		strings.TrimSpace(cfg.ExplicitManifestURL),
		ManifestURLFromBase(cfg.UpdateBaseURL),
		strings.TrimSpace(cfg.UpdateManifestURL),
	} {
		if explicit != "" {
			return []string{explicit}, cfg.AllowLoopbackHTTP || IsStrictLoopbackHTTPURL(explicit)
		}
	}
	if envManifest := strings.TrimSpace(getenv("AGENT_ONBOARD_MANIFEST_URL")); envManifest != "" {
		return []string{envManifest}, cfg.AllowLoopbackHTTP
	}
	if envMirror := strings.TrimSpace(getenv("AGENT_ONBOARD_MIRROR")); envMirror != "" {
		return []string{ManifestURLFromBase(envMirror)}, cfg.AllowLoopbackHTTP
	}

	allowLoopbackHTTP = cfg.AllowLoopbackHTTP
	bases := DefaultUpdateBases
	if len(cfg.UpdateBases) > 0 {
		bases = cfg.UpdateBases
		for _, b := range bases {
			if u := ManifestURLFromBase(b); u != "" && IsStrictLoopbackHTTPURL(u) {
				allowLoopbackHTTP = true
				break
			}
		}
	}
	for _, b := range bases {
		if u := ManifestURLFromBase(b); u != "" {
			urls = append(urls, u)
		}
	}
	if len(urls) == 0 {
		urls = []string{DefaultManifestURL}
	}
	return urls, allowLoopbackHTTP
}

func Check(ctx context.Context, cfg Config) (*CheckResult, error) {
	manifestURLs, allowLoopbackHTTP := ResolveManifestURLs(cfg)
	for _, u := range manifestURLs {
		if _, err := ValidateUpdateURL(u, allowLoopbackHTTP); err != nil {
			return nil, updateUserErr("更新清单地址不安全，已拒绝检查更新", err.Error(), "请确认更新源为可信 HTTPS 地址，或前往 GitHub Releases 查看最新版本。", err)
		}
	}
	baseClient := cfg.HTTPClient
	if baseClient == nil {
		baseClient = download.DefaultHTTPClient()
	}
	manifest, err := fetchManifestFromMirrors(ctx, CloneHTTPClientWithPolicy(baseClient, allowLoopbackHTTP, cfg.MaxRedirectHops), manifestURLs)
	if err != nil {
		return nil, err
	}
	shouldUpdate, err := EvaluateUpdate(cfg.CurrentVersion, manifest.Version, cfg.AllowPrerelease)
	if err != nil {
		return nil, updateUserErr("更新版本校验未通过，已拒绝更新", err.Error(), "请确认更新源返回合法的语义化版本号（SemVer 2.0.0），或前往 GitHub Releases 手动下载。", err)
	}
	return &CheckResult{
		CurrentVersion:    cfg.CurrentVersion,
		RemoteVersion:     manifest.Version,
		UpdateAvailable:   shouldUpdate,
		Manifest:          manifest,
		ManifestURLs:      manifestURLs,
		AllowLoopbackHTTP: allowLoopbackHTTP,
	}, nil
}

func Apply(ctx context.Context, cfg Config) (*ApplyResult, error) {
	exePath, err := resolveAndGuardExecutablePath(cfg)
	if err != nil {
		return nil, err
	}
	checkRes, err := Check(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if !checkRes.UpdateAvailable {
		return &ApplyResult{CheckResult: *checkRes, Applied: false, TargetPath: exePath}, nil
	}
	if cfg.OnNewVersion != nil {
		cfg.OnNewVersion(cfg.CurrentVersion, checkRes.RemoteVersion)
	}

	platformKey := strings.TrimSpace(cfg.TargetPlatform)
	if platformKey == "" {
		platformKey = runtime.GOOS + "/" + runtime.GOARCH
	}
	art, ok := checkRes.Manifest.Artifacts[platformKey]
	artifactURLs := art.CandidateURLs()
	if !ok || len(artifactURLs) == 0 || strings.TrimSpace(art.SHA256) == "" {
		return nil, updateUserErr("更新清单中未找到当前平台的安装包", fmt.Sprintf("未找到 %s 的下载地址或 SHA-256。", platformKey), "请前往 GitHub Releases 页面手动下载对应版本。", nil)
	}
	expectedSHA256, err := ValidateSHA256Hex(art.SHA256)
	if err != nil {
		return nil, updateUserErr("更新清单中的 SHA-256 校验值格式无效，已拒绝更新", err.Error(), "请确认更新源未被篡改，或前往 GitHub Releases 手动下载。", err)
	}
	for _, u := range artifactURLs {
		if _, err := ValidateUpdateURL(u, checkRes.AllowLoopbackHTTP); err != nil {
			return nil, updateUserErr("更新清单包含不安全的下载地址，已拒绝更新", err.Error(), "请确认更新源为可信 HTTPS 地址，或前往 GitHub Releases 手动下载。", err)
		}
	}

	baseClient := cfg.HTTPClient
	if baseClient == nil {
		baseClient = download.DefaultHTTPClient()
	}
	client := CloneHTTPClientWithPolicy(baseClient, checkRes.AllowLoopbackHTTP, cfg.MaxRedirectHops)

	removeFn, renameFn, replaceFn := cfg.RemoveFunc, cfg.RenameFunc, cfg.ReplaceFunc
	if removeFn == nil {
		removeFn = fsutil.RemoveAllWithRetry
	}
	if renameFn == nil {
		renameFn = fsutil.RenameWithRetry
	}
	if replaceFn == nil {
		replaceFn = fsutil.ReplaceFile
	}

	exeDir := filepath.Dir(exePath)
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		return nil, fmt.Errorf("准备更新暂存目录失败：%w", err)
	}
	stageDir, err := os.MkdirTemp(exeDir, "."+filepath.Base(exePath)+".stage-*")
	if err != nil {
		return nil, fmt.Errorf("创建更新暂存目录失败：%w", err)
	}
	stagePath := filepath.Join(stageDir, filepath.Base(exePath)+".new")
	defer func() {
		for _, p := range []string{stagePath + ".part", stagePath, stageDir, exePath + ".new.part", exePath + ".new"} {
			_ = removeFn(p)
		}
	}()

	if err := download.FetchFileFromMirrors(ctx, client, artifactURLs, stagePath, expectedSHA256, cfg.Progress); err != nil {
		var policyErr *URLPolicyError
		if errors.As(err, &policyErr) {
			return nil, updateUserErr("更新下载重定向违反安全策略，已拒绝更新", policyErr.Error(), "请确认更新源及下载跳转全程为可信 HTTPS 地址，或前往 GitHub Releases 手动下载。", err)
		}
		return nil, err
	}

	if fi, statErr := os.Stat(stagePath); statErr != nil || fi.IsDir() || fi.Size() == 0 {
		return nil, updateUserErr("下载的更新文件无效，已停止更新", "下载结果为空文件或无法读取。", "请检查网络连接或前往 GitHub Releases 手动下载安装包。", statErr)
	}
	if err := download.VerifySHA256(stagePath, expectedSHA256); err != nil {
		return nil, updateUserErr("下载文件 SHA-256 校验未通过，已停止更新", fmt.Sprintf("文件校验不一致：%v", err), "已自动删除校验失败的更新文件，请检查网络后重试。", err)
	}

	if runtime.GOOS != "windows" {
		perm := os.FileMode(0o755)
		if info, statErr := os.Stat(exePath); statErr == nil && !info.IsDir() && info.Mode().Perm() != 0 {
			perm = info.Mode().Perm() | 0o111
		}
		_ = os.Chmod(stagePath, perm)
	}

	backupPath, err := swapExecutable(stagePath, exePath, runtime.GOOS == "windows" || cfg.ForceBackupSwap, renameFn, replaceFn, removeFn)
	if err != nil {
		return nil, err
	}
	return &ApplyResult{CheckResult: *checkRes, Applied: true, TargetPath: exePath, BackupPath: backupPath}, nil
}

func resolveAndGuardExecutablePath(cfg Config) (string, error) {
	exeFn := cfg.ExePathFunc
	if exeFn == nil {
		exeFn = os.Executable
	}
	rawExe, err := exeFn()
	if err != nil || strings.TrimSpace(rawExe) == "" {
		return "", fmt.Errorf("定位当前程序路径失败：%v", err)
	}
	tempRoots := cfg.TempRoots
	if len(tempRoots) == 0 {
		tempRoots = detect.DefaultTempRoots()
	}
	trimmed := strings.TrimSpace(rawExe)
	if err := checkNotZipPreview(trimmed, cfg.AppHome, tempRoots); err != nil {
		return "", err
	}
	exePath := filepath.Clean(trimmed)
	if resolved, evalErr := filepath.EvalSymlinks(exePath); evalErr == nil && strings.TrimSpace(resolved) != "" {
		exePath = filepath.Clean(resolved)
		if err := checkNotZipPreview(exePath, cfg.AppHome, tempRoots); err != nil {
			return "", err
		}
	}
	return exePath, nil
}

func checkNotZipPreview(exePath, appHome string, tempRoots []string) error {
	zp := detect.DetectZipPreviewLaunch(exePath, tempRoots...)
	if !zp.Detected {
		return nil
	}
	archiver := strings.TrimSpace(zp.Archiver)
	if archiver == "" {
		archiver = "压缩包预览"
	}
	fixes := []string{"请先将压缩包完整解压到普通目录（如桌面或下载文件夹）后再运行更新。"}
	if strings.TrimSpace(appHome) != "" {
		binName := "agent-onboard"
		if runtime.GOOS == "windows" {
			binName = "agent-onboard.exe"
		}
		fixes = append(fixes, "若已完成过安装，请改在新终端运行 agent-onboard update，或直接运行："+filepath.Join(appHome, "bin", binName))
	}
	return &ui.UserError{
		Title:    "当前正从压缩包预览目录运行，已拒绝就地自更新",
		Cause:    fmt.Sprintf("检测到程序位于压缩软件（%s）创建的临时预览目录中（%s）；在预览目录内就地替换会被压缩软件关闭后清理。", archiver, zp.ExePath),
		Fix:      fixes,
		ExitCode: ui.ExitEnvBlocked,
	}
}

func swapExecutable(stagePath, exePath string, useBackupSwap bool, renameFn, replaceFn func(string, string) error, removeFn func(string) error) (string, error) {
	if !useBackupSwap {
		if err := replaceFn(stagePath, exePath); err != nil {
			return "", fmt.Errorf("写入新版程序失败：%w", err)
		}
		return "", nil
	}
	backupExe := exePath + ".old"
	_ = removeFn(backupExe)
	if err := renameFn(exePath, backupExe); err != nil {
		return "", fmt.Errorf("替换当前程序失败：%w", err)
	}
	if err := replaceFn(stagePath, exePath); err != nil {
		if rbErr := renameFn(backupExe, exePath); rbErr != nil {
			_ = replaceFn(backupExe, exePath)
		}
		return "", fmt.Errorf("写入新版程序失败：%w", err)
	}
	return backupExe, nil
}

func fetchManifestFromMirrors(ctx context.Context, client *http.Client, manifestURLs []string) (*Manifest, error) {
	const maxAttempts = 3
	var rawErrs []error
	for i, manifestURL := range manifestURLs {
		var lastErr error
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			m, err := fetchManifestOnce(ctx, client, manifestURL)
			if err == nil {
				return m, nil
			}
			lastErr = err
			var policyErr *URLPolicyError
			if errors.As(err, &policyErr) || !download.IsRetryableError(err) {
				break
			}
			if attempt < maxAttempts && ctx.Err() == nil {
				if delay := time.Duration(attempt) * ManifestRetryBaseDelay; delay > 0 {
					t := time.NewTimer(delay)
					select {
					case <-ctx.Done():
						t.Stop()
						return nil, ctx.Err()
					case <-t.C:
					}
				}
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		rawErrs = append(rawErrs, fmt.Errorf("[%d] %s: %w", i+1, manifestURL, lastErr))
	}

	joined := errors.Join(rawErrs...)
	var policyErr *URLPolicyError
	if errors.As(joined, &policyErr) {
		return nil, updateUserErr("检查更新重定向违反安全策略，已拒绝更新", policyErr.Error(), "请确认更新源及跳转地址全程为可信 HTTPS 地址，或访问 GitHub Releases 查看最新版本。", joined)
	}
	return nil, updateUserErr("检查更新失败", fmt.Sprintf("尝试 %d 个更新清单源均未成功。", len(rawErrs)), "请检查网络连接，或访问 https://github.com/dingjiai/agent-onboard/releases 查看最新版本。", joined)
}

func fetchManifestOnce(ctx context.Context, client *http.Client, manifestURL string) (*Manifest, error) {
	timeout := ManifestFetchTimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &download.HTTPStatusError{StatusCode: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxManifestBytes+1))
	if err != nil || len(body) > MaxManifestBytes {
		return nil, errors.New("读取更新清单失败或超出体积上限")
	}
	var m Manifest
	if err := json.Unmarshal([]byte(strings.TrimPrefix(string(body), "\xef\xbb\xbf")), &m); err != nil || strings.TrimSpace(m.Version) == "" {
		return nil, errors.New("更新清单格式无效")
	}
	return &m, nil
}
