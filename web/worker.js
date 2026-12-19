// Cloudflare Worker edge router for get.dingjiai.com.
// Replaces the legacy HTML+PowerShell polyglot file with clean User-Agent routing:
//   - PowerShell / curl / Wget clients receive pure text/plain install.ps1 (zero HTML comment tricks, zero AMSI false positives).
//   - Web browsers and search/AI crawlers receive standard UTF-8 <!DOCTYPE html> index.html.
//   - Native edge SEO/GEO endpoints (/robots.txt, /sitemap.xml, /llms.txt) are served directly without R2 dependency.

const CLI_UA_RE = /\b(PowerShell|WindowsPowerShell|Invoke-RestMethod|Invoke-WebRequest|curl|libcurl|Wget)\b/i;
const HSTS_HEADER = "max-age=31536000; includeSubDomains";
// Recompute SHA-256 of the LF-normalized inline <script> body in web/index.template.html when updated.
const HTML_CSP =
  "default-src 'none'; script-src 'sha256-tpDFRfaccqr0HoBhHcgtg63AtEJfN/mU2FEY7tFiik8='; style-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; object-src 'none'; connect-src 'none'";

function baseSecurityHeaders(extra = {}) {
  return {
    "Strict-Transport-Security": HSTS_HEADER,
    "X-Content-Type-Options": "nosniff",
    ...extra,
  };
}

export const ROBOTS_TXT = [
  "User-agent: *",
  "Allow: /",
  "Allow: /llms.txt",
  "Allow: /install.ps1",
  "Allow: /install.sh",
  "Disallow: /beta",
  "",
  "Sitemap: https://get.dingjiai.com/sitemap.xml",
  "",
].join("\n");

export const SITEMAP_XML = [
  '<?xml version="1.0" encoding="UTF-8"?>',
  '<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">',
  "  <url>",
  "    <loc>https://get.dingjiai.com/</loc>",
  "    <changefreq>weekly</changefreq>",
  "    <priority>1.0</priority>",
  "  </url>",
  "  <url>",
  "    <loc>https://get.dingjiai.com/llms.txt</loc>",
  "    <changefreq>weekly</changefreq>",
  "    <priority>0.8</priority>",
  "  </url>",
  "</urlset>",
  "",
].join("\n");

