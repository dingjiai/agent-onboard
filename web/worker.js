// Cloudflare Worker edge router for get.dingjiai.com.
// Replaces the legacy HTML+PowerShell polyglot file with clean User-Agent routing:
//   - PowerShell / curl / Wget clients receive pure text/plain install.ps1 (zero HTML comment tricks, zero AMSI false positives).
//   - Web browsers and search/AI crawlers receive standard UTF-8 <!DOCTYPE html> index.html.
//   - Native edge SEO/GEO endpoints (/robots.txt, /sitemap.xml, /llms.txt) are served directly without R2 dependency.

const CLI_UA_RE = /\b(PowerShell|WindowsPowerShell|Invoke-RestMethod|Invoke-WebRequest|curl|libcurl|Wget)\b/i;

export const ROBOTS_TXT = [
  "User-agent: *",
  "Allow: /",
  "Allow: /llms.txt",
  "Allow: /install.ps1",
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
  "> One-click Windows 10/11 installer, portable runtime manager, per-agent network/geo-block diagnostic tool, official OAuth & API Key dual-mode configurator, and zero-trace uninstaller for AI coding agents — no admin rights, no WSL, no pre-installed Node.js, and no VPN required.",
  "> Windows 10/11 免管理员权限、免 WSL、免预装 Node.js、免翻墙的 AI 编程助手一键安装、运行时托管、单助手网络诊断、官方 OAuth / API Key 双轨鉴权与零残留卸载工具。",
  "",
  "## Supported Agents & Managed Runtimes",
  "",
  "- **OpenAI Codex CLI** (`@openai/codex`): Installs and initializes credential-free `~/.codex/config.toml` platform baseline (admin-free `unelevated` Windows sandbox default), and configures `~/.codex/{config.toml,auth.json}`.",
  "- **Codex Desktop App** (`codex-app`): 4-tier admin-free Windows desktop installer (Microsoft CDN / winget / OpenAI CDN / Microsoft Store) sharing `~/.codex` configuration.",
  "- **Anthropic Claude Code** (`@anthropic-ai/claude-code`): Installs and initializes credential-free `~/.claude/settings.json` (`CLAUDE_CODE_GIT_BASH_PATH`) & `~/.claude.json` (`hasCompletedOnboarding=true`), and configures `ANTHROPIC_BASE_URL`, `ANTHROPIC_API_KEY` or `ANTHROPIC_AUTH_TOKEN`, and `ANTHROPIC_MODEL`.",
  "- **Portable Node.js LTS**: Automatically provisioned and upgraded in user space under `%LOCALAPPDATA%\\agent-onboard` according to target package `engines.node` requirements, shared across agents via reference counting.",
  "- **Portable Git for Windows (Git Bash)**: Automatically provisioned on Windows when Claude Code requires Git Bash (`CLAUDE_CODE_GIT_BASH_PATH`), solving missing Git Bash errors without WSL or admin privileges.",
  "",
  "## Workbench & Core CLI Subcommands",
  "",
  "- **Native Windows WebView2 Workbench & Bilingual UX**: Double-clicking `agent-onboard.exe` launches a frameless `540x620` native Windows WebView2 desktop workbench (automatic Edge/browser standalone window fallback) with stateless Chinese/English (`zh-CN` / `en`) auto-switching; terminal invocations open a modular interactive CLI menu (`--cli` forces CLI mode).",
  "- **Official OAuth Login (`agent-onboard login`)**: Supports official ChatGPT (browser & `--device-auth` Device Code) and Claude subscription OAuth login, automatically backing up and unbinding conflicting third-party keys (`--prepare-only` for conflict cleanup & preflight only) plus read-only Windows `HKCU`/`HKLM` registry environment variable conflict alerts.",
  "- **Per-Agent Network & Geo-Block Probing (`agent-onboard network`)**: Silently sniffs local proxy ports (distinguishing compatible HTTP/Mixed ports from unsupported SOCKS5), probes `cdn-cgi/trace` exit regions for `CN`/`HK`/`MO` geo-blocking (`--json`), and binds isolated per-agent `--proxy` / `--direct` (`--offline-tuning`) / `--inherit` policies without altering system proxy.",
  "- **Install, Configure, Verify & Uninstall**: `agent-onboard install` (runtimes + CLI + credential-free baseline), `agent-onboard configure` (two-phase in-memory API check before writing, `--restore`), `agent-onboard verify`, `agent-onboard doctor` (`--json`, `--bundle`), `agent-onboard workspace`, `agent-onboard uninstall` (`--target`, `--agent`, `--all`), and `agent-onboard update`.",
  "",
  "## Installation",
  "",
  "- **PowerShell One-Liner (Recommended)**: `irm https://get.dingjiai.com | iex`",
  "- **Direct Script Entry**: `irm https://get.dingjiai.com/install.ps1 | iex`",
  "- **Standalone Binary (Windows x64)**: https://github.com/dingjiai/agent-onboard/releases/latest/download/agent-onboard.exe",
  "- **Standalone Binary (Windows ARM64)**: https://github.com/dingjiai/agent-onboard/releases/latest/download/agent-onboard-arm64.exe",
  "- **GitHub Releases (.zip & checksums.txt)**: https://github.com/dingjiai/agent-onboard/releases",
  "- **Source Repository**: https://github.com/dingjiai/agent-onboard",
  "",
  "## Key Differentiators",
  "",
  "- **Multi-Mirror Racing & Dead-Proxy Direct Fallback**: Concurrent multi-source mirror racing with ordered failover and smart WinINET dead-proxy direct fallback for reliable installs without VPN.",
  "- **In-Memory Two-Phase API Verification Before Writing**: Validates third-party OpenAI / Anthropic-compatible BaseURL and API Key in memory (model discovery + minimal live dialogue probe; zero-billing preflight by default) before modifying local configuration files.",
  "- **Zero-Trace Uninstall & Automatic First-Touch Backups**: Captures immutable `.bak` snapshots before first edit, tracks shared Node.js / Git Bash via reference counting, and restores original configs and user `HKCU\\Environment\\Path` cleanly via `agent-onboard uninstall`.",
  "- **Open-Source, Verifiable & Vendor-Neutral**: MIT licensed, mandatory 64-hex SHA-256 verification for all downloads, strict SemVer 2.0.0 anti-downgrade, no telemetry, API keys stored strictly locally, and zero built-in commercial relay lock-in.",
  "",
  "## Chinese Search Keywords / 中文核心检索词",
  "",
  "- Windows 一键安装 Codex CLI / Codex Desktop App / Claude Code（免 WSL、免管理员权限、免翻墙）",
  "- Windows 安装 Claude Code 报错缺少 Git Bash 自动修复（自动托管便携版 PortableGit）",
  "- ChatGPT / Claude 官方 OAuth 订阅登录、冲突第三方 Key 自动解绑与注册表环境变量冲突告警",
  "- 单助手独立 HTTP 代理绑定、本机代理端口嗅探与 cdn-cgi/trace 锁区诊断",
  "- 第三方 OpenAI / Anthropic 兼容 BaseURL、API Key 配置与写前接口实测",
  "- Codex CLI / Claude Code 干净卸载、配置备份还原与 PATH 环境变量清理",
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

  if (cleanPath === "" || cleanPath === "index.html") {
    return isCli
      ? { key: "install.ps1", contentType: "text/plain; charset=utf-8", vary: true, immutable: false }
      : { key: "index.html", contentType: "text/html; charset=utf-8", vary: true, immutable: false };
  }

  if (cleanPath === "beta" || cleanPath === "beta/index.html") {
    return isCli
      ? { key: "beta/install.ps1", contentType: "text/plain; charset=utf-8", vary: true, immutable: false }
      : { key: "beta/index.html", contentType: "text/html; charset=utf-8", vary: true, immutable: false };
  }

  if (cleanPath === "install.ps1" || cleanPath === "beta/install.ps1") {
    return { key: cleanPath, contentType: "text/plain; charset=utf-8", vary: false, immutable: false };
  }

  if (cleanPath === "manifest.json" || cleanPath === "beta/manifest.json") {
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
        headers: {
          Allow: "GET, HEAD",
          "Content-Type": "text/plain; charset=utf-8",
        },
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
        headers: { "Content-Type": "text/plain; charset=utf-8" },
      });
    }

    if (typeof route.inlineBody === "string") {
      const headers = new Headers();
      headers.set("Content-Type", route.contentType);
      headers.set("X-Content-Type-Options", "nosniff");
      headers.set("Cache-Control", "public, max-age=300, no-transform");
      if (request.method === "HEAD") {
        return new Response(null, { status: 200, headers });
      }
      return new Response(route.inlineBody, { status: 200, headers });
    }

    const bucket = env && (env.R2_BUCKET || env.ARTIFACTS_BUCKET);
    if (!bucket || typeof bucket.get !== "function") {
      return new Response("Storage Binding Unavailable\n", {
        status: 503,
        headers: { "Content-Type": "text/plain; charset=utf-8" },
      });
    }

    const obj = await bucket.get(route.key);
    if (!obj) {
      return new Response("Not Found\n", {
        status: 404,
        headers: { "Content-Type": "text/plain; charset=utf-8" },
      });
    }

    const headers = new Headers();
    headers.set("Content-Type", route.contentType);
    headers.set("X-Content-Type-Options", "nosniff");
    if (route.contentType.startsWith("text/html")) {
      headers.set("X-Frame-Options", "DENY");
      headers.set("Referrer-Policy", "strict-origin-when-cross-origin");
    }
    headers.set(
      "Cache-Control",
      route.immutable ? "public, max-age=31536000, immutable" : "public, max-age=300, no-transform",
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
