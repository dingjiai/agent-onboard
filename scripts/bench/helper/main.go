package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: bench-helper <mock-api|fault-proxy|av-lock|scan-secrets|now-ms|run-timeout|report> [flags]")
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
	case "now-ms":
		fmt.Println(time.Now().UnixMilli())
		return
	case "run-timeout":
		err = runWithTimeout(args)
	case "report":
		err = runBuildReport(args)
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
	binDarwin := fs.String("bin-darwin", "", "path to darwin binary for mock self-update")
	darwinArch := fs.String("darwin-arch", runtime.GOARCH, "darwin architecture key for mock self-update")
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
		if *binDarwin != "" {
			sum, err := sha256File(*binDarwin)
			if err == nil {
				if tamper {
					sum = strings.Repeat("0", 64)
				}
				archKey := strings.TrimSpace(*darwinArch)
				if archKey == "" {
					archKey = runtime.GOARCH
				}
				u := base + "/update/bin/darwin/" + archKey
				if redirectHTTP {
					u = base + "/update/redirect-downgrade"
				}
				artifacts["darwin/"+archKey] = map[string]any{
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
	mux.HandleFunc("/update/bin/darwin/", func(w http.ResponseWriter, r *http.Request) {
		if *binDarwin == "" {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, *binDarwin)
	})
	mux.HandleFunc("/update/redirect-downgrade", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.invalid/downgrade.exe", http.StatusFound)
	})

	// Mock macOS Sparkle appcast + dynamically generated .zip bundle (zero binaries in git):
	// /codex-app/appcast.xml?version=26.1.0&build=100&bundle_id=com.openai.codex&zip_slip=0&redirect_http=0&min_os=13.0
	mux.HandleFunc("/codex-app/appcast.xml", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		ver := strings.TrimSpace(q.Get("version"))
		if ver == "" {
			ver = "26.1.0"
		}
		build := strings.TrimSpace(q.Get("build"))
		if build == "" {
			build = "100"
		}
		minOS := strings.TrimSpace(q.Get("min_os"))
		if minOS == "" {
			minOS = "13.0"
		}
		arch := strings.TrimSpace(q.Get("arch"))
		if arch == "" {
			arch = "arm64"
		}
		bundleID := strings.TrimSpace(q.Get("bundle_id"))
		if bundleID == "" {
			bundleID = "com.openai.codex"
		}
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		base := scheme + "://" + r.Host
		pkgURL := base + "/codex-app/pkg.zip?version=" + url.QueryEscape(ver) + "&build=" + url.QueryEscape(build) + "&bundle_id=" + url.QueryEscape(bundleID)
		zipSlip := q.Get("zip_slip") == "1"
		if zipSlip {
			pkgURL += "&zip_slip=1"
		}
		if q.Get("redirect_http") == "1" {
			pkgURL = base + "/update/redirect-downgrade"
		}
		zipBytes, zErr := buildMockMacCodexZip("ChatGPT.app", bundleID, ver, build, zipSlip)
		if zErr != nil {
			http.Error(w, zErr.Error(), 500)
			return
		}
		xmlBody := fmt.Sprintf(`<?xml version='1.0' encoding='utf-8'?>
<rss xmlns:sparkle="http://www.andymatuschak.org/xml-namespaces/sparkle" version="2.0">
  <channel>
    <title>Codex</title>
    <item>
      <title>%s</title>
      <sparkle:version>%s</sparkle:version>
      <sparkle:shortVersionString>%s</sparkle:shortVersionString>
      <sparkle:minimumSystemVersion>%s</sparkle:minimumSystemVersion>
      <sparkle:hardwareRequirements>%s</sparkle:hardwareRequirements>
      <enclosure url="%s" length="%d" type="application/octet-stream" />
    </item>
  </channel>
</rss>`, ver, build, ver, minOS, arch, strings.ReplaceAll(pkgURL, "&", "&amp;"), len(zipBytes))
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(200)
		_, _ = w.Write([]byte(xmlBody))
	})

	mux.HandleFunc("/codex-app/pkg.zip", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		ver := strings.TrimSpace(q.Get("version"))
		if ver == "" {
			ver = "26.1.0"
		}
		build := strings.TrimSpace(q.Get("build"))
		if build == "" {
			build = "100"
		}
		bundleID := strings.TrimSpace(q.Get("bundle_id"))
		if bundleID == "" {
			bundleID = "com.openai.codex"
		}
		zipSlip := q.Get("zip_slip") == "1"
		data, err := buildMockMacCodexZip("ChatGPT.app", bundleID, ver, build, zipSlip)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(200)
		_, _ = w.Write(data)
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
	// Model realistic on-access AV scanning: scan each newly created or modified executable/script/temp
	// file once rather than holding handles across hundreds of unchanged JSON files in an infinite loop.
	seen := make(map[string]int64)
	var locks int
	for time.Now().Before(deadline) {
		_ = filepath.WalkDir(*dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			low := strings.ToLower(d.Name())
			if !strings.HasSuffix(low, ".exe") && !strings.HasSuffix(low, ".dll") && !strings.HasSuffix(low, ".cmd") && !strings.HasSuffix(low, ".tmp") {
				return nil
			}
			info, iErr := d.Info()
			if iErr != nil {
				return nil
			}
			sig := info.ModTime().UnixNano() ^ info.Size()
			if prev, ok := seen[p]; ok && prev == sig {
				return nil
			}
			if f, oErr := os.Open(p); oErr == nil {
				seen[p] = sig
				locks++
				time.Sleep(time.Duration(*holdMs) * time.Millisecond)
				_ = f.Close()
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

func buildMockMacCodexZip(topAppName, bundleID, ver, build string, injectZipSlip bool) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, mode os.FileMode, body string) error {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(body))
		return err
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>CFBundleIdentifier</key><string>%s</string>
  <key>CFBundleName</key><string>ChatGPT</string>
  <key>CFBundleDisplayName</key><string>ChatGPT</string>
  <key>CFBundleExecutable</key><string>ChatGPT</string>
  <key>CFBundleShortVersionString</key><string>%s</string>
  <key>CFBundleVersion</key><string>%s</string>
  <key>LSMinimumSystemVersion</key><string>13.0</string>
</dict></plist>`, bundleID, ver, build)
	for _, fn := range []func() error{
		func() error { return add(topAppName+"/Contents/Info.plist", 0o644, plist) },
		func() error { return add(topAppName+"/Contents/MacOS/ChatGPT", 0o755, "#!/bin/sh\nexit 0\n") },
		func() error {
			return add(topAppName+"/Contents/Frameworks/Helper.framework/Versions/A/Helper", 0o755, "helper-bin")
		},
		func() error {
			return add(topAppName+"/Contents/Frameworks/Helper.framework/Versions/Current", os.ModeSymlink|0o777, "A")
		},
	} {
		if err := fn(); err != nil {
			_ = zw.Close()
			return nil, err
		}
	}
	if injectZipSlip {
		if err := add(topAppName+"/Contents/escape", os.ModeSymlink|0o777, "../../../../etc/passwd"); err != nil {
			_ = zw.Close()
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ---------- 5. run-timeout: Cross-platform command timeout (stock macOS lacks GNU timeout) ----------

func runWithTimeout(args []string) error {
	fs := flag.NewFlagSet("run-timeout", flag.ExitOnError)
	sec := fs.Int("sec", 120, "timeout in seconds")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		return fmt.Errorf("usage: bench-helper run-timeout -sec N -- <cmd> [args...]")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*sec)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cmdArgs[0], cmdArgs[1:]...)
	configureTimeoutCmd(cmd)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		fmt.Fprintf(os.Stderr, "timed out after %ds\n", *sec)
		os.Exit(124)
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			os.Exit(ee.ExitCode())
		}
		return err
	}
	return nil
}

// ---------- 6. report: Pure-Go schema-identical report generator (replaces PowerShell on macOS) ----------

type benchRecord struct {
	Timestamp      string  `json:"timestamp"`
	Platform       string  `json:"platform"`
	Furnace        string  `json:"furnace"`
	CaseID         string  `json:"case_id"`
	Suite          string  `json:"suite"`
	Round          int     `json:"round"`
	Dimension      string  `json:"dimension"`
	Target         string  `json:"target"`
	Mirror         string  `json:"mirror"`
	NetworkProfile string  `json:"network_profile"`
	Status         string  `json:"status"`
	DurationMS     float64 `json:"duration_ms"`
	ExitCode       int     `json:"exit_code"`
	DiskDeltaMB    float64 `json:"disk_delta_mb"`
	NpmCacheMB     float64 `json:"npm_cache_mb"`
	LeakCheckPass  bool    `json:"leak_check_pass"`
	PathDiff       string  `json:"path_diff"`
	ConfigDiff     string  `json:"config_diff"`
	Summary        string  `json:"summary"`
	ErrorSnippet   string  `json:"error_snippet"`
	ArtifactPath   string  `json:"artifact_path"`
}

func percentile(vals []float64, pct float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]float64(nil), vals...)
	sort.Float64s(cp)
	idx := int(math.Ceil((pct/100.0)*float64(len(cp)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return math.Round(cp[idx]*10) / 10
}

type statusSummary struct {
	pass, fail, warn, skip int
	sumMS                  float64
	durs                   []float64
}

func summarizeStatuses(recs []benchRecord) statusSummary {
	s := statusSummary{durs: make([]float64, 0, len(recs))}
	for _, r := range recs {
		s.sumMS += r.DurationMS
		s.durs = append(s.durs, r.DurationMS)
		switch r.Status {
		case "PASS":
			s.pass++
		case "FAIL":
			s.fail++
		case "WARN":
			s.warn++
		case "SKIP":
			s.skip++
		}
	}
	return s
}

func runBuildReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	runDir := fs.String("run-dir", "", "bench run directory containing results.jsonl")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*runDir) == "" {
		return fmt.Errorf("-run-dir is required")
	}
	resultsPath := filepath.Join(*runDir, "results.jsonl")
	csvPath := filepath.Join(*runDir, "metrics.csv")
	reportPath := filepath.Join(*runDir, "report.md")

	// Prefer per-furnace results-*.jsonl when present and write the merged results.jsonl;
	// fall back to existing results.jsonl (e.g. macOS bench or historical runs).
	perFurnace, _ := filepath.Glob(filepath.Join(*runDir, "results-*.jsonl"))
	sort.Strings(perFurnace)
	inputPaths := perFurnace
	if len(inputPaths) == 0 {
		inputPaths = []string{resultsPath}
	}

	var recs []benchRecord
	var mergedLines []string
	for _, p := range inputPaths {
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		lineNo := 0
		for sc.Scan() {
			lineNo++
			line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\xef\xbb\xbf"))
			if line == "" {
				continue
			}
			var r benchRecord
			if jErr := json.Unmarshal([]byte(line), &r); jErr != nil {
				_ = f.Close()
				return fmt.Errorf("malformed JSONL at %s:%d: %w", p, lineNo, jErr)
			}
			recs = append(recs, r)
			if len(perFurnace) > 0 {
				mergedLines = append(mergedLines, line)
			}
		}
		scErr := sc.Err()
		_ = f.Close()
		if scErr != nil {
			return fmt.Errorf("failed reading %s: %w", p, scErr)
		}
	}
	if len(recs) == 0 {
		return fmt.Errorf("results.jsonl is empty in %s", *runDir)
	}
	if len(perFurnace) > 0 {
		if err := os.WriteFile(resultsPath, []byte(strings.Join(mergedLines, "\n")+"\n"), 0o644); err != nil {
			return fmt.Errorf("failed writing merged %s: %w", resultsPath, err)
		}
	}

	// Write 21-column metrics.csv.
	cf, err := os.Create(csvPath)
	if err != nil {
		return err
	}
	cw := csv.NewWriter(cf)
	_ = cw.Write([]string{
		"timestamp", "platform", "furnace", "case_id", "suite", "round", "dimension",
		"target", "mirror", "network_profile", "status", "duration_ms", "exit_code",
		"disk_delta_mb", "npm_cache_mb", "leak_check_pass", "path_diff", "config_diff",
		"summary", "error_snippet", "artifact_path",
	})
	for _, r := range recs {
		_ = cw.Write([]string{
			r.Timestamp, r.Platform, r.Furnace, r.CaseID, r.Suite, strconv.Itoa(r.Round), r.Dimension,
			r.Target, r.Mirror, r.NetworkProfile, r.Status, fmt.Sprintf("%.0f", r.DurationMS), strconv.Itoa(r.ExitCode),
			fmt.Sprintf("%.2f", r.DiskDeltaMB), fmt.Sprintf("%.2f", r.NpmCacheMB), strconv.FormatBool(r.LeakCheckPass),
			r.PathDiff, r.ConfigDiff, r.Summary, r.ErrorSnippet, r.ArtifactPath,
		})
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		_ = cf.Close()
		return err
	}
	if err := cf.Close(); err != nil {
		return err
	}

	all := summarizeStatuses(recs)
	var secretLeaks, invViolations int
	for _, r := range recs {
		if !r.LeakCheckPass {
			secretLeaks++
		}
		if strings.Contains(r.ErrorSnippet, "INVARIANT VIOLATION") {
			invViolations++
		}
	}
	type furnaceDone struct {
		Furnace string `json:"furnace"`
		Status  string `json:"status"`
		Notes   string `json:"notes"`
	}
	cleanMD := func(s string) string {
		return strings.TrimSpace(strings.NewReplacer("|", "/", "\r", "", "\n", " ").Replace(s))
	}
	doneByFurnace := map[string]furnaceDone{}
	var incompleteFurnaces []furnaceDone
	if doneFiles, _ := filepath.Glob(filepath.Join(*runDir, "done-*.json")); len(doneFiles) > 0 {
		sort.Strings(doneFiles)
		for _, df := range doneFiles {
			baseName := filepath.Base(df)
			inferred := strings.TrimSuffix(strings.TrimPrefix(baseName, "done-"), ".json")
			raw, rErr := os.ReadFile(df)
			if rErr != nil {
				d := furnaceDone{Furnace: inferred, Status: "CORRUPT_DONE", Notes: fmt.Sprintf("failed reading %s: %v", baseName, rErr)}
				doneByFurnace[inferred] = d
				incompleteFurnaces = append(incompleteFurnaces, d)
				continue
			}
			var d furnaceDone
			if jErr := json.Unmarshal(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}), &d); jErr != nil || strings.TrimSpace(d.Furnace) == "" {
				note := fmt.Sprintf("malformed %s", baseName)
				if jErr != nil {
					note = fmt.Sprintf("malformed %s: %v", baseName, jErr)
				}
				d = furnaceDone{Furnace: inferred, Status: "CORRUPT_DONE", Notes: note}
				doneByFurnace[inferred] = d
				incompleteFurnaces = append(incompleteFurnaces, d)
				continue
			}
			doneByFurnace[d.Furnace] = d
			if !strings.EqualFold(strings.TrimSpace(d.Status), "COMPLETED") {
				incompleteFurnaces = append(incompleteFurnaces, d)
			}
		}
	}

	byPF := map[string][]benchRecord{}
	for _, r := range recs {
		k := r.Platform + "|" + r.Furnace
		byPF[k] = append(byPF[k], r)
	}
	var pfKeys []string
	for k := range byPF {
		pfKeys = append(pfKeys, k)
	}
	sort.Strings(pfKeys)

	// In per-furnace mode (results-*.jsonl or any done-*.json present), missing done-<f>.json is fail-closed.
	requireDone := len(perFurnace) > 0 || len(doneByFurnace) > 0
	if requireDone {
		for _, k := range pfKeys {
			furnace := strings.SplitN(k, "|", 2)[1]
			if _, ok := doneByFurnace[furnace]; !ok {
				d := furnaceDone{Furnace: furnace, Status: "MISSING_DONE", Notes: fmt.Sprintf("missing done-%s.json (possible crash or host timeout)", furnace)}
				doneByFurnace[furnace] = d
				incompleteFurnaces = append(incompleteFurnaces, d)
			}
		}
	}

	total := len(recs)
	passRate := math.Round(float64(all.pass)*10000.0/float64(total)) / 100.0
	totalSec := math.Round(all.sumMS/100.0) / 10.0

	var md strings.Builder
	fmt.Fprintf(&md, "# agent-onboard Exhaustive Real-World Bench Report\n\n")
	if len(incompleteFurnaces) > 0 {
		var parts []string
		for _, cf := range incompleteFurnaces {
			note := cleanMD(cf.Notes)
			if note != "" {
				parts = append(parts, fmt.Sprintf("%s (%s: %s)", cf.Furnace, cleanMD(cf.Status), note))
			} else {
				parts = append(parts, fmt.Sprintf("%s (%s)", cf.Furnace, cleanMD(cf.Status)))
			}
		}
		fmt.Fprintf(&md, "> **WARNING: INCOMPLETE RUN** — %d furnace(s) did not complete: %s\n\n", len(incompleteFurnaces), strings.Join(parts, "; "))
	}
	fmt.Fprintf(&md, "- **Run Directory**: `%s`\n", *runDir)
	fmt.Fprintf(&md, "- **Generated At**: %s\n", time.Now().Format("2006-01-02 15:04:05 -0700"))
	fmt.Fprintf(&md, "- **Total Cases**: **%d** (PASS: **%d** | FAIL: **%d** | WARN: **%d** | SKIP: **%d** | Pass Rate: **%.2f%%**)\n", total, all.pass, all.fail, all.warn, all.skip, passRate)
	fmt.Fprintf(&md, "- **Cumulative Case Execution Time**: **%.1fs** (~%.1f min)\n", totalSec, totalSec/60.0)
	fmt.Fprintf(&md, "- **Security & Invariant Audit**: Secret Leaks = **%d** | Config-Touch Violations = **%d**\n", secretLeaks, invViolations)
	fmt.Fprintf(&md, "- **Harness Status**: Incomplete Furnaces = **%d**\n\n", len(incompleteFurnaces))

	// 1. Platform & Furnace Overview
	md.WriteString("## 1. Platform & Furnace Overview\n\n")
	md.WriteString("| Platform | Furnace | Run Status | Total | PASS | FAIL | WARN | SKIP | Pass Rate | Sum Time (s) |\n")
	md.WriteString("| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, k := range pfKeys {
		parts := strings.SplitN(k, "|", 2)
		grp := byPF[k]
		g := summarizeStatuses(grp)
		runStatus := "N/A"
		if d, ok := doneByFurnace[parts[1]]; ok && strings.TrimSpace(d.Status) != "" {
			runStatus = cleanMD(d.Status)
			if !strings.EqualFold(runStatus, "COMPLETED") {
				runStatus = "**" + runStatus + "**"
			}
		}
		fmt.Fprintf(&md, "| %s | %s | %s | %d | %d | %d | %d | %d | %.1f%% | %.1f |\n",
			parts[0], parts[1], runStatus, len(grp), g.pass, g.fail, g.warn, g.skip, float64(g.pass)*100.0/float64(len(grp)), g.sumMS/1000.0)
	}
	md.WriteString("\n")

	// 2. Coverage by Dimension
	md.WriteString("## 2. Coverage by Dimension\n\n")
	md.WriteString("| Dimension | Total | PASS | FAIL | WARN | SKIP | P50 (ms) | P95 (ms) |\n")
	md.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	byDim := map[string][]benchRecord{}
	for _, r := range recs {
		byDim[r.Dimension] = append(byDim[r.Dimension], r)
	}
	var dimKeys []string
	for k := range byDim {
		dimKeys = append(dimKeys, k)
	}
	sort.Strings(dimKeys)
	for _, k := range dimKeys {
		grp := byDim[k]
		g := summarizeStatuses(grp)
		fmt.Fprintf(&md, "| %s | %d | %d | %d | %d | %d | %.1f | %.1f |\n",
			k, len(grp), g.pass, g.fail, g.warn, g.skip, percentile(g.durs, 50), percentile(g.durs, 95))
	}
	md.WriteString("\n")

	// 3. Mirror Scorecard
	byMir := map[string][]benchRecord{}
	for _, r := range recs {
		if strings.TrimSpace(r.Mirror) != "" {
			k := r.Platform + "|" + r.Mirror + "|" + r.Target
			byMir[k] = append(byMir[k], r)
		}
	}
	if len(byMir) > 0 {
		md.WriteString("## 3. Mirror & Download Source Scorecard\n\n")
		md.WriteString("| Platform | Mirror | Target | Runs | PASS | FAIL | Pass Rate | Min (ms) | P50 (ms) | P95 (ms) | Max (ms) | Max npm-cache (MB) |\n")
		md.WriteString("| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
		var mKeys []string
		for k := range byMir {
			mKeys = append(mKeys, k)
		}
		sort.Strings(mKeys)
		for _, k := range mKeys {
			parts := strings.SplitN(k, "|", 3)
			grp := byMir[k]
			g := summarizeStatuses(grp)
			var minV, maxV, maxCache float64
			for i, r := range grp {
				if i == 0 || r.DurationMS < minV {
					minV = r.DurationMS
				}
				if r.DurationMS > maxV {
					maxV = r.DurationMS
				}
				if r.NpmCacheMB > maxCache {
					maxCache = r.NpmCacheMB
				}
			}
			fmt.Fprintf(&md, "| %s | %s | %s | %d | %d | %d | %.1f%% | %.1f | %.1f | %.1f | %.1f | %.2f |\n",
				parts[0], parts[1], parts[2], len(grp), g.pass, g.fail, float64(g.pass)*100.0/float64(len(grp)),
				minV, percentile(g.durs, 50), percentile(g.durs, 95), maxV, maxCache)
		}
		md.WriteString("\n")
	}

	// 4. Soak Stability
	var soakRecs []benchRecord
	for _, r := range recs {
		if r.Dimension == "soak" {
			soakRecs = append(soakRecs, r)
		}
	}
	if len(soakRecs) > 0 {
		md.WriteString("## 4. Multi-Round Lifecycle Soak Trend\n\n")
		md.WriteString("| Platform | Case ID | Round | Status | Duration (ms) | npm-cache (MB) | Summary |\n")
		md.WriteString("| --- | --- | ---: | --- | ---: | ---: | --- |\n")
		for _, sr := range soakRecs {
			sum := strings.NewReplacer("|", "/", "\r", "", "\n", " ").Replace(sr.Summary)
			fmt.Fprintf(&md, "| %s | %s | %d | %s | %.0f | %.2f | %s |\n",
				sr.Platform, sr.CaseID, sr.Round, sr.Status, sr.DurationMS, sr.NpmCacheMB, sum)
		}
		md.WriteString("\n")
	}

	// 5. Failure & Warning Catalog
	var issues []benchRecord
	for _, r := range recs {
		if r.Status == "FAIL" || r.Status == "WARN" {
			issues = append(issues, r)
		}
	}
	for _, cf := range incompleteFurnaces {
		issues = append(issues, benchRecord{
			Status:       cleanMD(cf.Status),
			Platform:     "furnace",
			CaseID:       "furnace-" + cf.Furnace,
			Dimension:    "harness",
			Summary:      cleanMD(cf.Notes),
			ArtifactPath: "fatal-" + cf.Furnace + ".log",
		})
	}
	fmt.Fprintf(&md, "## 5. Failure & Warning Catalog (%d items)\n\n", len(issues))
	if len(issues) == 0 {
		md.WriteString("Zero failures or warnings recorded across all runs.\n")
	} else {
		md.WriteString("| Status | Platform | Case ID | Dimension | Mirror / Net | Exit | Error / Summary | Artifact |\n")
		md.WriteString("| --- | --- | --- | --- | --- | ---: | --- | --- |\n")
		for _, it := range issues {
			netInfo := it.NetworkProfile
			if it.Mirror != "" {
				netInfo = it.Mirror + " / " + it.NetworkProfile
			}
			msg := it.ErrorSnippet
			if msg == "" {
				msg = it.Summary
			}
			msg = strings.NewReplacer("|", "/", "\r", "", "\n", " ").Replace(msg)
			art := "-"
			if it.ArtifactPath != "" {
				art = filepath.Base(it.ArtifactPath)
			}
			fmt.Fprintf(&md, "| **%s** | %s | `%s` | %s | %s | %d | %s | `%s` |\n",
				it.Status, it.Platform, it.CaseID, it.Dimension, netInfo, it.ExitCode, msg, art)
		}
	}
	md.WriteString("\n## 6. Raw Data Files\n\n")
	md.WriteString("- JSONL raw telemetry: `results.jsonl`\n")
	md.WriteString("- Flat CSV for pivot analysis: `metrics.csv`\n")
	md.WriteString("- Failure/warning logs: `artifacts/`\n")

	if err := os.WriteFile(reportPath, []byte(md.String()), 0o644); err != nil {
		return err
	}
	fmt.Printf("Generated report: %s (CSV: %s)\n", reportPath, csvPath)
	if len(incompleteFurnaces) > 0 {
		return fmt.Errorf("%d furnace(s) did not complete cleanly (see %s)", len(incompleteFurnaces), reportPath)
	}
	return nil
}
