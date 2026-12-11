package engine

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"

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
		rep, _, _, _, err = e.installNpmTargetLocked(ctx, adapter, rep, dets[adapter.Meta().ID], npmInstallPolicy{
			allowHotUpdate: false,
			manageNodeDep:  true,
		})
		return err
	})
	return rep, err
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
