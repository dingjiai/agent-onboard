package engine

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func targetRequiredNodeMinVersion(targetID string) string {
	recipe, ok := catalog.GetTargetRecipe(targetID)
	if !ok {
		return ""
	}
	for _, dep := range recipe.RequiredDeps {
		if dep.ComponentID == catalog.ComponentNode {
			return strings.TrimSpace(dep.MinVersion)
		}
	}
	return ""
}

// RunOnboarding executes the novice onboarding wizard with fail-fast upfront key/protocol
// validation BEFORE any lengthy runtime/CLI downloads, followed by one-key workspace launch.
func (e *Engine) RunOnboarding(ctx context.Context, opts ConfigureOptions) error {
	return e.withInstanceLock(func() error {
		var (
			adapter      agent.Adapter
			usedSelector bool
			err          error
		)
		if explicit := resolveExplicitAgent(opts.Agent); explicit != "" {
			adapter, err = e.lookupAgent(explicit)
			if err != nil {
				return err
			}
		} else if e.registry().Len() == 1 {
			adapter = e.registry().Default()
		} else if !e.UI.IsTTY() || opts.Yes {
			adapter = e.registry().Default()
			if adapter == nil {
				return fmt.Errorf("%s", i18n.T("未注册任何 AI 助手适配器", "no AI assistant adapters registered"))
			}
			e.UI.Warn(e.defaultFallbackHint(adapter.Meta().ID))
		} else {
			var cancelled bool
			adapter, cancelled, err = e.selectAgentForOnboarding(ctx, true)
			if err != nil || cancelled {
				return err
			}
			usedSelector = true
		}
		if adapter == nil {
			return fmt.Errorf("%s", i18n.T("未注册任何 AI 助手适配器", "no AI assistant adapters registered"))
		}
		opts.Agent = adapter.Meta().ID
		return e.runOnboardingForAgentLocked(ctx, adapter, opts, usedSelector)
	})
}

func (e *Engine) runOnboardingForAgentLocked(ctx context.Context, adapter agent.Adapter, opts ConfigureOptions, selectorShown bool) error {
	meta := adapter.Meta()
	if !selectorShown {
		e.UI.Banner(
			i18n.Tf("agent-onboard — %s 一键上手工具", "agent-onboard — %s Quick Onboarding", meta.DisplayName),
			i18n.Tf("版本 %s | 纯开源 · 免管理员 · 智能优选高速源", "Version %s | Open Source · No Admin", e.Version),
		)
		if targetRequiredNodeMinVersion(meta.ID) != "" {
			e.UI.Info(i18n.Tf(
				"接下来将自动完成：环境体检 → 前置校验 Key 与选模 → 自动安装 Node.js / %s 并写入配置。",
				"Steps: Environment check -> Validate API Key & model -> Install Node.js / %s -> Write config.",
				meta.DisplayName,
			))
		} else {
			e.UI.Info(i18n.Tf(
				"接下来将自动完成：环境体检 → 前置校验 Key 与选模 → 自动安装 %s 并写入配置。",
				"Steps: Environment check -> Validate API Key & model -> Install %s -> Write config.",
				meta.DisplayName,
			))
		}
		e.UI.Info(i18n.T(
			"全程不需要管理员权限、不修改系统目录，API Key 仅保存在你自己电脑上，绝不上传或记入日志。",
			"No admin privileges required. Your API Key stays local and is never uploaded or logged.",
		))
	} else {
		e.UI.Info(i18n.Tf("已选择：%s（%s）", "Selected: %s (%s)", meta.DisplayName, meta.ShortDesc))
	}

	e.UI.Step(1, 4, i18n.T("环境体检（只读检测，不改动任何系统设置）", "Environment check (read-only)"))
	rep, dets, _, err := e.runDoctorInternal(ctx, DoctorOptions{Agent: meta.ID})
	if err != nil {
		return err
	}

	step2Title := i18n.T("配置接口地址与 API Key（免费 /models 校验，不消耗额度）", "Configure Base URL & API Key (free /models validation)")
	if meta.Protocol == provider.ProtocolAnthropicMessages {
		step2Title = i18n.T("配置接口地址与 API Key（免费 /v1/messages/count_tokens 校验，不消耗额度）", "Configure Base URL & API Key (free /v1/messages/count_tokens validation)")
	}
	e.UI.Step(2, 4, step2Title)
	cfgOpts := opts
	cfgOpts.Agent = meta.ID
	prep, cancelled, err := e.prepareConfiguration(ctx, adapter, cfgOpts)
	if err != nil || cancelled {
		return err
	}

	e.UI.Step(3, 4, i18n.Tf("准备运行环境、安装 %s 并写入配置（自动优选高速源）", "Install runtime & %s, then write configuration", meta.DisplayName))
	rep, det, _, _, err := e.installNpmTargetLocked(ctx, adapter, rep, dets[meta.ID], npmInstallPolicy{
		allowHotUpdate: false,
		manageNodeDep:  true,
	})
	if err != nil {
		return err
	}
	if strings.EqualFold(e.resolvedTargetOS(rep), "windows") && meta.ID == catalog.ComponentClaudeCLI {
		if managedBash := e.managedGitBashForWrite("windows", true); managedBash != "" {
			prep.writeOpts.GitBashPath = managedBash
		}
	}
	writeRes, err := e.commitConfiguration(adapter, prep)
	if err != nil {
		return err
	}

	e.UI.Step(4, 4, i18n.Tf("全部就绪！开始使用你的 %s", "All set! Start using %s", meta.DisplayName))
	e.printWrapUpForAgent(adapter, rep, det, writeRes)
	e.offerWorkspaceLaunch(ctx, adapter, rep, det, cfgOpts)
	return nil
}

