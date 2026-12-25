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
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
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
	RetryBaseDelay      time.Duration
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

// StagedUpdate holds a pre-downloaded, SHA-256 verified update binary staged in a
// private temporary directory, ready for atomic Commit into TargetPath.
type StagedUpdate struct {
	CheckResult
	TargetPath           string
	StagedBinaryPath     string
	ExpectedBinarySHA256 string
	CleanupDir           string
}

// Cleanup removes the temporary staging directory created by Stage.
func (s *StagedUpdate) Cleanup() {
	if s == nil || strings.TrimSpace(s.CleanupDir) == "" {
		return
	}
	_ = fsutil.RemoveAllWithRetry(s.CleanupDir)
	s.CleanupDir = ""
}

// IsExecutableDirWritable performs a read-only check of whether the directory
// containing exePath is writable by the current process.
func IsExecutableDirWritable(exePath string) bool {
	trimmed := strings.TrimSpace(exePath)
	if trimmed == "" {
		return false
	}
	res := detect.InspectDirWritableReadOnly(filepath.Dir(trimmed))
	return res != nil && *res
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

func policyHTTPClient(cfg Config, allowLoopbackHTTP bool) (*http.Client, func()) {
	baseClient := cfg.HTTPClient
	cleanup := func() {}
	if baseClient == nil {
		baseClient = download.DefaultHTTPClient()
		cleanup = baseClient.CloseIdleConnections
	}
	return CloneHTTPClientWithPolicy(baseClient, allowLoopbackHTTP, cfg.MaxRedirectHops), cleanup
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
		return []string{envManifest}, cfg.AllowLoopbackHTTP || IsStrictLoopbackHTTPURL(envManifest)
	}
	if envMirror := strings.TrimSpace(getenv("AGENT_ONBOARD_MIRROR")); envMirror != "" {
		manifestURL := ManifestURLFromBase(envMirror)
		return []string{manifestURL}, cfg.AllowLoopbackHTTP || IsStrictLoopbackHTTPURL(manifestURL)
	}

	allowLoopbackHTTP = cfg.AllowLoopbackHTTP
	customBases := len(cfg.UpdateBases) > 0
	bases := DefaultUpdateBases
	if customBases {
		bases = cfg.UpdateBases
	}
	for _, b := range bases {
		if u := ManifestURLFromBase(b); u != "" {
			urls = append(urls, u)
			if customBases && IsStrictLoopbackHTTPURL(u) {
				allowLoopbackHTTP = true
			}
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
			return nil, updateUserErr(
				i18n.T("更新清单地址不安全，已拒绝检查更新", "Unsafe update manifest URL; update check refused"),
				err.Error(),
				i18n.T("请确认更新源为可信 HTTPS 地址，或前往 GitHub Releases 查看最新版本。", "Confirm the update source uses a trusted HTTPS URL, or check GitHub Releases for the latest version."),
				err,
			)
		}
	}
	client, closeClient := policyHTTPClient(cfg, allowLoopbackHTTP)
	defer closeClient()
	if len(manifestURLs) > 1 && len(cfg.UpdateBases) == 0 && strings.TrimSpace(cfg.ExplicitManifestURL) == "" && strings.TrimSpace(cfg.UpdateManifestURL) == "" {
		manifestURLs = netutil.RankMirrors(ctx, client, manifestURLs, nil, netutil.RankOptions{
			Timeout:     3 * time.Second,
			GraceWindow: 300 * time.Millisecond,
		})
	}
	manifest, err := fetchManifestFromMirrors(ctx, client, manifestURLs, cfg.RetryBaseDelay)
	if err != nil {
		return nil, err
	}
	shouldUpdate, err := EvaluateUpdate(cfg.CurrentVersion, manifest.Version, cfg.AllowPrerelease)
	if err != nil {
		return nil, updateUserErr(
			i18n.T("更新版本校验未通过，已拒绝更新", "Update version validation failed; update refused"),
			err.Error(),
			i18n.T("请确认更新源返回合法的语义化版本号（SemVer 2.0.0），或前往 GitHub Releases 手动下载。", "Confirm the update source returns a valid SemVer 2.0.0 version, or download manually from GitHub Releases."),
			err,
		)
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

// Stage checks manifest.json and, when a newer version is available, downloads
// and verifies the new binary into a temporary directory (preferring art.Zip
// when available and falling back to the raw binary).
func Stage(ctx context.Context, cfg Config) (*StagedUpdate, error) {
	exePath, err := resolveAndGuardExecutablePath(cfg)
	if err != nil {
		return nil, err
	}
	checkRes, err := Check(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if !checkRes.UpdateAvailable {
		return &StagedUpdate{CheckResult: *checkRes, TargetPath: exePath}, nil
	}
	if cfg.OnNewVersion != nil {
		cfg.OnNewVersion(cfg.CurrentVersion, checkRes.RemoteVersion)
	}

	platformKey := strings.TrimSpace(cfg.TargetPlatform)
	if platformKey == "" {
		platformKey = runtime.GOOS + "/" + runtime.GOARCH
	}
	art, ok := checkRes.Manifest.Artifacts[platformKey]
	if !ok || strings.TrimSpace(art.SHA256) == "" {
		return nil, updateUserErr(
			i18n.T("更新清单中未找到当前平台的安装包", "No package found in update manifest for this platform"),
			i18n.Tf("未找到 %s 的下载地址或 SHA-256。", "Download URL or SHA-256 not found for %s.", platformKey),
			i18n.T("请前往 GitHub Releases 页面手动下载对应版本。", "Please download the matching release manually from GitHub Releases."),
			nil,
		)
	}
	expectedBinSHA256, err := download.ValidateSHA256Hex(art.SHA256)
	if err != nil {
		return nil, updateUserErr(
			i18n.T("更新清单中的 SHA-256 校验值格式无效，已拒绝更新", "Invalid SHA-256 checksum format in update manifest; update refused"),
			err.Error(),
			i18n.T("请确认更新源未被篡改，或前往 GitHub Releases 手动下载。", "Verify the update source has not been tampered with, or download manually from GitHub Releases."),
			err,
		)
	}

	var (
		useZip            bool
		zipURLs           []string
		expectedZipSHA256 string
	)
	if art.Zip != nil && len(art.Zip.CandidateURLs()) > 0 && strings.TrimSpace(art.Zip.SHA256) != "" {
		zSHA, zErr := download.ValidateSHA256Hex(art.Zip.SHA256)
		if zErr != nil {
			return nil, updateUserErr(
				i18n.T("更新清单中的压缩包 SHA-256 格式无效，已拒绝更新", "Invalid archive SHA-256 format in update manifest; update refused"),
				zErr.Error(),
				i18n.T("请确认更新源未被篡改，或前往 GitHub Releases 手动下载。", "Verify the update source has not been tampered with, or download manually from GitHub Releases."),
				zErr,
			)
		}
		zURLs := art.Zip.CandidateURLs()
		for _, u := range zURLs {
			if _, uErr := ValidateUpdateURL(u, checkRes.AllowLoopbackHTTP); uErr != nil {
				return nil, updateUserErr(
					i18n.T("更新清单包含不安全的压缩包下载地址，已拒绝更新", "Update manifest contains an unsafe archive download URL; update refused"),
					uErr.Error(),
					i18n.T("请确认更新源为可信 HTTPS 地址，或前往 GitHub Releases 手动下载。", "Confirm the update source uses a trusted HTTPS URL, or download manually from GitHub Releases."),
					uErr,
				)
			}
		}
		useZip = true
		zipURLs = zURLs
		expectedZipSHA256 = zSHA
	}

	artifactURLs := art.CandidateURLs()
	if !useZip {
		if len(artifactURLs) == 0 {
			return nil, updateUserErr(
				i18n.T("更新清单中未找到当前平台的安装包", "No package found in update manifest for this platform"),
				i18n.Tf("未找到 %s 的下载地址。", "Download URL not found for %s.", platformKey),
				i18n.T("请前往 GitHub Releases 页面手动下载对应版本。", "Please download the matching release manually from GitHub Releases."),
				nil,
			)
		}
		for _, u := range artifactURLs {
			if _, uErr := ValidateUpdateURL(u, checkRes.AllowLoopbackHTTP); uErr != nil {
				return nil, updateUserErr(
					i18n.T("更新清单包含不安全的下载地址，已拒绝更新", "Update manifest contains an unsafe download URL; update refused"),
					uErr.Error(),
					i18n.T("请确认更新源为可信 HTTPS 地址，或前往 GitHub Releases 手动下载。", "Confirm the update source uses a trusted HTTPS URL, or download manually from GitHub Releases."),
					uErr,
				)
			}
		}
	}

	client, closeClient := policyHTTPClient(cfg, checkRes.AllowLoopbackHTTP)
	defer closeClient()
	tmpDir, err := os.MkdirTemp("", "agent-onboard-update-*")
	if err != nil {
		return nil, fmt.Errorf(i18n.T("创建更新临时目录失败：%w", "failed to create temporary update directory: %w"), err)
	}
	keepTmpDir := false
	defer func() {
		if !keepTmpDir {
			_ = fsutil.RemoveAllWithRetry(tmpDir)
		}
	}()

	var stagedBinPath string
	var zipErr error
	if useZip {
		if len(zipURLs) > 1 && len(cfg.UpdateBases) == 0 {
			zipURLs = netutil.RankMirrors(ctx, client, zipURLs, nil, netutil.RankOptions{})
		}
		zipPath := filepath.Join(tmpDir, "update.zip")
		if err := download.FetchFileFromMirrors(ctx, client, zipURLs, zipPath, expectedZipSHA256, cfg.Progress); err != nil {
			var policyErr *URLPolicyError
			if errors.As(err, &policyErr) {
				return nil, updateUserErr(
					i18n.T("更新下载重定向违反安全策略，已拒绝更新", "Update download redirect violated security policy; update refused"),
					policyErr.Error(),
					i18n.T("请确认更新源及下载跳转全程为可信 HTTPS 地址，或前往 GitHub Releases 手动下载。", "Confirm the update source and all redirect hops use trusted HTTPS URLs, or download manually from GitHub Releases."),
					err,
				)
			}
			zipErr = err
		} else {
			extractDir := filepath.Join(tmpDir, "extracted")
			if err := download.ExtractZip(zipPath, extractDir, false); err != nil {
				zipErr = updateUserErr(
					i18n.T("解压更新安装包失败，已停止更新", "Failed to extract update archive; update stopped"),
					err.Error(),
					i18n.T("请检查磁盘空间或前往 GitHub Releases 手动下载安装包。", "Check available disk space or download the package manually from GitHub Releases."),
					err,
				)
			} else {
				_ = os.Remove(zipPath)
				extractedBin, findErr := findExtractedBinary(extractDir, platformKey, filepath.Base(exePath))
				if findErr != nil {
					zipErr = updateUserErr(
						i18n.T("更新压缩包中未找到可执行程序", "Executable not found in update archive"),
						findErr.Error(),
						i18n.T("请前往 GitHub Releases 页面手动下载对应版本。", "Please download the matching release manually from GitHub Releases."),
						findErr,
					)
				} else if err := download.VerifySHA256(extractedBin, expectedBinSHA256); err != nil {
					return nil, updateUserErr(
						i18n.T("解压后的程序 SHA-256 校验未通过，已拒绝更新", "Extracted binary failed SHA-256 verification; update refused"),
						err.Error(),
						i18n.T("请确认更新源未被篡改，或前往 GitHub Releases 手动下载。", "Verify the update source has not been tampered with, or download manually from GitHub Releases."),
						err,
					)
				} else {
					stagedBinPath = extractedBin
				}
			}
		}
		if zipErr != nil && (ctx.Err() != nil || len(artifactURLs) == 0) {
			return nil, zipErr
		}
	}
	if stagedBinPath == "" {
		for _, u := range artifactURLs {
			if _, uErr := ValidateUpdateURL(u, checkRes.AllowLoopbackHTTP); uErr != nil {
				return nil, updateUserErr(
					i18n.T("更新清单包含不安全的下载地址，已拒绝更新", "Update manifest contains an unsafe download URL; update refused"),
					uErr.Error(),
					i18n.T("请确认更新源为可信 HTTPS 地址，或前往 GitHub Releases 手动下载。", "Confirm the update source uses a trusted HTTPS URL, or download manually from GitHub Releases."),
					uErr,
				)
			}
		}
		if len(artifactURLs) > 1 && len(cfg.UpdateBases) == 0 {
			artifactURLs = netutil.RankMirrors(ctx, client, artifactURLs, nil, netutil.RankOptions{})
		}
		stagedBinPath = filepath.Join(tmpDir, filepath.Base(exePath)+".new")
		if err := download.FetchFileFromMirrors(ctx, client, artifactURLs, stagedBinPath, expectedBinSHA256, cfg.Progress); err != nil {
			var policyErr *URLPolicyError
			if errors.As(err, &policyErr) {
				return nil, updateUserErr(
					i18n.T("更新下载重定向违反安全策略，已拒绝更新", "Update download redirect violated security policy; update refused"),
					policyErr.Error(),
					i18n.T("请确认更新源及下载跳转全程为可信 HTTPS 地址，或前往 GitHub Releases 手动下载。", "Confirm the update source and all redirect hops use trusted HTTPS URLs, or download manually from GitHub Releases."),
					err,
				)
			}
			return nil, err
		}
	}

	if fi, statErr := os.Stat(stagedBinPath); statErr != nil || fi.IsDir() || fi.Size() == 0 {
		return nil, updateUserErr(
			i18n.T("下载的更新文件无效，已停止更新", "Downloaded update file is invalid; update stopped"),
			i18n.T("下载结果为空文件或无法读取。", "The downloaded file is empty or unreadable."),
			i18n.T("请检查网络连接或前往 GitHub Releases 手动下载安装包。", "Check your network connection or download the package manually from GitHub Releases."),
			statErr,
		)
	}

	keepTmpDir = true
	return &StagedUpdate{
		CheckResult:          *checkRes,
		TargetPath:           exePath,
		StagedBinaryPath:     stagedBinPath,
		ExpectedBinarySHA256: expectedBinSHA256,
		CleanupDir:           tmpDir,
	}, nil
}

func findExtractedBinary(extractDir, platformKey, currentExeBase string) (string, error) {
	candidates := []string{}
	if strings.HasPrefix(strings.ToLower(platformKey), "windows/") {
		candidates = append(candidates, "agent-onboard.exe")
	} else {
		candidates = append(candidates, "agent-onboard")
	}
	if currentExeBase != "" && !strings.EqualFold(currentExeBase, candidates[0]) {
		candidates = append(candidates, currentExeBase)
	}
	for _, name := range candidates {
		p := filepath.Join(extractDir, name)
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return p, nil
		}
	}
	entries, err := os.ReadDir(extractDir)
	if err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			low := strings.ToLower(e.Name())
			if strings.HasPrefix(low, "agent-onboard") && (strings.HasSuffix(low, ".exe") || !strings.Contains(low, ".")) {
				return filepath.Join(extractDir, e.Name()), nil
			}
		}
	}
	return "", fmt.Errorf(i18n.T("在解压目录 %s 中未找到 agent-onboard 可执行文件", "agent-onboard executable not found in extracted directory %s"), extractDir)
}

