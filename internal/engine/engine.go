package engine

import (
	"cmp"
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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/diagbundle"
	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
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

func defaultRegistry() *agent.Registry {
	return agent.NewRegistry(codex.New(), claude.New())
}

// Engine coordinates doctor, install, configure, verify, update, and uninstall flows.
type Engine struct {
	Version              string
	UI                   *ui.Printer
	Registry             *agent.Registry
	AppHome              string
	AgentHomes           map[string]string
	DefaultAgentHomeRoot string
	CodexHome            string
	ClaudeHome           string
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
	Agent     string
	JSON      bool
	Bundle    bool
	BundleOut string
}

// InstallOptions controls agent installation behavior.
type InstallOptions struct {
	Agent string
}

// VerifyOptions controls live verification probe behavior.
type VerifyOptions struct {
	Agent string
}

// ConfigureOptions controls configure and onboarding behavior.
type ConfigureOptions struct {
	Agent   string
	BaseURL string
	Model   string
	Yes     bool
	Restore bool
	Force   bool
}

// UninstallOptions controls uninstall behavior.
type UninstallOptions struct {
	Agent string
	All   bool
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
	if e.Registry == nil {
		e.Registry = defaultRegistry()
	}
	if e.AppHome == "" {
		h, err := state.AppHome()
		if err != nil {
			return err
		}
		e.AppHome = h
	}
	if e.CodexHome == "" {
		if override := e.configHomeOverrideFor(codex.AgentID); override != "" {
			e.CodexHome = override
		} else {
			ch, err := config.CodexHome()
			if err != nil {
				return err
			}
			e.CodexHome = ch
		}
	}
	return nil
}

func (e *Engine) registry() *agent.Registry {
	if e.Registry == nil {
		e.Registry = defaultRegistry()
	}
	return e.Registry
}

func (e *Engine) configHomeOverrideFor(agentID string) string {
	norm := strings.ToLower(strings.TrimSpace(agentID))
	if norm == "" {
		return ""
	}
	if len(e.AgentHomes) > 0 {
		if v := strings.TrimSpace(e.AgentHomes[norm]); v != "" {
			return filepath.Clean(v)
		}
		for k, v := range e.AgentHomes {
			if strings.EqualFold(strings.TrimSpace(k), norm) && strings.TrimSpace(v) != "" {
				return filepath.Clean(strings.TrimSpace(v))
			}
		}
	}
	switch norm {
	case codex.AgentID:
		if v := strings.TrimSpace(e.CodexHome); v != "" {
			return filepath.Clean(v)
		}
	case claude.AgentID:
		if v := strings.TrimSpace(e.ClaudeHome); v != "" {
			return filepath.Clean(v)
		}
	}
	if root := strings.TrimSpace(e.DefaultAgentHomeRoot); root != "" {
		return filepath.Join(filepath.Clean(root), norm)
	}
	return ""
}

func (e *Engine) resolvedTargetOS(rep *detect.Report) string {
	if rep != nil && strings.TrimSpace(rep.OS.GOOS) != "" {
		return strings.TrimSpace(rep.OS.GOOS)
	}
	if e.DetectOpts != nil && e.DetectOpts.OSOverride != nil && strings.TrimSpace(e.DetectOpts.OSOverride.GOOS) != "" {
		return strings.TrimSpace(e.DetectOpts.OSOverride.GOOS)
	}
	return runtime.GOOS
}

func (e *Engine) agentRuntimeDeps(
	a agent.Adapter,
	httpClient *http.Client,
	proxyCfg *netutil.ProxyConfig,
	targetOS string,
	dOpts *detect.Options,
) agent.RuntimeDeps {
	if strings.TrimSpace(targetOS) == "" {
		targetOS = e.resolvedTargetOS(nil)
	}
	deps := agent.RuntimeDeps{
		AppHome:          e.AppHome,
		NpmRegistry:      e.NpmRegistry,
		TargetOS:         targetOS,
		HTTPClient:       httpClient,
		ProxyConfig:      proxyCfg,
		PathStore:        e.userPathStore(),
		MachinePathStore: e.machinePathStore(),
		Runner:           e.Runner,
	}
	if a != nil {
		id := a.Meta().ID
		deps.ConfigHomeOverride = e.configHomeOverrideFor(id)
		if id == codex.AgentID && e.ConfigWriterFn != nil {
			home := deps.ConfigHomeOverride
			if home == "" {
				home = e.CodexHome
			}
			deps.ConfigWriterOverride = e.ConfigWriterFn(home)
		}
	}
	if dOpts != nil {
		deps.LookToolFn = dOpts.LookToolFn
		deps.DetectAppFn = dOpts.DetectAppFn
	}
	return deps
}

func resolveExplicitAgent(flagVal string) string {
	if v := strings.TrimSpace(flagVal); v != "" {
		return strings.ToLower(v)
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_ONBOARD_AGENT")); v != "" {
		return strings.ToLower(v)
	}
	return ""
}

func (e *Engine) agentDisplayName(id string) string {
	if a, ok := e.registry().Get(id); ok && a != nil {
		return a.Meta().DisplayName
	}
	return id
}

func (e *Engine) defaultFallbackHint(defaultID string) string {
	for _, a := range e.registry().List() {
		if a.Meta().ID != defaultID {
			return fmt.Sprintf("未指定 --agent，默认操作 %s（如需操作 %s 请附加 --agent %s）。", defaultID, a.Meta().DisplayName, a.Meta().ID)
		}
	}
	return fmt.Sprintf("未指定 --agent，默认操作 %s。", defaultID)
}

func (e *Engine) lookupAgent(id string) (agent.Adapter, error) {
	norm := strings.ToLower(strings.TrimSpace(id))
	a, ok := e.registry().Get(norm)
	if !ok || a == nil {
		ids := e.registry().IDs()
		supported := strings.Join(ids, "、")
		return nil, &ui.UserError{
			Title: fmt.Sprintf("不支持的 AI 助手：%s", strings.TrimSpace(id)),
			Cause: fmt.Sprintf("当前支持的助手为：%s。", supported),
			Fix: []string{
				fmt.Sprintf("请使用 --agent 指定目标助手（可选：%s）。", strings.Join(ids, " / ")),
				"运行 agent-onboard --help 查看完整用法。",
			},
		}
	}
	return a, nil
}

func (e *Engine) resolveTargetAgent(flagVal string, warnFallback bool) (agent.Adapter, error) {
	if explicit := resolveExplicitAgent(flagVal); explicit != "" {
		return e.lookupAgent(explicit)
	}
	reg := e.registry()
	def := reg.Default()
	if def == nil {
		return nil, errors.New("未注册任何 AI 助手适配器")
	}
	if warnFallback && reg.Len() >= 2 {
		e.UI.Warn(e.defaultFallbackHint(def.Meta().ID))
	}
	return def, nil
}

func (e *Engine) isAgentConfigured(a agent.Adapter) bool {
	if a == nil {
		return false
	}
	deps := e.agentRuntimeDeps(a, nil, nil, e.resolvedTargetOS(nil), nil)
	w, err := a.Config(deps)
	if err != nil || w == nil {
		return false
	}
	cfg, err := w.ReadCurrent()
	if err != nil || cfg == nil {
		return false
	}
	return strings.TrimSpace(cfg.BaseURL) != "" && strings.TrimSpace(cfg.APIKey) != ""
}

func (e *Engine) configuredAgents() []agent.Adapter {
	var out []agent.Adapter
	for _, a := range e.registry().List() {
		if e.isAgentConfigured(a) {
			out = append(out, a)
		}
	}
	return out
}

func (e *Engine) agentBackupDir(a agent.Adapter, st *state.State) string {
	if a == nil {
		return ""
	}
	deps := e.agentRuntimeDeps(a, nil, nil, e.resolvedTargetOS(nil), nil)
	if w, err := a.Config(deps); err == nil && w != nil {
		if bl, ok := w.(config.BackupLocator); ok {
			if dir := strings.TrimSpace(bl.BackupDir()); dir != "" {
				return dir
			}
		}
	}
	if st != nil {
		if ag := st.Agents[a.Meta().ID]; ag != nil && strings.TrimSpace(ag.BackupDir) != "" {
			return strings.TrimSpace(ag.BackupDir)
		}
		if dir := strings.TrimSpace(st.ConfigBackups[a.Meta().ID]); dir != "" {
			return dir
		}
	}
	return ""
}

func (e *Engine) managedInstallDirForAgent(agentID string) string {
	return install.DefaultNpmInstallDir(e.AppHome, agentID)
}

func (e *Engine) discoverManagedAgents(st *state.State) []agent.Adapter {
	var out []agent.Adapter
	for _, a := range e.registry().List() {
		id := a.Meta().ID
		managed := false
		if st != nil {
			if st.Agents[id] != nil {
				managed = true
			}
			if strings.TrimSpace(st.ConfigBackups[id]) != "" {
				managed = true
			}
			if id == codex.AgentID && (st.ManagedCodex || strings.TrimSpace(st.ManagedNpmDir) != "") {
				managed = true
			}
		}
		if !managed {
			if bdir := e.agentBackupDir(a, st); bdir != "" {
				if _, err := os.Stat(filepath.Join(bdir, config.ManifestFile)); err == nil {
					managed = true
				}
			}
		}
		if managed {
			out = append(out, a)
		}
	}
	return out
}

func quickMenuAgentLabel(a agent.Adapter) string {
	if a == nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimSuffix(a.Meta().DisplayName, " CLI"))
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
	shouldCleanOld := !e.cleanedOld
	e.cleanedOld = true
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

	if shouldCleanOld {
		install.CleanupStaleOldBinaries(e.AppHome, e.resolveCurrentExe())
	}

	return fn()
}

