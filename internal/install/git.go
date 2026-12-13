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
	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	// PinnedGitTag and PinnedGitVersion lock a verified official Git for Windows PortableGit
	// release (shipping full bin\bash.exe, usr\bin\bash.exe, usr\bin\cygpath.exe, and cmd\git.exe,
	// unlike MinGit which omits bash.exe) so domestic users never depend on api.github.com.
	PinnedGitTag         = "v2.56.1.windows.2"
	PinnedGitVersion     = "2.56.1.2"
	PinnedGitSHA256AMD64 = "61c3b2828a05e801c8b0f70abfd6df3d8af8c25dfd117d96aadb28f6f326f391"
	PinnedGitSHA256ARM64 = "6f417e0941afd7fb2db81ffea2984bb77b8df23e595cb183bc38fb3b6d43e30e"
	DefaultGitMirrorBase = "https://registry.npmmirror.com/-/binary/git-for-windows"
)

// DefaultGitMirrors is the global candidate pool of Git for Windows release mirrors.
var DefaultGitMirrors = []string{
	"https://github.com/git-for-windows/git/releases/download",
	"https://registry.npmmirror.com/-/binary/git-for-windows",
	"https://npmmirror.com/mirrors/git-for-windows",
}

var gitVersionProbeTimeout = 10 * time.Second

// GitBashPath returns the canonical managed bash.exe path (<AppHome>\runtimes\git\bin\bash.exe).
func GitBashPath(appHome string) string {
	gitDir := RuntimeDir(appHome, "git")
	if gitDir == "" {
		return ""
	}
	return filepath.Join(gitDir, "bin", "bash.exe")
}

// GitCmdDir returns the canonical managed Git cmd directory (<AppHome>\runtimes\git\cmd).
func GitCmdDir(appHome string) string {
	gitDir := RuntimeDir(appHome, "git")
	if gitDir == "" {
		return ""
	}
	return filepath.Join(gitDir, "cmd")
}

// GitInstaller downloads, SHA-256 verifies, and silently extracts portable Git for Windows
// (PortableGit-*.7z.exe, asInvoker zero-UAC) into <AppHome>/runtimes/git.
type GitInstaller struct {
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
	ExtractFn      func(ctx context.Context, sfxExe, stageDir string) error
	TargetOS       string
	TargetArch     string
	Progress       download.ProgressFunc
}

func portableGitAssetForArch(goarch string) (fileName, sha256Hex string) {
	if goarch == "arm64" {
		return fmt.Sprintf("PortableGit-%s-arm64.7z.exe", PinnedGitVersion), PinnedGitSHA256ARM64
	}
	return fmt.Sprintf("PortableGit-%s-64-bit.7z.exe", PinnedGitVersion), PinnedGitSHA256AMD64
}

