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
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/selfupdate"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

//go:embed assets/index.html
var indexHTML []byte

//go:embed assets/basecoat.min.css
var basecoatCSS []byte

const (
	sessionCookieName      = "ao_session"
	sessionHeaderName      = "X-Session-Token"
	defaultShutdownTimeout = 8 * time.Second
	defaultAutoUpdateDelay = 1500 * time.Millisecond
	rebindRetryTimeout     = 1500 * time.Millisecond
	maxLogHistoryLines     = 200

	envGUIAddr       = "AGENT_ONBOARD_GUI_ADDR"
	envGUIToken      = "AGENT_ONBOARD_GUI_TOKEN"
	envGUIReattach   = "AGENT_ONBOARD_GUI_NO_OPEN"
	envGUIProfileDir = "AGENT_ONBOARD_GUI_PROFILE_DIR"
	envGUIPos        = "AGENT_ONBOARD_GUI_POS"
	envNoAutoUpdate  = "AGENT_ONBOARD_NO_AUTO_UPDATE"
)

type nativeWindow interface {
	Close()
	Pos() (x, y int, ok bool)
}

type Options struct {
	Engine              *engine.Engine
	ListenAddr          string
	Token               string
	OpenBrowser         func(url string) (cleanup func(), err error)
	IdleShutdownTimeout time.Duration
	NoOpen              bool
	ReattachWindow      bool
	ProfileDir          string
	EnableAutoUpdate    *bool
	AutoUpdateDelay     time.Duration
	RestartSpawner      func(exePath, addr, token, profileDir string) error
}

type Server struct {
	eng                  *engine.Engine
	token                string
	listenAddr           string
	boundAddr            string
	openFn               func(url string) (func(), error)
	idleTimeout          time.Duration
	noOpen               bool
	reattachWindow       bool
	profileDir           string
	enableAutoUpdate     bool
	autoUpdateDelay      time.Duration
	restartSpawner       func(exePath, addr, token, profileDir string) error
	customRestartSpawner bool
	httpServer           *http.Server
	listener             net.Listener
	browserClean         func()
	nativeMode           bool
	nativeMu             sync.Mutex
	nativeWin            nativeWindow
	nativeDone           chan struct{}
	shutdownOnce         sync.Once
	shutdownCh           chan struct{}
	cancelRun            context.CancelFunc
	restarting           atomic.Bool

	opMu   sync.Mutex
	opBusy atomic.Bool
	hub    *logHub

	stageMu          sync.Mutex
	stageFetchMu     sync.Mutex
	stagedUpdate     *selfupdate.StagedUpdate
	pendingRestartFn func()

	startedAt     time.Time
	clientMu      sync.Mutex
	everConnected bool
	sseClients    int
	lastHeartbeat time.Time
}

func Run(ctx context.Context, opts Options) error {
	if addr := strings.TrimSpace(os.Getenv(envGUIAddr)); addr != "" {
		if strings.TrimSpace(opts.ListenAddr) == "" {
			opts.ListenAddr = addr
		}
		_ = os.Unsetenv(envGUIAddr)
	}
	if tok := strings.TrimSpace(os.Getenv(envGUIToken)); tok != "" {
		if strings.TrimSpace(opts.Token) == "" {
			opts.Token = tok
		}
		_ = os.Unsetenv(envGUIToken)
	}
	if os.Getenv(envGUIReattach) == "1" {
		opts.ReattachWindow = true
		_ = os.Unsetenv(envGUIReattach)
	}
	if prof := strings.TrimSpace(os.Getenv(envGUIProfileDir)); prof != "" {
		if strings.TrimSpace(opts.ProfileDir) == "" {
			opts.ProfileDir = prof
		}
		_ = os.Unsetenv(envGUIProfileDir)
	}
	srv, err := NewServer(opts)
	if err != nil {
		return err
	}
	return srv.Serve(ctx)
}

func listenLoopback(addr string, allowRetry bool) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err == nil || !allowRetry {
		return ln, err
	}
	deadline := time.Now().Add(rebindRetryTimeout)
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		if ln, err = net.Listen("tcp", addr); err == nil {
			return ln, nil
		}
	}
	return nil, err
}

