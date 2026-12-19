<div align="center">

<img src=".github/assets/logo-badge-dark.svg" alt="agent-onboard" width="84" height="84">

# agent-onboard

**Install, configure, and verify AI coding agents from zero to ready — then get out of your way.**

[简体中文](README.md) | English (Current)

No WSL · No Admin Rights · No Pre-installed Node.js · One-Liner Launch · Mirror Racing · Zero Background Daemon · Zero Built-in Vendors

[Website](https://get.dingjiai.com) · [Pain Points Solved](#what-pain-points-it-actually-solves) · [vs CC Switch](#how-it-differs-from-cc-switch--manual-setup) · [Quick Start](#quick-start) · [Commands](#commands) · [FAQ](#faq) · [Acknowledgements](#acknowledgements) · [Build from Source](#build-from-source)

[![Release](https://img.shields.io/github/v/release/dingjiai/agent-onboard?label=Release&style=flat-square&color=0078D4)](https://github.com/dingjiai/agent-onboard/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/dingjiai/agent-onboard/ci.yml?branch=main&label=CI&style=flat-square)](https://github.com/dingjiai/agent-onboard/actions/workflows/ci.yml)
[![Platform](https://img.shields.io/badge/Platform-Windows%2010%2F11%20%C2%B7%20macOS%20%C2%B7%20Linux%20%7C%20amd64%20%C2%B7%20arm64-2b3137?style=flat-square)](#supported-assistants--platforms)
[![Go](https://img.shields.io/github/go-mod/go-version/dingjiai/agent-onboard?label=Go&style=flat-square&color=00ADD8)](go.mod)
[![License](https://img.shields.io/github/license/dingjiai/agent-onboard?label=License&style=flat-square&color=blue)](LICENSE)

</div>

---

`agent-onboard` is an open-source, single-binary, **open-on-demand** workbench for getting AI coding assistants installed, configured, verified, updated, and cleanly uninstalled.

It takes **OpenAI Codex (CLI & Desktop App)**, **Anthropic Claude Code**, and **Google Antigravity CLI** from a blank machine to a working first reply — even if you have never opened a terminal: **no WSL, no admin rights, no pre-installed Node.js, and built-in mirror racing for runtimes**.

> **Small utility footprint, industrial reliability, consumer-grade simplicity.**
> **Double-click on Windows for the GUI workbench, or run a single command on Windows / macOS / Linux (`x64` / `arm64`) for the interactive CLI menu** — no manual download or unzipping (the bootstrapper verifies SHA-256 before running). Zero background daemons, zero local proxy hijacking, zero bundled commercial relays or affiliate links, and zero telemetry. If you set up your assistant and don't open `agent-onboard` again for months — or uninstall `agent-onboard` itself while keeping your assistants — it has done its job.

<table align="center">
  <tr>
    <td align="center" width="44%">
      <img src=".github/assets/gui-codex.png" alt="agent-onboard Windows GUI workbench preview" width="320"><br>
      <sub><b>Windows GUI Workbench</b> (App &amp; CLI toggle · Official &amp; API Key)</sub>
    </td>
    <td align="center" width="56%">
      <img src=".github/assets/cli-menu.png" alt="agent-onboard cross-platform terminal menu preview" width="440"><br>
      <sub><b>Cross-Platform CLI Menu</b> (Windows / macOS / Linux · one-liner launch)</sub>
    </td>
  </tr>
</table>
<p align="center"><sub>Previews rendered with synthetic redacted demo data (no real paths, domains, or keys).</sub></p>

---

## What Pain Points It Actually Solves

### 1. Broken Installs & Messy Environments (Node Conflicts, Dead PATH, Missing Git Bash, UAC / WSL Friction)
- **No WSL, no admin rights, no pre-installed Node.js**: Managed runtimes and CLIs live strictly in user space (`%LOCALAPPDATA%\agent-onboard` on Windows, `~/Library/Application Support/agent-onboard` on macOS, `~/.config/agent-onboard` on Linux) and touch user-level `PATH` only.
- **Reuses what works; never silently hijacks existing installs**: Compatible system Node.js (`>=18` for Codex, `>=22` for Claude Code) is reused automatically without installing a second copy. Existing external CLIs are never quietly taken over — only an explicit user-confirmed **Install & Switch** keeps the original alongside a managed copy.
- **Fixes real Windows & macOS setup headaches**:
  - **Claude Code missing Git Bash on Windows**: Detects existing system Git Bash automatically; if missing, one click on `+ Git` installs SHA-256 verified PortableGit without admin rights. When launching Claude Code from the GUI, `CLAUDE_CODE_GIT_BASH_PATH` is injected **only into the child process's in-memory environment** — never hardcoded into `~/.claude/settings.json`.
  - **Codex Desktop App without Store failures**: 4-tier admin-free installer on Windows (Microsoft CDN / winget / OpenAI CDN / Store) that bypasses broken Microsoft Store or LTSC restrictions; **Apple Silicon macOS (`arm64`)** installs rootless to `~/Applications/Codex.app` from OpenAI's official Sparkle feed with mandatory Apple Developer ID `codesign --verify --deep --strict`, `TeamIdentifier`, and `com.openai.codex` pinning (strictly isolated from `ChatGPT.app`).
  - **Antigravity CLI (`agy`)**: Native single binary (SHA-512 verified) with **zero Node.js dependency**.
  - **Optional modern Windows terminal stack**: Install portable PowerShell 7 (`pwsh`) and Windows Terminal (`wt`) on demand; GUI launches automatically prefer modern terminals.

### 2. Slow Runtime Downloads, Flaky Networks, and Dead System Proxies
- **Concurrent multi-mirror racing & failover**: Built-in global & China-accessible mirror pools for Node.js, npm, PortableGit, and PowerShell 7 automatically pick the fastest reachable mirror and fall back cleanly — zero manual registry tweaking, usually no VPN needed for runtime installs. (Antigravity CLI, Official OAuth sign-in, and geo-blocked APIs still require a compliant network.)
- **Instant recovery from dead Windows system proxies**: Leftover broken proxy ports after closing a VPN app silently stall CLI commands; `agent-onboard` detects dead Windows system proxies and falls back to direct connections automatically.
- **Resumable downloads + clean cache hygiene**: Supports HTTP resume with per-platform integrity checks (SHA-256 / SHA-512 / Apple Developer ID `codesign`), and cleans up temporary archives and `npm-cache` automatically after installs.

### 3. Fragile Hand-Edited JSON / TOML, Auth Collisions, and First-Run Popups
- **`<10ms` lossless switching between Official OAuth and API Key**: Codex third-party credentials are isolated inside `~/.codex/config.toml` — **never touching `~/.codex/auth.json`**. Switching snapshots your active API key into a local private vault (current user's app directory, mode `0600` on macOS/Linux) so you can flip between Official OAuth and third-party keys in milliseconds without re-entering credentials or re-logging in.
- **Pre-login reachability gate & env conflict alerts**: Runs a 3.5-second pre-login reachability/geo-block check before Official OAuth, and passively detects conflicting Windows registry / environment variables (such as leftover `ANTHROPIC_API_KEY` or `OPENAI_API_KEY` overriding config files) with copyable cleanup commands.
- **Curated out-of-box presets (never overwriting your settings)**: Applies high-signal "set-if-absent" defaults — Windows non-admin sandbox (`unelevated`), `workspace-write`, and `CLAUDE.md`/`GEMINI.md` fallback rules for Codex; skipping the first-run onboarding wizard, trusting your workspace, optional reply language, reasoning effort, and Opus/Sonnet/Haiku model slot mapping for Claude Code. Malformed existing configs are rescued to `<file>.corrupt` before rebuilding valid files.

### 4. Unreliable Third-Party API Relays — Verify in Memory Without Breaking Your Config
- **Strict separation between Save and Test**:
  - **Save (`configure` / GUI Save) = 100% offline verbatim write**: Zero HTTP requests, zero URL rewriting, atomic multi-file commit with automatic rollback on error.
  - **Active Probe (`⚡ Test` / `verify`) = 100% in-memory read-only**: Never touches disk. Automatically probes `/v1` normalization and `x-api-key` / `x-goog-api-key` / `Bearer` dual-auth headers, discovers models, runs a minimal live reply, and diagnoses HTTP 402 / quota / model-mismatch failures.
- **7-Check Link & Protocol Audit + Animated Pelican SVG Sandbox (Windows GUI "Inspect More Details")**: Catches shady or misconfigured relays that pass a basic "hello" check but break real agent coding — read-only, zero disk writes:
  1. **Network Handshake**: Cold DNS / TCP / TLS latency and jitter
  2. **5x Concurrency**: Parallel micro-probes to expose hidden rate limits or serial queuing
  3. **Input Token Integrity**: Detects silent system-prompt injection or inflated input billing on minimal prompts
  4. **System + Native Tool Call**: Verifies system prompt forwarding and genuine tool-calling support
  5. **Native Vision (PNG)**: Sends an inline PNG challenge to verify multimodal input
  6. **Genuine SSE Streaming**: Counts chunks and max stall intervals to expose fake buffered streaming
  7. **True TTFT, Speed & Output Billing**: Measures real time-to-first-token and throughput, asks the model to draw an **animated Pelican-on-a-Bicycle SVG** in a zero-script isolated canvas so you can spot weak-model swaps or fake streaming at a glance, and provides **one-click redacted "Copy for AI"** diagnostics

<p align="center">
  <img src=".github/assets/gui-audit.png" alt="agent-onboard 7-check protocol audit and Pelican SVG sandbox preview" width="760"><br>
  <sub>7-check protocol audit UI preview (left Pelican SVG is an illustrative demo; live runs render model output)</sub>
</p>

### 5. Easy to Leave: Zero Daemon, Per-Program Uninstall, and Self-Removal
- **No lingering processes**: No system-tray agent, no local proxy port interception — your assistants connect directly to your chosen endpoint.
- **Uninstall exactly one item at a time**: Every uninstall confirms the exact binary copy, version, location, and impact before removing only that program and its exclusive `PATH` entries. Removing the last assistant never deletes your Node.js, Git, configs, or API keys.
- **Uninstall `agent-onboard` and keep everything else**: Run `agent-onboard uninstall --target self` (or select **agent-onboard** in the uninstall dialog) to remove only the tool itself while keeping all installed assistants, runtimes, configs, and credentials intact.

---

## How It Differs from CC Switch & Manual Setup

Community tools like **`CC Switch`** are excellent **daily multi-provider control planes**, whereas `agent-onboard` solves a **different layer of the lifecycle** — the two are completely complementary:

| Dimension | Manual Setup | CC Switch & Daily Provider Routers | **agent-onboard** |
| --- | --- | --- | --- |
| **Primary Role** | Follow guides, install runtimes, hand-edit configs | **Daily control center after setup**: hot-switch many providers, local cross-protocol routing, unified MCP / Skills / Prompts & usage tracking | **Zero-to-one setup, environment hygiene, protocol verification, updates & clean uninstall**; open on demand |
| **Installing Assistants & Runtimes** | Manual WSL / Node / Git Bash / PATH setup; error-prone | Assumes clients and runtimes are already installed | **Core strength**: admin-free, WSL-free portable Node / Git / `pwsh` / `wt` & assistant installs (including Win & macOS Codex App) |
| **Mirrors & Dead-Proxy Resilience** | Frequent npm / GitHub timeouts; dead proxies stall tools | Focused on API routing & latency checks | **Runtime multi-mirror racing + dead Windows proxy direct fallback + HTTP resume + pre-login geo-block check** |
| **Runtime Footprint** | No daemon, but messy global leftovers | Tray desktop app + local proxy layer + SQLite database | **Single binary, zero background daemon, zero local proxy interception**; assistants connect directly |
| **Vendor Neutrality** | Depends on the guide | Ships 40+ provider presets & quick-import links for easy switching | **Zero built-in vendors, zero affiliate links, zero telemetry**; bring your own BaseURL & key; Official OAuth & API Key shown equally |
| **Relay / Protocol Verification** | Trial and error while coding | Connectivity & speed tests | **Quick probe + 7-check protocol audit** (concurrency, input billing, System/Tool Call, Vision, real SSE, TTFT + animated Pelican SVG sandbox) |
| **Uninstall & Exit Cost** | Hard to clean global npm & system PATH safely | Removes the manager & its database | **Exact-copy single-item uninstall**; supports removing `agent-onboard` itself while keeping all assistants, runtimes & configs |

> **Which should you use?**
> - Need to **get a clean environment installed without fighting Node, Git Bash, PATH, Microsoft Store, or broken networks**, or want a **zero-daemon, vendor-neutral tool to configure & deep-audit an API relay** → use **`agent-onboard`**.
> - Already have every client installed and want **daily hot-switching across dozens of providers, local cross-protocol translation, and centralized MCP / Skills / Prompts management** → pair it with **`CC Switch`**. You can install everything cleanly with `agent-onboard` and use any workflow afterward.

---

## Supported Assistants & Platforms

| Target (`target_id`) | Client | Required Runtime | Supported Platforms | Config & Auth Notes |
| --- | --- | --- | --- | --- |
| `codex-cli` | OpenAI Codex CLI (`@openai/codex`) | Node.js `>=18` | Windows / macOS / Linux | Isolates third-party keys in `~/.codex/config.toml` (untouched `auth.json`); Official OAuth / `--device-auth` & `<10ms` switching |
| `codex-app` | OpenAI Codex Desktop App | None | Windows 10/11 · macOS Apple Silicon (`arm64`, macOS 13+) | 4-tier admin-free Store/MSIX on Windows; rootless `~/Applications/Codex.app` with Apple `codesign` pinning on macOS; shares `~/.codex` with `codex-cli` |
| `claude-cli` | Anthropic Claude Code (`@anthropic-ai/claude-code`) | Node.js `>=22` | Windows / macOS / Linux | Writes `~/.claude/settings.json` & `~/.claude.json`, supports `x-api-key` / `Bearer` dual-auth & Opus/Sonnet/Haiku slots; injects `CLAUDE_CODE_GIT_BASH_PATH` in memory on Windows launch |
| `antigravity-cli` | Google Antigravity CLI (`agy`) | **None (zero Node.js)** | Windows / macOS / Linux | Native single binary (SHA-512 verified); writes native `~/.gemini/config/config.json` (mode `0600` on macOS/Linux, shared with Desktop/IDE, zero env/shell RC pollution), Gemini dual-auth probing & `<10ms` switching |

- **Recommended Windows Dependencies (on-demand, non-blocking)**: Portable **Git for Windows** (`git`), portable **PowerShell 7** (`pwsh`), and **Windows Terminal** (`wt`).
- **Interfaces**:
  - **Windows 10/11 (`amd64` / `arm64`)**: Double-click `agent-onboard.exe` for the native WebView2 workbench (automatic Edge `--app` fallback), or run in a terminal (`--cli` forces CLI mode) for the bilingual interactive menu.
  - **macOS & Linux (`amd64` / `arm64`)**: Rootless terminal CLI with portable Node.js `.tar.gz` and removable `# >>> agent-onboard >>>` shell PATH fences (`~/.zshrc`, `~/.bashrc`, `~/.profile`).

---

## Quick Start

### Option 1: Windows PowerShell One-Liner (Recommended)

```powershell
irm https://get.dingjiai.com | iex
```

Visiting `https://get.dingjiai.com` in a browser renders a bilingual guide; to inspect the exact bootstrap scripts first, open [`https://get.dingjiai.com/install.ps1`](https://get.dingjiai.com/install.ps1) / [`https://get.dingjiai.com/install.sh`](https://get.dingjiai.com/install.sh) or view [`scripts/install.ps1`](scripts/install.ps1) and [`scripts/install.sh`](scripts/install.sh) in this repo.

<details>
<summary>Windows fallbacks & unattended scripting examples</summary>

**Direct `.ps1` script fallback**:

```powershell
irm https://get.dingjiai.com/install.ps1 | iex
```

**DNS-over-HTTPS (DoH) fallback (Windows 11 / `curl 7.62+`)**:

```powershell
curl.exe --proto =https --proto-redir =https -fsSL --doh-url https://1.1.1.1/dns-query https://get.dingjiai.com/install.ps1 | Out-String | iex
```

**Unattended install & offline configure (pass secrets via environment variables only)**:

```powershell
$env:AGENT_ONBOARD_API_KEY = "sk-..."
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) install --agent codex
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) configure --agent codex --yes --base-url https://api.example.com/v1
# Claude Code example:
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) install --agent claude
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) configure --agent claude --yes --base-url https://api.anthropic.example.com
```

</details>

### Option 2: macOS & Linux One-Liner (Rootless)

```sh
curl --proto =https --proto-redir =https -fsSL https://get.dingjiai.com/install.sh | sh
```

Works on macOS (Apple Silicon / Intel) and Linux (`amd64` / `arm64`) with zero `sudo`. Verifies 64-hex SHA-256, installs to user space with a removable shell PATH fence, and launches the interactive CLI menu (pass `--no-launch` for CI).

### Option 3: Direct Binary / `.zip` Download

Download from [GitHub Releases](https://github.com/dingjiai/agent-onboard/releases):
- **Windows**: `agent-onboard.exe` / `agent-onboard-x64.zip` (`amd64`), `agent-onboard-arm64.exe` / `agent-onboard-arm64.zip` (`arm64`)
- **macOS**: `agent-onboard-darwin-arm64` (Apple Silicon), `agent-onboard-darwin-amd64` (Intel)
- **Linux**: `agent-onboard-linux-amd64`, `agent-onboard-linux-arm64`

On Windows, double-click `agent-onboard.exe` to open the GUI workbench, or run `.\agent-onboard.exe` in PowerShell.

> [!TIP]
> For scripted runs, pass your API key via `AGENT_ONBOARD_API_KEY`. Plaintext CLI secret flags (`-k`, `--api-key`, `--token`, etc.) are intentionally rejected so secrets never enter shell history or process listings.

> [!NOTE]
> **Windows SmartScreen**: Community releases are currently unsigned, so Windows SmartScreen may show a warning (**More info** → **Run anyway**). Verify SHA-256 digests anytime against `checksums.txt` in GitHub Releases.

---

## Commands

| Command | Description |
| --- | --- |
| `agent-onboard` | Opens the native Web GUI workbench when double-clicked on Windows, or the bilingual interactive CLI menu in a terminal (`--cli` forces CLI) |
| `agent-onboard gui` | Explicitly launch the local loopback Web GUI workbench (Windows) |
| `agent-onboard doctor [--target <id>]` | Read-only environment diagnostics (OS, arch, proxy, clock, mirrors, Node.js, assistants & Windows optional tools; supports `codex\|claude\|agy` shorthand & `--agent`) |
| `agent-onboard doctor --json [--target <id>]` | Output structured, secret-free JSON diagnostics (`schema_version: 3`) |
| `agent-onboard install [--target <id>]` | Install required dependencies and the selected target (`codex-cli\|codex-app\|claude-cli\|antigravity-cli`) with **zero** user config writes |
| `agent-onboard login [--target <id>]` | Switch back to an existing local Official OAuth session in `<10ms` (auto-snapshotting your active API key to the local vault), or run a 3.5s preflight and launch official sign-in (`--relogin`, `--device-auth`, `--prepare-only`) |
| `agent-onboard configure [--target <id>]` | Save API Key settings **100% offline verbatim** (`--base-url`, `--model`, `--auth-mode <x_api_key\|bearer>`, `--yes`) |
| `agent-onboard verify [--target <id>]` | Run **pure in-memory** two-phase connectivity diagnosis (URL/auth detection, model discovery, minimal live reply & HTTP 402/quota diagnosis; supports `--base-url`, `--model`, `--auth-mode`, `--allow-insecure-http`) |
| `agent-onboard uninstall --target <id>` | Remove exactly one program: `codex-cli`, `codex-app`, `claude-cli`, `antigravity-cli`, `node`, `git`, `pwsh`, `wt`, or `self` (interactive terminals allow omitting `--target`; scripts require `--target` and `--yes`) |
| `agent-onboard update` | Self-update with strict SemVer 2.0.0 anti-downgrade, per-hop HTTPS redirect verification, and SHA-256 checks (`--check`, `--manifest <URL>`) |
| `agent-onboard version` | Print version, commit, and build date |

<p align="center">
  <img src=".github/assets/cli-doctor.png" alt="agent-onboard doctor read-only diagnostics output preview" width="600"><br>
  <sub>Illustrative <code>agent-onboard doctor</code> output (supports <code>--json</code> for redacted structured diagnostics)</sub>
</p>

---

## Security, Privacy & Trust

- **Zero telemetry, zero built-in relays, MIT open-source**: Sends zero analytics and makes no outbound requests unless you explicitly check updates, download, or run a probe. Every stable release (`vX.Y.Z`) is built via public [GitHub Actions build runs](https://github.com/dingjiai/agent-onboard/actions/workflows/release.yml) with published `checksums.txt`.
- **Secrets stay local and masked in logs**: Runs with normal user privileges (no UAC prompts during normal use). Plaintext CLI secret flags and `user:pass@` URLs are rejected upfront; public plaintext `http://` gateways require explicit confirmation. Logs, errors, and `doctor --json` automatically mask credentials, proxy userinfo, and local path PII. API keys stay strictly on disk in standard client configs and the local private vault (`<AppHome>/profiles`, mode `0600` on macOS/Linux).
- **Verify before running**: Main binaries, runtime archives, bootstrap scripts, and self-updates enforce 64-hex SHA-256 verification (SHA-512 for Antigravity CLI; offline Apple Developer ID `codesign --verify --deep --strict` + `TeamIdentifier` + `com.openai.codex` pinning for macOS `Codex.app`), strict SemVer 2.0.0 anti-downgrade, and anti-HTTPS-downgrade redirects.
- **No config clobbering & least privilege**: Install and uninstall never touch user configs. Config writes merge non-destructively (keeping unknown fields, hooks, and plugins) with atomic replacement, failure rollback, and `.corrupt` rescue — there is no separate initial-config backup/restore store. UAC elevation is requested only on demand if you explicitly confirm uninstalling a pre-existing system-directory installation on Windows.
- **Reporting vulnerabilities**: Report suspected security issues privately via [GitHub Security Advisories](https://github.com/dingjiai/agent-onboard/security/advisories/new) — never post real secrets in public issues.

---

## FAQ

<details>
<summary><strong>Will using <code>agent-onboard</code> get my Claude / ChatGPT / Google account banned?</strong></summary>

**The tool itself does not introduce third-party proxy ban risk, though no local installer can promise zero risk.** It only installs official clients and writes standard local config files; it does not extract or forward OAuth tokens, does not intercept or proxy traffic between your assistant and official services, and offers no shared account pools or local reverse proxy. Account safety still depends on your network IP, billing method, and compliance with official Terms of Service.

</details>

<details>
<summary><strong>Will it steal my API Key, send telemetry, or push commercial relays?</strong></summary>

No. It is MIT open-source with zero telemetry and zero built-in commercial relay presets. It makes no outbound network requests unless you explicitly check updates, download packages, or run a probe. API keys stay strictly on your machine in standard client configs and your user-scoped local vault (mode `0600` on macOS/Linux), and logs/diagnostics automatically mask sensitive values.

</details>

<details>
<summary><strong>I don't trust running <code>irm | iex</code> or <code>curl | sh</code> blindly — how can I inspect first?</strong></summary>

Open [`https://get.dingjiai.com/install.ps1`](https://get.dingjiai.com/install.ps1) or [`https://get.dingjiai.com/install.sh`](https://get.dingjiai.com/install.sh) in a browser (note: bare `get.dingjiai.com` renders the HTML guide), or read [`scripts/install.ps1`](scripts/install.ps1) and [`scripts/install.sh`](scripts/install.sh) on GitHub. You can also download a standalone binary from [GitHub Releases](https://github.com/dingjiai/agent-onboard/releases), verify its SHA-256 against `checksums.txt`, check the public GitHub Actions build runs, or build from source with Go 1.23+.

</details>

<details>
<summary><strong>Windows SmartScreen warns "Unknown publisher" or antivirus flags it — is it malware?</strong></summary>

Community releases are currently unsigned, so new builds can trigger Windows SmartScreen warnings before accumulating download reputation. Confirm you downloaded only from `github.com/dingjiai/agent-onboard/releases` or `get.dingjiai.com`, and verify the file's SHA-256 digest against `checksums.txt`.

</details>

<details>
<summary><strong>Will it overwrite my existing configs, hooks, plugins, or global environment variables?</strong></summary>

No. Install and uninstall never touch user config files. Saving API keys merges non-destructively (preserving unknown fields, hooks, and plugins) with atomic commits and `.corrupt` rescue if a file is malformed. Codex third-party credentials stay isolated in `config.toml` without touching `auth.json`; switching to Official OAuth snapshots your active API key into the local vault for `<10ms` switching back and forth. On Windows, only user-level `HKCU\Environment\Path` is updated, and `CLAUDE_CODE_GIT_BASH_PATH` is injected in memory only when launching Claude Code.

</details>

<details>
<summary><strong>Official login vs third-party API Key — do I need a VPN or WSL?</strong></summary>

The two modes are independent and shown side by side; `agent-onboard` includes no free quota and sells no keys. Installing on Windows requires no WSL and no admin rights (everything lives under `%LOCALAPPDATA%\agent-onboard`). Runtimes (`node`, `git`, `pwsh`, `npm`) use built-in global and China-accessible mirror racing, so they usually work without a VPN; **Antigravity CLI downloads, Official OAuth sign-in, and geo-blocked APIs** still require a compliant network.

</details>

<details>
<summary><strong>How is it different from CC Switch? Can I uninstall <code>agent-onboard</code> and keep my assistants?</strong></summary>

`CC Switch` excels at daily multi-provider switching, local cross-protocol routing, and MCP/Prompts management once clients are installed; `agent-onboard` handles zero-to-one installation (Node.js, Git Bash, Windows/macOS Codex App, mirror racing, dead-proxy recovery) and read-only 7-check relay protocol auditing. You can keep both side by side or run `agent-onboard uninstall --target self` (or pick **agent-onboard** in the uninstall dialog) to remove only `agent-onboard` while keeping all assistants, runtimes, configs, and keys intact.

</details>

<details>
<summary><strong>How does it fix the missing Git Bash error for Claude Code on Windows?</strong></summary>

It detects existing system Git Bash automatically; if missing, click the `+ Git` recommended pill on the Claude Code card to install SHA-256 verified PortableGit without admin rights. Launching Claude Code from the GUI injects `CLAUDE_CODE_GIT_BASH_PATH` strictly into the child terminal's in-memory environment without writing fragile paths into `~/.claude/settings.json`.

</details>

<details>
<summary><strong>Why does a third-party relay answer "hello" fine but fail during real coding?</strong></summary>

Many relays buffer responses into fake streaming, strip system prompts, break native tool calling, reject images, queue concurrent calls, or silently inject hidden prompt prefixes. In the Windows GUI, click `⚡ Test` and then **Inspect More Details** to run the read-only 7-check protocol audit (including the animated Pelican-on-a-Bicycle SVG test), then copy the redacted report for AI analysis.

</details>

---

## Build from Source

Requires **Go 1.23+** (only 4 direct dependencies in [go.mod](go.mod)):

```powershell
go vet ./...
go test -race -count=1 ./...
```

Package layout, contributor rules, verification gates, and release conventions live in [CONTRIBUTING.md](CONTRIBUTING.md).

## Acknowledgements

- **[LINUX DO](https://linux.do/)**: Thanks to the community for continuous open discussion and real-world troubleshooting around AI coding agent setup, networking, and relay verification. Feedback and bug reports are always welcome.
- **[CC Switch](https://github.com/farion1231/cc-switch)**: Hats off to `farion1231/cc-switch` for pioneering daily multi-provider management and config switching; community discussions there around credential safety and config preservation also helped shape our clear boundaries.
- **Open-source foundations & inspiration**: Built with [`go-webview2`](https://github.com/wailsapp/go-webview2), [`go-toml/v2`](https://github.com/pelletier/go-toml), and [`basecoat`](https://basecoatui.com/); the Pelican-on-a-Bicycle SVG check takes inspiration from [Simon Willison](https://simonwillison.net/)'s classic LLM SVG benchmark.
- **Upstream projects**: OpenAI Codex, Anthropic Claude Code, Google Antigravity, Node.js, Git for Windows, PowerShell 7, and Windows Terminal belong to their respective maintainers. `agent-onboard` strictly handles local installation and environment hygiene without modifying or reselling upstream services.

## License

[MIT](LICENSE) © 2026 DingJiaAI
