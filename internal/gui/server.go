package gui

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/inspect"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/selfupdate"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

//go:embed assets/index.html
var indexHTML []byte

//go:embed assets/basecoat.min.css
var basecoatCSS []byte

//go:embed assets/app.css
var appCSS []byte

//go:embed assets/i18n.js
var i18nJS []byte

//go:embed assets/app.js
var appJS []byte

const (
	sessionCookieName         = "ao_session"
	sessionHeaderName         = "X-Session-Token"
	defaultShutdownTimeout    = 8 * time.Second
	defaultAutoUpdateDelay    = 1500 * time.Millisecond
	selfUpdateCheckTimeout    = 30 * time.Second
	selfUpdateDownloadTimeout = 5 * time.Minute
	maxLogHistoryLines        = 200
	reopenNonceTTL            = 15 * time.Second
	reopenDebounceWindow      = 500 * time.Millisecond

	envGUIPos       = "AGENT_ONBOARD_GUI_POS"
	envNoAutoUpdate = "AGENT_ONBOARD_NO_AUTO_UPDATE"
)

type nativeWindow interface {
	Close()
	Pos() (x, y int, ok bool)
	HWND() uintptr
}

type nativeWindowOpts struct {
	URL         string
	OnReady     func(nativeWindow)
	OnDestroyed func()
	OnClosed    func()
	CanClose    func() bool
	OnError     func(error)
}

var loopbackGUIURLPattern = regexp.MustCompile(`^http://127\.0\.0\.1:[0-9]{1,5}/?$`)

type Options struct {
	Engine              *engine.Engine
	ListenAddr          string
	Token               string
	OpenBrowser         func(url string) (cleanup func(), err error)
	IdleShutdownTimeout time.Duration
	NoOpen              bool
	EnableAutoUpdate    *bool
	AutoUpdateDelay     time.Duration
	RestartSpawner      func(exePath string, x, y int, hasPos bool) error
	PickFolderFn        func(ownerHWND uintptr, initialDir, title string) (dir string, cancelled bool, err error)
}

type Server struct {
	eng                *engine.Engine
	appHome            string
	token              string
	nonceMu            sync.Mutex
	nonce              string
	nonceUsed          bool
	nonceIssuedAt      time.Time
	nonceExpiresAt     time.Time
	listenAddr         string
	boundAddr          string
	openFn             func(url string) (func(), error)
	idleTimeout        time.Duration
	noOpen             bool
	enableAutoUpdate   bool
	autoUpdateDelay    time.Duration
	restartSpawner     func(exePath string, x, y int, hasPos bool) error
	pickFolderFn       func(ownerHWND uintptr, initialDir, title string) (dir string, cancelled bool, err error)
	currentExeFn       func() (string, error)
	nowFn              func() time.Time
	canRunNativeFn     func() bool
	acquireLockFn      func(string) (func(), bool, error)
	activateNativeFn   func() bool
	signalReopenFn     func(string) bool
	startReopenWatchFn func(string, func()) (func(), error)
	launchBrowserFn    func(string) (func(), error)
	httpServer         *http.Server
	listener           net.Listener
	browserClean       []func()
	stopReopen         func()
	nativeMode         bool
	nativeMu           sync.Mutex
	nativeWin          nativeWindow
	nativeDone         chan struct{}
	reopenMu           sync.Mutex
	lastReopenAt       time.Time
	shutdownOnce       sync.Once
	shutdownCh         chan struct{}
	cancelRun          context.CancelFunc

	opMu                sync.Mutex
	opBusy              atomic.Bool
	closing             atomic.Bool
	purgeWebViewOnClose atomic.Bool
	hub                 *logHub

	stageMu             sync.Mutex
	manualUpdate        bool
	availableVersion    string
	stagedUpdate        *selfupdate.StagedUpdate
	pendingRestartFn    func()
	releaseInstanceLock func()
	guiURLPath          string

	startedAt     time.Time
	clientMu      sync.Mutex
	everConnected bool
	sseClients    int
	lastHeartbeat time.Time

	updateCacheMu sync.Mutex
	localSeq      uint64
	inventoryID   uint64
	updateSeq     uint64
	updateCancel  context.CancelFunc
	updateBase    engine.DeviceSummary
	updateCache   map[string]engine.ComponentUpdateInfo
}

func Run(ctx context.Context, opts Options) error {
	srv, err := NewServer(opts)
	if err != nil {
		return err
	}
	return srv.Serve(ctx)
}

func NewServer(opts Options) (*Server, error) {
	if opts.Engine == nil {
		return nil, errors.New(i18n.T("GUI 启动失败：Engine 为空", "GUI failed to start: Engine is nil"))
	}
	token := strings.TrimSpace(opts.Token)
	if token == "" {
		tokBytes := make([]byte, 32)
		if _, err := rand.Read(tokBytes); err != nil {
			return nil, fmt.Errorf(i18n.T("生成会话密钥失败：%w", "failed to generate session token: %w"), err)
		}
		token = hex.EncodeToString(tokBytes)
	}
	nonceBytes := make([]byte, 32)
	if _, err := rand.Read(nonceBytes); err != nil {
		return nil, fmt.Errorf(i18n.T("生成启动校验码失败：%w", "failed to generate bootstrap nonce: %w"), err)
	}
	nonce := hex.EncodeToString(nonceBytes)
	addr := strings.TrimSpace(opts.ListenAddr)
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf(i18n.T("监听本地回环端口失败：%w", "failed to listen on loopback port: %w"), err)
	}

	idleTimeout := opts.IdleShutdownTimeout
	if idleTimeout < 0 {
		idleTimeout = 0
	} else if idleTimeout == 0 && !opts.NoOpen {
		idleTimeout = defaultShutdownTimeout
	}

	enableAutoUpdate := !opts.NoOpen
	if opts.EnableAutoUpdate != nil {
		enableAutoUpdate = *opts.EnableAutoUpdate
	}
	autoUpdateDelay := opts.AutoUpdateDelay
	if autoUpdateDelay == 0 {
		autoUpdateDelay = defaultAutoUpdateDelay
	} else if autoUpdateDelay < 0 {
		autoUpdateDelay = 0
	}

	restartSpawner := opts.RestartSpawner
	if restartSpawner == nil {
		restartSpawner = spawnRestartedGUIWorker
	}
	pickFolderFn := opts.PickFolderFn
	if pickFolderFn == nil {
		pickFolderFn = pickWorkspaceFolder
	}

	appHome := strings.TrimSpace(opts.Engine.AppHome)
	if appHome == "" {
		if h, err := state.AppHome(); err == nil {
			appHome = strings.TrimSpace(h)
		}
	}

	now := time.Now()
	s := &Server{
		eng:              opts.Engine,
		appHome:          appHome,
		token:            token,
		nonce:            nonce,
		nonceIssuedAt:    now,
		listenAddr:       addr,
		boundAddr:        ln.Addr().String(),
		openFn:           opts.OpenBrowser,
		idleTimeout:      idleTimeout,
		noOpen:           opts.NoOpen,
		enableAutoUpdate: enableAutoUpdate,
		autoUpdateDelay:  autoUpdateDelay,
		restartSpawner:   restartSpawner,
		pickFolderFn:     pickFolderFn,
		listener:         ln,
		shutdownCh:       make(chan struct{}),
		hub:              newLogHub(maxLogHistoryLines),
		startedAt:        now,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/assets/basecoat.min.css", s.handleBasecoatCSS)
	mux.HandleFunc("/assets/app.css", s.serveAuthAsset("text/css; charset=utf-8", appCSS))
	mux.HandleFunc("/assets/i18n.js", s.serveAuthAsset("application/javascript; charset=utf-8", i18nJS))
	mux.HandleFunc("/assets/app.js", s.serveAuthAsset("application/javascript; charset=utf-8", appJS))
	mux.HandleFunc("/api/inspect", s.withAuth(http.MethodGet, s.handleInspect))
	mux.HandleFunc("/api/versions", s.withAuth(http.MethodGet, s.handleVersions))
	mux.HandleFunc("/api/netcheck", s.withAuth(http.MethodGet, s.handleNetCheck))
	mux.HandleFunc("/api/install", s.withAuth(http.MethodPost, s.handleInstall))
	mux.HandleFunc("/api/configure", s.withAuth(http.MethodPost, s.handleConfigure))
	mux.HandleFunc("/api/profile/key", s.withAuth(http.MethodPost, s.handleProfileKey))
	mux.HandleFunc("/api/presets", s.withAuth(http.MethodPost, s.handlePresets))
	mux.HandleFunc("/api/test", s.withAuth(http.MethodPost, s.handleTestConfig))
	mux.HandleFunc("/api/audit", s.withAuth(http.MethodPost, s.handleAuditModel))
	mux.HandleFunc("/api/login", s.withAuth(http.MethodPost, s.handleLogin))
	mux.HandleFunc("/api/auth/activate", s.withAuth(http.MethodPost, s.handleAuthActivate))
	mux.HandleFunc("/api/workspace", s.withAuth(http.MethodPost, s.handleWorkspace))
	mux.HandleFunc("/api/workspace/dir", s.withAuth(http.MethodPost, s.handleWorkspaceDir))
	mux.HandleFunc("/api/update", s.withAuth(http.MethodPost, s.handleUpdate))
	mux.HandleFunc("/api/update/restart", s.withAuth(http.MethodPost, s.handleUpdateRestart))
	mux.HandleFunc("/api/uninstall", s.withAuth(http.MethodPost, s.handleUninstall))
	mux.HandleFunc("/api/events", s.withAuth(http.MethodGet, s.handleEvents))
	mux.HandleFunc("/api/heartbeat", s.withAuth(http.MethodPost, s.handleHeartbeat))
	mux.HandleFunc("/api/shutdown", s.withAuth(http.MethodPost, s.handleShutdown))

	// Track unused StateNew connections (e.g., browser/http.Transport speculative
	// preconnects) so Shutdown closes them immediately instead of waiting for
	// net/http's 5s StateNew grace period to outlast our 3s Shutdown timeout.
	var newConnsMu sync.Mutex
	newConns := make(map[net.Conn]struct{})
	s.httpServer = &http.Server{
		Handler:           s.hostGuard(mux),
		ReadHeaderTimeout: 10 * time.Second,
		ConnState: func(c net.Conn, st http.ConnState) {
			newConnsMu.Lock()
			if st == http.StateNew {
				if s.closing.Load() {
					newConnsMu.Unlock()
					_ = c.Close()
					return
				}
				newConns[c] = struct{}{}
			} else {
				delete(newConns, c)
			}
			newConnsMu.Unlock()
		},
	}
	s.httpServer.RegisterOnShutdown(func() {
		newConnsMu.Lock()
		for c := range newConns {
			_ = c.Close()
			delete(newConns, c)
		}
		newConnsMu.Unlock()
	})

	falseVal := false
	p := ui.NewPrinter(strings.NewReader(""), s.hub, s.hub)
	p.ForceRichStyle = &falseVal
	p.IsTTYFunc = func() bool { return false }
	if s.eng.UI != nil {
		p.Logger = s.eng.UI.Logger
		for _, sec := range s.eng.UI.Secrets() {
			p.RegisterSecret(sec)
		}
	}
	p.RegisterSecret(token)
	p.RegisterSecret(nonce)
	s.eng.UI = p
	return s, nil
}

