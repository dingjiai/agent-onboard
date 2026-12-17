package main

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: bench-helper <mock-api|fault-proxy|av-lock|scan-secrets> [flags]")
		os.Exit(2)
	}
	sub := os.Args[1]
	args := os.Args[2:]
	var err error
	switch sub {
	case "mock-api":
		err = runMockAPI(args)
	case "fault-proxy":
		err = runFaultProxy(args)
	case "av-lock":
		err = runAVLock(args)
	case "scan-secrets":
		err = runScanSecrets(args)
	default:
		err = fmt.Errorf("unknown subcommand: %s", sub)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// ---------- 1. mock-api: OpenAI + Anthropic + Gemini + SelfUpdate Mock Gateway ----------

func runMockAPI(args []string) error {
	fs := flag.NewFlagSet("mock-api", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:18080", "HTTP listen address")
	httpsAddr := fs.String("https-addr", "", "optional HTTPS listen address (generates ephemeral loopback cert)")
	caOut := fs.String("ca-out", "", "path to write PEM cert for trusting ephemeral HTTPS cert")
	binWin := fs.String("bin-win", "", "path to windows binary for mock self-update")
	binLin := fs.String("bin-linux", "", "path to linux binary for mock self-update")
	readyFile := fs.String("ready-file", "", "write bound addr here once listening")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var reqCount atomic.Int64

	sha256File := func(p string) (string, error) {
		f, err := os.Open(p)
		if err != nil {
			return "", err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return "", err
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	}

	writeJSON := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("X-Request-Id", fmt.Sprintf("bench-req-%d", reqCount.Add(1)))
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "requests": reqCount.Load()})
	})

	// Self-update manifest & binaries:
	// /update/manifest/<version>[?tamper=1|redirect_http=1]
	mux.HandleFunc("/update/manifest/", func(w http.ResponseWriter, r *http.Request) {
		ver := strings.TrimPrefix(r.URL.Path, "/update/manifest/")
		if ver == "" {
			ver = "0.2.99"
		}
		tamper := r.URL.Query().Get("tamper") == "1"
		redirectHTTP := r.URL.Query().Get("redirect_http") == "1"
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		base := scheme + "://" + r.Host

		artifacts := map[string]any{}
		if *binWin != "" {
			sum, err := sha256File(*binWin)
			if err == nil {
				if tamper {
					sum = strings.Repeat("0", 64)
				}
				u := base + "/update/bin/windows_amd64"
				if redirectHTTP {
					u = base + "/update/redirect-downgrade"
				}
				artifacts["windows/amd64"] = map[string]any{
					"url":    u,
					"urls":   []string{u},
					"sha256": sum,
				}
			}
		}
		if *binLin != "" {
			sum, err := sha256File(*binLin)
			if err == nil {
				if tamper {
					sum = strings.Repeat("0", 64)
				}
				u := base + "/update/bin/linux_amd64"
				if redirectHTTP {
					u = base + "/update/redirect-downgrade"
				}
				artifacts["linux/amd64"] = map[string]any{
					"url":    u,
					"urls":   []string{u},
					"sha256": sum,
				}
			}
		}
		writeJSON(w, 200, map[string]any{
			"version":   ver,
			"artifacts": artifacts,
		})
	})

	mux.HandleFunc("/update/bin/windows_amd64", func(w http.ResponseWriter, r *http.Request) {
		if *binWin == "" {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, *binWin)
	})
	mux.HandleFunc("/update/bin/linux_amd64", func(w http.ResponseWriter, r *http.Request) {
		if *binLin == "" {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, *binLin)
	})
	mux.HandleFunc("/update/redirect-downgrade", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.invalid/downgrade.exe", http.StatusFound)
	})

	// Universal protocol simulator:
	// Mode prefix: /mode/<mode>/...
	// Supported modes:
	//   ok             - normal OpenAI / Anthropic / Gemini 200 OK
	//   bearer-only    - Anthropic requires Authorization: Bearer (401 on x-api-key) -> tests dual-auth fallback!
	//   xapikey-only   - Anthropic requires x-api-key (401 on Bearer)
	//   stream-only    - OpenAI /responses returns 400 "stream must be true" when stream!=true, then SSE when stream==true
	//   http200-err    - HTTP 200 with {"error":{"message":"insufficient quota"}}
	//   err401 / err402 / err403 / err429 / err500
	//   slow           - 1500ms latency then 200 OK
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		mode := "ok"
		rest := p
		if strings.HasPrefix(p, "/mode/") {
			trimmed := strings.TrimPrefix(p, "/mode/")
			if idx := strings.IndexByte(trimmed, '/'); idx > 0 {
				mode = trimmed[:idx]
				rest = trimmed[idx:]
			} else {
				mode = trimmed
				rest = "/"
			}
		}

		if mode == "slow" {
			time.Sleep(1500 * time.Millisecond)
		}

		switch mode {
		case "err401":
			writeJSON(w, 401, map[string]any{"error": map[string]any{"message": "invalid api key", "type": "authentication_error"}})
			return
		case "err402":
			writeJSON(w, 402, map[string]any{"error": map[string]any{"message": "insufficient balance / quota exceeded", "type": "insufficient_quota"}})
			return
		case "err403":
			writeJSON(w, 403, map[string]any{"error": map[string]any{"message": "forbidden region or key scope", "type": "permission_error"}})
			return
		case "err429":
			w.Header().Set("Retry-After", "3")
			writeJSON(w, 429, map[string]any{"error": map[string]any{"message": "rate limit exceeded", "type": "rate_limit_error"}})
			return
		case "err500":
			writeJSON(w, 500, map[string]any{"error": map[string]any{"message": "upstream internal error", "type": "server_error"}})
			return
		case "http200-err":
			writeJSON(w, 200, map[string]any{"error": map[string]any{"message": "wrapped quota error inside HTTP 200"}})
			return
		}

		// Gemini endpoints: /v1beta/models and /v1beta/models/<m>:generateContent
		if strings.HasPrefix(rest, "/v1beta/models") {
			if strings.TrimSpace(r.Header.Get("x-goog-api-key")) == "" {
				writeJSON(w, 401, map[string]any{"error": map[string]any{"message": "missing x-goog-api-key"}})
				return
			}
			if r.Method == http.MethodGet && (rest == "/v1beta/models" || rest == "/v1beta/models/") {
				writeJSON(w, 200, map[string]any{
					"models": []map[string]any{
						{"name": "models/gemini-2.5-pro", "supportedGenerationMethods": []string{"generateContent"}},
						{"name": "models/gemini-2.5-flash", "supportedGenerationMethods": []string{"generateContent"}},
					},
				})
				return
			}
			if r.Method == http.MethodPost && strings.Contains(rest, ":generateContent") {
				writeJSON(w, 200, map[string]any{
					"responseId": "gem_resp_bench_01",
					"candidates": []map[string]any{
						{
							"finishReason": "STOP",
							"content": map[string]any{
								"role":  "model",
								"parts": []map[string]any{{"text": "OK"}},
							},
						},
					},
				})
				return
			}
		}

		// Anthropic endpoints: /v1/messages (and /v1/models when anthropic-version header present)
		if r.Header.Get("anthropic-version") != "" || rest == "/v1/messages" {
			hasXKey := strings.TrimSpace(r.Header.Get("x-api-key")) != ""
			hasBearer := strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ")
			if mode == "bearer-only" && !hasBearer {
				writeJSON(w, 401, map[string]any{"type": "error", "error": map[string]any{"type": "authentication_error", "message": "bearer auth required"}})
				return
			}
			if mode == "xapikey-only" && !hasXKey {
				writeJSON(w, 401, map[string]any{"type": "error", "error": map[string]any{"type": "authentication_error", "message": "x-api-key required"}})
				return
			}
			if !hasXKey && !hasBearer {
				writeJSON(w, 401, map[string]any{"type": "error", "error": map[string]any{"type": "authentication_error", "message": "missing auth"}})
				return
			}
			if r.Method == http.MethodGet && strings.HasSuffix(rest, "/models") {
				writeJSON(w, 200, map[string]any{
					"data": []map[string]any{
						{"id": "claude-sonnet-4-5", "type": "model"},
						{"id": "claude-opus-4-1", "type": "model"},
					},
				})
				return
			}
			if r.Method == http.MethodPost && strings.HasSuffix(rest, "/messages") {
				writeJSON(w, 200, map[string]any{
					"id":          "msg_bench_01",
					"type":        "message",
					"role":        "assistant",
					"stop_reason": "end_turn",
					"content":     []map[string]any{{"type": "text", "text": "你好"}},
				})
				return
			}
		}

		// OpenAI endpoints: /v1/models, /models, /v1/responses, /responses
		if strings.HasSuffix(rest, "/models") && r.Method == http.MethodGet {
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
				writeJSON(w, 401, map[string]any{"error": map[string]any{"message": "missing bearer token"}})
				return
			}
			writeJSON(w, 200, map[string]any{
				"object": "list",
				"data": []map[string]any{
					{"id": "gpt-5.4", "object": "model"},
					{"id": "gpt-4o", "object": "model"},
				},
			})
			return
		}
		if strings.HasSuffix(rest, "/responses") && r.Method == http.MethodPost {
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
				writeJSON(w, 401, map[string]any{"error": map[string]any{"message": "missing bearer token"}})
				return
			}
			bodyBytes, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			var reqBody map[string]any
			_ = json.Unmarshal(bodyBytes, &reqBody)
			isStream, _ := reqBody["stream"].(bool)
			if mode == "stream-only" && !isStream {
				writeJSON(w, 400, map[string]any{"error": map[string]any{"message": "stream must be true"}})
				return
			}
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				w.WriteHeader(200)
				fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"你好\"}\n\n")
				fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_sse_bench_01\",\"status\":\"completed\"}}\n\n")
				return
			}
			writeJSON(w, 200, map[string]any{
				"id":     "resp_bench_01",
				"object": "response",
				"status": "completed",
				"output": []map[string]any{
					{
						"type": "message",
						"role": "assistant",
						"content": []map[string]any{
							{"type": "output_text", "text": "你好"},
						},
					},
				},
			})
			return
		}

		writeJSON(w, 404, map[string]any{"error": map[string]any{"message": "mock route not found: " + p}})
	})

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	if *httpsAddr != "" {
		tlsCert, certPEM, cErr := generateLoopbackCert()
		if cErr != nil {
			return cErr
		}
		if *caOut != "" {
			if wErr := os.WriteFile(*caOut, certPEM, 0o600); wErr != nil {
				return wErr
			}
		}
		tlsLn, tErr := tls.Listen("tcp", *httpsAddr, &tls.Config{Certificates: []tls.Certificate{tlsCert}})
		if tErr != nil {
			return tErr
		}
		go func() {
			_ = http.Serve(tlsLn, mux)
		}()
		fmt.Printf("mock-api HTTPS listening on %s\n", tlsLn.Addr().String())
	}
	if *readyFile != "" {
		_ = os.WriteFile(*readyFile, []byte(ln.Addr().String()), 0o600)
	}
	fmt.Printf("mock-api listening on %s\n", ln.Addr().String())
	return http.Serve(ln, mux)
}

