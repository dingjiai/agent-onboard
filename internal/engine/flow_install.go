package engine

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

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
			if err != nil {
				return err
			}
			if cancelled {
				return nil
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
		if meta.MinNodeMajor > 0 {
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
	rep, det, err := e.runInstallForAgent(ctx, adapter, rep, dets[meta.ID])
	if err != nil {
		return err
	}
	if strings.EqualFold(e.resolvedTargetOS(rep), "windows") && meta.NeedsGitBash && det != nil && det.CompanionFound &&
		isInsideDir(det.CompanionPath, install.RuntimeDir(e.AppHome, "git")) {
		prep.writeOpts.GitBashPath = det.CompanionPath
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

// RunInstallWithOptions detects missing components and installs portable runtimes and the selected agent CLI.
func (e *Engine) RunInstallWithOptions(ctx context.Context, opts InstallOptions) (*detect.Report, error) {
	var rep *detect.Report
	err := e.withInstanceLock(func() error {
		adapter, err := e.resolveTargetAgent(opts.Agent, true)
		if err != nil {
			return err
		}
		var dets map[string]*agent.DetectResult
		rep, dets, _, err = e.runDoctorInternal(ctx, DoctorOptions{Agent: adapter.Meta().ID})
		if err != nil {
			return err
		}
		var det *agent.DetectResult
		rep, det, err = e.runInstallForAgent(ctx, adapter, rep, dets[adapter.Meta().ID])
		if err != nil {
			return err
		}
		e.ensureAgentBaselineAfterInstall(adapter, rep, det)
		return nil
	})
	return rep, err
}

// ensureAgentBaselineAfterInstall idempotently initializes credential-free platform
// defaults (e.g. Claude Git Bash path / hasCompletedOnboarding, Codex Windows sandbox)
// after standalone install flows. Errors (such as corrupt pre-existing user configs)
// emit a warning rather than failing an already-completed CLI installation.
func (e *Engine) ensureAgentBaselineAfterInstall(adapter agent.Adapter, rep *detect.Report, det *agent.DetectResult) {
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
	if strings.EqualFold(targetOS, "windows") && meta.NeedsGitBash {
		if det != nil && det.CompanionFound && strings.TrimSpace(det.CompanionPath) != "" {
			gitBashPath = strings.TrimSpace(det.CompanionPath)
		} else {
			gitBashPath = e.managedGitBashForWrite(targetOS, meta.NeedsGitBash)
		}
	}

	res, err := bw.EnsureBaseline(config.BaselineOptions{
		TargetOS:    targetOS,
		GitBashPath: gitBashPath,
	})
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
	e.recordAgentBackupDir(adapter, deps, res.BackupDir)
	e.UI.OK(i18n.Tf("已初始化 %s 平台底座配置（卸载时自动还原）", "Initialized %s baseline configuration (automatically reverted on uninstall)", meta.DisplayName))
}

func (e *Engine) recordAgentBackupDir(adapter agent.Adapter, deps agent.RuntimeDeps, backupDir string) {
	if backupDir == "" || adapter == nil {
		return
	}
	if st, stErr := e.loadOrRecoverState(); stErr == nil && st != nil {
		ag := st.EnsureAgent(adapter.Meta().ID)
		if ag.ConfigHome == "" {
			if cfgHome, hErr := adapter.ConfigHome(deps); hErr == nil && cfgHome != "" {
				ag.ConfigHome = cfgHome
			}
		}
		ag.BackupDir = backupDir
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

func (e *Engine) recordManagedRuntimePath(
	st *state.State,
	runtimeName, installDir, pathDir, version, agentID string,
	added []string,
) error {
	rt := st.EnsureRuntime(runtimeName)
	rt.InstallDir = installDir
	if v := strings.TrimSpace(version); v != "" {
		rt.Version = v
	}
	for _, p := range added {
		st.AddRuntimePathEntry(runtimeName, p)
	}
	st.AddRuntimePathEntry(runtimeName, pathDir)
	st.AddRuntimeUser(runtimeName, agentID)
	return state.Save(e.AppHome, st)
}

func proxyConfigPtr(cfg netutil.ProxyConfig) *netutil.ProxyConfig {
	if cfg.Mode != "" || cfg.HTTPProxy != "" || cfg.HTTPSProxy != "" {
		pc := cfg
		return &pc
	}
	return nil
}

func (e *Engine) installOrUpgradeManagedNode(
	ctx context.Context,
	st *state.State,
	meta agent.Meta,
	client *http.Client,
	proxyCfg netutil.ProxyConfig,
	targetOS, targetArch, requiredEngine, currentNodeVer, targetLabel string,
	upgrade bool,
) error {
	if upgrade && !strings.EqualFold(targetOS, "windows") {
		label := strings.TrimSpace(targetLabel)
		if label == "" {
			label = meta.DisplayName
		}
		return &ui.UserError{
			Title: i18n.Tf("当前 Node.js 版本不满足 %s 要求", "Current Node.js version does not satisfy %s requirements", label),
			Cause: i18n.Tf(
				"%s 要求 Node.js %s，但当前检测到 %s。",
				"%s requires Node.js %s, but %s was detected.",
				label, requiredEngine, currentNodeVer,
			),
			Fix: []string{
				i18n.Tf("请通过系统包管理器（如 nvm / Homebrew / apt）或 https://nodejs.org 升级 Node.js 至满足 %s 后重试。", "Upgrade Node.js to satisfy %s via your package manager (nvm / Homebrew / apt) or https://nodejs.org, then retry.", requiredEngine),
			},
		}
	}
	nodeInst := &install.NodeInstaller{
		AppHome:        e.AppHome,
		State:          st,
		UsedByAgent:    meta.ID,
		MirrorBaseURL:  e.NodeMirrorBase,
		HTTPClient:     client,
		ProxyConfig:    &proxyCfg,
		PathStore:      e.userPathStore(),
		Runner:         e.Runner,
		TargetOS:       targetOS,
		TargetArch:     targetArch,
		RequiredEngine: requiredEngine,
		Progress:       e.progressLogger(i18n.T("下载进度", "Download progress")),
	}
	// NodeInstaller.Install already calls AddRuntimeUser("node", meta.ID) and state.Save.
	return nodeInst.Install(ctx)
}

func (e *Engine) runInstallForAgent(
	ctx context.Context,
	adapter agent.Adapter,
	rep *detect.Report,
	det *agent.DetectResult,
) (*detect.Report, *agent.DetectResult, error) {
	st, err := e.loadOrRecoverState()
	if err != nil {
		return rep, det, err
	}
	meta := adapter.Meta()
	st.MarkStep("doctor")
	st.MarkAgentStep(meta.ID, "doctor")

	userStore := e.userPathStore()
	machineStore := e.machinePathStore()
	var proxyCfg netutil.ProxyConfig
	if e.ProxyOverride == nil && rep != nil && rep.Proxy.Mode != "" {
		proxyCfg = rep.Proxy
	} else {
		proxyCfg = e.resolveProxy(ctx)
	}
	e.emitProxyNoticeOnce(proxyCfg)
	dlClient := e.httpClientFor(0, proxyCfg)

	targetOS := e.resolvedTargetOS(rep)
	if targetOS == "windows" {
		if curExe := e.resolveCurrentExe(); curExe != "" {
			if err := install.EnsureSelfInstalledWithVersion(e.AppHome, curExe, e.Version, st, userStore); err != nil {
				return rep, det, err
			}
			if err := state.Save(e.AppHome, st); err != nil {
				return rep, det, err
			}
		}
	}

	minNode := meta.MinNodeMajor
	managedNodeDir := install.RuntimeDir(e.AppHome, "node")
	managedAgentDir := e.managedInstallDirForAdapter(adapter)
	usingManagedNode := false

	if minNode > 0 {
		var requiredEngine string
		needNpmInstall := meta.NpmPackage != "" && (det == nil || !det.Installed || det.NeedsInstall)
		if needNpmInstall && (e.Runner == nil || strings.TrimSpace(e.NpmRegistry) != "") {
			if npmMeta, mErr := install.FetchLatestNpmMeta(ctx, dlClient, e.resolvedNpmRegistries(ctx, dlClient, proxyCfg), meta.NpmPackage); mErr == nil {
				requiredEngine = strings.TrimSpace(npmMeta.NodeEngine)
			}
		}

		needNodeInstall := !rep.NodeFound || rep.NodeMajor < minNode
		needNodeUpgrade := false
		if !needNodeInstall && requiredEngine != "" {
			if matched, parseOK := install.MatchesNodeEngine(requiredEngine, rep.NodeVersion); parseOK && !matched {
				needNodeUpgrade = true
			}
		}

		if needNodeInstall || needNodeUpgrade {
			if needNodeUpgrade && strings.EqualFold(targetOS, "windows") {
				e.UI.Info(i18n.Tf(
					"%s 最新版要求 Node.js %s（当前为 %s），正在自动升级托管便携版 Node.js...",
					"%s requires Node.js %s (current: %s); automatically upgrading managed portable Node.js...",
					meta.DisplayName, requiredEngine, rep.NodeVersion,
				))
			} else if !needNodeUpgrade {
				e.UI.Info(i18n.T("正在下载并安装便携版 Node.js LTS（自动优选高速源 · 免管理员权限）...", "Downloading and installing portable Node.js LTS (no admin privileges required)..."))
			}
			if err := e.installOrUpgradeManagedNode(
				ctx, st, meta, dlClient, proxyCfg,
				rep.OS.GOOS, rep.OS.GOARCH, requiredEngine, rep.NodeVersion, meta.DisplayName,
				needNodeUpgrade,
			); err != nil {
				return rep, det, err
			}
			usingManagedNode = true
			nodeRT := st.EnsureRuntime("node")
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
				added, addErr := install.AddUserPathEntries(userStore, []string{managedNodeDir})
				if addErr != nil {
					return rep, det, &ui.UserError{
						Title: i18n.T("恢复托管 Node.js 用户 PATH 失败", "Failed to restore managed Node.js user PATH"),
						Cause: addErr.Error(),
						Fix:   []string{i18n.T("请手动将目录加入当前用户 PATH：", "Add this directory to your user PATH manually: ") + managedNodeDir},
						Err:   addErr,
					}
				}
				if err := e.recordManagedRuntimePath(st, "node", managedNodeDir, managedNodeDir, rep.NodeVersion, meta.ID, added); err != nil {
					return rep, det, err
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

	if det == nil {
		det = &agent.DetectResult{AgentID: meta.ID, NeedsInstall: true}
	}

	// Wave 5 (B3): Auto-host domestic-mirror portable Git Bash on Windows when required by agent (e.g. Claude Code).
	managedGitDir := install.RuntimeDir(e.AppHome, "git")
	if targetOS == "windows" && meta.NeedsGitBash {
		if !det.CompanionFound {
			e.UI.Info(i18n.T("正在下载并配置便携版 Git Bash（自动优选高速源 · 免管理员权限）...", "Downloading and setting up portable Git Bash (no admin privileges required)..."))
			targetArch := ""
			if rep != nil {
				targetArch = rep.OS.GOARCH
			}
			gitInst := &install.GitInstaller{
				AppHome:        e.AppHome,
				State:          st,
				UsedByAgent:    meta.ID,
				MirrorBaseURL:  e.GitMirrorBase,
				ExpectedSHA256: e.GitSHA256Override,
				HTTPClient:     dlClient,
				ProxyConfig:    &proxyCfg,
				PathStore:      userStore,
				Runner:         e.Runner,
				ExtractFn:      e.GitExtractFn,
				TargetOS:       targetOS,
				TargetArch:     targetArch,
				Progress:       e.progressLogger(i18n.T("下载进度", "Download progress")),
			}
			if err := gitInst.Install(ctx); err != nil {
				if ctx.Err() != nil {
					return rep, det, err
				}
				e.UI.Warn(i18n.Tf(
					"自动配置便携版 Git Bash 未成功（%v），将继续完成 %s 安装；稍后手动安装 Git for Windows 即可使用。",
					"Portable Git Bash setup failed (%v); continuing %s installation. Install Git for Windows manually later.",
					err, meta.DisplayName,
				))
			} else {
				bashExe := install.GitBashPath(e.AppHome)
				det.CompanionFound = true
				det.CompanionPath = bashExe
				det.InstallNotice = nil
				det.ExtraNotes = nil
				ag := st.EnsureAgent(meta.ID)
				if !slices.Contains(ag.RequiredRuntimes, "git") {
					ag.RequiredRuntimes = append(ag.RequiredRuntimes, "git")
				}
				if err := state.Save(e.AppHome, st); err != nil {
					return rep, det, err
				}
				e.UI.OK(i18n.T("便携版 Git Bash 安装并校验通过：", "Portable Git Bash installed and verified: ") + bashExe)
			}
		} else if isInsideDir(det.CompanionPath, managedGitDir) {
			gitCmdDir := install.GitCmdDir(e.AppHome)
			if added, addErr := install.AddUserPathEntries(userStore, []string{gitCmdDir}); addErr == nil {
				ag := st.EnsureAgent(meta.ID)
				if !slices.Contains(ag.RequiredRuntimes, "git") {
					ag.RequiredRuntimes = append(ag.RequiredRuntimes, "git")
				}
				_ = e.recordManagedRuntimePath(st, "git", managedGitDir, gitCmdDir, install.PinnedGitVersion, meta.ID, added)
			}
			e.UI.OK(i18n.T("复用托管便携版 Git Bash：", "Reusing managed portable Git Bash: ") + det.CompanionPath)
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
		return rep, det, err
	}
	e.syncManagedAgentLauncherProxy(adapter)

	if needInstall {
		ag := st.EnsureAgent(meta.ID)
		if ag.ConfigHome == "" {
			if cfgHome, hErr := adapter.ConfigHome(deps); hErr == nil && cfgHome != "" {
				ag.ConfigHome = cfgHome
			}
		}
		if usingManagedNode {
			st.AddRuntimeUser("node", meta.ID)
		}
		if det.CompanionFound && isInsideDir(det.CompanionPath, managedGitDir) {
			st.AddRuntimeUser("git", meta.ID)
			if !slices.Contains(ag.RequiredRuntimes, "git") {
				ag.RequiredRuntimes = append(ag.RequiredRuntimes, "git")
			}
		}
		st.MarkAgentStep(meta.ID, "install")
		if err := state.Save(e.AppHome, st); err != nil {
			return rep, det, err
		}
		e.UI.OK(meta.DisplayName + i18n.T(" 安装并自检通过", " installed and verified"))

		expectedBinDir := ag.InstallDir
		if expectedBinDir == "" {
			expectedBinDir = managedAgentDir
		}
		if targetOS != "windows" && expectedBinDir != "" {
			expectedBinDir = filepath.Join(expectedBinDir, "bin")
		}
		if shadow, shadowed := install.CheckPathShadowingWithStores(meta.BinaryName, expectedBinDir, machineStore, userStore); shadowed {
			e.UI.Warn(i18n.Tf(
				"检测到 PATH 中存在优先级更高的同名 %s（%s），新开终端若未命中刚安装的版本，请检查系统 PATH 顺序。",
				"Another %s binary (%s) has higher precedence in PATH; check PATH order if new terminals launch the older one.",
				meta.BinaryName, shadow,
			))
		}
		det.Installed = true
		det.NeedsInstall = false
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
		if managedAgentDir != "" && isInsideDir(det.BinaryPath, managedAgentDir) {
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

	if det != nil && det.InstallNotice != nil && strings.TrimSpace(det.InstallNotice.Detail) != "" {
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
	st.MarkAgentStep(meta.ID, "install")
	if err := state.Save(e.AppHome, st); err != nil {
		return rep, det, err
	}
	return rep, det, nil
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
		"如需再配置 %s，重新双击 agent-onboard 即可，便携 Node.js 会自动复用。",
		"To set up %s later, just run agent-onboard again; portable Node.js will be reused automatically.",
		strings.Join(others, " / "),
	)
}

func (e *Engine) printWrapUpForAgent(
	adapter agent.Adapter,
	rep *detect.Report,
	det *agent.DetectResult,
	writeRes *config.WriteResult,
) {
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
	if det != nil && det.CompanionFound && len(hints.CompanionLines) > 0 {
		for _, line := range hints.CompanionLines {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				e.UI.Printf("   • %s\n", trimmed)
			}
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
		suffix = " --agent " + meta.ID
	}
	e.UI.Println(i18n.T("\n3. 常用命令：", "\n3. Useful commands:"))
	e.UI.Printf(i18n.T("   • 真实发一条消息验活：agent-onboard verify%s\n", "   • Live chat verification: agent-onboard verify%s\n"), suffix)
	e.UI.Printf(i18n.T("   • 更换 Key/地址/模型 ：agent-onboard configure%s\n", "   • Change Key/URL/Model:   agent-onboard configure%s\n"), suffix)
	e.UI.Printf(i18n.T("   • 还原配置或彻底卸载：agent-onboard uninstall%s\n", "   • Restore or uninstall:   agent-onboard uninstall%s\n"), suffix)
	e.UI.Println(i18n.T("   • 检查工具自身新版本：agent-onboard update", "   • Check for updates:      agent-onboard update"))

	companionTitle := strings.TrimSpace(hints.CompanionTitle)
	if (det == nil || !det.CompanionFound) && companionTitle != "" && len(hints.CompanionLines) > 0 {
		e.UI.Printf(i18n.T("\n4. %s：\n", "\n4. %s:\n"), companionTitle)
		for _, line := range hints.CompanionLines {
			e.UI.Println("   " + line)
		}
		if otherNote := e.otherAgentsWrapUpLine(meta.ID); otherNote != "" {
			e.UI.Println("   • " + otherNote)
		}
		return
	}

	if otherNote := e.otherAgentsWrapUpLine(meta.ID); otherNote != "" {
		e.UI.Println(i18n.T("\n4. 补充说明：", "\n4. Additional notes:"))
		e.UI.Println("   • " + otherNote)
	}
}