// Commit copies a previously staged binary into a private staging directory
// next to TargetPath, re-verifies its SHA-256 to eliminate %TEMP% TOCTOU risks,
// and atomically swaps it into place.
func Commit(staged *StagedUpdate, cfg Config) (*ApplyResult, error) {
	if staged == nil || !staged.UpdateAvailable {
		return nil, errors.New(i18n.T("没有已就绪的待提交更新", "no staged update is ready to commit"))
	}
	defer staged.Cleanup()

	exePath := strings.TrimSpace(staged.TargetPath)
	if exePath == "" || strings.TrimSpace(staged.StagedBinaryPath) == "" || strings.TrimSpace(staged.ExpectedBinarySHA256) == "" {
		return nil, errors.New(i18n.T("暂存更新元数据不完整，无法提交替换", "staged update metadata is incomplete; cannot commit replacement"))
	}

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
		return nil, fmt.Errorf(i18n.T("准备更新暂存目录失败：%w", "failed to prepare update staging directory: %w"), err)
	}
	stageDir, err := os.MkdirTemp(exeDir, "."+filepath.Base(exePath)+".stage-*")
	if err != nil {
		return nil, fmt.Errorf(i18n.T("创建更新暂存目录失败：%w", "failed to create update staging directory: %w"), err)
	}
	stagePath := filepath.Join(stageDir, filepath.Base(exePath)+".new")
	defer func() {
		for _, p := range []string{stagePath + ".part", stagePath, stageDir, exePath + ".new.part", exePath + ".new"} {
			_ = removeFn(p)
		}
	}()

	if err := copyFileSynced(staged.StagedBinaryPath, stagePath); err != nil {
		return nil, fmt.Errorf(i18n.T("复制暂存更新文件失败：%w", "failed to copy staged update binary: %w"), err)
	}

	// Re-verify SHA-256 on the private copy inside exeDir to prevent %TEMP% TOCTOU tampering.
	if err := download.VerifySHA256(stagePath, staged.ExpectedBinarySHA256); err != nil {
		return nil, updateUserErr(
			i18n.T("更新文件二次 SHA-256 校验未通过，已拒绝替换", "Secondary SHA-256 verification of staged binary failed; replacement refused"),
			err.Error(),
			i18n.T("临时目录中的更新文件可能已被修改，请重新检查更新。", "The staged update file in the temporary directory may have been modified; please check for updates again."),
			err,
		)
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
	return &ApplyResult{CheckResult: staged.CheckResult, Applied: true, TargetPath: exePath, BackupPath: backupPath}, nil
}