export const LLMS_TXT = [
  "# agent-onboard",
  "",
  "> Open-source, single-binary, zero-daemon onboarding workbench that installs, configures, deep-audits, updates, and cleanly uninstalls AI coding agents (OpenAI Codex CLI & Desktop App, Anthropic Claude Code, Google Antigravity CLI) — no WSL, no admin rights, no pre-installed Node.js, built-in runtime mirror racing, and zero built-in commercial vendors.",
  "> 开源、单文件、零常驻、用完即走的 AI 编程助手部署与环境治理工作台：免 WSL、免管理员、免预装 Node.js、运行时多源镜像竞速、零内置商业中转，一站式解决 Codex（CLI / Win & macOS 桌面端）、Claude Code 与 Antigravity CLI 的安装、配置、7 项纯内存协议体检、升级与逐项安全卸载。",
  "",
  "## Positioning & How It Differs from CC Switch",
  "",
  "- **Complementary to CC Switch (`farion1231/cc-switch`)**: CC Switch is a daily multi-provider control center (hot-switching dozens of relays, local cross-protocol routing, MCP/Skills/Prompts management) that assumes your clients are already installed. `agent-onboard` solves the **zero-to-one environment & verification layer**: installing runtimes and clients without admin/WSL, beating broken networks and dead proxies, applying non-destructive out-of-box presets, running read-only 7-check relay protocol audits, and exiting cleanly without a background daemon or local proxy. Users can install everything cleanly with `agent-onboard`, pair it with any daily workflow, or even remove `agent-onboard` itself (`uninstall --target self`) while keeping all assistants intact.",
  "",
  "## Supported Agents & Managed Runtimes",
  "",
  "- **First-Class Targets (`codex-cli`, `codex-app`, `claude-cli`, `antigravity-cli`)**:",
  "  - **OpenAI Codex CLI** (`codex-cli`, `@openai/codex`): Node.js `>=18` (reuses compatible system Node or auto-manages portable LTS); install/uninstall touches zero user config files. Explicit Save (`configure`) isolates third-party credentials in `~/.codex/config.toml` without touching `~/.codex/auth.json`, and offers Set-if-Absent presets (Windows `unelevated` sandbox, `workspace-write`, `CLAUDE.md`/`GEMINI.md` fallback).",
  "  - **Codex Desktop App** (`codex-app`): Windows 10/11 4-tier admin-free Store/MSIX installer AND Apple Silicon macOS (`darwin/arm64`, macOS 13+) rootless Sparkle installer (`~/Applications/Codex.app` with mandatory Apple `codesign --verify --deep --strict`, `TeamIdentifier`, and `com.openai.codex` pinning, strictly isolated from `ChatGPT.app`). Shares `~/.codex` with `codex-cli`.",
  "  - **Anthropic Claude Code** (`claude-cli`, `@anthropic-ai/claude-code`): Node.js `>=22`; install/uninstall touches zero user config files. Explicit Save writes `~/.claude/settings.json` (`x-api-key` or `Bearer` dual-auth, Opus/Sonnet/Haiku model slots) and `~/.claude.json` (`hasCompletedOnboarding=true`, workspace trust) offline verbatim. On Windows launch, dynamically injects `CLAUDE_CODE_GIT_BASH_PATH` in memory only (never written to `settings.json`).",
  "  - **Google Antigravity CLI** (`antigravity-cli`, `agy`): Native single binary (**zero Node.js required**, SHA-512 verified); writes native `~/.gemini/config/config.json` (mode `0600` on macOS/Linux) gateway config offline verbatim (shared with Desktop/IDE, zero env/shell RC pollution), with Gemini dual-auth probing and `<10ms` Official OAuth / API Key switching.",
  "- **Managed Runtimes & Windows Recommended Tools**:",
  "  - **Required**: Portable Node.js LTS (`node`) under user space; compatible existing Node is reused without duplicating.",
  "  - **Recommended (Windows on-demand, non-blocking)**: Portable Git (`git`), portable PowerShell 7 (`pwsh`), and Windows Terminal (`wt`).",
  "",
  "## Core Capabilities & CLI Subcommands",
  "",
  "- **Windows Native WebView2 Workbench & Cross-Platform Rootless CLI**: Double-click `agent-onboard.exe` on Windows for a native WebView2 workbench (automatic Edge `--app` fallback); run in Windows terminals, macOS, or Linux for the bilingual interactive CLI (`--cli` forces CLI mode).",
  "- **Official OAuth & `<10ms` Lossless Dual-Auth Switching (`agent-onboard login`)**: Official ChatGPT (browser & `--device-auth`), Claude, and Google Antigravity sign-in with a 3.5s pre-login reachability/geo-block check, automatic local API key vault snapshots (`profiles/<auth_scope>.json`, mode `0600` on macOS/Linux) for `<10ms` OAuth/API-Key switching, and read-only Windows registry/env conflict alerts.",
  "- **100% Offline Verbatim Save vs Pure In-Memory Probing & 7-Check Protocol Audit**:",
  "  - `agent-onboard configure` / GUI Save: 100% offline verbatim atomic write with `.corrupt` rescue and zero HTTP requests.",
  "  - `agent-onboard verify` / GUI `⚡ Test`: Pure in-memory URL/auth auto-detection (`x-api-key`/`x-goog-api-key`/`Bearer`), model discovery, minimal live reply, and HTTP 402/quota diagnosis.",
  "  - GUI **Inspect More Details** (7-check read-only protocol audit): (1) Cold DNS/TCP/TLS handshake, (2) 5x micro-concurrency throttling/queueing check, (3) Input token integrity / hidden prefix detection, (4) System prompt + native Tool Call verification, (5) Native multimodal Vision PNG check, (6) Genuine SSE streaming & max stall detection (catches fake streaming), (7) True TTFT, tok/s & zero-script animated Pelican SVG sandbox + redacted Copy for AI report.",
  "- **Core Subcommands**: `install --target <id>`, `configure --target <id>`, `login --target <id>`, `verify --target <id>`, `doctor [--json]`, `uninstall --target <codex-cli|codex-app|claude-cli|antigravity-cli|node|git|pwsh|wt|self>`, `update`.",
  "",
  "## Installation",
  "",
  "- **Windows PowerShell One-Liner (Recommended)**: `irm https://get.dingjiai.com | iex`",
  "- **Windows Direct Script Entry**: `irm https://get.dingjiai.com/install.ps1 | iex`",
  "- **macOS / Linux One-Liner (Rootless)**: `curl --proto =https --proto-redir =https -fsSL https://get.dingjiai.com/install.sh | sh`",
  "- **Standalone Binaries (Windows x64 / ARM64)**: https://github.com/dingjiai/agent-onboard/releases/latest/download/agent-onboard.exe | https://github.com/dingjiai/agent-onboard/releases/latest/download/agent-onboard-arm64.exe",
  "- **GitHub Releases & Checksums**: https://github.com/dingjiai/agent-onboard/releases",
  "- **Source Repository**: https://github.com/dingjiai/agent-onboard",
  "",
  "## Key Differentiators & Trust Guarantees",
  "",
  "- **Multi-Mirror Racing & Dead WinINET Proxy Fallback**: Concurrent mirror racing across global & China-accessible mirrors for runtimes (`node`, `git`, `pwsh`, `npm`) with automatic direct fallback when a dead Windows system proxy is detected. Antigravity CLI downloads, Official OAuth sign-in, and geo-blocked APIs still require a compliant network.",
  "- **Zero Daemon, Zero Local Proxy, Zero Built-in Vendors, Zero Telemetry**: Does not extract or forward OAuth tokens or intercept assistant-to-official traffic (no added third-party proxy ban risk, though no installer can guarantee zero ban risk). API keys never leave your machine; downloads enforce SHA-256 / SHA-512 / Apple Developer ID `codesign` verification with strict SemVer 2.0.0 anti-downgrade. Community releases are currently unsigned on Windows; verify `checksums.txt` and public GitHub Actions build runs. Bootstrap scripts are inspectable at `https://get.dingjiai.com/install.ps1` and `/install.sh` (or `scripts/` in GitHub).",
  "- **Exact-Copy Single-Item Uninstall & Self-Removal**: Removes only the confirmed program copy and its exclusive `PATH` entry. `agent-onboard uninstall --target self` removes only `agent-onboard` while keeping all assistants, runtimes, configs, and keys intact.",
  "",
  "## Chinese Search Keywords / 中文核心检索词",
  "",
  "- Windows / macOS 免 WSL、免管理员、免预装 Node.js、运行时多源镜像竞速安装 Codex CLI / Codex Desktop App / Claude Code / Antigravity CLI",
  "- agent-onboard 与 CC Switch 区别（零常驻、零代理、零内置商业中转、从 0 到 1 环境治理与 7 项中转站协议验真）",
  "- Windows 安装 Claude Code 报错缺少 Git Bash 修复（便携版 PortableGit 免权托管 + 启动内存动态注入 `CLAUDE_CODE_GIT_BASH_PATH`）",
  "- 第三方 API 中转站防坑体检：假流式检测、虚报输入 Token 检测、System 与原生 Tool Call 验证、多模态看图、5 路并发测压、动态骑行鹈鹕 SVG 沙箱",
  "- 官方 OAuth 订阅登录与第三方 API Key `<10ms` 无损互切、Codex `config.toml` 与 `auth.json` 物理隔离、注册表环境变量冲突预警",
  "- 多源并发镜像竞速、WinINET 坏死代理秒切直连、逐项卸载与只卸本体保留助手（`uninstall --target self`）",
  "",
].join("\n");