func NewServer(opts Options) (*Server, error) {
	if opts.Engine == nil {
		return nil, errors.New("GUI 启动失败：Engine 为空")
	}
	token := strings.TrimSpace(opts.Token)
	if token == "" {
		tokBytes := make([]byte, 32)
		if _, err := rand.Read(tokBytes); err != nil {
			return nil, fmt.Errorf("生成会话密钥失败：%w", err)
		}
		token = hex.EncodeToString(tokBytes)
	}
	addr := strings.TrimSpace(opts.ListenAddr)
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	allowRetry := opts.ReattachWindow || (!strings.HasSuffix(addr, ":0") && addr != "")
	ln, err := listenLoopback(addr, allowRetry)
	if err != nil {
		return nil, fmt.Errorf("监听本地回环端口失败：%w", err)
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

	customRestartSpawner := opts.RestartSpawner != nil
	restartSpawner := opts.RestartSpawner
	if restartSpawner == nil {
		restartSpawner = spawnRestartedGUIWorker
	}

	s := &Server{
		eng:                  opts.Engine,
		token:                token,
		listenAddr:           addr,
		boundAddr:            ln.Addr().String(),
		openFn:               opts.OpenBrowser,
		idleTimeout:          idleTimeout,
		noOpen:               opts.NoOpen,
		reattachWindow:       opts.ReattachWindow,
		profileDir:           strings.TrimSpace(opts.ProfileDir),
		enableAutoUpdate:     enableAutoUpdate,
		autoUpdateDelay:      autoUpdateDelay,
		restartSpawner:       restartSpawner,
		customRestartSpawner: customRestartSpawner,
		listener:             ln,
		shutdownCh:           make(chan struct{}),
		hub:                  newLogHub(maxLogHistoryLines),
		startedAt:            time.Now(),
	}
	if s.profileDir != "" {
		prof := s.profileDir
		s.browserClean = func() { removeDirBestEffort(prof) }
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/assets/basecoat.min.css", s.handleBasecoatCSS)
	mux.HandleFunc("/api/inspect", s.withAuth(http.MethodGet, s.handleInspect))
	mux.HandleFunc("/api/components", s.withAuth(http.MethodGet, s.handleComponents))
	mux.HandleFunc("/api/install", s.withAuth(http.MethodPost, s.handleInstall))
	mux.HandleFunc("/api/configure", s.withAuth(http.MethodPost, s.handleConfigure))
	mux.HandleFunc("/api/test", s.withAuth(http.MethodPost, s.handleTestConfig))
	mux.HandleFunc("/api/restore", s.withAuth(http.MethodPost, s.handleRestore))
	mux.HandleFunc("/api/verify", s.withAuth(http.MethodPost, s.handleVerify))
	mux.HandleFunc("/api/workspace", s.withAuth(http.MethodPost, s.handleWorkspace))
	mux.HandleFunc("/api/bundle", s.withAuth(http.MethodPost, s.handleBundle))
	mux.HandleFunc("/api/update", s.withAuth(http.MethodPost, s.handleUpdate))
	mux.HandleFunc("/api/update/restart", s.withAuth(http.MethodPost, s.handleUpdateRestart))
	mux.HandleFunc("/api/uninstall", s.withAuth(http.MethodPost, s.handleUninstall))
	mux.HandleFunc("/api/onboard", s.withAuth(http.MethodPost, s.handleOnboard))
	mux.HandleFunc("/api/events", s.withAuth(http.MethodGet, s.handleEvents))
	mux.HandleFunc("/api/heartbeat", s.withAuth(http.MethodPost, s.handleHeartbeat))
	mux.HandleFunc("/api/shutdown", s.withAuth(http.MethodPost, s.handleShutdown))

	s.httpServer = &http.Server{Handler: s.hostGuard(mux), ReadHeaderTimeout: 10 * time.Second}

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
	s.eng.UI = p
	return s, nil
}

func (s *Server) URL() string     { return fmt.Sprintf("http://%s/?token=%s", s.boundAddr, s.token) }
func (s *Server) BaseURL() string { return "http://" + s.boundAddr }
func (s *Server) Token() string   { return s.token }

func (s *Server) captureNativeWindowPos() (int, int, bool) {
	s.nativeMu.Lock()
	win := s.nativeWin
	s.nativeMu.Unlock()
	if win == nil {
		return 0, 0, false
	}
	return win.Pos()
}

func (s *Server) Close() error {
	var closeErr error
	s.shutdownOnce.Do(func() {
		if s.cancelRun != nil {
			s.cancelRun()
		}
		s.nativeMu.Lock()
		win := s.nativeWin
		s.nativeWin = nil
		s.nativeMu.Unlock()
		if win != nil {
			win.Close()
		}
		if s.nativeMode && s.nativeDone != nil {
			select {
			case <-s.nativeDone:
			case <-time.After(1500 * time.Millisecond):
			}
		}
		close(s.shutdownCh)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		closeErr = s.httpServer.Shutdown(ctx)

		s.stageMu.Lock()
		if s.stagedUpdate != nil {
			s.stagedUpdate.Cleanup()
			s.stagedUpdate = nil
		}
		s.stageMu.Unlock()

		if s.browserClean != nil && !s.restarting.Load() {
			s.browserClean()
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

func (s *Server) Serve(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	s.cancelRun = cancel
	defer cancel()
	defer func() { _ = s.Close() }()

	errCh := make(chan error, 1)
	go func() {
		if err := s.httpServer.Serve(s.listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	useNative := !s.noOpen && !s.reattachWindow && s.openFn == nil && canRunNativeWebView()
	if useNative {
		s.nativeMode = true
		s.nativeDone = make(chan struct{})
		closeNativeDone := sync.OnceFunc(func() { close(s.nativeDone) })
		if s.enableAutoUpdate {
			go s.runBackgroundAutoUpdate(runCtx)
		}
		var serveErr atomic.Pointer[error]
		go func() {
			select {
			case <-runCtx.Done():
				_ = s.Close()
			case err := <-errCh:
				if err != nil {
					serveErr.Store(&err)
					_ = s.Close()
				}
			case <-s.shutdownCh:
			}
		}()

		nativeErr := runNativeWebView(
			s.URL(),
			func(win nativeWindow) {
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
			closeNativeDone,
			func() {
				s.nativeMu.Lock()
				s.nativeWin = nil
				s.nativeMu.Unlock()
				_ = s.Close()
			},
		)
		closeNativeDone()
		_ = s.Close()
		if nativeErr != nil {
			return fmt.Errorf("启动原生图形界面窗口失败：%w", nativeErr)
		}
		if p := serveErr.Load(); p != nil {
			return *p
		}
		return nil
	}

	if !s.noOpen && !s.reattachWindow {
		if s.openFn != nil {
			cleanup, err := s.openFn(s.URL())
			if err != nil {
				return fmt.Errorf("启动图形界面窗口失败：%w", err)
			}
			s.browserClean = cleanup
		} else {
			profDir, cleanup, err := launchAppWindowWithProfile(s.URL())
			if err != nil {
				return fmt.Errorf("启动图形界面窗口失败：%w", err)
			}
			s.profileDir = profDir
			s.browserClean = cleanup
		}
	}
	if s.idleTimeout > 0 {
		go s.watchIdleShutdown(runCtx)
	}
	if s.enableAutoUpdate {
		go s.runBackgroundAutoUpdate(runCtx)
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
			s.clientMu.Lock()
			ever, sse, lastHB := s.everConnected, s.sseClients, s.lastHeartbeat
			s.clientMu.Unlock()
			if !ever {
				if !s.startedAt.IsZero() && time.Since(s.startedAt) > startupGrace {
					go func() { _ = s.Close() }()
					return
				}
				continue
			}
			if sse == 0 && !lastHB.IsZero() && time.Since(lastHB) > s.idleTimeout {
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
		next.ServeHTTP(w, r)
	})
}

func (s *Server) validToken(candidate string) bool {
	return candidate != "" && subtle.ConstantTimeCompare([]byte(candidate), []byte(s.token)) == 1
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
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "方法不允许"})
			return
		}
		if !s.isAuthenticated(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "会话未授权，请重新打开工具窗口"})
			return
		}
		if method == http.MethodPost && !s.isAllowedOrigin(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "非法请求来源"})
			return
		}
		h(w, r)
	}
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if qTok := strings.TrimSpace(r.URL.Query().Get("token")); qTok != "" {
		if !s.validToken(qTok) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name: sessionCookieName, Value: s.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		})
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !s.isAuthenticated(r) {
		http.Error(w, "Unauthorized: please launch agent-onboard GUI directly.", http.StatusUnauthorized)
		return
	}
	s.touchClient()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(indexHTML)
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

func (s *Server) touchClient() {
	s.clientMu.Lock()
	s.everConnected = true
	s.lastHeartbeat = time.Now()
	s.clientMu.Unlock()
}

func (s *Server) withExclusiveOp(w http.ResponseWriter, fn func()) {
	s.opMu.Lock()
	if s.opBusy.Load() {
		s.opMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "当前已有任务正在执行，请等待完成"})
		return
	}
	s.opBusy.Store(true)
	s.opMu.Unlock()
	s.hub.BroadcastStatus(true)
	defer func() {
		s.opBusy.Store(false)
		s.hub.BroadcastStatus(false)
	}()
	fn()
}

