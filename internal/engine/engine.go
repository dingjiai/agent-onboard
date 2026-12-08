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
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/selfupdate"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// DefaultManifestURL is the primary HTTPS manifest endpoint for self-update.
const DefaultManifestURL = selfupdate.DefaultManifestURL

// DefaultUpdateBases lists the ordered manifest mirror bases used by self-update
// when no explicit UpdateBaseURL / UpdateManifestURL / --manifest override is provided.
var DefaultUpdateBases = selfupdate.DefaultUpdateBases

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
	AllowLoopbackHTTP    bool
	PathStore            install.PathStore
	MachinePathStore     install.PathStore
	Runner               install.CommandRunner
	DetectOpts           *detect.Options
	ProxyOverride        *netutil.ProxyConfig
	EnvAuditFn           func(appHome, targetHome string) detect.EnvAudit
	NowFn                func() time.Time
	ExePathFn            func() (string, error)
	ExecutablePathFn     func() (string, error)
	SelfExePath          string
	DesktopDirFn         func() (string, error)
	BundleUserHomeDirFn  func() (string, error)
	BundleCwdFn          func() (string, error)
	BundleTempDirFn      func() string
	ConfigWriterFn       func(home string) config.Writer
	DeferredSelfDeleteFn func(exePath, binDir, appHome string) error
	DoubleClickCheckFn   func() bool

	lockMu       sync.Mutex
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
	Agent             string
	BaseURL           string
	Model             string
	Yes               bool
	Restore           bool
	Force             bool
	AllowInsecureHTTP bool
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
	if e.AppHome == "" {
		h, err := state.AppHome()
		if err != nil {
			return err
		}
		e.AppHome = h
	}
	return nil
}

// exePathFunc returns an injectable executable-path resolver using a single
// canonical precedence order: ExePathFn > ExecutablePathFn > SelfExePath (ENG-P1-6).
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

// resolveCurrentExe resolves the current executable path using the exact same
// precedence order as exePathFunc(): ExePathFn > ExecutablePathFn > SelfExePath > os.Executable (ENG-P1-6).
func (e *Engine) resolveCurrentExe() string {
	if fn := e.exePathFunc(); fn != nil {
		if p, err := fn(); err == nil {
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

func (e *Engine) loadOrRecoverState() (*state.State, error) {
	st, err := state.Load(e.AppHome, e.Version)
	if err != nil {
		if errors.Is(err, state.ErrCorruptState) {
			statePath := filepath.Join(e.AppHome, "state.json")
			corruptPath := filepath.Join(e.AppHome, "state.json.corrupt")
			_ = fsutil.ReplaceFile(statePath, corruptPath)
			e.UI.Warn("检测到状态文件 state.json 已损坏，已备份为 state.json.corrupt 并按磁盘现状重建托管状态。")
			return state.FallbackFromDisk(e.AppHome, e.Version, e.registry().IDs()), nil
		}
		return nil, err
	}
	return st, nil
}

// withInstanceLock serializes mutating engine operations per AppHome across
// processes and goroutines via fsutil.AcquireInstanceLock (non-reentrant per ENG-P1-1).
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
	if strings.TrimSpace(targetPath) == "" || strings.TrimSpace(dir) == "" {
		return false
	}
	cleanTarget := filepath.Clean(targetPath)
	cleanDir := filepath.Clean(dir)
	rel, err := filepath.Rel(cleanDir, cleanTarget)
	if err != nil {
		if runtime.GOOS == "windows" {
			lt := strings.ToLower(cleanTarget)
			ld := strings.ToLower(cleanDir)
			return lt == ld || strings.HasPrefix(lt, ld+string(os.PathSeparator))
		}
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}
