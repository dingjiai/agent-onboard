package install

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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
	PinnedPwshTag         = catalog.PinnedPwshTag
	PinnedPwshVersion     = catalog.PinnedPwshVersion
	PinnedPwshSHA256AMD64 = catalog.PinnedPwshSHA256AMD64
	PinnedPwshSHA256ARM64 = catalog.PinnedPwshSHA256ARM64
	DefaultPwshMirrorBase = "https://github.com/PowerShell/PowerShell/releases/download"
)

// DefaultPwshMirrors is the global candidate pool of PowerShell 7 portable zip mirrors.
var DefaultPwshMirrors = catalog.DefaultPwshMirrors

var pwshVersionProbeTimeout = 10 * time.Second

// PwshExePath returns the canonical managed pwsh.exe path (<AppHome>\runtimes\pwsh\pwsh.exe).
func PwshExePath(appHome string) string {
	pwshDir := RuntimeDir(appHome, "pwsh")
	if pwshDir == "" {
		return ""
	}
	return filepath.Join(pwshDir, "pwsh.exe")
}

// PwshInstaller downloads, SHA-256 verifies, and extracts portable PowerShell 7
// (PowerShell-7.7.1-win-x64/arm64.zip, zero-UAC) into <AppHome>/runtimes/pwsh.
type PwshInstaller struct {
	AppHome        string
	State          *state.State
	UsedByAgent    string
	MirrorBaseURL  string
	Mirrors        []string
	ExpectedSHA256 string
	HTTPClient     *http.Client
	ProxyConfig    *netutil.ProxyConfig
	PathStore      PathStore
	Runner         CommandRunner
	TargetOS       string
	TargetArch     string
	Progress       download.ProgressFunc
}

func portablePwshAssetForArch(goarch string) (fileName, sha256Hex string) {
	if goarch == "arm64" {
		return fmt.Sprintf("PowerShell-%s-win-arm64.zip", PinnedPwshVersion), PinnedPwshSHA256ARM64
	}
	return fmt.Sprintf("PowerShell-%s-win-x64.zip", PinnedPwshVersion), PinnedPwshSHA256AMD64
}

