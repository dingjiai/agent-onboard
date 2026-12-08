package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/diagbundle"
	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
	"github.com/dingjiai/agent-onboard/internal/verify"
)

const DefaultManifestURL = "https://get.dingjiai.com/manifest.json"

// DefaultUpdateBases lists the ordered manifest mirror bases used by self-update
// when no explicit UpdateBaseURL / UpdateManifestURL / --manifest override is provided.
var DefaultUpdateBases = []string{
	"https://get.dingjiai.com",
	"https://github.com/dingjiai/agent-onboard/releases/latest/download",
}

// updateRetryBaseDelay controls retry backoff for manifest.json fetches; exposed for fast tests.
var updateRetryBaseDelay = time.Second

// Engine coordinates doctor, install, configure, verify, update, and uninstall flows.
type Engine struct {
	Version              string
	UI                   *ui.Printer
	AppHome              string
	CodexHome            string
	HTTPClient           *http.Client
	NodeMirrorBase       string
	NpmRegistry          string
	UpdateBaseURL        string
	UpdateBases          []string
	UpdateManifestURL    string
	PathStore            install.PathStore
	MachinePathStore     install.PathStore
	Runner               install.CommandRunner
	DetectOpts           *detect.Options
	ProxyOverride        *netutil.ProxyConfig
	EnvAuditFn           func(appHome, codexHome string) detect.EnvAudit
	NowFn                func() time.Time
	ExePathFn            func() (string, error)
	ExecutablePathFn     func() (string, error)
	SelfExePath          string
	DesktopDirFn         func() (string, error)
	BundleUserHomeDirFn  func() (string, error)
	BundleCwdFn          func() (string, error)
	BundleTempDirFn      func() string
	ConfigWriterFn       func(codexHome string) config.Writer
	DeferredSelfDeleteFn func(exePath, binDir, appHome string) error
	DoubleClickCheckFn   func() bool

	lockMu       sync.Mutex
	lockDepth    int
	cleanedOld   bool
	proxyNoticed bool
}

// DoctorOptions controls doctor output formatting and diagnostic bundle export.
type DoctorOptions struct {
	JSON      bool
	Bundle    bool
	BundleOut string
}

// ConfigureOptions controls configure and onboarding behavior.
type ConfigureOptions struct {
	BaseURL string
	Model   string
	Yes     bool
	Restore bool
	Force   bool
}

// UninstallOptions controls uninstall behavior.
type UninstallOptions struct {
	Yes   bool
	Force bool
}

// UpdateOptions controls self-update behavior.
type UpdateOptions struct {
	CheckOnly   bool
	ManifestURL string
}

func (e *Engine) ensureDefaults() error {
	if e.UI == nil {
		e.UI = ui.NewPrinter(os.Stdin, os.Stdout, os.Stderr)
	}
	if e.Version == "" {
		e.Version = "0.1.0-dev"
	}
	if e.AppHome == "" {
		h, err := state.AppHome()
		if err != nil {
			return err
		}
		e.AppHome = h
	}
	if e.CodexHome == "" {
		ch, err := config.CodexHome()
		if err != nil {
			return err
		}
		e.CodexHome = ch
	}
	if !e.cleanedOld {
		e.cleanedOld = true
		install.CleanupStaleOldBinaries(e.AppHome, e.resolveCurrentExe())
	}
	return nil
}

func (e *Engine) exePathFunc() func() (string, error) {
	if e.ExePathFn != nil {
		return e.ExePathFn
	}
	if e.ExecutablePathFn != nil {
		return e.ExecutablePathFn
	}
	if s := strings.TrimSpace(e.SelfExePath); s != "" {
		return func() (string, error) { return s, nil }
	}
	return nil
}

func (e *Engine) resolveCurrentExe() string {
	if s := strings.TrimSpace(e.SelfExePath); s != "" {
		return s
	}
	if e.ExePathFn != nil {
		if p, err := e.ExePathFn(); err == nil {
			return p
		}
		return ""
	}
	if e.ExecutablePathFn != nil {
		if p, err := e.ExecutablePathFn(); err == nil {
			return p
		}
		return ""
	}
	if p, err := os.Executable(); err == nil {
		return p
	}
	return ""
}

func (e *Engine) newConfigWriter() config.Writer {
	if e.ConfigWriterFn != nil {
		return e.ConfigWriterFn(e.CodexHome)
	}
	return config.NewCodexWriter(e.CodexHome)
}

func (e *Engine) userPathStore() install.PathStore {
	if e.PathStore != nil {
		return e.PathStore
	}
	return install.DefaultUserPathStore()
}

func (e *Engine) machinePathStore() install.PathStore {
	if e.MachinePathStore != nil {
		return e.MachinePathStore
	}
	return install.DefaultMachinePathStore()
}

func (e *Engine) resolveProxy(ctx context.Context) netutil.ProxyConfig {
	if e.ProxyOverride != nil {
		return *e.ProxyOverride
	}
	return netutil.ResolveProxy(ctx)
}

func (e *Engine) httpClientFor(timeout time.Duration, proxyCfg netutil.ProxyConfig) *http.Client {
	if e.HTTPClient != nil {
		return e.HTTPClient
	}
	return netutil.NewHTTPClient(timeout, proxyCfg)
}

func (e *Engine) emitProxyNoticeOnce(cfg netutil.ProxyConfig) {
	if e.proxyNoticed {
		return
	}
	switch cfg.Mode {
	case netutil.ProxyModeWinINET:
		e.proxyNoticed = true
		addr := cfg.HTTPSProxy
		if addr == "" {
			addr = cfg.HTTPProxy
		}
		if addr == "" {
			addr = cfg.ProbeTarget
		}
		e.UI.Info(fmt.Sprintf("已自动识别并复用 Windows 系统代理（%s）。", addr))
	case netutil.ProxyModeWinINETDead:
		e.proxyNoticed = true
		msg := strings.TrimSpace(cfg.Warning)
		if msg == "" {
			msg = "检测到 Windows 系统代理端口无响应，已自动回退直连。"
		}
		e.UI.Warn(msg)
	}
}

