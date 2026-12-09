package gui

import (
	"bufio"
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
	"github.com/dingjiai/agent-onboard/internal/ui"
)

//go:embed assets/index.html
var indexHTML []byte

const (
	sessionCookieName      = "ao_session"
	sessionHeaderName      = "X-Session-Token"
	defaultShutdownTimeout = 8 * time.Second
	maxLogHistoryLines     = 200
)

// Options configures the local lightweight GUI server.
type Options struct {
	Engine              *engine.Engine
	ListenAddr          string
	OpenBrowser         func(url string) (cleanup func(), err error)
	IdleShutdownTimeout time.Duration
	NoOpen              bool
}

// Server hosts the embedded lightweight 4-tab web UI over a loopback-only HTTP
// server protected by a per-process cryptographic session token and Host/Origin checks.
type Server struct {
	eng           *engine.Engine
	token         string
	listenAddr    string
	boundAddr     string
	openFn        func(url string) (func(), error)
	idleTimeout   time.Duration
	noOpen        bool
	httpServer    *http.Server
	listener      net.Listener
	browserClean  func()
	shutdownOnce  sync.Once
	shutdownCh    chan struct{}
	cancelRun     context.CancelFunc

	opMu   sync.Mutex
	opBusy atomic.Bool

	hub *logHub

	clientMu       sync.Mutex
	everConnected  bool
	sseClients     int
	lastHeartbeat  time.Time
}

// Run starts the local loopback GUI server, launches Edge --app (or fallback browser),
// and blocks until the user closes the window, clicks exit, or cancels ctx.
func Run(ctx context.Context, opts Options) error {
	srv, err := NewServer(opts)
	if err != nil {
		return err
	}
	return srv.Serve(ctx)
}

