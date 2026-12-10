package engine

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/diagbundle"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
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
	Args         []string
	DisplayName  string
	TargetOS     string
	ExtraPaths   []string
	ExtraEnv     map[string]string
	UnsetEnv     []string
	MergedEnv    []string
}

func formatPowerShellLaunchCommand(targetBin string, args []string) string {
	parts := []string{"&", "'" + strings.ReplaceAll(targetBin, "'", "''") + "'"}
	for _, a := range args {
		parts = append(parts, "'"+strings.ReplaceAll(a, "'", "''")+"'")
	}
	return strings.Join(parts, " ")
}

func quoteCmdArg(arg string) (string, error) {
	if strings.ContainsAny(arg, "\r\n\x00") {
		return "", errors.New(i18n.T("启动参数包含非法换行或空字符", "launch argument contains illegal newline or NUL byte"))
	}
	return `"` + strings.ReplaceAll(arg, `"`, `""`) + `"`, nil
}

func formatCmdLaunchArgs(targetBin string, args []string) []string {
	parts := make([]string, 0, len(args)+1)
	if q, err := quoteCmdArg(targetBin); err == nil {
		parts = append(parts, q)
	} else {
		parts = append(parts, targetBin)
	}
	for _, a := range args {
		if q, err := quoteCmdArg(a); err == nil {
			parts = append(parts, q)
		} else {
			parts = append(parts, a)
		}
	}
	return []string{"/d", "/s", "/k", strings.Join(parts, " ")}
}

func formatCmdLaunchCommandLine(cmdExe, targetBin string, args []string) (string, error) {
	quotedExe, err := quoteCmdArg(cmdExe)
	if err != nil {
		return "", err
	}
	parts := make([]string, 0, len(args)+1)
	quotedBin, err := quoteCmdArg(targetBin)
	if err != nil {
		return "", err
	}
	parts = append(parts, quotedBin)
	for _, a := range args {
		qa, aErr := quoteCmdArg(a)
		if aErr != nil {
			return "", aErr
		}
		parts = append(parts, qa)
	}
	return quotedExe + ` /d /s /k "` + strings.Join(parts, " ") + `"`, nil
}

func posixSingleQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func formatDarwinTerminalCommand(req WorkspaceLaunchRequest, targetBin string) string {
	var parts, cp, un []string
	for _, p := range req.ExtraPaths {
		if t := strings.TrimSpace(p); t != "" {
			cp = append(cp, t)
		}
	}
	if len(cp) > 0 {
		parts = append(parts, `export PATH=`+posixSingleQuote(strings.Join(cp, ":"))+`:"$PATH"`)
	}
	for _, k := range req.UnsetEnv {
		if t := strings.TrimSpace(k); t != "" {
			un = append(un, t)
		}
	}
	if len(un) > 0 {
		parts = append(parts, "unset "+strings.Join(un, " "))
	}
	keys := make([]string, 0, len(req.ExtraEnv))
	for k := range req.ExtraEnv {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if tk, tv := strings.TrimSpace(k), strings.TrimSpace(req.ExtraEnv[k]); tk != "" && tv != "" {
			parts = append(parts, "export "+tk+"="+posixSingleQuote(tv))
		}
	}
	cmdParts := []string{posixSingleQuote(targetBin)}
	for _, a := range req.Args {
		cmdParts = append(cmdParts, posixSingleQuote(a))
	}
	if wsDir := strings.TrimSpace(req.WorkspaceDir); wsDir != "" {
		parts = append(parts, "cd "+posixSingleQuote(wsDir))
	}
	return strings.Join(append(parts, strings.Join(cmdParts, " ")), " && ")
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
		return "", errors.New(i18n.T("无法解析当前用户主目录", "failed to resolve user home directory"))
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

	unset := append([]string{"NODE_OPTIONS"}, req.UnsetEnv...)
	base := cmdutil.UnsetEnv(os.Environ(), unset...)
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

	var unsetEnv []string
	_, netSt, _ := e.readAgentNetwork(adapter, targetOS)
	proxyEnvKeys := []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "NODE_USE_ENV_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy"}
	var envPairs []string
	if netSt.Mode == config.NetworkModeProxy {
		unsetEnv = proxyEnvKeys
		if cfg, err := netutil.NewExplicitProxyConfig(netSt.RawProxyURL, netSt.NoProxy); err == nil {
			envPairs = cfg.EffectiveProxyEnv()
		}
	} else if netSt.Mode == config.NetworkModeDirect {
		unsetEnv = proxyEnvKeys
		extraEnv["NO_PROXY"] = "*"
	} else {
		envPairs = e.resolveProxy(context.Background()).ChildProxyEnv()
	}
	for _, kv := range envPairs {
		if k, v, ok := strings.Cut(kv, "="); ok {
			extraEnv[k] = v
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
		UnsetEnv:     unsetEnv,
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
				Title: i18n.Tf("尚未安装 %s", "%s is not installed", meta.DisplayName),
				Cause: i18n.Tf("未在本机检测到可用的 %s 命令，暂时无法直接打开工作区终端。", "Could not find the `%s` command on this machine.", meta.BinaryName),
				Fix: []string{
					i18n.Tf("请先安装 %s（命令行可运行：agent-onboard install --agent %s）。", "Install %s first (or run `agent-onboard install --agent %s`).", meta.DisplayName, meta.ID),
				},
			}
		}
	} else {
		installed, dets := e.installedAgentsForWorkspace(ctx)
		switch len(installed) {
		case 0:
			return "", &ui.UserError{
				Title: i18n.T("尚未检测到已安装的 AI 助手", "No installed AI assistant detected"),
				Cause: i18n.T("本机未找到可用的 Codex CLI 或 Claude Code 命令。", "Neither Codex CLI nor Claude Code was found on this machine."),
				Fix: []string{
					i18n.T("请先安装至少一个 AI 助手（例如运行 agent-onboard install --agent codex 或 --agent claude）。", "Install at least one assistant first (e.g. `agent-onboard install --agent codex` or `--agent claude`)."),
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
				Title: i18n.T("检测到多个已安装的 AI 助手，请指定要启动的助手", "Multiple AI assistants installed; specify which to launch"),
				Cause: i18n.Tf("当前本机已安装：%s。", "Installed assistants: %s.", strings.Join(names, i18n.T("、", ", "))),
				Fix: []string{
					i18n.Tf("请附加 --agent 参数指定目标助手（可选：%s），例如：agent-onboard workspace --agent %s。", "Pass --agent (%s), e.g. `agent-onboard workspace --agent %s`.", strings.Join(ids, " / "), ids[0]),
				},
			}
		}
	}

	return e.launchWorkspaceWithAdapter(adapter, nil, det)
}