func (s *Server) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func (s *Server) URL() string {
	s.nonceMu.Lock()
	n := s.nonce
	s.nonceMu.Unlock()
	return fmt.Sprintf("http://%s/?nonce=%s", s.boundAddr, n)
}
func (s *Server) BaseURL() string { return "http://" + s.boundAddr }
func (s *Server) Token() string   { return s.token }
func (s *Server) isBusy() bool    { return s.opBusy.Load() }

func (s *Server) markNonceLaunchWindow(now time.Time) {
	s.nonceMu.Lock()
	if !s.nonceUsed && s.nonceExpiresAt.IsZero() {
		s.nonceIssuedAt = now
	}
	s.nonceMu.Unlock()
}

func (s *Server) consumeNonce(candidate string) bool {
	now := s.now()
	s.nonceMu.Lock()
	defer s.nonceMu.Unlock()
	if s.nonceUsed {
		return false
	}
	if !s.nonceExpiresAt.IsZero() && !now.Before(s.nonceExpiresAt) {
		return false
	}
	if !s.validSecret(candidate, s.nonce) {
		return false
	}
	s.nonceUsed = true
	return true
}

func (s *Server) rotateReopenNonce(now time.Time) (freshURL string, newNonce string, ok bool) {
	s.nonceMu.Lock()
	defer s.nonceMu.Unlock()
	// Protect an unconsumed nonce while a recently launched browser window is still starting up.
	if !s.nonceUsed {
		stillFresh := (!s.nonceExpiresAt.IsZero() && now.Before(s.nonceExpiresAt)) ||
			(s.nonceExpiresAt.IsZero() && !s.nonceIssuedAt.IsZero() && now.Sub(s.nonceIssuedAt) < reopenNonceTTL)
		if stillFresh {
			return "", "", false
		}
	}
	nonceBytes := make([]byte, 32)
	if _, err := rand.Read(nonceBytes); err != nil {
		return "", "", false
	}
	next := hex.EncodeToString(nonceBytes)
	s.nonce = next
	s.nonceUsed = false
	s.nonceIssuedAt = now
	s.nonceExpiresAt = now.Add(reopenNonceTTL)
	if s.eng != nil && s.eng.UI != nil {
		s.eng.UI.RegisterSecret(next)
	}
	return fmt.Sprintf("http://%s/?nonce=%s", s.boundAddr, next), next, true
}

func (s *Server) invalidateNonceIfMatch(expected string) {
	s.nonceMu.Lock()
	if !s.nonceUsed && s.validSecret(expected, s.nonce) {
		s.nonceUsed = true
	}
	s.nonceMu.Unlock()
}

func (s *Server) hasActiveReopenNonce(now time.Time) bool {
	s.nonceMu.Lock()
	defer s.nonceMu.Unlock()
	return !s.nonceUsed && !s.nonceExpiresAt.IsZero() && now.Before(s.nonceExpiresAt)
}

func (s *Server) refreshHeartbeatIfConnected(now time.Time) {
	s.clientMu.Lock()
	if s.everConnected {
		s.lastHeartbeat = now
	}
	s.clientMu.Unlock()
}

func (s *Server) openBrowserWindow(targetURL string) (func(), error) {
	if s.openFn != nil {
		return s.openFn(targetURL)
	}
	if s.launchBrowserFn != nil {
		return s.launchBrowserFn(targetURL)
	}
	return LaunchAppWindow(targetURL)
}

func (s *Server) handleBrowserReopen() bool {
	if s.closing.Load() {
		return false
	}
	s.reopenMu.Lock()
	defer s.reopenMu.Unlock()
	if s.closing.Load() {
		return false
	}
	now := s.now()
	if !s.lastReopenAt.IsZero() && now.Sub(s.lastReopenAt) < reopenDebounceWindow {
		return false
	}
	freshURL, nextNonce, ok := s.rotateReopenNonce(now)
	if !ok {
		return false
	}
	s.lastReopenAt = now

	cleanup, err := s.openBrowserWindow(freshURL)
	if err != nil {
		s.invalidateNonceIfMatch(nextNonce)
		if s.eng != nil && s.eng.UI != nil {
			s.eng.UI.Warn(i18n.T("重新唤起 GUI 浏览器窗口失败：", "Failed to reopen GUI browser window: ") + redact.ScrubLogText(err.Error(), append(s.eng.UI.Secrets(), s.token)...))
		}
		return false
	}
	s.setBrowserClean(cleanup)
	s.refreshHeartbeatIfConnected(s.now())
	return true
}

func (s *Server) startBrowserReopenWatcher() {
	if s.appHome == "" || s.closing.Load() {
		return
	}
	startFn := s.startReopenWatchFn
	if startFn == nil {
		startFn = startGUIBrowserReopenWatcher
	}
	stop, err := startFn(s.appHome, func() {
		s.handleBrowserReopen()
	})
	if err != nil || stop == nil {
		return
	}
	s.nativeMu.Lock()
	if s.closing.Load() {
		s.nativeMu.Unlock()
		stop()
		return
	}
	s.stopReopen = stop
	s.nativeMu.Unlock()
}

func (s *Server) guiURLFilePath() string {
	if s.appHome == "" {
		return ""
	}
	return filepath.Join(s.appHome, "gui.url")
}

