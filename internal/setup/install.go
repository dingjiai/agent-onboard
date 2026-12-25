package setup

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

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// InstallOptions controls agent installation behavior.
type InstallOptions struct {
	Agent   string
	Version string
}

// ComponentProbe is the minimal read-only probe result injected by the coordinator.
type ComponentProbe struct {
	Installed       bool
	Managed         bool
	Version         string
	Location        string
	PackageFullName string
	BundleVersion   string
}

// Runner manages runtime & CLI/app installation, updates, self-update, and pure binary uninstallation.
// It strictly never reads or writes user config files (~/.codex, ~/.claude, ~/.claude.json) or profile vaults.
type Runner struct {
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
	TargetOS             string
	TargetArch           string
	PathStore            install.PathStore
	MachinePathStore     install.PathStore
	CmdRunner            install.CommandRunner
	GitExtractFn         func(ctx context.Context, sfxExe, stageDir string) error
	DetectOpts           *detect.Options
	ProxyOverride        *netutil.ProxyConfig
	LookupEnvFn          func(name string) string
	UserHomeDirFn        func() (string, error)
	NowFn                func() time.Time
	ExePathFn            func() (string, error)
	DeferredSelfDeleteFn func(exePath, binDir, appHome string) error
	CodexAppInstallerFn  func(ctx context.Context) (channel string, detail string, err error)
	StoreAppInstallerFn  func(ctx context.Context, componentID string) (channel string, detail string, err error)

	// Narrow coordinator hooks (avoiding sibling package imports).
	WithLock         func(fn func() error) error
	EmitProxyOnce    func(netutil.ProxyConfig)
	PreflightFn      func(ctx context.Context, agentID string, verbose bool) (*detect.Report, map[string]*agent.DetectResult, error)
	ProbeComponentFn func(ctx context.Context, componentID string) ComponentProbe
}

func (r *Runner) withLock(fn func() error) error {
	if r.WithLock != nil {
		return r.WithLock(fn)
	}
	return fn()
}

func (r *Runner) registry() *agent.Registry {
	if r.Registry != nil {
		return r.Registry
	}
	return agent.NewRegistry()
}

func (r *Runner) targetOS(rep *detect.Report) string {
	if rep != nil && strings.TrimSpace(rep.OS.GOOS) != "" {
		return strings.TrimSpace(rep.OS.GOOS)
	}
	if strings.TrimSpace(r.TargetOS) != "" {
		return strings.TrimSpace(r.TargetOS)
	}
	if r.DetectOpts != nil && r.DetectOpts.OSOverride != nil && strings.TrimSpace(r.DetectOpts.OSOverride.GOOS) != "" {
		return strings.TrimSpace(r.DetectOpts.OSOverride.GOOS)
	}
	return runtime.GOOS
}
func (r *Runner) targetArch() string {
	if strings.TrimSpace(r.TargetArch) != "" {
		return strings.TrimSpace(r.TargetArch)
	}
	if r.DetectOpts != nil && r.DetectOpts.OSOverride != nil && strings.TrimSpace(r.DetectOpts.OSOverride.GOARCH) != "" {
		return strings.TrimSpace(r.DetectOpts.OSOverride.GOARCH)
	}
	return runtime.GOARCH
}
func (r *Runner) resolveCurrentExe() string {
	fn := r.ExePathFn
	if fn == nil {
		fn = os.Executable
	}
	if p, err := fn(); err == nil {
		return strings.TrimSpace(p)
	}
	return ""
}

