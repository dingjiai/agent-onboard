package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/cfgflow"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/inspect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/launch"
	"github.com/dingjiai/agent-onboard/internal/netprobe"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/selfupdate"
	"github.com/dingjiai/agent-onboard/internal/setup"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// Re-exported constants and type aliases from the 5 orthogonal subpackages
// (zero struct duplication, 100% API compatibility for CLI, GUI, and tests).
const (
	EnvStateOutdated           = inspect.EnvStateOutdated
	EnvStateLatest             = inspect.EnvStateLatest
	EnvCategoryDependency      = inspect.EnvCategoryDependency
	EnvTierRecommended         = inspect.EnvTierRecommended
	DefaultWorkspaceFolderName = launch.DefaultWorkspaceFolderName
)

type (
	BundlePathHooks         = inspect.BundlePathHooks
	DoctorOptions           = inspect.DoctorOptions
	InspectOptions          = inspect.InspectOptions
	ComponentProbeResult    = inspect.ComponentProbeResult
	ComponentDepStatus      = inspect.ComponentDepStatus
	RegistryConflictItem    = inspect.RegistryConflictItem
	TargetStatus            = inspect.TargetStatus
	SummaryItem             = inspect.SummaryItem
	InstalledEnvItem        = inspect.InstalledEnvItem
	DeviceSummary           = inspect.DeviceSummary
	ComponentUpdateInfo     = inspect.ComponentUpdateInfo
	InstallComponentInfo    = inspect.InstallComponentInfo
	InstallOptions          = setup.InstallOptions
	ComponentProbe          = setup.ComponentProbe
	ComponentInstallResult  = setup.ComponentInstallResult
	InstallComponentsResult = setup.InstallComponentsResult
	UpdateOptions           = setup.UpdateOptions
	ConfigureOptions        = cfgflow.ConfigureOptions
	AuthSwitchResult        = cfgflow.AuthSwitchResult
	VerifyOptions           = netprobe.VerifyOptions
	DirectConfigureOptions  = netprobe.DirectConfigureOptions
	TestConfigResult        = netprobe.TestConfigResult
	AuditModelOptions       = netprobe.AuditModelOptions
	AuditReport             = netprobe.AuditReport
	OfficialNetworkStatus   = netprobe.OfficialNetworkStatus
	WorkspaceLaunchRequest  = launch.WorkspaceLaunchRequest
)

// UninstallOptions controls uninstall behavior.
type UninstallOptions struct {
	Target       string
	Agent        string
	All          bool
	Yes          bool
	Force        bool
	FullTeardown *bool
	Expected     *ComponentProbe
}

// ComponentStatusProbe extracts the copy-identity probe fields from an inspected ComponentStatus.
func ComponentStatusProbe(c inspect.ComponentStatus) ComponentProbe {
	return ComponentProbe{
		Installed: c.Installed, Managed: c.Managed, Version: c.Version,
		Location: c.Location, PackageFullName: c.PackageFullName, BundleVersion: c.BundleVersion,
	}
}

// Engine is the thin top-level coordinator composing inspect, setup, cfgflow, netprobe, and launch.
type Engine struct {
	Version              string
	UI                   *ui.Printer
	Registry             *agent.Registry
	AppHome              string
	AgentHomes           map[string]string
	AgentHomeRoot        string
	HTTPClient           *http.Client
	NodeMirrorBase       string
	GitMirrorBase        string
	GitSHA256Override    string
	PwshMirrorBase       string
	PwshSHA256Override   string
	NpmRegistry          string
	UpdateBaseURL        string
	UpdateBases          []string
	UpdateManifestURL    string
	AllowLoopbackHTTP    bool
	PathStore            install.PathStore
	MachinePathStore     install.PathStore
	Runner               install.CommandRunner
	GitExtractFn         func(ctx context.Context, sfxExe, stageDir string) error
	LaunchWorkspaceFn    func(req WorkspaceLaunchRequest) error
	LaunchAppFn          func(ctx context.Context, location string) error
	LoginExecFn          func(ctx context.Context, bin string, args []string, env []string) error
	DaemonStopFn         func(ctx context.Context, bin string, args []string, env []string) error
	NetworkProbeFn       func(ctx context.Context, targetURL string, proxyCfg netutil.ProxyConfig, checkGeo bool) netutil.EndpointProbeResult
	ProbeComponentFn     func(ctx context.Context, componentID string) (ComponentProbeResult, bool)
	DetectOpts           *detect.Options
	ProxyOverride        *netutil.ProxyConfig
	EnvAuditFn           func(appHome, targetHome string) detect.EnvAudit
	LookupEnvFn          func(name string) string
	NowFn                func() time.Time
	ExePathFn            func() (string, error)
	BundlePaths          *BundlePathHooks
	ConfigWriterFn       func(home string) config.Writer
	DeferredSelfDeleteFn func(exePath, binDir, appHome string) error
	CodexAppInstallerFn  func(ctx context.Context) (channel string, detail string, err error)
	StoreAppInstallerFn  func(ctx context.Context, componentID string) (channel string, detail string, err error)
	DetectAppxFn         func(ctx context.Context, opts detect.AppxMatchOptions) (detect.AppxPackageInfo, bool)

	defaultsMu   sync.Mutex
	lockMu       sync.Mutex
	cleanedOld   bool
	proxyNoticed atomic.Bool
}