// RunInstallWithOptions detects missing components and installs required runtimes and the selected target.
func (e *Engine) RunInstallWithOptions(ctx context.Context, opts InstallOptions) (*detect.Report, error) {
	var rep *detect.Report
	err := e.withInstanceLock(func() error {
		adapter, err := e.resolveTargetAgent(opts.Agent, true)
		if err != nil {
			return err
		}
		if adapter.Meta().Kind == catalog.TargetKindApp {
			_, err = e.installStoreAppComponent(ctx, adapter.Meta().ID)
			return err
		}
		var dets map[string]*agent.DetectResult
		rep, dets, _, err = e.runDoctorInternal(ctx, DoctorOptions{Agent: adapter.Meta().ID})
		if err != nil {
			return err
		}
		var det *agent.DetectResult
		rep, det, _, _, err = e.installNpmTargetLocked(ctx, adapter, rep, dets[adapter.Meta().ID], npmInstallPolicy{
			allowHotUpdate: false,
			manageNodeDep:  true,
		})
		if err != nil {
			return err
		}
		e.ensureAgentBaselineAfterInstall(adapter, rep, det)
		return nil
	})
	return rep, err
}

// ensureAgentBaselineAfterInstall idempotently initializes credential-free platform defaults.
func (e *Engine) ensureAgentBaselineAfterInstall(adapter agent.Adapter, rep *detect.Report, _ *agent.DetectResult) {
	if adapter == nil {
		return
	}
	meta := adapter.Meta()
	targetOS := e.resolvedTargetOS(rep)
	deps := e.agentRuntimeDeps(adapter, nil, nil, targetOS, nil)
	w, err := adapter.Config(deps)
	if err != nil || w == nil {
		if err != nil {
			e.UI.Warn(i18n.Tf("初始化 %s 平台底座配置跳过：%v", "Skipped %s baseline config initialization: %v", meta.DisplayName, err))
		}
		return
	}
	bw, ok := w.(config.BaselineWriter)
	if !ok {
		return
	}

	var gitBashPath string
	if strings.EqualFold(targetOS, "windows") && meta.ID == catalog.ComponentClaudeCLI {
		gitBashPath = e.managedGitBashForWrite(targetOS, true)
		if gitBashPath == "" {
			if gp := e.ProbeComponent(context.Background(), catalog.ComponentGit); gp.Installed && strings.EqualFold(filepath.Base(gp.Location), "bash.exe") {
				gitBashPath = gp.Location
			}
		}
	}

	res, err := bw.EnsureBaseline(config.BaselineOptions{TargetOS: targetOS, GitBashPath: gitBashPath})
	if err != nil {
		e.UI.Warn(i18n.Tf(
			"未能自动初始化 %s 平台底座配置（不影响 CLI 安装）：%v",
			"Could not initialize %s baseline configuration (CLI installation still succeeded): %v",
			meta.DisplayName, err,
		))
		return
	}
	if res == nil || len(res.WrittenPaths) == 0 {
		return
	}
	e.recordTargetBackupDir(adapter, deps, res.BackupDir)
	e.UI.OK(i18n.Tf("已初始化 %s 平台底座配置（卸载时自动还原）", "Initialized %s baseline configuration (automatically reverted on uninstall)", meta.DisplayName))
}

