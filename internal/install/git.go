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

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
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

// DefaultGitMirrors is the ordered domestic-first fallback list of Git for Windows release mirrors.
var DefaultGitMirrors = []string{
	"https://registry.npmmirror.com/-/binary/git-for-windows",
	"https://npmmirror.com/mirrors/git-for-windows",
	"https://github.com/git-for-windows/git/releases/download",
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
	PathStore      PathStore
	Runner         CommandRunner
	ExtractFn      func(ctx context.Context, sfxExe, stageDir string) error
	TargetOS       string
	TargetArch     string
	Progress       download.ProgressFunc
}

func (g *GitInstaller) ID() string          { return "git" }
func (g *GitInstaller) DisplayName() string { return "Git Bash（便携免管理员版）" }

func (g *GitInstaller) resolvedMirrors() []string {
	if explicit := strings.TrimRight(strings.TrimSpace(g.MirrorBaseURL), "/"); explicit != "" {
		return []string{explicit}
	}
	source := DefaultGitMirrors
	if len(g.Mirrors) > 0 {
		source = g.Mirrors
	}
	out := make([]string, 0, len(source))
	for _, m := range source {
		if clean := strings.TrimRight(strings.TrimSpace(m), "/"); clean != "" {
			out = append(out, clean)
		}
	}
	if len(out) == 0 {
		return []string{DefaultGitMirrorBase}
	}
	return out
}

func portableGitAssetForArch(goarch string) (fileName, sha256Hex string, err error) {
	switch goarch {
	case "amd64":
		return fmt.Sprintf("PortableGit-%s-64-bit.7z.exe", PinnedGitVersion), PinnedGitSHA256AMD64, nil
	case "arm64":
		return fmt.Sprintf("PortableGit-%s-arm64.7z.exe", PinnedGitVersion), PinnedGitSHA256ARM64, nil
	default:
		return "", "", &ui.UserError{
			Title:    "不支持的 CPU 架构",
			Cause:    fmt.Sprintf("当前架构 %s 不受 Windows 便携版 Git Bash 支持。", goarch),
			Fix:      []string{"请使用 64 位 Windows（x64 或 arm64）。"},
			ExitCode: ui.ExitEnvBlocked,
		}
	}
}