// withInstanceLock serializes mutating engine operations per AppHome across processes
// while staying re-entrant for nested calls on the same Engine (e.g. RunOnboarding -> RunConfigure).
func (e *Engine) withInstanceLock(fn func() error) error {
	if err := e.ensureDefaults(); err != nil {
		return err
	}

	e.lockMu.Lock()
	if e.lockDepth > 0 {
		e.lockDepth++
		e.lockMu.Unlock()
		defer func() {
			e.lockMu.Lock()
			e.lockDepth--
			e.lockMu.Unlock()
		}()
		return fn()
	}

	release, err := state.AcquireInstanceLock(e.AppHome)
	if err != nil {
		e.lockMu.Unlock()
		if errors.Is(err, state.ErrAlreadyRunning) {
			return &ui.UserError{
				Title: "检测到另一个 agent-onboard 实例正在运行",
				Cause: "同一时间只能有一个 agent-onboard 实例执行安装、配置、更新或卸载操作，以避免文件冲突或配置损坏。",
				Fix: []string{
					"请等待另一个窗口中的 agent-onboard 运行完成，或关闭另一个实例后再重试。",
				},
				Err: err,
			}
		}
		return err
	}
	e.lockDepth = 1
	e.lockMu.Unlock()

	defer func() {
		e.lockMu.Lock()
		e.lockDepth--
		shouldRelease := e.lockDepth == 0
		e.lockMu.Unlock()
		if shouldRelease {
			release()
		}
	}()

	return fn()
}

// RunDefault handles zero-argument invocation: when double-clicked in an independent
// console on a machine that is already configured, it presents a concise numeric menu
// so novices can verify, reconfigure, update, or uninstall without typing commands.
// Otherwise it runs the standard first-time onboarding wizard.
func (e *Engine) RunDefault(ctx context.Context) error {
	if err := e.ensureDefaults(); err != nil {
		return err
	}
	if e.shouldShowQuickMenu() {
		return e.runQuickMenu(ctx)
	}
	return e.RunOnboarding(ctx, ConfigureOptions{})
}

func (e *Engine) shouldShowQuickMenu() bool {
	if !e.UI.IsTTY() {
		return false
	}
	dcCheck := e.DoubleClickCheckFn
	if dcCheck == nil {
		dcCheck = ui.ShouldPauseOnExit
	}
	if !dcCheck() {
		return false
	}
	_, err := os.Stat(filepath.Join(e.CodexHome, "config.toml"))
	return err == nil
}

func (e *Engine) runQuickMenu(ctx context.Context) error {
	e.UI.Banner("agent-onboard — Codex 快捷管理菜单", "版本 "+e.Version+" | 检测到你已完成过 Codex 配置")
	e.UI.Println("  [1] 发一条消息实测对话是否通畅（verify）")
	e.UI.Println("  [2] 修改接口地址 / API Key / 默认模型（configure）")
	e.UI.Println("  [3] 检查并更新工具到最新版本（update）")
	e.UI.Println("  [4] 还原配置并彻底卸载（uninstall）")
	e.UI.Println("  [5] 重新运行完整环境体检与修复")
	e.UI.Println("  [6] 导出脱敏诊断包（桌面 ZIP，方便发给客服排障）")
	e.UI.Println("  [0] 退出")

	for attempt := 1; attempt <= 3; attempt++ {
		choice, err := e.UI.PromptLine("\n请输入数字编号并按回车（0-6）：")
		if err != nil {
			return nil
		}
		switch strings.TrimSpace(choice) {
		case "1":
			return e.RunVerify(ctx)
		case "2":
			return e.RunConfigure(ctx, ConfigureOptions{})
		case "3":
			return e.RunUpdate(ctx, UpdateOptions{})
		case "4":
			return e.RunUninstall(ctx, UninstallOptions{})
		case "5":
			return e.RunOnboarding(ctx, ConfigureOptions{})
		case "6":
			_, err := e.RunDoctorWithOptions(ctx, DoctorOptions{Bundle: true})
			return err
		case "0", "":
			e.UI.Info("已退出。")
			return nil
		default:
			e.UI.Warn("请输入 0 到 6 之间的数字编号。")
		}
	}
	e.UI.Info("多次输入无效，已退出。")
	return nil
}

// RunOnboarding executes the default zero-argument novice onboarding wizard.
func (e *Engine) RunOnboarding(ctx context.Context, opts ConfigureOptions) error {
	return e.withInstanceLock(func() error {
		e.UI.Banner("agent-onboard — Codex 一键上手工具", "版本 "+e.Version+" | 纯开源 · 免管理员 · 国内镜像直连")
		e.UI.Info("接下来将自动完成：环境体检 → 安装 Node.js / Codex CLI → 检测 Codex App → 写入配置。")
		e.UI.Info("全程不需要管理员权限、不修改系统目录，API Key 仅保存在你自己电脑上，绝不上传或记入日志。")

		// Step 1: Doctor
		e.UI.Step(1, 4, "环境体检（只读检测，不改动任何系统设置）")
		rep, err := e.RunDoctor(ctx)
		if err != nil {
			return err
		}

		// Step 2: Install
		e.UI.Step(2, 4, "准备运行环境与 Codex CLI（国内镜像直连）")
		rep, err = e.runInstallWithReport(ctx, rep)
		if err != nil {
			return err
		}

		// Step 3: Configure
		e.UI.Step(3, 4, "配置接口地址与 API Key（免费 /models 校验，不消耗额度）")
		if err := e.RunConfigure(ctx, opts); err != nil {
			return err
		}

		// Step 4: Wrap-up
		e.UI.Step(4, 4, "全部就绪！开始使用你的 Codex")
		e.printWrapUp(rep)
		return nil
	})
}

type doctorJSONEnvelope struct {
	SchemaVersion  int            `json:"schema_version"`
	Version        string         `json:"version"`
	Report         *detect.Report `json:"report"`
	BundlePath     string         `json:"bundle_path,omitempty"`
	BundleWarnings []string       `json:"bundle_warnings,omitempty"`
}