func (s *Server) writeGUIURLFile() {
	p := s.guiURLFilePath()
	if p == "" {
		return
	}
	u := strings.TrimSpace(s.BaseURL())
	if !loopbackGUIURLPattern.MatchString(u) {
		return
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	if err := os.WriteFile(p, []byte(u), 0o600); err != nil {
		return
	}
	s.nativeMu.Lock()
	if s.closing.Load() {
		s.nativeMu.Unlock()
		_ = os.Remove(p)
		return
	}
	s.guiURLPath = p
	s.nativeMu.Unlock()
}

func (s *Server) setBrowserClean(cleanup func()) {
	if cleanup == nil {
		return
	}
	s.nativeMu.Lock()
	if s.closing.Load() {
		s.nativeMu.Unlock()
		cleanup()
		return
	}
	s.browserClean = append(s.browserClean, cleanup)
	s.nativeMu.Unlock()
}

func (s *Server) captureNativeWindowPos() (int, int, bool) {
	s.nativeMu.Lock()
	win := s.nativeWin
	s.nativeMu.Unlock()
	if win == nil {
		return 0, 0, false
	}
	return win.Pos()
}

func (s *Server) nativeWindowHWND() uintptr {
	s.nativeMu.Lock()
	win := s.nativeWin
	s.nativeMu.Unlock()
	if win == nil {
		return 0
	}
	return win.HWND()
}

func (s *Server) Close() error {
	var closeErr error
	s.shutdownOnce.Do(func() {
		// Mark closing BEFORE win.Close() so canClose() returns true and never deadlocks.
		s.closing.Store(true)
		// Disable keep-alives before waking in-flight handlers via shutdownCh so
		// connections exit serve() instead of looping back into readRequest().
		s.httpServer.SetKeepAlivesEnabled(false)
		s.clearUpdateCache()

		s.nativeMu.Lock()
		cancelRun := s.cancelRun
		s.cancelRun = nil
		win := s.nativeWin
		s.nativeWin = nil
		nativeMode := s.nativeMode
		nativeDone := s.nativeDone
		s.nativeMode = false
		s.nativeDone = nil
		stopReopen := s.stopReopen
		s.stopReopen = nil
		releaseLock := s.releaseInstanceLock
		s.releaseInstanceLock = nil
		guiURLPath := s.guiURLPath
		s.guiURLPath = ""
		s.nativeMu.Unlock()

		if cancelRun != nil {
			cancelRun()
		}
		if stopReopen != nil {
			stopReopen()
		}
		if win != nil {
			win.Close()
		}
		if nativeMode && nativeDone != nil {
			select {
			case <-nativeDone:
			case <-time.After(1500 * time.Millisecond):
			}
		}
		if s.purgeWebViewOnClose.Load() {
			if td := strings.TrimSpace(os.TempDir()); td != "" {
				_ = fsutil.RemoveAllWithRetry(filepath.Join(td, "agent-onboard-wv2"))
			}
		}
		close(s.shutdownCh)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		closeErr = s.httpServer.Shutdown(ctx)
		if closeErr != nil {
			_ = s.httpServer.Close()
		}
		if s.listener != nil {
			_ = s.listener.Close()
		}

		s.stageMu.Lock()
		if s.stagedUpdate != nil {
			s.stagedUpdate.Cleanup()
			s.stagedUpdate = nil
		}
		s.stageMu.Unlock()

		// Drain accumulated browser cleanups after stopReopen() has returned so
		// any cleanup registered by an in-flight reopen callback is included.
		s.nativeMu.Lock()
		browserCleans := s.browserClean
		s.browserClean = nil
		s.nativeMu.Unlock()
		for _, fn := range browserCleans {
			if fn != nil {
				fn()
			}
		}
		if guiURLPath != "" {
			_ = os.Remove(guiURLPath)
		}

		// Release GUI single-instance mutex before spawning the restarted worker so the
		// replacement process does not misdetect this exiting instance as already running.
		if releaseLock != nil {
			releaseLock()
		}

		s.stageMu.Lock()
		restartFn := s.pendingRestartFn
		s.pendingRestartFn = nil
		s.stageMu.Unlock()
		if restartFn != nil {
			restartFn()
		}
	})
	return closeErr
}

// cleanupStaleOldBinaryLocked removes only a leftover <currentExe>.old regular
// file created by a previous Windows self-update, guarded by the non-blocking
// shared instance lock so it never races concurrent CLI self-updates or sweeps
// unrelated runtime/cache directories.
func (s *Server) cleanupStaleOldBinaryLocked(ctx context.Context) {
	if s == nil || s.appHome == "" {
		return
	}
	exeFn := s.currentExeFn
	if exeFn == nil {
		exeFn = os.Executable
	}
	exePath, err := exeFn()
	if err != nil || strings.TrimSpace(exePath) == "" {
		return
	}
	resolved := filepath.Clean(exePath)
	if eval, evalErr := filepath.EvalSymlinks(resolved); evalErr == nil && strings.TrimSpace(eval) != "" {
		resolved = filepath.Clean(eval)
	}
	oldPath := resolved + ".old"
	// Check existence before acquiring the instance lock so normal read-only
	// startups never create AppHome or a Unix lock file when no .old file exists.
	if info, err := os.Lstat(oldPath); err != nil || !info.Mode().IsRegular() {
		return
	}
	lk, err := fsutil.AcquireInstanceLock(s.appHome)
	if err != nil {
		return
	}
	defer func() { _ = lk.Release() }()
	if info, err := os.Lstat(oldPath); err == nil && info.Mode().IsRegular() {
		_ = fsutil.RetryFileOpContext(ctx, func() error {
			if rmErr := os.Remove(oldPath); rmErr != nil && !os.IsNotExist(rmErr) {
				return rmErr
			}
			return nil
		})
	}
}

func (s *Server) Serve(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	s.nativeMu.Lock()
	if s.closing.Load() {
		s.nativeMu.Unlock()
		cancel()
		return nil
	}
	s.cancelRun = cancel
	s.nativeMu.Unlock()
	defer func() {
		s.nativeMu.Lock()
		s.cancelRun = nil
		s.nativeMu.Unlock()
		cancel()
	}()
	defer func() { _ = s.Close() }()

	ownsInstanceLock := false
	if !s.noOpen && s.openFn == nil {
		acquireLock := s.acquireLockFn
		if acquireLock == nil {
			acquireLock = acquireGUIInstanceLock
		}
		if release, alreadyRunning, lockErr := acquireLock(s.appHome); lockErr == nil {
			if alreadyRunning {
				activateNative := s.activateNativeFn
				if activateNative == nil {
					activateNative = activateExistingGUIWindow
				}
				signalReopen := s.signalReopenFn
				if signalReopen == nil {
					signalReopen = signalExistingGUIBrowserReopen
				}
				if !activateNative() && !signalReopen(s.appHome) && s.eng.UI != nil {
					s.eng.UI.Warn(i18n.T(
						"检测到已有 GUI 实例正在启动或运行中，已跳过重复启动",
						"Another GUI instance is already starting or running; skipping duplicate launch",
					))
				}
				return nil
			}
			s.nativeMu.Lock()
			if s.closing.Load() {
				s.nativeMu.Unlock()
				if release != nil {
					release()
				}
				return nil
			}
			s.releaseInstanceLock = release
			s.nativeMu.Unlock()
			ownsInstanceLock = true
		}
	}
	if !s.closing.Load() {
		s.cleanupStaleOldBinaryLocked(runCtx)
	}

	errCh := make(chan error, 1)
	go func() {
		if err := s.httpServer.Serve(s.listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	if s.enableAutoUpdate {
		go s.runBackgroundAutoUpdate(runCtx)
	}

	canNative := canRunNativeWebView
	if s.canRunNativeFn != nil {
		canNative = s.canRunNativeFn
	}
	useNative := !s.noOpen && s.openFn == nil && canNative()
	if useNative {
		doneCh := make(chan struct{})
		s.nativeMu.Lock()
		s.nativeMode = true
		s.nativeDone = doneCh
		s.nativeMu.Unlock()
		closeNativeDone := sync.OnceFunc(func() { close(doneCh) })
		nativeWatchStop := make(chan struct{})
		nativeWatchDone := make(chan struct{})
		var serveErr atomic.Pointer[error]
		go func() {
			defer close(nativeWatchDone)
			select {
			case <-runCtx.Done():
				_ = s.Close()
			case err := <-errCh:
				if err != nil {
					serveErr.Store(&err)
					_ = s.Close()
				}
			case <-s.shutdownCh:
			case <-nativeWatchStop:
			}
		}()

		nativeErr := runNativeWebView(nativeWindowOpts{
			URL: s.URL(),
			OnReady: func(win nativeWindow) {
				s.nativeMu.Lock()
				select {
				case <-s.shutdownCh:
					s.nativeMu.Unlock()
					win.Close()
					return
				default:
					s.nativeWin = win
				}
				s.nativeMu.Unlock()
			},
			OnDestroyed: closeNativeDone,
			OnClosed: func() {
				s.nativeMu.Lock()
				s.nativeWin = nil
				s.nativeMu.Unlock()
				_ = s.Close()
			},
			CanClose: func() bool {
				return s.closing.Load() || !s.isBusy()
			},
			OnError: func(err error) {
				if err != nil && s.eng.UI != nil {
					s.eng.UI.Warn(i18n.T("WebView2 运行异常：", "WebView2 runtime error: ") + redact.ScrubLogText(err.Error(), append(s.eng.UI.Secrets(), s.token)...))
				}
			},
		})
		closeNativeDone()
		close(nativeWatchStop)
		<-nativeWatchDone
		if nativeErr == nil {
			_ = s.Close()
			if p := serveErr.Load(); p != nil {
				return *p
			}
			return nil
		}
		// Native WebView2 initialization failed: keep HTTP server alive and fall back to browser app window.
		if s.eng.UI != nil {
			s.eng.UI.Warn(i18n.T("原生 WebView2 启动失败，已回退浏览器模式：", "Native WebView2 startup failed; falling back to browser mode: ") + redact.ScrubLogText(nativeErr.Error(), append(s.eng.UI.Secrets(), s.token)...))
		}
		s.nativeMu.Lock()
		s.nativeMode = false
		s.nativeDone = nil
		s.nativeMu.Unlock()
		if p := serveErr.Load(); p != nil {
			return *p
		}
	}

	if !s.noOpen {
		s.writeGUIURLFile()
		s.markNonceLaunchWindow(s.now())
		scrubOpenErr := func(err error) error {
			return fmt.Errorf(i18n.T("启动图形界面窗口失败：%s", "failed to open GUI window: %s"), redact.ScrubLogText(err.Error(), s.eng.UI.Secrets()...))
		}
		cleanup, err := s.openBrowserWindow(s.URL())
		if err != nil {
			return scrubOpenErr(err)
		}
		s.setBrowserClean(cleanup)
		if s.openFn == nil && ownsInstanceLock {
			s.startBrowserReopenWatcher()
		}
	}
	if s.idleTimeout > 0 {
		go s.watchIdleShutdown(runCtx)
	}

	select {
	case <-runCtx.Done():
		_ = s.Close()
		return nil
	case <-s.shutdownCh:
		return nil
	case err := <-errCh:
		return err
	}
}

func (s *Server) watchIdleShutdown(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	startupGrace := max(30*time.Second, 3*s.idleTimeout)
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.shutdownCh:
			return
		case <-ticker.C:
			if s.opBusy.Load() {
				continue
			}
			now := s.now()
			if s.hasActiveReopenNonce(now) {
				continue
			}
			s.clientMu.Lock()
			ever, sse, lastHB := s.everConnected, s.sseClients, s.lastHeartbeat
			s.clientMu.Unlock()
			if !ever {
				if !s.startedAt.IsZero() && now.Sub(s.startedAt) > startupGrace {
					go func() { _ = s.Close() }()
					return
				}
				continue
			}
			if sse == 0 && !lastHB.IsZero() && now.Sub(lastHB) > s.idleTimeout {
				go func() { _ = s.Close() }()
				return
			}
		}
	}
}

func (s *Server) hostGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(strings.TrimSpace(r.Host))
		expected := strings.ToLower(s.boundAddr)
		_, port, _ := net.SplitHostPort(expected)
		if host != expected && host != "localhost:"+port {
			http.Error(w, "Forbidden host", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) validSecret(candidate, expected string) bool {
	return candidate != "" && expected != "" && subtle.ConstantTimeCompare([]byte(candidate), []byte(expected)) == 1
}

func (s *Server) validToken(candidate string) bool {
	return s.validSecret(candidate, s.token)
}

func (s *Server) isAuthenticated(r *http.Request) bool {
	if c, err := r.Cookie(sessionCookieName); err == nil && s.validToken(c.Value) {
		return true
	}
	return s.validToken(strings.TrimSpace(r.Header.Get(sessionHeaderName)))
}

func (s *Server) isAllowedOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return s.validToken(strings.TrimSpace(r.Header.Get(sessionHeaderName)))
	}
	_, port, _ := net.SplitHostPort(s.boundAddr)
	return strings.EqualFold(origin, "http://"+s.boundAddr) || strings.EqualFold(origin, "http://localhost:"+port)
}