// Install downloads, SHA-256 verifies, and silently extracts PortableGit into <AppHome>/runtimes/git,
// registers <AppHome>/runtimes/git/cmd on user PATH, and records reference-counted state.
func (g *GitInstaller) Install(ctx context.Context) error {
	goos := strings.TrimSpace(g.TargetOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := strings.TrimSpace(g.TargetArch)
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	if !strings.EqualFold(goos, "windows") {
		return &ui.UserError{
			Title: "当前平台无需托管 Windows 便携版 Git Bash",
			Cause: fmt.Sprintf("便携版 Git Bash 自动托管仅面向 Windows；当前平台为 %s/%s。", goos, goarch),
			Fix:   []string{"Linux / macOS 默认自带 bash，可直接使用。"},
		}
	}

	assetName, expectedHash, err := portableGitAssetForArch(goarch)
	if err != nil {
		return err
	}
	if customHash := strings.TrimSpace(g.ExpectedSHA256); customHash != "" {
		expectedHash = customHash
	}

	appHome := strings.TrimSpace(g.AppHome)
	if appHome == "" {
		return errors.New("GitInstaller: AppHome 不能为空")
	}

	gitDir := RuntimeDir(appHome, "git")
	stageDir := gitDir + ".staging"
	cacheDir := filepath.Join(appHome, "cache")
	for _, dir := range []string{gitDir, stageDir, cacheDir} {
		if _, bErr := fsutil.EnsureStrictDescendant(appHome, dir); bErr != nil {
			return fmt.Errorf("校验便携版 Git 目录安全边界失败：%w", bErr)
		}
	}

	client := g.HTTPClient
	if client == nil {
		client = download.DefaultHTTPClient()
	}

	sfxPath, err := g.downloadArchive(ctx, client, g.resolvedMirrors(), assetName, expectedHash, cacheDir)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(gitDir), 0o755); err != nil {
		return fmt.Errorf("创建运行时根目录失败：%w", err)
	}
	_ = fsutil.RemoveStrictDescendant(appHome, stageDir)
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return fmt.Errorf("创建便携版 Git 暂存目录失败：%w", err)
	}

	if err := g.extractPortableGitSFX(ctx, sfxPath, stageDir); err != nil {
		_ = fsutil.RemoveStrictDescendant(appHome, stageDir)
		return &ui.UserError{
			Title: "解压便携版 Git Bash 失败",
			Cause: err.Error(),
			Fix: []string{
				"请检查磁盘空间是否充足，或关闭可能拦截 7z 自解压程序的安全软件后重试。",
				"也可手动从 https://npmmirror.com/mirrors/git-for-windows/ 下载安装 Git for Windows。",
			},
			Err: err,
		}
	}

	extractedRoot := stageDir
	if _, statErr := os.Stat(filepath.Join(extractedRoot, "bin", "bash.exe")); statErr != nil {
		nested := filepath.Join(stageDir, "PortableGit")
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
			_ = fsutil.RemoveStrictDescendant(appHome, stageDir)
			return &ui.UserError{
				Title: "便携版 Git Bash 安装后校验未通过",
				Cause: fmt.Sprintf("解压目录缺少必需组件：%s", reqBin),
				Fix:   []string{"请检查安全软件是否隔离了新解压的 bash.exe 或 git.exe 后重试。"},
			}
		}
	}

	gitVer, err := g.probeExtractedBinary(ctx, stageGit, "--version")
	if err != nil {
		_ = fsutil.RemoveStrictDescendant(appHome, stageDir)
		return &ui.UserError{
			Title: "便携版 Git 安装后自检未通过",
			Cause: fmt.Sprintf("执行 %s --version 失败：%v", stageGit, err),
			Fix:   []string{"请检查是否有安全软件拦截了新解压的 git.exe。"},
			Err:   err,
		}
	}
	if _, err := g.probeExtractedBinary(ctx, stageBash, "--version"); err != nil {
		_ = fsutil.RemoveStrictDescendant(appHome, stageDir)
		return &ui.UserError{
			Title: "便携版 Git Bash 自检未通过",
			Cause: fmt.Sprintf("执行 %s --version 失败：%v", stageBash, err),
			Fix:   []string{"请检查是否有安全软件拦截了新解压的 bash.exe。"},
			Err:   err,
		}
	}

	if err := replaceDirectoryAtomically(extractedRoot, gitDir, fsutil.RenameWithRetry); err != nil {
		return fmt.Errorf("部署便携版 Git Bash 目录失败：%w", err)
	}
	if extractedRoot != stageDir {
		_ = fsutil.RemoveStrictDescendant(appHome, stageDir)
	}
	_ = fsutil.RemoveStrictDescendant(appHome, sfxPath)

	ver := strings.TrimSpace(gitVer)
	if ver == "" {
		ver = PinnedGitVersion
	}
	gitCmdDir := filepath.Join(gitDir, "cmd")

	if g.State != nil {
		rt := g.State.EnsureRuntime("git")
		rt.InstallDir = gitDir
		rt.Version = ver
		if agentID := strings.TrimSpace(g.UsedByAgent); agentID != "" {
			g.State.AddRuntimeUser("git", agentID)
		}
	}

	pathStore := g.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}
	added, err := AddUserPathEntries(pathStore, []string{gitCmdDir})
	if err != nil {
		if g.State != nil && appHome != "" {
			_ = state.Save(appHome, g.State)
		}
		return &ui.UserError{
			Title: "写入便携版 Git 用户 PATH 失败",
			Cause: err.Error(),
			Fix:   []string{"请手动将 " + gitCmdDir + " 加入当前用户 PATH。"},
			Err:   err,
		}
	}

	if g.State != nil {
		for _, p := range added {
			g.State.AddRuntimePathEntry("git", p)
		}
		g.State.AddRuntimePathEntry("git", gitCmdDir)
		if appHome != "" {
			if err := state.Save(appHome, g.State); err != nil {
				return fmt.Errorf("保存便携版 Git 安装状态失败：%w", err)
			}
		}
	}
	return nil
}