// RunDoctor executes read-only environment diagnostics and returns ExitEnvBlocked on blocking failures.
func (e *Engine) RunDoctor(ctx context.Context) (*detect.Report, error) {
	return e.RunDoctorWithOptions(ctx, DoctorOptions{})
}

// RunDoctorWithOptions executes read-only environment diagnostics in either
// human-readable (with MAS root-cause fix deduplication) or pure JSON mode,
// and optionally exports a redacted diagnostic ZIP bundle before returning.
func (e *Engine) RunDoctorWithOptions(ctx context.Context, opts DoctorOptions) (*detect.Report, error) {
	if err := e.ensureDefaults(); err != nil {
		return nil, err
	}

	mirrorCheckURL := strings.TrimSpace(e.NpmRegistry)
	if mirrorCheckURL == "" {
		mirrorCheckURL = install.DefaultNpmRegistry
	}
	exePathFn := e.exePathFunc()
	dOpts := detect.Options{
		AppHome:        e.AppHome,
		CodexHome:      e.CodexHome,
		MirrorCheckURL: mirrorCheckURL,
		HTTPClient:     e.HTTPClient,
		ProxyOverride:  e.ProxyOverride,
		EnvAuditFn:     e.EnvAuditFn,
		NowFn:          e.NowFn,
		ExePathFn:      exePathFn,
	}
	if e.DetectOpts != nil {
		dOpts = *e.DetectOpts
		if dOpts.AppHome == "" {
			dOpts.AppHome = e.AppHome
		}
		if dOpts.CodexHome == "" {
			dOpts.CodexHome = e.CodexHome
		}
		if dOpts.HTTPClient == nil {
			dOpts.HTTPClient = e.HTTPClient
		}
		if dOpts.MirrorCheckURL == "" {
			dOpts.MirrorCheckURL = mirrorCheckURL
		}
		if dOpts.ProxyOverride == nil {
			dOpts.ProxyOverride = e.ProxyOverride
		}
		if dOpts.EnvAuditFn == nil {
			dOpts.EnvAuditFn = e.EnvAuditFn
		}
		if dOpts.NowFn == nil {
			dOpts.NowFn = e.NowFn
		}
		if dOpts.ExePathFn == nil {
			dOpts.ExePathFn = exePathFn
		}
	}

	rep := detect.Run(ctx, dOpts)
	env := doctorJSONEnvelope{
		SchemaVersion: 1,
		Version:       e.Version,
		Report:        rep,
	}

	if !opts.JSON {
		for _, item := range rep.Items {
			line := fmt.Sprintf("%s：%s", item.Name, item.Detail)
			switch item.Status {
			case detect.StatusPass:
				e.UI.OK(line)
			case detect.StatusWarn:
				e.UI.Warn(line)
			case detect.StatusFail:
				e.UI.Fail(line)
			}
		}

		primaryFix, otherFixes := selectDoctorFixes(rep.Items)
		if primaryFix != "" {
			e.UI.Printf("\n  主要修复建议（根因优先）：%s\n", primaryFix)
			if len(otherFixes) > 0 {
				e.UI.Println("  其他提示：")
				for _, fix := range otherFixes {
					e.UI.Printf("    • %s\n", fix)
				}
			}
		}
	}

	bundleOut := strings.TrimSpace(opts.BundleOut)
	if opts.Bundle || bundleOut != "" {
		if e.UI.Logger != nil {
			_ = e.UI.Logger.Sync()
		}
		bundleRes, bundleErr := diagbundle.Create(diagbundle.Options{
			AppHome:       e.AppHome,
			CodexHome:     e.CodexHome,
			Version:       e.Version,
			Report:        env,
			OutputPath:    bundleOut,
			Secrets:       e.UI.Secrets(),
			NowFn:         e.NowFn,
			DesktopDirFn:  e.DesktopDirFn,
			UserHomeDirFn: e.BundleUserHomeDirFn,
			CwdFn:         e.BundleCwdFn,
			TempDirFn:     e.BundleTempDirFn,
		})
		if bundleErr != nil {
			var ue *ui.UserError
			if errors.As(bundleErr, &ue) {
				return rep, bundleErr
			}
			return rep, &ui.UserError{
				Title: "导出脱敏诊断包失败",
				Cause: bundleErr.Error(),
				Fix:   []string{"请检查目标路径是否可写，或通过 --bundle-out 指定其他可写目录。"},
				Err:   bundleErr,
			}
		}
		env.BundlePath = bundleRes.Path
		env.BundleWarnings = bundleRes.Warnings
		if !opts.JSON {
			e.UI.OK("已导出脱敏诊断包：" + bundleRes.Path)
			if len(bundleRes.TruncatedLogs) > 0 {
				e.UI.Info(fmt.Sprintf("提示：以下较长日志已仅保留尾部最新内容：%s", strings.Join(bundleRes.TruncatedLogs, "、")))
			}
			for _, w := range bundleRes.Warnings {
				if trimmed := strings.TrimSpace(w); trimmed != "" {
					e.UI.Warn(trimmed)
				}
			}
		}
	}

	if opts.JSON {
		enc := json.NewEncoder(e.UI.Out)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		if err := enc.Encode(env); err != nil {
			return rep, err
		}
	}

	if rep.HasBlockingFailure() {
		var fixes []string
		var causes []string
		seenFix := map[string]struct{}{}
		for _, item := range rep.Items {
			if item.Blocking && item.Status == detect.StatusFail {
				causes = append(causes, item.Name+"（"+item.Detail+"）")
				f := strings.TrimSpace(item.Fix)
				if f != "" {
					if _, dup := seenFix[f]; !dup {
						seenFix[f] = struct{}{}
						fixes = append(fixes, f)
					}
				}
			}
		}
		return rep, &ui.UserError{
			Title:    "当前电脑环境暂不满足自动安装条件，已安全退出",
			Cause:    strings.Join(causes, "；"),
			Fix:      fixes,
			DocURL:   "https://github.com/dingjiai/agent-onboard#v1-scope-windows",
			ExitCode: ui.ExitEnvBlocked,
		}
	}
	return rep, nil
}