func (s *Server) withAuth(method string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != method {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": i18n.T("方法不允许", "Method not allowed")})
			return
		}
		if !s.isAuthenticated(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": i18n.T("会话未授权，请重新打开工具窗口", "Session unauthorized; please reopen the window")})
			return
		}
		if method == http.MethodPost && !s.isAllowedOrigin(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": i18n.T("非法请求来源", "Forbidden request origin")})
			return
		}
		s.touchClient()
		h(w, r)
	}
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if qNonce := strings.TrimSpace(r.URL.Query().Get("nonce")); qNonce != "" {
		if r.Method != http.MethodGet || !s.consumeNonce(qNonce) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name: sessionCookieName, Value: s.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		})
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !s.isAuthenticated(r) {
		http.Error(w, "Unauthorized: please launch agent-onboard GUI directly.", http.StatusUnauthorized)
		return
	}
	s.touchClient()
	loc := i18n.Current()
	html := bytes.Replace(
		indexHTML,
		[]byte(`<html lang="zh-CN">`),
		[]byte(fmt.Sprintf(`<html lang="%s" data-ao-locale="%s">`, loc, loc)),
		1,
	)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(html)
}

func (s *Server) handleBasecoatCSS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	if r.Method == http.MethodGet {
		_, _ = w.Write(basecoatCSS)
	}
}

func (s *Server) serveAuthAsset(contentType string, data []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		if !s.isAuthenticated(r) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		s.touchClient()
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
	}
}

func (s *Server) rememberInventory(summary *engine.DeviceSummary) {
	if maps.Equal(s.updateBase.Components, summary.Components) {
		return
	}
	s.inventoryID++
	for id := range s.updateCache {
		if s.updateBase.Components[id] != summary.Components[id] {
			delete(s.updateCache, id)
		}
	}
	s.updateBase = engine.DeviceSummary{Components: maps.Clone(summary.Components)}
	for _, target := range summary.Targets {
		s.updateBase.Targets = append(s.updateBase.Targets, engine.TargetStatus{
			TargetID: target.TargetID, Installed: target.Installed, Version: target.Version,
			RequiredDeps: slices.Clone(target.RequiredDeps),
		})
	}
}

func (s *Server) clearUpdateCache() {
	s.updateCacheMu.Lock()
	defer s.updateCacheMu.Unlock()
	s.localSeq++
	s.inventoryID++
	s.updateSeq++
	if s.updateCancel != nil {
		s.updateCancel()
		s.updateCancel = nil
	}
	s.updateBase = engine.DeviceSummary{}
	s.updateCache = nil
}

func (s *Server) touchClient() {
	s.clientMu.Lock()
	s.everConnected = true
	s.lastHeartbeat = time.Now()
	s.clientMu.Unlock()
}

type beforeWriteResponseWriter struct {
	http.ResponseWriter
	beforeWrite func()
}

func (bw *beforeWriteResponseWriter) WriteHeader(code int) {
	if bw.beforeWrite != nil {
		bw.beforeWrite()
	}
	bw.ResponseWriter.WriteHeader(code)
}

func (bw *beforeWriteResponseWriter) Write(p []byte) (int, error) {
	if bw.beforeWrite != nil {
		bw.beforeWrite()
	}
	return bw.ResponseWriter.Write(p)
}

func (s *Server) withExclusiveOp(w http.ResponseWriter, fn func(http.ResponseWriter)) {
	s.opMu.Lock()
	if s.closing.Load() {
		s.opMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": i18n.T("服务正在关闭，无法启动新任务", "Server is shutting down; cannot start a new task")})
		return
	}
	if s.opBusy.Load() {
		s.opMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": i18n.T("当前已有任务正在执行，请等待完成", "Another task is already running; please wait")})
		return
	}
	s.opBusy.Store(true)
	s.hub.BroadcastStatus(true)
	s.opMu.Unlock()
	releaseBusy := sync.OnceFunc(func() {
		s.touchClient()
		s.opMu.Lock()
		if !s.closing.Load() {
			s.opBusy.Store(false)
			s.hub.BroadcastStatus(false)
		}
		s.opMu.Unlock()
	})
	defer releaseBusy()
	fn(&beforeWriteResponseWriter{ResponseWriter: w, beforeWrite: releaseBusy})
}

func (s *Server) checkSelfUpdate(ctx context.Context) (string, error) {
	result, err := s.eng.CheckSelfUpdate(ctx, engine.UpdateOptions{})
	if err != nil || !result.UpdateAvailable {
		return "", err
	}
	return result.RemoteVersion, nil
}