// RunDefault handles zero-argument invocation: when double-clicked in an independent
// console on a machine where at least one registered AI agent is already configured,
// it presents a concise numeric quick menu so novices can verify, reconfigure, update,
// export diagnostics, install another agent, or uninstall without typing commands.
// Otherwise it runs the standard onboarding wizard.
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
	if strings.TrimSpace(os.Getenv("AGENT_ONBOARD_AGENT")) != "" {
		return false
	}
	dcCheck := e.DoubleClickCheckFn
	if dcCheck == nil {
		dcCheck = ui.ShouldPauseOnExit
	}
	if !dcCheck() {
		return false
	}
	return len(e.configuredAgents()) > 0
}

func (e *Engine) printQuickMenuReturnHint(hasMulti bool) {
	if hasMulti {
		e.UI.Info("已返回快捷管理菜单（1验活 2改配置 3更新 4卸载 5体检 6诊断包 7装新助手 0退出）。")
		return
	}
	e.UI.Info("已返回快捷管理菜单（1验活 2改配置 3更新 4卸载 5体检 6诊断包 0退出）。")
}

func (e *Engine) runQuickMenu(ctx context.Context) error {
	allAgents := e.registry().List()
	configured := e.configuredAgents()

	var configuredLabels []string
	for _, a := range configured {
		configuredLabels = append(configuredLabels, quickMenuAgentLabel(a))
	}
	subtitle := "版本 " + e.Version + " | 已配置：" + strings.Join(configuredLabels, "、")

	e.UI.Banner("agent-onboard — AI 助手快捷管理菜单", subtitle)
	e.UI.Println("  [1] 发一条消息实测对话是否通畅（verify）")
	e.UI.Println("  [2] 修改接口地址 / API Key / 默认模型（configure）")
	e.UI.Println("  [3] 检查并更新工具到最新版本（update）")
	e.UI.Println("  [4] 还原配置并彻底卸载（uninstall）")
	e.UI.Println("  [5] 重新运行完整环境体检与修复")
	e.UI.Println("  [6] 导出脱敏诊断包（桌面 ZIP，方便发给客服排障）")
	maxChoice := 6
	hasMulti := len(allAgents) >= 2
	if hasMulti {
		maxChoice = 7
		var shortNames []string
		for _, a := range allAgents {
			shortNames = append(shortNames, quickMenuAgentLabel(a))
		}
		e.UI.Printf("  [7] 安装或配置其他 AI 助手（%s）\n", strings.Join(shortNames, " / "))
	}
	e.UI.Println("  [0] 退出")

	invalidAttempts := 0
	for invalidAttempts < 3 {
		choice, err := e.UI.PromptLine(fmt.Sprintf("\n请输入数字编号并按回车（0-%d）：", maxChoice))
		if err != nil {
			return nil
		}
		switch strings.TrimSpace(choice) {
		case "1":
			target, ok, eof := e.pickQuickMenuActionTarget(configured)
			if eof {
				return nil
			}
			if !ok {
				e.printQuickMenuReturnHint(hasMulti)
				continue
			}
			return e.RunVerifyWithOptions(ctx, VerifyOptions{Agent: target.Meta().ID})
		case "2":
			target, ok, eof := e.pickQuickMenuActionTarget(configured)
			if eof {
				return nil
			}
			if !ok {
				e.printQuickMenuReturnHint(hasMulti)
				continue
			}
			return e.RunConfigure(ctx, ConfigureOptions{Agent: target.Meta().ID})
		case "3":
			return e.RunUpdate(ctx, UpdateOptions{})
		case "4":
			st, _ := state.Load(e.AppHome, e.Version)
			targets := e.discoverManagedAgents(st)
			if len(targets) == 0 {
				targets = configured
			}
			if len(targets) <= 1 {
				uOpts := UninstallOptions{}
				if len(targets) == 1 {
					uOpts.Agent = targets[0].Meta().ID
				} else {
					uOpts.All = true
				}
				return e.RunUninstall(ctx, uOpts)
			}
			uOpts, ok, eof := e.promptUninstallScope(targets)
			if eof {
				return nil
			}
			if !ok {
				e.printQuickMenuReturnHint(hasMulti)
				continue
			}
			return e.RunUninstall(ctx, uOpts)
		case "5":
			target, ok, eof := e.pickQuickMenuActionTarget(configured)
			if eof {
				return nil
			}
			if !ok {
				e.printQuickMenuReturnHint(hasMulti)
				continue
			}
			return e.RunOnboarding(ctx, ConfigureOptions{Agent: target.Meta().ID})
		case "6":
			_, err := e.RunDoctorWithOptions(ctx, DoctorOptions{Bundle: true})
			return err
		case "7":
			if !hasMulti {
				invalidAttempts++
				e.UI.Warn(fmt.Sprintf("请输入 0 到 %d 之间的数字编号。", maxChoice))
				continue
			}
			selected, cancelled, err := e.selectAgentForOnboarding(ctx)
			if err != nil {
				return err
			}
			if cancelled {
				return nil
			}
			return e.runOnboardingForAgent(ctx, selected, ConfigureOptions{Agent: selected.Meta().ID}, true)
		case "0", "":
			e.UI.Info("已退出。")
			return nil
		default:
			invalidAttempts++
			e.UI.Warn(fmt.Sprintf("请输入 0 到 %d 之间的数字编号。", maxChoice))
		}
	}
	e.UI.Info("多次输入无效，已退出。")
	return nil
}