// selectDoctorFixes implements MAS showfix-style root-cause deduplication:
// picks the single highest-priority root-cause fix (Blocking Fail -> Fail -> Warn)
// as the primary fix, and returns any remaining distinct fixes as compact secondary hints.
func selectDoctorFixes(items []detect.CheckItem) (primary string, others []string) {
	var ordered []string
	seen := map[string]struct{}{}
	addTier := func(match func(detect.CheckItem) bool) {
		for _, item := range items {
			if !match(item) {
				continue
			}
			f := strings.TrimSpace(item.Fix)
			if f == "" {
				continue
			}
			if _, dup := seen[f]; dup {
				continue
			}
			seen[f] = struct{}{}
			ordered = append(ordered, f)
		}
	}
	addTier(func(it detect.CheckItem) bool { return it.Blocking && it.Status == detect.StatusFail })
	addTier(func(it detect.CheckItem) bool { return !it.Blocking && it.Status == detect.StatusFail })
	addTier(func(it detect.CheckItem) bool { return it.Status == detect.StatusWarn })

	if len(ordered) == 0 {
		return "", nil
	}
	return ordered[0], ordered[1:]
}

// RunInstall detects missing components and installs portable Node LTS and Codex CLI.
func (e *Engine) RunInstall(ctx context.Context) (*detect.Report, error) {
	var rep *detect.Report
	err := e.withInstanceLock(func() error {
		var dErr error
		rep, dErr = e.RunDoctor(ctx)
		if dErr != nil {
			return dErr
		}
		var iErr error
		rep, iErr = e.runInstallWithReport(ctx, rep)
		return iErr
	})
	return rep, err
}

func (e *Engine) runInstallWithReport(ctx context.Context, rep *detect.Report) (*detect.Report, error) {
	st, err := state.Load(e.AppHome, e.Version)
	if err != nil {
		return rep, err
	}
	st.MarkStep("doctor")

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

	targetOS := rep.OS.GOOS
	if targetOS == "" {
		targetOS = runtime.GOOS
	}

	// Self-install agent-onboard.exe into %LOCALAPPDATA%\agent-onboard\bin and register PATH.
	if targetOS == "windows" {
		var selfErr error
		if explicitExe := strings.TrimSpace(e.SelfExePath); explicitExe != "" {
			selfErr = install.EnsureSelfInstalledExplicit(e.AppHome, explicitExe, st, userStore)
		} else if curExe := e.resolveCurrentExe(); curExe != "" {
			selfErr = install.EnsureSelfInstalled(e.AppHome, curExe, st, userStore)
		}
		if selfErr != nil {
			return rep, selfErr
		}
		if err := state.Save(e.AppHome, st); err != nil {
			return rep, err
		}
	}

	managedNodeDir := filepath.Join(e.AppHome, "node")
	managedNpmDir := filepath.Join(e.AppHome, "npm-global")

	if !rep.NodeFound || rep.NodeMajor < detect.MinNodeMajor {
		e.UI.Info("正在从国内镜像下载并安装便携版 Node.js LTS（免管理员权限）...")
		lastPct := -1
		nodeInst := &install.NodeInstaller{
			AppHome:       e.AppHome,
			State:         st,
			MirrorBaseURL: e.NodeMirrorBase,
			HTTPClient:    dlClient,
			PathStore:     userStore,
			Runner:        e.Runner,
			TargetOS:      rep.OS.GOOS,
			TargetArch:    rep.OS.GOARCH,
			Progress: func(done, total int64) {
				if total <= 0 {
					return
				}
				pct := int(done * 100 / total)
				if pct/20 != lastPct/20 || pct == 100 {
					lastPct = pct
					e.UI.Printf("  下载进度：%d%% (%.1f / %.1f MB)\n", pct, float64(done)/(1024*1024), float64(total)/(1024*1024))
				}
			},
		}
		if err := nodeInst.Install(ctx); err != nil {
			return rep, err
		}
		if err := state.Save(e.AppHome, st); err != nil {
			return rep, err
		}
		e.UI.OK("便携版 Node.js 安装并校验通过：" + st.ManagedNodeVer)
		if shadow, shadowed := install.CheckPathShadowingWithStores("node", st.ManagedNodeDir, machineStore, userStore); shadowed {
			e.UI.Warn(fmt.Sprintf("检测到系统 PATH 中存在优先级更高的旧版 node（%s），若新终端中版本未切换，可调整系统环境变量顺序。", shadow))
		}
		rep.NodeFound = true
		rep.NodeVersion = st.ManagedNodeVer
		rep.NodeMajor = detect.ParseNodeMajor(st.ManagedNodeVer)
	} else {
		// Recover PATH/state if rep.NodeFound matched an existing AppHome\node from an earlier interrupted run.
		if isInsideDir(rep.NodePath, managedNodeDir) {
			_ = os.MkdirAll(managedNpmDir, 0o755)
			added, addErr := install.AddUserPathEntries(userStore, []string{managedNodeDir, managedNpmDir})
			if addErr != nil {
				return rep, &ui.UserError{
					Title: "恢复托管 Node.js 用户 PATH 失败",
					Cause: addErr.Error(),
					Fix:   []string{"请手动将目录加入当前用户 PATH：" + managedNodeDir},
					Err:   addErr,
				}
			}
			st.ManagedNodeDir = managedNodeDir
			if st.ManagedNodeVer == "" {
				st.ManagedNodeVer = rep.NodeVersion
			}
			st.ManagedNpmDir = managedNpmDir
			for _, p := range added {
				st.AddPathEntry(p)
			}
			st.AddPathEntry(managedNodeDir)
			st.AddPathEntry(managedNpmDir)
			if err := state.Save(e.AppHome, st); err != nil {
				return rep, err
			}
			if shadow, shadowed := install.CheckPathShadowingWithStores("node", managedNodeDir, machineStore, userStore); shadowed {
				e.UI.Warn(fmt.Sprintf("检测到系统 PATH 中存在优先级更高的旧版 node（%s），若新终端中版本未切换，可调整系统环境变量顺序。", shadow))
			}
		}
		e.UI.OK("复用本机已有的 Node.js：" + rep.NodeVersion)
	}

	if !rep.CodexCLIFound {
		e.UI.Info("正在通过国内 npm 镜像安装 Codex CLI（@openai/codex）...")
		codexInst := &install.CodexCLIInstaller{
			AppHome:     e.AppHome,
			State:       st,
			NpmRegistry: e.NpmRegistry,
			ProxyConfig: &proxyCfg,
			PathStore:   userStore,
			Runner:      e.Runner,
		}
		if err := codexInst.Install(ctx); err != nil {
			return rep, err
		}
		if err := state.Save(e.AppHome, st); err != nil {
			return rep, err
		}
		e.UI.OK("Codex CLI 安装并自检通过")
		expectedCodexDir := st.ManagedNpmDir
		if runtime.GOOS != "windows" && expectedCodexDir != "" {
			expectedCodexDir = filepath.Join(expectedCodexDir, "bin")
		}
		if shadow, shadowed := install.CheckPathShadowingWithStores("codex", expectedCodexDir, machineStore, userStore); shadowed {
			e.UI.Warn(fmt.Sprintf("检测到 PATH 中存在优先级更高的同名 codex（%s），新开终端若未命中刚安装的版本，请检查系统 PATH 顺序。", shadow))
		}
		rep.CodexCLIFound = true
	} else {
		if isInsideDir(rep.CodexCLIPath, managedNpmDir) {
			binDir := managedNpmDir
			if runtime.GOOS != "windows" {
				binDir = filepath.Join(managedNpmDir, "bin")
			}
			if targetOS == "windows" {
				_ = state.RemoveAllWithRetry(filepath.Join(managedNpmDir, "codex.ps1"))
				if strings.TrimSpace(st.ManagedNodeDir) != "" {
					if err := install.PinCodexCmdToManagedNode(filepath.Join(managedNpmDir, "codex.cmd"), st.ManagedNodeDir); err != nil {
						return rep, &ui.UserError{
							Title: "加固 Codex CLI 启动脚本失败",
							Cause: err.Error(),
							Fix:   []string{"请检查安全软件是否锁定了目录：" + managedNpmDir},
							Err:   err,
						}
					}
				}
			}
			added, addErr := install.AddUserPathEntries(userStore, []string{binDir})
			if addErr != nil {
				return rep, addErr
			}
			st.ManagedNpmDir = managedNpmDir
			st.ManagedCodex = true
			for _, p := range added {
				st.AddPathEntry(p)
			}
			st.AddPathEntry(binDir)
			if err := state.Save(e.AppHome, st); err != nil {
				return rep, err
			}
			if shadow, shadowed := install.CheckPathShadowingWithStores("codex", binDir, machineStore, userStore); shadowed {
				e.UI.Warn(fmt.Sprintf("检测到 PATH 中存在优先级更高的同名 codex（%s），新开终端若未命中刚安装的版本，请检查系统 PATH 顺序。", shadow))
			}
		}
		e.UI.OK("本机已安装 Codex CLI：" + rep.CodexCLIVersion)
	}

	if rep.CodexAppFound {
		e.UI.OK("已检测到 Codex App 桌面端，接下来写入的配置将同时对其生效。")
	} else {
		e.UI.Warn("未检测到 Codex App 桌面端（v1 不自动下载桌面端，配完后会给出手动安装指引）。")
	}

	st.MarkStep("install")
	if err := state.Save(e.AppHome, st); err != nil {
		return rep, err
	}
	return rep, nil
}