func (s *Server) requestSelfUpdate(ctx context.Context, download bool) (string, bool, error) {
	s.stageMu.Lock()
	s.manualUpdate = true
	if s.stagedUpdate != nil {
		version := s.stagedUpdate.RemoteVersion
		s.stageMu.Unlock()
		return version, true, nil
	}
	s.stageMu.Unlock()

	timeout := selfUpdateCheckTimeout
	if download {
		timeout = selfUpdateDownloadTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var version string
	var staged *selfupdate.StagedUpdate
	if download {
		result, err := s.eng.StageSelfUpdate(ctx, engine.UpdateOptions{})
		if err != nil {
			return "", false, err
		}
		if result.UpdateAvailable {
			version, staged = result.RemoteVersion, result
		}
	} else {
		var err error
		version, err = s.checkSelfUpdate(ctx)
		if err != nil {
			return "", false, err
		}
	}
	s.stageMu.Lock()
	defer s.stageMu.Unlock()
	if s.closing.Load() && staged != nil {
		staged.Cleanup()
		return "", false, context.Canceled
	}
	s.availableVersion, s.stagedUpdate = version, staged
	s.hub.BroadcastSelfUpdate(version, staged != nil)
	return version, staged != nil, nil
}

func (s *Server) runBackgroundAutoUpdate(ctx context.Context) {
	if os.Getenv(envNoAutoUpdate) == "1" {
		return
	}
	if s.autoUpdateDelay > 0 {
		timer := time.NewTimer(s.autoUpdateDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.shutdownCh:
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	s.stageMu.Lock()
	manual := s.manualUpdate
	s.stageMu.Unlock()
	if manual || !s.eng.CanBackgroundSelfUpdate() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, selfUpdateCheckTimeout)
	defer cancel()
	version, err := s.checkSelfUpdate(ctx)
	if err != nil || version == "" || ctx.Err() != nil {
		return
	}
	s.stageMu.Lock()
	defer s.stageMu.Unlock()
	if !s.manualUpdate {
		s.availableVersion = version
		s.hub.BroadcastSelfUpdate(version, false)
	}
}

type targetIDReq struct {
	TargetID string `json:"target_id"`
}

type configureReq struct {
	TargetID       string            `json:"target_id"`
	BaseURL        string            `json:"base_url"`
	APIKey         string            `json:"api_key"`
	Model          string            `json:"model"`
	OpusModel      string            `json:"opus_model,omitempty"`
	SonnetModel    string            `json:"sonnet_model,omitempty"`
	HaikuModel     string            `json:"haiku_model,omitempty"`
	AuthMode       string            `json:"auth_mode,omitempty"`
	Presets        map[string]bool   `json:"presets,omitempty"`
	PresetValues   map[string]string `json:"preset_values,omitempty"`
	PresetExplicit bool              `json:"preset_explicit,omitempty"`
}

type testConfigReq struct {
	TargetID string `json:"target_id"`
	BaseURL  string `json:"base_url"`
	APIKey   string `json:"api_key"`
	Model    string `json:"model"`
	AuthMode string `json:"auth_mode,omitempty"`
}

func (s *Server) handleInspect(w http.ResponseWriter, r *http.Request) {
	s.touchClient()
	if r.URL.Query().Get("diagnostics") == "1" {
		summary, err := s.eng.InspectDeviceWithOptions(r.Context(), engine.InspectOptions{Diagnostics: true})
		if err != nil {
			writeErrJSON(w, http.StatusInternalServerError, err, s.eng.UI.Secrets())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "summary": map[string]any{
			"advanced_items":      summary.AdvancedItems,
			"advanced_warn_count": summary.AdvancedWarnCount,
			"advanced_fail_count": summary.AdvancedFailCount,
		}})
		return
	}
	query := r.URL.Query()
	updatesOnly := query.Get("updates_only") == "1" || strings.EqualFold(query.Get("updates_only"), "true")
	if id := query.Get("component_id"); updatesOnly && id != "" {
		s.handleDetailVersion(w, r, id)
		return
	}
	checkUpdates := updatesOnly || query.Get("check_updates") == "1" || strings.EqualFold(query.Get("check_updates"), "true")
	ctx := r.Context()
	s.updateCacheMu.Lock()
	if !updatesOnly {
		s.localSeq++
	}
	if checkUpdates {
		if s.updateCancel != nil {
			s.updateCancel()
		}
		s.updateSeq++
		ctx, s.updateCancel = context.WithCancel(ctx)
		defer s.updateCancel()
	}
	localSeq, updateSeq := s.localSeq, s.updateSeq
	components := s.updateBase.Components
	s.updateCacheMu.Unlock()

	var summary *engine.DeviceSummary
	if !updatesOnly {
		var err error
		summary, err = s.eng.InspectDeviceWithOptions(ctx, engine.InspectOptions{ComponentsOnly: query.Get("components_only") == "1"})
		if err != nil {
			writeErrJSON(w, http.StatusInternalServerError, err, s.eng.UI.Secrets())
			return
		}
		components = summary.Components
	}
	var updates map[string]engine.ComponentUpdateInfo
	if checkUpdates {
		updates = s.eng.CheckComponentUpdatesOnly(ctx, components, "")
	}

	s.updateCacheMu.Lock()
	if ctx.Err() != nil || (!updatesOnly && localSeq != s.localSeq) || (checkUpdates && updateSeq != s.updateSeq) {
		s.updateCacheMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "stale": true})
		return
	}
	if summary != nil {
		s.rememberInventory(summary)
	}
	if checkUpdates {
		for id := range updates {
			if components[id] != s.updateBase.Components[id] {
				delete(updates, id)
			}
		}
		s.updateCache = updates
	}
	resp := map[string]any{"ok": true, "inventory_id": s.inventoryID}
	if updatesOnly {
		versionView := engine.DeviceSummary{
			Components: maps.Clone(s.updateBase.Components),
			Targets:    make([]engine.TargetStatus, len(s.updateBase.Targets)),
		}
		for i, target := range s.updateBase.Targets {
			target.RequiredDeps = slices.Clone(target.RequiredDeps)
			versionView.Targets[i] = target
		}
		inspect.ApplyComponentUpdates(&versionView, updates)
		states := make(map[string]string)
		for _, target := range versionView.Targets {
			states[target.TargetID] = target.EnvState
		}
		for id, update := range updates {
			component := versionView.Components[id]
			update.ConfirmedLatest, update.UpdateAvailable = component.ConfirmedLatest, component.UpdateAvailable
			updates[id] = update
		}
		resp["updates"], resp["env_states"] = maps.Clone(updates), states
	} else {
		inspect.ApplyComponentUpdates(summary, s.updateCache)
		resp["summary"], resp["busy"] = summary, s.opBusy.Load()
	}
	s.updateCacheMu.Unlock()
	if !updatesOnly {
		resp["proxy_signature"] = netutil.ProxySettingsSignature()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDetailVersion(w http.ResponseWriter, r *http.Request, id string) {
	s.updateCacheMu.Lock()
	components, inventoryID := s.updateBase.Components, s.inventoryID
	s.updateCacheMu.Unlock()
	component, ok := components[id]
	if !ok || component.Installed || !component.DynamicRemote {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false})
		return
	}
	updates := s.eng.CheckComponentUpdatesOnly(r.Context(), components, id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "inventory_id": inventoryID, "updates": updates})
}

func (s *Server) handleVersions(w http.ResponseWriter, r *http.Request) {
	s.touchClient()
	componentID := catalog.ResolveAlias(r.URL.Query().Get("component_id"))
	if strings.TrimSpace(componentID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": i18n.T("缺少 component_id 参数", "Missing component_id")})
		return
	}
	versions, err := s.eng.ListComponentVersions(r.Context(), componentID, 0)
	if err != nil {
		writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"component_id": componentID,
		"versions":     versions,
	})
}

func (s *Server) handleNetCheck(w http.ResponseWriter, r *http.Request) {
	if s.closing.Load() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": i18n.T("服务正在关闭", "Server is shutting down")})
		return
	}
	reqCtx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		select {
		case <-s.shutdownCh:
			cancel()
		case <-reqCtx.Done():
		}
	}()
	status := s.eng.CheckOfficialNetwork(reqCtx)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "netcheck": status})
}

func (s *Server) componentMatchesSnapshot(ctx context.Context, id string, item inspect.ComponentStatus) bool {
	current := s.eng.ProbeComponent(ctx, id)
	return current.Installed == item.Installed &&
		current.Managed == item.Managed &&
		current.Version == item.Version &&
		current.Location == item.Location &&
		current.PackageFullName == item.PackageFullName &&
		current.BundleVersion == item.BundleVersion
}

func (s *Server) snapshotForInventory(inventoryID uint64) (engine.DeviceSummary, bool) {
	s.updateCacheMu.Lock()
	defer s.updateCacheMu.Unlock()
	if inventoryID == 0 || inventoryID != s.inventoryID {
		return engine.DeviceSummary{}, false
	}
	view := engine.DeviceSummary{Components: maps.Clone(s.updateBase.Components)}
	inspect.ApplyComponentUpdates(&view, s.updateCache)
	return view, true
}

func (s *Server) singleComponentSelection(ctx context.Context, componentID string, inventoryID uint64, allowTakeover bool) (inspect.ComponentStatus, bool) {
	cid := catalog.ResolveAlias(componentID)
	view, ok := s.snapshotForInventory(inventoryID)
	if !ok {
		return inspect.ComponentStatus{}, false
	}
	item, ok := view.Components[cid]
	if !ok || allowTakeover && (!item.Installed || item.Managed || item.Driver != string(catalog.DriverNpm)) {
		return inspect.ComponentStatus{}, false
	}
	return item, s.componentMatchesSnapshot(ctx, cid, item)
}