func (e *Engine) pickQuickMenuActionTarget(configured []agent.Adapter) (target agent.Adapter, ok bool, eof bool) {
	if len(configured) == 1 {
		return configured[0], true, false
	}
	if len(configured) == 0 {
		return e.registry().Default(), true, false
	}
	var parts []string
	for i, a := range configured {
		parts = append(parts, fmt.Sprintf("[%d] %s", i+1, a.Meta().DisplayName))
	}
	parts = append(parts, "[0] 返回")
	e.UI.Println("\n请选择要操作的助手：" + strings.Join(parts, "   "))
	for attempt := 1; attempt <= 3; attempt++ {
		raw, err := e.UI.PromptLine(fmt.Sprintf("请输入数字编号（0-%d）：", len(configured)))
		if err != nil {
			return nil, false, true
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "0" || trimmed == "" {
			return nil, false, false
		}
		idx, err := strconv.Atoi(trimmed)
		if err == nil && idx >= 1 && idx <= len(configured) {
			return configured[idx-1], true, false
		}
		e.UI.Warn(fmt.Sprintf("请输入 0 到 %d 之间的数字编号。", len(configured)))
	}
	return nil, false, false
}

func (e *Engine) promptUninstallScope(targets []agent.Adapter) (opts UninstallOptions, ok bool, eof bool) {
	allChoice := len(targets) + 1
	var parts []string
	for i, a := range targets {
		parts = append(parts, fmt.Sprintf("[%d] 仅卸载 %s", i+1, a.Meta().DisplayName))
	}
	parts = append(parts, fmt.Sprintf("[%d] 全部还原并彻底卸载", allChoice))
	parts = append(parts, "[0] 返回")
	e.UI.Println("\n请选择要卸载的助手：" + strings.Join(parts, "   "))
	for attempt := 1; attempt <= 3; attempt++ {
		raw, err := e.UI.PromptLine(fmt.Sprintf("请输入数字编号（0-%d）：", allChoice))
		if err != nil {
			return UninstallOptions{}, false, true
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "0" || trimmed == "" {
			return UninstallOptions{}, false, false
		}
		idx, err := strconv.Atoi(trimmed)
		if err == nil {
			if idx >= 1 && idx <= len(targets) {
				return UninstallOptions{Agent: targets[idx-1].Meta().ID}, true, false
			}
			if idx == allChoice {
				return UninstallOptions{All: true}, true, false
			}
		}
		e.UI.Warn(fmt.Sprintf("请输入 0 到 %d 之间的数字编号。", allChoice))
	}
	return UninstallOptions{}, false, false
}

func (e *Engine) quickAgentStatusTag(ctx context.Context, a agent.Adapter) string {
	if e.isAgentConfigured(a) {
		return "已配置"
	}
	lookFn := detect.LookTool
	if e.DetectOpts != nil && e.DetectOpts.LookToolFn != nil {
		lookFn = e.DetectOpts.LookToolFn
	}
	var extraDirs []string
	if dir := e.managedInstallDirForAgent(a.Meta().ID); dir != "" {
		extraDirs = append(extraDirs, dir, filepath.Join(dir, "bin"))
	}
	if _, _, ok := lookFn(ctx, a.Meta().BinaryName, extraDirs, "--version"); ok {
		return "已安装"
	}
	return "未安装"
}

func (e *Engine) selectAgentForOnboarding(ctx context.Context) (selected agent.Adapter, cancelled bool, err error) {
	adapters := e.registry().List()
	if len(adapters) == 0 {
		return nil, false, errors.New("未注册任何 AI 助手适配器")
	}
	if len(adapters) == 1 {
		return adapters[0], false, nil
	}

	e.UI.Banner("agent-onboard — AI 编程助手一键上手工具", "版本 "+e.Version+" | 纯开源 · 免管理员 · 国内镜像直连")
	e.UI.Info("接下来将自动完成：环境体检 → 安装运行环境与所选助手 → 写入配置。")
	e.UI.Info("全程不需要管理员权限、不修改系统目录，API Key 仅保存在本机，绝不上传。")
	e.UI.Println("\n请选择本次要安装或配置的 AI 助手（单选，便携 Node.js 会自动复用）：")
	for i, a := range adapters {
		meta := a.Meta()
		statusTag := e.quickAgentStatusTag(ctx, a)
		e.UI.Printf("  [%d] %-12s （%s）   [%s]\n", i+1, meta.DisplayName, meta.ShortDesc, statusTag)
	}
	e.UI.Println("  [0] 退出")

	for attempt := 1; attempt <= 3; attempt++ {
		raw, promptErr := e.UI.PromptLine(fmt.Sprintf("\n请输入数字编号并按回车（0-%d）：", len(adapters)))
		if promptErr != nil {
			return nil, true, nil
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "0" || trimmed == "" {
			e.UI.Info("已退出。")
			return nil, true, nil
		}
		idx, parseErr := strconv.Atoi(trimmed)
		if parseErr == nil && idx >= 1 && idx <= len(adapters) {
			return adapters[idx-1], false, nil
		}
		e.UI.Warn(fmt.Sprintf("请输入 0 到 %d 之间的数字编号。", len(adapters)))
	}
	e.UI.Info("多次输入无效，已退出。")
	return nil, true, nil
}

// RunOnboarding executes the novice onboarding wizard for the selected AI coding agent.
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
			e.UI.Warn(e.defaultFallbackHint(adapter.Meta().ID))
		} else {
			var cancelled bool
			adapter, cancelled, err = e.selectAgentForOnboarding(ctx)
			if err != nil {
				return err
			}
			if cancelled {
				return nil
			}
			usedSelector = true
		}

		opts.Agent = adapter.Meta().ID
		return e.runOnboardingForAgent(ctx, adapter, opts, usedSelector)
	})
}