// LaunchClient launches either the CLI workspace terminal (default) or a companion
// desktop application (e.g. clientID="codex-app") for the specified agent.
func (e *Engine) LaunchClient(ctx context.Context, agentID, clientID string) (string, error) {
	return e.launchClientInternal(ctx, agentID, clientID, false)
}

func (e *Engine) launchClientInternal(ctx context.Context, agentID, clientID string, stripConflicts bool) (string, error) {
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
				Title: i18n.Tf("客户端 %s 不属于助手 %s", "Client %s does not belong to agent %s", clientID, agentID),
				Cause: i18n.Tf("%s 是 %s 的桌面端应用。", "%s is the desktop app for %s.", comp.Name, adapter.Meta().DisplayName),
				Fix:   []string{i18n.Tf("请使用 --agent %s --client %s 启动。", "Launch with `--agent %s --client %s`.", adapter.Meta().ID, comp.ID)},
			}
		}
		found, loc := detectCompanionForAdapter(ctx, adapter)
		if !found || strings.TrimSpace(loc) == "" {
			return "", &ui.UserError{
				Title: i18n.Tf("尚未安装 %s", "%s is not installed", comp.Name),
				Cause: i18n.Tf("未在本机检测到已安装的 %s 桌面应用。", "%s desktop app was not found on this machine.", comp.Name),
				Fix:   []string{i18n.Tf("请先安装 %s 后再打开。", "Install %s first before opening.", comp.Name)},
			}
		}
		var err error
		if e.LaunchAppFn != nil {
			err = e.LaunchAppFn(ctx, loc)
		} else {
			req := e.buildWorkspaceLaunchRequest(adapter, nil, nil, "")
			if stripConflicts {
				for _, v := range adapter.Meta().ConflictEnvVars {
					req.UnsetEnv = append(req.UnsetEnv, v, strings.ToLower(v))
				}
				req.MergedEnv = e.BuildWorkspaceEnv(req)
			}
			err = defaultLaunchDesktopAppWithEnv(ctx, loc, req.MergedEnv)
		}
		if err != nil {
			return "", &ui.UserError{
				Title: i18n.Tf("启动 %s 失败", "Failed to launch %s", comp.Name),
				Cause: err.Error(),
				Fix:   []string{i18n.Tf("请尝试从开始菜单手动打开 %s。", "Try opening %s manually from the Start menu.", comp.Name)},
			}
		}
		return loc, nil
	}

	// Fallback: treat clientID as explicit agent CLI ID if it matches a registered adapter.
	if _, ok := e.registry().Get(normClient); ok {
		return e.LaunchWorkspace(ctx, normClient)
	}
	return "", &ui.UserError{
		Title: i18n.Tf("不支持的客户端类型：%s", "Unsupported client type: %s", strings.TrimSpace(clientID)),
		Cause: i18n.T("未找到对应的 CLI 或桌面应用客户端。", "No matching CLI or desktop app client found."),
		Fix:   []string{i18n.T("请检查 --client 参数（例如 codex、codex-app 或 claude）。", "Check the --client flag (e.g. codex, codex-app, or claude).")},
	}
}