func isInsideDir(targetPath, dir string) bool {
	if strings.TrimSpace(targetPath) == "" || strings.TrimSpace(dir) == "" {
		return false
	}
	cleanTarget := filepath.Clean(targetPath)
	cleanDir := filepath.Clean(dir)
	rel, err := filepath.Rel(cleanDir, cleanTarget)
	if err != nil {
		// Fallback to case-insensitive prefix on Windows if volume casing differs.
		if runtime.GOOS == "windows" {
			lt := strings.ToLower(cleanTarget)
			ld := strings.ToLower(cleanDir)
			return lt == ld || strings.HasPrefix(lt, ld+string(os.PathSeparator))
		}
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

// RunConfigure prompts for BaseURL & API Key (no echo), verifies via free /models,
// auto-selects the model, backs up existing Codex config, and writes the merged files.
func (e *Engine) RunConfigure(ctx context.Context, opts ConfigureOptions) error {
	return e.withInstanceLock(func() error {
		writer := e.newConfigWriter()
		if opts.Restore {
			if !opts.Yes {
				ok, err := e.UI.Confirm("确认将 Codex 配置还原到首次写入前的备份？(y/N): ")
				if err != nil {
					return err
				}
				if !ok {
					e.UI.Info("已取消还原。")
					return nil
				}
			}
			if err := writer.Restore(config.RestoreOptions{Force: opts.Force}); err != nil {
				return err
			}
			e.UI.OK("Codex 配置已成功还原至备份版本。")
			return nil
		}

		// Ensure provider registry hook stays wired (empty in v1 by design).
		_ = (provider.EmbeddedRegistry{}).List()

		proxyCfg := e.resolveProxy(ctx)
		e.emitProxyNoticeOnce(proxyCfg)
		probeClient := e.httpClientFor(15*time.Second, proxyCfg)

		e.UI.Info("说明：API Key 相当于你使用 AI 服务的账号密码，只会写入你本机的 ~/.codex 配置目录，绝不上传。")
		e.UI.Info("本工具默认只调用免费 /models 接口校验 Key 并自动选模，不会主动产生对话费用。")

		rawBase := strings.TrimSpace(opts.BaseURL)
		if rawBase == "" {
			rawBase = strings.TrimSpace(os.Getenv("AGENT_ONBOARD_BASE_URL"))
		}
		rawKey := strings.TrimSpace(os.Getenv("AGENT_ONBOARD_API_KEY"))

		var (
			probeRes *provider.ModelsResult
			apiKey   string
		)
		for attempt := 1; attempt <= 3; attempt++ {
			if rawBase == "" {
				var err error
				rawBase, err = e.UI.PromptLine("请输入 API 接口地址（BaseURL，例如 https://api.example.com/v1）：")
				if err != nil {
					return err
				}
			}
			if rawKey == "" {
				var err error
				rawKey, err = e.UI.PromptSecret("请粘贴你的 API Key（输入时已关闭回显，回车确认）：")
				if err != nil {
					return err
				}
			}

			normKey, err := provider.NormalizeKey(rawKey)
			if err != nil {
				ui.RenderError(e.UI.Err, err)
				if !e.UI.IsTTY() || attempt == 3 {
					return err
				}
				rawKey = ""
				continue
			}
			e.UI.RegisterSecret(normKey)
			apiKey = normKey

			e.UI.Info("正在通过免费 /models 接口验证 API Key 并自动挑选默认模型...")
			res, err := provider.ProbeModels(ctx, probeClient, rawBase, apiKey)
			if err != nil {
				ui.RenderError(e.UI.Err, err, apiKey)
				if !e.UI.IsTTY() || attempt == 3 {
					return err
				}
				e.UI.Warn("请核对地址或 Key 后重新输入（按 Ctrl+C 可随时退出）。")
				rawBase = ""
				rawKey = ""
				continue
			}
			probeRes = res
			break
		}

		selectedModel := strings.TrimSpace(opts.Model)
		if selectedModel == "" {
			selectedModel = probeRes.SelectedModel
		}
		if probeRes.ModelsEndpointAvailable {
			e.UI.OK(fmt.Sprintf("Key 验证通过（共检测到 %d 个可用模型），已自动为你选择默认模型：%s（后续随时可改）。", len(probeRes.Models), selectedModel))
		} else {
			e.UI.Warn(fmt.Sprintf("该接口未开放 /models 列表（404），已使用默认模型 %s；配置完成后可运行 agent-onboard verify 实测。", selectedModel))
		}

		e.UI.Println("\n即将写入以下 Codex 配置（写前自动备份原配置）：")
		e.UI.Printf("  • 目标文件：%s\n", strings.Join(writer.TargetPaths(), ", "))
		e.UI.Printf("  • 接口地址：%s\n", probeRes.ResolvedBaseURL)
		e.UI.Printf("  • API Key ：%s\n", ui.MaskSecret(apiKey))
		e.UI.Printf("  • 默认模型：%s\n", selectedModel)

		if !opts.Yes {
			ok, err := e.UI.Confirm("\n确认写入配置？输入 y 继续，其他键取消：")
			if err != nil {
				return err
			}
			if !ok {
				e.UI.Info("已取消写入，未对本机配置做任何修改。")
				return nil
			}
		}

		writeRes, err := writer.Write(config.WriteOptions{
			BaseURL: probeRes.ResolvedBaseURL,
			APIKey:  apiKey,
			Model:   selectedModel,
		})
		if err != nil {
			return err
		}
		for _, w := range writeRes.Warnings {
			if trimmed := strings.TrimSpace(w); trimmed != "" {
				e.UI.Warn(trimmed)
			}
		}

		st, err := state.Load(e.AppHome, e.Version)
		if err == nil {
			st.ConfigBackups["codex"] = writeRes.BackupDir
			st.MarkStep("configure")
			_ = state.Save(e.AppHome, st)
		}

		e.UI.OK("配置写入完成！备份保存在：" + writeRes.BackupDir)
		return nil
	})
}

// RunVerify explicitly sends a minimal live /responses call using the saved Codex configuration.
func (e *Engine) RunVerify(ctx context.Context) error {
	if err := e.ensureDefaults(); err != nil {
		return err
	}
	writer := config.NewCodexWriter(e.CodexHome)
	cfg, err := writer.ReadCurrent()
	if err != nil {
		return err
	}
	e.UI.RegisterSecret(cfg.APIKey)

	proxyCfg := e.resolveProxy(ctx)
	verifyClient := e.httpClientFor(30*time.Second, proxyCfg)

	e.UI.Info(fmt.Sprintf("即将对 %s（模型：%s）发送一次极小额真实对话请求（会产生极少正常调用费用）...", cfg.BaseURL, cfg.Model))
	res, err := verify.ProbeResponses(ctx, verifyClient, cfg.BaseURL, cfg.APIKey, cfg.Model)
	if err != nil {
		return err
	}

	e.UI.OK(fmt.Sprintf("真实验活通过！（耗时 %dms）", res.Latency.Milliseconds()))
	e.UI.Printf("  模型回复：%s\n", res.ReplyText)
	return nil
}

// RunUninstall restores Codex configuration backups and cleans up managed Node/CLI/PATH/bin entries.
func (e *Engine) RunUninstall(ctx context.Context, opts UninstallOptions) error {
	uninstalled := false
	err := e.withInstanceLock(func() error {
		if !opts.Yes {
			ok, err := e.UI.Confirm("将还原 Codex 配置备份并移除由 agent-onboard 安装的便携 Node/CLI 与用户 PATH，确认继续？(y/N): ")
			if err != nil {
				return err
			}
			if !ok {
				e.UI.Info("已取消卸载。")
				return nil
			}
		}

		writer := config.NewCodexWriter(e.CodexHome)
		if _, err := os.Stat(writer.BackupDir()); err == nil {
			if err := writer.Restore(config.RestoreOptions{Force: opts.Force}); err != nil {
				return err
			}
			e.UI.OK("已还原 Codex 配置文件至安装前状态。")
		}

		st, err := state.Load(e.AppHome, e.Version)
		if err != nil {
			return err
		}
		// Close any open diagnostic log file handle before removing %LOCALAPPDATA%\agent-onboard\logs on Windows.
		e.UI.CloseLogger()
		if err := install.CleanUninstallWithOptions(ctx, e.AppHome, st, install.UninstallOptions{
			PathStore:          e.PathStore,
			CurrentExe:         e.resolveCurrentExe(),
			DeferredSelfDelete: e.DeferredSelfDeleteFn,
		}); err != nil {
			return err
		}
		uninstalled = true
		e.UI.OK("卸载完成：已清理 agent-onboard 托管的工具与用户级 PATH。")
		return nil
	})
	if err == nil && uninstalled && runtime.GOOS != "windows" {
		// On Unix, releasing the flock above deletes .agent-onboard.lock so appHome can now be removed if empty.
		_ = os.Remove(e.AppHome)
	}
	return err
}

type releaseArtifact struct {
	URL    string   `json:"url"`
	URLs   []string `json:"urls"`
	SHA256 string   `json:"sha256"`
}

func (a releaseArtifact) candidateURLs() []string {
	var out []string
	seen := map[string]struct{}{}
	add := func(raw string) {
		u := strings.TrimSpace(raw)
		if u == "" {
			return
		}
		if _, dup := seen[u]; dup {
			return
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}
	for _, u := range a.URLs {
		add(u)
	}
	add(a.URL)
	return out
}

type releaseManifest struct {
	Version   string                     `json:"version"`
	Artifacts map[string]releaseArtifact `json:"artifacts"`
}

func manifestURLFromBase(base string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(base), "/")
	if trimmed == "" {
		return ""
	}
	if strings.HasSuffix(strings.ToLower(trimmed), ".json") {
		return trimmed
	}
	return trimmed + "/manifest.json"
}

func (e *Engine) resolveUpdateManifestURLs(opts UpdateOptions) (urls []string, allowLocalHTTP bool) {
	if explicit := strings.TrimSpace(opts.ManifestURL); explicit != "" {
		return []string{explicit}, strings.HasPrefix(strings.ToLower(explicit), "http://")
	}
	if explicitBase := strings.TrimSpace(e.UpdateBaseURL); explicitBase != "" {
		return []string{manifestURLFromBase(explicitBase)}, strings.HasPrefix(strings.ToLower(explicitBase), "http://")
	}
	if explicitManifest := strings.TrimSpace(e.UpdateManifestURL); explicitManifest != "" {
		return []string{explicitManifest}, strings.HasPrefix(strings.ToLower(explicitManifest), "http://")
	}
	if envManifest := strings.TrimSpace(os.Getenv("AGENT_ONBOARD_MANIFEST_URL")); envManifest != "" {
		return []string{envManifest}, strings.HasPrefix(strings.ToLower(envManifest), "http://")
	}
	if envMirror := strings.TrimSpace(os.Getenv("AGENT_ONBOARD_MIRROR")); envMirror != "" {
		return []string{manifestURLFromBase(envMirror)}, strings.HasPrefix(strings.ToLower(envMirror), "http://")
	}

	bases := DefaultUpdateBases
	if len(e.UpdateBases) > 0 {
		bases = e.UpdateBases
		// Allow local HTTP in tests only when an explicit test UpdateBases entry uses http://.
		for _, b := range bases {
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(b)), "http://") {
				allowLocalHTTP = true
				break
			}
		}
	}
	for _, b := range bases {
		if u := manifestURLFromBase(b); u != "" {
			urls = append(urls, u)
		}
	}
	if len(urls) == 0 {
		urls = []string{DefaultManifestURL}
	}
	return urls, allowLocalHTTP
}

