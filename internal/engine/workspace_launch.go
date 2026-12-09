package engine

import (
	"context"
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
	"github.com/dingjiai/agent-onboard/internal/ui"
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

func (e *Engine) detectAgentForWorkspace(ctx context.Context, a agent.Adapter) *agent.DetectResult {
	if a == nil {
		return nil
	}
	deps := e.agentRuntimeDeps(a, nil, nil, e.resolvedTargetOS(nil), e.DetectOpts)
	det, err := a.Detect(ctx, deps, nil)
	if err == nil && det != nil {
		return det
	}
	return &agent.DetectResult{}
}

func (e *Engine) installedAgentsForWorkspace(ctx context.Context) ([]agent.Adapter, map[string]*agent.DetectResult) {
	var installed []agent.Adapter
	dets := make(map[string]*agent.DetectResult)
	for _, a := range e.registry().List() {
		det := e.detectAgentForWorkspace(ctx, a)
		dets[a.Meta().ID] = det
		if det != nil && det.Installed {
			installed = append(installed, a)
		}
	}
	return installed, dets
}

// LaunchWorkspace creates the desktop AI-Workspace directory (if needed) and launches
// a fresh terminal window running the selected AI coding agent with up-to-date managed PATH
// and companion environment variables (e.g. CLAUDE_CODE_GIT_BASH_PATH).
func (e *Engine) LaunchWorkspace(ctx context.Context, agentID string) (string, error) {
	if err := e.ensureDefaults(); err != nil {
		return "", err
	}

	var (
		adapter agent.Adapter
		det     *agent.DetectResult
	)
	if explicit := resolveExplicitAgent(agentID); explicit != "" {
		a, err := e.lookupAgent(explicit)
		if err != nil {
			return "", err
		}
		adapter = a
		det = e.detectAgentForWorkspace(ctx, a)
		if det == nil || !det.Installed {
			meta := a.Meta()
			return "", &ui.UserError{
				Title: fmt.Sprintf("尚未安装 %s", meta.DisplayName),
				Cause: fmt.Sprintf("未在本机检测到可用的 %s 命令，暂时无法直接打开工作区终端。", meta.BinaryName),
				Fix: []string{
					fmt.Sprintf("请先安装 %s（命令行可运行：agent-onboard install --agent %s）。", meta.DisplayName, meta.ID),
				},
			}
		}
	} else {
		installed, dets := e.installedAgentsForWorkspace(ctx)
		switch len(installed) {
		case 0:
			return "", &ui.UserError{
				Title: "尚未检测到已安装的 AI 助手",
				Cause: "本机未找到可用的 Codex CLI 或 Claude Code 命令。",
				Fix: []string{
					"请先安装至少一个 AI 助手（例如运行 agent-onboard install --agent codex 或 --agent claude）。",
				},
			}
		case 1:
			adapter = installed[0]
			det = dets[adapter.Meta().ID]
		default:
			var names, ids []string
			for _, a := range installed {
				names = append(names, a.Meta().DisplayName)
				ids = append(ids, a.Meta().ID)
			}
			return "", &ui.UserError{
				Title: "检测到多个已安装的 AI 助手，请指定要启动的助手",
				Cause: fmt.Sprintf("当前本机已安装：%s。", strings.Join(names, "、")),
				Fix: []string{
					fmt.Sprintf("请附加 --agent 参数指定目标助手（可选：%s），例如：agent-onboard workspace --agent %s。", strings.Join(ids, " / "), ids[0]),
				},
			}
		}
	}

	return e.launchWorkspaceWithAdapter(adapter, nil, det)
}

// LaunchClient launches either the CLI workspace terminal (default) or a companion
// desktop application (e.g. clientID="codex-app") for the specified agent.
func (e *Engine) LaunchClient(ctx context.Context, agentID, clientID string) (string, error) {
	if err := e.ensureDefaults(); err != nil {
		return "", err
	}
	normClient := strings.ToLower(strings.TrimSpace(clientID))
	normAgent := strings.ToLower(strings.TrimSpace(agentID))
	if normClient == "" || normClient == normAgent {
		return e.LaunchWorkspace(ctx, agentID)
	}

	// Check if clientID matches a registered companion desktop app.
	if adapter, comp, ok := e.lookupCompanion(normClient); ok {
		if normAgent != "" && !strings.EqualFold(adapter.Meta().ID, normAgent) {
			return "", &ui.UserError{
				Title: fmt.Sprintf("客户端 %s 不属于助手 %s", clientID, agentID),
				Cause: fmt.Sprintf("%s 是 %s 的桌面端应用。", comp.Name, adapter.Meta().DisplayName),
				Fix:   []string{fmt.Sprintf("请使用 --agent %s --client %s 启动。", adapter.Meta().ID, comp.ID)},
			}
		}
		found, loc := detectCompanionForAdapter(ctx, adapter)
		if !found || strings.TrimSpace(loc) == "" {
			return "", &ui.UserError{
				Title: fmt.Sprintf("尚未安装 %s", comp.Name),
				Cause: fmt.Sprintf("未在本机检测到已安装的 %s 桌面应用。", comp.Name),
				Fix:   []string{fmt.Sprintf("请先安装 %s 后再打开。", comp.Name)},
			}
		}
		launchApp := e.LaunchAppFn
		if launchApp == nil {
			launchApp = defaultLaunchDesktopApp
		}
		if err := launchApp(ctx, loc); err != nil {
			return "", &ui.UserError{
				Title: fmt.Sprintf("启动 %s 失败", comp.Name),
				Cause: err.Error(),
				Fix:   []string{fmt.Sprintf("请尝试从开始菜单手动打开 %s。", comp.Name)},
			}
		}
		return loc, nil
	}

	// Fallback: treat clientID as explicit agent CLI ID if it matches a registered adapter.
	if _, ok := e.registry().Get(normClient); ok {
		return e.LaunchWorkspace(ctx, normClient)
	}
	return "", &ui.UserError{
		Title: fmt.Sprintf("不支持的客户端类型：%s", strings.TrimSpace(clientID)),
		Cause: "未找到对应的 CLI 或桌面应用客户端。",
		Fix:   []string{"请检查 --client 参数（例如 codex、codex-app 或 claude）。"},
	}
}

func (e *Engine) launchWorkspaceWithAdapter(adapter agent.Adapter, rep *detect.Report, det *agent.DetectResult) (string, error) {
	workspaceDir, err := e.resolveDefaultWorkspaceDir()
	if err != nil || strings.TrimSpace(workspaceDir) == "" {
		return "", &ui.UserError{
			Title: "无法确定桌面工作区目录",
			Cause: fmt.Sprintf("解析默认工作文件夹路径失败：%v", err),
			Fix:   []string{"请手动打开新终端并运行对应 AI 助手命令。"},
		}
	}
	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		return "", &ui.UserError{
			Title: fmt.Sprintf("创建工作文件夹失败：%s", workspaceDir),
			Cause: err.Error(),
			Fix:   []string{"请检查桌面目录写入权限，或手动打开终端进入目标项目目录。"},
		}
	}

	req := e.buildWorkspaceLaunchRequest(adapter, rep, det, workspaceDir)
	launchFn := e.LaunchWorkspaceFn
	if launchFn == nil {
		launchFn = defaultLaunchWorkspace
	}
	if err := launchFn(req); err != nil {
		return "", &ui.UserError{
			Title: fmt.Sprintf("自动拉起 %s 终端窗口失败", adapter.Meta().DisplayName),
			Cause: err.Error(),
			Fix:   []string{fmt.Sprintf("请手动新开终端，切换到 %s 后输入 %s 启动。", workspaceDir, req.BinaryName)},
		}
	}
	return workspaceDir, nil
}

func (e *Engine) offerWorkspaceLaunch(
	ctx context.Context,
	adapter agent.Adapter,
	rep *detect.Report,
	det *agent.DetectResult,
	opts ConfigureOptions,
) {
	if opts.Yes || !e.UI.IsTTY() {
		return
	}
	if dir, err := e.resolveDefaultWorkspaceDir(); err != nil || strings.TrimSpace(dir) == "" {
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

	var (
		workspaceDir string
		err          error
	)
	if det != nil && det.Installed {
		workspaceDir, err = e.launchWorkspaceWithAdapter(adapter, rep, det)
	} else {
		workspaceDir, err = e.LaunchWorkspace(ctx, meta.ID)
	}
	if err != nil {
		e.UI.Warn(fmt.Sprintf("自动拉起新终端窗口未成功（%v），请手动新开终端输入 %s 使用。", err, meta.BinaryName))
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