func generateLoopbackCert() (tls.Certificate, []byte, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "agent-onboard-bench-loopback"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(48 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	return tlsCert, certPEM, err
}

// ---------- 2. fault-proxy: HTTP/CONNECT proxy with host allow/block, latency, throttle, mid-stream drop, blackhole ----------

func runFaultProxy(args []string) error {
	fs := flag.NewFlagSet("fault-proxy", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:18888", "listen address")
	allowHosts := fs.String("allow-hosts", "", "comma-separated allowed destination hosts (exact match, or .suffix for subdomains; empty = allow all)")
	blockHosts := fs.String("block-hosts", "", "comma-separated blocked destination hosts (exact match, or .suffix for subdomains)")
	latencyMs := fs.Int("latency-ms", 0, "artificial delay per request in milliseconds")
	throttleKB := fs.Int("throttle-kbps", 0, "bandwidth cap in KB/s (0 = unlimited)")
	dropAfterKB := fs.Int("drop-first-kb", 0, "on first N connections, forcibly reset TCP after N KB to test resume")
	dropCount := fs.Int("drop-count", 1, "how many initial large transfers to drop mid-stream")
	blackhole := fs.Bool("blackhole", false, "accept connections and hang forever (simulate dead proxy timeout)")
	requireAuth := fs.String("require-auth", "", "optional user:pass required via Proxy-Authorization")
	readyFile := fs.String("ready-file", "", "write bound addr here once listening")
	if err := fs.Parse(args); err != nil {
		return err
	}

	splitLower := func(s string) []string {
		var out []string
		for _, part := range strings.Split(s, ",") {
			p := strings.ToLower(strings.TrimSpace(part))
			if p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	allows := splitLower(*allowHosts)
	blocks := splitLower(*blockHosts)

	hostMatches := func(host string, patterns []string) bool {
		h := strings.ToLower(strings.TrimSpace(host))
		if idx := strings.LastIndexByte(h, ':'); idx > 0 {
			h = h[:idx]
		}
		for _, pat := range patterns {
			if strings.HasPrefix(pat, ".") {
				if strings.HasSuffix(h, pat) {
					return true
				}
				continue
			}
			if h == pat {
				return true
			}
		}
		return false
	}

	isAllowed := func(host string) bool {
		if len(blocks) > 0 && hostMatches(host, blocks) {
			return false
		}
		if len(allows) > 0 && !hostMatches(host, allows) {
			return false
		}
		return true
	}

	checkProxyAuth := func(r *http.Request) bool {
		if *requireAuth == "" {
			return true
		}
		raw := r.Header.Get("Proxy-Authorization")
		if !strings.HasPrefix(raw, "Basic ") {
			return false
		}
		dec, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(raw, "Basic "))
		if err != nil {
			return false
		}
		return string(dec) == *requireAuth
	}

	var droppedSoFar atomic.Int64

	copyWithShaping := func(dst io.Writer, src io.Reader, allowDrop bool) {
		buf := make([]byte, 16*1024)
		var total int64
		var dropLimit int64
		if allowDrop && *dropAfterKB > 0 {
			if droppedSoFar.Add(1) <= int64(*dropCount) {
				dropLimit = int64(*dropAfterKB) * 1024
			}
		}
		start := time.Now()
		for {
			n, err := src.Read(buf)
			if n > 0 {
				if _, wErr := dst.Write(buf[:n]); wErr != nil {
					return
				}
				total += int64(n)
				if dropLimit > 0 && total >= dropLimit {
					return // abruptly sever connection to test resume
				}
				if *throttleKB > 0 {
					expected := time.Duration(float64(total) / float64(*throttleKB*1024) * float64(time.Second))
					if sleep := expected - time.Since(start); sleep > 0 {
						time.Sleep(sleep)
					}
				}
			}
			if err != nil {
				return
			}
		}
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if *blackhole {
			<-r.Context().Done()
			return
		}
		if !checkProxyAuth(r) {
			w.Header().Set("Proxy-Authenticate", `Basic realm="bench"`)
			http.Error(w, "proxy auth required", http.StatusProxyAuthRequired)
			return
		}
		if *latencyMs > 0 {
			time.Sleep(time.Duration(*latencyMs) * time.Millisecond)
		}

		if r.Method == http.MethodConnect {
			target := r.Host
			if !isAllowed(target) {
				http.Error(w, "blocked by bench fault-proxy: "+target, http.StatusForbidden)
				return
			}
			upConn, err := net.DialTimeout("tcp", target, 12*time.Second)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			hj, ok := w.(http.Hijacker)
			if !ok {
				upConn.Close()
				http.Error(w, "hijack unsupported", http.StatusInternalServerError)
				return
			}
			clientConn, _, err := hj.Hijack()
			if err != nil {
				upConn.Close()
				return
			}
			_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, _ = io.Copy(upConn, clientConn)
				_ = upConn.Close()
			}()
			go func() {
				defer wg.Done()
				copyWithShaping(clientConn, upConn, true)
				_ = clientConn.Close()
			}()
			wg.Wait()
			return
		}

		// Plain HTTP proxy request
		targetHost := r.URL.Host
		if targetHost == "" {
			targetHost = r.Host
		}
		if !isAllowed(targetHost) {
			http.Error(w, "blocked by bench fault-proxy: "+targetHost, http.StatusForbidden)
			return
		}
		outReq := r.Clone(r.Context())
		outReq.RequestURI = ""
		outReq.Header.Del("Proxy-Authorization")
		resp, err := http.DefaultTransport.RoundTrip(outReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vals := range resp.Header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		copyWithShaping(w, resp.Body, true)
	})

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	if *readyFile != "" {
		_ = os.WriteFile(*readyFile, []byte(ln.Addr().String()), 0o600)
	}
	fmt.Printf("fault-proxy listening on %s\n", ln.Addr().String())
	return http.Serve(ln, handler)
}

// ---------- 3. av-lock: Simulate Antivirus Real-Time Scanner File Lock Contention ----------

func runAVLock(args []string) error {
	fs := flag.NewFlagSet("av-lock", flag.ExitOnError)
	dir := fs.String("dir", "", "directory to scan and briefly lock files in")
	durationSec := fs.Int("duration", 60, "max duration in seconds")
	holdMs := fs.Int("hold-ms", 120, "how long to hold each file handle in ms")
	intervalMs := fs.Int("interval-ms", 40, "sweep interval in ms")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*dir) == "" {
		return fmt.Errorf("--dir is required")
	}
	deadline := time.Now().Add(time.Duration(*durationSec) * time.Second)
	var locks int
	for time.Now().Before(deadline) {
		_ = filepath.WalkDir(*dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			low := strings.ToLower(d.Name())
			if strings.HasSuffix(low, ".exe") || strings.HasSuffix(low, ".cmd") || strings.HasSuffix(low, ".tmp") || strings.HasSuffix(low, ".json") {
				if f, oErr := os.Open(p); oErr == nil {
					locks++
					time.Sleep(time.Duration(*holdMs) * time.Millisecond)
					_ = f.Close()
				}
			}
			return nil
		})
		time.Sleep(time.Duration(*intervalMs) * time.Millisecond)
	}
	fmt.Printf("av-lock finished: %d simulated scan locks\n", locks)
	return nil
}