// Install downloads, SHA-256 verifies, extracts portable PowerShell 7 into <AppHome>/runtimes/pwsh,
// runs a 10s-bounded self-check, atomically swaps into place, and updates user PATH.
func (p *PwshInstaller) Install(ctx context.Context) error {
	goarch, err := validateWindowsArch(
		p.TargetOS,
		p.TargetArch,
		i18n.T("便携版 PowerShell 7", "Portable PowerShell 7"),
		i18n.T("非 Windows 平台默认自带 POSIX Shell，无需安装便携版 PowerShell 7。", "Non-Windows platforms ship with a native POSIX shell and do not require portable PowerShell 7."),
	)
	if err != nil {
		return err
	}

	assetName, expectedHash := portablePwshAssetForArch(goarch)
	if customHash := strings.TrimSpace(p.ExpectedSHA256); customHash != "" {
		expectedHash = customHash
	}

	paths, err := resolveManagedRuntimePaths(p.AppHome, "pwsh", "PowerShell 7")
	if err != nil {
		return err
	}

	var proxyCfg netutil.ProxyConfig
	if p.ProxyConfig != nil {
		proxyCfg = *p.ProxyConfig
	} else {
		proxyCfg = netutil.ResolveProxy(ctx)
	}
	client := p.HTTPClient
	if client == nil {
		client = netutil.NewHTTPClient(0, proxyCfg)
		defer client.CloseIdleConnections()
	}

	mirrors := resolveMirrors(p.MirrorBaseURL, p.Mirrors, DefaultPwshMirrors, DefaultPwshMirrorBase)
	if strings.TrimSpace(p.MirrorBaseURL) == "" && len(p.Mirrors) == 0 && len(mirrors) > 1 {
		mirrors = netutil.RankMirrors(ctx, client, mirrors, func(base string) string {
			return fmt.Sprintf("%s/%s/%s", strings.TrimRight(base, "/"), PinnedPwshTag, assetName)
		}, netutil.RankOptions{CacheKey: proxyCfg.CacheKey()})
	}

	zipPath := filepath.Join(paths.cacheDir, assetName)
	urls := make([]string, 0, len(mirrors))
	for _, mirror := range mirrors {
		urls = append(urls, fmt.Sprintf("%s/%s/%s", mirror, PinnedPwshTag, assetName))
	}
	if err := download.FetchFileFromMirrors(ctx, client, urls, zipPath, expectedHash, p.Progress); err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(paths.runtimeDir), 0o755); err != nil {
		return fmt.Errorf(i18n.T("创建运行时根目录失败：%w", "failed to create runtime root directory: %w"), err)
	}

	_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
	// PowerShell portable zips place pwsh.exe directly at archive root (StripTopDir = false).
	if err := download.ExtractZip(zipPath, paths.stageDir, false); err != nil {
		_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
		return &ui.UserError{
			Title: i18n.T("解压 PowerShell 7 压缩包失败", "Failed to extract PowerShell 7 archive"),
			Cause: err.Error(),
			Fix:   []string{i18n.T("请检查磁盘空间是否充足，或关闭可能占用该目录的杀毒软件后重试。", "Check that you have enough disk space, or temporarily disable antivirus software locking this directory and retry.")},
			Err:   err,
		}
	}

	stagePwshExe := filepath.Join(paths.stageDir, "pwsh.exe")
	if info, statErr := os.Stat(stagePwshExe); statErr != nil || info.IsDir() {
		_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
		return &ui.UserError{
			Title: i18n.T("PowerShell 7 安装包结构校验未通过", "PowerShell 7 archive layout verification failed"),
			Cause: i18n.Tf("解压目录缺少必需文件：%s", "Extracted directory is missing required binary: %s", stagePwshExe),
			Fix:   []string{i18n.T("请检查安全软件是否隔离了新解压的 pwsh.exe 后重试。", "Check whether security software quarantined the newly extracted pwsh.exe and retry.")},
		}
	}

	probeArgs := []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "$PSVersionTable.PSVersion.ToString()"}
	out, err := runBoundedVersionProbe(ctx, p.Runner, pwshVersionProbeTimeout, stagePwshExe, probeArgs, nil)
	if err != nil {
		_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
		return &ui.UserError{
			Title: i18n.T("PowerShell 7 安装后自检未通过", "PowerShell 7 post-install self-check failed"),
			Cause: i18n.Tf("执行 %s 自检失败：%v（%s）", "Failed to self-check %s: %v (%s)", stagePwshExe, err, strings.TrimSpace(out)),
			Fix:   []string{i18n.T("请检查是否有安全软件拦截了新解压的 pwsh.exe。", "Check whether security software blocked the newly extracted pwsh.exe.")},
			Err:   err,
		}
	}

	if err := replaceDirectoryAtomically(paths.stageDir, paths.runtimeDir, fsutil.RenameWithRetry); err != nil {
		low := strings.ToLower(err.Error())
		if runtime.GOOS == "windows" && (errors.Is(err, os.ErrPermission) || strings.Contains(low, "access is denied") || strings.Contains(low, "being used by another process")) {
			return &ui.UserError{
				Title: i18n.T("更新托管 PowerShell 7 失败：文件正被占用", "Failed to update managed PowerShell 7: files are in use"),
				Cause: i18n.Tf("替换 %s 时被系统拒绝访问（%v），通常是因为有终端正在运行 pwsh.exe。", "Access denied while replacing %s (%v), usually because a terminal is currently running pwsh.exe.", paths.runtimeDir, err),
				Fix:   []string{i18n.T("请先关闭正在运行 PowerShell 7 的终端窗口，然后重试。", "Close any terminal running PowerShell 7, then try again.")},
				Err:   err,
			}
		}
		return fmt.Errorf(i18n.T("部署 PowerShell 7 目录失败：%w", "failed to deploy PowerShell 7 directory: %w"), err)
	}
	_ = fsutil.RemoveStrictDescendant(paths.appHome, zipPath)

	ver := catalog.NormalizeVersion(out)
	if ver == "" {
		ver = PinnedPwshVersion
	}
	return recordRuntimeInstallAndPath(runtimeRegistration{
		AppHome:     paths.appHome,
		RuntimeID:   "pwsh",
		InstallKind: state.InstallKindPortableZip,
		Label:       "PowerShell 7",
		InstallDir:  paths.runtimeDir,
		PathDir:     paths.runtimeDir,
		Version:     ver,
		State:       p.State,
		PathStore:   p.PathStore,
	})
}