func (s *Server) installSelection(ctx context.Context, target string, ids []string, inventoryID uint64) []string {
	recipe, ok := catalog.GetTargetRecipe(target)
	if !ok || recipe.ID != target || len(ids) == 0 || len(ids) > len(recipe.RequiredDeps)+1 {
		return nil
	}
	view, ok := s.snapshotForInventory(inventoryID)
	if !ok {
		return nil
	}

	if _, ok := view.Components[recipe.MainComponentID]; !ok {
		return nil
	}
	var ordered []string
	for _, dep := range recipe.RequiredDeps {
		if slices.Contains(ids, dep.ComponentID) {
			ordered = append(ordered, dep.ComponentID)
		}
	}
	if slices.Contains(ids, recipe.MainComponentID) {
		ordered = append(ordered, recipe.MainComponentID)
	}
	if len(ordered) != len(ids) {
		return nil
	}
	for _, id := range ordered {
		item, ok := view.Components[id]
		if !ok || item.Installed && (!item.UpdateAvailable || item.UpdateFailed || (!item.Managed && item.Driver != string(catalog.DriverMSStore))) {
			return nil
		}
		if !s.componentMatchesSnapshot(ctx, id, item) {
			return nil
		}
	}
	return ordered
}

func (s *Server) handleInstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TargetID      string   `json:"target_id"`
		ComponentID   string   `json:"component_id"`
		ComponentIDs  []string `json:"component_ids"`
		InventoryID   uint64   `json:"inventory_id"`
		AllowTakeover bool     `json:"allow_takeover"`
		Version       string   `json:"version"`
	}
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	req.Version = strings.TrimSpace(req.Version)
	single := strings.TrimSpace(req.ComponentID) != ""
	if single && (req.TargetID != "" || req.ComponentIDs != nil || req.InventoryID == 0) || !single && (req.TargetID == "" || req.AllowTakeover || req.Version != "") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": i18n.T("安装参数无效", "Invalid install parameters")})
		return
	}
	s.withExclusiveOp(w, func(rw http.ResponseWriter) {
		var (
			selected []string
			item     inspect.ComponentStatus
		)
		if !single {
			selected = s.installSelection(r.Context(), req.TargetID, req.ComponentIDs, req.InventoryID)
			if len(selected) == 0 {
				writeJSON(rw, http.StatusBadRequest, map[string]any{"ok": false, "error": i18n.T("选择无效或组件状态已变化，请刷新后重新选择。", "Invalid selection or component status changed. Refresh and select again.")})
				return
			}
		} else {
			var ok bool
			item, ok = s.singleComponentSelection(r.Context(), req.ComponentID, req.InventoryID, req.AllowTakeover)
			if !ok {
				writeJSON(rw, http.StatusBadRequest, map[string]any{"ok": false, "error": i18n.T("选择无效或组件状态已变化，请刷新后重新选择。", "Invalid selection or component status changed. Refresh and select again.")})
				return
			}
		}
		defer s.clearUpdateCache()
		var (
			res *engine.InstallComponentsResult
			err error
		)
		if !single {
			s.hub.EmitInfo(i18n.T("开始安装或更新组件：", "Installing or updating components: ") + strings.Join(selected, ", "))
			res, err = s.eng.RunInstallComponents(r.Context(), selected)
		} else if req.Version != "" {
			s.hub.EmitInfo(i18n.Tf("开始安装 %s（%s）...", "Installing %s (%s)...", item.ID, req.Version))
			var takeover *engine.ComponentProbe
			if req.AllowTakeover {
				takeover = &engine.ComponentProbe{Location: item.Location, Version: item.Version}
			}
			res, err = s.eng.RunInstallComponentVersion(r.Context(), item.ID, req.Version, takeover)
		} else {
			s.hub.EmitInfo(i18n.T("开始安装或更新组件：", "Installing or updating component: ") + item.ID)
			if req.AllowTakeover {
				res, err = s.eng.RunInstallExternalTakeover(r.Context(), item.ID, item.Location, item.Version)
			} else {
				res, err = s.eng.RunInstallSingleComponent(r.Context(), item.ID)
			}
		}
		secrets := s.eng.UI.Secrets()
		var results []engine.ComponentInstallResult
		if res != nil {
			results = make([]engine.ComponentInstallResult, len(res.Results))
			for i, item := range res.Results {
				item.Detail = redact.ScrubLogText(item.Detail, secrets...)
				results[i] = item
			}
		}
		if err != nil {
			writeJSON(rw, http.StatusOK, map[string]any{"ok": false, "results": results, "error": redact.ScrubLogText(err.Error(), secrets...)})
			return
		}
		writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "results": results})
	})
}

func (s *Server) handleConfigure(w http.ResponseWriter, r *http.Request) {
	var req configureReq
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.APIKey) != "" {
		s.eng.UI.RegisterSecret(req.APIKey)
	}
	directReq := engine.DirectConfigureOptions{
		Agent:          catalog.ResolveAlias(req.TargetID),
		BaseURL:        req.BaseURL,
		APIKey:         req.APIKey,
		Model:          req.Model,
		OpusModel:      req.OpusModel,
		SonnetModel:    req.SonnetModel,
		HaikuModel:     req.HaikuModel,
		AuthMode:       req.AuthMode,
		Presets:        req.Presets,
		PresetValues:   req.PresetValues,
		PresetExplicit: req.PresetExplicit,
	}
	s.withExclusiveOp(w, func(rw http.ResponseWriter) {
		res, err := s.eng.ConfigureDirect(r.Context(), directReq)
		if err != nil {
			writeErrJSON(rw, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}
		secrets := s.eng.UI.Secrets()
		var warnings []string
		if len(res.Warnings) > 0 {
			warnings = make([]string, len(res.Warnings))
			for i, warn := range res.Warnings {
				warnings[i] = redact.ScrubLogText(warn, secrets...)
			}
		}
		writeJSON(rw, http.StatusOK, map[string]any{
			"ok":            true,
			"written_paths": res.WrittenPaths,
			"warnings":      warnings,
			"base_url":      redact.ScrubLogText(res.BaseURL, secrets...),
		})
	})
}

func (s *Server) handleProfileKey(w http.ResponseWriter, r *http.Request) {
	var req targetIDReq
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	tid := catalog.ResolveAlias(req.TargetID)
	if strings.TrimSpace(tid) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": i18n.T("缺少 target_id 参数", "Missing target_id")})
		return
	}
	key, found, err := s.eng.ReadSavedAPIKey(tid)
	if err != nil {
		writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
		return
	}
	if found && key != "" && s.eng.UI != nil {
		s.eng.UI.RegisterSecret(key)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"found":   found,
		"api_key": key,
	})
}

func (s *Server) handlePresets(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TargetID     string            `json:"target_id"`
		Presets      map[string]bool   `json:"presets"`
		PresetValues map[string]string `json:"preset_values,omitempty"`
	}
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	targetID := catalog.ResolveAlias(req.TargetID)
	s.withExclusiveOp(w, func(rw http.ResponseWriter) {
		res, err := s.eng.ApplyPresetsWithValues(r.Context(), targetID, req.Presets, req.PresetValues, true)
		if err != nil {
			writeErrJSON(rw, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}
		resp := map[string]any{"ok": true}
		if res != nil {
			resp["written_paths"] = res.WrittenPaths
		}
		writeJSON(rw, http.StatusOK, resp)
	})
}

func (s *Server) handleTestConfig(w http.ResponseWriter, r *http.Request) {
	var req testConfigReq
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.APIKey) != "" {
		s.eng.UI.RegisterSecret(req.APIKey)
	}
	directReq := engine.DirectConfigureOptions{
		Agent:    catalog.ResolveAlias(req.TargetID),
		BaseURL:  req.BaseURL,
		APIKey:   req.APIKey,
		Model:    req.Model,
		AuthMode: req.AuthMode,
	}
	s.withExclusiveOp(w, func(rw http.ResponseWriter) {
		res, err := s.eng.TestConfigDirect(r.Context(), directReq)
		if err != nil {
			writeErrJSON(rw, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}
		secrets := s.eng.UI.Secrets()
		modelSecrets := redact.CollectEnvSecrets(secrets...)
		scrubbedModels := make([]string, len(res.Models))
		for i, m := range res.Models {
			scrubbedModels[i] = redact.Redact(redact.StripANSI(m), modelSecrets...)
		}
		writeJSON(rw, http.StatusOK, map[string]any{
			"ok":               true,
			"target_id":        res.AgentID,
			"gateway_ok":       res.GatewayOK,
			"chat_ok":          res.ChatOK,
			"base_url":         redact.ScrubLogText(res.BaseURL, secrets...),
			"url_corrected":    res.URLCorrected,
			"auth_mode":        res.AuthMode,
			"models":           scrubbedModels,
			"model_count":      res.ModelCount,
			"tested_model":     redact.Redact(redact.StripANSI(res.TestedModel), modelSecrets...),
			"reply_text":       redact.ScrubLogText(res.ReplyText, secrets...),
			"latency_ms":       res.LatencyMs,
			"chat_status_code": res.ChatStatusCode,
			"quota_likely":     res.QuotaLikely,
			"chat_error":       redact.ScrubLogText(res.ChatError, secrets...),
		})
	})
}