// NewServer constructs and binds a loopback GUI Server without launching the browser yet.
func NewServer(opts Options) (*Server, error) {
	if opts.Engine == nil {
		return nil, errors.New("GUI 启动失败：Engine 为空")
	}
	tokBytes := make([]byte, 32)
	if _, err := rand.Read(tokBytes); err != nil {
		return nil, fmt.Errorf("生成会话密钥失败：%w", err)
	}
	addr := strings.TrimSpace(opts.ListenAddr)
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("监听本地回环端口失败：%w", err)
	}

	idleTimeout := opts.IdleShutdownTimeout
	if idleTimeout < 0 {
		idleTimeout = 0
	} else if idleTimeout == 0 && !opts.NoOpen {
		idleTimeout = defaultShutdownTimeout
	}

	openFn := opts.OpenBrowser
	if openFn == nil {
		openFn = LaunchAppWindow
	}

	s := &Server{
		eng:         opts.Engine,
		token:       hex.EncodeToString(tokBytes),
		listenAddr:  addr,
		boundAddr:   ln.Addr().String(),
		openFn:      openFn,
		idleTimeout: idleTimeout,
		noOpen:      opts.NoOpen,
		listener:    ln,
		shutdownCh:  make(chan struct{}),
		hub:         newLogHub(maxLogHistoryLines),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/api/inspect", s.withAuth(http.MethodGet, s.handleInspect))
	mux.HandleFunc("/api/components", s.withAuth(http.MethodGet, s.handleComponents))
	mux.HandleFunc("/api/install", s.withAuth(http.MethodPost, s.handleInstall))
	mux.HandleFunc("/api/configure", s.withAuth(http.MethodPost, s.handleConfigure))
	mux.HandleFunc("/api/restore", s.withAuth(http.MethodPost, s.handleRestore))
	mux.HandleFunc("/api/verify", s.withAuth(http.MethodPost, s.handleVerify))
	mux.HandleFunc("/api/bundle", s.withAuth(http.MethodPost, s.handleBundle))
	mux.HandleFunc("/api/update", s.withAuth(http.MethodPost, s.handleUpdate))
	mux.HandleFunc("/api/uninstall", s.withAuth(http.MethodPost, s.handleUninstall))
	mux.HandleFunc("/api/onboard", s.withAuth(http.MethodPost, s.handleOnboard))
	mux.HandleFunc("/api/events", s.withAuth(http.MethodGet, s.handleEvents))
	mux.HandleFunc("/api/heartbeat", s.withAuth(http.MethodPost, s.handleHeartbeat))
	mux.HandleFunc("/api/shutdown", s.withAuth(http.MethodPost, s.handleShutdown))

	s.httpServer = &http.Server{
		Handler:           s.hostGuard(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Attach a plain-text, secret-scrubbing printer hooked to our SSE logHub
	// while preserving any existing DiagLogger or registered secrets.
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

// URL returns the authenticated entry URL for opening the local GUI window.
func (s *Server) URL() string {
	return fmt.Sprintf("http://%s/?token=%s", s.boundAddr, s.token)
}

// BaseURL returns the unauthenticated loopback origin (http://127.0.0.1:<port>).
func (s *Server) BaseURL() string {
	return "http://" + s.boundAddr
}

// Token returns the per-process session token (intended for internal launcher/tests).
func (s *Server) Token() string {
	return s.token
}

// Close shuts down the HTTP server and cleans up any temporary browser profile.
func (s *Server) Close() error {
	var closeErr error
	s.shutdownOnce.Do(func() {
		if s.cancelRun != nil {
			s.cancelRun()
		}
		close(s.shutdownCh)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		closeErr = s.httpServer.Shutdown(ctx)
		if s.browserClean != nil {
			s.browserClean()
		}
	})
	return closeErr
}

// Serve runs the HTTP server, opens the GUI window, and waits until exit.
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

	if !s.noOpen && s.openFn != nil {
		cleanup, err := s.openFn(s.URL())
		if err != nil {
			return fmt.Errorf("启动图形界面窗口失败：%w", err)
		}
		s.browserClean = cleanup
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
			ever := s.everConnected
			sse := s.sseClients
			lastHB := s.lastHeartbeat
			s.clientMu.Unlock()

			if !ever || sse > 0 {
				continue
			}
			if !lastHB.IsZero() && time.Since(lastHB) > s.idleTimeout {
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
		allowedLocalhost := "localhost:" + port
		if host != expected && host != allowedLocalhost {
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
	if candidate == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(s.token)) == 1
}

func (s *Server) isAuthenticated(r *http.Request) bool {
	if c, err := r.Cookie(sessionCookieName); err == nil && s.validToken(c.Value) {
		return true
	}
	if h := strings.TrimSpace(r.Header.Get(sessionHeaderName)); s.validToken(h) {
		return true
	}
	return false
}

func (s *Server) isAllowedOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		// Allow non-browser / same-origin clients that explicitly present the session header.
		return s.validToken(strings.TrimSpace(r.Header.Get(sessionHeaderName)))
	}
	_, port, _ := net.SplitHostPort(s.boundAddr)
	allowed1 := "http://" + s.boundAddr
	allowed2 := "http://localhost:" + port
	return strings.EqualFold(origin, allowed1) || strings.EqualFold(origin, allowed2)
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
			Name:     sessionCookieName,
			Value:    s.token,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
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

func (s *Server) touchClient() {
	s.clientMu.Lock()
	s.everConnected = true
	s.lastHeartbeat = time.Now()
	s.clientMu.Unlock()
}

func (s *Server) acquireOp() bool {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.opBusy.Load() {
		return false
	}
	s.opBusy.Store(true)
	s.hub.BroadcastStatus(true)
	return true
}

func (s *Server) releaseOp() {
	s.opBusy.Store(false)
	s.hub.BroadcastStatus(false)
}

func (s *Server) handleInspect(w http.ResponseWriter, r *http.Request) {
	s.touchClient()
	summary, err := s.eng.InspectDevice(r.Context())
	if err != nil {
		writeErrJSON(w, http.StatusInternalServerError, err, s.eng.UI.Secrets())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"summary": summary,
		"busy":    s.opBusy.Load(),
	})
}

func (s *Server) handleComponents(w http.ResponseWriter, r *http.Request) {
	s.touchClient()
	comps := s.eng.ListInstallableComponents(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"components": comps,
	})
}

func (s *Server) handleInstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Components []string `json:"components"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数格式错误"})
		return
	}
	if !s.acquireOp() {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "当前已有任务正在执行，请等待完成"})
		return
	}
	defer s.releaseOp()

	s.hub.EmitInfo("开始安装所选组件：" + strings.Join(req.Components, ", "))
	res, err := s.eng.RunInstallComponents(r.Context(), req.Components)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      false,
			"results": res.Results,
			"error":   ui.ScrubLogText(err.Error(), s.eng.UI.Secrets()...),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"results": res.Results,
	})
}

func (s *Server) handleConfigure(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Agent             string `json:"agent"`
		BaseURL           string `json:"base_url"`
		APIKey            string `json:"api_key"`
		Model             string `json:"model"`
		AllowInsecureHTTP bool   `json:"allow_insecure_http"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数格式错误"})
		return
	}
	if strings.TrimSpace(req.APIKey) != "" {
		s.eng.UI.RegisterSecret(req.APIKey)
	}
	if !s.acquireOp() {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "当前已有任务正在执行，请等待完成"})
		return
	}
	defer s.releaseOp()

	res, err := s.eng.ConfigureDirect(r.Context(), engine.DirectConfigureOptions{
		Agent:             req.Agent,
		BaseURL:           req.BaseURL,
		APIKey:            req.APIKey,
		Model:             req.Model,
		AllowInsecureHTTP: req.AllowInsecureHTTP,
	})
	if err != nil {
		writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"written_paths": res.WrittenPaths,
		"backup_dir":    res.BackupDir,
		"warnings":      res.Warnings,
	})
}

