package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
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

// DefaultUpdateBases lists the ordered manifest mirror bases used by self-update.
var DefaultUpdateBases = selfupdate.DefaultUpdateBases

// Re-exported constants and type aliases from the 5 orthogonal subpackages
// (zero struct duplication, 100% API compatibility for CLI, GUI, and tests).
const (
	EnvStateMissing            = inspect.EnvStateMissing
	EnvStateOutdated           = inspect.EnvStateOutdated
	EnvStateLatest             = inspect.EnvStateLatest
	EnvCategoryClient          = inspect.EnvCategoryClient
	EnvCategoryDependency      = inspect.EnvCategoryDependency
	EnvTierRequired            = inspect.EnvTierRequired
	EnvTierRecommended         = inspect.EnvTierRecommended
	DefaultWorkspaceFolderName = launch.DefaultWorkspaceFolderName
)

type (
	BundlePathHooks         = inspect.BundlePathHooks
	DoctorOptions           = inspect.DoctorOptions
	InspectOptions          = inspect.InspectOptions
	ComponentProbeResult    = inspect.ComponentProbeResult
	ComponentStatus         = inspect.ComponentStatus
	ComponentDepStatus      = inspect.ComponentDepStatus
	RegistryConflictItem    = inspect.RegistryConflictItem
	TargetStatus            = inspect.TargetStatus
	SummaryItem             = inspect.SummaryItem
	InstalledEnvItem        = inspect.InstalledEnvItem
	DeviceSummary           = inspect.DeviceSummary
	ComponentUpdateInfo     = inspect.ComponentUpdateInfo
	InstallComponentInfo    = inspect.InstallComponentInfo
	InstallOptions          = setup.InstallOptions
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

	e.lockMu.Lock()
	shouldCleanOld := !e.cleanedOld
	e.cleanedOld = true
	e.lockMu.Unlock()
	if shouldCleanOld {
		install.CleanupStaleOldBinaries(e.AppHome, e.resolveCurrentExe())
	}

	err = fn(func() { unlinkOnRelease = true })
	if err != nil {
		unlinkOnRelease = false
	}
	return err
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

func (e *Engine) configuredAgents() []agent.Adapter {
	var out []agent.Adapter
	seenScope := map[string]struct{}{}
	cfg := e.cfgflowRunner()
	for _, a := range e.registry().List() {
		scope := authScopeForAdapter(a)
		if _, dup := seenScope[scope]; dup {
			continue
		}
		if cfg.IsConfigured(a) {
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
		UI: e.UI, Registry: e.registry(), AppHome: e.AppHome, TargetOS: e.resolvedTargetOS(), TargetArch: e.resolvedTargetArch(),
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
func (e *Engine) InspectDevice(ctx context.Context) (*DeviceSummary, error) {
	return e.InspectDeviceWithOptions(ctx, InspectOptions{})
}
func (e *Engine) InspectDeviceWithOptions(ctx context.Context, opts InspectOptions) (res *DeviceSummary, err error) {
	err = e.withDefaults(func() error { res, err = e.inspectRunner().InspectDeviceWithOptions(ctx, opts); return err })
	return
}
func (e *Engine) CheckComponentUpdatesOnly(ctx context.Context) map[string]ComponentUpdateInfo {
	if err := e.ensureDefaults(); err != nil {
		return map[string]ComponentUpdateInfo{}
	}
	return e.inspectRunner().CheckComponentUpdatesOnly(ctx)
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
	err = e.withDefaults(func() error { res, err = e.setupRunner().RunInstallTarget(ctx, targetID); return err })
	return
}
func (e *Engine) RunInstallSingleComponent(ctx context.Context, id string) (res *InstallComponentsResult, err error) {
	err = e.withDefaults(func() error { res, err = e.setupRunner().RunInstallSingleComponent(ctx, id); return err })
	return
}
func (e *Engine) RunInstallComponents(ctx context.Context, ids []string) (res *InstallComponentsResult, err error) {
	err = e.withDefaults(func() error { res, err = e.setupRunner().RunInstallComponents(ctx, ids); return err })
	return
}
func (e *Engine) CanBackgroundSelfUpdate() bool { return e.setupRunner().CanBackgroundSelfUpdate() }
func (e *Engine) StageSelfUpdate(ctx context.Context, opts UpdateOptions) (res *selfupdate.StagedUpdate, err error) {
	err = e.withDefaults(func() error { res, err = e.setupRunner().StageSelfUpdate(ctx, opts); return err })
	return
}
func (e *Engine) CommitSelfUpdate(staged *selfupdate.StagedUpdate) (res *selfupdate.ApplyResult, err error) {
	err = e.withDefaults(func() error { res, err = e.setupRunner().CommitSelfUpdate(staged); return err })
	return
}
func (e *Engine) RunUpdate(ctx context.Context, opts UpdateOptions) error {
	return e.withDefaults(func() error { return e.setupRunner().RunUpdate(ctx, opts) })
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
		CatalogModels: req.CatalogModels,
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

// ApplyPresetsBeforeLaunch applies enabled presets (including workspace trust) via cfgflow
// before invoking the pure launcher. When stopDaemon is true and files were written, it stops
// any lingering Codex daemon. Skips when running unisolated launcher-only unit tests.
func (e *Engine) ApplyPresetsBeforeLaunch(ctx context.Context, targetID string, stopDaemon bool) (agent.Adapter, bool) {
	if strings.TrimSpace(e.AppHome) == "" {
		return nil, false
	}
	resolved := catalog.ResolveAlias(strings.TrimSpace(targetID))
	if resolved == "" {
		return nil, false
	}
	a, err := e.lookupAgent(resolved)
	if err != nil || a == nil {
		return nil, false
	}
	isolated := strings.TrimSpace(agent.ResolveConfigHomeOverride(e.AgentHomes, e.AgentHomeRoot, a.Meta().ID)) != "" || e.ConfigWriterFn != nil
	if !isolated && (e.LaunchWorkspaceFn != nil || e.LaunchAppFn != nil) {
		return a, false
	}
	if det := e.launchRunner().DetectAgentForWorkspace(ctx, a); det == nil || !det.Installed {
		return a, false
	}
	wsDir, _, _ := e.launchRunner().ResolveEffectiveWorkspaceDir()
	res, pErr := e.cfgflowRunner().ApplyPresets(a, wsDir, nil, false)
	wrote := pErr == nil && res != nil && len(res.WrittenPaths) > 0
	if wrote && stopDaemon {
		e.stopCodexDaemonIfNeeded(ctx, a)
	}
	return a, wrote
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
	res, err := e.cfgflowRunner().ActivateOfficialAuth(ctx, a)
	if err == nil && res != nil && res.CleanedConflict {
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

// LaunchTargetWithMode reconciles the target's active on-disk credential mode ("oauth" or
// "api_key") before launching the client. Empty launchMode preserves pure launcher semantics.
func (e *Engine) LaunchTargetWithMode(ctx context.Context, targetID, launchMode string) (string, bool, error) {
	mode := strings.ToLower(strings.TrimSpace(launchMode))
	if mode == "" {
		target, err := e.LaunchTarget(ctx, targetID)
		return target, false, err
	}
	a, err := e.lookupFor(targetID)
	if err != nil {
		return "", false, err
	}
	meta := a.Meta()
	cfg := e.cfgflowRunner()
	switched := false

	switch mode {
	case "oauth":
		st, ok := cfg.InspectAuth(a)
		if !ok || !st.OAuthPresent {
			return "", false, &ui.UserError{
				Title: i18n.Tf("未检测到本地 %s 官方账号凭证", "No local %s official OAuth session found", meta.DisplayName),
				Cause: i18n.T("当前机器尚未完成官方账号登录，无法以官方模式启动。", "Official OAuth credentials are not present on disk yet."),
				Fix:   []string{i18n.T("请先点击上方「官方账号登录」完成授权后再启动。", "Complete Official Account Login above before launching.")},
			}
		}
		if st.State != config.CredOfficialOAuth {
			swRes, swErr := e.ActivateOfficialAuth(ctx, targetID)
			if swErr != nil {
				return "", false, swErr
			}
			if swRes != nil {
				switched = swRes.CleanedConflict
				st = swRes.AuthStatus
			}
		}
		if st.State == config.CredConflict {
			reason := strings.TrimSpace(st.ConflictReason)
			if reason == "" {
				reason = i18n.T("检测到系统/进程环境变量与官方 OAuth 冲突，请先清理冲突环境变量后再启动。", "Conflicting OS/process environment variables prevent clean official OAuth launch; remove them first.")
			}
			return "", switched, &ui.UserError{
				Title: i18n.Tf("%s 存在凭证冲突，已中止启动", "%s has conflicting credentials; launch aborted", meta.DisplayName),
				Cause: reason,
				Fix:   []string{i18n.T("请先清理上述冲突环境变量并重启终端后重试。", "Remove the conflicting environment variable(s) and reopen your terminal, then try again.")},
			}
		}
	case "api_key":
		st, _ := cfg.InspectAuth(a)
		if st.State != config.CredAPIKey {
			swRes, swErr := e.ActivateSavedAPIKey(ctx, targetID)
			if swErr != nil {
				return "", false, swErr
			}
			switched = true
			if swRes != nil {
				st = swRes.AuthStatus
			}
		}
		if st.State == config.CredConflict {
			reason := strings.TrimSpace(st.ConflictReason)
			if reason == "" {
				reason = i18n.T("检测到凭证冲突，无法以 API Key 模式启动，请先清理冲突配置。", "Conflicting credentials prevent API Key mode launch; resolve the conflict first.")
			}
			return "", switched, &ui.UserError{
				Title: i18n.Tf("%s 存在凭证冲突，已中止启动", "%s has conflicting credentials; launch aborted", meta.DisplayName),
				Cause: reason,
				Fix:   []string{i18n.T("请清理冲突的 OAuth 环境变量或配置后重试。", "Remove the conflicting OAuth env vars or config and try again.")},
			}
		}
	default:
		return "", false, fmt.Errorf("unsupported launch_mode: %q", launchMode)
	}

	_, _ = e.ApplyPresetsBeforeLaunch(ctx, targetID, !switched)
	target, err := e.LaunchTarget(ctx, targetID)
	return target, switched, err
}
func (e *Engine) LaunchClient(ctx context.Context, agentID, clientID string) (res string, err error) {
	err = e.withDefaults(func() error { res, err = e.launchRunner().LaunchClient(ctx, agentID, clientID, false); return err })
	return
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
	return effective, custom, err
}

// ReadSavedAPIKey retrieves the locally saved API key for targetID (live config or 0600 profile vault)
// strictly offline for on-demand GUI reveal without emitting any logs.
func (e *Engine) ReadSavedAPIKey(targetID string) (string, bool, error) {
	a, err := e.lookupFor(targetID)
	if err != nil {
		return "", false, err
	}
	key, ok := e.cfgflowRunner().ReadSavedAPIKey(a)
	return key, ok, nil
}
