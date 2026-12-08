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
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// DefaultManifestURL is the primary HTTPS manifest endpoint for self-update.
const DefaultManifestURL = "https://get.dingjiai.com/manifest.json"

// MaxManifestBytes bounds the maximum accepted manifest.json response payload size (1 MiB).
const MaxManifestBytes = 1 << 20

// DefaultUpdateBases lists the ordered HTTPS manifest mirror bases used when no
// explicit CLI/programmatic/environment override is configured.
var DefaultUpdateBases = []string{
	"https://get.dingjiai.com",
	"https://github.com/dingjiai/agent-onboard/releases/latest/download",
}

// ExpectedSignerSubject is empty by default for dev, community, and test builds,
// and may be stamped via -ldflags on strict-signed official Windows releases to
// enforce Authenticode signature and certificate subject verification.
var ExpectedSignerSubject string

// ManifestRetryBaseDelay controls retry backoff between transient manifest fetch
// attempts (attempt * ManifestRetryBaseDelay); exposed for fast unit tests.
var ManifestRetryBaseDelay = time.Second

// ManifestFetchTimeout bounds a single HTTP attempt to fetch manifest.json.
var ManifestFetchTimeout = 15 * time.Second

var fileOpRetryDelays = []time.Duration{
	50 * time.Millisecond,
	100 * time.Millisecond,
	200 * time.Millisecond,
	400 * time.Millisecond,
	800 * time.Millisecond,
	1500 * time.Millisecond,
	2000 * time.Millisecond,
}

// Artifact describes a downloadable release binary (or optional zip bundle)
// entry inside manifest.json.
type Artifact struct {
	URL    string    `json:"url"`
	URLs   []string  `json:"urls"`
	SHA256 string    `json:"sha256"`
	Zip    *Artifact `json:"zip,omitempty"`
}

// CandidateURLs returns the ordered, deduplicated, non-empty download URLs for a.
func (a Artifact) CandidateURLs() []string {
	var out []string
	seen := make(map[string]struct{}, len(a.URLs)+1)
	add := func(raw string) {
		u := strings.TrimSpace(raw)
		if u == "" {
			return
		}
		if _, dup := seen[u]; dup {
			return
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}
	for _, u := range a.URLs {
		add(u)
	}
	add(a.URL)
	return out
}

// Manifest represents the JSON schema of manifest.json published by releases.
type Manifest struct {
	Version   string              `json:"version"`
	Artifacts map[string]Artifact `json:"artifacts"`
}

// Config configures Check and Apply self-update operations.
type Config struct {
	CurrentVersion        string
	ExplicitManifestURL   string   // Explicit --manifest CLI flag URL
	UpdateBaseURL         string   // Programmatic single mirror base URL
	UpdateManifestURL     string   // Programmatic single manifest URL
	UpdateBases           []string // Programmatic ordered mirror bases
	AllowLoopbackHTTP     bool     // Explicit loopback HTTP allowance
	AllowPrerelease       bool     // Opt in to pre-release upgrades from Stable or -dev builds
	MaxRedirectHops       int      // Defaults to DefaultMaxRedirectHops (10)
	HTTPClient            *http.Client
	AppHome               string // Optional: populates installed-binary remediation hint on zip-preview block
	TargetPlatform        string // Optional: defaults to runtime.GOOS + "/" + runtime.GOARCH
	ExpectedSignerSubject string // Optional: overrides package ExpectedSignerSubject when non-empty
	ExePathFunc           func() (string, error)
	TempRoots             []string
	Getenv                func(string) string
	Progress              download.ProgressFunc
	OnNewVersion          func(currentVersion, remoteVersion string)

	// Optional test hooks (nil uses production implementations):
	VerifySignatureFunc func(path, expectedSubject string) error
	RenameFunc          func(oldpath, newpath string) error
	ReplaceFunc         func(source, target string) error
	RemoveFunc          func(path string) error
	ForceBackupSwap     bool
}

// CheckResult reports the read-only manifest evaluation outcome of Check.
type CheckResult struct {
	CurrentVersion    string
	RemoteVersion     string
	UpdateAvailable   bool
	Manifest          *Manifest
	ManifestURLs      []string
	AllowLoopbackHTTP bool
}

// ApplyResult reports the outcome of Apply.
type ApplyResult struct {
	CheckResult
	Applied    bool
	TargetPath string
	BackupPath string
}

// ManifestURLFromBase normalizes a mirror base URL into a manifest.json URL.
func ManifestURLFromBase(base string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(base), "/")
	if trimmed == "" {
		return ""
	}
	if strings.HasSuffix(strings.ToLower(trimmed), ".json") {
		return trimmed
	}
	return trimmed + "/manifest.json"
}

