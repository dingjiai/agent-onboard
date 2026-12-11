package engine

import (
	"context"
	"errors"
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
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/selfupdate"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// DefaultUpdateBases lists the ordered manifest mirror bases used by self-update.
var DefaultUpdateBases = selfupdate.DefaultUpdateBases

// BundlePathHooks groups optional diagnostic-bundle directory overrides for isolated unit tests.
type BundlePathHooks struct {
	DesktopDirFn  func() (string, error)
	UserHomeDirFn func() (string, error)
	CwdFn         func() (string, error)
	TempDirFn     func() string
}

// Engine coordinates doctor, install, configure, verify, update, and uninstall flows.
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
	resolved := catalog.ResolveAlias(id)
	if resolved != id {
		keys = append(keys, resolved)
	}
	if recipe, ok := catalog.GetTargetRecipe(resolved); ok && strings.TrimSpace(recipe.AuthScope) != "" {
		scope := strings.ToLower(strings.TrimSpace(recipe.AuthScope))
		keys = append(keys, scope)
		for _, r := range catalog.AllTargetRecipes() {
			if strings.EqualFold(r.AuthScope, scope) {
				keys = append(keys, strings.ToLower(r.ID))
			}
		}
	}
	if strings.TrimSpace(dir) == "" {
		for _, k := range keys {
			delete(e.AgentHomes, k)
		}
		return
	}
	for _, k := range keys {
		e.AgentHomes[k] = dir
	}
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
	Agent             string
	BaseURL           string
	Model             string
	AllowInsecureHTTP bool
}

// ConfigureOptions controls offline local configuration and restore behavior.
type ConfigureOptions struct {
	Agent             string
	BaseURL           string
	Model             string
	AuthMode          string
	Yes               bool
	Restore           bool
	Force             bool
	AllowInsecureHTTP bool // Compatibility no-op; configure is strictly offline.
}

// UninstallOptions controls uninstall behavior.
type UninstallOptions struct {
	Target       string
	Agent        string
	All          bool
	Yes          bool
	Force        bool
	FullTeardown *bool
}

// UpdateOptions controls self-update behavior.
type UpdateOptions struct {
	CheckOnly   bool
	ManifestURL string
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

func (e *Engine) resolveCurrentExe() string {
	if e.ExePathFn != nil {
		if p, err := e.ExePathFn(); err == nil {
			return strings.TrimSpace(p)
		}
		return ""
	}
	if p, err := os.Executable(); err == nil {
		return strings.TrimSpace(p)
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
	if e.proxyNoticed.Load() {
		return
	}
	switch cfg.Mode {
	case netutil.ProxyModeWinINET:
		if !e.proxyNoticed.CompareAndSwap(false, true) {
			return
		}
		addr := cfg.HTTPSProxy
		if addr == "" {
			addr = cfg.HTTPProxy
		}
		if addr == "" {
			addr = cfg.ProbeTarget
		}
		e.UI.Info(i18n.Tf("已自动识别并复用 Windows 系统代理（%s）。", "Detected and reusing Windows system proxy (%s).", addr))
	case netutil.ProxyModeWinINETDead:
		if !e.proxyNoticed.CompareAndSwap(false, true) {
			return
		}
		msg := strings.TrimSpace(cfg.Warning)
		if msg == "" {
			msg = i18n.T("检测到 Windows 系统代理端口无响应，已自动回退直连。", "Windows system proxy port is unreachable; fell back to direct connection.")
		}
		e.UI.Warn(msg)
	}
}

func (e *Engine) loadOrRecoverState() (*state.State, error) {
	statePath := filepath.Join(e.AppHome, "state.json")
	if _, statErr := os.Stat(statePath); errors.Is(statErr, os.ErrNotExist) && state.HasManagedDirs(e.AppHome) {
		return state.FallbackFromDisk(e.AppHome, e.Version, e.registry().IDs()), nil
	}
	st, err := state.Load(e.AppHome, e.Version)
	if err != nil {
		if errors.Is(err, state.ErrCorruptState) {
			statePath := filepath.Join(e.AppHome, "state.json")
			corruptPath := filepath.Join(e.AppHome, "state.json.corrupt")
			_ = fsutil.ReplaceFile(statePath, corruptPath)
			e.UI.Warn(i18n.T(
				"检测到状态文件 state.json 已损坏，已备份为 state.json.corrupt 并按磁盘现状重建托管状态。",
				"state.json is corrupt; backed up to state.json.corrupt and rebuilt managed state from disk.",
			))
			return state.FallbackFromDisk(e.AppHome, e.Version, e.registry().IDs()), nil
		}
		return nil, err
	}
	return st, nil
}

// withInstanceLock serializes mutating engine operations per AppHome across processes and goroutines.
func (e *Engine) withInstanceLock(fn func() error) error {
	return e.withInstanceLockExt(func(_ func()) error {
		return fn()
	})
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
				Fix: []string{
					i18n.T("请等待另一个窗口中的 agent-onboard 运行完成，或关闭另一个实例后再重试。", "Wait for the other agent-onboard window to finish or close it, then retry."),
				},
				Err: err,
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

	err = fn(func() {
		unlinkOnRelease = true
	})
	if err != nil {
		unlinkOnRelease = false
	}
	return err
}

func normalizePathKey(p string) string {
	clean := filepath.Clean(strings.TrimSpace(p))
	if runtime.GOOS == "windows" {
		return strings.ToLower(clean)
	}
	return clean
}

func isInsideDir(targetPath, dir string) bool {
	return fsutil.IsSameOrDescendant(dir, targetPath)
}