// Install downloads, SHA-256 verifies, and silently extracts PortableGit into <AppHome>/runtimes/git,
// registers <AppHome>/runtimes/git/cmd on user PATH, and records reference-counted state.
func (g *GitInstaller) Install(ctx context.Context) error {
	goarch, err := validateWindowsArch(
		g.TargetOS,
		g.TargetArch,
		i18n.T("便携版 Git Bash", "Portable Git Bash"),
		i18n.T("Linux / macOS 默认自带 bash，可直接使用。", "Linux / macOS already includes bash by default and can be used directly."),
	)
	if err != nil {
		return err
	}

	assetName, expectedHash := portableGitAssetForArch(goarch)
	if customHash := strings.TrimSpace(g.ExpectedSHA256); customHash != "" {
		expectedHash = customHash
	}

	paths, err := resolveManagedRuntimePaths(g.AppHome, "git", i18n.T("便携版 Git", "Portable Git"))
	if err != nil {
		return err
	}

	var proxyCfg netutil.ProxyConfig
	if g.ProxyConfig != nil {
		proxyCfg = *g.ProxyConfig
	} else {
		proxyCfg = netutil.ResolveProxy(ctx)
	}
	client := g.HTTPClient
	if client == nil {
		client = netutil.NewHTTPClient(0, proxyCfg)
		defer client.CloseIdleConnections()
	}

	mirrors := resolveMirrors(g.MirrorBaseURL, g.Mirrors, DefaultGitMirrors, DefaultGitMirrorBase)
	if strings.TrimSpace(g.MirrorBaseURL) == "" && len(g.Mirrors) == 0 && len(mirrors) > 1 {
		mirrors = netutil.RankMirrors(ctx, client, mirrors, func(base string) string {
			return fmt.Sprintf("%s/%s/%s", strings.TrimRight(base, "/"), PinnedGitTag, assetName)
		}, netutil.RankOptions{CacheKey: proxyCfg.CacheKey()})
	}
	sfxPath, err := g.downloadArchive(ctx, client, mirrors, assetName, expectedHash, paths.cacheDir)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(paths.runtimeDir), 0o755); err != nil {
		return fmt.Errorf(i18n.T("创建运行时根目录失败：%w", "failed to create runtime root directory: %w"), err)
	}
	_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
	if err := os.MkdirAll(paths.stageDir, 0o755); err != nil {
		return fmt.Errorf(i18n.T("创建便携版 Git 暂存目录失败：%w", "failed to create Portable Git staging directory: %w"), err)
	}

	if err := g.extractPortableGitSFX(ctx, sfxPath, paths.stageDir); err != nil {
		_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
		return &ui.UserError{
			Title: i18n.T("解压便携版 Git Bash 失败", "Failed to extract Portable Git Bash"),
			Cause: err.Error(),
			Fix: []string{
				i18n.T("请检查磁盘空间是否充足，或关闭可能拦截 7z 自解压程序的安全软件后重试。", "Check that you have enough disk space, or temporarily disable security software that may block 7z self-extracting archives and retry."),
				i18n.T("也可手动从 https://git-scm.com/downloads/win（或镜像 https://npmmirror.com/mirrors/git-for-windows/）下载安装 Git for Windows。", "You can also manually download and install Git for Windows from https://git-scm.com/downloads/win (or mirror https://npmmirror.com/mirrors/git-for-windows/)."),
			},
			Err: err,
		}
	}

	extractedRoot := paths.stageDir
	if _, statErr := os.Stat(filepath.Join(extractedRoot, "bin", "bash.exe")); statErr != nil {
		nested := filepath.Join(paths.stageDir, "PortableGit")
		if info, nErr := os.Stat(filepath.Join(nested, "bin", "bash.exe")); nErr == nil && !info.IsDir() {
			extractedRoot = nested
		}
	}

	stageBash := filepath.Join(extractedRoot, "bin", "bash.exe")
	stageUsrBash := filepath.Join(extractedRoot, "usr", "bin", "bash.exe")
	stageGit := filepath.Join(extractedRoot, "cmd", "git.exe")
	for _, reqBin := range []string{stageBash, stageUsrBash, stageGit} {
		info, statErr := os.Stat(reqBin)
		if statErr != nil || info.IsDir() {
			_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
			return &ui.UserError{
				Title: i18n.T("便携版 Git Bash 安装后校验未通过", "Portable Git Bash post-install verification failed"),
				Cause: i18n.Tf("解压目录缺少必需组件：%s", "Extracted directory is missing required component: %s", reqBin),
				Fix:   []string{i18n.T("请检查安全软件是否隔离了新解压的 bash.exe 或 git.exe 后重试。", "Check whether security software quarantined the newly extracted bash.exe or git.exe, then retry.")},
			}
		}
	}

	gitVer, err := runBoundedVersionProbe(ctx, g.Runner, gitVersionProbeTimeout, stageGit, []string{"--version"}, nil)
	if err != nil {
		_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
		return &ui.UserError{
			Title: i18n.T("便携版 Git 安装后自检未通过", "Portable Git post-install self-check failed"),
			Cause: i18n.Tf("执行 %s --version 失败：%v", "Failed to run %s --version: %v", stageGit, err),
			Fix:   []string{i18n.T("请检查是否有安全软件拦截了新解压的 git.exe。", "Check whether security software blocked the newly extracted git.exe.")},
			Err:   err,
		}
	}
	if _, err := runBoundedVersionProbe(ctx, g.Runner, gitVersionProbeTimeout, stageBash, []string{"--version"}, nil); err != nil {
		_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
		return &ui.UserError{
			Title: i18n.T("便携版 Git Bash 自检未通过", "Portable Git Bash self-check failed"),
			Cause: i18n.Tf("执行 %s --version 失败：%v", "Failed to run %s --version: %v", stageBash, err),
			Fix:   []string{i18n.T("请检查是否有安全软件拦截了新解压的 bash.exe。", "Check whether security software blocked the newly extracted bash.exe.")},
			Err:   err,
		}
	}

	if err := replaceDirectoryAtomically(extractedRoot, paths.runtimeDir, fsutil.RenameWithRetry); err != nil {
		_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
		low := strings.ToLower(err.Error())
		if runtime.GOOS == "windows" && (errors.Is(err, os.ErrPermission) || strings.Contains(low, "access is denied") || strings.Contains(low, "being used by another process")) {
			return &ui.UserError{
				Title: i18n.T("更新托管便携版 Git 失败：文件正被占用", "Failed to update managed Portable Git: files are in use"),
				Cause: i18n.Tf("替换 %s 时被系统拒绝访问（%v），通常是因为有终端或进程正在运行 bash.exe / git.exe。", "Access denied while replacing %s (%v), usually because a terminal or process is currently running bash.exe / git.exe.", paths.runtimeDir, err),
				Fix:   []string{i18n.T("请先关闭正在运行的 Git Bash 或终端窗口，然后重试。", "Close any running Git Bash or terminal windows, then try again.")},
				Err:   err,
			}
		}
		return fmt.Errorf(i18n.T("部署便携版 Git Bash 目录失败：%w", "failed to deploy Portable Git Bash directory: %w"), err)
	}
	if extractedRoot != paths.stageDir {
		_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
	}
	_ = fsutil.RemoveStrictDescendant(paths.appHome, sfxPath)

	ver := catalog.NormalizeVersion(gitVer)
	if ver == "" {
		ver = PinnedGitVersion
	}
	return recordRuntimeInstallAndPath(runtimeRegistration{
		AppHome:     paths.appHome,
		RuntimeID:   "git",
		InstallKind: state.InstallKindPortableGit,
		Label:       i18n.T("便携版 Git", "Portable Git"),
		InstallDir:  paths.runtimeDir,
		PathDir:     filepath.Join(paths.runtimeDir, "cmd"),
		Version:     ver,
		State:       g.State,
		PathStore:   g.PathStore,
	})
}