func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Agent string `json:"agent"`
		Force bool   `json:"force"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数格式错误"})
		return
	}
	if !s.acquireOp() {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "当前已有任务正在执行，请等待完成"})
		return
	}
	defer s.releaseOp()

	err := s.eng.RunConfigure(r.Context(), engine.ConfigureOptions{
		Agent:   req.Agent,
		Restore: true,
		Force:   req.Force,
		Yes:     true,
	})
	if err != nil {
		writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleVerify(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Agent string `json:"agent"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数格式错误"})
		return
	}
	if !s.acquireOp() {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "当前已有任务正在执行，请等待完成"})
		return
	}
	defer s.releaseOp()

	if err := s.eng.RunVerifyWithOptions(r.Context(), engine.VerifyOptions{Agent: req.Agent}); err != nil {
		writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleBundle(w http.ResponseWriter, r *http.Request) {
	if !s.acquireOp() {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "当前已有任务正在执行，请等待完成"})
		return
	}
	defer s.releaseOp()

	if _, err := s.eng.RunDoctorWithOptions(r.Context(), engine.DoctorOptions{Bundle: true}); err != nil {
		var ue *ui.UserError
		if !(errors.As(err, &ue) && ue.ExitCode == ui.ExitEnvBlocked) {
			writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CheckOnly bool `json:"check_only"`
	}
	_ = decodeJSONBody(r, &req)
	if !s.acquireOp() {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "当前已有任务正在执行，请等待完成"})
		return
	}
	defer s.releaseOp()

	if err := s.eng.RunUpdate(r.Context(), engine.UpdateOptions{CheckOnly: req.CheckOnly}); err != nil {
		writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleUninstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Agent string `json:"agent"`
		All   bool   `json:"all"`
		Force bool   `json:"force"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数格式错误"})
		return
	}
	if !s.acquireOp() {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "当前已有任务正在执行，请等待完成"})
		return
	}
	defer s.releaseOp()

	if err := s.eng.RunUninstall(r.Context(), engine.UninstallOptions{
		Agent: req.Agent,
		All:   req.All,
		Force: req.Force,
		Yes:   true,
	}); err != nil {
		writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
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
	if err := decodeJSONBody(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数格式错误"})
		return
	}
	if strings.TrimSpace(req.APIKey) != "" {
		s.eng.UI.RegisterSecret(req.APIKey)
	}
	if !s.acquireOp() {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "当前已有任务正在执行，请等待完成"})
		return
	}
	defer s.releaseOp()

	comps := req.Components
	if len(comps) == 0 && strings.TrimSpace(req.Agent) != "" {
		comps = []string{req.Agent}
	}
	if len(comps) > 0 {
		if _, err := s.eng.RunInstallComponents(r.Context(), comps); err != nil {
			writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}
	}
	if strings.TrimSpace(req.BaseURL) != "" && strings.TrimSpace(req.APIKey) != "" {
		targetAgent := strings.TrimSpace(req.Agent)
		if targetAgent == "" {
			targetAgent = "codex"
		}
		if _, err := s.eng.ConfigureDirect(r.Context(), engine.DirectConfigureOptions{
			Agent:             targetAgent,
			BaseURL:           req.BaseURL,
			APIKey:            req.APIKey,
			Model:             req.Model,
			AllowInsecureHTTP: req.AllowInsecureHTTP,
		}); err != nil {
			writeErrJSON(w, http.StatusOK, err, s.eng.UI.Secrets())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleHeartbeat(w http.ResponseWriter, _ *http.Request) {
	s.touchClient()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "busy": s.opBusy.Load()})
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
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, raw)
}

func decodeJSONBody(r *http.Request, dst any) error {
	defer r.Body.Close()
	limited := io.LimitReader(r.Body, 1<<20)
	dec := json.NewDecoder(limited)
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeErrJSON(w http.ResponseWriter, status int, err error, secrets []string) {
	if err == nil {
		writeJSON(w, status, map[string]any{"ok": true})
		return
	}
	resp := map[string]any{
		"ok":    false,
		"error": ui.ScrubLogText(err.Error(), secrets...),
	}
	var ue *ui.UserError
	if errors.As(err, &ue) {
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
	writeJSON(w, status, resp)
}

// logHub implements io.Writer to capture Engine UI lines and fan them out to SSE listeners.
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
	return &logHub{
		maxHist: maxHist,
		subs:    map[chan sseEvent]struct{}{},
	}
}

func (h *logHub) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pending.Write(p)
	scanner := bufio.NewScanner(&h.pending)
	// Extract complete lines only; keep partial trailing fragment in buffer.
	data := h.pending.Bytes()
	lastNL := bytes.LastIndexByte(data, '\n')
	if lastNL < 0 {
		return len(p), nil
	}
	complete := string(data[:lastNL])
	rem := append([]byte(nil), data[lastNL+1:]...)
	h.pending.Reset()
	h.pending.Write(rem)

	_ = scanner
	for _, rawLine := range strings.Split(complete, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		h.appendLocked(line)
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
	evt := sseEvent{Event: "log", Data: line}
	for ch := range h.subs {
		select {
		case ch <- evt:
		default:
		}
	}
}

func (h *logHub) BroadcastStatus(busy bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	evt := sseEvent{Event: "status", Data: map[string]any{"busy": busy}}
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
	hist := append([]string(nil), h.history...)
	return ch, hist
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
		if err := os.RemoveAll(dir); err == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}