func (s *Server) stagedVersion() string {
	s.stageMu.Lock()
	defer s.stageMu.Unlock()
	if s.stagedUpdate != nil && s.stagedUpdate.UpdateAvailable {
		return s.stagedUpdate.RemoteVersion
	}
	return ""
}

func (s *Server) stageSelfUpdateOnce(ctx context.Context) (*selfupdate.StagedUpdate, error) {
	s.stageMu.Lock()
	if s.stagedUpdate != nil && s.stagedUpdate.UpdateAvailable {
		staged := s.stagedUpdate
		s.stageMu.Unlock()
		return staged, nil
	}
	s.stageMu.Unlock()

	s.stageFetchMu.Lock()
	defer s.stageFetchMu.Unlock()

	s.stageMu.Lock()
	if s.stagedUpdate != nil && s.stagedUpdate.UpdateAvailable {
		staged := s.stagedUpdate
		s.stageMu.Unlock()
		return staged, nil
	}
	s.stageMu.Unlock()

	fetchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	staged, err := s.eng.StageSelfUpdate(fetchCtx, engine.UpdateOptions{})
	if err != nil {
		return nil, err
	}
	if staged != nil && staged.UpdateAvailable {
		s.stageMu.Lock()
		if s.stagedUpdate != nil {
			s.stagedUpdate.Cleanup()
		}
		s.stagedUpdate = staged
		s.stageMu.Unlock()
		s.hub.BroadcastUpdateReady(staged.RemoteVersion)
	}
	return staged, nil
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
	if !s.eng.CanBackgroundSelfUpdate() {
		return
	}
	_, _ = s.stageSelfUpdateOnce(ctx)
}