func validateArtifactURL(rawURL string, allowLocalHTTP bool) error {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("无效的更新下载地址：%q", rawURL)
	}
	switch strings.ToLower(parsed.Scheme) {
	case "https":
		return nil
	case "http":
		host := strings.ToLower(parsed.Hostname())
		if allowLocalHTTP && (host == "127.0.0.1" || host == "localhost" || host == "::1") {
			return nil
		}
		return fmt.Errorf("安全红线：拒绝不安全的非 HTTPS 更新地址 %q", rawURL)
	default:
		return fmt.Errorf("安全红线：不支持的更新地址协议 %q", rawURL)
	}
}

func fetchManifestFromMirrors(ctx context.Context, client *http.Client, manifestURLs []string) (*releaseManifest, error) {
	const maxAttempts = 3
	var (
		summaries []string
		rawErrs   []error
	)

	for i, manifestURL := range manifestURLs {
		var lastErr error
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			m, err := fetchManifestOnce(ctx, client, manifestURL)
			if err == nil {
				return m, nil
			}
			lastErr = err
			if attempt < maxAttempts && ctx.Err() == nil {
				delay := time.Duration(attempt) * updateRetryBaseDelay
				if delay > 0 {
					t := time.NewTimer(delay)
					select {
					case <-ctx.Done():
						t.Stop()
						return nil, ctx.Err()
					case <-t.C:
					}
				}
			}
		}
		summaries = append(summaries, fmt.Sprintf("[%d] %s: %v", i+1, manifestURL, lastErr))
		rawErrs = append(rawErrs, fmt.Errorf("%s: %w", manifestURL, lastErr))
		if ctx.Err() != nil {
			break
		}
	}

	return nil, &ui.UserError{
		Title: "检查更新失败",
		Cause: fmt.Sprintf("尝试 %d 个更新清单源均未成功。", len(summaries)),
		Fix:   []string{"请检查网络连接，或访问 https://github.com/dingjiai/agent-onboard/releases 查看最新版本。"},
		Err:   fmt.Errorf("%s (%w)", strings.Join(summaries, "; "), errors.Join(rawErrs...)),
	}
}