func (g *GitInstaller) downloadArchive(
	ctx context.Context,
	client *http.Client,
	mirrors []string,
	assetName, expectedHash, cacheDir string,
) (string, error) {
	sfxPath := filepath.Join(cacheDir, assetName)
	var (
		summaries []string
		rawErrs   []error
		lastErr   error
	)

	for i, mirror := range mirrors {
		archiveURL := fmt.Sprintf("%s/%s/%s", mirror, PinnedGitTag, assetName)
		err := download.FetchFile(ctx, download.Options{
			URL:            archiveURL,
			DestPath:       sfxPath,
			ExpectedSHA256: expectedHash,
			HTTPClient:     client,
			Progress:       g.Progress,
		})
		if err == nil {
			return sfxPath, nil
		}
		_ = fsutil.RemoveAllWithRetry(sfxPath + ".part")
		lastErr = err
		summaries = append(summaries, fmt.Sprintf("[%d] %s: %v", i+1, mirror, err))
		rawErrs = append(rawErrs, fmt.Errorf("%s: %w", mirror, err))
		if ctx.Err() != nil {
			break
		}
	}

	if len(mirrors) == 1 && lastErr != nil {
		return "", lastErr
	}
	return "", &ui.UserError{
		Title: "从所有镜像源下载便携版 Git Bash 均失败",
		Cause: fmt.Sprintf("已依次尝试 %d 个 Git 镜像源均未成功。", len(summaries)),
		Fix: []string{
			"请检查本机网络连接是否通畅，或稍后重试。",
			"也可手动前往 https://npmmirror.com/mirrors/git-for-windows/ 下载安装 Git for Windows 后重新运行。",
		},
		Err: fmt.Errorf("%s (%w)", strings.Join(summaries, "; "), errors.Join(rawErrs...)),
	}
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
			return fmt.Errorf("执行静默自解压失败：%w（%s）", err, strings.TrimSpace(out))
		}
		return nil
	}

	// Run 7z SFX with cmd.Dir = stageDir so SFX packages that ignore -InstallPath=
	// and extract to .\PortableGit never pollute the caller's working directory.
	cmd, err := cmdutil.PrepareCommandWithBaseEnv(extractCtx, sfxExe, args, cmdutil.UnsetEnv(os.Environ(), "NODE_OPTIONS"), nil)
	if err != nil {
		return fmt.Errorf("准备静默自解压命令失败：%w", err)
	}
	cmd.Dir = stageDir
	out, err := cmdutil.CombinedOutput(cmd)
	if err != nil {
		return fmt.Errorf("执行静默自解压失败：%w（%s）", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (g *GitInstaller) probeExtractedBinary(ctx context.Context, binPath, flagArg string) (string, error) {
	timeout := gitVersionProbeTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if g.Runner != nil {
		out, err := g.Runner(probeCtx, binPath, []string{flagArg}, nil)
		if err != nil {
			return "", err
		}
		return cmdutil.FirstVersionLine([]byte(out), nil), nil
	}
	return cmdutil.RunVersionProbe(probeCtx, binPath, []string{flagArg}, nil)
}

// Uninstall removes the managed portable Git directory strictly within AppHome.
func (g *GitInstaller) Uninstall(_ context.Context) error {
	appHome := strings.TrimSpace(g.AppHome)
	gitDir := RuntimeDir(appHome, "git")
	if g.State != nil {
		if rt := g.State.Runtimes["git"]; rt != nil && strings.TrimSpace(rt.InstallDir) != "" {
			gitDir = strings.TrimSpace(rt.InstallDir)
		}
	}
	if err := fsutil.RemoveStrictDescendant(appHome, gitDir); err != nil {
		return fmt.Errorf("删除托管 Git Bash 目录失败：%w", err)
	}
	_ = fsutil.RemoveStrictDescendant(appHome, gitDir+".old")
	_ = fsutil.RemoveStrictDescendant(appHome, gitDir+".staging")
	if runtimesRoot := filepath.Join(appHome, "runtimes"); runtimesRoot != "" {
		if _, rErr := fsutil.EnsureStrictDescendant(appHome, runtimesRoot); rErr == nil {
			_ = os.Remove(runtimesRoot)
		}
	}
	if g.State != nil {
		g.State.RemoveRuntime("git")
	}
	return nil
}