func (s *Server) handleAuditModel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TargetID string `json:"target_id"`
		BaseURL  string `json:"base_url"`
		APIKey   string `json:"api_key"`
		Model    string `json:"model"`
		AuthMode string `json:"auth_mode,omitempty"`
	}
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.APIKey) != "" {
		s.eng.UI.RegisterSecret(req.APIKey)
	}
	auditReq := engine.AuditModelOptions{
		Agent:    catalog.ResolveAlias(req.TargetID),
		BaseURL:  req.BaseURL,
		APIKey:   req.APIKey,
		Model:    req.Model,
		AuthMode: req.AuthMode,
	}
	s.withExclusiveOp(w, func(rw http.ResponseWriter) {
		rep, err := s.eng.AuditModelDirect(r.Context(), auditReq)
		if err != nil {
			writeErrJSON(rw, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}
		writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "report": rep})
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TargetID    string `json:"target_id"`
		DeviceAuth  bool   `json:"device_auth"`
		PrepareOnly bool   `json:"prepare_only"`
		Relogin     bool   `json:"relogin"`
	}
	if decodeOrBadRequest(w, r, &req) {
		targetID := catalog.ResolveAlias(req.TargetID)
		s.withExclusiveOp(w, func(rw http.ResponseWriter) {
			res, err := s.eng.RunOfficialLogin(r.Context(), engine.OfficialLoginOptions{
				AgentID: targetID, DeviceAuth: req.DeviceAuth, PrepareOnly: req.PrepareOnly, Relogin: req.Relogin, SpawnWindow: true,
			})
			if err != nil {
				writeErrJSON(rw, http.StatusOK, err, s.eng.UI.Secrets())
				return
			}
			if res != nil {
				for i, warn := range res.Warnings {
					res.Warnings[i] = redact.ScrubLogText(warn, s.eng.UI.Secrets()...)
				}
			}
			writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "result": res})
		})
	}
}

func (s *Server) handleAuthActivate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TargetID string `json:"target_id"`
		Mode     string `json:"mode"`
	}
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "oauth" && mode != "api_key" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid mode"})
		return
	}
	targetID := catalog.ResolveAlias(req.TargetID)
	s.withExclusiveOp(w, func(rw http.ResponseWriter) {
		var (
			res *engine.AuthSwitchResult
			err error
		)
		if mode == "oauth" {
			res, err = s.eng.ActivateOfficialAuth(r.Context(), targetID)
		} else {
			res, err = s.eng.ActivateSavedAPIKey(r.Context(), targetID)
		}
		if err != nil {
			writeErrJSON(rw, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}
		if res != nil {
			secrets := s.eng.UI.Secrets()
			for i, warn := range res.Warnings {
				scrubbed := redact.ScrubLogText(warn, secrets...)
				res.Warnings[i] = scrubbed
				if strings.TrimSpace(scrubbed) != "" {
					s.eng.UI.Warn(scrubbed)
				}
			}
		}
		writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "result": res})
	})
}

func (s *Server) handleWorkspace(w http.ResponseWriter, r *http.Request) {
	var req targetIDReq
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	targetID := catalog.ResolveAlias(req.TargetID)
	s.withExclusiveOp(w, func(rw http.ResponseWriter) {
		target, err := s.eng.LaunchTarget(r.Context(), targetID)
		if err != nil {
			writeErrJSON(rw, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}
		writeJSON(rw, http.StatusOK, map[string]any{
			"ok":            true,
			"workspace_dir": target,
			"target":        target,
		})
	})
}

func isUNCOrDevicePath(p string) bool {
	s := strings.TrimSpace(p)
	if len(s) < 2 {
		return false
	}
	isSlash := func(b byte) bool { return b == '\\' || b == '/' }
	return (isSlash(s[0]) && isSlash(s[1])) || (len(s) >= 4 && isSlash(s[0]) && s[1] == '?' && s[2] == '?' && isSlash(s[3]))
}

func (s *Server) handleWorkspaceDir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Pick         bool   `json:"pick"`
		Reset        bool   `json:"reset"`
		WorkspaceDir string `json:"workspace_dir"`
		InitialDir   string `json:"initial_dir"`
	}
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	if (!req.Reset && !req.Pick && isUNCOrDevicePath(req.WorkspaceDir)) || (req.Pick && isUNCOrDevicePath(req.InitialDir)) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": i18n.T("不支持网络共享或设备路径（UNC）", "UNC or device paths are not supported")})
		return
	}
	s.withExclusiveOp(w, func(rw http.ResponseWriter) {
		targetDir := strings.TrimSpace(req.WorkspaceDir)
		switch {
		case req.Reset:
			targetDir = ""
		case req.Pick:
			title := i18n.T("选择 CLI 项目启动目录", "Choose CLI Project Workspace Folder")
			picked, cancelled, err := s.pickFolderFn(s.nativeWindowHWND(), strings.TrimSpace(req.InitialDir), title)
			if err != nil {
				writeErrJSON(rw, http.StatusOK, err, s.eng.UI.Secrets())
				return
			}
			if cancelled || strings.TrimSpace(picked) == "" {
				writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "cancelled": true})
				return
			}
			targetDir = picked
		}
		if isUNCOrDevicePath(targetDir) {
			writeJSON(rw, http.StatusBadRequest, map[string]any{"ok": false, "error": i18n.T("不支持网络共享或设备路径（UNC）", "UNC or device paths are not supported")})
			return
		}
		effective, custom, err := s.eng.SetWorkspaceDir(targetDir)
		if err != nil {
			writeErrJSON(rw, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}
		writeJSON(rw, http.StatusOK, map[string]any{
			"ok":               true,
			"workspace_dir":    effective,
			"custom_workspace": custom,
		})
	})
}

