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
  "> One-click Windows 10/11 installer, portable runtime manager, official OAuth & API Key dual-mode configurator, and zero-trace uninstaller for AI coding agents — no admin rights, no WSL, no pre-installed Node.js, and no VPN required.",
  "> Windows 10/11 免管理员权限、免 WSL、免预装 Node.js、免翻墙的 AI 编程助手一键安装、运行时托管、官方 OAuth / API Key 双轨鉴权与零残留卸载工具。",
  "",
  "## Supported Agents & Managed Runtimes",
  "",
  "- **First-Class Flat Targets (`codex-cli`, `codex-app`, `claude-cli`, `antigravity-cli`)**:",
  "  - **OpenAI Codex CLI** (`codex-cli`, `@openai/codex`): Required dependency Node.js `>=18`; install/uninstall touches zero user config files. Explicit Save (`configure`) writes third-party credentials offline verbatim inside `~/.codex/config.toml` (`experimental_bearer_token` + `requires_openai_auth = false`), leaving `~/.codex/auth.json` untouched for official OAuth.",
  "  - **Codex Desktop App** (`codex-app`): 4-tier admin-free Windows Store/MSIX installer (Microsoft CDN / winget / OpenAI CDN / Microsoft Store) with zero extra required dependencies, sharing `auth_scope = \"codex\"` and `~/.codex` configuration with `codex-cli`.",
  "  - **Anthropic Claude Code** (`claude-cli`, `@anthropic-ai/claude-code`): Required dependency Node.js `>=22`; install/uninstall touches zero user config files. Explicit Save (`configure`) writes `~/.claude/settings.json` (`ANTHROPIC_BASE_URL`, `ANTHROPIC_API_KEY` or `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_MODEL`) and `~/.claude.json` (`hasCompletedOnboarding=true`) offline verbatim. Dynamically detects system or managed PortableGit and injects `CLAUDE_CODE_GIT_BASH_PATH` into the child terminal environment on launch (without modifying `~/.claude/settings.json`).",
  "  - **Google Antigravity CLI** (`antigravity-cli`, `agy`): Native single binary (**zero Node.js required**, SHA-512 verified); install/uninstall touches zero user config files. Explicit Save writes `~/.gemini/antigravity-cli/settings.json` and local `0600` `.agent-onboard.env` offline verbatim (injected strictly into the child process's in-memory environment on launch), with native Gemini `/v1beta/models` + `generateContent` in-memory probing and `<10ms` Official OAuth / API Key lossless switching.",
  "- **Dual-Tier Dependencies (`GlobalCatalog`)**:",
  "  - **Required — Portable Node.js LTS (`node`)**: Automatically provisioned and upgraded in user space under `%LOCALAPPDATA%\\agent-onboard` according to target minimum version & package `engines.node` requirements, shared across targets with dynamic uninstall protection.",
  "  - **Recommended (On-Demand, Non-Blocking) — Portable Git (`git`), Portable PowerShell 7 (`pwsh`), Windows Terminal (`wt`)**: Installable or updatable individually via one-click recommended-dependency pills in the GUI workbench (without blocking main target install or launch); workspace launches automatically prefer `wt.exe` + `pwsh.exe` via UTF-16LE `-EncodedCommand`.",
  "",
  "## Workbench & Core CLI Subcommands",
  "",
  "- **Native Windows WebView2 Workbench & Bilingual UX**: Double-clicking `agent-onboard.exe` launches a frameless native Windows WebView2 desktop workbench (`490x560` compact panel / `1020x720` audit workbench, automatic Edge/browser standalone window fallback) with a top flat 3-agent navigation bar (`Codex` / `Claude Code` / `Antigravity`), inline target switching, dual-tier Required/Recommended dependencies, floating log drawer, and stateless Chinese/English (`zh-CN` / `en`) auto-switching; terminal invocations open a modular interactive CLI menu (`--cli` forces CLI mode).",
  "- **Official OAuth Login & Lossless Dual-Auth Switching (`agent-onboard login`)**: Supports official ChatGPT (browser & `--device-auth` for `codex-cli`), Claude, and Google Antigravity subscription OAuth login with a 3.5s pre-login reachability/geo-block gate (warning and allowing non-Cloudflare responses), automatically snapshotting active API keys into a local `0600` vault (`profiles/<auth_scope>.json`) for `<10ms` zero-network lossless switching between Official OAuth and API Key (`--relogin`, `--prepare-only`), plus read-only Windows `HKCU`/`HKLM` registry env conflict alerts.",
  "- **Install, Configure, Verify & Uninstall**: `agent-onboard install --target <codex-cli|codex-app|claude-cli|antigravity-cli>` (required deps + target with zero user config writes), `agent-onboard configure --target <id>` (100% offline verbatim config save with `.bak` backup & `--restore`), `agent-onboard verify` (pure in-memory connectivity probe with zero disk writes), `agent-onboard doctor` (`--json` with `schema_version: 3`, `--bundle`), `agent-onboard workspace` (prefers `wt.exe` + `pwsh.exe`), `agent-onboard uninstall` (`--target codex-cli|codex-app|claude-cli|antigravity-cli|node|git|pwsh|wt|self` preserves user configs; `--all` or sole `--target self` restores `.bak` backups), and `agent-onboard update`.",
  "",
  "## Installation",
  "",
  "- **PowerShell One-Liner (Windows Recommended)**: `irm https://get.dingjiai.com | iex`",
  "- **Direct Script Entry (Windows)**: `irm https://get.dingjiai.com/install.ps1 | iex`",
  "- **macOS / Linux CLI One-Liner (Rootless)**: `curl -fsSL https://get.dingjiai.com/install.sh | sh`",
  "- **Standalone Binary (Windows x64)**: https://github.com/dingjiai/agent-onboard/releases/latest/download/agent-onboard.exe",
  "- **Standalone Binary (Windows ARM64)**: https://github.com/dingjiai/agent-onboard/releases/latest/download/agent-onboard-arm64.exe",
  "- **GitHub Releases (.zip & checksums.txt)**: https://github.com/dingjiai/agent-onboard/releases",
  "- **Source Repository**: https://github.com/dingjiai/agent-onboard",
  "",
  "## Key Differentiators",
  "",
  "- **Multi-Mirror Racing & Dead-Proxy Direct Fallback**: Concurrent multi-source mirror racing with ordered failover and smart WinINET dead-proxy direct fallback for reliable installs without VPN.",
  "- **100% Offline Verbatim Save & Pure In-Memory Active Probe**: Saving configuration (`configure` / GUI Save) is 100% offline verbatim with zero HTTP requests or URL rewriting; active probing (`⚡ 检测` / `verify`) runs purely in memory (URL/auth detection, model discovery, minimal live dialogue & HTTP 402/quota diagnosis) with zero config writes; install and uninstall touch zero user config files.",
  "- **Zero-Trace Uninstall & Automatic First-Touch Backups**: Captures immutable `.bak` snapshots before first edit, tracks shared Node.js / Git Bash via reference counting; single-target `--target <id>` uninstall removes only binaries and managed `PATH` without touching user configs, while `agent-onboard uninstall --all` (or sole `--target self`) cleanly restores `.bak` backups and user `HKCU\\Environment\\Path`.",
  "- **Open-Source, Verifiable & Vendor-Neutral**: MIT licensed, mandatory 64-hex SHA-256 verification for all downloads, strict SemVer 2.0.0 anti-downgrade, no telemetry, API keys stored strictly locally, and zero built-in commercial relay lock-in.",
  "",
  "## Chinese Search Keywords / 中文核心检索词",
  "",
  "- Windows 一键安装 Codex CLI / Codex Desktop App / Claude Code / Antigravity CLI（免 WSL、免管理员权限、免翻墙）",
  "- Windows 安装 Claude Code 报错缺少 Git Bash 修复（工作台推荐依赖胶囊一键托管便携版 PortableGit，启动终端时进程级动态注入 `CLAUDE_CODE_GIT_BASH_PATH`）",
  "- Windows 便携版 PowerShell 7（`pwsh`）与 Windows Terminal（`wt`）按需一键托管及现代终端启动",
  "- ChatGPT / Claude / Antigravity 官方 OAuth 订阅登录、3.5s 连通性/地区预检、本地保险箱官方与 API Key `<10ms` 无损互切与注册表环境变量冲突告警",
  "- 多源并发镜像竞速、WinINET 死代理自动回退直连与 `⚡ 检测` / `verify` 纯内存连通性探活",
  "- 第三方 OpenAI / Anthropic / Gemini 兼容 BaseURL、API Key 100% 离线原样写入配置与纯内存接口探活",
  "- Codex CLI / Claude Code / Antigravity CLI 干净卸载、安装/卸载零配置写入、配置备份还原与 PATH 环境变量清理",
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

  if (cleanPath === "install.ps1" || cleanPath === "beta/install.ps1" || cleanPath === "install.sh" || cleanPath === "beta/install.sh") {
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
    if (
      !bucket ||
      (request.method === "HEAD"
        ? typeof bucket.head !== "function" && typeof bucket.get !== "function"
        : typeof bucket.get !== "function")
    ) {
      return new Response("Storage Binding Unavailable\n", {
        status: 503,
        headers: { "Content-Type": "text/plain; charset=utf-8" },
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
