package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestWave5ClaudeWindowsAutoHostsPortableGitAndOneKeyWorkspaceLauncher(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })
	for _, k := range []string{"CLAUDE_CODE_GIT_BASH_PATH", "ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
		t.Setenv(k, "")
	}

	claudeKey := "sk-ant-wave5-e2e-secret-1234567890"
	nodeZipBytes, nodeZipHash := makeFakeNodeZip(t)
	gitPayload := []byte("fake-portable-git-sfx")
	gitSum := sha256.Sum256(gitPayload)
	gitHash := hex.EncodeToString(gitSum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/npm/":
			w.WriteHeader(http.StatusOK)
		case "/node/index.json":
			_, _ = w.Write([]byte(`[{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip"]}]`))
		case "/node/v22.14.0/SHASUMS256.txt":
			_, _ = w.Write([]byte(nodeZipHash + "  node-v22.14.0-win-x64.zip\n"))
		case "/node/v22.14.0/node-v22.14.0-win-x64.zip":
			_, _ = w.Write(nodeZipBytes)
		case "/git/v2.56.1.windows.2/PortableGit-2.56.1.2-64-bit.7z.exe":
			_, _ = w.Write(gitPayload)
		case "/anthropic/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
		case "/anthropic/v1/messages/count_tokens":
			_, _ = w.Write([]byte(`{"input_tokens":8}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	claudeHome := t.TempDir()
	desktopDir := filepath.Join(t.TempDir(), "Desktop")
	staleSysPath := `C:\Windows\System32`
	userStore := &memPathStore{val: staleSysPath}
	winOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}

	// Interactive TTY input:
	//   1) "\n"  -> accept recommended model #1 (claude-sonnet-4-5)
	//   2) "y\n" -> confirm writing Claude configuration
	//   3) "\n"  -> accept default [1] open Desktop/AI-Workspace and launch new terminal!
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("\ny\n\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }

	var launchedReqs []WorkspaceLaunchRequest

	eng := testEngineBuilder(t, func(e *Engine) {
		e.UI = p
		e.AppHome = appHome
		e.SetAgentHome("claude", claudeHome)
		e.BundlePaths.DesktopDirFn = func() (string, error) { return desktopDir, nil }
		// Real Claude adapter with FindGitBashFn=nil (using isolated LookPath returning empty so host Git is hidden)
		e.Registry = agent.NewRegistry(
			codex.New(),
			&claude.Adapter{
				FindGitBashFn: func(_ context.Context, deps agent.RuntimeDeps) (string, bool) {
					return claude.DetectGitBashIn(deps.AppHome, func(string) (string, error) {
						return "", os.ErrNotExist
					})
				},
			},
		)
		e.HTTPClient = srv.Client()
		e.NodeMirrorBase = srv.URL + "/node"
		e.GitMirrorBase = srv.URL + "/git"
		e.NpmRegistry = srv.URL + "/npm/"
		e.PathStore = userStore
		e.DetectOpts = &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &winOS,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
		e.GitExtractFn = func(_ context.Context, _ string, stageDir string) error {
			for _, rel := range []string{
				filepath.Join("bin", "bash.exe"),
				filepath.Join("usr", "bin", "bash.exe"),
				filepath.Join("cmd", "git.exe"),
			} {
				fp := filepath.Join(stageDir, rel)
				if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(fp, []byte("exe"), 0o755); err != nil {
					return err
				}
			}
			return nil
		}
		e.Runner = func(_ context.Context, name string, args []string, _ []string) (string, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "install") && strings.Contains(joined, "@anthropic-ai/claude-code") {
				npmDir := filepath.Join(appHome, "agents", "claude", "npm")
				_ = os.MkdirAll(npmDir, 0o755)
				_ = os.WriteFile(filepath.Join(npmDir, "claude.cmd"), []byte("@echo 1.0.0\r\n"), 0o755)
				return "added 1 package\n", nil
			}
			if strings.HasSuffix(name, "git.exe") {
				return "git version 2.56.1.windows.2\n", nil
			}
			if strings.HasSuffix(name, "bash.exe") {
				return "GNU bash, version 5.2.37\n", nil
			}
			if strings.Contains(joined, "-v") {
				return "v22.14.0\n", nil
			}
			return "1.0.0\n", nil
		}
		e.LaunchWorkspaceFn = func(req WorkspaceLaunchRequest) error {
			launchedReqs = append(launchedReqs, req)
			return nil
		}
	})

	// Override Git SHA-256 check via matching test server? Wait: GitInstaller checks PinnedGitSHA256AMD64 when ExpectedSHA256 is empty;
	// let's wire Engine.GitSHA256Override so end-to-end Engine tests can test real HTTP download + SHA-256 verification!
	eng.GitSHA256Override = gitHash

	t.Setenv("AGENT_ONBOARD_API_KEY", claudeKey)
	if err := eng.RunOnboarding(context.Background(), ConfigureOptions{
		Agent:   "claude",
		BaseURL: srv.URL + "/anthropic",
	}); err != nil {
		t.Fatalf("RunOnboarding claude failed: %v\nstdout:\n%s\nstderr:\n%s", err, out.String(), errOut.String())
	}

	// 1. PortableGit hosted at <AppHome>/runtimes/git and written to settings.json!
	wantBash := install.GitBashPath(appHome)
	if _, err := os.Stat(wantBash); err != nil {
		t.Fatalf("expected managed bash.exe at %s: %v", wantBash, err)
	}
	curCfg, err := claude.NewClaudeWriter(claudeHome).ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent: %v", err)
	}
	if curCfg.GitBashPath != wantBash {
		t.Fatalf("expected settings.json env.CLAUDE_CODE_GIT_BASH_PATH = %q, got %q", wantBash, curCfg.GitBashPath)
	}
	if strings.Contains(out.String(), "当前未检测到 Git for Windows") {
		t.Fatalf("must NOT print missing Git Bash warning after PortableGit auto-hosting succeeded:\n%s", out.String())
	}

	// 2. One-key workspace terminal launcher created <Desktop>/AI-Workspace, prepended refreshed PATH, and set SkipExitPause!
	wantWorkspace := filepath.Join(desktopDir, DefaultWorkspaceFolderName)
	if info, err := os.Stat(wantWorkspace); err != nil || !info.IsDir() {
		t.Fatalf("expected workspace folder created at %s: %v", wantWorkspace, err)
	}
	if len(launchedReqs) != 1 {
		t.Fatalf("expected 1 LaunchWorkspaceFn invocation, got %d", len(launchedReqs))
	}
	req := launchedReqs[0]
	if req.WorkspaceDir != wantWorkspace || req.BinaryName != "claude" {
		t.Fatalf("unexpected WorkspaceLaunchRequest: %+v", req)
	}
	if req.ExtraEnv["CLAUDE_CODE_GIT_BASH_PATH"] != wantBash {
		t.Fatalf("expected CLAUDE_CODE_GIT_BASH_PATH in ExtraEnv, got %+v", req.ExtraEnv)
	}
	var mergedPath string
	for _, kv := range req.MergedEnv {
		if len(kv) >= 5 && strings.EqualFold(kv[:5], "PATH=") {
			mergedPath = kv[5:]
			break
		}
	}
	for _, mustDir := range []string{
		filepath.Join(appHome, "agents", "claude", "npm"),
		install.RuntimeDir(appHome, "node"),
		install.GitCmdDir(appHome),
	} {
		idxManaged := strings.Index(strings.ToLower(mergedPath), strings.ToLower(mustDir))
		idxSys := strings.Index(strings.ToLower(mergedPath), strings.ToLower(staleSysPath))
		if idxManaged < 0 || (idxSys >= 0 && idxManaged > idxSys) {
			t.Fatalf("expected managed dir %s prepended BEFORE stale system PATH (%s) in MergedEnv PATH=%s", mustDir, staleSysPath, mergedPath)
		}
	}
	if !eng.UI.SkipExitPause {
		t.Fatalf("expected UI.SkipExitPause=true after launching new workspace terminal")
	}

	// 3. Uninstall cleans up Claude, shared Node, AND PortableGit zero-trace!
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Agent: "claude", Yes: true}); err != nil {
		t.Fatalf("RunUninstall claude failed: %v", err)
	}
	for _, gone := range []string{
		install.RuntimeDir(appHome, "git"),
		install.RuntimeDir(appHome, "node"),
		filepath.Join(appHome, "agents", "claude", "npm"),
		filepath.Join(claudeHome, "settings.json"),
	} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed after uninstall", gone)
		}
	}
	if userStore.val != staleSysPath {
		t.Fatalf("expected user PATH restored to %q, got %q", staleSysPath, userStore.val)
	}
}

func TestWave5CloudflareWorkerUserAgentRouter(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed in test host")
	}
	rawWorker, err := os.ReadFile(filepath.Join("..", "..", "web", "worker.js"))
	if err != nil {
		t.Fatal(err)
	}
	workerPath := filepath.Join(t.TempDir(), "worker.mjs")
	if err := os.WriteFile(workerPath, rawWorker, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `
import { pathToFileURL } from "node:url";
import assert from "node:assert/strict";
const mod = await import(pathToFileURL(process.env.AO_WORKER_PATH).href);
const { resolveRoute } = mod;
const worker = mod.default;

// 1. PowerShell 5.1 & PowerShell 7 & curl hitting / and /beta receive pure install.ps1
for (const ua of [
  "Mozilla/5.0 (Windows NT; Windows NT 10.0; zh-CN) WindowsPowerShell/5.1.22621.2506",
  "PowerShell/7.4.6",
  "curl/8.7.1",
  "Wget/1.21.4",
]) {
  const rStable = resolveRoute("/", ua, "*/*");
  assert.equal(rStable.key, "install.ps1");
  assert.equal(rStable.contentType, "text/plain; charset=utf-8");
  assert.equal(rStable.vary, true);

  const rBeta = resolveRoute("/beta", ua, "*/*");
  assert.equal(rBeta.key, "beta/install.ps1");
  assert.equal(rBeta.contentType, "text/plain; charset=utf-8");
}

// 2. Browsers and search/AI crawlers hitting / and /beta receive clean UTF-8 index.html
for (const ua of [
  "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0",
  "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_7) AppleWebKit/605.1.15 Version/18.0 Safari/605.1.15",
  "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
  "Mozilla/5.0 (compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm)",
  "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; OAI-SearchBot/1.0)",
  "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; PerplexityBot/1.0)",
  "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; ClaudeBot/1.0)",
]) {
  const rStable = resolveRoute("/", ua, "text/html,application/xhtml+xml");
  assert.equal(rStable.key, "index.html");
  assert.equal(rStable.contentType, "text/html; charset=utf-8");

  const rBeta = resolveRoute("/beta/", ua, "text/html");
  assert.equal(rBeta.key, "beta/index.html");
  assert.equal(rBeta.contentType, "text/html; charset=utf-8");
}

// 3. Native edge SEO/GEO endpoints (/robots.txt, /sitemap.xml, /llms.txt) without R2 dependency
const rRobots = resolveRoute("/robots.txt", "Googlebot", "*/*");
assert.equal(rRobots.key, "robots.txt");
assert.equal(rRobots.contentType, "text/plain; charset=utf-8");
assert.match(rRobots.inlineBody, /Allow: \//);
assert.match(rRobots.inlineBody, /Allow: \/llms\.txt/);
assert.match(rRobots.inlineBody, /Disallow: \/beta/);
assert.match(rRobots.inlineBody, /Sitemap: https:\/\/get\.dingjiai\.com\/sitemap\.xml/);

const rSitemap = resolveRoute("/sitemap.xml", "bingbot", "*/*");
assert.equal(rSitemap.key, "sitemap.xml");
assert.equal(rSitemap.contentType, "application/xml; charset=utf-8");
assert.match(rSitemap.inlineBody, /https:\/\/get\.dingjiai\.com\//);
assert.match(rSitemap.inlineBody, /https:\/\/get\.dingjiai\.com\/llms\.txt/);

const rLlms = resolveRoute("/llms.txt", "OAI-SearchBot", "*/*");
assert.equal(rLlms.key, "llms.txt");
assert.equal(rLlms.contentType, "text/plain; charset=utf-8");
assert.match(rLlms.inlineBody, /Codex CLI/);
assert.match(rLlms.inlineBody, /Claude Code/);

for (const [ep, wantCt] of [
  ["/robots.txt", "text/plain; charset=utf-8"],
  ["/sitemap.xml", "application/xml; charset=utf-8"],
  ["/llms.txt", "text/plain; charset=utf-8"],
]) {
  const getResp = await worker.fetch(new Request("https://get.dingjiai.com" + ep, { method: "GET" }), {});
  assert.equal(getResp.status, 200);
  assert.equal(getResp.headers.get("Content-Type"), wantCt);
  assert.ok((await getResp.text()).length > 20);

  const headResp = await worker.fetch(new Request("https://get.dingjiai.com" + ep, { method: "HEAD" }), {});
  assert.equal(headResp.status, 200);
  assert.equal(headResp.headers.get("Content-Type"), wantCt);
  assert.equal(await headResp.text(), "");
}

// 4. Direct asset paths, strict two-segment /releases/ validation & unknown paths
assert.equal(resolveRoute("/install.ps1", "Mozilla/5.0", "text/html").key, "install.ps1");
assert.equal(resolveRoute("/manifest.json", "Go-http-client/2.0", "").contentType, "application/json; charset=utf-8");
assert.equal(resolveRoute("/releases/v0.2.0/agent-onboard.exe", "", "").immutable, true);
assert.equal(resolveRoute("/releases/v0.2.0-rc.1/manifest.json", "", "").immutable, false);
for (const badRel of [
  "/releases/",
  "/releases/..",
  "/releases/v0.2.0/..",
  "/releases/v0.2.0/../manifest.json",
  "/releases/a/b/c.exe",
  "/unknown-route",
]) {
  assert.equal(resolveRoute(badRel, "", ""), null, "expected null for " + badRel);
}

// 5. HTML responses carry X-Frame-Options & Referrer-Policy while CLI responses return script text
const mockBucket = {
  async get(key) {
    if (key === "index.html") return { body: "<!DOCTYPE html><html></html>", httpEtag: '"html-v1"' };
    if (key === "install.ps1") return { body: "Write-Host 'ok'\n", httpEtag: '"ps1-v1"' };
    return null;
  },
};
const htmlResp = await worker.fetch(
  new Request("https://get.dingjiai.com/", {
    method: "GET",
    headers: { "User-Agent": "Mozilla/5.0 Chrome/131.0.0.0", Accept: "text/html" },
  }),
  { R2_BUCKET: mockBucket },
);
assert.equal(htmlResp.status, 200);
assert.equal(htmlResp.headers.get("Content-Type"), "text/html; charset=utf-8");
assert.equal(htmlResp.headers.get("X-Frame-Options"), "DENY");
assert.equal(htmlResp.headers.get("Referrer-Policy"), "strict-origin-when-cross-origin");
assert.equal(htmlResp.headers.get("X-Content-Type-Options"), "nosniff");

const psResp = await worker.fetch(
  new Request("https://get.dingjiai.com/", {
    method: "GET",
    headers: { "User-Agent": "WindowsPowerShell/5.1.22621.2506", Accept: "*/*" },
  }),
  { R2_BUCKET: mockBucket },
);
assert.equal(psResp.status, 200);
assert.equal(psResp.headers.get("Content-Type"), "text/plain; charset=utf-8");
assert.equal(psResp.headers.get("X-Frame-Options"), null);
assert.match(await psResp.text(), /Write-Host/);
console.log("WORKER_ROUTES_OK");
`
	cmd := exec.Command(nodeBin, "--input-type=module", "-e", script)
	cmd.Env = append(os.Environ(), "AO_WORKER_PATH="+workerPath)
	out, runErr := cmd.CombinedOutput()
	if runErr != nil || !strings.Contains(string(out), "WORKER_ROUTES_OK") {
		t.Fatalf("web/worker.js routing contract failed: err=%v\nout:\n%s", runErr, string(out))
	}
}

func TestCommitConfigureDirectRefreshesManagedGitBashAfterPrepare(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/anthropic/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
		case "/anthropic/v1/messages/count_tokens":
			_, _ = w.Write([]byte(`{"input_tokens":8}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	claudeHome := t.TempDir()
	winOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}

	eng := testEngineBuilder(t, func(e *Engine) {
		e.AppHome = appHome
		e.SetAgentHome("claude", claudeHome)
		e.HTTPClient = srv.Client()
		e.DetectOpts = &detect.Options{
			AppHome:    appHome,
			HTTPClient: srv.Client(),
			OSOverride: &winOS,
		}
	})

	// 1. Prepare before PortableGit is installed: managed bash.exe does not exist yet.
	prepared, err := eng.prepareConfigureDirectInternal(context.Background(), DirectConfigureOptions{
		Agent:   "claude",
		BaseURL: srv.URL + "/anthropic",
		APIKey:  "sk-ant-prepare-then-install-1234567890",
	}, false)
	if err != nil {
		t.Fatalf("prepareConfigureDirectInternal failed: %v", err)
	}
	if prepared.prep.writeOpts.GitBashPath != "" {
		t.Fatalf("expected empty GitBashPath at prepare time, got %q", prepared.prep.writeOpts.GitBashPath)
	}

	// 2. Simulate PortableGit landing between Prepare and Commit (as in GUI handleOnboard).
	wantBash := install.GitBashPath(appHome)
	if err := os.MkdirAll(filepath.Dir(wantBash), 0o755); err != nil {
		t.Fatalf("mkdir git bin: %v", err)
	}
	if err := os.WriteFile(wantBash, []byte("exe"), 0o755); err != nil {
		t.Fatalf("write fake bash.exe: %v", err)
	}

	// 3. Commit must re-resolve managedGitBashForWrite and persist CLAUDE_CODE_GIT_BASH_PATH.
	if _, err := eng.commitConfiguration(prepared.adapter, prepared.prep); err != nil {
		t.Fatalf("commitConfiguration failed: %v", err)
	}
	curCfg, err := claude.NewClaudeWriter(claudeHome).ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent: %v", err)
	}
	if curCfg.GitBashPath != wantBash {
		t.Fatalf("expected settings.json env.CLAUDE_CODE_GIT_BASH_PATH = %q, got %q", wantBash, curCfg.GitBashPath)
	}
}