func (e *Engine) recordTargetBackupDir(adapter agent.Adapter, deps agent.RuntimeDeps, backupDir string) {
	if backupDir == "" || adapter == nil {
		return
	}
	if st, stErr := e.loadOrRecoverState(); stErr == nil && st != nil {
		tg := st.EnsureTarget(adapter.Meta().ID)
		if tg.AuthScope == "" {
			tg.AuthScope = authScopeForAdapter(adapter)
		}
		if tg.ConfigHome == "" {
			if cfgHome, hErr := adapter.ConfigHome(deps); hErr == nil && cfgHome != "" {
				tg.ConfigHome = cfgHome
			}
		}
		tg.BackupDir = backupDir
		_ = state.Save(e.AppHome, st)
	}
}

func (e *Engine) progressLogger(label string) func(done, total int64) {
	lastPct := -1
	return func(done, total int64) {
		if total <= 0 {
			return
		}
		pct := int(done * 100 / total)
		if pct/20 != lastPct/20 || pct == 100 {
			lastPct = pct
			e.UI.Printf("  %s%s%d%% (%.1f / %.1f MB)\n", label, i18n.T("：", ": "), pct, float64(done)/(1024*1024), float64(total)/(1024*1024))
		}
	}
}

func (e *Engine) recordManagedRuntimePath(st *state.State, runtimeName, installDir, pathDir, version string, added []string) error {
	rt := st.EnsureRuntime(runtimeName)
	rt.InstallDir = installDir
	if v := strings.TrimSpace(version); v != "" {
		rt.Version = v
	}
	for _, p := range added {
		st.AddRuntimePathEntry(runtimeName, p)
	}
	st.AddRuntimePathEntry(runtimeName, pathDir)
	return state.Save(e.AppHome, st)
}

func proxyConfigPtr(cfg netutil.ProxyConfig) *netutil.ProxyConfig {
	if cfg.Mode != "" || cfg.HTTPProxy != "" || cfg.HTTPSProxy != "" {
		pc := cfg
		return &pc
	}
	return nil
}

type managedNodeReq struct {
	client         *http.Client
	proxyCfg       netutil.ProxyConfig
	targetOS       string
	targetArch     string
	requiredEngine string
	currentNodeVer string
	label          string
	upgrade        bool
}

// ensureManagedNodeLocked is the single Node.js installation/upgrade driver shared by
// standalone component install, target install/update, onboarding, and CLI hot-update.
func (e *Engine) ensureManagedNodeLocked(ctx context.Context, st *state.State, req managedNodeReq) error {
	if req.upgrade && !strings.EqualFold(req.targetOS, "windows") {
		label := strings.TrimSpace(req.label)
		if label == "" {
			label = "Node.js"
		}
		return &ui.UserError{
			Title: i18n.Tf("当前 Node.js 版本不满足 %s 要求", "Current Node.js version does not satisfy %s requirements", label),
			Cause: i18n.Tf("%s 要求 Node.js %s，但当前检测到 %s。", "%s requires Node.js %s, but %s was detected.", label, req.requiredEngine, req.currentNodeVer),
			Fix: []string{
				i18n.Tf("请通过系统包管理器（如 nvm / Homebrew / apt）或 https://nodejs.org 升级 Node.js 至满足 %s 后重试。", "Upgrade Node.js to satisfy %s via your package manager (nvm / Homebrew / apt) or https://nodejs.org, then retry.", req.requiredEngine),
			},
		}
	}
	nodeInst := &install.NodeInstaller{
		AppHome:        e.AppHome,
		State:          st,
		MirrorBaseURL:  e.NodeMirrorBase,
		HTTPClient:     req.client,
		ProxyConfig:    &req.proxyCfg,
		PathStore:      e.userPathStore(),
		Runner:         e.Runner,
		TargetOS:       req.targetOS,
		TargetArch:     req.targetArch,
		RequiredEngine: req.requiredEngine,
		Progress:       e.progressLogger(i18n.T("Node.js 下载进度", "Node.js download progress")),
	}
	return nodeInst.Install(ctx)
}

type npmInstallPolicy struct {
	allowHotUpdate bool
	manageNodeDep  bool
}