// SetAgentHome records a per-agent config home override on e.AgentHomes,
// keeping aliases and targets sharing the same AuthScope synchronized.
func (e *Engine) SetAgentHome(agentID, dir string) {
	id := strings.ToLower(strings.TrimSpace(agentID))
	if id == "" {
		return
	}
	if e.AgentHomes == nil {
		e.AgentHomes = map[string]string{}
	}
	keys := []string{id}
	if resolved := catalog.ResolveAlias(id); resolved != id {
		keys = append(keys, resolved)
	} else {
		id = resolved
	}
	if recipe, ok := catalog.GetTargetRecipe(catalog.ResolveAlias(id)); ok && strings.TrimSpace(recipe.AuthScope) != "" {
		scope := strings.ToLower(strings.TrimSpace(recipe.AuthScope))
		keys = append(keys, scope)
		for _, r := range catalog.AllTargetRecipes() {
			if strings.EqualFold(r.AuthScope, scope) {
				keys = append(keys, strings.ToLower(r.ID))
			}
		}
	}
	for _, k := range keys {
		if strings.TrimSpace(dir) == "" {
			delete(e.AgentHomes, k)
		} else {
			e.AgentHomes[k] = dir
		}
	}
}

func (e *Engine) ensureDefaults() error {
	e.defaultsMu.Lock()
	defer e.defaultsMu.Unlock()
	if e.UI == nil {
		e.UI = ui.NewPrinter(os.Stdin, os.Stdout, os.Stderr)
	}
	if e.Version == "" {
		e.Version = "0.2.0-dev"
	}
	if e.AppHome == "" {
		h, err := state.AppHome()
		if err != nil {
			return err
		}
		e.AppHome = h
	}
	return nil
}

func (e *Engine) registry() *agent.Registry {
	if e.Registry != nil {
		return e.Registry
	}
	return agent.NewRegistry()
}

func (e *Engine) resolvedTargetOS() string {
	if e.DetectOpts != nil && e.DetectOpts.OSOverride != nil && strings.TrimSpace(e.DetectOpts.OSOverride.GOOS) != "" {
		return strings.TrimSpace(e.DetectOpts.OSOverride.GOOS)
	}
	return runtime.GOOS
}

func (e *Engine) resolvedTargetArch() string {
	if e.DetectOpts != nil && e.DetectOpts.OSOverride != nil && strings.TrimSpace(e.DetectOpts.OSOverride.GOARCH) != "" {
		return strings.TrimSpace(e.DetectOpts.OSOverride.GOARCH)
	}
	return runtime.GOARCH
}

func (e *Engine) resolveCurrentExe() string {
	fn := e.ExePathFn
	if fn == nil {
		fn = os.Executable
	}
	if p, err := fn(); err == nil {
		return strings.TrimSpace(p)
	}
	return ""
}

func (e *Engine) emitProxyNoticeOnce(cfg netutil.ProxyConfig) {
	if cfg.Mode != netutil.ProxyModeWinINET && cfg.Mode != netutil.ProxyModeWinINETDead {
		return
	}
	if !e.proxyNoticed.CompareAndSwap(false, true) {
		return
	}
	if cfg.Mode == netutil.ProxyModeWinINET {
		addr := cfg.HTTPSProxy
		if addr == "" {
			addr = cfg.HTTPProxy
		}
		if addr == "" {
			addr = cfg.ProbeTarget
		}
		e.UI.Info(i18n.Tf("已自动识别并复用 Windows 系统代理（%s）。", "Detected and reusing Windows system proxy (%s).", addr))
		return
	}
	msg := strings.TrimSpace(cfg.Warning)
	if msg == "" {
		msg = i18n.T("检测到 Windows 系统代理端口无响应，已自动回退直连。", "Windows system proxy port is unreachable; fell back to direct connection.")
	}
	e.UI.Warn(msg)
}

func (e *Engine) loadOrRecoverState() (*state.State, error) {
	return state.LoadOrRecover(e.AppHome, e.Version, e.registry().IDs(), func() {
		e.UI.Warn(i18n.T(
			"检测到状态文件 state.json 已损坏，已备份为 state.json.corrupt 并按磁盘现状重建托管状态。",
			"state.json is corrupt; backed up to state.json.corrupt and rebuilt managed state from disk.",
		))
	})
}

func (e *Engine) withInstanceLock(fn func() error) error {
	return e.withInstanceLockExt(func(_ func()) error { return fn() })
}

func (e *Engine) withInstanceLockExt(fn func(markUnlinkLock func()) error) error {
	if err := e.ensureDefaults(); err != nil {
		return err
	}
	lk, err := fsutil.AcquireInstanceLock(e.AppHome)
	if err != nil {
		if errors.Is(err, fsutil.ErrAlreadyRunning) {
			return &ui.UserError{
				Title: i18n.T("检测到另一个 agent-onboard 实例正在运行", "Another agent-onboard instance is already running"),
				Cause: i18n.T("同一时间只能有一个 agent-onboard 实例执行安装、配置、更新或卸载操作，以避免文件冲突或配置损坏。", "Only one agent-onboard instance can install, configure, update, or uninstall at a time to avoid file conflicts."),
				Fix:   []string{i18n.T("请等待另一个窗口中的 agent-onboard 运行完成，或关闭另一个实例后再重试。", "Wait for the other agent-onboard window to finish or close it, then retry.")},
				Err:   err,
			}
		}
		return err
	}
	var unlinkOnRelease bool
	defer func() {
		if unlinkOnRelease {
			_ = lk.ReleaseAndUnlink()
			_ = os.Remove(e.AppHome)
		} else {
			_ = lk.Release()
		}
	}()

	e.cleanupStaleOldBinariesBestEffort()
	err = fn(func() { unlinkOnRelease = true })
	if err != nil {
		unlinkOnRelease = false
	}
	return err
}