func (s *Server) handleInspect(w http.ResponseWriter, r *http.Request) {
	s.touchClient()
	summary, err := s.eng.InspectDevice(r.Context())
	if err != nil {
		writeErrJSON(w, http.StatusInternalServerError, err, s.eng.UI.Secrets())
		return
	}
	resp := map[string]any{"ok": true, "summary": summary, "busy": s.opBusy.Load()}
	if ver := s.stagedVersion(); ver != "" {
		resp["update_ready_version"] = ver
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleComponents(w http.ResponseWriter, r *http.Request) {
	s.touchClient()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "components": s.eng.ListInstallableComponents(r.Context())})
}

func (s *Server) handleInstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Components []string `json:"components"`
	}
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	s.withExclusiveOp(w, func() {
		s.hub.EmitInfo("开始安装所选组件：" + strings.Join(req.Components, ", "))
		res, err := s.eng.RunInstallComponents(r.Context(), req.Components)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "results": res.Results, "error": ui.ScrubLogText(err.Error(), s.eng.UI.Secrets()...)})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "results": res.Results})
	})
}

func (s *Server) handleConfigure(w http.ResponseWriter, r *http.Request) {
	var req struct {
		engine.DirectConfigureOptions
		Verify bool `json:"verify"`
	}
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.APIKey) != "" {
		s.eng.UI.RegisterSecret(req.APIKey)
	}
	s.withExclusiveOp(w, func() {
		res, err := s.eng.ConfigureDirect(r.Context(), req.DirectConfigureOptions)
		if err != nil {
			writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}
		if req.Verify {
			if vErr := s.eng.RunVerifyWithOptions(r.Context(), engine.VerifyOptions{Agent: req.Agent}); vErr != nil {
				resp := errJSONPayload(vErr, s.eng.UI.Secrets())
				resp["saved"] = true
				resp["written_paths"] = res.WrittenPaths
				resp["backup_dir"] = res.BackupDir
				resp["warnings"] = res.Warnings
				writeJSON(w, http.StatusOK, resp)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":            true,
				"saved":         true,
				"verified":      true,
				"written_paths": res.WrittenPaths,
				"backup_dir":    res.BackupDir,
				"warnings":      res.Warnings,
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "written_paths": res.WrittenPaths, "backup_dir": res.BackupDir, "warnings": res.Warnings})
	})
}