// installNpmTargetLocked is the single unified pipeline for installing or updating an
// npm-backed (or custom) Target. When policy.manageNodeDep is true, missing/outdated
// RequiredDep Node.js is installed or upgraded automatically; when false (single-component
// install/update), Node.js is strictly read-only and never downloaded or upgraded.
func (e *Engine) installNpmTargetLocked(
	ctx context.Context,
	adapter agent.Adapter,
	rep *detect.Report,
	det *agent.DetectResult,
	policy npmInstallPolicy,
) (*detect.Report, *agent.DetectResult, string, bool, error) {
	st, err := e.loadOrRecoverState()
	if err != nil {
		return rep, det, "", false, err
	}
	meta := adapter.Meta()
	st.MarkStep("doctor")
	st.MarkTargetStep(meta.ID, "doctor")

	userStore := e.userPathStore()
	machineStore := e.machinePathStore()
	proxyCfg := e.resolveProxy(ctx)
	if e.ProxyOverride == nil && rep != nil && rep.Proxy.Mode != "" {
		proxyCfg = rep.Proxy
	}
	e.emitProxyNoticeOnce(proxyCfg)
	dlClient := e.httpClientFor(0, proxyCfg)

	targetOS := e.resolvedTargetOS(rep)
	if targetOS == "windows" {
		if curExe := e.resolveCurrentExe(); curExe != "" {
			if err := install.EnsureSelfInstalledWithVersion(e.AppHome, curExe, e.Version, st, userStore); err != nil {
				return rep, det, "", false, err
			}
			if err := state.Save(e.AppHome, st); err != nil {
				return rep, det, "", false, err
			}
		}
	}

	if det == nil {
		det = &agent.DetectResult{TargetID: meta.ID, NeedsInstall: true}
	}

	minNodeVer := targetRequiredNodeMinVersion(meta.ID)
	managedNodeDir := install.RuntimeDir(e.AppHome, catalog.ComponentNode)
	managedAgentDir := e.managedInstallDirForAdapter(adapter)
	usingManagedNode := false

	// Determine whether an external (non-managed) npm CLI is outdated and needs managed takeover.
	var (
		fetchedNpmMeta     *install.NpmLatestMeta
		externalUpToDate   bool
		externalTakeover   bool
		externalTakeoverTo string
	)
	isExternalInstalled := det.Installed && !det.NeedsInstall &&
		strings.TrimSpace(meta.NpmPackage) != "" &&
		(managedAgentDir == "" || !fsutil.IsSameOrDescendant(managedAgentDir, det.Location))

	if policy.allowHotUpdate && isExternalInstalled {
		if npmMeta, mErr := install.FetchLatestNpmMeta(ctx, dlClient, e.resolvedNpmRegistries(ctx, dlClient, proxyCfg), meta.NpmPackage); mErr == nil {
			metaCopy := npmMeta
			fetchedNpmMeta = &metaCopy
			remoteVer := catalog.NormalizeVersion(npmMeta.Version)
			if remoteVer != "" && catalog.IsUpdateAvailable(det.Version, remoteVer) {
				det.NeedsInstall = true
				externalTakeover = true
				externalTakeoverTo = remoteVer
				e.UI.Info(i18n.Tf(
					"检测到外部旧版 %s（%s），将安装托管最新版（%s）并置顶用户 PATH 接管...",
					"Detected older external %s (%s); installing managed latest (%s) and prioritizing it in user PATH...",
					meta.DisplayName, catalog.NormalizeVersion(det.Version), remoteVer,
				))
			} else if remoteVer != "" {
				externalUpToDate = true
			}
		}
	}

	if minNodeVer != "" {
		var requiredEngine string
		needNpmInstall := meta.NpmPackage != "" && (!det.Installed || det.NeedsInstall)
		if fetchedNpmMeta != nil {
			requiredEngine = strings.TrimSpace(fetchedNpmMeta.NodeEngine)
		} else if needNpmInstall {
			if npmMeta, mErr := install.FetchLatestNpmMeta(ctx, dlClient, e.resolvedNpmRegistries(ctx, dlClient, proxyCfg), meta.NpmPackage); mErr == nil {
				metaCopy := npmMeta
				fetchedNpmMeta = &metaCopy
				requiredEngine = strings.TrimSpace(npmMeta.NodeEngine)
			}
		}

		needNodeInstall := !rep.NodeFound || !catalog.MeetsMinVersion(rep.NodeVersion, minNodeVer)
		needNodeUpgrade := false
		if !needNodeInstall && requiredEngine != "" {
			if matched, parseOK := install.MatchesNodeEngine(requiredEngine, rep.NodeVersion); parseOK && !matched {
				needNodeUpgrade = true
			}
		}

		if !policy.manageNodeDep {
			if needNodeInstall {
				curDesc := i18n.T("未安装", "not installed")
				if rep.NodeFound && strings.TrimSpace(rep.NodeVersion) != "" {
					curDesc = catalog.NormalizeVersion(rep.NodeVersion)
				}
				return rep, det, "", false, &ui.UserError{
					Title: i18n.T("缺少满足要求的 Node.js 运行环境", "Compatible Node.js runtime required"),
					Cause: i18n.Tf(
						"单独安装或更新 %s 需要 Node.js >= %s（当前：%s）。",
						"Installing or updating %s individually requires Node.js >= %s (current: %s).",
						meta.DisplayName, minNodeVer, curDesc,
					),
					Fix: []string{
						i18n.T("请先点击「Node.js」胶囊完成安装或升级，或点击右上角「一键下载」自动补齐必装依赖。", "Click the Node.js pill to install/upgrade it first, or use One-Click Install in the top-right corner."),
					},
				}
			}
			if needNodeUpgrade {
				return rep, det, "", false, &ui.UserError{
					Title: i18n.Tf("当前 Node.js 版本不满足 %s 要求", "Current Node.js version does not satisfy %s requirements", meta.DisplayName),
					Cause: i18n.Tf(
						"%s 需要 Node.js %s，但当前本机版本为 %s。",
						"%s requires Node.js %s, but local version is %s.",
						meta.DisplayName, requiredEngine, catalog.NormalizeVersion(rep.NodeVersion),
					),
					Fix: []string{
						i18n.T("请先点击「Node.js」胶囊升级后再更新该组件，或点击右上角「一键更新」。", "Upgrade Node.js via its pill first, or use One-Click Update in the top-right corner."),
					},
				}
			}
		}

		// When running explicit target install/update (manageNodeDep=true, allowHotUpdate=true),
		// also upgrade outdated RequiredDep Node on Windows to the latest managed LTS baseline
		// without touching RecommendedDeps.
		if policy.manageNodeDep && !needNodeInstall && !needNodeUpgrade && policy.allowHotUpdate && strings.EqualFold(targetOS, "windows") {
			if nodeSpec, ok := catalog.GetComponent(catalog.ComponentNode); ok && nodeSpec.PinnedVersion != "" {
				if catalog.IsUpdateAvailable(rep.NodeVersion, nodeSpec.PinnedVersion) {
					needNodeUpgrade = true
				}
			}
		}

		if policy.manageNodeDep && (needNodeInstall || needNodeUpgrade) {
			if needNodeUpgrade && strings.EqualFold(targetOS, "windows") {
				e.UI.Info(i18n.Tf(
					"%s 依赖的 Node.js 可升级（当前为 %s），正在自动升级托管便携版 Node.js...",
					"%s required Node.js can be upgraded (current: %s); upgrading managed portable Node.js...",
					meta.DisplayName, rep.NodeVersion,
				))
			} else if !needNodeUpgrade {
				e.UI.Info(i18n.T("正在下载并安装便携版 Node.js LTS（自动优选高速源 · 免管理员权限）...", "Downloading and installing portable Node.js LTS (no admin privileges required)..."))
			}
			if err := e.ensureManagedNodeLocked(ctx, st, managedNodeReq{
				client:         dlClient,
				proxyCfg:       proxyCfg,
				targetOS:       rep.OS.GOOS,
				targetArch:     rep.OS.GOARCH,
				requiredEngine: requiredEngine,
				currentNodeVer: rep.NodeVersion,
				label:          meta.DisplayName,
				upgrade:        needNodeUpgrade,
			}); err != nil {
				return rep, det, "", false, err
			}
			usingManagedNode = true
			nodeRT := st.EnsureRuntime(catalog.ComponentNode)
			nodeDir := nodeRT.InstallDir
			if nodeDir == "" {
				nodeDir = managedNodeDir
			}
			if needNodeUpgrade {
				e.UI.OK(i18n.T("托管便携版 Node.js 已升级并校验通过：", "Managed portable Node.js upgraded and verified: ") + nodeRT.Version)
			} else {
				e.UI.OK(i18n.T("便携版 Node.js 安装并校验通过：", "Portable Node.js installed and verified: ") + nodeRT.Version)
			}
			if shadow, shadowed := install.CheckPathShadowingWithStores("node", nodeDir, machineStore, userStore); shadowed {
				e.UI.Warn(i18n.Tf(
					"检测到系统 PATH 中存在优先级更高的旧版 node（%s），若新终端中版本未切换，可调整系统环境变量顺序。",
					"An older node binary (%s) has higher precedence in system PATH; adjust PATH order if new terminals still pick it up.",
					shadow,
				))
			}
			rep.NodeFound = true
			rep.NodeVersion = nodeRT.Version
			rep.NodeMajor = detect.ParseNodeMajor(nodeRT.Version)
			nodeBin := "node"
			if targetOS == "windows" {
				nodeBin = "node.exe"
			}
			rep.NodePath = filepath.Join(nodeDir, nodeBin)
		} else {
			if isInsideDir(rep.NodePath, managedNodeDir) {
				usingManagedNode = true
				added, addErr := install.PromoteUserPathEntries(userStore, []string{managedNodeDir})
				if addErr != nil {
					return rep, det, "", false, &ui.UserError{
						Title: i18n.T("恢复托管 Node.js 用户 PATH 失败", "Failed to restore managed Node.js user PATH"),
						Cause: addErr.Error(),
						Fix:   []string{i18n.T("请手动将目录加入当前用户 PATH：", "Add this directory to your user PATH manually: ") + managedNodeDir},
						Err:   addErr,
					}
				}
				if err := e.recordManagedRuntimePath(st, catalog.ComponentNode, managedNodeDir, managedNodeDir, rep.NodeVersion, added); err != nil {
					return rep, det, "", false, err
				}
				if shadow, shadowed := install.CheckPathShadowingWithStores("node", managedNodeDir, machineStore, userStore); shadowed {
					e.UI.Warn(i18n.Tf(
						"检测到系统 PATH 中存在优先级更高的旧版 node（%s），若新终端中版本未切换，可调整系统环境变量顺序。",
						"An older node binary (%s) has higher precedence in system PATH; adjust PATH order if new terminals still pick it up.",
						shadow,
					))
				}
			}
			e.UI.OK(i18n.T("复用本机已有的 Node.js：", "Reusing existing Node.js: ") + rep.NodeVersion)
		}
	}

	if externalUpToDate {
		ver := catalog.NormalizeVersion(det.Version)
		detail := i18n.T("已是最新版本", "Already up to date")
		if ver != "" {
			detail = i18n.Tf("已是最新版本（%s）", "Already up to date (%s)", ver)
		}
		e.UI.OK(meta.DisplayName + ": " + detail)
		return rep, det, detail, true, nil
	}

	// Incremental hot-update path for already-installed managed npm CLIs during explicit install/update.
	if policy.allowHotUpdate && det.Installed && !det.NeedsInstall && strings.TrimSpace(meta.NpmPackage) != "" {
		if managedAgentDir != "" && fsutil.IsSameOrDescendant(managedAgentDir, det.Location) {
			item, _ := e.updateSingleInstalledCLI(ctx, adapter, dlClient, proxyCfg, st, false, policy.manageNodeDep)
			if item.Error != nil {
				return rep, det, "", false, item.Error
			}
			if item.Updated {
				det.Version = item.RemoteVersion
				return rep, det, i18n.T("已增量更新至 ", "Updated to ") + item.RemoteVersion, false, nil
			}
			if !item.Available {
				ver := catalog.NormalizeVersion(item.CurrentVersion)
				if ver == "" {
					ver = catalog.NormalizeVersion(det.Version)
				}
				detail := i18n.T("已是最新版本", "Already up to date")
				if ver != "" {
					detail = i18n.Tf("已是最新版本（%s）", "Already up to date (%s)", ver)
				}
				return rep, det, detail, true, nil
			}
		}
	}

	deps := e.agentRuntimeDeps(adapter, dlClient, proxyConfigPtr(proxyCfg), targetOS, nil)
	deps.UsingManagedNode = usingManagedNode

	needInstall := !det.Installed || det.NeedsInstall
	if needInstall {
		srcLabel := strings.TrimSpace(meta.InstallSourceLabel)
		if srcLabel == "" {
			srcLabel = i18n.T("npm 软件源", "npm registry")
		}
		e.UI.Info(i18n.Tf("正在通过%s安装 %s...", "Installing %s via %s...",
			i18n.T(srcLabel, meta.DisplayName), i18n.T(meta.DisplayName, srcLabel)))
	}

	if err := adapter.Install(ctx, deps, det, st); err != nil {
		return rep, det, "", false, err
	}

	if needInstall {
		tg := st.EnsureTarget(meta.ID)
		if tg.AuthScope == "" {
			tg.AuthScope = authScopeForAdapter(adapter)
		}
		if tg.ConfigHome == "" {
			if cfgHome, hErr := adapter.ConfigHome(deps); hErr == nil && cfgHome != "" {
				tg.ConfigHome = cfgHome
			}
		}
		st.MarkTargetStep(meta.ID, "install")
		if err := state.Save(e.AppHome, st); err != nil {
			return rep, det, "", false, err
		}
		e.UI.OK(meta.DisplayName + i18n.T(" 安装并自检通过", " installed and verified"))

		expectedBinDir := tg.InstallDir
		if expectedBinDir == "" {
			expectedBinDir = managedAgentDir
		}
		if targetOS != "windows" && expectedBinDir != "" {
			expectedBinDir = filepath.Join(expectedBinDir, "bin")
		}
		if meta.BinaryName != "" && expectedBinDir != "" {
			if shadow, shadowed := install.CheckPathShadowingWithStores(meta.BinaryName, expectedBinDir, machineStore, userStore); shadowed {
				e.UI.Warn(i18n.Tf(
					"检测到 PATH 中存在优先级更高的同名 %s（%s），新开终端若未命中刚安装的版本，请检查系统 PATH 顺序。",
					"Another %s binary (%s) has higher precedence in PATH; check PATH order if new terminals launch the older one.",
					meta.BinaryName, shadow,
				))
			}
		}
		det.Installed = true
		det.NeedsInstall = false
		if externalTakeover {
			det.Managed = true
			if externalTakeoverTo != "" {
				det.Version = externalTakeoverTo
			}
			if expectedBinDir != "" && meta.BinaryName != "" {
				det.Location = filepath.Join(expectedBinDir, meta.BinaryName)
			}
		}
		if rep != nil {
			if rep.Agents == nil {
				rep.Agents = map[string]detect.AgentReport{}
			}
			ar := rep.Agents[meta.ID]
			ar.AgentID = meta.ID
			ar.Installed = true
			rep.Agents[meta.ID] = ar
		}
	} else {
		if managedAgentDir != "" && isInsideDir(det.Location, managedAgentDir) && meta.BinaryName != "" {
			binDir := managedAgentDir
			if targetOS != "windows" {
				binDir = filepath.Join(managedAgentDir, "bin")
			}
			if shadow, shadowed := install.CheckPathShadowingWithStores(meta.BinaryName, binDir, machineStore, userStore); shadowed {
				e.UI.Warn(i18n.Tf(
					"检测到 PATH 中存在优先级更高的同名 %s（%s），新开终端若未命中刚安装的版本，请检查系统 PATH 顺序。",
					"Another %s binary (%s) has higher precedence in PATH; check PATH order if new terminals launch the older one.",
					meta.BinaryName, shadow,
				))
			}
		}
		e.UI.OK(i18n.Tf("本机已安装 %s：%s", "%s is already installed: %s", meta.DisplayName, det.Version))
	}

	if det.InstallNotice != nil && strings.TrimSpace(det.InstallNotice.Detail) != "" {
		switch det.InstallNotice.Status {
		case detect.StatusPass:
			e.UI.OK(det.InstallNotice.Detail)
		case detect.StatusFail:
			e.UI.Fail(det.InstallNotice.Detail)
		default:
			e.UI.Warn(det.InstallNotice.Detail)
		}
	}

	st.MarkStep("install")
	st.MarkTargetStep(meta.ID, "install")
	if err := state.Save(e.AppHome, st); err != nil {
		return rep, det, "", false, err
	}

	detail := i18n.T("安装并自检通过", "Installed and verified")
	if externalTakeover && externalTakeoverTo != "" {
		detail = i18n.T("已通过托管安装更新至 ", "Updated via managed install to ") + externalTakeoverTo
	} else if strings.TrimSpace(det.Version) != "" {
		detail = i18n.Tf("就绪（%s）", "Ready (%s)", catalog.NormalizeVersion(det.Version))
	}
	return rep, det, detail, false, nil
}