func (e *Engine) runOnboardingForAgent(ctx context.Context, adapter agent.Adapter, opts ConfigureOptions, selectorShown bool) error {
	return e.withInstanceLock(func() error {
		meta := adapter.Meta()
		if !selectorShown {
			e.UI.Banner(fmt.Sprintf("agent-onboard — %s 一键上手工具", meta.DisplayName), "版本 "+e.Version+" | 纯开源 · 免管理员 · 国内镜像直连")
			if meta.MinNodeMajor > 0 {
				e.UI.Info(fmt.Sprintf("接下来将自动完成：环境体检 → 安装 Node.js / %s → 写入配置。", meta.DisplayName))
			} else {
				e.UI.Info(fmt.Sprintf("接下来将自动完成：环境体检 → 安装 %s → 写入配置。", meta.DisplayName))
			}
			e.UI.Info("全程不需要管理员权限、不修改系统目录，API Key 仅保存在你自己电脑上，绝不上传或记入日志。")
		} else {
			e.UI.Info(fmt.Sprintf("已选择：%s（%s）", meta.DisplayName, meta.ShortDesc))
		}

		// Step 1: Doctor (strictly scoped to the selected agent)
		e.UI.Step(1, 4, "环境体检（只读检测，不改动任何系统设置）")
		rep, dets, err := e.runDoctorInternal(ctx, DoctorOptions{Agent: meta.ID})
		if err != nil {
			return err
		}

		// Step 2: Install
		e.UI.Step(2, 4, fmt.Sprintf("准备运行环境与 %s（国内镜像直连）", meta.DisplayName))
		rep, det, err := e.runInstallForAgent(ctx, adapter, rep, dets[meta.ID])
		if err != nil {
			return err
		}

		// Step 3: Configure
		step3Title := "配置接口地址与 API Key（免费 /models 校验，不消耗额度）"
		if meta.Protocol == provider.ProtocolAnthropicMessages {
			step3Title = "配置接口地址与 API Key（免费 /v1/messages/count_tokens 校验，不消耗额度）"
		}
		e.UI.Step(3, 4, step3Title)
		cfgOpts := opts
		cfgOpts.Agent = meta.ID
		writeRes, cancelled, err := e.runConfigureInternal(ctx, adapter, cfgOpts)
		if err != nil {
			return err
		}
		if cancelled {
			return nil
		}

		// Step 4: Wrap-up
		e.UI.Step(4, 4, fmt.Sprintf("全部就绪！开始使用你的 %s", meta.DisplayName))
		e.printWrapUpForAgent(adapter, rep, det, writeRes)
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
	rep, _, err := e.runDoctorInternal(ctx, opts)
	return rep, err
}

func (e *Engine) runDoctorInternal(ctx context.Context, opts DoctorOptions) (*detect.Report, map[string]*agent.DetectResult, error) {
	if err := e.ensureDefaults(); err != nil {
		return nil, nil, err
	}

	var targetAdapter agent.Adapter
	if trimmedAgent := strings.TrimSpace(opts.Agent); trimmedAgent != "" {
		a, err := e.lookupAgent(trimmedAgent)
		if err != nil {
			return nil, nil, err
		}
		targetAdapter = a
	}

	mirrorCheckURL := strings.TrimSpace(e.NpmRegistry)
	if mirrorCheckURL == "" {
		mirrorCheckURL = install.DefaultNpmRegistry
	}
	codexHome := e.configHomeOverrideFor(codex.AgentID)
	if codexHome == "" {
		codexHome = e.CodexHome
	}
	exePathFn := e.exePathFunc()
	dOpts := detect.Options{
		AppHome:        e.AppHome,
		CodexHome:      codexHome,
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
			dOpts.CodexHome = codexHome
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

	rep := detect.RunHost(ctx, dOpts)
	rep.Agents = map[string]detect.AgentReport{}
	agentDets := map[string]*agent.DetectResult{}

	// Strict scoping: when opts.Agent is specified (onboarding, install, doctor --agent),
	// only detect and report that target adapter so unrelated warnings/fixes never mislead users.
	adaptersToDetect := e.registry().List()
	if targetAdapter != nil {
		adaptersToDetect = []agent.Adapter{targetAdapter}
	}

	var proxyPtr *netutil.ProxyConfig
	if rep.Proxy.Mode != "" {
		pc := rep.Proxy
		proxyPtr = &pc
	}

	anyInstalled := false
	var extraUnwritable []string
	seenAuditedDir := map[string]struct{}{}
	if rep.EnvAudit.CodexHomeWritable != nil && strings.TrimSpace(dOpts.CodexHome) != "" {
		seenAuditedDir[normalizePathKey(dOpts.CodexHome)] = struct{}{}
	}
	if rep.EnvAudit.AppHomeWritable != nil && strings.TrimSpace(dOpts.AppHome) != "" {
		seenAuditedDir[normalizePathKey(dOpts.AppHome)] = struct{}{}
	}

	for _, a := range adaptersToDetect {
		deps := e.agentRuntimeDeps(a, dOpts.HTTPClient, proxyPtr, rep.OS.GOOS, &dOpts)
		if cfgHome, hErr := a.ConfigHome(deps); hErr == nil && strings.TrimSpace(cfgHome) != "" {
			key := normalizePathKey(cfgHome)
			if _, already := seenAuditedDir[key]; !already {
				seenAuditedDir[key] = struct{}{}
				if writable := detect.ProbeDirWritable(cfgHome); writable != nil && !*writable {
					extraUnwritable = append(extraUnwritable, cfgHome)
				}
			}
		}

		det, err := a.Detect(ctx, deps, rep)
		if err != nil || det == nil {
			continue
		}
		id := a.Meta().ID
		agentDets[id] = det
		rep.Agents[id] = detect.AgentReport{
			AgentID:        id,
			Installed:      det.Installed,
			Version:        det.Version,
			BinaryPath:     det.BinaryPath,
			CompanionFound: det.CompanionFound,
			CompanionPath:  det.CompanionPath,
			Configured:     det.Configured,
		}
		if det.Installed {
			anyInstalled = true
		}
		rep.Items = append(rep.Items, det.CheckItems...)

		// Maintain 100% backward compatibility for top-level Codex fields in doctor --json.
		if id == codex.AgentID {
			rep.CodexCLIFound = det.Installed
			rep.CodexCLIVersion = det.Version
			rep.CodexCLIPath = det.BinaryPath
			rep.CodexAppFound = det.CompanionFound
			rep.CodexAppPath = det.CompanionPath
		}
	}

	if len(extraUnwritable) > 0 {
		joined := strings.Join(extraUnwritable, "、")
		rep.Items = append(rep.Items, detect.CheckItem{
			Name:     "目录写入权限",
			Status:   detect.StatusFail,
			Detail:   fmt.Sprintf("以下目录无写入权限：%s", joined),
			Fix:      fmt.Sprintf("请检查目录写权限或安全软件（如 Windows 受控文件夹访问）是否阻止写入：%s", joined),
			Blocking: true,
		})
	}

	// Promote mirror reachability failure (and TLS clock skew) to blocking only when
	// installation actually requires downloading Node.js (if MinNodeMajor > 0) or the target agent CLI.
	needsInstall := false
	if targetAdapter != nil {
		minNode := targetAdapter.Meta().MinNodeMajor
		needsNode := minNode > 0 && (!rep.NodeFound || rep.NodeMajor < minNode)
		det := agentDets[targetAdapter.Meta().ID]
		needsInstall = needsNode || det == nil || !det.Installed || det.NeedsInstall
	} else {
		maxMinNode := 0
		for _, a := range adaptersToDetect {
			if m := a.Meta().MinNodeMajor; m > maxMinNode {
				maxMinNode = m
			}
		}
		needsNode := maxMinNode > 0 && (!rep.NodeFound || rep.NodeMajor < maxMinNode)
		needsInstall = needsNode || !anyInstalled
	}
	if needsInstall {
		rep.PromoteMirrorFailureBlocking()
	}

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
		agentHomes, deniedFiles, excludedDirs := e.collectBundleSecurityRules()
		bundleRes, bundleErr := diagbundle.Create(diagbundle.Options{
			AppHome:           e.AppHome,
			CodexHome:         codexHome,
			AgentHomes:        agentHomes,
			ExtraDeniedFiles:  deniedFiles,
			ExtraExcludedDirs: excludedDirs,
			Version:           e.Version,
			Report:            env,
			OutputPath:        bundleOut,
			Secrets:           e.UI.Secrets(),
			NowFn:             e.NowFn,
			DesktopDirFn:      e.DesktopDirFn,
			UserHomeDirFn:     e.BundleUserHomeDirFn,
			CwdFn:             e.BundleCwdFn,
			TempDirFn:         e.BundleTempDirFn,
		})
		if bundleErr != nil {
			var ue *ui.UserError
			if errors.As(bundleErr, &ue) {
				return rep, agentDets, bundleErr
			}
			return rep, agentDets, &ui.UserError{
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
		raw, err := json.Marshal(env)
		if err != nil {
			return rep, agentDets, err
		}
		scrubbed, _, err := ui.ScrubJSONBytes(raw, true, e.UI.Secrets()...)
		if err != nil {
			return rep, agentDets, err
		}
		if _, err := e.UI.Out.Write(scrubbed); err != nil {
			return rep, agentDets, err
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
		return rep, agentDets, &ui.UserError{
			Title:    "当前电脑环境暂不满足自动安装条件，已安全退出",
			Cause:    strings.Join(causes, "；"),
			Fix:      fixes,
			DocURL:   "https://github.com/dingjiai/agent-onboard#v1-scope-windows",
			ExitCode: ui.ExitEnvBlocked,
		}
	}
	return rep, agentDets, nil
}

func normalizePathKey(p string) string {
	clean := filepath.Clean(strings.TrimSpace(p))
	if runtime.GOOS == "windows" {
		return strings.ToLower(clean)
	}
	return clean
}

func (e *Engine) collectBundleSecurityRules() (homes, deniedFiles, excludedDirs []string) {
	seenHome := map[string]struct{}{}
	seenDenied := map[string]struct{}{}
	seenExcluded := map[string]struct{}{}

	addUnique := func(dst *[]string, seen map[string]struct{}, val string) {
		trimmed := strings.TrimSpace(val)
		if trimmed == "" {
			return
		}
		key := strings.ToLower(trimmed)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		*dst = append(*dst, trimmed)
	}

	addUnique(&homes, seenHome, e.configHomeOverrideFor(codex.AgentID))
	for _, a := range e.registry().List() {
		meta := a.Meta()
		deps := e.agentRuntimeDeps(a, nil, nil, e.resolvedTargetOS(nil), nil)
		if home, err := a.ConfigHome(deps); err == nil {
			addUnique(&homes, seenHome, home)
		}
		for _, f := range meta.SensitiveFileNames {
			addUnique(&deniedFiles, seenDenied, f)
		}
		for _, d := range meta.ExcludedDirNames {
			addUnique(&excludedDirs, seenExcluded, d)
		}
	}
	return homes, deniedFiles, excludedDirs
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

// RunInstall detects missing components and installs portable Node LTS and the default agent CLI.
func (e *Engine) RunInstall(ctx context.Context) (*detect.Report, error) {
	return e.RunInstallWithOptions(ctx, InstallOptions{})
}

// RunInstallWithOptions detects missing components and installs portable Node LTS (if required) and the selected agent CLI.
func (e *Engine) RunInstallWithOptions(ctx context.Context, opts InstallOptions) (*detect.Report, error) {
	var rep *detect.Report
	err := e.withInstanceLock(func() error {
		adapter, err := e.resolveTargetAgent(opts.Agent, true)
		if err != nil {
			return err
		}
		var dets map[string]*agent.DetectResult
		rep, dets, err = e.runDoctorInternal(ctx, DoctorOptions{Agent: adapter.Meta().ID})
		if err != nil {
			return err
		}
		rep, _, err = e.runInstallForAgent(ctx, adapter, rep, dets[adapter.Meta().ID])
		return err
	})
	return rep, err
}

func (e *Engine) runInstallForAgent(
	ctx context.Context,
	adapter agent.Adapter,
	rep *detect.Report,
	det *agent.DetectResult,
) (*detect.Report, *agent.DetectResult, error) {
	st, err := state.Load(e.AppHome, e.Version)
	if err != nil {
		if errors.Is(err, state.ErrCorruptState) {
			statePath := filepath.Join(e.AppHome, "state.json")
			corruptPath := filepath.Join(e.AppHome, "state.json.corrupt")
			_ = state.ReplaceFile(statePath, corruptPath)
			e.UI.Warn("检测到状态文件 state.json 已损坏，已备份为 state.json.corrupt 并按磁盘现状重建托管状态。")
			st = state.FallbackFromDisk(e.AppHome, e.Version, e.registry().IDs())
		} else {
			return rep, det, err
		}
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

	// Self-install agent-onboard.exe into %LOCALAPPDATA%\agent-onboard\bin and register PATH.
	if targetOS == "windows" {
		var selfErr error
		if explicitExe := strings.TrimSpace(e.SelfExePath); explicitExe != "" {
			selfErr = install.EnsureSelfInstalledExplicit(e.AppHome, explicitExe, st, userStore)
		} else if curExe := e.resolveCurrentExe(); curExe != "" {
			selfErr = install.EnsureSelfInstalled(e.AppHome, curExe, st, userStore)
		}
		if selfErr != nil {
			return rep, det, selfErr
		}
		if err := state.Save(e.AppHome, st); err != nil {
			return rep, det, err
		}
	}

	minNode := meta.MinNodeMajor
	managedNodeDir := filepath.Join(e.AppHome, "node")
	managedAgentDir := e.managedInstallDirForAgent(meta.ID)
	usingManagedNode := false

	// Only check, install, recover, or bind portable Node.js when the adapter actually depends on Node (MinNodeMajor > 0).
	if minNode > 0 {
		if !rep.NodeFound || rep.NodeMajor < minNode {
			e.UI.Info("正在从国内镜像下载并安装便携版 Node.js LTS（免管理员权限）...")
			lastPct := -1
			nodeInst := &install.NodeInstaller{
				AppHome:       e.AppHome,
				State:         st,
				UsedByAgent:   meta.ID,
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
				return rep, det, err
			}
			usingManagedNode = true
			st.AddRuntimeUser("node", meta.ID)
			if err := state.Save(e.AppHome, st); err != nil {
				return rep, det, err
			}
			e.UI.OK("便携版 Node.js 安装并校验通过：" + st.ManagedNodeVer)
			if shadow, shadowed := install.CheckPathShadowingWithStores("node", st.ManagedNodeDir, machineStore, userStore); shadowed {
				e.UI.Warn(fmt.Sprintf("检测到系统 PATH 中存在优先级更高的旧版 node（%s），若新终端中版本未切换，可调整系统环境变量顺序。", shadow))
			}
			rep.NodeFound = true
			rep.NodeVersion = st.ManagedNodeVer
			rep.NodeMajor = detect.ParseNodeMajor(st.ManagedNodeVer)
			nodeBin := "node"
			if targetOS == "windows" {
				nodeBin = "node.exe"
			}
			rep.NodePath = filepath.Join(st.ManagedNodeDir, nodeBin)
		} else {
			// Recover PATH/state and register shared runtime user if rep.NodeFound matched AppHome\node.
			if isInsideDir(rep.NodePath, managedNodeDir) {
				usingManagedNode = true
				added, addErr := install.AddUserPathEntries(userStore, []string{managedNodeDir})
				if addErr != nil {
					return rep, det, &ui.UserError{
						Title: "恢复托管 Node.js 用户 PATH 失败",
						Cause: addErr.Error(),
						Fix:   []string{"请手动将目录加入当前用户 PATH：" + managedNodeDir},
						Err:   addErr,
					}
				}
				rt := st.EnsureRuntime("node")
				rt.InstallDir = managedNodeDir
				if rt.Version == "" {
					rt.Version = rep.NodeVersion
				}
				st.ManagedNodeDir = managedNodeDir
				if st.ManagedNodeVer == "" {
					st.ManagedNodeVer = rep.NodeVersion
				}
				st.AddRuntimePathEntry("node", managedNodeDir)
				st.AddRuntimeUser("node", meta.ID)
				for _, p := range added {
					st.AddPathEntry(p)
				}
				if err := state.Save(e.AppHome, st); err != nil {
					return rep, det, err
				}
				if shadow, shadowed := install.CheckPathShadowingWithStores("node", managedNodeDir, machineStore, userStore); shadowed {
					e.UI.Warn(fmt.Sprintf("检测到系统 PATH 中存在优先级更高的旧版 node（%s），若新终端中版本未切换，可调整系统环境变量顺序。", shadow))
				}
			}
			e.UI.OK("复用本机已有的 Node.js：" + rep.NodeVersion)
		}
	}

	var proxyPtr *netutil.ProxyConfig
	if proxyCfg.Mode != "" || proxyCfg.HTTPProxy != "" || proxyCfg.HTTPSProxy != "" {
		pc := proxyCfg
		proxyPtr = &pc
	}
	deps := e.agentRuntimeDeps(adapter, dlClient, proxyPtr, targetOS, nil)
	if det == nil {
		det = &agent.DetectResult{AgentID: meta.ID, NeedsInstall: true}
	}

	if !det.Installed || det.NeedsInstall {
		e.UI.Info(fmt.Sprintf("正在通过国内 npm 镜像安装 %s...", meta.DisplayName))
		if err := adapter.Install(ctx, deps, det, st); err != nil {
			return rep, det, err
		}
		ag := st.EnsureAgent(meta.ID)
		if ag.ConfigHome == "" {
			if cfgHome, hErr := adapter.ConfigHome(deps); hErr == nil && cfgHome != "" {
				ag.ConfigHome = cfgHome
			}
		}
		if usingManagedNode {
			st.AddRuntimeUser("node", meta.ID)
		}
		st.MarkAgentStep(meta.ID, "install")
		if err := state.Save(e.AppHome, st); err != nil {
			return rep, det, err
		}
		e.UI.OK(meta.DisplayName + " 安装并自检通过")

		expectedBinDir := ag.InstallDir
		if expectedBinDir == "" {
			expectedBinDir = managedAgentDir
		}
		if targetOS != "windows" && expectedBinDir != "" {
			expectedBinDir = filepath.Join(expectedBinDir, "bin")
		}
		if shadow, shadowed := install.CheckPathShadowingWithStores(meta.BinaryName, expectedBinDir, machineStore, userStore); shadowed {
			e.UI.Warn(fmt.Sprintf("检测到 PATH 中存在优先级更高的同名 %s（%s），新开终端若未命中刚安装的版本，请检查系统 PATH 顺序。", meta.BinaryName, shadow))
		}
		det.Installed = true
		det.NeedsInstall = false
		if rep.Agents != nil {
			ar := rep.Agents[meta.ID]
			ar.AgentID = meta.ID
			ar.Installed = true
			rep.Agents[meta.ID] = ar
		}
		if meta.ID == codex.AgentID {
			rep.CodexCLIFound = true
		}
	} else {
		if managedAgentDir != "" && isInsideDir(det.BinaryPath, managedAgentDir) {
			binDir := managedAgentDir
			if targetOS != "windows" {
				binDir = filepath.Join(managedAgentDir, "bin")
			}
			if targetOS == "windows" {
				_ = state.RemoveAllWithRetry(filepath.Join(managedAgentDir, meta.BinaryName+".ps1"))
				nodeDir := st.ManagedNodeDir
				if nodeDir == "" && st.Runtimes["node"] != nil {
					nodeDir = st.Runtimes["node"].InstallDir
				}
				if strings.TrimSpace(nodeDir) != "" {
					cmdPath := filepath.Join(managedAgentDir, meta.BinaryName+".cmd")
					if err := install.PinNpmCmdToManagedNode(cmdPath, nodeDir); err != nil {
						return rep, det, &ui.UserError{
							Title: fmt.Sprintf("加固 %s 启动脚本失败", meta.DisplayName),
							Cause: err.Error(),
							Fix:   []string{"请检查安全软件是否锁定了目录：" + managedAgentDir},
							Err:   err,
						}
					}
				}
			}
			added, addErr := install.AddUserPathEntries(userStore, []string{binDir})
			if addErr != nil {
				return rep, det, addErr
			}
			ag := st.EnsureAgent(meta.ID)
			ag.InstallKind = state.InstallKindNpm
			ag.ManagedInstall = true
			ag.InstallDir = managedAgentDir
			if ag.ConfigHome == "" {
				if cfgHome, hErr := adapter.ConfigHome(deps); hErr == nil && cfgHome != "" {
					ag.ConfigHome = cfgHome
				}
			}
			st.AddAgentPathEntry(meta.ID, binDir)
			if usingManagedNode {
				st.AddRuntimeUser("node", meta.ID)
			}
			if meta.ID == codex.AgentID {
				st.ManagedNpmDir = managedAgentDir
				st.ManagedCodex = true
			}
			for _, p := range added {
				st.AddPathEntry(p)
			}
			if err := state.Save(e.AppHome, st); err != nil {
				return rep, det, err
			}
			if shadow, shadowed := install.CheckPathShadowingWithStores(meta.BinaryName, binDir, machineStore, userStore); shadowed {
				e.UI.Warn(fmt.Sprintf("检测到 PATH 中存在优先级更高的同名 %s（%s），新开终端若未命中刚安装的版本，请检查系统 PATH 顺序。", meta.BinaryName, shadow))
			}
		}
		e.UI.OK(fmt.Sprintf("本机已安装 %s：%s", meta.DisplayName, det.Version))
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
// auto-selects the model, backs up existing agent config, previews safe out-of-box defaults,
// and writes the merged files.
func (e *Engine) RunConfigure(ctx context.Context, opts ConfigureOptions) error {
	return e.withInstanceLock(func() error {
		adapter, err := e.resolveTargetAgent(opts.Agent, true)
		if err != nil {
			return err
		}
		_, _, err = e.runConfigureInternal(ctx, adapter, opts)
		return err
	})
}

func (e *Engine) runConfigureInternal(
	ctx context.Context,
	adapter agent.Adapter,
	opts ConfigureOptions,
) (writeRes *config.WriteResult, cancelled bool, err error) {
	meta := adapter.Meta()
	targetOS := e.resolvedTargetOS(nil)

	proxyCfg := e.resolveProxy(ctx)
	probeClient := e.httpClientFor(15*time.Second, proxyCfg)
	var proxyPtr *netutil.ProxyConfig
	if proxyCfg.Mode != "" || proxyCfg.HTTPProxy != "" || proxyCfg.HTTPSProxy != "" {
		pc := proxyCfg
		proxyPtr = &pc
	}
	deps := e.agentRuntimeDeps(adapter, probeClient, proxyPtr, targetOS, nil)

	writer, err := adapter.Config(deps)
	if err != nil {
		return nil, false, err
	}

	if opts.Restore {
		if !opts.Yes {
			ok, err := e.UI.Confirm(fmt.Sprintf("确认将 %s 配置还原到首次写入前的备份？(y/N): ", meta.DisplayName))
			if err != nil {
				return nil, false, err
			}
			if !ok {
				e.UI.Info("已取消还原。")
				return nil, true, nil
			}
		}
		if err := writer.Restore(config.RestoreOptions{Force: opts.Force}); err != nil {
			return nil, false, err
		}
		// Clean up backup pointers in state.json so discoverManagedAgents stays accurate after restore.
		if st, stErr := state.Load(e.AppHome, e.Version); stErr == nil {
			changed := false
			if st.ConfigBackups != nil {
				if _, exists := st.ConfigBackups[meta.ID]; exists {
					delete(st.ConfigBackups, meta.ID)
					changed = true
				}
			}
			if ag := st.Agents[meta.ID]; ag != nil {
				if ag.BackupDir != "" {
					ag.BackupDir = ""
					changed = true
				}
				if !ag.ManagedInstall && strings.TrimSpace(ag.InstallDir) == "" && len(ag.PathEntries) == 0 {
					delete(st.Agents, meta.ID)
					changed = true
				}
			}
			if changed {
				_ = state.Save(e.AppHome, st)
			}
		}
		e.UI.OK(fmt.Sprintf("%s 配置已成功还原至备份版本。", meta.DisplayName))
		return nil, false, nil
	}

	// Ensure provider registry hook stays wired (empty by design).
	_ = (provider.EmbeddedRegistry{}).List()

	e.emitProxyNoticeOnce(proxyCfg)

	e.UI.Info(fmt.Sprintf("说明：API Key 相当于你使用 AI 服务的账号密码，只会写入你本机的 %s 配置目录，绝不上传。", meta.DisplayName))
	if meta.Protocol == provider.ProtocolAnthropicMessages {
		e.UI.Info("本工具默认只调用免费 /v1/messages/count_tokens 接口校验 Key，不会主动产生对话费用。")
	} else {
		e.UI.Info("本工具默认只调用免费模型列表接口校验 Key 并自动选模，不会主动产生对话费用。")
	}

	rawBase := strings.TrimSpace(opts.BaseURL)
	if rawBase == "" {
		rawBase = strings.TrimSpace(os.Getenv("AGENT_ONBOARD_BASE_URL"))
	}
	rawKey := strings.TrimSpace(os.Getenv("AGENT_ONBOARD_API_KEY"))

	basePrompt := "请输入 API 接口地址（BaseURL，例如 https://api.example.com/v1）："
	if meta.Protocol == provider.ProtocolAnthropicMessages {
		basePrompt = "请输入 API 接口地址（BaseURL，例如 https://api.example.com）："
	}

	fallbackModel, _ := adapter.SelectModel(nil)
	var (
		probeRes *provider.ModelsResult
		apiKey   string
	)
	for attempt := 1; attempt <= 3; attempt++ {
		if rawBase == "" {
			var pErr error
			rawBase, pErr = e.UI.PromptLine(basePrompt)
			if pErr != nil {
				return nil, false, pErr
			}
		}
		if rawKey == "" {
			var pErr error
			rawKey, pErr = e.UI.PromptSecret("请粘贴你的 API Key（输入时已关闭回显，回车确认）：")
			if pErr != nil {
				return nil, false, pErr
			}
		}

		normKey, kErr := provider.NormalizeKey(rawKey)
		if kErr != nil {
			if !e.UI.IsTTY() || attempt == 3 {
				return nil, false, kErr
			}
			ui.RenderError(e.UI.Err, kErr)
			rawKey = ""
			continue
		}
		e.UI.RegisterSecret(normKey)
		apiKey = normKey

		if meta.Protocol == provider.ProtocolAnthropicMessages {
			e.UI.Info("正在通过免费 /v1/messages/count_tokens 接口验证 API Key...")
		} else {
			e.UI.Info("正在通过免费 /models 接口验证 API Key 并自动挑选默认模型...")
		}
		res, pErr := provider.ProbeModelsWithOptions(ctx, probeClient, provider.ProbeModelsOptions{
			Protocol:       meta.Protocol,
			BaseURL:        rawBase,
			APIKey:         apiKey,
			RequestedModel: strings.TrimSpace(opts.Model),
			SelectModel: func(models []string) string {
				picked, isFallback := adapter.SelectModel(models)
				if isFallback {
					return ""
				}
				return picked
			},
			FallbackModel: fallbackModel,
			ProxyConfig:   &proxyCfg,
		})
		if pErr != nil {
			if !e.UI.IsTTY() || attempt == 3 {
				return nil, false, pErr
			}
			ui.RenderError(e.UI.Err, pErr, apiKey)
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
	verifyCmd := "agent-onboard verify"
	if def := e.registry().Default(); def != nil && meta.ID != def.Meta().ID {
		verifyCmd = "agent-onboard verify --agent " + meta.ID
	}
	if meta.Protocol == provider.ProtocolAnthropicMessages {
		if probeRes.ModelsEndpointAvailable {
			e.UI.OK(fmt.Sprintf("Key 验证通过（免费 /v1/messages/count_tokens 校验），已为你使用默认模型：%s（后续随时可改）。", selectedModel))
		} else {
			e.UI.Warn(fmt.Sprintf("该接口未开放 /v1/messages/count_tokens（404/405），已使用默认模型 %s；配置完成后可运行 %s 实测。", selectedModel, verifyCmd))
		}
	} else if probeRes.ModelsEndpointAvailable {
		e.UI.OK(fmt.Sprintf("Key 验证通过（共检测到 %d 个可用模型），已自动为你选择默认模型：%s（后续随时可改）。", len(probeRes.Models), selectedModel))
	} else {
		e.UI.Warn(fmt.Sprintf("该接口未开放 /models 列表（404），已使用默认模型 %s；配置完成后可运行 %s 实测。", selectedModel, verifyCmd))
	}

	var previews []config.DefaultPreview
	if dp, ok := writer.(config.DefaultsPreviewer); ok {
		p, pErr := dp.PreviewDefaults(targetOS)
		if pErr != nil {
			return nil, false, pErr
		}
		previews = p
	}

	e.UI.Printf("\n即将写入以下 %s 配置（写前自动备份原配置）：\n", meta.DisplayName)
	e.UI.Printf("  • 目标文件：%s\n", strings.Join(writer.TargetPaths(), ", "))
	e.UI.Printf("  • 接口地址：%s\n", probeRes.ResolvedBaseURL)
	e.UI.Printf("  • API Key ：%s\n", ui.MaskSecret(apiKey))
	e.UI.Printf("  • 默认模型：%s\n", selectedModel)
	for _, p := range previews {
		if label := strings.TrimSpace(p.Label); label != "" {
			e.UI.Printf("  • 开箱优化：%s\n", label)
		}
	}

	if !opts.Yes {
		ok, cErr := e.UI.Confirm("\n确认写入配置？输入 y 继续，其他键取消：")
		if cErr != nil {
			return nil, false, cErr
		}
		if !ok {
			e.UI.Info("已取消写入，未对本机配置做任何修改。")
			return nil, true, nil
		}
	}

	writeRes, err = writer.Write(config.WriteOptions{
		BaseURL:  probeRes.ResolvedBaseURL,
		APIKey:   apiKey,
		Model:    selectedModel,
		TargetOS: targetOS,
	})
	if err != nil {
		return nil, false, err
	}
	for _, w := range writeRes.Warnings {
		if trimmed := strings.TrimSpace(w); trimmed != "" {
			e.UI.Warn(trimmed)
		}
	}

	st, stErr := state.Load(e.AppHome, e.Version)
	if stErr == nil {
		ag := st.EnsureAgent(meta.ID)
		if cfgHome, hErr := adapter.ConfigHome(deps); hErr == nil && cfgHome != "" {
			ag.ConfigHome = cfgHome
		}
		if writeRes.BackupDir != "" {
			ag.BackupDir = writeRes.BackupDir
			st.ConfigBackups[meta.ID] = writeRes.BackupDir
		}
		st.MarkAgentStep(meta.ID, "configure")
		st.MarkStep("configure")
		_ = state.Save(e.AppHome, st)
	}

	e.UI.OK("配置写入完成！备份保存在：" + writeRes.BackupDir)
	return writeRes, false, nil
}

// RunVerify explicitly sends a minimal live probe using the default agent's saved configuration.
func (e *Engine) RunVerify(ctx context.Context) error {
	return e.RunVerifyWithOptions(ctx, VerifyOptions{})
}

// RunVerifyWithOptions explicitly sends a minimal live probe using the selected agent's saved configuration.
func (e *Engine) RunVerifyWithOptions(ctx context.Context, opts VerifyOptions) error {
	if err := e.ensureDefaults(); err != nil {
		return err
	}
	adapter, err := e.resolveTargetAgent(opts.Agent, true)
	if err != nil {
		return err
	}

	proxyCfg := e.resolveProxy(ctx)
	verifyClient := e.httpClientFor(30*time.Second, proxyCfg)
	var proxyPtr *netutil.ProxyConfig
	if proxyCfg.Mode != "" || proxyCfg.HTTPProxy != "" || proxyCfg.HTTPSProxy != "" {
		pc := proxyCfg
		proxyPtr = &pc
	}
	deps := e.agentRuntimeDeps(adapter, verifyClient, proxyPtr, e.resolvedTargetOS(nil), nil)

	writer, err := adapter.Config(deps)
	if err != nil {
		return err
	}
	cfg, err := writer.ReadCurrent()
	if err != nil {
		return err
	}
	e.UI.RegisterSecret(cfg.APIKey)
	e.emitProxyNoticeOnce(proxyCfg)

	e.UI.Info(fmt.Sprintf("即将对 %s（模型：%s）发送一次极小额真实对话请求（会产生极少正常调用费用）...", cfg.BaseURL, cfg.Model))
	res, err := adapter.Verify(ctx, deps, cfg)
	if err != nil {
		return err
	}

	e.UI.OK(fmt.Sprintf("真实验活通过！（耗时 %dms）", res.Latency.Milliseconds()))
	e.UI.Printf("  模型回复：%s\n", res.ReplyText)
	return nil
}

// RunUninstall restores agent configuration backups and cleans up managed Node/CLI/PATH/bin entries.
// Supports single-agent uninstall (--agent <id>) with shared runtime reference-count GC and
// full zero-trace teardown (--all). Fails closed when >=2 agents are managed and neither
// --agent nor --all is specified in non-interactive or --yes mode, and runs two-phase
// cross-agent restore pre-checks before mutating any configuration file or binary.
func (e *Engine) RunUninstall(ctx context.Context, opts UninstallOptions) error {
	uninstalled := false
	err := e.withInstanceLock(func() error {
		if opts.All && strings.TrimSpace(opts.Agent) != "" {
			return &ui.UserError{
				Title: "参数冲突：--agent 与 --all 不能同时使用",
				Cause: "不能同时指定单个助手和全部卸载。",
				Fix: []string{
					fmt.Sprintf("仅卸载单个助手：agent-onboard uninstall --agent %s", e.defaultAgentIDForHint()),
					"全部还原并彻底卸载：agent-onboard uninstall --all",
				},
			}
		}

		explicit := ""
		if !opts.All {
			explicit = resolveExplicitAgent(opts.Agent)
		}

		var singleAdapter agent.Adapter
		if explicit != "" {
			a, err := e.lookupAgent(explicit)
			if err != nil {
				return err
			}
			singleAdapter = a
		}

		st, err := state.Load(e.AppHome, e.Version)
		if err != nil {
			if errors.Is(err, state.ErrCorruptState) {
				e.UI.Warn("检测到状态文件 state.json 已损坏，已按磁盘现状回退重建卸载范围。")
				st = state.FallbackFromDisk(e.AppHome, e.Version, e.registry().IDs())
			} else {
				return err
			}
		}

		managed := e.discoverManagedAgents(st)
		uninstallAll := opts.All
		var targetAdapters []agent.Adapter

		switch {
		case uninstallAll:
			targetAdapters = e.registry().List()
		case singleAdapter != nil:
			targetAdapters = []agent.Adapter{singleAdapter}
		case len(managed) >= 2:
			// Fail-Closed when >=2 agents are managed and neither --agent nor --all is given.
			if opts.Yes || !e.UI.IsTTY() {
				var names []string
				var examples []string
				for _, a := range managed {
					names = append(names, a.Meta().DisplayName)
					examples = append(examples, "--agent "+a.Meta().ID+" --yes")
				}
				return &ui.UserError{
					Title: "检测到本机已托管多个 AI 助手，已拒绝模糊卸载",
					Cause: fmt.Sprintf("当前本机同时托管了 %s；为防止误删其他助手的配置或共享运行环境，--yes 非交互模式下必须明确指定卸载范围。", strings.Join(names, "、")),
					Fix: []string{
						fmt.Sprintf("仅卸载单个助手：agent-onboard uninstall %s", strings.Join(examples, "（或 ")+strings.Repeat("）", len(examples)-1)),
						"全部还原并彻底卸载：agent-onboard uninstall --all --yes",
					},
					ExitCode: ui.ExitGeneral,
				}
			}
			pickedOpts, ok, _ := e.promptUninstallScope(managed)
			if !ok {
				e.UI.Info("已取消卸载。")
				return nil
			}
			if pickedOpts.All {
				uninstallAll = true
				targetAdapters = e.registry().List()
			} else {
				a, lErr := e.lookupAgent(pickedOpts.Agent)
				if lErr != nil {
					return lErr
				}
				singleAdapter = a
				explicit = a.Meta().ID
				targetAdapters = []agent.Adapter{a}
			}
		case len(managed) == 1:
			singleAdapter = managed[0]
			explicit = singleAdapter.Meta().ID
			targetAdapters = []agent.Adapter{singleAdapter}
		default:
			uninstallAll = true
			targetAdapters = e.registry().List()
		}

		otherManaged := 0
		if !uninstallAll && singleAdapter != nil {
			for _, a := range managed {
				if a.Meta().ID != singleAdapter.Meta().ID {
					otherManaged++
				}
			}
		}

		if !opts.Yes {
			confirmPrompt := "将还原配置备份并移除由 agent-onboard 安装的便携 Node/CLI 与用户 PATH，确认继续？(y/N): "
			if !uninstallAll && singleAdapter != nil && otherManaged > 0 {
				if sharedNodeWillStay(st, singleAdapter.Meta().ID) {
					confirmPrompt = fmt.Sprintf("将还原 %s 配置备份并移除其托管 CLI 与独占 PATH（共享的便携 Node.js 因另一个助手仍在使用，将自动保留），确认继续？(y/N): ", singleAdapter.Meta().DisplayName)
				} else {
					confirmPrompt = fmt.Sprintf("将还原 %s 配置备份并移除其托管 CLI 与独占 PATH，确认继续？(y/N): ", singleAdapter.Meta().DisplayName)
				}
			}
			ok, cErr := e.UI.Confirm(confirmPrompt)
			if cErr != nil {
				return cErr
			}
			if !ok {
				e.UI.Info("已取消卸载。")
				return nil
			}
		}

		// Phase 1: Two-phase cross-agent config restore pre-check BEFORE mutating any config file,
		// backup directory, binary, runtime, PATH entry, log, or state.json.
		type restoreTarget struct {
			adapter   agent.Adapter
			writer    config.Writer
			backupDir string
		}
		var toRestore []restoreTarget
		for _, a := range targetAdapters {
			deps := e.agentRuntimeDeps(a, nil, nil, e.resolvedTargetOS(nil), nil)
			w, wErr := a.Config(deps)
			if wErr != nil || w == nil {
				continue
			}
			bdir := e.agentBackupDir(a, st)
			if bdir == "" {
				continue
			}
			if _, statErr := os.Stat(filepath.Join(bdir, config.ManifestFile)); statErr == nil {
				toRestore = append(toRestore, restoreTarget{
					adapter:   a,
					writer:    w,
					backupDir: bdir,
				})
			}
		}

		type plannedRestore struct {
			adapter agent.Adapter
			execFn  func() error
		}
		var (
			planned   []plannedRestore
			fallbacks []restoreTarget
		)
		restoreOpts := config.RestoreOptions{Force: opts.Force}
		for _, item := range toRestore {
			if planner, ok := item.writer.(config.RestorePlanner); ok {
				execFn, pErr := planner.PlanRestore(restoreOpts)
				if pErr != nil {
					return pErr
				}
				planned = append(planned, plannedRestore{
					adapter: item.adapter,
					execFn:  execFn,
				})
			} else {
				fallbacks = append(fallbacks, item)
			}
		}

		for _, item := range planned {
			if item.execFn != nil {
				if rErr := item.execFn(); rErr != nil {
					return rErr
				}
			}
			e.UI.OK(fmt.Sprintf("已还原 %s 配置文件至安装前状态。", item.adapter.Meta().DisplayName))
		}
		for _, item := range fallbacks {
			if rErr := item.writer.Restore(restoreOpts); rErr != nil {
				return rErr
			}
			e.UI.OK(fmt.Sprintf("已还原 %s 配置文件至安装前状态。", item.adapter.Meta().DisplayName))
		}

		installOpts := install.UninstallOptions{
			PathStore:          e.PathStore,
			CurrentExe:         e.resolveCurrentExe(),
			DeferredSelfDelete: e.DeferredSelfDeleteFn,
		}

		// Phase 2: Clean up binaries, shared runtimes (with UsedBy GC), user PATH, and state.
		if uninstallAll {
			// Close any open diagnostic log file handle before removing %LOCALAPPDATA%\agent-onboard\logs on Windows.
			e.UI.CloseLogger()
			if err := install.CleanUninstallWithOptions(ctx, e.AppHome, st, installOpts); err != nil {
				return err
			}
			uninstalled = true
			e.UI.OK("卸载完成：已清理 agent-onboard 托管的全部工具与用户级 PATH。")
			return nil
		}

		willFullTeardown := !hasOtherAgentInState(st, explicit)
		if willFullTeardown {
			e.UI.CloseLogger()
		}
		fullTeardown, err := install.UninstallAgent(ctx, e.AppHome, explicit, st, installOpts)
		if err != nil {
			return err
		}
		if fullTeardown {
			uninstalled = true
			e.UI.OK("卸载完成：已清理 agent-onboard 托管的工具与用户级 PATH。")
			return nil
		}

		if rt := st.Runtimes["node"]; rt != nil && len(rt.UsedBy) > 0 {
			usedByNames := make([]string, 0, len(rt.UsedBy))
			for _, id := range rt.UsedBy {
				usedByNames = append(usedByNames, e.agentDisplayName(id))
			}
			e.UI.OK(fmt.Sprintf("已卸载 %s（共享的便携 Node.js 因 %s 仍在使用，已自动保留）。", singleAdapter.Meta().DisplayName, strings.Join(usedByNames, "、")))
		} else {
			e.UI.OK(fmt.Sprintf("已卸载 %s 并清理其独占用户级 PATH。", singleAdapter.Meta().DisplayName))
		}
		return nil
	})
	if err == nil && uninstalled && runtime.GOOS != "windows" {
		// On Unix, releasing the flock above deletes .agent-onboard.lock so appHome can now be removed if empty.
		_ = os.Remove(e.AppHome)
	}
	return err
}

func (e *Engine) defaultAgentIDForHint() string {
	if def := e.registry().Default(); def != nil {
		return def.Meta().ID
	}
	return codex.AgentID
}

func hasOtherAgentInState(st *state.State, removingID string) bool {
	if st == nil {
		return false
	}
	for id, ag := range st.Agents {
		if ag != nil && id != removingID {
			return true
		}
	}
	if removingID != codex.AgentID && (st.ManagedCodex || strings.TrimSpace(st.ManagedNpmDir) != "") {
		return true
	}
	return false
}

func sharedNodeWillStay(st *state.State, removingID string) bool {
	if st == nil {
		return false
	}
	rt := st.Runtimes["node"]
	if rt == nil || strings.TrimSpace(rt.InstallDir) == "" {
		return false
	}
	for _, user := range rt.UsedBy {
		if user != removingID {
			return true
		}
	}
	return false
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
	var rawErrs []error

	for i, manifestURL := range manifestURLs {
		var lastErr error
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			m, err := fetchManifestOnce(ctx, client, manifestURL)
			if err == nil {
				return m, nil
			}
			lastErr = err
			if !download.IsRetryableError(err) {
				break
			}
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
		rawErrs = append(rawErrs, fmt.Errorf("[%d] %s: %w", i+1, manifestURL, lastErr))
		if ctx.Err() != nil {
			break
		}
	}

	return nil, &ui.UserError{
		Title: "检查更新失败",
		Cause: fmt.Sprintf("尝试 %d 个更新清单源均未成功。", len(rawErrs)),
		Fix:   []string{"请检查网络连接，或访问 https://github.com/dingjiai/agent-onboard/releases 查看最新版本。"},
		Err:   errors.Join(rawErrs...),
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
		return nil, &download.HTTPStatusError{StatusCode: resp.StatusCode}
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

// compareSemver compares two semantic version strings (optional leading v,
// major.minor.patch, optional -prerelease, optional +build). It returns
// (-1/0/1, true) when both parse as semver, or (0, false) otherwise.
func compareSemver(a, b string) (int, bool) {
	parse := func(raw string) ([3]int, string, bool) {
		s := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(raw), "v"), "V")
		s, _, _ = strings.Cut(s, "+")
		core, pre, hasPre := strings.Cut(s, "-")
		parts := strings.Split(core, ".")
		if (hasPre && pre == "") || len(parts) != 3 {
			return [3]int{}, "", false
		}
		var n [3]int
		for i, p := range parts {
			v, err := strconv.Atoi(p)
			if err != nil || v < 0 {
				return [3]int{}, "", false
			}
			n[i] = v
		}
		return n, pre, true
	}
	na, pa, okA := parse(a)
	nb, pb, okB := parse(b)
	if !okA || !okB {
		return 0, false
	}
	for i := range na {
		if c := cmp.Compare(na[i], nb[i]); c != 0 {
			return c, true
		}
	}
	if pa == pb {
		return 0, true
	}
	if pa == "" {
		return 1, true
	}
	if pb == "" {
		return -1, true
	}
	sa, sb := strings.Split(pa, "."), strings.Split(pb, ".")
	for i := 0; i < len(sa) && i < len(sb); i++ {
		if sa[i] == sb[i] {
			continue
		}
		ia, errA := strconv.Atoi(sa[i])
		ib, errB := strconv.Atoi(sb[i])
		if errA == nil && errB == nil {
			return cmp.Compare(ia, ib), true
		}
		if errA == nil {
			return -1, true
		}
		if errB == nil {
			return 1, true
		}
		return cmp.Compare(sa[i], sb[i]), true
	}
	return cmp.Compare(len(sa), len(sb)), true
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

		if cmp, ok := compareSemver(m.Version, e.Version); ok {
			if cmp <= 0 {
				e.UI.OK("当前已是最新版本：" + e.Version)
				return nil
			}
		} else if strings.TrimPrefix(strings.TrimSpace(m.Version), "v") == strings.TrimPrefix(strings.TrimSpace(e.Version), "v") {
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
	adapter := e.registry().Default()
	if adapter == nil {
		return
	}
	var det *agent.DetectResult
	if rep != nil {
		det = &agent.DetectResult{
			AgentID:        adapter.Meta().ID,
			Installed:      rep.CodexCLIFound,
			CompanionFound: rep.CodexAppFound,
			CompanionPath:  rep.CodexAppPath,
		}
	}
	e.printWrapUpForAgent(adapter, rep, det, nil)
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
	return fmt.Sprintf("如需再配置 %s，重新双击 agent-onboard 即可，便携 Node.js 会自动复用。", strings.Join(others, " / "))
}

func (e *Engine) printWrapUpForAgent(
	adapter agent.Adapter,
	rep *detect.Report,
	det *agent.DetectResult,
	writeRes *config.WriteResult,
) {
	if rep != nil && rep.EnvAudit.ZipPreview.Detected {
		installedExe := filepath.Join(e.AppHome, "bin", "agent-onboard.exe")
		e.UI.Warn("检测到你本次是从压缩包预览目录直接运行的，本工具已自动复制安装副本到用户目录。")
		e.UI.Printf("   • 后续如需运行体检、配置或自更新，请直接在新终端输入 agent-onboard，或双击：%s\n", installedExe)
		e.UI.Println("   • 请勿继续从压缩包预览窗口中直接双击运行，否则无法执行就地自更新（update）。")
	}

	meta := adapter.Meta()
	hints := adapter.WrapUpHints(det, writeRes)
	launchCmd := strings.TrimSpace(hints.LaunchCommand)
	if launchCmd == "" {
		launchCmd = meta.BinaryName
	}
	samplePrompt := strings.TrimSpace(hints.SamplePrompt)
	if samplePrompt == "" {
		samplePrompt = "帮我介绍一下当前文件夹里都有什么文件，并用通俗中文解释"
	}

	e.UI.Println("\n1. 如何启动：")
	e.UI.Printf("   • 新开一个 Windows 终端 / PowerShell 窗口，直接输入：%s\n", launchCmd)
	if note := strings.TrimSpace(hints.ExtraLaunchNote); note != "" {
		e.UI.Printf("   • %s\n", note)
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

	e.UI.Println("\n2. 第一句可以复制试试看：")
	e.UI.Printf("   %q\n", samplePrompt)

	suffix := ""
	if def := e.registry().Default(); def != nil && meta.ID != def.Meta().ID {
		suffix = " --agent " + meta.ID
	}
	e.UI.Println("\n3. 常用命令：")
	e.UI.Printf("   • 真实发一条消息验活：agent-onboard verify%s\n", suffix)
	e.UI.Printf("   • 更换 Key/地址/模型 ：agent-onboard configure%s\n", suffix)
	e.UI.Printf("   • 还原配置或彻底卸载：agent-onboard uninstall%s\n", suffix)
	e.UI.Println("   • 检查工具自身新版本：agent-onboard update")

	companionTitle := strings.TrimSpace(hints.CompanionTitle)
	if (det == nil || !det.CompanionFound) && companionTitle != "" && len(hints.CompanionLines) > 0 {
		e.UI.Printf("\n4. %s：\n", companionTitle)
		for _, line := range hints.CompanionLines {
			e.UI.Println("   " + line)
		}
		if otherNote := e.otherAgentsWrapUpLine(meta.ID); otherNote != "" {
			e.UI.Println("   • " + otherNote)
		}
		return
	}

	if otherNote := e.otherAgentsWrapUpLine(meta.ID); otherNote != "" {
		e.UI.Println("\n4. 补充说明：")
		e.UI.Println("   • " + otherNote)
	}
}