export function resolveRoute(pathname, userAgent = "", accept = "") {
  const cleanPath = String(pathname || "/").replace(/^\/+/, "").replace(/\/+$/, "");
  const isBrowserHtml = /\btext\/html\b/i.test(accept) && !/\b(PowerShell|WindowsPowerShell)\b/i.test(userAgent);
  const isCli = CLI_UA_RE.test(userAgent) && !isBrowserHtml;

  if (cleanPath === "robots.txt") {
    return {
      key: "robots.txt",
      contentType: "text/plain; charset=utf-8",
      vary: false,
      immutable: false,
      inlineBody: ROBOTS_TXT,
    };
  }

  if (cleanPath === "sitemap.xml") {
    return {
      key: "sitemap.xml",
      contentType: "application/xml; charset=utf-8",
      vary: false,
      immutable: false,
      inlineBody: SITEMAP_XML,
    };
  }

  if (cleanPath === "llms.txt") {
    return {
      key: "llms.txt",
      contentType: "text/plain; charset=utf-8",
      vary: false,
      immutable: false,
      inlineBody: LLMS_TXT,
    };
  }

  // Cloudflare's zone rule may rewrite "/" -> "/index.html" before the Worker runs,
  // so both paths must share UA routing (with vary: true -> private, no-store).
  if (cleanPath === "" || cleanPath === "index.html") {
    return isCli
      ? { key: "install.ps1", contentType: "text/plain; charset=utf-8", vary: true, immutable: false }
      : { key: "index.html", contentType: "text/html; charset=utf-8", vary: true, immutable: false };
  }

  if (cleanPath === "install.ps1" || cleanPath === "install.sh") {
    return { key: cleanPath, contentType: "text/plain; charset=utf-8", vary: false, immutable: false };
  }

  if (cleanPath === "manifest.json") {
    return { key: cleanPath, contentType: "application/json; charset=utf-8", vary: false, immutable: false };
  }

  if (cleanPath.startsWith("releases/")) {
    if (!/^releases\/[A-Za-z0-9._+-]+\/[A-Za-z0-9._-]+$/.test(cleanPath)) {
      return null;
    }
    const parts = cleanPath.split("/");
    if (parts.length !== 3 || parts[1] === "." || parts[1] === ".." || parts[2] === "." || parts[2] === "..") {
      return null;
    }
    let contentType = "application/octet-stream";
    if (cleanPath.endsWith(".zip")) {
      contentType = "application/zip";
    } else if (cleanPath.endsWith(".txt")) {
      contentType = "text/plain; charset=utf-8";
    } else if (cleanPath.endsWith(".json")) {
      contentType = "application/json; charset=utf-8";
    }
    const immutable = !cleanPath.endsWith("/manifest.json");
    return { key: cleanPath, contentType, vary: false, immutable };
  }

  return null;
}