func (s *Server) handleTestConfig(w http.ResponseWriter, r *http.Request) {
	var req engine.DirectConfigureOptions
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.APIKey) != "" {
		s.eng.UI.RegisterSecret(req.APIKey)
	}
	s.withExclusiveOp(w, func() {
		res, err := s.eng.TestConfigDirect(r.Context(), req)
		if err != nil {
			writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}
		secrets := s.eng.UI.Secrets()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"agent_id":   res.AgentID,
			"base_url":   ui.ScrubLogText(res.BaseURL, secrets...),
			"model":      res.Model,
			"auth_mode":  res.AuthMode,
			"reply":      ui.ScrubLogText(res.ReplyText, secrets...),
			"latency_ms": res.LatencyMs,
		})
	})
}

func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Agent string `json:"agent"`
		Force bool   `json:"force"`
	}
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	s.withExclusiveOp(w, func() {
		err := s.eng.RunConfigure(r.Context(), engine.ConfigureOptions{Agent: req.Agent, Restore: true, Force: req.Force, Yes: true})
		writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
	})
}

func (s *Server) handleVerify(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Agent string `json:"agent"`
	}
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	s.withExclusiveOp(w, func() {
		writeErrJSON(w, http.StatusOK, s.eng.RunVerifyWithOptions(r.Context(), engine.VerifyOptions{Agent: req.Agent}), s.eng.UI.Secrets())
	})
}

func (s *Server) handleWorkspace(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Agent  string `json:"agent"`
		Client string `json:"client"`
	}
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	s.withExclusiveOp(w, func() {
		target, err := s.eng.LaunchClient(r.Context(), req.Agent, req.Client)
		if err != nil {
			writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "workspace_dir": target, "target": target})
	})
}

func (s *Server) handleBundle(w http.ResponseWriter, r *http.Request) {
	s.withExclusiveOp(w, func() {
		_, err := s.eng.RunDoctorWithOptions(r.Context(), engine.DoctorOptions{Bundle: true})
		var ue *ui.UserError
		if errors.As(err, &ue) && ue.ExitCode == ui.ExitEnvBlocked {
			err = nil
		}
		writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
	})
}

func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CheckOnly bool `json:"check_only"`
	}
	_ = decodeJSONBody(r, &req)
	s.withExclusiveOp(w, func() {
		opCtx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		if req.CheckOnly {
			err := s.eng.RunUpdate(opCtx, engine.UpdateOptions{CheckOnly: true})
			writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}

		var errs []error
		if _, cliErr := s.eng.UpdateInstalledCLIs(opCtx, false); cliErr != nil {
			errs = append(errs, cliErr)
		}

		var selfReady string
		if staged, selfErr := s.stageSelfUpdateOnce(opCtx); selfErr != nil {
			s.eng.UI.Warn("检查或预下载 agent-onboard 本体更新失败：" + selfErr.Error())
			errs = append(errs, selfErr)
		} else if staged != nil && staged.UpdateAvailable {
			selfReady = staged.RemoteVersion
			s.eng.UI.OK(fmt.Sprintf("agent-onboard 新版本 %s 已预下载就绪，请点击顶部「重启更新」原地切换。", staged.RemoteVersion))
		} else {
			s.eng.UI.OK("agent-onboard 本体已是最新版本：" + s.eng.Version)
		}

		if len(errs) > 0 {
			joined := errs[0]
			if len(errs) > 1 {
				joined = errors.Join(errs...)
			}
			resp := map[string]any{"ok": false, "error": ui.ScrubLogText(joined.Error(), s.eng.UI.Secrets()...)}
			if selfReady != "" {
				resp["self_update_ready"] = selfReady
			}
			writeJSON(w, http.StatusOK, resp)
			return
		}
		resp := map[string]any{"ok": true}
		if selfReady != "" {
			resp["self_update_ready"] = selfReady
		}
		writeJSON(w, http.StatusOK, resp)
	})
}

func (s *Server) handleUninstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Agent string `json:"agent"`
		All   bool   `json:"all"`
		Force bool   `json:"force"`
	}
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	s.withExclusiveOp(w, func() {
		var fullTeardown bool
		err := s.eng.RunUninstall(r.Context(), engine.UninstallOptions{
			Agent:        req.Agent,
			All:          req.All,
			Force:        req.Force,
			Yes:          true,
			FullTeardown: &fullTeardown,
		})
		if err != nil {
			writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}
		if req.All || fullTeardown {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "self_exit": true})
			go func() {
				time.Sleep(300 * time.Millisecond)
				_ = s.Close()
			}()
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
}