func fetchManifestOnce(ctx context.Context, client *http.Client, manifestURL string) (*releaseManifest, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	cleanBody := strings.TrimPrefix(string(body), "\xef\xbb\xbf")
	var m releaseManifest
	if err := json.Unmarshal([]byte(cleanBody), &m); err != nil || strings.TrimSpace(m.Version) == "" {
		return nil, errors.New("更新清单格式无效")
	}
	return &m, nil
}

// RunUpdate checks for newer releases from the configured manifest mirrors and self-updates after SHA-256 verification.
func (e *Engine) RunUpdate(ctx context.Context, opts UpdateOptions) error {
	return e.withInstanceLock(func() error {
		exeFn := e.exePathFunc()
		if exeFn == nil {
			exeFn = os.Executable
		}
		if curExe, exeErr := exeFn(); exeErr == nil {
			if zp := detect.DetectZipPreviewLaunch(curExe, detect.DefaultTempRoots()...); zp.Detected {
				archiver := strings.TrimSpace(zp.Archiver)
				if archiver == "" {
					archiver = "压缩包预览"
				}
				installedExe := filepath.Join(e.AppHome, "bin", "agent-onboard.exe")
				return &ui.UserError{
					Title: "当前正从压缩包预览目录运行，已拒绝就地自更新",
					Cause: fmt.Sprintf("检测到程序位于压缩软件（%s）创建的临时预览目录中（%s）；在预览目录内就地替换会被压缩软件关闭后清理，或导致文件占用失败。", archiver, zp.ExePath),
					Fix: []string{
						"请先将压缩包完整解压到普通目录（如桌面或下载文件夹）后再运行更新。",
						"若已完成过安装，请改在新终端运行 agent-onboard update，或直接运行：" + installedExe,
					},
					ExitCode: ui.ExitEnvBlocked,
				}
			}
		}

		manifestURLs, allowLocalHTTP := e.resolveUpdateManifestURLs(opts)
		proxyCfg := e.resolveProxy(ctx)
		e.emitProxyNoticeOnce(proxyCfg)
		client := e.httpClientFor(0, proxyCfg)

		m, err := fetchManifestFromMirrors(ctx, client, manifestURLs)
		if err != nil {
			return err
		}

		if strings.TrimPrefix(m.Version, "v") == strings.TrimPrefix(e.Version, "v") {
			e.UI.OK("当前已是最新版本：" + e.Version)
			return nil
		}
		e.UI.Info(fmt.Sprintf("发现新版本：%s（当前：%s）", m.Version, e.Version))
		if opts.CheckOnly {
			return nil
		}

		platformKey := runtime.GOOS + "/" + runtime.GOARCH
		art, ok := m.Artifacts[platformKey]
		artifactURLs := art.candidateURLs()
		if !ok || len(artifactURLs) == 0 || strings.TrimSpace(art.SHA256) == "" {
			return &ui.UserError{
				Title: "更新清单中未找到当前平台的安装包",
				Cause: fmt.Sprintf("未找到 %s 的下载地址或 SHA-256。", platformKey),
				Fix:   []string{"请前往 GitHub Releases 页面手动下载对应版本。"},
			}
		}

		for _, u := range artifactURLs {
			if err := validateArtifactURL(u, allowLocalHTTP); err != nil {
				return &ui.UserError{
					Title: "更新清单包含不安全的下载地址，已拒绝更新",
					Cause: err.Error(),
					Fix:   []string{"请确认更新源为可信 HTTPS 地址，或前往 GitHub Releases 手动下载。"},
					Err:   err,
				}
			}
		}

		exePath, err := exeFn()
		if err != nil {
			return fmt.Errorf("定位当前程序路径失败：%w", err)
		}
		newPath := exePath + ".new"
		if err := download.FetchFileFromMirrors(ctx, client, artifactURLs, newPath, art.SHA256, nil); err != nil {
			return err
		}
		if runtime.GOOS != "windows" {
			_ = os.Chmod(newPath, 0o755)
		}

		// On Windows, a running executable cannot be overwritten directly,
		// but it can be renamed out of the way before placing the new binary.
		backupExe := exePath + ".old"
		_ = state.RemoveAllWithRetry(backupExe)
		if runtime.GOOS == "windows" {
			if err := state.RenameWithRetry(exePath, backupExe); err != nil {
				_ = state.RemoveAllWithRetry(newPath)
				return fmt.Errorf("替换当前程序失败：%w", err)
			}
		}
		if err := state.ReplaceFile(newPath, exePath); err != nil {
			if runtime.GOOS == "windows" {
				_ = state.RenameWithRetry(backupExe, exePath)
			}
			_ = state.RemoveAllWithRetry(newPath)
			return fmt.Errorf("写入新版程序失败：%w", err)
		}
		e.UI.OK("更新完成！下次运行将使用新版本 " + m.Version + "。")
		return nil
	})
}