func (g *GitInstaller) downloadArchive(
	ctx context.Context,
	client *http.Client,
	mirrors []string,
	assetName, expectedHash, cacheDir string,
) (string, error) {
	sfxPath := filepath.Join(cacheDir, assetName)
	urls := make([]string, 0, len(mirrors))
	for _, mirror := range mirrors {
		urls = append(urls, fmt.Sprintf("%s/%s/%s", mirror, PinnedGitTag, assetName))
	}
	if err := download.FetchFileFromMirrors(ctx, client, urls, sfxPath, expectedHash, g.Progress); err != nil {
		return "", err
	}
	return sfxPath, nil
}

// BuildPortableGitSFXArgs constructs the silent 7z SFX CLI arguments (-y -o.)
// executed with cmd.Dir set to stageDir.
func BuildPortableGitSFXArgs(_ string) []string {
	return []string{"-y", "-o."}
}

func (g *GitInstaller) extractPortableGitSFX(ctx context.Context, sfxExe, stageDir string) error {
	if g.ExtractFn != nil {
		return g.ExtractFn(ctx, sfxExe, stageDir)
	}
	args := BuildPortableGitSFXArgs(stageDir)
	extractCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	if g.Runner != nil {
		out, err := g.Runner(extractCtx, sfxExe, args, nil)
		if err != nil {
			return fmt.Errorf(i18n.T("执行静默自解压失败：%w（%s）", "silent self-extraction failed: %w (%s)"), err, strings.TrimSpace(out))
		}
		return nil
	}

	// Run 7z SFX with cmd.Dir = stageDir so SFX packages that ignore -InstallPath=
	// and extract to .\PortableGit never pollute the caller's working directory.
	cmd, err := cmdutil.PrepareCommandWithBaseEnv(extractCtx, sfxExe, args, cmdutil.UnsetEnv(os.Environ(), "NODE_OPTIONS"), nil)
	if err != nil {
		return fmt.Errorf(i18n.T("准备静默自解压命令失败：%w", "failed to prepare silent self-extraction command: %w"), err)
	}
	cmd.Dir = stageDir
	out, err := cmdutil.CombinedOutput(cmd)
	if err != nil {
		return fmt.Errorf(i18n.T("执行静默自解压失败：%w（%s）", "silent self-extraction failed: %w (%s)"), err, strings.TrimSpace(string(out)))
	}
	return nil
}