func (s *Server) handleOnboard(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Agent             string   `json:"agent"`
		Components        []string `json:"components"`
		BaseURL           string   `json:"base_url"`
		APIKey            string   `json:"api_key"`
		Model             string   `json:"model"`
		AllowInsecureHTTP bool     `json:"allow_insecure_http"`
	}
	if !decodeOrBadRequest(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.APIKey) != "" {
		s.eng.UI.RegisterSecret(req.APIKey)
	}
	s.withExclusiveOp(w, func() {
		targetAgent := strings.TrimSpace(req.Agent)
		wantsConfig := strings.TrimSpace(req.BaseURL) != "" && strings.TrimSpace(req.APIKey) != ""
		if wantsConfig && targetAgent == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请先选择要配置的 AI 助手（codex 或 claude）"})
			return
		}
		var prepared *engine.PreparedDirectConfig
		if wantsConfig {
			var err error
			prepared, err = s.eng.PrepareConfigureDirect(r.Context(), engine.DirectConfigureOptions{
				Agent: targetAgent, BaseURL: req.BaseURL, APIKey: req.APIKey, Model: req.Model, AllowInsecureHTTP: req.AllowInsecureHTTP,
			})
			if err != nil {
				writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
				return
			}
		}
		comps := req.Components
		if len(comps) == 0 && targetAgent != "" {
			comps = []string{targetAgent}
		}
		if len(comps) > 0 {
			if _, err := s.eng.RunInstallComponents(r.Context(), comps); err != nil {
				writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
				return
			}
		}
		if prepared != nil {
			if _, err := s.eng.CommitConfigureDirect(prepared); err != nil {
				writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
}

func (s *Server) handleUpdateRestart(w http.ResponseWriter, _ *http.Request) {
	s.withExclusiveOp(w, func() {
		s.stageMu.Lock()
		staged := s.stagedUpdate
		s.stagedUpdate = nil
		s.stageMu.Unlock()

		if staged == nil || !staged.UpdateAvailable {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "当前没有已就绪的更新包，请先检查更新"})
			return
		}

		res, err := s.eng.CommitSelfUpdate(staged)
		if err != nil {
			staged.Cleanup()
			writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}

		targetExe := res.TargetPath
		addr := s.boundAddr
		tok := s.token
		prof := s.profileDir
		spawner := s.restartSpawner

		s.restarting.Store(true)
		if s.nativeMode && !s.customRestartSpawner {
			// Capture current screen position BEFORE destroying the native HWND
			// (IsIconic returns hasPos=false so minimized windows reopen centered).
			x, y, hasPos := s.captureNativeWindowPos()
			s.stageMu.Lock()
			s.pendingRestartFn = func() { _ = spawnRestartedNativeGUIWorker(targetExe, x, y, hasPos) }
			s.stageMu.Unlock()
		} else if spawner != nil {
			s.stageMu.Lock()
			s.pendingRestartFn = func() { _ = spawner(targetExe, addr, tok, prof) }
			s.stageMu.Unlock()
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reloading": true, "version": res.RemoteVersion})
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
	if ver := s.stagedVersion(); ver != "" {
		writeSSE(w, "update_ready", map[string]any{"version": ver})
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

func decodeJSONBody(r *http.Request, dst any) error {
	defer r.Body.Close()
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(dst)
}

func decodeOrBadRequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := decodeJSONBody(r, dst); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数格式错误"})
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
	resp := map[string]any{"ok": false, "error": ui.ScrubLogText(err.Error(), secrets...)}
	var ue *ui.UserError
	if errors.As(err, &ue) {
		if ue.Code != "" {
			resp["code"] = ue.Code
		}
		resp["title"] = ui.ScrubLogText(ue.Title, secrets...)
		resp["cause"] = ui.ScrubLogText(ue.Cause, secrets...)
		if len(ue.Fix) > 0 {
			fixes := make([]string, 0, len(ue.Fix))
			for _, f := range ue.Fix {
				fixes = append(fixes, ui.ScrubLogText(f, secrets...))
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

func (h *logHub) BroadcastUpdateReady(version string) {
	if strings.TrimSpace(version) == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.broadcastLocked(sseEvent{Event: "update_ready", Data: map[string]any{"version": version}})
}

func (h *logHub) broadcastLocked(evt sseEvent) {
	for ch := range h.subs {
		select {
		case ch <- evt:
		default:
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
