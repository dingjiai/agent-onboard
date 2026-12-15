package launch

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/diagbundle"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// DefaultWorkspaceFolderName is the dedicated novice coding workspace folder created on Desktop.
const DefaultWorkspaceFolderName = "AI-Workspace"

// WorkspaceLaunchRequest describes a request to create/open a workspace folder and spawn
// a fresh terminal session running the selected AI coding agent.
type WorkspaceLaunchRequest struct {
	AppHome      string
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

// TargetProbe is the minimal installation probe result needed by the pure launcher.
type TargetProbe struct {
	Installed bool
	Managed   bool
	Version   string
	Location  string
}

// LaunchResult describes the resolved launch target and whether an already-running
// desktop application instance was brought to the foreground.
type LaunchResult struct {
	Target          string
	FocusedExisting bool
}

var (
	desktopAppHooksMu    sync.RWMutex
	testDesktopRunningFn func(location string) bool
	testDesktopLaunchFn  func(ctx context.Context, location string, env []string) (bool, error)
)

// SetDesktopAppHooksForTest installs package-level desktop app probe/launch hooks for
// cross-package tests without adding fields to engine.Engine.
func SetDesktopAppHooksForTest(
	runningFn func(location string) bool,
	launchFn func(ctx context.Context, location string, env []string) (bool, error),
) (restore func()) {
	desktopAppHooksMu.Lock()
	prevRun, prevLaunch := testDesktopRunningFn, testDesktopLaunchFn
	testDesktopRunningFn, testDesktopLaunchFn = runningFn, launchFn
	desktopAppHooksMu.Unlock()
	return sync.OnceFunc(func() {
		desktopAppHooksMu.Lock()
		testDesktopRunningFn, testDesktopLaunchFn = prevRun, prevLaunch
		desktopAppHooksMu.Unlock()
	})
}

// HasDesktopAppHooksForTest reports whether any package-level desktop app test hook is active.
func HasDesktopAppHooksForTest() bool {
	desktopAppHooksMu.RLock()
	active := testDesktopRunningFn != nil || testDesktopLaunchFn != nil
	desktopAppHooksMu.RUnlock()
	return active
}

func currentDesktopAppHooks() (func(string) bool, func(context.Context, string, []string) (bool, error)) {
	desktopAppHooksMu.RLock()
	runFn, launchFn := testDesktopRunningFn, testDesktopLaunchFn
	desktopAppHooksMu.RUnlock()
	return runFn, launchFn
}

// Runner is a pure process & terminal launcher with zero config/API-key/network dependencies.
type Runner struct {
	UI                *ui.Printer
	Registry          *agent.Registry
	AppHome           string
	AgentHomes        map[string]string
	AgentHomeRoot     string
	TargetOS          string
	TargetArch        string
	PathStore         install.PathStore
	MachinePathStore  install.PathStore
	CmdRunner         install.CommandRunner
	DetectOpts        *detect.Options
	ProxyOverride     *netutil.ProxyConfig
	LookupEnvFn       func(name string) string
	DesktopDirFn      func() (string, error)
	UserHomeDirFn     func() (string, error)
	LaunchWorkspaceFn func(req WorkspaceLaunchRequest) error
	LaunchAppFn       func(ctx context.Context, location string) error
	IsAppRunningFn    func(location string) bool
	LoginExecFn       func(ctx context.Context, bin string, args []string, env []string) error
	DaemonStopFn      func(ctx context.Context, bin string, args []string, env []string) error
	ProbeComponentFn  func(ctx context.Context, componentID string) TargetProbe
}

func (r *Runner) registry() *agent.Registry {
	if r.Registry != nil {
		return r.Registry
	}
	return agent.NewRegistry()
}

func (r *Runner) targetOS() string {
	if strings.TrimSpace(r.TargetOS) != "" {
		return strings.TrimSpace(r.TargetOS)
	}
	return runtime.GOOS
}

func (r *Runner) userPathStore() install.PathStore {
	if r.PathStore != nil {
		return r.PathStore
	}
	return install.DefaultUserPathStore()
}

func (r *Runner) machinePathStore() install.PathStore {
	if r.MachinePathStore != nil {
		return r.MachinePathStore
	}
	return install.DefaultMachinePathStore()
}

func (r *Runner) resolveProxy(ctx context.Context) netutil.ProxyConfig {
	return netutil.ResolveOrOverride(ctx, r.ProxyOverride)
}

func (r *Runner) managedInstallDirForAdapter(a agent.Adapter) string {
	if a == nil || strings.TrimSpace(r.AppHome) == "" {
		return ""
	}
	meta := a.Meta()
	if meta.Kind == catalog.TargetKindApp {
		return ""
	}
	sub := strings.TrimSpace(meta.ManagedSubdir)
	if sub == "" {
		id := strings.ToLower(strings.TrimSpace(meta.ID))
		if id == "" {
			id = "default"
		}
		sub = "agents/" + id + "/npm"
	}
	return install.ManagedInstallDir(r.AppHome, sub)
}

func (r *Runner) detectDeps(a agent.Adapter, skipConfig bool) agent.RuntimeDeps {
	lookupEnv := r.LookupEnvFn
	if lookupEnv == nil {
		lookupEnv = detect.LookupEffectiveEnv
	}
	deps := agent.RuntimeDeps{
		AppHome: r.AppHome, TargetOS: r.targetOS(), TargetArch: r.TargetArch,
		PathStore: r.userPathStore(), MachinePathStore: r.machinePathStore(), Runner: r.CmdRunner, LookupEnv: lookupEnv,
		SkipConfigRead: skipConfig,
	}
	if r.DetectOpts != nil {
		deps.LookToolFn = r.DetectOpts.LookToolFn
	}
	if !skipConfig {
		agent.AttachConfigOverrides(&deps, r.registry(), a, r.AgentHomes, r.AgentHomeRoot, nil)
	}
	return deps
}

func (r *Runner) lookupAgent(id string) (agent.Adapter, error) {
	return r.registry().LookupOrUserError(id)
}

// ResolveDefaultWorkspaceDir resolves Desktop/AI-Workspace (or Home/AI-Workspace fallback).
func (r *Runner) ResolveDefaultWorkspaceDir() (string, error) {
	if r.DesktopDirFn != nil {
		if d, err := r.DesktopDirFn(); err == nil && strings.TrimSpace(d) != "" {
			return filepath.Join(filepath.Clean(strings.TrimSpace(d)), DefaultWorkspaceFolderName), nil
		}
	}
	if r.UserHomeDirFn != nil {
		if h, err := r.UserHomeDirFn(); err == nil && strings.TrimSpace(h) != "" {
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

// ResolveEffectiveWorkspaceDir returns the user's custom workspace directory from state.json
// if it still exists on disk as a directory; otherwise it falls back to ResolveDefaultWorkspaceDir.
func (r *Runner) ResolveEffectiveWorkspaceDir() (string, bool, error) {
	if strings.TrimSpace(r.AppHome) != "" {
		if st, err := state.LoadReadOnly(r.AppHome, ""); err == nil && st != nil {
			if custom := strings.TrimSpace(st.WorkspaceDir); custom != "" {
				if info, statErr := os.Stat(custom); statErr == nil && info.IsDir() {
					return filepath.Clean(custom), true, nil
				}
			}
		}
	}
	defDir, err := r.ResolveDefaultWorkspaceDir()
	return defDir, false, err
}

// BuildWorkspaceEnv synthesizes a clean child environment block with newly managed
// runtime/agent PATH directories placed upfront, bypassing stale parent shell PATH caches.
func (r *Runner) BuildWorkspaceEnv(req WorkspaceLaunchRequest) []string {
	sep := string(os.PathListSeparator)
	isWin := strings.EqualFold(req.TargetOS, "windows")
	if isWin {
		sep = ";"
	}

	var ordered []string
	seen := map[string]struct{}{}
	addEntries := func(expandVars bool, entries ...string) {
		for _, raw := range entries {
			for _, part := range install.SplitPathList(raw, sep) {
				trimmed := strings.TrimSpace(strings.Trim(strings.TrimSpace(part), `"`))
				if trimmed == "" {
					continue
				}
				if isWin && expandVars {
					trimmed = expandPlatformEnvVars(trimmed)
				}
				clean := filepath.Clean(trimmed)
				key := clean
				if isWin {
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

	addEntries(false, req.ExtraPaths...)
	if machinePath, expandMachine, err := readPathStoreForWorkspace(r.MachinePathStore, false, r.machinePathStore); err == nil && machinePath != "" {
		addEntries(expandMachine, machinePath)
	}
	if userPath, expandUser, err := readPathStoreForWorkspace(r.PathStore, true, r.userPathStore); err == nil && userPath != "" {
		addEntries(expandUser, userPath)
	}
	addEntries(false, os.Getenv("PATH"))

	unset := append([]string{"NODE_OPTIONS"}, req.UnsetEnv...)
	base := os.Environ()
	if userEnv := readPlatformUserEnv(r.PathStore == nil); len(userEnv) > 0 {
		userPairs := make([]string, 0, len(userEnv))
		for k, v := range userEnv {
			if tk := strings.TrimSpace(k); tk != "" && !strings.EqualFold(tk, "PATH") {
				userPairs = append(userPairs, tk+"="+v)
			}
		}
		if len(userPairs) > 0 {
			base = cmdutil.MergeEnv(base, userPairs)
		}
	}
	base = cmdutil.UnsetEnv(base, unset...)
	overrides := make([]string, 0, len(req.ExtraEnv)+1)
	if len(ordered) > 0 {
		joined := make([]string, len(ordered))
		for i, entry := range ordered {
			if isWin && strings.Contains(entry, ";") {
				joined[i] = `"` + entry + `"`
			} else {
				joined[i] = entry
			}
		}
		overrides = append(overrides, "PATH="+strings.Join(joined, sep))
	}
	for k, v := range req.ExtraEnv {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			overrides = append(overrides, strings.TrimSpace(k)+"="+strings.TrimSpace(v))
		}
	}
	return cmdutil.MergeEnv(base, overrides)
}

// BuildWorkspaceLaunchRequest prepares the launch request and child process environment.
func (r *Runner) BuildWorkspaceLaunchRequest(
	adapter agent.Adapter,
	det *agent.DetectResult,
	workspaceDir string,
) WorkspaceLaunchRequest {
	return r.buildWorkspaceLaunchRequest(adapter, det, workspaceDir, true)
}

func (r *Runner) buildWorkspaceLaunchRequest(
	adapter agent.Adapter,
	det *agent.DetectResult,
	workspaceDir string,
	includeLaunchEnv bool,
) WorkspaceLaunchRequest {
	meta := adapter.Meta()
	targetOS := r.targetOS()
	hints := adapter.WrapUpHints(det, nil)
	launchCmd := strings.TrimSpace(hints.LaunchCommand)
	if launchCmd == "" {
		launchCmd = meta.BinaryName
	}

	var extraPaths []string
	if strings.TrimSpace(r.AppHome) != "" {
		binDir := filepath.Join(r.AppHome, "bin")
		nodeDir := install.NodeBinDir(install.RuntimeDir(r.AppHome, catalog.ComponentNode), targetOS)
		gitCmdDir := install.GitCmdDir(r.AppHome)
		pwshDir := install.RuntimeDir(r.AppHome, catalog.ComponentPwsh)
		agentDir := r.managedInstallDirForAdapter(adapter)
		if !strings.EqualFold(targetOS, "windows") && agentDir != "" {
			agentDir = filepath.Join(agentDir, "bin")
		}
		for _, p := range []string{agentDir, nodeDir, binDir} {
			if strings.TrimSpace(p) != "" {
				extraPaths = append(extraPaths, p)
			}
		}
		for _, optDir := range []string{gitCmdDir, pwshDir} {
			if strings.TrimSpace(optDir) != "" {
				if info, statErr := os.Stat(optDir); statErr == nil && info.IsDir() {
					extraPaths = append(extraPaths, optDir)
				}
			}
		}
	}

	extraEnv := map[string]string{}
	var unsetEnv []string
	if strings.EqualFold(targetOS, "windows") && meta.ID == catalog.ComponentClaudeCLI {
		r.injectGitBashEnv(extraEnv)
	}
	if includeLaunchEnv {
		if envProv, ok := adapter.(agent.LaunchEnvProvider); ok {
			extra, unset := envProv.LaunchEnv(r.detectDeps(adapter, false))
			for k, v := range extra {
				if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
					extraEnv[k] = v
				}
			}
			unsetEnv = append(unsetEnv, unset...)
		}
	}

	for _, kv := range r.resolveProxy(context.Background()).ChildProxyEnv() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			extraEnv[k] = v
		}
	}

	binPath := ""
	if det != nil && strings.TrimSpace(det.Location) != "" {
		binPath = strings.TrimSpace(det.Location)
	}

	req := WorkspaceLaunchRequest{
		AppHome: r.AppHome, WorkspaceDir: workspaceDir, BinaryName: launchCmd, BinaryPath: binPath,
		DisplayName: meta.DisplayName, TargetOS: targetOS, ExtraPaths: extraPaths, ExtraEnv: extraEnv, UnsetEnv: unsetEnv,
	}
	req.MergedEnv = r.BuildWorkspaceEnv(req)
	return req
}

func stripExtraEnvKeys(extra map[string]string, keys []string) {
	if len(extra) == 0 || len(keys) == 0 {
		return
	}
	for k := range extra {
		for _, drop := range keys {
			if strings.EqualFold(strings.TrimSpace(k), strings.TrimSpace(drop)) {
				delete(extra, k)
				break
			}
		}
	}
}

func (r *Runner) injectGitBashEnv(extraEnv map[string]string) {
	if r.ProbeComponentFn != nil {
		if gp := r.ProbeComponentFn(context.Background(), catalog.ComponentGit); gp.Installed && strings.EqualFold(filepath.Base(strings.TrimSpace(gp.Location)), "bash.exe") {
			extraEnv["CLAUDE_CODE_GIT_BASH_PATH"] = strings.TrimSpace(gp.Location)
			return
		}
	}
	if managedBash := install.GitBashPath(r.AppHome); managedBash != "" {
		if info, err := os.Stat(managedBash); err == nil && !info.IsDir() {
			extraEnv["CLAUDE_CODE_GIT_BASH_PATH"] = managedBash
			return
		}
	}
	if bashPath, ok := detectSystemGitBash(r.AppHome); ok {
		extraEnv["CLAUDE_CODE_GIT_BASH_PATH"] = bashPath
	}
}

// DetectAgentForWorkspace checks whether the target binary/app is installed without inspecting config.
func (r *Runner) DetectAgentForWorkspace(ctx context.Context, a agent.Adapter) *agent.DetectResult {
	if a == nil {
		return nil
	}
	det, err := a.Detect(ctx, r.detectDeps(a, true), nil)
	if err != nil || det == nil {
		det = &agent.DetectResult{TargetID: a.Meta().ID}
	}
	if (a.Meta().Kind == catalog.TargetKindApp || !det.Installed) && r.ProbeComponentFn != nil {
		if pr := r.ProbeComponentFn(ctx, a.Meta().ID); pr.Installed {
			det.Installed, det.Managed, det.Version, det.Location, det.NeedsInstall = true, pr.Managed, pr.Version, pr.Location, false
		}
	}
	return det
}

func (r *Runner) installedAgentsForWorkspace(ctx context.Context) ([]agent.Adapter, map[string]*agent.DetectResult) {
	var installed []agent.Adapter
	dets := make(map[string]*agent.DetectResult)
	for _, a := range r.registry().List() {
		det := r.DetectAgentForWorkspace(ctx, a)
		dets[a.Meta().ID] = det
		if det != nil && det.Installed {
			installed = append(installed, a)
		}
	}
	return installed, dets
}

func resolveExplicitAgent(flagVal string) string {
	if v := strings.TrimSpace(flagVal); v != "" {
		return catalog.ResolveAlias(v)
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_ONBOARD_AGENT")); v != "" {
		return catalog.ResolveAlias(v)
	}
	return ""
}

// LaunchWorkspace creates Desktop/AI-Workspace and spawns a fresh terminal running the target CLI
// (or launches the desktop app when the resolved target is a TargetKindApp).
func (r *Runner) LaunchWorkspace(ctx context.Context, agentID string) (string, error) {
	adapter, det, err := r.resolveWorkspaceTarget(ctx, agentID)
	if err != nil {
		return "", err
	}
	if adapter.Meta().Kind == catalog.TargetKindApp {
		return r.launchDesktopApp(ctx, adapter, det, false)
	}
	if err := r.checkRequiredDeps(ctx, adapter.Meta().ID); err != nil {
		return "", err
	}
	return r.launchWorkspaceWithAdapter(adapter, det)
}

func (r *Runner) resolveWorkspaceTarget(ctx context.Context, agentID string) (agent.Adapter, *agent.DetectResult, error) {
	if explicit := resolveExplicitAgent(agentID); explicit != "" {
		a, err := r.lookupAgent(explicit)
		if err != nil {
			return nil, nil, err
		}
		det := r.DetectAgentForWorkspace(ctx, a)
		if det == nil || !det.Installed {
			meta := a.Meta()
			if meta.Kind == catalog.TargetKindApp {
				return nil, nil, &ui.UserError{
					Title: i18n.Tf("尚未安装 %s", "%s is not installed", meta.DisplayName),
					Cause: i18n.Tf("未在本机检测到已安装的 %s 桌面应用。", "%s desktop app was not found on this machine.", meta.DisplayName),
					Fix:   []string{i18n.Tf("请先安装 %s 后再打开。", "Install %s first before opening.", meta.DisplayName)},
				}
			}
			return nil, nil, &ui.UserError{
				Title: i18n.Tf("尚未安装 %s", "%s is not installed", meta.DisplayName),
				Cause: i18n.Tf("未在本机检测到可用的 %s 命令，暂时无法直接打开工作区终端。", "Could not find the `%s` command on this machine.", meta.BinaryName),
				Fix:   []string{i18n.Tf("请先安装 %s（命令行可运行：agent-onboard install --agent %s）。", "Install %s first (or run `agent-onboard install --agent %s`).", meta.DisplayName, meta.ID)},
			}
		}
		return a, det, nil
	}
	installed, dets := r.installedAgentsForWorkspace(ctx)
	switch len(installed) {
	case 0:
		return nil, nil, &ui.UserError{
			Title: i18n.T("尚未检测到已安装的 AI 助手", "No installed AI assistant detected"),
			Cause: i18n.T("本机未找到已安装的受支持 AI 助手。", "No supported AI assistant was found on this machine."),
			Fix:   []string{i18n.T("请先安装至少一个 AI 助手（例如运行 agent-onboard install --agent codex 或 --agent claude）。", "Install at least one assistant first (e.g. `agent-onboard install --agent codex` or `--agent claude`).")},
		}
	case 1:
		return installed[0], dets[installed[0].Meta().ID], nil
	default:
		var names, ids []string
		for _, a := range installed {
			names, ids = append(names, a.Meta().DisplayName), append(ids, a.Meta().ID)
		}
		return nil, nil, &ui.UserError{
			Title: i18n.T("检测到多个已安装的 AI 助手，请指定要启动的助手", "Multiple AI assistants installed; specify which to launch"),
			Cause: i18n.Tf("当前本机已安装：%s。", "Installed assistants: %s.", strings.Join(names, i18n.T("、", ", "))),
			Fix:   []string{i18n.Tf("请附加 --agent 参数指定目标助手（可选：%s），例如：agent-onboard workspace --agent %s。", "Pass --agent (%s), e.g. `agent-onboard workspace --agent %s`.", strings.Join(ids, " / "), ids[0])},
		}
	}
}

func (r *Runner) resolveInstalledDesktopAppLocation(ctx context.Context, adapter agent.Adapter, det *agent.DetectResult) (string, bool) {
	if adapter == nil || adapter.Meta().Kind != catalog.TargetKindApp {
		return "", false
	}
	meta := adapter.Meta()
	var probe TargetProbe
	if r.ProbeComponentFn != nil {
		probe = r.ProbeComponentFn(ctx, meta.ID)
	}
	if !probe.Installed || strings.TrimSpace(probe.Location) == "" {
		if det == nil {
			det = r.DetectAgentForWorkspace(ctx, adapter)
		}
		if det != nil && det.Installed && strings.TrimSpace(det.Location) != "" {
			probe.Installed = true
			probe.Location = det.Location
		}
	}
	loc := strings.TrimSpace(probe.Location)
	if !probe.Installed || loc == "" {
		return "", false
	}
	return loc, true
}

// IsDesktopAppRunning checks on demand whether the installed desktop application for targetID
// currently has a matching running process on this machine.
func (r *Runner) IsDesktopAppRunning(ctx context.Context, targetID string) bool {
	resolved := catalog.ResolveAlias(strings.TrimSpace(targetID))
	if resolved == "" {
		return false
	}
	adapter, err := r.lookupAgent(resolved)
	if err != nil || adapter == nil || adapter.Meta().Kind != catalog.TargetKindApp {
		return false
	}
	loc, ok := r.resolveInstalledDesktopAppLocation(ctx, adapter, nil)
	if !ok {
		return false
	}
	if r.IsAppRunningFn != nil {
		return r.IsAppRunningFn(loc)
	}
	if hookRun, _ := currentDesktopAppHooks(); hookRun != nil {
		return hookRun(loc)
	}
	return defaultIsDesktopAppRunning(loc)
}

func (r *Runner) launchDesktopAppDetailed(ctx context.Context, adapter agent.Adapter, det *agent.DetectResult, stripConflicts bool) (LaunchResult, error) {
	meta := adapter.Meta()
	loc, ok := r.resolveInstalledDesktopAppLocation(ctx, adapter, det)
	if !ok {
		return LaunchResult{}, &ui.UserError{
			Title: i18n.Tf("尚未安装 %s", "%s is not installed", meta.DisplayName),
			Cause: i18n.Tf("未在本机检测到已安装的 %s 桌面应用。", "%s desktop app was not found on this machine.", meta.DisplayName),
			Fix:   []string{i18n.Tf("请先安装 %s 后再打开。", "Install %s first before opening.", meta.DisplayName)},
		}
	}
	if err := r.checkRequiredDeps(ctx, meta.ID); err != nil {
		return LaunchResult{}, err
	}
	var (
		focusedExisting bool
		lErr            error
	)
	if r.LaunchAppFn != nil {
		lErr = r.LaunchAppFn(ctx, loc)
	} else {
		req := r.buildWorkspaceLaunchRequest(adapter, nil, "", !stripConflicts)
		if stripConflicts {
			for _, v := range meta.ConflictEnvVars {
				req.UnsetEnv = append(req.UnsetEnv, v, strings.ToLower(v))
			}
			stripExtraEnvKeys(req.ExtraEnv, meta.ConflictEnvVars)
			req.MergedEnv = r.BuildWorkspaceEnv(req)
		}
		if _, hookLaunch := currentDesktopAppHooks(); hookLaunch != nil {
			focusedExisting, lErr = hookLaunch(ctx, loc, req.MergedEnv)
		} else {
			focusedExisting, lErr = defaultLaunchDesktopAppWithEnv(ctx, loc, req.MergedEnv)
		}
	}
	if lErr != nil {
		return LaunchResult{}, &ui.UserError{
			Title: i18n.Tf("启动 %s 失败", "Failed to launch %s", meta.DisplayName),
			Cause: lErr.Error(),
			Fix:   []string{i18n.Tf("请尝试从开始菜单手动打开 %s。", "Try opening %s manually from the Start menu.", meta.DisplayName)},
		}
	}
	return LaunchResult{Target: loc, FocusedExisting: focusedExisting}, nil
}

func (r *Runner) launchDesktopApp(ctx context.Context, adapter agent.Adapter, det *agent.DetectResult, stripConflicts bool) (string, error) {
	res, err := r.launchDesktopAppDetailed(ctx, adapter, det, stripConflicts)
	return res.Target, err
}

// LaunchClientDetailed launches either a CLI workspace terminal or a desktop application target
// and reports whether an already-running desktop instance was brought to the foreground.
func (r *Runner) LaunchClientDetailed(ctx context.Context, agentID, clientID string, stripConflicts bool) (LaunchResult, error) {
	targetRaw := strings.TrimSpace(clientID)
	if targetRaw == "" {
		targetRaw = strings.TrimSpace(agentID)
	}
	if targetRaw == "" {
		adapter, det, err := r.resolveWorkspaceTarget(ctx, "")
		if err != nil {
			return LaunchResult{}, err
		}
		if adapter.Meta().Kind == catalog.TargetKindApp {
			return r.launchDesktopAppDetailed(ctx, adapter, det, stripConflicts)
		}
		if err := r.checkRequiredDeps(ctx, adapter.Meta().ID); err != nil {
			return LaunchResult{}, err
		}
		target, err := r.launchWorkspaceWithAdapter(adapter, det)
		return LaunchResult{Target: target}, err
	}

	resolved := catalog.ResolveAlias(targetRaw)
	adapter, err := r.lookupAgent(resolved)
	if err != nil {
		return LaunchResult{}, err
	}
	if adapter.Meta().Kind == catalog.TargetKindApp {
		return r.launchDesktopAppDetailed(ctx, adapter, nil, stripConflicts)
	}
	target, err := r.LaunchWorkspace(ctx, adapter.Meta().ID)
	return LaunchResult{Target: target}, err
}

// LaunchClient launches either a CLI workspace terminal or a desktop application target.
func (r *Runner) LaunchClient(ctx context.Context, agentID, clientID string, stripConflicts bool) (string, error) {
	res, err := r.LaunchClientDetailed(ctx, agentID, clientID, stripConflicts)
	return res.Target, err
}

func (r *Runner) launchWorkspaceWithAdapter(adapter agent.Adapter, det *agent.DetectResult) (string, error) {
	launchFn := r.LaunchWorkspaceFn
	if launchFn == nil && runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		return "", &ui.UserError{
			Title: i18n.Tf("自动拉起 %s 终端窗口失败", "Failed to launch %s terminal window", adapter.Meta().DisplayName),
			Cause: i18n.T("当前非图形终端环境不支持自动弹出新窗口", "opening a new terminal window automatically is not supported in this non-graphical environment"),
			Fix:   []string{i18n.Tf("请手动在终端中输入 %s 启动。", "Run `%s` directly in your terminal.", adapter.Meta().BinaryName)},
		}
	}
	workspaceDir, isCustom, err := r.ResolveEffectiveWorkspaceDir()
	if err != nil || strings.TrimSpace(workspaceDir) == "" {
		return "", &ui.UserError{
			Title: i18n.T("无法确定桌面工作区目录", "Failed to resolve Desktop workspace directory"),
			Cause: i18n.Tf("解析默认工作文件夹路径失败：%v", "Failed to resolve default workspace path: %v", err),
			Fix:   []string{i18n.T("请手动打开新终端并运行对应 AI 助手命令。", "Open a new terminal manually and run the assistant command.")},
		}
	}
	if !isCustom {
		if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
			return "", &ui.UserError{
				Title: i18n.Tf("创建工作文件夹失败：%s", "Failed to create workspace folder: %s", workspaceDir),
				Cause: err.Error(),
				Fix:   []string{i18n.T("请检查桌面目录写入权限，或手动打开终端进入目标项目目录。", "Check Desktop write permissions, or open a terminal in your project directory manually.")},
			}
		}
	}

	req := r.BuildWorkspaceLaunchRequest(adapter, det, workspaceDir)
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

// ExecOfficialLogin spawns the official login command either in a new terminal window
// or attached to the current TTY with conflicting third-party env vars masked.
func (r *Runner) ExecOfficialLogin(ctx context.Context, adapter agent.Adapter, det *agent.DetectResult, args []string, spawnWindow bool) (command []string, spawned bool, err error) {
	wsDir := ""
	if spawnWindow {
		if dir, dErr := r.ResolveDefaultWorkspaceDir(); dErr == nil && strings.TrimSpace(dir) != "" && os.MkdirAll(dir, 0o755) == nil {
			wsDir = dir
		}
	}
	req := r.buildWorkspaceLaunchRequest(adapter, det, wsDir, false)
	req.Args = args
	for _, v := range adapter.Meta().ConflictEnvVars {
		req.UnsetEnv = append(req.UnsetEnv, v, strings.ToLower(v))
	}
	stripExtraEnvKeys(req.ExtraEnv, adapter.Meta().ConflictEnvVars)
	req.MergedEnv = r.BuildWorkspaceEnv(req)
	bin := strings.TrimSpace(req.BinaryPath)
	if bin == "" {
		bin = strings.TrimSpace(req.BinaryName)
	}
	command = append([]string{bin}, args...)

	if spawnWindow {
		launchFn := defaultLaunchWorkspace
		if r.LaunchWorkspaceFn != nil {
			launchFn = r.LaunchWorkspaceFn
		}
		if err = launchFn(req); err == nil {
			spawned = true
		}
		return command, spawned, err
	}

	if r.UI != nil {
		r.UI.Info(i18n.T("正在启动官方账号登录（若浏览器未自动打开，可复制终端中的链接完成授权，或按提示粘贴授权码）。", "Starting official login (if your browser does not open automatically, copy the URL from the terminal and complete authorization)."))
	}
	execFn := r.defaultLoginExec
	if r.LoginExecFn != nil {
		execFn = r.LoginExecFn
	}
	return command, false, execFn(ctx, bin, args, req.MergedEnv)
}

func (r *Runner) defaultLoginExec(ctx context.Context, bin string, args, env []string) error {
	cmd, err := cmdutil.PrepareCommandWithBaseEnv(ctx, bin, args, env, nil)
	if err != nil {
		return err
	}
	tty := func(v any, def *os.File) *os.File {
		if f, ok := v.(*os.File); ok {
			return f
		}
		return def
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if r.UI != nil {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = tty(r.UI.In, os.Stdin), tty(r.UI.Out, os.Stdout), tty(r.UI.Err, os.Stderr)
	}
	return cmd.Run()
}

func hasCodexDaemonArtifacts(codexHome string) bool {
	home := strings.TrimSpace(codexHome)
	if home == "" {
		return true
	}
	paths := []string{
		filepath.Join(home, "app-server-daemon", "daemon.pid"),
		filepath.Join(home, "app-server-daemon", "app-server.pid"),
		filepath.Join(home, "app-server-control", "app-server-control.sock"),
	}
	for _, p := range paths {
		if _, err := os.Lstat(p); err == nil || !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}

func readPathStoreForWorkspace(
	explicit install.PathStore,
	isUser bool,
	fallback func() install.PathStore,
) (string, bool, error) {
	if explicit != nil {
		if ts, ok := explicit.(interface {
			GetTyped() (string, bool, error)
		}); ok {
			return ts.GetTyped()
		}
		val, err := explicit.Get()
		return val, false, err
	}
	if isUser {
		return readPlatformUserPath()
	}
	val, err := fallback().Get()
	return val, false, err
}

func (r *Runner) checkRequiredDeps(ctx context.Context, targetID string) error {
	if r.ProbeComponentFn == nil {
		return nil
	}
	recipe, ok := catalog.GetTargetRecipe(targetID)
	if !ok || len(recipe.RequiredDeps) == 0 {
		return nil
	}
	targetOS := r.targetOS()
	for _, dep := range recipe.RequiredDeps {
		spec, hasSpec := catalog.GetComponent(dep.ComponentID)
		if !hasSpec || !spec.SupportsPlatform(targetOS) {
			continue
		}
		pr := r.ProbeComponentFn(ctx, dep.ComponentID)
		if !pr.Installed {
			return &ui.UserError{
				Title: i18n.Tf("缺少运行依赖 %s，无法启动 %s", "Missing required dependency %s; cannot launch %s", spec.DisplayName, recipe.DisplayName),
				Cause: i18n.Tf("未在本机检测到已安装的 %s。", "%s is not installed on this machine.", spec.DisplayName),
				Fix:   []string{i18n.Tf("请先安装 %s（命令行可运行：agent-onboard install --agent %s）。", "Install %s first (or run `agent-onboard install --agent %s`).", spec.DisplayName, recipe.ID)},
			}
		}
		if !catalog.MeetsMinVersion(pr.Version, dep.MinVersion) {
			curVer := strings.TrimSpace(pr.Version)
			if curVer == "" {
				curVer = i18n.T("未知版本", "unknown version")
			}
			return &ui.UserError{
				Title: i18n.Tf("运行依赖 %s 版本过低，无法启动 %s", "Required dependency %s is too old to launch %s", spec.DisplayName, recipe.DisplayName),
				Cause: i18n.Tf("当前 %s 版本为 %s，低于 %s 要求的最低版本 %s。", "Current %s version is %s, which is below the minimum %s required by %s.", spec.DisplayName, curVer, dep.MinVersion, recipe.DisplayName),
				Fix:   []string{i18n.Tf("请先升级 %s 至 %s 及以上版本（命令行可运行：agent-onboard install --agent %s）。", "Upgrade %s to %s or later (or run `agent-onboard install --agent %s`).", spec.DisplayName, dep.MinVersion, recipe.ID)},
			}
		}
	}
	return nil
}

func resolveCodexBinFromEnv(binaryName, targetOS string, env []string) string {
	name := strings.TrimSpace(binaryName)
	if name == "" {
		return ""
	}
	isWin := strings.EqualFold(strings.TrimSpace(targetOS), "windows")
	sep := string(os.PathListSeparator)
	if isWin {
		sep = ";"
	}
	var pathVal string
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.EqualFold(strings.TrimSpace(k), "PATH") {
			pathVal = v
			break
		}
	}
	if strings.TrimSpace(pathVal) == "" {
		return ""
	}
	names := []string{name}
	if isWin {
		switch strings.ToLower(filepath.Ext(name)) {
		case ".exe", ".cmd", ".bat", ".com":
		case "":
			names = []string{name + ".exe", name + ".cmd", name + ".bat"}
		default:
			names = []string{name, name + ".exe", name + ".cmd", name + ".bat"}
		}
	}
	seen := map[string]struct{}{}
	for _, rawDir := range install.SplitPathList(pathVal, sep) {
		dir := strings.TrimSpace(strings.Trim(strings.TrimSpace(rawDir), `"`))
		if dir == "" {
			continue
		}
		for _, n := range names {
			clean := filepath.Clean(filepath.Join(dir, n))
			key := clean
			if isWin {
				key = strings.ToLower(clean)
			}
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			info, err := os.Stat(clean)
			if err != nil || info.IsDir() {
				continue
			}
			if info.Size() == 0 && info.Mode().IsRegular() {
				continue
			}
			if isWin {
				if detect.IsWindowsAppsReparseStub(clean) {
					continue
				}
			} else if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
				continue
			}
			return clean
		}
	}
	return ""
}

// StopCodexDaemonBestEffort synchronously stops any lingering Codex CLI v0.157+ background
// app-server daemon (`codex app-server daemon stop`) with a bounded 6s timeout and no console
// window so updated config.toml / auth.json credentials take effect immediately on next launch.
// When no daemon state artifacts exist under codexHome (production path), it returns in 0ms.
func (r *Runner) StopCodexDaemonBestEffort(ctx context.Context, codexHome string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if r.DaemonStopFn == nil && strings.TrimSpace(codexHome) != "" && !hasCodexDaemonArtifacts(codexHome) {
		return
	}
	codexAdapter, err := r.lookupAgent(catalog.ComponentCodexCLI)
	if err != nil || codexAdapter == nil {
		return
	}

	targetOS := r.targetOS()
	var extraPaths []string
	if strings.TrimSpace(r.AppHome) != "" {
		agentDir := r.managedInstallDirForAdapter(codexAdapter)
		if !strings.EqualFold(targetOS, "windows") && agentDir != "" {
			agentDir = filepath.Join(agentDir, "bin")
		}
		for _, p := range []string{agentDir, install.NodeBinDir(install.RuntimeDir(r.AppHome, catalog.ComponentNode), targetOS)} {
			if strings.TrimSpace(p) != "" {
				extraPaths = append(extraPaths, p)
			}
		}
	}
	env := r.BuildWorkspaceEnv(WorkspaceLaunchRequest{TargetOS: targetOS, ExtraPaths: extraPaths})

	var bin string
	if r.DetectOpts != nil && r.DetectOpts.LookToolFn != nil {
		probeCtx, probeCancel := context.WithTimeout(ctx, 3*time.Second)
		det := r.DetectAgentForWorkspace(probeCtx, codexAdapter)
		probeCancel()
		if det == nil || !det.Installed {
			return
		}
		bin = strings.TrimSpace(det.Location)
		if bin == "" {
			bin = strings.TrimSpace(codexAdapter.Meta().BinaryName)
		}
	} else {
		bin = resolveCodexBinFromEnv(codexAdapter.Meta().BinaryName, targetOS, env)
	}
	if bin == "" {
		return
	}

	stopCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	args := []string{"app-server", "daemon", "stop"}
	if r.DaemonStopFn != nil {
		_ = r.DaemonStopFn(stopCtx, bin, args, env)
		return
	}
	cmd, prepErr := cmdutil.PrepareCommandWithBaseEnv(stopCtx, bin, args, env, nil)
	if prepErr != nil {
		return
	}
	applyHiddenWindowAttr(cmd)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	_ = cmdutil.Run(cmd)
}