func (e *Engine) cleanupStaleOldBinariesBestEffort() {
	e.lockMu.Lock()
	shouldCleanOld := !e.cleanedOld
	e.cleanedOld = true
	e.lockMu.Unlock()
	if shouldCleanOld {
		install.CleanupStaleOldBinaries(e.AppHome, e.resolveCurrentExe())
	}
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

func authScopeForAdapter(a agent.Adapter) string { return agent.AuthScope(a) }

func (e *Engine) defaultAgentIDForHint() string {
	if def := e.registry().Default(); def != nil {
		return def.Meta().ID
	}
	if ids := e.registry().IDs(); len(ids) > 0 {
		return ids[0]
	}
	return catalog.ComponentCodexCLI
}

func (e *Engine) lookupAgent(id string) (agent.Adapter, error) {
	return e.registry().LookupOrUserError(id)
}

func (e *Engine) resolveTargetAgent(flagVal string, warnFallback bool) (agent.Adapter, error) {
	if explicit := resolveExplicitAgent(flagVal); explicit != "" {
		return e.lookupAgent(explicit)
	}
	reg := e.registry()
	def := reg.Default()
	if def == nil {
		return nil, errors.New(i18n.T("未注册任何 AI 助手适配器", "no AI assistant adapters registered"))
	}
	if warnFallback && reg.Len() >= 2 {
		hint := i18n.Tf("未指定 --target，默认操作 %s。", "No --target specified; defaulting to %s.", def.Meta().ID)
		for _, a := range reg.List() {
			if a.Meta().ID != def.Meta().ID {
				hint = i18n.Tf("未指定 --target，默认操作 %s（如需操作 %s 请附加 --target %s）。", "No --target specified; defaulting to %s (pass --target %s for %s).", def.Meta().ID, i18n.T(a.Meta().DisplayName, a.Meta().ID), i18n.T(a.Meta().ID, a.Meta().DisplayName))
				break
			}
		}
		e.UI.Warn(hint)
	}
	return def, nil
}

func (e *Engine) EnsureDefaults() error { return e.ensureDefaults() }

func (e *Engine) ConfiguredAgents() []agent.Adapter { return e.configuredAgents() }

func (e *Engine) AuthenticatedAgents() []agent.Adapter { return e.authenticatedAgents() }

func (e *Engine) InspectAuth(a agent.Adapter) (config.AuthStatus, bool) {
	return e.cfgflowRunner().InspectAuth(a)
}

func (e *Engine) ConfigPaths(a agent.Adapter) []string {
	return e.cfgflowRunner().ConfigPaths(a)
}

func (e *Engine) ReadSavedAPIKey(targetID string) (string, bool, error) {
	a, err := e.lookupFor(targetID)
	if err != nil {
		return "", false, err
	}
	key, found := e.cfgflowRunner().ReadSavedAPIKey(a)
	return key, found, nil
}

func (e *Engine) PromptInstalledEnvUninstall(ctx context.Context) (UninstallOptions, bool, bool, bool) {
	return e.promptInstalledEnvUninstall(ctx)
}

func (e *Engine) promptInstalledEnvUninstall(ctx context.Context) (opts UninstallOptions, ok bool, needPause bool, eof bool) {
	summary, err := e.InspectDeviceWithOptions(ctx, InspectOptions{ComponentsOnly: true})
	if err != nil {
		e.UI.ClearScreen()
		e.UI.Warn(i18n.T("检测本机已装环境失败：", "Failed to inspect installed components: ") + err.Error())
		return UninstallOptions{}, false, true, false
	}

	var clients []InstalledEnvItem
	var deps []InstalledEnvItem
	for _, it := range summary.InstalledEnv {
		if it.Category == EnvCategoryDependency {
			deps = append(deps, it)
		} else {
			clients = append(clients, it)
		}
	}

	canFullUninstall := summary.CanFullUninstall
	if !canFullUninstall {
		cfg := e.cfgflowRunner()
		for _, target := range summary.Targets {
			adapter, _ := e.registry().Get(target.TargetID)
			if _, found := cfg.HasBackupOnDisk(adapter, nil); found {
				canFullUninstall = true
				break
			}
		}
	}
	hasRemovableSelf := install.HasRemovableSelf(e.AppHome, e.resolveCurrentExe())
	if len(clients) == 0 && len(deps) == 0 && !canFullUninstall && !hasRemovableSelf {
		e.UI.ClearScreen()
		e.UI.Info(i18n.T("当前本机未检测到已安装的运行环境或受管足迹，无需卸载。", "No installed components or managed state found; nothing to uninstall."))
		return UninstallOptions{}, false, true, false
	}

	var actionChoices []UninstallOptions
	var menuItems []ui.MenuItem

	appendSection := func(sectionTitle string, list []InstalledEnvItem) {
		for _, it := range list {
			title := it.Name
			if ver := strings.TrimSpace(it.Version); ver != "" {
				title += " " + ver
			}
			origin := i18n.T("本软件安装", "Managed")
			if !it.Managed {
				origin = i18n.T("电脑原有", "Existing PC")
			}
			desc := sectionTitle + " · " + origin
			if loc := strings.TrimSpace(it.Location); loc != "" {
				desc += " · " + loc
			}
			if len(it.UsedBy) > 0 {
				desc += i18n.Tf("（供 %s 使用中）", " (used by %s)", strings.Join(it.UsedBy, " / "))
			}
			var expected *ComponentProbe
			if comp, ok := summary.Components[it.ID]; ok {
				p := ComponentStatusProbe(comp)
				expected = &p
			}
			actionChoices = append(actionChoices, UninstallOptions{Target: it.ID, Expected: expected})
			menuItems = append(menuItems, ui.MenuItem{Key: strconv.Itoa(len(actionChoices)), Title: title, Desc: desc, Badge: i18n.T("可卸载", "Removable"), BadgeStatus: ui.StatusOK})
		}
	}

	appendSection(i18n.T("主程序", "Client"), clients)
	appendSection(i18n.T("运行依赖", "Dependency"), deps)

	if hasRemovableSelf {
		actionChoices = append(actionChoices, UninstallOptions{Target: "self"})
		menuItems = append(menuItems, ui.MenuItem{
			Key:         strconv.Itoa(len(actionChoices)),
			Title:       strings.TrimSpace("agent-onboard " + strings.TrimSpace(e.Version)),
			Desc:        i18n.T("工具本体 · 仅移除本工具，保留已装组件、配置与密钥", "This Tool · Remove only agent-onboard; keep installed components, configs, and keys"),
			Badge:       i18n.T("可卸载", "Removable"),
			BadgeStatus: ui.StatusOK,
		})
	}

	if canFullUninstall {
		actionChoices = append(actionChoices, UninstallOptions{All: true})
		menuItems = append(menuItems, ui.MenuItem{
			Key:         strconv.Itoa(len(actionChoices)),
			Title:       i18n.T("一键卸载全部受管环境并退出", "Uninstall All Managed Components & Exit"),
			Desc:        i18n.T("还原全部配置备份，移除全部受管主程序、依赖与工具本体", "Restore all backups and remove all managed clients, dependencies, and agent-onboard"),
			Badge:       i18n.T("全量清理", "Full Wipe"),
			BadgeStatus: ui.StatusFail,
		})
	}
	menuItems = append(menuItems, ui.MenuItem{Key: "0", Title: i18n.T("返回", "Back"), SpaceBefore: true})

	e.UI.ClearScreen()
	e.UI.Menu(
		i18n.T("卸载与环境管理", "Uninstall & Cleanup"),
		i18n.T("单项卸载保留配置，全量清理还原备份", "Single uninstall keeps config; full wipe restores backups"),
		menuItems,
	)

	if len(actionChoices) == 0 {
		e.UI.Info(i18n.T("当前没有可由本工具卸载的托管项。", "No removable managed items found."))
		return UninstallOptions{}, false, true, false
	}

	idx, isEOF := e.promptLoginChoice(i18n.Tf("\n  请选择 [0-%d]: ", "\n  Select [0-%d]: ", len(actionChoices)), len(actionChoices))
	if isEOF || idx == 0 {
		return UninstallOptions{}, false, false, isEOF
	}
	return actionChoices[idx-1], true, false, false
}

func (e *Engine) configuredAgents() []agent.Adapter {
	var out []agent.Adapter
	seenScope := map[string]struct{}{}
	cfg := e.cfgflowRunner()
	for _, a := range e.registry().List() {
		scope := authScopeForAdapter(a)
		if _, dup := seenScope[scope]; dup {
			continue
		}
		if cfg.HasAPIKey(a) {
			seenScope[scope] = struct{}{}
			out = append(out, a)
		}
	}
	return out
}

func (e *Engine) authenticatedAgents() []agent.Adapter {
	var out []agent.Adapter
	seenScope := map[string]struct{}{}
	cfg := e.cfgflowRunner()
	for _, a := range e.registry().List() {
		scope := authScopeForAdapter(a)
		if _, dup := seenScope[scope]; dup {
			continue
		}
		if cfg.HasAnyAuth(a) {
			seenScope[scope] = struct{}{}
			out = append(out, a)
		}
	}
	return out
}

// --- Orthogonal subpackage runner factories ---

func (e *Engine) inspectRunner() *inspect.Runner {
	return &inspect.Runner{
		Version: e.Version, UI: e.UI, Registry: e.registry(), AppHome: e.AppHome, AgentHomes: e.AgentHomes, AgentHomeRoot: e.AgentHomeRoot,
		HTTPClient: e.HTTPClient, NodeMirrorBase: e.NodeMirrorBase, NpmRegistry: e.NpmRegistry, PathStore: e.PathStore, MachinePathStore: e.MachinePathStore, CmdRunner: e.Runner,
		ProbeComponentFn: e.ProbeComponentFn, DetectOpts: e.DetectOpts, ProxyOverride: e.ProxyOverride, EnvAuditFn: e.EnvAuditFn,
		LookupEnvFn: e.LookupEnvFn, NowFn: e.NowFn, ExePathFn: e.ExePathFn, BundlePaths: e.BundlePaths, ConfigWriterFn: e.ConfigWriterFn, DetectAppxFn: e.DetectAppxFn,
	}
}
func (e *Engine) cfgflowRunner() *cfgflow.Runner {
	return &cfgflow.Runner{
		Version: e.Version, UI: e.UI, Registry: e.registry(), AppHome: e.AppHome, AgentHomes: e.AgentHomes, AgentHomeRoot: e.AgentHomeRoot,
		TargetOS: e.resolvedTargetOS(), ConfigWriterFn: e.ConfigWriterFn, WithLock: e.withInstanceLock,
	}
}
func (e *Engine) netprobeRunner() *netprobe.Runner {
	return &netprobe.Runner{
		UI: e.UI, Registry: e.registry(), AppHome: e.AppHome, AgentHomes: e.AgentHomes, AgentHomeRoot: e.AgentHomeRoot,
		TargetOS: e.resolvedTargetOS(), HTTPClient: e.HTTPClient, ProxyOverride: e.ProxyOverride,
		EmitProxyOnce: e.emitProxyNoticeOnce, ConfigWriterFn: e.ConfigWriterFn, NetworkProbeFn: e.NetworkProbeFn,
	}
}
func (e *Engine) launchRunner() *launch.Runner {
	var desktopFn, homeFn func() (string, error)
	if e.BundlePaths != nil {
		desktopFn, homeFn = e.BundlePaths.DesktopDirFn, e.BundlePaths.UserHomeDirFn
	}
	return &launch.Runner{
		UI: e.UI, Registry: e.registry(), AppHome: e.AppHome, AgentHomes: e.AgentHomes, AgentHomeRoot: e.AgentHomeRoot,
		TargetOS: e.resolvedTargetOS(), TargetArch: e.resolvedTargetArch(),
		PathStore: e.PathStore, MachinePathStore: e.MachinePathStore, CmdRunner: e.Runner, DetectOpts: e.DetectOpts,
		ProxyOverride: e.ProxyOverride, LookupEnvFn: e.LookupEnvFn, DesktopDirFn: desktopFn, UserHomeDirFn: homeFn,
		LaunchWorkspaceFn: e.LaunchWorkspaceFn, LaunchAppFn: e.LaunchAppFn, LoginExecFn: e.LoginExecFn, DaemonStopFn: e.DaemonStopFn,
		ProbeComponentFn: func(ctx context.Context, id string) launch.TargetProbe {
			pr := e.inspectRunner().ProbeComponent(ctx, id)
			return launch.TargetProbe{Installed: pr.Installed, Managed: pr.Managed, Version: pr.Version, Location: pr.Location}
		},
	}
}
func (e *Engine) setupRunner() *setup.Runner {
	return &setup.Runner{
		Version: e.Version, UI: e.UI, Registry: e.registry(), AppHome: e.AppHome, AgentHomes: e.AgentHomes, AgentHomeRoot: e.AgentHomeRoot,
		HTTPClient: e.HTTPClient, NodeMirrorBase: e.NodeMirrorBase, GitMirrorBase: e.GitMirrorBase, GitSHA256Override: e.GitSHA256Override,
		PwshMirrorBase: e.PwshMirrorBase, PwshSHA256Override: e.PwshSHA256Override, NpmRegistry: e.NpmRegistry,
		UpdateBaseURL: e.UpdateBaseURL, UpdateBases: e.UpdateBases, UpdateManifestURL: e.UpdateManifestURL,
		AllowLoopbackHTTP: e.AllowLoopbackHTTP, TargetOS: e.resolvedTargetOS(), TargetArch: e.resolvedTargetArch(),
		PathStore: e.PathStore, MachinePathStore: e.MachinePathStore, CmdRunner: e.Runner, GitExtractFn: e.GitExtractFn,
		DetectOpts: e.DetectOpts, ProxyOverride: e.ProxyOverride, LookupEnvFn: e.LookupEnvFn, NowFn: e.NowFn, ExePathFn: e.ExePathFn,
		DeferredSelfDeleteFn: e.DeferredSelfDeleteFn, CodexAppInstallerFn: e.CodexAppInstallerFn, StoreAppInstallerFn: e.StoreAppInstallerFn,
		WithLock: e.withInstanceLock, EmitProxyOnce: e.emitProxyNoticeOnce,
		PreflightFn: func(ctx context.Context, id string) (*detect.Report, map[string]*agent.DetectResult, error) {
			rep, dets, _, err := e.inspectRunner().CollectDoctor(ctx, DoctorOptions{Agent: id})
			return rep, dets, err
		},
		DoctorFn: func(ctx context.Context, id string) (*detect.Report, map[string]*agent.DetectResult, error) {
			rep, dets, _, err := e.inspectRunner().RunDoctorInternal(ctx, DoctorOptions{Agent: id})
			return rep, dets, err
		},
		ProbeComponentFn: func(ctx context.Context, id string) setup.ComponentProbe {
			pr := e.inspectRunner().ProbeComponent(ctx, id)
			return setup.ComponentProbe{
				Installed: pr.Installed, Managed: pr.Managed, Version: pr.Version,
				Location: pr.Location, PackageFullName: pr.PackageFullName, BundleVersion: pr.BundleVersion,
			}
		},
	}
}

func (e *Engine) resolveFor(agentID string) (agent.Adapter, error) {
	if err := e.ensureDefaults(); err != nil {
		return nil, err
	}
	return e.resolveTargetAgent(agentID, true)
}

func (e *Engine) lookupFor(agentID string) (agent.Adapter, error) {
	if err := e.ensureDefaults(); err != nil {
		return nil, err
	}
	return e.lookupAgent(agentID)
}

func (e *Engine) withDefaults(fn func() error) error {
	if err := e.ensureDefaults(); err != nil {
		return err
	}
	return fn()
}

// --- Thin single-domain delegations ---

func (e *Engine) ProbeComponent(ctx context.Context, id string) ComponentProbeResult {
	_ = e.ensureDefaults()
	return e.inspectRunner().ProbeComponent(ctx, id)
}
func (e *Engine) InstalledTargetGroupsFast(ctx context.Context) []string {
	_ = e.ensureDefaults()
	return e.inspectRunner().InstalledTargetGroupsFast(ctx)
}
func (e *Engine) InspectDevice(ctx context.Context) (*DeviceSummary, error) {
	return e.InspectDeviceWithOptions(ctx, InspectOptions{})
}
func (e *Engine) InspectDeviceWithOptions(ctx context.Context, opts InspectOptions) (res *DeviceSummary, err error) {
	err = e.withDefaults(func() error { res, err = e.inspectRunner().InspectDeviceWithOptions(ctx, opts); return err })
	return
}
func (e *Engine) CheckComponentUpdatesOnly(ctx context.Context, components map[string]inspect.ComponentStatus, detailID string) map[string]ComponentUpdateInfo {
	if err := e.ensureDefaults(); err != nil {
		return map[string]ComponentUpdateInfo{}
	}
	return e.inspectRunner().CheckComponentUpdatesOnly(ctx, components, detailID)
}
func (e *Engine) RenderDeviceSummary(s *DeviceSummary, showAdvanced bool) {
	e.inspectRunner().RenderDeviceSummary(s, showAdvanced)
}
func (e *Engine) RunDoctorWithOptions(ctx context.Context, opts DoctorOptions) (rep *detect.Report, err error) {
	err = e.withDefaults(func() error { rep, err = e.inspectRunner().RunDoctorWithOptions(ctx, opts); return err })
	return
}
func (e *Engine) ExportDiagnosticBundle(ctx context.Context, opts DoctorOptions) (path string, err error) {
	err = e.withDefaults(func() error { path, err = e.inspectRunner().ExportDiagnosticBundle(ctx, opts); return err })
	return
}
func (e *Engine) ListInstallableComponents(ctx context.Context) []InstallComponentInfo {
	_ = e.ensureDefaults()
	return e.inspectRunner().ListInstallableComponents(ctx)
}
func (e *Engine) RunInstallWithOptions(ctx context.Context, opts InstallOptions) (*detect.Report, error) {
	a, err := e.resolveFor(opts.Agent)
	if err != nil {
		return nil, err
	}
	return e.setupRunner().RunInstallWithOptions(ctx, a)
}
func (e *Engine) RunInstallTarget(ctx context.Context, targetID string) (res *InstallComponentsResult, err error) {
	err = e.withDefaults(func() error {
		res, err = e.setupRunner().RunInstallTarget(ctx, targetID)
		return err
	})
	return
}
func (e *Engine) RunInstallSingleComponent(ctx context.Context, id string) (res *InstallComponentsResult, err error) {
	err = e.withDefaults(func() error {
		res, err = e.setupRunner().RunInstallSingleComponent(ctx, id)
		return err
	})
	return
}
func (e *Engine) RunInstallWithDependencies(ctx context.Context, id string) (res *InstallComponentsResult, err error) {
	err = e.withDefaults(func() error {
		res, err = e.setupRunner().RunInstallWithDependencies(ctx, id)
		return err
	})
	return
}
func (e *Engine) RunInstallExternalTakeover(ctx context.Context, id, location, version string) (res *InstallComponentsResult, err error) {
	err = e.withDefaults(func() error {
		res, err = e.setupRunner().RunInstallExternalTakeover(ctx, id, location, version)
		return err
	})
	return
}
func (e *Engine) RunInstallComponents(ctx context.Context, ids []string) (res *InstallComponentsResult, err error) {
	err = e.withDefaults(func() error {
		res, err = e.setupRunner().RunInstallComponents(ctx, ids)
		return err
	})
	return
}
func (e *Engine) CanBackgroundSelfUpdate() bool { return e.setupRunner().CanBackgroundSelfUpdate() }
func (e *Engine) StageSelfUpdate(ctx context.Context, opts UpdateOptions) (res *selfupdate.StagedUpdate, err error) {
	err = e.withDefaults(func() error { res, err = e.setupRunner().StageSelfUpdate(ctx, opts); return err })
	return
}
func (e *Engine) CommitSelfUpdate(staged *selfupdate.StagedUpdate) (res *selfupdate.ApplyResult, err error) {
	err = e.withDefaults(func() error {
		res, err = e.setupRunner().CommitSelfUpdate(staged)
		return err
	})
	return
}
func (e *Engine) CheckSelfUpdate(ctx context.Context, opts UpdateOptions) (res *selfupdate.CheckResult, err error) {
	err = e.withDefaults(func() error { res, err = e.setupRunner().CheckSelfUpdate(ctx, opts); return err })
	return
}
func (e *Engine) RunUpdate(ctx context.Context, opts UpdateOptions) error {
	return e.withDefaults(func() error {
		return e.setupRunner().RunUpdate(ctx, opts)
	})
}
func (e *Engine) stopCodexDaemonIfNeeded(ctx context.Context, adapter agent.Adapter) {
	if adapter == nil || authScopeForAdapter(adapter) != catalog.AuthScopeCodex {
		return
	}
	override := strings.TrimSpace(agent.ResolveConfigHomeOverride(e.AgentHomes, e.AgentHomeRoot, adapter.Meta().ID))
	// Host-machine protection (testing hygiene): when Codex config home is redirected
	// to an isolated test directory (via AgentHomes / AgentHomeRoot / ConfigWriterFn) and
	// no DaemonStopFn mock is injected, never shell out to the host machine's real `codex` daemon.
	if e.DaemonStopFn == nil && (override != "" || e.ConfigWriterFn != nil) {
		return
	}
	codexHome, _ := adapter.ConfigHome(agent.RuntimeDeps{
		AppHome:            e.AppHome,
		TargetOS:           e.resolvedTargetOS(),
		ConfigHomeOverride: override,
	})
	e.launchRunner().StopCodexDaemonBestEffort(ctx, codexHome)
}

func (e *Engine) ConfigureDirect(ctx context.Context, req DirectConfigureOptions) (*config.WriteResult, error) {
	a, err := e.resolveFor(req.Agent)
	if err != nil {
		return nil, err
	}
	wsDir, _, _ := e.launchRunner().ResolveEffectiveWorkspaceDir()
	res, err := e.cfgflowRunner().ConfigureDirect(ctx, a, cfgflow.DirectConfigureInput{
		Agent: req.Agent, BaseURL: req.BaseURL, APIKey: req.APIKey, Model: req.Model,
		OpusModel: req.OpusModel, SonnetModel: req.SonnetModel, HaikuModel: req.HaikuModel,
		AuthMode: req.AuthMode, WorkspaceDir: wsDir, Presets: req.Presets,
	})
	if err == nil && res != nil && len(res.WrittenPaths) > 0 {
		e.stopCodexDaemonIfNeeded(ctx, a)
	}
	return res, err
}

// ApplyPresets persists optional preset toggle overrides and applies/retracts presets offline.
func (e *Engine) ApplyPresets(ctx context.Context, targetID string, prefs map[string]bool, updatePrefs bool) (*config.WriteResult, error) {
	a, err := e.lookupFor(targetID)
	if err != nil {
		return nil, err
	}
	wsDir, _, _ := e.launchRunner().ResolveEffectiveWorkspaceDir()
	res, err := e.cfgflowRunner().ApplyPresets(a, wsDir, prefs, updatePrefs)
	if err == nil && res != nil && len(res.WrittenPaths) > 0 {
		e.stopCodexDaemonIfNeeded(ctx, a)
	}
	return res, err
}

func (e *Engine) RunConfigure(ctx context.Context, opts ConfigureOptions) error {
	a, err := e.resolveFor(opts.Agent)
	if err != nil {
		return err
	}
	if !opts.Restore && strings.TrimSpace(opts.WorkspaceDir) == "" {
		if wsDir, _, wErr := e.launchRunner().ResolveEffectiveWorkspaceDir(); wErr == nil {
			opts.WorkspaceDir = wsDir
		}
	}
	if err := e.cfgflowRunner().RunConfigure(ctx, a, opts); err != nil {
		return err
	}
	e.stopCodexDaemonIfNeeded(ctx, a)
	return nil
}
func (e *Engine) ActivateOfficialAuth(ctx context.Context, agentID string) (*AuthSwitchResult, error) {
	a, err := e.lookupFor(agentID)
	if err != nil {
		return nil, err
	}
	wsDir, _, _ := e.launchRunner().ResolveEffectiveWorkspaceDir()
	res, err := e.cfgflowRunner().ActivateOfficialAuthWithWorkspace(ctx, a, wsDir)
	if err == nil && res != nil && (res.CleanedConflict || res.PresetsApplied) {
		e.stopCodexDaemonIfNeeded(ctx, a)
	}
	return res, err
}
func (e *Engine) ActivateSavedAPIKey(ctx context.Context, agentID string) (*AuthSwitchResult, error) {
	a, err := e.lookupFor(agentID)
	if err != nil {
		return nil, err
	}
	wsDir, _, _ := e.launchRunner().ResolveEffectiveWorkspaceDir()
	res, err := e.cfgflowRunner().ActivateSavedAPIKeyWithWorkspace(ctx, a, wsDir)
	if err == nil {
		e.stopCodexDaemonIfNeeded(ctx, a)
	}
	return res, err
}
func (e *Engine) TestConfigDirect(ctx context.Context, req DirectConfigureOptions) (*TestConfigResult, error) {
	a, err := e.resolveFor(req.Agent)
	if err != nil {
		return nil, err
	}
	return e.netprobeRunner().TestConfigDirect(ctx, a, req)
}
func (e *Engine) AuditModelDirect(ctx context.Context, req AuditModelOptions) (*AuditReport, error) {
	a, err := e.resolveFor(req.Agent)
	if err != nil {
		return nil, err
	}
	return e.netprobeRunner().AuditModelDirect(ctx, a, req)
}
func (e *Engine) CheckOfficialNetwork(ctx context.Context) OfficialNetworkStatus {
	return e.netprobeRunner().CheckOfficialNetwork(ctx)
}
func (e *Engine) RunVerifyWithOptions(ctx context.Context, opts VerifyOptions) error {
	return e.withDefaults(func() error {
		var adapter agent.Adapter
		if resolveExplicitAgent(opts.Agent) == "" && strings.TrimSpace(opts.BaseURL) == "" {
			if configured := e.configuredAgents(); len(configured) == 1 {
				adapter = configured[0]
			}
		}
		if adapter == nil {
			var err error
			if adapter, err = e.resolveTargetAgent(opts.Agent, true); err != nil {
				return err
			}
		}
		return e.netprobeRunner().RunVerifyWithOptions(ctx, adapter, opts)
	})
}
func (e *Engine) RenderTestConfigResult(res *TestConfigResult) {
	e.netprobeRunner().RenderTestConfigResult(res)
}
func (e *Engine) BuildWorkspaceEnv(req WorkspaceLaunchRequest) []string {
	return e.launchRunner().BuildWorkspaceEnv(req)
}
func (e *Engine) LaunchWorkspace(ctx context.Context, agentID string) (dir string, err error) {
	err = e.withDefaults(func() error { dir, err = e.launchRunner().LaunchWorkspace(ctx, agentID); return err })
	return
}
func (e *Engine) LaunchTarget(ctx context.Context, targetID string) (string, error) {
	return e.LaunchClient(ctx, targetID, targetID)
}
func (e *Engine) LaunchTargetDetailed(ctx context.Context, targetID string) (res launch.LaunchResult, err error) {
	err = e.withDefaults(func() error {
		res, err = e.launchRunner().LaunchClientDetailed(ctx, targetID, targetID, false)
		return err
	})
	return
}
func (e *Engine) LaunchClient(ctx context.Context, agentID, clientID string) (res string, err error) {
	err = e.withDefaults(func() error { res, err = e.launchRunner().LaunchClient(ctx, agentID, clientID, false); return err })
	return
}
func (e *Engine) IsDesktopAppRunning(ctx context.Context, targetID string) bool {
	if err := e.ensureDefaults(); err != nil {
		return false
	}
	if !launch.HasDesktopAppHooksForTest() {
		if testing.Testing() || e.ConfigWriterFn != nil || e.LaunchAppFn != nil ||
			strings.TrimSpace(e.AgentHomeRoot) != "" || len(e.AgentHomes) > 0 {
			return false
		}
	}
	return e.launchRunner().IsDesktopAppRunning(ctx, targetID)
}

// SetWorkspaceDir persists a custom CLI workspace directory in state.json (or clears it when dir is empty)
// and returns the effective workspace directory along with whether a custom directory is active.
func (e *Engine) SetWorkspaceDir(dir string) (string, bool, error) {
	var (
		effective string
		custom    bool
	)
	err := e.withInstanceLock(func() error {
		trimmed := strings.TrimSpace(dir)
		clean := ""
		if trimmed != "" {
			abs, aErr := filepath.Abs(trimmed)
			if aErr != nil {
				return fmt.Errorf(i18n.T("无法解析目录路径：%w", "failed to resolve directory path: %w"), aErr)
			}
			clean = filepath.Clean(abs)
			info, sErr := os.Stat(clean)
			if sErr != nil || !info.IsDir() {
				return &ui.UserError{
					Title: i18n.T("所选目录不存在或不是文件夹", "Selected path does not exist or is not a folder"),
					Cause: clean,
					Fix:   []string{i18n.T("请选择一个已存在的本地文件夹。", "Choose an existing local folder.")},
				}
			}
		}
		st, stErr := e.loadOrRecoverState()
		if stErr != nil {
			return stErr
		}
		st.WorkspaceDir = clean
		if saveErr := state.Save(e.AppHome, st); saveErr != nil {
			return saveErr
		}
		var rErr error
		effective, custom, rErr = e.launchRunner().ResolveEffectiveWorkspaceDir()
		return rErr
	})
	if err != nil {
		return effective, custom, err
	}
	if strings.TrimSpace(effective) != "" {
		cfg := e.cfgflowRunner()
		seenScope := map[string]struct{}{}
		for _, a := range e.registry().List() {
			scope := authScopeForAdapter(a)
			if _, dup := seenScope[scope]; dup {
				continue
			}
			seenScope[scope] = struct{}{}
			hasConfigOnDisk := false
			for _, p := range cfg.ConfigPaths(a) {
				if strings.TrimSpace(p) == "" {
					continue
				}
				if _, sErr := os.Stat(p); sErr == nil {
					hasConfigOnDisk = true
					break
				}
			}
			if !hasConfigOnDisk {
				continue
			}
			if pRes, pErr := cfg.ApplyPresets(a, effective, nil, false); pErr == nil && pRes != nil && len(pRes.WrittenPaths) > 0 {
				e.stopCodexDaemonIfNeeded(context.Background(), a)
			}
		}
	}
	return effective, custom, nil
}