// ---------- 4. scan-secrets: Audit all logs & outputs for leaked secrets ----------

func runScanSecrets(args []string) error {
	fs := flag.NewFlagSet("scan-secrets", flag.ExitOnError)
	root := fs.String("root", "", "directory to scan recursively")
	needles := fs.String("needles", "", "comma-separated secret strings that must NEVER appear")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *root == "" || *needles == "" {
		return fmt.Errorf("--root and --needles are required")
	}
	var patterns []string
	for _, n := range strings.Split(*needles, ",") {
		if t := strings.TrimSpace(n); t != "" {
			patterns = append(patterns, t)
		}
	}
	type finding struct {
		File   string `json:"file"`
		Line   int    `json:"line"`
		Needle string `json:"needle"`
	}
	var findings []finding
	var filesScanned int
	_ = filepath.WalkDir(*root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil || info.Size() > 20<<20 {
			return nil
		}
		// Skip intentionally written user config/vault files themselves; only scan logs & outputs.
		low := strings.ToLower(filepath.ToSlash(p))
		if strings.HasSuffix(low, ".exe") || strings.HasSuffix(low, ".dll") || strings.HasSuffix(low, ".zip") || strings.HasSuffix(low, ".gz") {
			return nil
		}
		f, oErr := os.Open(p)
		if oErr != nil {
			return nil
		}
		defer f.Close()
		filesScanned++
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
		lineNo := 0
		for sc.Scan() {
			lineNo++
			txt := sc.Text()
			for _, pat := range patterns {
				if strings.Contains(txt, pat) {
					findings = append(findings, finding{File: p, Line: lineNo, Needle: pat})
				}
			}
		}
		return nil
	})
	out := map[string]any{
		"files_scanned": filesScanned,
		"leak_count":    len(findings),
		"findings":      findings,
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
	if len(findings) > 0 {
		os.Exit(3)
	}
	return nil
}
