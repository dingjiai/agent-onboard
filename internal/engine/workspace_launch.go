package engine

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/diagbundle"
	"github.com/dingjiai/agent-onboard/internal/install"
)

// DefaultWorkspaceFolderName is the dedicated novice coding workspace folder created on Desktop.
const DefaultWorkspaceFolderName = "AI-Workspace"

// WorkspaceLaunchRequest describes a post-onboarding request to create/open a workspace
// folder and spawn a fresh terminal session running the newly onboarded AI coding agent.
type WorkspaceLaunchRequest struct {
	WorkspaceDir string
	BinaryName   string
	BinaryPath   string
	DisplayName  string
	TargetOS     string
	ExtraPaths   []string
	ExtraEnv     map[string]string
	MergedEnv    []string
}

func (e *Engine) resolveDefaultWorkspaceDir() (string, error) {
	if e.BundlePaths != nil && e.BundlePaths.DesktopDirFn != nil {
		if d, err := e.BundlePaths.DesktopDirFn(); err == nil && strings.TrimSpace(d) != "" {
			return filepath.Join(filepath.Clean(strings.TrimSpace(d)), DefaultWorkspaceFolderName), nil
		}
	}
	if e.BundlePaths != nil && e.BundlePaths.UserHomeDirFn != nil {
		if h, err := e.BundlePaths.UserHomeDirFn(); err == nil && strings.TrimSpace(h) != "" {
			return filepath.Join(filepath.Clean(strings.TrimSpace(h)), "Desktop", DefaultWorkspaceFolderName), nil
		}
	}
	if desktop, err := diagbundle.DefaultDesktopDir(); err == nil && strings.TrimSpace(desktop) != "" {
		if info, statErr := os.Stat(desktop); statErr == nil && info.IsDir() {
			return filepath.Join(filepath.Clean(desktop), DefaultWorkspaceFolderName), nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", errors.New("无法解析当前用户主目录")
	}
	desktop := filepath.Join(filepath.Clean(home), "Desktop")
	if info, statErr := os.Stat(desktop); statErr == nil && info.IsDir() {
		return filepath.Join(desktop, DefaultWorkspaceFolderName), nil
	}
	return filepath.Join(filepath.Clean(home), DefaultWorkspaceFolderName), nil
}

// BuildWorkspaceEnv synthesizes a clean child environment block with newly managed
// runtime/agent PATH directories placed upfront, bypassing stale parent shell PATH caches.
func (e *Engine) BuildWorkspaceEnv(req WorkspaceLaunchRequest) []string {
	sep := string(os.PathListSeparator)
	if strings.EqualFold(req.TargetOS, "windows") {
		sep = ";"
	}

	var ordered []string
	seen := map[string]struct{}{}
	addEntries := func(entries ...string) {
		for _, raw := range entries {
			for _, part := range strings.Split(raw, sep) {
				trimmed := strings.TrimSpace(strings.Trim(strings.TrimSpace(part), `"`))
				if trimmed == "" {
					continue
				}
				if strings.EqualFold(req.TargetOS, "windows") && strings.ContainsRune(trimmed, '%') {
					trimmed = expandWindowsEnvVars(trimmed)
				}
				clean := filepath.Clean(trimmed)
				key := clean
				if strings.EqualFold(req.TargetOS, "windows") {
					key = strings.ToLower(strings.ReplaceAll(clean, "/", `\`))
				}
				if _, dup := seen[key]; dup {
					continue
				}
				seen[key] = struct{}{}
				ordered = append(ordered, clean)
			}
		}
	}

	addEntries(req.ExtraPaths...)
	if userPath, err := e.userPathStore().Get(); err == nil && userPath != "" {
		addEntries(userPath)
	}
	if machinePath, err := e.machinePathStore().Get(); err == nil && machinePath != "" {
		addEntries(machinePath)
	}
	addEntries(os.Getenv("PATH"))

	base := cmdutil.UnsetEnv(os.Environ(), "NODE_OPTIONS")
	overrides := make([]string, 0, len(req.ExtraEnv)+1)
	if len(ordered) > 0 {
		overrides = append(overrides, "PATH="+strings.Join(ordered, sep))
	}
	for k, v := range req.ExtraEnv {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			overrides = append(overrides, strings.TrimSpace(k)+"="+strings.TrimSpace(v))
		}
	}
	return cmdutil.MergeEnv(base, overrides)
}

func (e *Engine) buildWorkspaceLaunchRequest(
	adapter agent.Adapter,
	rep *detect.Report,
	det *agent.DetectResult,
	workspaceDir string,
) WorkspaceLaunchRequest {
	meta := adapter.Meta()
	targetOS := e.resolvedTargetOS(rep)
	hints := adapter.WrapUpHints(det, nil)
	launchCmd := strings.TrimSpace(hints.LaunchCommand)
	if launchCmd == "" {
		launchCmd = meta.BinaryName
	}

	var extraPaths []string
	if strings.TrimSpace(e.AppHome) != "" {
		binDir := filepath.Join(e.AppHome, "bin")
		nodeDir := install.RuntimeDir(e.AppHome, "node")
		gitCmdDir := install.GitCmdDir(e.AppHome)
		agentDir := e.managedInstallDirForAdapter(adapter)
		if !strings.EqualFold(targetOS, "windows") && agentDir != "" {
			agentDir = filepath.Join(agentDir, "bin")
		}
		for _, p := range []string{agentDir, nodeDir, gitCmdDir, binDir} {
			if strings.TrimSpace(p) != "" {
				extraPaths = append(extraPaths, p)
			}
		}
	}

	extraEnv := map[string]string{}
	if strings.EqualFold(targetOS, "windows") && meta.NeedsGitBash {
		if det != nil && det.CompanionFound && strings.TrimSpace(det.CompanionPath) != "" {
			extraEnv["CLAUDE_CODE_GIT_BASH_PATH"] = strings.TrimSpace(det.CompanionPath)
		} else if managedBash := install.GitBashPath(e.AppHome); managedBash != "" {
			if info, err := os.Stat(managedBash); err == nil && !info.IsDir() {
				extraEnv["CLAUDE_CODE_GIT_BASH_PATH"] = managedBash
			}
		}
	}

	binPath := ""
	if det != nil && strings.TrimSpace(det.BinaryPath) != "" {
		binPath = strings.TrimSpace(det.BinaryPath)
	}

	req := WorkspaceLaunchRequest{
		WorkspaceDir: workspaceDir,
		BinaryName:   launchCmd,
		BinaryPath:   binPath,
		DisplayName:  meta.DisplayName,
		TargetOS:     targetOS,
		ExtraPaths:   extraPaths,
		ExtraEnv:     extraEnv,
	}
	req.MergedEnv = e.BuildWorkspaceEnv(req)
	return req
}

func (e *Engine) offerWorkspaceLaunch(
	adapter agent.Adapter,
	rep *detect.Report,
	det *agent.DetectResult,
	opts ConfigureOptions,
) {
	if opts.Yes || !e.UI.IsTTY() {
		return
	}
	workspaceDir, err := e.resolveDefaultWorkspaceDir()
	if err != nil || strings.TrimSpace(workspaceDir) == "" {
		return
	}

	meta := adapter.Meta()
	e.UI.Println("\n5. 立即开始体验：")
	e.UI.Printf("   [1] 在桌面打开 %s 工作文件夹并新开终端启动 %s（推荐，直接按回车）\n", DefaultWorkspaceFolderName, meta.DisplayName)
	e.UI.Println("   [0] 稍后自行打开终端启动（退出向导）")

	ans, pErr := e.UI.PromptLine("请选择（1/0，默认 1）：")
	if pErr != nil {
		if errors.Is(pErr, io.EOF) {
			return
		}
		return
	}
	trimmed := strings.ToLower(strings.TrimSpace(ans))
	if trimmed == "0" || trimmed == "n" || trimmed == "no" || trimmed == "q" {
		return
	}
	if trimmed != "" && trimmed != "1" && trimmed != "y" && trimmed != "yes" {
		return
	}

	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		e.UI.Warn(fmt.Sprintf("创建工作文件夹 %s 失败（%v），请稍后手动打开新终端运行 %s。", workspaceDir, err, meta.BinaryName))
		return
	}

	req := e.buildWorkspaceLaunchRequest(adapter, rep, det, workspaceDir)
	launchFn := e.LaunchWorkspaceFn
	if launchFn == nil {
		launchFn = defaultLaunchWorkspace
	}
	if err := launchFn(req); err != nil {
		e.UI.Warn(fmt.Sprintf("自动拉起新终端窗口未成功（%v），请手动新开终端输入 %s 使用。", err, req.BinaryName))
		return
	}

	e.UI.OK(fmt.Sprintf("已为你打开新终端并进入工作目录：%s", workspaceDir))
	e.UI.SkipExitPause = true
}

func expandWindowsEnvVars(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '%' {
			if end := strings.IndexByte(s[i+1:], '%'); end > 0 {
				name := s[i+1 : i+1+end]
				if val, ok := os.LookupEnv(name); ok {
					b.WriteString(val)
					i += end + 2
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}