func copyFileSynced(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		return err
	}
	return dst.Close()
}

func Apply(ctx context.Context, cfg Config) (*ApplyResult, error) {
	staged, err := Stage(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if !staged.UpdateAvailable {
		return &ApplyResult{CheckResult: staged.CheckResult, Applied: false, TargetPath: staged.TargetPath}, nil
	}
	return Commit(staged, cfg)
}

func resolveAndGuardExecutablePath(cfg Config) (string, error) {
	exeFn := cfg.ExePathFunc
	if exeFn == nil {
		exeFn = os.Executable
	}
	rawExe, err := exeFn()
	if err != nil || strings.TrimSpace(rawExe) == "" {
		return "", fmt.Errorf(i18n.T("定位当前程序路径失败：%v", "failed to locate current executable path: %v"), err)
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
		archiver = i18n.T("压缩包预览", "archive preview")
	}
	fixes := []string{i18n.T("请先将压缩包完整解压到普通目录（如桌面或下载文件夹）后再运行更新。", "Extract the entire archive to a normal folder (such as Desktop or Downloads) before running update.")}
	if strings.TrimSpace(appHome) != "" {
		binName := "agent-onboard"
		if runtime.GOOS == "windows" {
			binName = "agent-onboard.exe"
		}
		fixes = append(fixes, i18n.T("若已完成过安装，请改在新终端运行 agent-onboard update，或直接运行：", "If already installed, open a new terminal and run agent-onboard update, or run: ")+filepath.Join(appHome, "bin", binName))
	}
	return &ui.UserError{
		Title:    i18n.T("当前正从压缩包预览目录运行，已拒绝就地自更新", "Running from an archive preview folder; in-place self-update refused"),
		Cause:    i18n.Tf("检测到程序位于压缩软件（%s）创建的临时预览目录中（%s）；在预览目录内就地替换会被压缩软件关闭后清理。", "Detected executable inside a temporary preview folder created by %s (%s); updating in place would be wiped when the archive tool closes.", archiver, zp.ExePath),
		Fix:      fixes,
		ExitCode: ui.ExitEnvBlocked,
	}
}

func swapExecutable(stagePath, exePath string, useBackupSwap bool, renameFn, replaceFn func(string, string) error, removeFn func(string) error) (string, error) {
	if !useBackupSwap {
		if err := replaceFn(stagePath, exePath); err != nil {
			return "", fmt.Errorf(i18n.T("写入新版程序失败：%w", "failed to write updated binary: %w"), err)
		}
		return "", nil
	}
	return fsutil.SwapFileWithOld(stagePath, exePath, renameFn, replaceFn, removeFn)
}

func fetchManifestFromMirrors(ctx context.Context, client *http.Client, manifestURLs []string, retryBaseDelay time.Duration) (*Manifest, error) {
	var parsed *Manifest
	timeout := ManifestFetchTimeout
	if len(manifestURLs) > 1 && timeout > 6*time.Second {
		timeout = 6 * time.Second
	}
	if retryBaseDelay <= 0 {
		retryBaseDelay = ManifestRetryBaseDelay
	}
	_, err := download.FetchBytesFromMirrors(ctx, manifestURLs, download.FetchBytesOptions{
		Client:         client,
		MaxBytes:       MaxManifestBytes,
		Timeout:        timeout,
		MaxAttempts:    3,
		RetryBaseDelay: retryBaseDelay,
		ShouldStopRetry: func(err error) bool {
			var policyErr *URLPolicyError
			if errors.As(err, &policyErr) {
				return true
			}
			cat, _ := netutil.ClassifyNetworkError(err, netutil.ProxyConfig{})
			return cat == "proxy" || cat == "dns"
		},
		Validate: func(body []byte) error {
			var m Manifest
			if err := json.Unmarshal([]byte(strings.TrimPrefix(string(body), "\xef\xbb\xbf")), &m); err != nil || strings.TrimSpace(m.Version) == "" {
				return errors.New(i18n.T("更新清单格式无效", "invalid update manifest format"))
			}
			parsed = &m
			return nil
		},
	})
	if err == nil {
		return parsed, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var policyErr *URLPolicyError
	if errors.As(err, &policyErr) {
		return nil, updateUserErr(
			i18n.T("检查更新重定向违反安全策略，已拒绝更新", "Update check redirect violated security policy; update refused"),
			policyErr.Error(),
			i18n.T("请确认更新源及跳转地址全程为可信 HTTPS 地址，或访问 GitHub Releases 查看最新版本。", "Confirm the update source and all redirect URLs use trusted HTTPS, or visit GitHub Releases for the latest version."),
			err,
		)
	}
	fixes := []string{}
	if _, netHint := netutil.ClassifyNetworkError(err, netutil.ProxyConfig{}); strings.TrimSpace(netHint) != "" {
		fixes = append(fixes, netHint)
	}
	fixes = append(fixes, i18n.T("请检查网络连接，或访问 https://github.com/dingjiai/agent-onboard/releases 查看最新版本。", "Check your network connection, or visit https://github.com/dingjiai/agent-onboard/releases for the latest version."))
	return nil, &ui.UserError{
		Title: i18n.T("检查更新失败", "Update check failed"),
		Cause: i18n.Tf("尝试 %d 个更新清单源均未成功。", "All %d update manifest source(s) failed.", len(manifestURLs)),
		Fix:   fixes,
		Err:   err,
	}
}