func (e *Engine) printWrapUp(rep *detect.Report) {
	if rep != nil && rep.EnvAudit.ZipPreview.Detected {
		installedExe := filepath.Join(e.AppHome, "bin", "agent-onboard.exe")
		e.UI.Warn("检测到你本次是从压缩包预览目录直接运行的，本工具已自动复制安装副本到用户目录。")
		e.UI.Printf("   • 后续如需运行体检、配置或自更新，请直接在新终端输入 agent-onboard，或双击：%s\n", installedExe)
		e.UI.Println("   • 请勿继续从压缩包预览窗口中直接双击运行，否则无法执行就地自更新（update）。")
	}
	e.UI.Println("\n1. 如何启动：")
	e.UI.Println("   • 新开一个 Windows 终端 / PowerShell 窗口，直接输入：codex")
	if rep != nil && rep.CodexAppFound {
		e.UI.Println("   • 或直接打开已安装的 Codex / ChatGPT 桌面端（若之前已打开请先彻底退出再重开以加载新配置）。")
	}
	e.UI.Println("\n2. 第一句可以复制试试看：")
	e.UI.Println(`   "帮我介绍一下当前文件夹里都有什么文件，并用通俗中文解释"`)
	e.UI.Println("\n3. 常用命令：")
	e.UI.Println("   • 真实发一条消息验活：agent-onboard verify")
	e.UI.Println("   • 更换 Key/地址/模型 ：agent-onboard configure")
	e.UI.Println("   • 还原配置或彻底卸载：agent-onboard uninstall")
	e.UI.Println("   • 检查工具自身新版本：agent-onboard update")
	if rep != nil && !rep.CodexAppFound {
		e.UI.Println("\n4. 如需图形界面（Codex App）：")
		for _, line := range install.CodexAppManualGuide() {
			e.UI.Println("   " + line)
		}
	}
}
