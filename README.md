<div align="center">

<img src=".github/assets/logo-badge-dark.svg" alt="agent-onboard" width="84" height="84">

# agent-onboard

**Onboard any AI coding agent in one command.**

English (Current) | [简体中文](README.zh-CN.md)

No VPN · No Pre-installed Node.js · No Admin Rights · Zero Built-in Vendors · Zero Surprise Billing

[Website](https://get.dingjiai.com) · [Quick Start](#quick-start) · [Commands](#commands) · [FAQ](#faq--windows-common-issues) · [Architecture](#architecture--package-layout) · [Security](#security--trust-principles) · [Verification](#security--verification) · [Releases](https://github.com/dingjiai/agent-onboard/releases) · [Issues](https://github.com/dingjiai/agent-onboard/issues)

[![Release](https://img.shields.io/github/v/release/dingjiai/agent-onboard?include_prereleases&label=Release&style=flat-square&color=0078D4)](https://github.com/dingjiai/agent-onboard/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/dingjiai/agent-onboard/ci.yml?branch=main&label=CI&style=flat-square)](https://github.com/dingjiai/agent-onboard/actions/workflows/ci.yml)
[![Platform](https://img.shields.io/badge/Platform-Windows%2010%2F11%20%C2%B7%20macOS%20%C2%B7%20Linux%20%7C%20amd64%20%C2%B7%20arm64-2b3137?style=flat-square)](#supported-platforms--targets)
[![Go](https://img.shields.io/github/go-mod/go-version/dingjiai/agent-onboard?label=Go&style=flat-square&color=00ADD8)](go.mod)
[![License](https://img.shields.io/github/license/dingjiai/agent-onboard?label=License&style=flat-square&color=blue)](LICENSE)

</div>

---

`agent-onboard` is an independent, open-source single-binary onboarding workbench for people who have never opened a terminal: **no VPN, no pre-installed Node.js, no admin rights, and no English required**.

## Highlights

| Capability | What `agent-onboard` Does |
| --- | --- |
| **Native WebView2 Workbench (Windows) & Cross-Platform CLI** | On Windows, double-clicking `agent-onboard.exe` opens a frameless native WebView2 workbench (`490×560` compact panel / `1020×720` audit workbench, automatic Edge `--app` fallback) with a top flat 3-agent navigation bar (`Codex` / `Claude Code` / `Antigravity`) and inline target switching, dual-tier Required/Recommended dependencies, Official OAuth / API Key dual-mode auth, 100% offline verbatim config save, and pure in-memory connectivity probing (`⚡ Test`). On Windows terminals, macOS, and Linux servers, running `agent-onboard` opens the decoupled interactive CLI menu (`--cli` forces CLI mode on Windows). |
| **GlobalCatalog & Rootless No-VPN Provisioning** | Powered by `GlobalCatalog` and concurrent multi-mirror racing: **Required dependencies** automatically provision and upgrade shared portable Node.js LTS (`.zip` on Windows, `.tar.gz` on macOS/Linux) per target minimum version (`>=18` for Codex, `>=22` for Claude; **zero Node.js required** for Antigravity CLI); **Recommended dependencies (Windows)** support on-demand portable Git (`git`), PowerShell 7 (`pwsh`), and Windows Terminal (`wt`); installs `@openai/codex`, `@anthropic-ai/claude-code`, native **Antigravity CLI** (`agy`, SHA-512 verified), and **Codex App** (Windows Store/MSIX). |
| **Official OAuth Login & Lossless Dual-Auth Switching** | Physically isolates Codex third-party credentials in `config.toml` (leaving `auth.json` untouched), snapshots API keys into a local private vault (`profiles/<auth_scope>.json`) for `<10ms` zero-network switching between Official OAuth and API Key, enforces a 3.5s pre-login reachability/geo-block gate (warning and allowing non-Cloudflare responses), and supports `--relogin`, `--device-auth`, and `--prepare-only`. |
| **Zero Admin Rights for Install** | Installs and managed runtimes live exclusively under `%LOCALAPPDATA%\agent-onboard` and update user-level `HKCU\Environment\Path` only (no admin rights needed); when explicitly uninstalling an existing system-wide PC installation on Windows, UAC elevation is requested on demand after user confirmation. |
| **Vendor-Neutral** | Bring your own API BaseURL and API Key — no commercial vendor presets or affiliate links are bundled. |
| **100% Offline Verbatim Save & Pure In-Memory Probing** | Installing or uninstalling runtimes and CLIs touches **zero** user config files. Saving configuration (GUI Save / `agent-onboard configure`) is **100% offline verbatim** (zero HTTP requests, zero URL rewriting, atomic write with immutable `.bak` backup and `0600` local vault sync). Active probing (GUI `⚡ Test` / CLI `verify`) runs **100% in memory** with zero disk writes: URL/auth detection (including `x-api-key` / `Bearer` dual-auth for Claude), model discovery, minimal live dialogue check, and HTTP 402/quota diagnosis. |
| **Single-Copy Updates & Confirmed Item-by-Item Uninstall** | Captures immutable first-touch `.bak` snapshots before modifying `~/.codex/config.toml` (`~/.codex/auth.json` is reserved exclusively for official OAuth) or `~/.claude/settings.json` & `~/.claude.json` (structured `go-toml/v2` + `encoding/json` merge with atomic rollback). All clients and runtime dependencies check real downloadable versions uniformly and clean up superseded existing PC copies on update to keep a single clean copy. The GUI provides item-by-item uninstall with a confirmation dialog for every installed client, dependency (`node`/`git`/`pwsh`/`wt`), and `agent-onboard` itself (`self`, requesting UAC on demand for Windows system directories); single-target `uninstall --target <id>` removes only the target binary and managed `PATH` without touching user config files or the vault, while `uninstall --all` (or `--target self` when no other managed components remain) cleanly restores `.bak` backups and user `PATH`. |

## Supported Platforms & Targets

- **First-Class Targets (flat `target_id`)**:
  - **`codex-cli`** (`@openai/codex`): requires portable Node.js LTS (`>=18`); Windows / macOS / Linux.
  - **`codex-app`** (Codex App Desktop): 4-tier admin-free Store/MSIX installer on Windows, sharing `auth_scope = "codex"` and `~/.codex` with `codex-cli`.
  - **`claude-cli`** (`@anthropic-ai/claude-code`): requires portable Node.js LTS (`>=22`); Windows / macOS / Linux; configures `~/.claude/settings.json` and `~/.claude.json` (`hasCompletedOnboarding=true`), and dynamically injects `CLAUDE_CODE_GIT_BASH_PATH` on Windows terminal launch.
  - **`antigravity-cli`** (`agy`, Google Antigravity CLI): native single binary (**zero Node.js required**, SHA-512 verified); Windows / macOS / Linux; auto-detects shared system-keyring Google OAuth login (`gemini:antigravity`), configures `~/.gemini/antigravity-cli/settings.json` + local `0600` `.agent-onboard.env` (injected strictly into the child process's in-memory environment on launch, never written to `HKCU\Environment` or Unix shell RC files) with native Gemini `/v1beta/models` + `generateContent` probing and `<10ms` Official OAuth / API Key lossless switching.
- **Recommended Dependencies (Windows on-demand, non-blocking)**:
  - Portable **Git for Windows** (`git`), portable **PowerShell 7** (`pwsh`), and **Windows Terminal** (`wt`).
- **Platforms**:
  - **Windows 10/11** (`amd64` / `arm64`): Native WebView2 GUI workbench + CLI.
  - **macOS & Linux** (`amd64` / `arm64`): Rootless headless/terminal CLI with portable Node.js `.tar.gz` and fenced shell rc (`~/.zshrc`, `~/.bashrc`, `~/.profile`) PATH management.
- **Zero built-in vendors**: Bring your own API BaseURL and API Key.

## Quick Start

### Option 1: macOS & Linux One-Liner (Rootless CLI)

```sh
curl -fsSL https://get.dingjiai.com/install.sh | sh
```

Works on macOS (Apple Silicon / Intel) and Linux servers (`amd64` / `arm64`) with zero `sudo` / `root` privileges. Installs `agent-onboard` under `~/Library/Application Support/agent-onboard/bin` (macOS) or `~/.config/agent-onboard/bin` (Linux), verifies 64-hex SHA-256, updates your shell profile inside a removable `# >>> agent-onboard >>>` fence, and launches the interactive CLI menu (pass `--no-launch` for unattended CI installs).

### Option 2: Windows PowerShell One-Liner (Recommended)

```powershell
irm https://get.dingjiai.com | iex
```

Opening `https://get.dingjiai.com` in a browser renders a clean installation guide, while piping it in PowerShell executes the verified bootstrap script directly.

**Direct `.ps1` script fallback**:

```powershell
irm https://get.dingjiai.com/install.ps1 | iex
```

**Parameterized / unattended invocation** (keep secrets in environment variables):

```powershell
$env:AGENT_ONBOARD_API_KEY = "sk-..."
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) install --agent codex
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) configure --agent codex --yes --base-url https://api.example.com/v1
# For unattended Claude Code install + offline configure, pass --agent claude:
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) install --agent claude
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) configure --agent claude --yes --base-url https://api.anthropic.example.com
```

**DNS-over-HTTPS (DoH) fallback** (Windows 11 / `curl 7.62+`):

```powershell
curl.exe -fsSL --doh-url https://1.1.1.1/dns-query https://get.dingjiai.com/install.ps1 | Out-String | iex
```

### Option 3: Direct Binary / `.zip` Download

1. Download from [GitHub Releases](https://github.com/dingjiai/agent-onboard/releases):
   - **Windows**: `agent-onboard.exe` / `agent-onboard-x64.zip` (`amd64`), `agent-onboard-arm64.exe` / `agent-onboard-arm64.zip` (`arm64`)
   - **macOS**: `agent-onboard-darwin-arm64` (Apple Silicon), `agent-onboard-darwin-amd64` (Intel)
   - **Linux**: `agent-onboard-linux-amd64`, `agent-onboard-linux-arm64`
2. Extract the `.zip` to a regular folder and double-click `agent-onboard.exe` (opens the Web GUI workbench), or run it in PowerShell:

```powershell
.\agent-onboard.exe
```

> [!TIP]
> For unattended / scripted runs, pass your API key via `AGENT_ONBOARD_API_KEY`. Plaintext CLI secret flags (`-k`, `--api-key`, `--token`, etc.) are intentionally rejected.

> [!NOTE]
> **Windows SmartScreen & Antivirus**: Community releases are currently unsigned while code signing is pending, so Windows SmartScreen may show a warning (**More info** → **Run anyway**). You can verify SHA-256 against `checksums.txt` in GitHub Releases.

## Commands

| Command | Description |
| --- | --- |
| `agent-onboard` | Opens the Web GUI workbench when double-clicked, or the interactive modular CLI menu in a terminal (`--cli` forces CLI) |
| `agent-onboard gui` | Explicitly launch the local loopback Web GUI workbench |
| `agent-onboard doctor [--target <id>]` | Read-only environment diagnostics (OS, arch, proxy, clock skew, disk, mirrors, Node.js, `codex-cli`, `codex-app`, `claude-cli`, `antigravity-cli`, and Windows optional tools; supports `codex\|claude\|agy` shorthand & `--agent`) |
| `agent-onboard doctor --json [--target <id>]` | Output structured, secret-free JSON diagnostics (`schema_version: 3`) |
| `agent-onboard doctor --bundle [--bundle-out <path>]` | Export a scrubbed, secret-free diagnostic `.zip` bundle (saved to Desktop by default) |
| `agent-onboard install [--target codex-cli\|codex-app\|claude-cli\|antigravity-cli]` | Install required dependencies (portable Node.js LTS where needed) and the selected target with zero user config writes (supports `codex\|claude\|agy` shorthand & `--agent`) |
| `agent-onboard login [--target codex-cli\|codex-app\|claude-cli\|antigravity-cli]` | Switch back to an existing local official OAuth session in `<10ms` (auto-saving active API Key to local vault), or verify reachability/region (3.5s, warning on non-Cloudflare responses) and launch official OAuth login (`--relogin`, `--device-auth`, `--prepare-only`) |
| `agent-onboard configure [--target codex-cli\|codex-app\|claude-cli\|antigravity-cli]` | Save offline verbatim or restore target API Key settings (`--base-url <URL>`, `--model <ID>`, `--auth-mode <x_api_key\|bearer>`, `--yes`, `--restore`, `--force`) |
| `agent-onboard verify [--target codex-cli\|codex-app\|claude-cli\|antigravity-cli]` | Run pure in-memory two-phase connectivity diagnosis (model discovery + minimal live dialogue probe; supports `--base-url`, `--model`, `--auth-mode`, `--allow-insecure-http`) |
| `agent-onboard workspace [--target codex-cli\|codex-app\|claude-cli\|antigravity-cli]` | Launch a workspace terminal (preferring `wt.exe` + `pwsh.exe` on Windows) or open the `codex-app` desktop app |
| `agent-onboard uninstall [--target <id> \| --all]` | Uninstall a single installed client, dependency, or this tool (`codex-cli\|codex-app\|claude-cli\|antigravity-cli\|node\|git\|pwsh\|wt\|self`, `--agent` supported; requests UAC on demand for Windows system directories) or run headless full cleanup with `--all` (`--yes`, `--force`) |
| `agent-onboard update` | Check and self-update with strict SemVer 2.0.0 anti-downgrade, per-hop HTTPS redirect verification, and SHA-256 verification (`--check`, `--manifest <URL>`) |
| `agent-onboard version` | Print version, commit, and build date |

## Security & Trust Principles

- **Secrets never enter CLI arguments, logs, or shell history**: Plaintext CLI secret flags and embedded `user:pass@` BaseURL credentials are rejected upfront. Public-internet plaintext `http://` gateways require explicit confirmation.
- **Immutable first-touch `.bak` backups & atomic commit**: Existing config files are backed up prior to first modification with atomic writes, rollback on failure, and schema-versioned backup manifests.
- **Unified diagnostic redaction (`internal/redact`)**: Diagnostic logs (`logs/run-*.jsonl`), terminal errors, and `doctor --bundle` `.zip` archives scrub credentials, proxy userinfo, and local path PII (`<APPHOME>`, `<HOME>`, `<TEMP>`) through a single zero-dependency redaction engine.
- **Checksum, SemVer 2.0.0 & redirect verification before run**: Runtime archives, `scripts/install.ps1`, and `agent-onboard update` validate 64-hex SHA-256 digests before extraction or execution, enforce strict SemVer 2.0.0 anti-downgrade rules, and block `https://` → `http://` redirect downgrades.
- **Least-privilege user-space installs**: Embedded `asInvoker` manifest; all installs and managed runtimes live under `%LOCALAPPDATA%\agent-onboard` (fenced by `fsutil.EnsureStrictDescendant`) and user-level `HKCU\Environment\Path`. UAC elevation is only requested on demand when the user explicitly confirms uninstalling an existing system-directory installation on Windows.

## Architecture & Package Layout

`agent-onboard` follows a layered, acyclic Go package layout (pinned to 4 direct dependencies in `go.mod`):

```text
cmd/agent-onboard/         Composition root, console/signal lifecycle, post-pause self-delete hook, Registry wiring
internal/
  cli/                     Single-pass CLI parser -> Invocation, secret-flag/echo guards, subcommand dispatch
  gui/                     Loopback-only authenticated native WebView2 workbench (flat 3-agent nav, inline target switch, floating log drawer, Edge --app fallback + SSE logs)
  catalog/                 GlobalComponent catalog (GlobalCatalog), TargetRecipe definitions, and dual-tier EnvState evaluation
  engine/                  Single-track catalog-driven orchestration facade delegating to 5 orthogonal subpackages
  inspect/                 Read-only environment detection, version/update checks, doctor & diagnostic bundle
  setup/                   Runtime & target install/update/uninstall, state.json, managed PATH (zero user config writes)
  cfgflow/                 100% offline verbatim config save, .bak backup/restore, 0600 vault, Official OAuth/API-Key switching
  netprobe/                Pure in-memory active network probing (URL/auth detection, model discovery, minimal chat & 402 diagnosis)
  launch/                  Pure process launcher (binary/dep checks, terminal/app launch, child-process CLAUDE_CODE_GIT_BASH_PATH injection)
  agent/                   Adapter contract, declarative Meta, and agent Registry
  agents/{codex,claude,antigravity}/ First-class flat target adapters (codex-cli / codex-app / claude-cli / antigravity-cli)
  selfupdate/              Strict SemVer 2.0.0, per-hop HTTPS redirect policy, atomic self-update
  config/                  Standard encoding/json & stable go-toml/v2 merge, immutable .bak backup, atomic commit
  profile/                 Local 0600 private API Key vault (<AppHome>/profiles/<auth_scope>.json) for <10ms lossless switching
  install/                 Portable Node.js LTS, PortableGit, portable PowerShell 7 (pwsh), unified msstore driver (Codex App & Windows Terminal), PATH front-hoisting & .cmd shim rebinding
  detect/                  Agent-agnostic read-only OS, proxy, clock, mirror, Win32 PE ProductVersion reader, and AppX/MSIX detection
  provider/ & verify/      BaseURL transport classification, zero-billing OpenAI/Anthropic dual-auth preflight, live probes
  diagbundle/              Allowlisted, credential- & PII-scrubbed diagnostic .zip bundle exporter
  download/ & netutil/     Resumable SHA-256 HTTP fetcher, quota-guarded ZIP extractor, local proxy sniffer, geo-block probe, WinINET & NO_PROXY
  cmdutil/ & state/        Win32 JobObject / Unix pgid process-tree runner, v3 flat Targets + Runtimes state store & disk fallback
  i18n/                    Stateless bilingual (zh-CN / en) locale auto-detection & message catalog
  ui/, fsutil/, redact/    Bilingual terminal UX & UserError, atomic writes/locks/containment, unified redaction
scripts/, web/, winres/    Bootstrap install.ps1 & install.sh, release/R2 builders, Cloudflare Worker router, test-delivery.ps1, PE winres
```

## Development & Testing

All local Go unit tests and PowerShell delivery tests run inside isolated temporary directories (`t.TempDir()`, `httptest.NewServer`), never touching the host's `~/.codex`, `~/.claude`, `~/.claude.json`, `%LOCALAPPDATA%\agent-onboard`, Node/agent installations, or `HKCU\Environment\Path`:

```powershell
gofmt -l .
go vet ./...
go test -count=1 ./...

powershell -NoProfile -ExecutionPolicy Bypass -File scripts/test-delivery.ps1
```

## Security & Verification

- **Open-source GitHub Actions builds & mandatory SHA-256 verification**: Every release binary is compiled directly in public [GitHub Actions](https://github.com/dingjiai/agent-onboard/actions/workflows/release.yml) from tagged source commits with published `checksums.txt` and `manifest.json` SHA-256 digests.
- **Privacy**: This program does not transmit telemetry or personal data to any networked system unless specifically requested by the user. API keys are stored strictly on the local machine (`~/.codex/config.toml`, `~/.claude/settings.json`, and the `0600` vault `<AppHome>/profiles`), physically excluded from diagnostic bundles at the directory level, and never uploaded or logged.
- **Zero-trace uninstallation**: Use the GUI uninstall dialog to remove any installed client, dependency (`node` / `git` / `pwsh` / `wt`), or `agent-onboard` itself (`self`) one by one with confirmation (requesting UAC on demand for Windows system directories), or run `agent-onboard uninstall --target <id>` (including `self`) / headless `agent-onboard uninstall --all` in the CLI.

## FAQ & Windows Common Issues

**How do I install OpenAI Codex CLI and Claude Code on Windows without WSL or admin rights?**
Run `irm https://get.dingjiai.com | iex` in Windows PowerShell or double-click `agent-onboard.exe`. All managed runtimes and CLIs install strictly in user space under `%LOCALAPPDATA%\agent-onboard` and update user-level `HKCU\Environment\Path` only — no WSL and no UAC elevation required.

**How does `agent-onboard` fix the missing Git Bash error for Claude Code on Windows?**
`agent-onboard` automatically detects any existing system Git Bash; if missing, simply click the `+ Git` recommended-dependency pill on the Claude Code card in the GUI workbench (no admin rights required) to download and SHA-256 verify PortableGit into `%LOCALAPPDATA%\agent-onboard`. When launching a Claude Code terminal (`workspace` or GUI Launch), `agent-onboard` dynamically detects `bash.exe` on disk and injects `CLAUDE_CODE_GIT_BASH_PATH` strictly into the child terminal process's in-memory environment — never writing it to `~/.claude/settings.json`.

**How do I safely configure and test a third-party OpenAI / Anthropic / Gemini-compatible BaseURL and API Key?**
Saving configuration (GUI Save or `agent-onboard configure`) is **100% offline verbatim** with zero HTTP requests or URL rewriting, automatically capturing immutable `.bak` backups before writing. Clicking `⚡ Test` in the GUI or running `agent-onboard verify` performs a **pure in-memory active probe** (URL/auth detection, model discovery, minimal live dialogue check, and HTTP 402/quota diagnosis) without modifying any config files on disk.

**Is my API Key safe? Are there built-in commercial relays or telemetry?**
`agent-onboard` is MIT open-source, completely vendor-neutral, and collects zero telemetry. API keys are stored strictly on your local machine and never uploaded or logged; all downloads enforce 64-hex SHA-256 verification.

**Can I use my official ChatGPT / Claude subscription instead of a third-party API Key?**
Yes. Codex third-party credentials are physically isolated in `config.toml` without touching `auth.json`. Run `agent-onboard login` (or use the GUI) to snapshot your active API Key into the local private vault and switch to Official OAuth in `<10ms`, and switch back to your saved API Key anytime without re-entering credentials or re-logging in (`--relogin` forces a fresh sign-in after a 3.5s reachability/geo-block preflight).

**How do I completely uninstall and restore my original configs and PATH?**
Run `agent-onboard uninstall --target <id>` (`codex-cli` / `codex-app` / `claude-cli` / `antigravity-cli` / `node` / `git` / `pwsh` / `wt` / `self`), use the GUI's item-by-item confirmation uninstall dialog (covering managed installs, existing PC installs with on-demand Windows UAC elevation for system directories, and `self` at the bottom), or run `agent-onboard uninstall --all` for headless full cleanup. Single-target `--target <id>` uninstall removes only the binary and managed `PATH` without touching user configs or the vault; `agent-onboard uninstall --all` (or `--target self` when no other managed components remain) cleanly restores immutable first-touch `.bak` backups and user `PATH`.

## License

[MIT](LICENSE) © 2026 DingJiaAI
