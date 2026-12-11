package engine

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

var ambientHostSecretEnvVars = []string{
	"AGENT_ONBOARD_API_KEY",
	"OPENAI_API_KEY",
	"OPENAI_BASE_URL",
	"ANTHROPIC_API_KEY",
	"ANTHROPIC_AUTH_TOKEN",
	"ANTHROPIC_BASE_URL",
	"CLAUDE_CODE_OAUTH_TOKEN",
}

func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

func wrapLoopbackDialContext(base func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if base == nil {
		base = (&net.Dialer{}).DialContext
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !isLoopbackAddr(addr) {
			return nil, fmt.Errorf("blocked non-loopback network dial in unit test: %s", addr)
		}
		return base(ctx, network, addr)
	}
}

func wrapLoopbackHTTPClient(c *http.Client) *http.Client {
	if c == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.DialContext = wrapLoopbackDialContext(tr.DialContext)
		return &http.Client{Transport: tr}
	}
	cp := *c
	if tr, ok := c.Transport.(*http.Transport); ok && tr != nil {
		cloned := tr.Clone()
		cloned.DialContext = wrapLoopbackDialContext(cloned.DialContext)
		cp.Transport = cloned
	}
	return &cp
}

func TestMain(m *testing.M) {
	for _, k := range ambientHostSecretEnvVars {
		_ = os.Setenv(k, "")
	}
	// Enforce loopback-only dialing on http.DefaultTransport in-place while preserving
	// its concrete *http.Transport type so http.DefaultTransport.(*http.Transport).Clone() never panics.
	if tr, ok := http.DefaultTransport.(*http.Transport); ok && tr != nil {
		tr.DialContext = wrapLoopbackDialContext(tr.DialContext)
	}
	os.Exit(m.Run())
}

var (
	scrubbedTestsMu sync.Mutex
	scrubbedTests   = map[testing.TB]struct{}{}
)

func scrubAmbientSecretsOnce(t testing.TB) {
	t.Helper()
	scrubbedTestsMu.Lock()
	_, already := scrubbedTests[t]
	if !already {
		scrubbedTests[t] = struct{}{}
		t.Cleanup(func() {
			scrubbedTestsMu.Lock()
			delete(scrubbedTests, t)
			scrubbedTestsMu.Unlock()
		})
	}
	scrubbedTestsMu.Unlock()

	if !already {
		for _, k := range ambientHostSecretEnvVars {
			t.Setenv(k, "")
		}
	}
}

// testEngineBuilder constructs a 100% host-isolated Engine backed by t.TempDir(),
// in-memory PathStores, a direct no-op ProxyOverride, an in-memory EnvAuditFn stub,
// a temp fake executable path, a stubbed Claude Git Bash detector, and cleared
// ambient host secret environment variables.
func testEngineBuilder(t testing.TB, opts ...func(*Engine)) *Engine {
	t.Helper()
	scrubAmbientSecretsOnce(t)

	root := t.TempDir()
	appHome := filepath.Join(root, "app-home")
	codexHome := filepath.Join(root, "codex-home")
	claudeHome := filepath.Join(root, "claude-home")
	desktopDir := filepath.Join(root, "desktop")
	userHomeDir := filepath.Join(root, "user-home")
	cwdDir := filepath.Join(root, "cwd")
	tempDir := filepath.Join(root, "temp")

	fakeExeDir := filepath.Join(root, "exe")
	if err := os.MkdirAll(fakeExeDir, 0o755); err != nil {
		t.Fatalf("mkdir fakeExeDir: %v", err)
	}
	fakeExe := filepath.Join(fakeExeDir, "agent-onboard.test.exe")
	if err := os.WriteFile(fakeExe, []byte("isolated-test-exe"), 0o755); err != nil {
		t.Fatalf("write fakeExe: %v", err)
	}

	direct := netutil.ProxyConfig{
		Mode:   netutil.ProxyModeDirect,
		Source: "direct",
		Alive:  true,
	}

	e := &Engine{
		Version: "0.2.0-test",
		UI:      ui.NewPrinter(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}),
		Registry: agent.NewRegistry(
			codex.NewCLI(),
			codex.NewApp(),
			claude.NewCLI(),
		),
		AppHome: appHome,
		AgentHomes: map[string]string{
			"codex":      codexHome,
			"codex-cli":  codexHome,
			"codex-app":  codexHome,
			"claude":     claudeHome,
			"claude-cli": claudeHome,
		},
		PathStore:        &memPathStore{},
		MachinePathStore: &memPathStore{},
		HTTPClient:       wrapLoopbackHTTPClient(nil),
		ProxyOverride:    &direct,
		EnvAuditFn:       func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
		LookupEnvFn:      os.Getenv,
		DetectOpts: &detect.Options{
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		},
		DetectAppxFn: func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		},
		ExePathFn: func() (string, error) { return fakeExe, nil },
		BundlePaths: &BundlePathHooks{
			DesktopDirFn:  func() (string, error) { return desktopDir, nil },
			UserHomeDirFn: func() (string, error) { return userHomeDir, nil },
			CwdFn:         func() (string, error) { return cwdDir, nil },
			TempDirFn:     func() string { return tempDir },
		},
	}

	for _, fn := range opts {
		if fn != nil {
			fn(e)
		}
	}
	if e.HTTPClient != nil {
		e.HTTPClient = wrapLoopbackHTTPClient(e.HTTPClient)
	}

	if strings.TrimSpace(e.AgentHomeRoot) != "" &&
		e.AgentHomes["codex"] == codexHome &&
		e.AgentHomes["claude"] == claudeHome {
		e.AgentHomes = nil
	}

	return e
}

func newIsolatedEngine(t testing.TB, opts ...func(*Engine)) *Engine {
	t.Helper()
	return testEngineBuilder(t, opts...)
}

func TestIsolatedEngineBuilderDefaults(t *testing.T) {
	for _, k := range ambientHostSecretEnvVars {
		t.Setenv(k, "ambient-secret-for-"+k)
	}

	eng := newIsolatedEngine(t)

	for _, k := range ambientHostSecretEnvVars {
		if got := os.Getenv(k); got != "" {
			t.Fatalf("expected %s cleared by testEngineBuilder, got %q", k, got)
		}
	}
	if eng.AppHome == "" || eng.AgentHomes["codex"] == "" || eng.AgentHomes["claude"] == "" {
		t.Fatalf("expected isolated homes populated: app=%q agents=%+v", eng.AppHome, eng.AgentHomes)
	}
	if eng.ProxyOverride == nil || eng.ProxyOverride.Mode != netutil.ProxyModeDirect {
		t.Fatalf("expected direct ProxyOverride, got %+v", eng.ProxyOverride)
	}
	if eng.EnvAuditFn == nil || !eng.EnvAuditFn(eng.AppHome, eng.AgentHomes["codex"]).System32InPath {
		t.Fatalf("expected stubbed EnvAuditFn")
	}
	if eng.ExePathFn == nil {
		t.Fatalf("expected ExePathFn populated")
	}
	exePath, err := eng.ExePathFn()
	if err != nil || exePath == "" {
		t.Fatalf("ExePathFn() = (%q, %v)", exePath, err)
	}
	if _, err := os.Stat(exePath); err != nil {
		t.Fatalf("expected fakeExe on disk at %s: %v", exePath, err)
	}
}