// ValidateSHA256Hex validates that raw is strictly a 64-character ASCII hex
// SHA-256 digest (^[0-9a-fA-F]{64}$) and returns its lowercase form.
func ValidateSHA256Hex(raw string) (string, error) {
	if len(raw) != 64 {
		return "", fmt.Errorf("SHA-256 校验值长度必须为 64 位十六进制字符（实际长度 %d）", len(raw))
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return "", fmt.Errorf("SHA-256 校验值包含非十六进制字符")
		}
	}
	return strings.ToLower(raw), nil
}

// ResolveManifestURLs resolves the ordered manifest URLs and whether strict
// loopback http:// is permitted.
//
// Security invariants (ENG-P0-1):
//   - Non-loopback http:// URLs NEVER promote allowLoopbackHTTP.
//   - Environment variables (AGENT_ONBOARD_MANIFEST_URL / AGENT_ONBOARD_MIRROR)
//     NEVER auto-promote allowLoopbackHTTP (strictly requiring https:// unless
//     cfg.AllowLoopbackHTTP is explicitly true).
func ResolveManifestURLs(cfg Config) (urls []string, allowLoopbackHTTP bool) {
	getenv := cfg.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}

	if explicit := strings.TrimSpace(cfg.ExplicitManifestURL); explicit != "" {
		return []string{explicit}, cfg.AllowLoopbackHTTP || IsStrictLoopbackHTTPURL(explicit)
	}
	if explicitBase := strings.TrimSpace(cfg.UpdateBaseURL); explicitBase != "" {
		u := ManifestURLFromBase(explicitBase)
		return []string{u}, cfg.AllowLoopbackHTTP || IsStrictLoopbackHTTPURL(u)
	}
	if explicitManifest := strings.TrimSpace(cfg.UpdateManifestURL); explicitManifest != "" {
		return []string{explicitManifest}, cfg.AllowLoopbackHTTP || IsStrictLoopbackHTTPURL(explicitManifest)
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
			u := ManifestURLFromBase(b)
			if u != "" && IsStrictLoopbackHTTPURL(u) {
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

// Check performs a strictly read-only update check: it acquires zero file locks,
// deletes zero .old binaries, and imposes zero zip-preview restrictions
// (ENG-P1-7, A-NEW-1), while enforcing full URL, per-hop redirect, and SemVer
// 2.0.0 fail-closed validation.
func Check(ctx context.Context, cfg Config) (*CheckResult, error) {
	manifestURLs, allowLoopbackHTTP := ResolveManifestURLs(cfg)
	for _, u := range manifestURLs {
		if _, err := ValidateUpdateURL(u, allowLoopbackHTTP); err != nil {
			return nil, &ui.UserError{
				Title: "更新清单地址不安全，已拒绝检查更新",
				Cause: err.Error(),
				Fix:   []string{"请确认更新源为可信 HTTPS 地址，或前往 GitHub Releases 查看最新版本。"},
				Err:   err,
			}
		}
	}

	baseClient := cfg.HTTPClient
	if baseClient == nil {
		baseClient = download.DefaultHTTPClient()
	}
	client := CloneHTTPClientWithPolicy(baseClient, allowLoopbackHTTP, cfg.MaxRedirectHops)

	manifest, err := fetchManifestFromMirrors(ctx, client, manifestURLs)
	if err != nil {
		return nil, err
	}

	shouldUpdate, err := EvaluateUpdate(cfg.CurrentVersion, manifest.Version, cfg.AllowPrerelease)
	if err != nil {
		return nil, &ui.UserError{
			Title: "更新版本校验未通过，已拒绝更新",
			Cause: err.Error(),
			Fix:   []string{"请确认更新源返回合法的语义化版本号（SemVer 2.0.0），或前往 GitHub Releases 手动下载。"},
			Err:   err,
		}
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

// Apply resolves the real executable path via os.Executable + filepath.EvalSymlinks,
// refuses in-place updates from archiver ZIP-preview temp folders before making
// any network requests, validates the remote manifest (SemVer 2.0.0, 64-hex SHA-256
// pre-download gate, HTTPS/loopback URLs, and per-hop redirects), downloads to a
// unique staging file, verifies SHA-256 and optional Authenticode signature,
// swaps the executable with .old backup and rollback on failure, and removes all
// .new/.part staging artifacts upon completion.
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
		return &ApplyResult{
			CheckResult: *checkRes,
			Applied:     false,
			TargetPath:  exePath,
		}, nil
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
		return nil, &ui.UserError{
			Title: "更新清单中未找到当前平台的安装包",
			Cause: fmt.Sprintf("未找到 %s 的下载地址或 SHA-256。", platformKey),
			Fix:   []string{"请前往 GitHub Releases 页面手动下载对应版本。"},
		}
	}

	// Pre-download 64-hex SHA-256 format gate (RT-NEW-4): reject malformed
	// digests before downloading multi-megabyte binaries.
	expectedSHA256, err := ValidateSHA256Hex(art.SHA256)
	if err != nil {
		return nil, &ui.UserError{
			Title: "更新清单中的 SHA-256 校验值格式无效，已拒绝更新",
			Cause: err.Error(),
			Fix:   []string{"请确认更新源未被篡改，或前往 GitHub Releases 手动下载。"},
			Err:   err,
		}
	}

	for _, u := range artifactURLs {
		if _, err := ValidateUpdateURL(u, checkRes.AllowLoopbackHTTP); err != nil {
			return nil, &ui.UserError{
				Title: "更新清单包含不安全的下载地址，已拒绝更新",
				Cause: err.Error(),
				Fix:   []string{"请确认更新源为可信 HTTPS 地址，或前往 GitHub Releases 手动下载。"},
				Err:   err,
			}
		}
	}

	baseClient := cfg.HTTPClient
	if baseClient == nil {
		baseClient = download.DefaultHTTPClient()
	}
	client := CloneHTTPClientWithPolicy(baseClient, checkRes.AllowLoopbackHTTP, cfg.MaxRedirectHops)

	removeFn := cfg.RemoveFunc
	if removeFn == nil {
		removeFn = removeWithRetry
	}
	renameFn := cfg.RenameFunc
	if renameFn == nil {
		renameFn = renameWithRetry
	}
	replaceFn := cfg.ReplaceFunc
	if replaceFn == nil {
		replaceFn = replaceFileAtomic
	}
	verifySigFn := cfg.VerifySignatureFunc
	if verifySigFn == nil {
		verifySigFn = VerifyBinarySignature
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
	stagePart := stagePath + ".part"
	legacyNew := exePath + ".new"
	legacyNewPart := legacyNew + ".part"
	defer func() {
		_ = removeFn(stagePart)
		_ = removeFn(stagePath)
		_ = removeFn(stageDir)
		_ = removeFn(legacyNewPart)
		_ = removeFn(legacyNew)
	}()

	if err := download.FetchFileFromMirrors(ctx, client, artifactURLs, stagePath, expectedSHA256, cfg.Progress); err != nil {
		var policyErr *URLPolicyError
		if errors.As(err, &policyErr) {
			return nil, &ui.UserError{
				Title: "更新下载重定向违反安全策略，已拒绝更新",
				Cause: policyErr.Error(),
				Fix:   []string{"请确认更新源及下载跳转全程为可信 HTTPS 地址，或前往 GitHub Releases 手动下载。"},
				Err:   err,
			}
		}
		return nil, err
	}

	stageInfo, statErr := os.Stat(stagePath)
	if statErr != nil || stageInfo.IsDir() || stageInfo.Size() == 0 {
		return nil, &ui.UserError{
			Title: "下载的更新文件无效，已停止更新",
			Cause: "下载结果为空文件或无法读取。",
			Fix:   []string{"请检查网络连接或前往 GitHub Releases 手动下载安装包。"},
			Err:   statErr,
		}
	}

	if err := download.VerifySHA256(stagePath, expectedSHA256); err != nil {
		return nil, &ui.UserError{
			Title: "下载文件 SHA-256 校验未通过，已停止更新",
			Cause: fmt.Sprintf("文件校验不一致：%v", err),
			Fix: []string{
				"为保护电脑安全，已自动删除校验失败的更新文件。",
				"请检查网络是否被劫持或缓存损坏后重新运行。",
			},
			Err: err,
		}
	}

	expectedSigner := strings.TrimSpace(cfg.ExpectedSignerSubject)
	if expectedSigner == "" {
		expectedSigner = strings.TrimSpace(ExpectedSignerSubject)
	}
	if err := verifySigFn(stagePath, expectedSigner); err != nil {
		return nil, &ui.UserError{
			Title: "下载文件数字签名校验未通过，已停止更新",
			Cause: err.Error(),
			Fix: []string{
				"为保护电脑安全，已自动清理未通过签名校验的更新文件。",
				"请前往 GitHub Releases 官方页面手动核验并下载安装包。",
			},
			Err: err,
		}
	}

	if runtime.GOOS != "windows" {
		perm := os.FileMode(0o755)
		if info, statErr := os.Stat(exePath); statErr == nil && !info.IsDir() {
			if existingPerm := info.Mode().Perm(); existingPerm != 0 {
				perm = existingPerm | 0o111
			}
		}
		_ = os.Chmod(stagePath, perm)
	}

	backupPath, err := swapExecutable(stagePath, exePath, runtime.GOOS == "windows" || cfg.ForceBackupSwap, renameFn, replaceFn, removeFn)
	if err != nil {
		return nil, err
	}

	return &ApplyResult{
		CheckResult: *checkRes,
		Applied:     true,
		TargetPath:  exePath,
		BackupPath:  backupPath,
	}, nil
}

func resolveAndGuardExecutablePath(cfg Config) (string, error) {
	exeFn := cfg.ExePathFunc
	if exeFn == nil {
		exeFn = os.Executable
	}
	rawExe, err := exeFn()
	if err != nil {
		return "", fmt.Errorf("定位当前程序路径失败：%w", err)
	}
	trimmed := strings.TrimSpace(rawExe)
	if trimmed == "" {
		return "", errors.New("定位当前程序路径失败：路径为空")
	}

	tempRoots := cfg.TempRoots
	if len(tempRoots) == 0 {
		tempRoots = detect.DefaultTempRoots()
	}
	if err := checkNotZipPreview(trimmed, cfg.AppHome, tempRoots); err != nil {
		return "", err
	}

	exePath := filepath.Clean(trimmed)
	if resolved, evalErr := filepath.EvalSymlinks(exePath); evalErr == nil && strings.TrimSpace(resolved) != "" {
		exePath = filepath.Clean(resolved)
		if err := checkNotZipPreview(exePath, cfg.AppHome, tempRoots); err != nil {
			return "", err
		}
	} else if evalErr != nil && !errors.Is(evalErr, os.ErrNotExist) {
		return "", fmt.Errorf("解析当前程序真实路径失败：%w", evalErr)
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
	fixes := []string{
		"请先将压缩包完整解压到普通目录（如桌面或下载文件夹）后再运行更新。",
	}
	if strings.TrimSpace(appHome) != "" {
		binName := "agent-onboard"
		if runtime.GOOS == "windows" {
			binName = "agent-onboard.exe"
		}
		installedExe := filepath.Join(appHome, "bin", binName)
		fixes = append(fixes, "若已完成过安装，请改在新终端运行 agent-onboard update，或直接运行："+installedExe)
	}
	return &ui.UserError{
		Title:    "当前正从压缩包预览目录运行，已拒绝就地自更新",
		Cause:    fmt.Sprintf("检测到程序位于压缩软件（%s）创建的临时预览目录中（%s）；在预览目录内就地替换会被压缩软件关闭后清理，或导致文件占用失败。", archiver, zp.ExePath),
		Fix:      fixes,
		ExitCode: ui.ExitEnvBlocked,
	}
}

func swapExecutable(
	stagePath, exePath string,
	useBackupSwap bool,
	renameFn func(oldpath, newpath string) error,
	replaceFn func(source, target string) error,
	removeFn func(path string) error,
) (string, error) {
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
		// Roll back original executable from .old backup on swap failure.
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
			if !isManifestRetryableError(err) {
				break
			}
			if attempt < maxAttempts && ctx.Err() == nil {
				delay := time.Duration(attempt) * ManifestRetryBaseDelay
				if delay > 0 {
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

	var policyErr *URLPolicyError
	if len(rawErrs) > 0 && errors.As(errors.Join(rawErrs...), &policyErr) {
		return nil, &ui.UserError{
			Title: "检查更新重定向违反安全策略，已拒绝更新",
			Cause: policyErr.Error(),
			Fix:   []string{"请确认更新源及跳转地址全程为可信 HTTPS 地址，或访问 https://github.com/dingjiai/agent-onboard/releases 查看最新版本。"},
			Err:   errors.Join(rawErrs...),
		}
	}

	return nil, &ui.UserError{
		Title: "检查更新失败",
		Cause: fmt.Sprintf("尝试 %d 个更新清单源均未成功。", len(rawErrs)),
		Fix:   []string{"请检查网络连接，或访问 https://github.com/dingjiai/agent-onboard/releases 查看最新版本。"},
		Err:   errors.Join(rawErrs...),
	}
}

func isManifestRetryableError(err error) bool {
	if err == nil {
		return false
	}
	var policyErr *URLPolicyError
	if errors.As(err, &policyErr) {
		return false
	}
	return download.IsRetryableError(err)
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
	if err != nil {
		return nil, err
	}
	if len(body) > MaxManifestBytes {
		return nil, errors.New("更新清单体积超出安全上限")
	}

	cleanBody := strings.TrimPrefix(string(body), "\xef\xbb\xbf")
	var m Manifest
	if err := json.Unmarshal([]byte(cleanBody), &m); err != nil || strings.TrimSpace(m.Version) == "" {
		return nil, errors.New("更新清单格式无效")
	}
	return &m, nil
}

func retryFileOp(fn func() error) error {
	if fn == nil {
		return nil
	}
	err := fn()
	if err == nil || !isTransientLockErr(err) {
		return err
	}
	for _, delay := range fileOpRetryDelays {
		time.Sleep(delay)
		err = fn()
		if err == nil || !isTransientLockErr(err) {
			return err
		}
	}
	return err
}

func renameWithRetry(oldpath, newpath string) error {
	return retryFileOp(func() error {
		return os.Rename(oldpath, newpath)
	})
}

func removeWithRetry(path string) error {
	return retryFileOp(func() error {
		return os.RemoveAll(path)
	})
}