func (e *Engine) launchWorkspaceWithAdapter(adapter agent.Adapter, rep *detect.Report, det *agent.DetectResult) (string, error) {
	launchFn := e.LaunchWorkspaceFn
	if launchFn == nil && runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		return "", &ui.UserError{
			Title: i18n.Tf("自动拉起 %s 终端窗口失败", "Failed to launch %s terminal window", adapter.Meta().DisplayName),
			Cause: i18n.T("当前非图形终端环境不支持自动弹出新窗口", "opening a new terminal window automatically is not supported in this non-graphical environment"),
			Fix:   []string{i18n.Tf("请手动在终端中输入 %s 启动。", "Run `%s` directly in your terminal.", adapter.Meta().BinaryName)},
		}
	}
	workspaceDir, err := e.resolveDefaultWorkspaceDir()
	if err != nil || strings.TrimSpace(workspaceDir) == "" {
		return "", &ui.UserError{
			Title: i18n.T("无法确定桌面工作区目录", "Failed to resolve Desktop workspace directory"),
			Cause: i18n.Tf("解析默认工作文件夹路径失败：%v", "Failed to resolve default workspace path: %v", err),
			Fix:   []string{i18n.T("请手动打开新终端并运行对应 AI 助手命令。", "Open a new terminal manually and run the assistant command.")},
		}
	}
	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		return "", &ui.UserError{
			Title: i18n.Tf("创建工作文件夹失败：%s", "Failed to create workspace folder: %s", workspaceDir),
			Cause: err.Error(),
			Fix:   []string{i18n.T("请检查桌面目录写入权限，或手动打开终端进入目标项目目录。", "Check Desktop write permissions, or open a terminal in your project directory manually.")},
		}
	}

	req := e.buildWorkspaceLaunchRequest(adapter, rep, det, workspaceDir)
	if launchFn == nil {
		launchFn = defaultLaunchWorkspace
	}
	if err := launchFn(req); err != nil {
		return "", &ui.UserError{
			Title: i18n.Tf("自动拉起 %s 终端窗口失败", "Failed to launch %s terminal window", adapter.Meta().DisplayName),
			Cause: err.Error(),
			Fix:   []string{i18n.Tf("请手动新开终端，切换到 %s 后输入 %s 启动。", "Open a new terminal, cd into %s, and run `%s`.", workspaceDir, req.BinaryName)},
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
	e.UI.Println(i18n.T("\n5. 立即开始体验：", "\n5. Get started now:"))
	e.UI.Printf(i18n.T(
		"   [1] 在桌面打开 %s 工作文件夹并新开终端启动 %s（推荐，直接按回车）\n",
		"   [1] Open Desktop/%s and launch %s in a new terminal (Recommended, press Enter)\n",
	), DefaultWorkspaceFolderName, meta.DisplayName)
	e.UI.Println(i18n.T("   [0] 稍后自行打开终端启动（退出向导）", "   [0] Open a terminal manually later (exit wizard)"))

	ans, pErr := e.UI.PromptLine(i18n.T("请选择（1/0，默认 1）：", "Choose (1/0, default 1): "))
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
		e.UI.Warn(i18n.Tf("自动拉起新终端窗口未成功（%v），请手动新开终端输入 %s 使用。", "Could not open a new terminal automatically (%v); open one manually and run `%s`.", err, meta.BinaryName))
		return
	}

	e.UI.OK(i18n.Tf("已为你打开新终端并进入工作目录：%s", "Opened a new terminal in workspace: %s", workspaceDir))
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