func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Download bool `json:"download"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": i18n.T("请求参数格式错误", "Invalid request payload")})
		return
	}
	s.withExclusiveOp(w, func(rw http.ResponseWriter) {
		switch reason := s.eng.SelfUpdateBlockReason(); reason {
		case "dev", "zip_preview":
			s.eng.UI.Warn(i18n.T(
				"当前处于开发版本或压缩包预览目录，已跳过 agent-onboard 本体在线更新。",
				"Running a dev build or from an archive preview folder; skipped agent-onboard self-update.",
			))
			writeJSON(rw, http.StatusOK, map[string]any{
				"ok":                  true,
				"self_update_skipped": true,
			})
			return
		case "unwritable":
			if req.Download {
				msg := i18n.T(
					"当前程序目录无写入权限，无法在线替换本体；请将 agent-onboard 移动到可写目录或手动下载覆盖。",
					"The current executable directory is not writable for online self-update. Move agent-onboard to a writable folder or replace it manually.",
				)
				s.eng.UI.Warn(msg)
				writeJSON(rw, http.StatusOK, map[string]any{"ok": false, "error": msg})
				return
			}
			checkCtx, cancel := context.WithTimeout(r.Context(), selfUpdateCheckTimeout)
			version, selfErr := s.checkSelfUpdate(checkCtx)
			cancel()
			if selfErr != nil {
				safeErr := redact.ScrubLogText(selfErr.Error(), append(s.eng.UI.Secrets(), s.token)...)
				s.eng.UI.Warn(i18n.T("检查 agent-onboard 本体更新失败：", "Failed to check agent-onboard update: ") + safeErr)
				writeJSON(rw, http.StatusOK, map[string]any{
					"ok":    false,
					"error": safeErr,
				})
				return
			}
			if version != "" {
				s.eng.UI.Warn(i18n.Tf(
					"发现 agent-onboard 新版本 %s，但当前程序目录无写入权限；请移至可写目录或手动下载覆盖。",
					"agent-onboard %s is available, but the executable directory is not writable. Move it to a writable folder or replace it manually.",
					version,
				))
				writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "self_update_manual": version})
				return
			}
			s.eng.UI.OK(i18n.T("agent-onboard 本体已是最新版本：", "agent-onboard is already up to date: ") + s.eng.Version)
			writeJSON(rw, http.StatusOK, map[string]any{"ok": true})
			return
		}
		version, ready, selfErr := s.requestSelfUpdate(r.Context(), req.Download)
		if selfErr != nil {
			safeErr := redact.ScrubLogText(selfErr.Error(), append(s.eng.UI.Secrets(), s.token)...)
			s.eng.UI.Warn(i18n.T("检查或下载 agent-onboard 本体更新失败：", "Failed to check or download agent-onboard update: ") + safeErr)
			writeJSON(rw, http.StatusOK, map[string]any{
				"ok":    false,
				"error": safeErr,
			})
			return
		}
		if ready {
			s.eng.UI.OK(i18n.Tf(
				"agent-onboard 新版本 %s 已下载，请点击顶部「重启更新」原地切换。",
				"agent-onboard %s is staged and ready. Click 'Restart & Update' in the title bar to apply.",
				version,
			))
			writeJSON(rw, http.StatusOK, map[string]any{
				"ok":                true,
				"self_update_ready": version,
			})
			return
		}
		if version != "" {
			writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "self_update_available": version})
			return
		}
		s.eng.UI.OK(i18n.T("agent-onboard 本体已是最新版本：", "agent-onboard is already up to date: ") + s.eng.Version)
		writeJSON(rw, http.StatusOK, map[string]any{"ok": true})
	})
}

func (s *Server) handleUninstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TargetID    string `json:"target_id"`
		InventoryID uint64 `json:"inventory_id"`
	}
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	resolvedTarget := catalog.ResolveAlias(req.TargetID)
	isSelf := resolvedTarget == "self"
	if resolvedTarget == "" || (!isSelf && req.InventoryID == 0) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": i18n.T("卸载参数无效", "Invalid uninstall parameters")})
		return
	}
	s.withExclusiveOp(w, func(rw http.ResponseWriter) {
		var expected *engine.ComponentProbe
		if !isSelf {
			item, ok := s.singleComponentSelection(r.Context(), resolvedTarget, req.InventoryID, false)
			if !ok || !item.Installed {
				writeJSON(rw, http.StatusBadRequest, map[string]any{"ok": false, "error": i18n.T("选择无效或组件状态已变化，请刷新后重新选择。", "Invalid selection or component status changed. Refresh and select again.")})
				return
			}
			p := engine.ComponentStatusProbe(item)
			expected = &p
		}
		defer s.clearUpdateCache()
		err := s.eng.RunUninstall(r.Context(), engine.UninstallOptions{
			Target:   resolvedTarget,
			Yes:      true,
			Expected: expected,
		})
		if err != nil {
			writeErrJSON(rw, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}
		if isSelf {
			s.purgeWebViewOnClose.Store(true)
			s.closing.Store(true)
			writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "self_exit": true})
			go func() {
				time.Sleep(300 * time.Millisecond)
				_ = s.Close()
			}()
			return
		}
		writeJSON(rw, http.StatusOK, map[string]any{"ok": true})
	})
}

func (s *Server) handleUpdateRestart(w http.ResponseWriter, _ *http.Request) {
	s.withExclusiveOp(w, func(rw http.ResponseWriter) {
		s.stageMu.Lock()
		staged := s.stagedUpdate
		s.stagedUpdate = nil
		s.stageMu.Unlock()

		if staged == nil || !staged.UpdateAvailable {
			writeJSON(rw, http.StatusBadRequest, map[string]any{"ok": false, "error": i18n.T("当前没有已就绪的更新包，请先检查更新", "No staged update available; check for updates first")})
			return
		}

		res, err := s.eng.CommitSelfUpdate(staged)
		if err != nil {
			staged.Cleanup()
			s.hub.BroadcastSelfUpdate(staged.RemoteVersion, false)
			writeErrJSON(rw, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}

		targetExe := res.TargetPath
		spawner := s.restartSpawner
		x, y, hasPos := s.captureNativeWindowPos()
		if spawner != nil {
			s.stageMu.Lock()
			s.pendingRestartFn = func() { _ = spawner(targetExe, x, y, hasPos) }
			s.stageMu.Unlock()
		}
		s.closing.Store(true)
		writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "reloading": true, "version": res.RemoteVersion})
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}

		go func() {
			time.Sleep(100 * time.Millisecond)
			_ = s.Close()
		}()
	})
}

func (s *Server) handleHeartbeat(w http.ResponseWriter, _ *http.Request) {
	s.touchClient()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "busy": s.opBusy.Load(), "version": s.eng.Version})
}

func (s *Server) handleShutdown(w http.ResponseWriter, _ *http.Request) {
	s.opMu.Lock()
	if s.opBusy.Load() && !s.closing.Load() {
		s.opMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": i18n.T("当前已有任务正在执行，请等待完成后再退出", "Another task is running; wait for completion before shutting down")})
		return
	}
	s.closing.Store(true)
	s.opMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	go func() {
		time.Sleep(150 * time.Millisecond)
		_ = s.Close()
	}()
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	s.clientMu.Lock()
	s.everConnected = true
	s.sseClients++
	s.lastHeartbeat = time.Now()
	s.clientMu.Unlock()
	defer func() {
		s.clientMu.Lock()
		if s.sseClients > 0 {
			s.sseClients--
		}
		s.lastHeartbeat = time.Now()
		s.clientMu.Unlock()
	}()

	ch, history := s.hub.Subscribe()
	defer s.hub.Unsubscribe(ch)
	for _, line := range history {
		writeSSE(w, "log", line)
	}
	writeSSE(w, "status", map[string]any{"busy": s.opBusy.Load()})
	s.stageMu.Lock()
	version, ready := s.availableVersion, s.stagedUpdate != nil
	s.stageMu.Unlock()
	if version != "" {
		writeSSE(w, "self_update", map[string]any{"version": version, "ready": ready})
	}
	flusher.Flush()

	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.shutdownCh:
			return
		case evt, open := <-ch:
			if !open {
				return
			}
			writeSSE(w, evt.Event, evt.Data)
			flusher.Flush()
		case <-ping.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func writeSSE(w io.Writer, event string, data any) {
	if raw, err := json.Marshal(data); err == nil {
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, raw)
	}
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	defer r.Body.Close()
	limited := http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("unexpected trailing JSON token")
		}
		return err
	}
	return nil
}

func decodeOrBadRequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := decodeJSONBody(w, r, dst); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": i18n.T("请求参数格式错误", "Invalid request payload")})
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func errJSONPayload(err error, secrets []string) map[string]any {
	resp := map[string]any{"ok": false, "error": redact.ScrubLogText(err.Error(), secrets...)}
	var ue *ui.UserError
	if errors.As(err, &ue) {
		if ue.Code != "" {
			resp["code"] = ue.Code
		}
		resp["title"] = redact.ScrubLogText(ue.Title, secrets...)
		resp["cause"] = redact.ScrubLogText(ue.Cause, secrets...)
		if len(ue.Fix) > 0 {
			fixes := make([]string, 0, len(ue.Fix))
			for _, f := range ue.Fix {
				fixes = append(fixes, redact.ScrubLogText(f, secrets...))
			}
			resp["fix"] = fixes
		}
	}
	return resp
}

func writeErrJSON(w http.ResponseWriter, status int, err error, secrets []string) {
	if err == nil {
		writeJSON(w, status, map[string]any{"ok": true})
		return
	}
	writeJSON(w, status, errJSONPayload(err, secrets))
}

type sseEvent struct {
	Event string
	Data  any
}

type logHub struct {
	mu      sync.Mutex
	maxHist int
	history []string
	pending bytes.Buffer
	subs    map[chan sseEvent]struct{}
}

func newLogHub(maxHist int) *logHub {
	return &logHub{maxHist: maxHist, subs: map[chan sseEvent]struct{}{}}
}

func (h *logHub) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pending.Write(p)
	data := h.pending.Bytes()
	lastNL := bytes.LastIndexByte(data, '\n')
	if lastNL < 0 {
		return len(p), nil
	}
	complete := string(data[:lastNL])
	rem := append([]byte(nil), data[lastNL+1:]...)
	h.pending.Reset()
	h.pending.Write(rem)
	for _, rawLine := range strings.Split(complete, "\n") {
		if line := strings.TrimRight(rawLine, "\r"); strings.TrimSpace(line) != "" {
			h.appendLocked(line)
		}
	}
	return len(p), nil
}

func (h *logHub) EmitInfo(msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.appendLocked("• " + msg)
}

func (h *logHub) appendLocked(line string) {
	h.history = append(h.history, line)
	if len(h.history) > h.maxHist {
		h.history = h.history[len(h.history)-h.maxHist:]
	}
	h.broadcastLocked(sseEvent{Event: "log", Data: line})
}

func (h *logHub) BroadcastStatus(busy bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.broadcastLocked(sseEvent{Event: "status", Data: map[string]any{"busy": busy}})
}

func (h *logHub) BroadcastSelfUpdate(version string, ready bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.broadcastLocked(sseEvent{Event: "self_update", Data: map[string]any{"version": version, "ready": ready}})
}

func (h *logHub) broadcastLocked(evt sseEvent) {
	for ch := range h.subs {
		select {
		case ch <- evt:
		default:
			if evt.Event != "log" {
				select {
				case <-ch:
				default:
				}
				select {
				case ch <- evt:
				default:
				}
			}
		}
	}
}

func (h *logHub) Subscribe() (chan sseEvent, []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch := make(chan sseEvent, 64)
	h.subs[ch] = struct{}{}
	return ch, append([]string(nil), h.history...)
}

func (h *logHub) Unsubscribe(ch chan sseEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.subs[ch]; ok {
		delete(h.subs, ch)
		close(ch)
	}
}

func removeDirBestEffort(dir string) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	for i := 0; i < 4; i++ {
		if os.RemoveAll(dir) == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}