func (r *Runner) resolvedUserHome() string {
	fn := r.UserHomeDirFn
	if fn == nil {
		fn = os.UserHomeDir
	}
	if h, err := fn(); err == nil {
		return strings.TrimSpace(h)
	}
	return ""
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
func (r *Runner) scopedHTTPClient(timeout time.Duration, proxyCfg netutil.ProxyConfig) (*http.Client, func()) {
	client := netutil.ClientOrDefault(r.HTTPClient, timeout, proxyCfg)
	if r.HTTPClient == nil {
		return client, client.CloseIdleConnections
	}
	return client, func() {}
}
func (r *Runner) emitProxy(cfg netutil.ProxyConfig) {
	if r.EmitProxyOnce != nil {
		r.EmitProxyOnce(cfg)
	}
}

func (r *Runner) loadOrRecoverState() (*state.State, error) {
	return state.LoadOrRecover(r.AppHome, r.Version, r.registry().IDs(), func() {
		if r.UI != nil {
			r.UI.Warn(i18n.T(
				"检测到状态文件 state.json 已损坏，已备份为 state.json.corrupt 并按磁盘现状重建托管状态。",
				"state.json is corrupt; backed up to state.json.corrupt and rebuilt managed state from disk.",
			))
		}
	})
}

func (r *Runner) installDeps(a agent.Adapter, httpClient *http.Client, proxyCfg *netutil.ProxyConfig, targetOS string) agent.RuntimeDeps {
	if strings.TrimSpace(targetOS) == "" {
		targetOS = r.targetOS(nil)
	}
	lookupEnv := r.LookupEnvFn
	if lookupEnv == nil {
		lookupEnv = detect.LookupEffectiveEnv
	}
	deps := agent.RuntimeDeps{
		AppHome: r.AppHome, NpmRegistry: r.NpmRegistry, TargetOS: targetOS, TargetArch: r.targetArch(),
		HTTPClient: httpClient, ProxyConfig: proxyCfg, PathStore: r.userPathStore(),
		MachinePathStore: r.machinePathStore(), Runner: r.CmdRunner, LookupEnv: lookupEnv,
	}
	if r.UI != nil {
		deps.LogInfo = r.UI.Info
	}
	if a != nil {
		deps.ConfigHomeOverride = agent.ResolveConfigHomeOverride(r.AgentHomes, r.AgentHomeRoot, a.Meta().ID)
	}
	return deps
}

// ManagedInstallDirForAdapter computes the managed npm install directory for a CLI adapter.
func (r *Runner) ManagedInstallDirForAdapter(a agent.Adapter) string {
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

func (r *Runner) lookupAgent(id string) (agent.Adapter, error) {
	return r.registry().LookupOrUserError(id)
}

var progressNow = time.Now

func (r *Runner) progressLogger(label string) func(done, total int64) {
	return r.progressLoggerWithSlowHint(label, "")
}

func (r *Runner) progressLoggerWithSlowHint(label, slowHint string) func(done, total int64) {
	const (
		unknownStepBytes  = 5 * 1024 * 1024
		heartbeatInterval = 5 * time.Second
		slowHintAfter     = 15 * time.Second
		slowHintMaxBPS    = 50 * 1024
	)
	var startedAt, lastEmit time.Time
	var lastDone, lastMBStep int64
	lastPct := -1
	slowWarned := false

	formatRate := func(done int64, now time.Time) string {
		sec := now.Sub(startedAt).Seconds()
		if sec < 1 || done <= 0 {
			return ""
		}
		bps := float64(done) / sec
		if bps >= 1024*1024 {
			return fmt.Sprintf(" (%.1f MB/s)", bps/(1024*1024))
		}
		return fmt.Sprintf(" (%.0f KB/s)", bps/1024)
	}

	return func(done, total int64) {
		if r.UI == nil || done <= 0 {
			return
		}
		now := progressNow()
		if startedAt.IsZero() {
			startedAt, lastEmit = now, now
		}
		heartbeat := done > lastDone && now.Sub(lastEmit) >= heartbeatInterval
		if total <= 0 {
			step := done / unknownStepBytes
			if step > lastMBStep || heartbeat {
				lastMBStep, lastDone, lastEmit = step, done, now
				r.UI.Printf("  %s%s%.1f MB%s\n", label, i18n.T("：", ": "), float64(done)/(1024*1024), formatRate(done, now))
			}
		} else {
			pct := int(done * 100 / total)
			if pct/10 != lastPct/10 || (pct == 100 && lastPct != 100) || heartbeat {
				lastPct, lastDone, lastEmit = pct, done, now
				r.UI.Printf("  %s%s%d%% (%.1f / %.1f MB)%s\n", label, i18n.T("：", ": "), pct, float64(done)/(1024*1024), float64(total)/(1024*1024), formatRate(done, now))
			}
		}
		if slowHint != "" && !slowWarned && (total <= 0 || done < total) {
			if sec := now.Sub(startedAt).Seconds(); sec >= slowHintAfter.Seconds() && float64(done)/sec < slowHintMaxBPS {
				slowWarned = true
				r.UI.Warn(slowHint)
			}
		}
	}
}

func (r *Runner) warnNodeShadowing(nodeDir string, machineStore, userStore install.PathStore) {
	if shadow, shadowed := install.CheckPathShadowingForOS(r.targetOS(nil), "node", nodeDir, machineStore, userStore); shadowed {
		r.UI.Warn(i18n.Tf(
			"检测到系统 PATH 中存在优先级更高的旧版 node（%s），若新终端中版本未切换，可调整系统环境变量顺序。",
			"An older node binary (%s) has higher precedence in system PATH; adjust PATH order if new terminals still pick it up.",
			shadow,
		))
	}
}

func (r *Runner) warnBinaryShadowing(binaryName, binDir string, machineStore, userStore install.PathStore) {
	if binaryName == "" || binDir == "" {
		return
	}
	if shadow, shadowed := install.CheckPathShadowingForOS(r.targetOS(nil), binaryName, binDir, machineStore, userStore); shadowed {
		r.UI.Warn(i18n.Tf(
			"检测到 PATH 中存在优先级更高的同名 %s（%s），新开终端若未命中刚安装的版本，请检查系统 PATH 顺序。",
			"Another %s binary (%s) has higher precedence in PATH; check PATH order if new terminals launch the older one.",
			binaryName, shadow,
		))
	}
}

// RunInstallWithOptions detects missing components and installs required runtimes and the selected target.
func (r *Runner) RunInstallWithOptions(ctx context.Context, adapter agent.Adapter) (*detect.Report, error) {
	return r.RunInstallWithVersion(ctx, adapter, "")
}

// RunInstallWithVersion behaves like RunInstallWithOptions while optionally installing a
// specific historical version for supported npm CLIs (codex-cli, claude-cli).
func (r *Runner) RunInstallWithVersion(ctx context.Context, adapter agent.Adapter, version string) (*detect.Report, error) {
	cleanVer := strings.TrimSpace(version)
	if cleanVer != "" {
		var err error
		if cleanVer, err = validateVersionTarget(adapter.Meta().ID, cleanVer); err != nil {
			return nil, err
		}
	}
	var rep *detect.Report
	err := r.withLock(func() error {
		if adapter.Meta().Kind == catalog.TargetKindApp {
			if spec, ok := catalog.GetComponent(adapter.Meta().ID); ok && spec.EffectiveDriver(r.targetOS(nil)) == catalog.DriverMacApp {
				_, err := r.installMacAppComponent(ctx, adapter.Meta().ID)
				return err
			}
			_, err := r.installStoreAppComponent(ctx, adapter.Meta().ID)
			return err
		}
		if spec, ok := catalog.GetComponent(adapter.Meta().ID); ok && spec.Driver == catalog.DriverAntigravity {
			_, err := r.installAntigravityCLILocked(ctx)
			return err
		}
		if r.PreflightFn == nil {
			return errors.New("preflight callback not configured")
		}
		var dets map[string]*agent.DetectResult
		var err error
		rep, dets, err = r.PreflightFn(ctx, adapter.Meta().ID, true)
		if err != nil {
			return err
		}
		rep, _, _, _, err = r.installNpmTargetLocked(ctx, adapter, rep, dets[adapter.Meta().ID], npmInstallPolicy{
			manageNodeDep:       true,
			bestEffortCLIUpdate: cleanVer == "",
			targetVersion:       cleanVer,
		})
		return err
	})
	return rep, err
}

type managedNodeReq struct {
	client         *http.Client
	proxyCfg       netutil.ProxyConfig
	targetOS       string
	targetArch     string
	minVersion     string
	requiredEngine string
}

func (r *Runner) probeNodeForInstall(ctx context.Context, before *detect.Report) (ComponentProbe, error) {
	if r.ProbeComponentFn == nil {
		return ComponentProbe{}, &ui.UserError{Title: i18n.T("无法确认 Node.js 的安装位置", "Cannot verify the Node.js installation location")}
	}
	node := r.ProbeComponentFn(ctx, catalog.ComponentNode)
	if before != nil && (before.NodeFound != node.Installed ||
		(before.NodeFound && !fsutil.SamePath(before.NodePath, node.Location))) {
		return ComponentProbe{}, &ui.UserError{
			Title: i18n.T("两次检测到的 Node.js 不一致", "Node.js detection results differ"),
			Cause: i18n.T("请确认正在使用的 Node.js，刷新后重试。", "Check which Node.js installation is active, refresh and retry."),
		}
	}
	return node, nil
}

func (r *Runner) ensureManagedNodeLocked(ctx context.Context, st *state.State, node ComponentProbe, req managedNodeReq) error {
	expected := install.NodeBinaryPath(install.RuntimeDir(r.AppHome, catalog.ComponentNode), req.targetOS)
	if node.Installed && (!node.Managed || !fsutil.SamePath(expected, node.Location)) {
		reqLabel := ""
		if req.minVersion != "" && !catalog.MeetsMinVersion(node.Version, req.minVersion) {
			reqLabel = ">=" + req.minVersion
		}
		if req.requiredEngine != "" {
			if matched, ok := install.MatchesNodeEngine(req.requiredEngine, node.Version); ok && !matched {
				if reqLabel == "" || (req.minVersion != "" && catalog.IsUpdateAvailable(req.minVersion, strings.TrimLeft(req.requiredEngine, ">=^~vV "))) {
					reqLabel = req.requiredEngine
				}
			}
		}
		locNote := ""
		if loc := strings.TrimSpace(node.Location); loc != "" {
			locNote = i18n.Tf("（位置：%s）", " (location: %s)", loc)
		}
		cause := i18n.Tf("当前生效的是外部安装的 Node.js%s，请通过原安装方式更新。", "Active Node.js is an external installation%s; update it using its original installation method.", locNote)
		if reqLabel != "" {
			cause = i18n.Tf("当前生效的是外部安装的 Node.js%s，请通过原安装方式更新至满足 %s 后重试。", "Active Node.js is an external installation%s; update it to satisfy %s using its original installation method, then retry.", locNote, reqLabel)
		}
		return &ui.UserError{
			Title: i18n.T("无法原地更新这份 Node.js", "Cannot update this Node.js installation in place"),
			Cause: cause,
			Fix: []string{
				i18n.T("前往 https://nodejs.org 下载安装新版 LTS，或通过原包管理器（如 winget / nvm / fnm / brew）升级该 Node.js。", "Download a newer LTS from https://nodejs.org, or upgrade it via its original manager (such as winget / nvm / fnm / brew)."),
				i18n.T("升级或卸载该旧版 Node.js 后，重新运行安装命令即可。", "After upgrading or removing the old Node.js, re-run the install command."),
			},
		}
	}
	if node.Installed {
		r.UI.Info(i18n.T("正在更新托管的 Node.js…", "Updating managed Node.js..."))
	} else {
		r.UI.Info(i18n.T("正在下载并安装便携版 Node.js LTS…", "Downloading and installing portable Node.js LTS..."))
	}
	nodeInst := &install.NodeInstaller{
		AppHome: r.AppHome, State: st, MirrorBaseURL: r.NodeMirrorBase, HTTPClient: req.client,
		ProxyConfig: &req.proxyCfg, PathStore: r.userPathStore(), Runner: r.CmdRunner,
		TargetOS: req.targetOS, TargetArch: req.targetArch, RequiredEngine: req.requiredEngine,
		Progress: r.progressLogger(i18n.T("Node.js 下载进度", "Node.js download progress")),
	}
	return nodeInst.Install(ctx)
}

type npmInstallPolicy struct {
	manageNodeDep       bool
	upgradeManagedNode  bool
	bestEffortCLIUpdate bool
	takeover            *ComponentProbe
	targetVersion       string
}

func (r *Runner) installNpmTargetLocked(
	ctx context.Context,
	adapter agent.Adapter,
	rep *detect.Report,
	det *agent.DetectResult,
	policy npmInstallPolicy,
) (*detect.Report, *agent.DetectResult, string, bool, error) {
	meta := adapter.Meta()
	managedAgentDir := r.ManagedInstallDirForAdapter(adapter)
	isExternalInstalled := det != nil && det.Installed && !det.NeedsInstall &&
		strings.TrimSpace(meta.NpmPackage) != "" &&
		(managedAgentDir == "" || !fsutil.IsSameOrDescendant(managedAgentDir, det.Location))
	// Preflight runs under the install lock, after the menu or GUI confirmation.
	if expected := policy.takeover; expected != nil && (!isExternalInstalled || det.Managed ||
		expected.Location == "" || !fsutil.SamePath(det.Location, expected.Location) || catalog.NormalizeVersion(det.Version) != catalog.NormalizeVersion(expected.Version)) {
		return rep, det, "", false, &ui.UserError{
			Title: i18n.T("组件状态已变化", "Component status changed"),
			Cause: i18n.T("请刷新后重新选择要切换的副本。", "Refresh and select the installation to switch again."),
		}
	}
	st, err := r.loadOrRecoverState()
	if err != nil {
		return rep, det, "", false, err
	}
	st.MarkStep("doctor")
	st.MarkTargetStep(meta.ID, "doctor")

	userStore := r.userPathStore()
	machineStore := r.machinePathStore()
	proxyCfg := r.resolveProxy(ctx)
	if r.ProxyOverride == nil && rep != nil && rep.Proxy.Mode != "" {
		proxyCfg = rep.Proxy
	}
	r.emitProxy(proxyCfg)
	dlClient, closeClient := r.scopedHTTPClient(0, proxyCfg)
	defer closeClient()
	targetOS := r.targetOS(rep)

	if det == nil {
		det = &agent.DetectResult{TargetID: meta.ID, NeedsInstall: true}
	}

	minNodeVer := agent.RequiredNodeMinVersion(meta.ID)
	managedNodeDir := install.RuntimeDir(r.AppHome, catalog.ComponentNode)
	usingManagedNode := false

	var (
		fetchedNpmMeta   *install.NpmLatestMeta
		externalUpToDate bool
		managedVersion   string
		exactVersion     = strings.TrimSpace(policy.targetVersion)
	)
	if exactVersion != "" {
		if isExternalInstalled {
			if policy.takeover == nil {
				return rep, det, "", false, externalNpmInstallErr(meta, det.Location)
			}
			det.NeedsInstall, managedVersion = true, exactVersion
		} else if det.Installed && !det.NeedsInstall && catalog.NormalizeVersion(det.Version) == exactVersion {
			deps := r.installDeps(adapter, dlClient, proxyCfg.Ptr(), targetOS)
			deps.UsingManagedNode = rep.NodeFound && fsutil.SamePath(install.NodeBinaryPath(managedNodeDir, targetOS), rep.NodePath)
			if err := adapter.Install(ctx, deps, det, st); err != nil {
				return rep, det, "", false, err
			}
			detail := i18n.Tf("当前已是目标版本（%s）", "Already on version (%s)", exactVersion)
			r.UI.OK(meta.DisplayName + ": " + detail)
			return rep, det, detail, true, nil
		} else {
			det.NeedsInstall = true
		}
	} else if isExternalInstalled {
		if npmMeta, mErr := install.FetchLatestNpmMeta(ctx, dlClient, r.resolvedNpmRegistries(ctx, dlClient, proxyCfg), meta.NpmPackage); mErr == nil {
			metaCopy := npmMeta
			fetchedNpmMeta = &metaCopy
			remoteVer := catalog.NormalizeVersion(npmMeta.Version)
			if remoteVer != "" && catalog.IsUpdateAvailable(det.Version, remoteVer) {
				if policy.takeover == nil {
					return rep, det, "", false, externalNpmInstallErr(meta, det.Location)
				}
				det.NeedsInstall, managedVersion = true, remoteVer
			} else if remoteVer != "" {
				externalUpToDate = true
			}
		} else if policy.takeover != nil {
			return rep, det, "", false, mErr
		}
	}

	if minNodeVer != "" {
		var requiredEngine string
		needNpmInstall := meta.NpmPackage != "" && (!det.Installed || det.NeedsInstall)
		if fetchedNpmMeta != nil {
			requiredEngine = strings.TrimSpace(fetchedNpmMeta.NodeEngine)
		} else if needNpmInstall && exactVersion == "" {
			if npmMeta, mErr := install.FetchLatestNpmMeta(ctx, dlClient, r.resolvedNpmRegistries(ctx, dlClient, proxyCfg), meta.NpmPackage); mErr == nil {
				metaCopy := npmMeta
				fetchedNpmMeta = &metaCopy
				requiredEngine = strings.TrimSpace(npmMeta.NodeEngine)
			}
		}

		needNodeInstall := !rep.NodeFound
		belowMin := rep.NodeFound && !catalog.MeetsMinVersion(rep.NodeVersion, minNodeVer)
		needNodeUpgrade := belowMin
		if rep.NodeFound && requiredEngine != "" {
			if matched, parseOK := install.MatchesNodeEngine(requiredEngine, rep.NodeVersion); parseOK && !matched {
				needNodeUpgrade = true
			}
		}

		if !policy.manageNodeDep {
			if needNodeInstall || belowMin {
				curDesc := i18n.T("未安装", "not installed")
				if rep.NodeFound && strings.TrimSpace(rep.NodeVersion) != "" {
					curDesc = catalog.NormalizeVersion(rep.NodeVersion)
				}
				return rep, det, "", false, &ui.UserError{
					Title: i18n.T("缺少满足要求的 Node.js 运行环境", "Compatible Node.js runtime required"),
					Cause: i18n.Tf("单独安装或更新 %s 需要 Node.js >= %s（当前：%s）。", "Installing or updating %s individually requires Node.js >= %s (current: %s).", meta.DisplayName, minNodeVer, curDesc),
					Fix:   []string{i18n.T("请先安装或升级 Node.js，然后重试。", "Install or update Node.js first, then retry.")},
				}
			}
			if needNodeUpgrade {
				return rep, det, "", false, nodeVersionMismatchErr(meta.DisplayName, "", requiredEngine, rep.NodeVersion)
			}
		}

		lowOS := strings.ToLower(strings.TrimSpace(targetOS))
		canManageNodeOS := lowOS == "windows" || lowOS == "darwin" || lowOS == "linux"
		managedNode := rep.NodeFound && fsutil.SamePath(install.NodeBinaryPath(managedNodeDir, targetOS), rep.NodePath)
		if policy.upgradeManagedNode && managedNode && !needNodeUpgrade && canManageNodeOS {
			if nodeSpec, ok := catalog.GetComponent(catalog.ComponentNode); ok {
				nodeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				targetNodeVer, checkErr := install.FetchLatestNodeLTSVersion(nodeCtx, dlClient, r.NodeMirrorBase, nodeSpec.Mirrors, targetOS, r.targetArch())
				cancel()
				if checkErr != nil || targetNodeVer == "" {
					r.UI.Warn(i18n.T("未能检查 Node.js 更新，继续使用当前版本。", "Could not check for Node.js updates. Keeping the current version."))
				} else {
					needNodeUpgrade = catalog.IsUpdateAvailable(rep.NodeVersion, targetNodeVer)
				}
			}
		}

		if policy.manageNodeDep && (needNodeInstall || needNodeUpgrade) {
			node, err := r.probeNodeForInstall(ctx, rep)
			if err != nil {
				return rep, det, "", false, err
			}
			if err := r.ensureManagedNodeLocked(ctx, st, node, managedNodeReq{
				client: dlClient, proxyCfg: proxyCfg, targetOS: targetOS, targetArch: r.targetArch(),
				minVersion: minNodeVer, requiredEngine: requiredEngine,
			}); err != nil {
				return rep, det, "", false, err
			}
			usingManagedNode = true
			nodeRT := st.EnsureRuntime(catalog.ComponentNode)
			nodeDir := nodeRT.InstallDir
			if nodeDir == "" {
				nodeDir = managedNodeDir
			}
			nodeBinDir := install.NodeBinDir(nodeDir, targetOS)
			if needNodeUpgrade {
				r.UI.OK(i18n.T("托管便携版 Node.js 已升级并校验通过：", "Managed portable Node.js upgraded and verified: ") + nodeRT.Version)
			} else {
				r.UI.OK(i18n.T("便携版 Node.js 安装并校验通过：", "Portable Node.js installed and verified: ") + nodeRT.Version)
			}
			r.warnNodeShadowing(nodeBinDir, machineStore, userStore)
			rep.NodeFound, rep.NodeVersion, rep.NodeMajor = true, nodeRT.Version, detect.ParseNodeMajor(nodeRT.Version)
			rep.NodePath = install.NodeBinaryPath(nodeDir, targetOS)
		} else {
			usingManagedNode = managedNode
			if managedNode && policy.manageNodeDep {
				if err := install.FinalizeManagedNode(r.AppHome, managedNodeDir, targetOS, rep.NodeVersion, st, userStore); err != nil {
					return rep, det, "", false, err
				}
				r.warnNodeShadowing(install.NodeBinDir(managedNodeDir, targetOS), machineStore, userStore)
			}
			r.UI.OK(i18n.T("复用本机已有的 Node.js：", "Reusing existing Node.js: ") + rep.NodeVersion)
		}
	}

	if managedVersion != "" {
		r.UI.Info(i18n.Tf("将保留原有 %s（%s），另装托管版（%s）并优先使用。", "Keeping the existing %s (%s) and installing a separate managed version (%s) with higher priority.", meta.DisplayName, catalog.NormalizeVersion(det.Version), managedVersion))
	}

	if externalUpToDate {
		ver := catalog.NormalizeVersion(det.Version)
		detail := i18n.T("已是最新版本", "Already up to date")
		if ver != "" {
			detail = i18n.Tf("已是最新版本（%s）", "Already up to date (%s)", ver)
		}
		r.UI.OK(meta.DisplayName + ": " + detail)
		return rep, det, detail, true, nil
	}

	var skippedDetail string
	alreadyLoggedUpToDate := false
	if det.Installed && !det.NeedsInstall && strings.TrimSpace(meta.NpmPackage) != "" {
		if managedAgentDir != "" && fsutil.IsSameOrDescendant(managedAgentDir, det.Location) {
			item := r.updateManagedNpmCLI(ctx, adapter, dlClient, proxyCfg, st, rep, policy.manageNodeDep)
			if item.Error != nil && (!policy.bestEffortCLIUpdate || item.Available) {
				return rep, det, "", false, item.Error
			}
			if item.Error == nil && item.Updated {
				det.Version = item.RemoteVersion
				return rep, det, i18n.T("已增量更新至 ", "Updated to ") + item.RemoteVersion, false, nil
			}
			if !item.Available {
				alreadyLoggedUpToDate = item.Error == nil
				if !policy.bestEffortCLIUpdate {
					ver := catalog.NormalizeVersion(item.CurrentVersion)
					if ver == "" {
						ver = catalog.NormalizeVersion(det.Version)
					}
					skippedDetail = i18n.T("已是最新版本", "Already up to date")
					if ver != "" {
						skippedDetail = i18n.Tf("已是最新版本（%s）", "Already up to date (%s)", ver)
					}
				}
			}
		}
	}

	deps := r.installDeps(adapter, dlClient, proxyCfg.Ptr(), targetOS)
	deps.UsingManagedNode = usingManagedNode
	deps.TargetVersion = exactVersion

	needInstall := !det.Installed || det.NeedsInstall
	if needInstall {
		if exactVersion != "" {
			r.UI.Info(i18n.Tf("正在安装 %s %s...", "Installing %s %s...", meta.DisplayName, exactVersion))
		} else {
			srcLabel := strings.TrimSpace(meta.InstallSourceLabel)
			if srcLabel == "" {
				srcLabel = i18n.T("npm 软件源", "npm registry")
			}
			r.UI.Info(i18n.Tf("正在通过 %s 安装 %s...", "Installing %s via %s...",
				i18n.T(srcLabel, meta.DisplayName), i18n.T(meta.DisplayName, srcLabel)))
		}
	}

	if err := adapter.Install(ctx, deps, det, st); err != nil {
		return rep, det, "", false, err
	}

	if needInstall {
		tg := st.EnsureTarget(meta.ID)
		if tg.AuthScope == "" {
			tg.AuthScope = agent.AuthScope(adapter)
		}
		if tg.ConfigHome == "" {
			if cfgHome, hErr := adapter.ConfigHome(deps); hErr == nil && cfgHome != "" {
				tg.ConfigHome = cfgHome
			}
		}
		r.UI.OK(meta.DisplayName + i18n.T(" 安装并自检通过", " installed and verified"))

		expectedBinDir := tg.InstallDir
		if expectedBinDir == "" {
			expectedBinDir = managedAgentDir
		}
		if targetOS != "windows" && expectedBinDir != "" {
			expectedBinDir = filepath.Join(expectedBinDir, "bin")
		}
		r.warnBinaryShadowing(meta.BinaryName, expectedBinDir, machineStore, userStore)
		det.Installed, det.NeedsInstall = true, false
		if ver := managedVersion; ver != "" || exactVersion != "" {
			if ver == "" {
				ver = exactVersion
			}
			det.Managed = true
			det.Version = ver
			if expectedBinDir != "" && meta.BinaryName != "" {
				det.Location = filepath.Join(expectedBinDir, meta.BinaryName)
			}
		}
		if rep != nil {
			if rep.Agents == nil {
				rep.Agents = map[string]detect.AgentReport{}
			}
			ar := rep.Agents[meta.ID]
			ar.AgentID, ar.Installed = meta.ID, true
			rep.Agents[meta.ID] = ar
		}
	} else {
		if managedAgentDir != "" && fsutil.IsSameOrDescendant(managedAgentDir, det.Location) {
			binDir := managedAgentDir
			if targetOS != "windows" {
				binDir = filepath.Join(managedAgentDir, "bin")
			}
			r.warnBinaryShadowing(meta.BinaryName, binDir, machineStore, userStore)
		}
		if !alreadyLoggedUpToDate {
			r.UI.OK(i18n.Tf("本机已安装 %s：%s", "%s is already installed: %s", meta.DisplayName, det.Version))
		}
	}

	if det.InstallNotice != nil && strings.TrimSpace(det.InstallNotice.Detail) != "" {
		switch det.InstallNotice.Status {
		case detect.StatusPass:
			r.UI.OK(det.InstallNotice.Detail)
		case detect.StatusFail:
			r.UI.Fail(det.InstallNotice.Detail)
		default:
			r.UI.Warn(det.InstallNotice.Detail)
		}
	}

	st.MarkStep("install")
	st.MarkTargetStep(meta.ID, "install")
	if strings.TrimSpace(r.AppHome) != "" {
		if err := state.Save(r.AppHome, st); err != nil {
			if needInstall || skippedDetail != "" {
				return rep, det, "", false, install.StateSaveAfterInstallErr(meta.DisplayName, err)
			}
			return rep, det, "", false, err
		}
	}
	if skippedDetail != "" {
		return rep, det, skippedDetail, true, nil
	}

	detail := i18n.T("安装并自检通过", "Installed and verified")
	if managedVersion != "" {
		detail = i18n.T("已通过托管安装更新至 ", "Updated via managed install to ") + managedVersion
	} else if exactVersion != "" {
		detail = i18n.Tf("已安装 %s", "Installed %s", exactVersion)
	} else if strings.TrimSpace(det.Version) != "" {
		detail = i18n.Tf("就绪（%s）", "Ready (%s)", catalog.NormalizeVersion(det.Version))
	}
	return rep, det, detail, false, nil
}

func validateVersionTarget(componentID, rawVersion string) (string, error) {
	spec, ok := catalog.GetComponent(componentID)
	if !ok || !spec.SupportsVersionHistory() {
		return "", &ui.UserError{
			Title: i18n.T("该组件暂不支持安装指定历史版本", "Installing a specific version is not supported for this component"),
			Cause: i18n.T("当前仅支持为 Codex CLI 与 Claude Code CLI 安装指定历史版本。", "Installing a specific version is currently supported for Codex CLI and Claude Code CLI only."),
		}
	}
	cleanVer, err := install.ValidateNpmVersion(rawVersion)
	if err != nil {
		return "", &ui.UserError{
			Title: i18n.T("指定的版本号无效", "Invalid version specified"),
			Cause: err.Error(),
		}
	}
	return cleanVer, nil
}

func externalNpmInstallErr(meta agent.Meta, location string) *ui.UserError {
	locNote := ""
	if loc := strings.TrimSpace(location); loc != "" {
		locNote = i18n.Tf("（位置：%s）", " (location: %s)", loc)
	}
	return &ui.UserError{
		Title: i18n.Tf("检测到外部安装的 %s", "Detected an external installation of %s", meta.DisplayName),
		Cause: i18n.Tf("当前生效的是外部安装的副本%s，普通安装不会自动覆盖或切换默认入口。", "The active copy is an external installation%s; standard install will not overwrite or switch your default command automatically.", locNote),
		Fix: []string{
			i18n.T("若希望继续使用当前外部副本，请通过原安装方式（如全局 npm）更新。", "To keep using this external copy, update it through its original installation method (such as global npm)."),
			i18n.Tf("若希望由 agent-onboard 接管，请在图形界面组件详情或运行 agent-onboard --cli 进入 %s 菜单后选择「[1]」切换为托管版。", "To switch to a managed copy, open component details in the GUI or run `agent-onboard --cli`, select %s, and choose [1] to switch to a managed copy.", meta.DisplayName),
		},
	}
}

func nodeVersionMismatchErr(displayName, remoteVer, requiredEngine, currentNodeVer string) *ui.UserError {
	nameVer := displayName
	if strings.TrimSpace(remoteVer) != "" {
		nameVer += " " + strings.TrimSpace(remoteVer)
	}
	return &ui.UserError{
		Title: i18n.Tf("当前 Node.js 版本不满足 %s 要求", "Current Node.js version does not satisfy %s requirements", displayName),
		Cause: i18n.Tf("%s 需要 Node.js %s，但当前本机版本为 %s。", "%s requires Node.js %s, but local version is %s.", nameVer, requiredEngine, catalog.NormalizeVersion(currentNodeVer)),
		Fix:   []string{i18n.T("请先将 Node.js 更新到满足要求的版本，然后重试。", "Update Node.js to a compatible version, then retry.")},
	}
}