func (e *Engine) otherAgentsWrapUpLine(currentID string) string {
	if e.registry().Len() < 2 {
		return ""
	}
	var others []string
	for _, a := range e.registry().List() {
		if a.Meta().ID != currentID {
			others = append(others, a.Meta().DisplayName)
		}
	}
	if len(others) == 0 {
		return ""
	}
	return i18n.Tf(
		"如需再配置 %s，重新运行 agent-onboard 即可，便携 Node.js 会自动复用。",
		"To set up %s later, just run agent-onboard again; portable Node.js will be reused automatically.",
		strings.Join(others, " / "),
	)
}

func (e *Engine) printWrapUpForAgent(adapter agent.Adapter, rep *detect.Report, det *agent.DetectResult, writeRes *config.WriteResult) {
	targetOS := e.resolvedTargetOS(rep)
	if rep != nil && rep.EnvAudit.ZipPreview.Detected {
		installedExe := filepath.Join(e.AppHome, "bin", install.SelfBinaryName(targetOS))
		e.UI.Warn(i18n.T(
			"检测到你本次是从压缩包预览目录直接运行的，本工具已自动复制安装副本到用户目录。",
			"Detected launch from an archive preview folder; copied an installed binary into your user directory.",
		))
		e.UI.Printf(i18n.T(
			"   • 后续如需运行体检、配置或自更新，请直接在新终端输入 agent-onboard，或双击：%s\n",
			"   • Next time, run `agent-onboard` in a new terminal or open: %s\n",
		), installedExe)
		e.UI.Println(i18n.T(
			"   • 请勿继续从压缩包预览窗口中直接双击运行，否则无法执行就地自更新（update）。",
			"   • Do not keep launching from the archive preview window, or in-place self-update will be disabled.",
		))
	}

	meta := adapter.Meta()
	hints := adapter.WrapUpHints(det, writeRes)
	launchCmd := strings.TrimSpace(hints.LaunchCommand)
	if launchCmd == "" {
		launchCmd = meta.BinaryName
	}
	samplePrompt := strings.TrimSpace(hints.SamplePrompt)
	if samplePrompt == "" {
		samplePrompt = i18n.T("帮我介绍一下当前文件夹里都有什么文件，并用通俗中文解释", "Summarize the files in the current directory in plain English")
	}

	e.UI.Println(i18n.T("\n1. 如何启动：", "\n1. How to start:"))
	if strings.EqualFold(targetOS, "windows") {
		e.UI.Printf(i18n.T("   • 新开一个 Windows 终端 / PowerShell 窗口，直接输入：%s\n", "   • Open a new Windows Terminal / PowerShell window and run: %s\n"), launchCmd)
	} else {
		e.UI.Printf(i18n.T("   • 新开一个终端窗口，直接输入：%s\n", "   • Open a new terminal window and run: %s\n"), launchCmd)
	}
	for _, note := range hints.ExtraLaunchNotes {
		if trimmed := strings.TrimSpace(note); trimmed != "" {
			e.UI.Printf("   • %s\n", trimmed)
		}
	}
	if len(hints.PrereqWarnings) > 0 {
		e.UI.Println()
		for _, line := range hints.PrereqWarnings {
			e.UI.Println("  " + line)
		}
	}

	e.UI.Println(i18n.T("\n2. 第一句可以复制试试看：", "\n2. Try this first prompt:"))
	e.UI.Printf("   %q\n", samplePrompt)

	suffix := ""
	if def := e.registry().Default(); def != nil && meta.ID != def.Meta().ID {
		suffix = " --target " + meta.ID
	}
	e.UI.Println(i18n.T("\n3. 常用命令：", "\n3. Useful commands:"))
	e.UI.Printf(i18n.T("   • 真实发一条消息验活：agent-onboard verify%s\n", "   • Live chat verification: agent-onboard verify%s\n"), suffix)
	e.UI.Printf(i18n.T("   • 更换 Key/地址/模型 ：agent-onboard configure%s\n", "   • Change Key/URL/Model:   agent-onboard configure%s\n"), suffix)
	e.UI.Printf(i18n.T("   • 还原配置或彻底卸载：agent-onboard uninstall%s\n", "   • Restore or uninstall:   agent-onboard uninstall%s\n"), suffix)
	e.UI.Println(i18n.T("   • 检查工具自身新版本：agent-onboard update", "   • Check for updates:      agent-onboard update"))

	if otherNote := e.otherAgentsWrapUpLine(meta.ID); otherNote != "" {
		e.UI.Println(i18n.T("\n4. 补充说明：", "\n4. Additional notes:"))
		e.UI.Println("   • " + otherNote)
	}
}