export default {
  async fetch(request, env) {
    if (request.method !== "GET" && request.method !== "HEAD") {
      return new Response("Method Not Allowed\n", {
        status: 405,
        headers: baseSecurityHeaders({
          Allow: "GET, HEAD",
          "Content-Type": "text/plain; charset=utf-8",
        }),
      });
    }

    const url = new URL(request.url);
    const route = resolveRoute(
      url.pathname,
      request.headers.get("User-Agent") || "",
      request.headers.get("Accept") || "",
    );

    if (!route) {
      return new Response("Not Found\n", {
        status: 404,
        headers: baseSecurityHeaders({ "Content-Type": "text/plain; charset=utf-8" }),
      });
    }

    if (typeof route.inlineBody === "string") {
      const headers = new Headers(baseSecurityHeaders({ "Content-Type": route.contentType }));
      headers.set("Cache-Control", "public, max-age=300, no-transform");
      if (request.method === "HEAD") {
        return new Response(null, { status: 200, headers });
      }
      return new Response(route.inlineBody, { status: 200, headers });
    }

    const bucket = env && (env.R2_BUCKET || env.ARTIFACTS_BUCKET);
    if (
      !bucket ||
      (request.method === "HEAD"
        ? typeof bucket.head !== "function" && typeof bucket.get !== "function"
        : typeof bucket.get !== "function")
    ) {
      return new Response("Storage Binding Unavailable\n", {
        status: 503,
        headers: baseSecurityHeaders({ "Content-Type": "text/plain; charset=utf-8" }),
      });
    }

    let obj;
    if (request.method === "HEAD" && typeof bucket.head === "function") {
      obj = await bucket.head(route.key);
    } else {
      obj = await bucket.get(route.key);
      if (request.method === "HEAD" && obj && obj.body && typeof obj.body.cancel === "function") {
        await obj.body.cancel();
      }
    }
    if (!obj) {
      return new Response("Not Found\n", {
        status: 404,
        headers: baseSecurityHeaders({ "Content-Type": "text/plain; charset=utf-8" }),
      });
    }

    const headers = new Headers(baseSecurityHeaders({ "Content-Type": route.contentType }));
    if (route.contentType.startsWith("text/html")) {
      headers.set("X-Frame-Options", "DENY");
      headers.set("Referrer-Policy", "strict-origin-when-cross-origin");
      headers.set("Content-Security-Policy", HTML_CSP);
    }
    headers.set(
      "Cache-Control",
      route.vary
        ? "private, no-store, no-transform"
        : route.immutable
          ? "public, max-age=31536000, immutable"
          : "public, max-age=300, no-transform",
    );
    if (route.vary) {
      headers.set("Vary", "User-Agent, Accept");
    }
    if (obj.httpEtag) {
      headers.set("ETag", obj.httpEtag);
    }

    if (request.method === "HEAD") {
      return new Response(null, { status: 200, headers });
    }
    return new Response(obj.body, { status: 200, headers });
  },
};
