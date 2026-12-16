<div align="center">

<img src=".github/assets/logo-badge-dark.svg" alt="agent-onboard" width="84" height="84">

# agent-onboard

**Onboard any AI coding agent in one command.**

English (Current) | [简体中文](README.zh-CN.md)

No VPN · No Pre-installed Node.js · No Admin Rights · Zero Built-in Vendors · Zero Surprise Billing

[Website](https://get.dingjiai.com) · [Quick Start](#quick-start) · [Commands](#commands) · [FAQ](#faq--windows-common-issues) · [Architecture](#architecture--package-layout) · [Security](#security--trust-principles) · [Verification](#security--verification) · [Releases](https://github.com/dingjiai/agent-onboard/releases) · [Issues](https://github.com/dingjiai/agent-onboard/issues)

[![Release](https://img.shields.io/github/v/release/dingjiai/agent-onboard?label=Release&style=flat-square&color=0078D4)](https://github.com/dingjiai/agent-onboard/releases)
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
| **Dependency selection** | The GUI preselects the missing client and required dependencies. Only checked items are installed or updated. If you uncheck Node.js and no compatible version is available, setup asks you to install it first. Default CLI installation still handles required dependencies automatically, reuses compatible Node.js versions, and never installs a second copy to replace an external one. Antigravity CLI (`agy`, SHA-512 verified) needs no Node.js. On Windows, Git (`git`), PowerShell 7 (`pwsh`), and Windows Terminal (`wt`) are optional. |
| **Official OAuth Login & Lossless Dual-Auth Switching** | Physically isolates Codex third-party credentials in `config.toml` (leaving `auth.json` untouched), snapshots API keys into a local private vault (`profiles/<auth_scope>.json`) for `<10ms` zero-network switching between Official OAuth and API Key, enforces a 3.5s pre-login reachability/geo-block gate (warning and allowing non-Cloudflare responses), and supports `--relogin`, `--device-auth`, and `--prepare-only`. |
| **Zero Admin Rights for Install** | Installs and managed runtimes live exclusively under `%LOCALAPPDATA%\agent-onboard` and update user-level `HKCU\Environment\Path` only (no admin rights needed); when explicitly uninstalling an existing system-wide PC installation on Windows, UAC elevation is requested on demand after user confirmation. |
| **Vendor-Neutral** | Bring your own API BaseURL and API Key — no commercial vendor presets or affiliate links are bundled. |
| **100% Offline Verbatim Save & Pure In-Memory Probing** | Installing or uninstalling runtimes and CLIs touches **zero** user config files. Saving configuration (GUI Save / `agent-onboard configure`) is **100% offline verbatim** (zero HTTP requests, zero URL rewriting, atomic write with immutable `.bak` backup and `0600` local vault sync). Active probing (GUI `⚡ Test` / CLI `verify`) runs **100% in memory** with zero disk writes: URL/auth detection (including `x-api-key` / `Bearer` dual-auth for Claude), model discovery, minimal live dialogue check, and HTTP 402/quota diagnosis. |
| **Managed updates and explicit uninstall** | Normal, combined, and single-component operations never silently take over an existing external CLI. An external CLI can only be kept alongside a managed copy and switched explicitly from the GUI or after an interactive CLI confirmation. Node.js has no install-and-switch fallback. An explicit switch may change `PATH` precedence for new terminals. To remove an external installation, explicitly select it in the uninstall dialog and confirm its location. |

## Supported Platforms & Targets

- **First-Class Targets (flat `target_id`)**:
  - **`codex-cli`** (`@openai/codex`): requires Node.js (`>=18`); Windows / macOS / Linux.
  - **`codex-app`** (Codex App Desktop): 4-tier admin-free Store/MSIX installer on Windows, sharing `auth_scope = "codex"` and `~/.codex` with `codex-cli`.
  - **`claude-cli`** (`@anthropic-ai/claude-code`): requires Node.js (`>=22`); Windows / macOS / Linux; configures `~/.claude/settings.json` and `~/.claude.json` (`hasCompletedOnboarding=true`), and dynamically injects `CLAUDE_CODE_GIT_BASH_PATH` on Windows terminal launch.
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
| `agent-onboard install [--target codex-cli\|codex-app\|claude-cli\|antigravity-cli]` | Install required dependencies (portable Node.js LTS where needed) and the selected target with zero user config writes (supports `codex\|claude\|agy` shorthand & `--agent`) |
| `agent-onboard login [--target codex-cli\|codex-app\|claude-cli\|antigravity-cli]` | Switch back to an existing local official OAuth session in `<10ms` (auto-saving active API Key to local vault), or verify reachability/region (3.5s, warning on non-Cloudflare responses) and launch official OAuth login (`--relogin`, `--device-auth`, `--prepare-only`) |
| `agent-onboard configure [--target codex-cli\|codex-app\|claude-cli\|antigravity-cli]` | Save offline verbatim or restore target API Key settings (`--base-url <URL>`, `--model <ID>`, `--auth-mode <x_api_key\|bearer>`, `--yes`, `--restore`, `--force`) |
| `agent-onboard verify [--target codex-cli\|codex-app\|claude-cli\|antigravity-cli]` | Run pure in-memory two-phase connectivity diagnosis (model discovery + minimal live dialogue probe; supports `--base-url`, `--model`, `--auth-mode`, `--allow-insecure-http`) |
| `agent-onboard workspace [--target codex-cli\|codex-app\|claude-cli\|antigravity-cli]` | Launch a workspace terminal (preferring `wt.exe` + `pwsh.exe` on Windows) or open the `codex-app` desktop app |
| `agent-onboard uninstall --target <id>` | Remove one program: `codex-cli`, `codex-app`, `claude-cli`, `antigravity-cli`, `node`, `git`, `pwsh`, `wt`, or `self`. In a terminal, omit the target to choose from a menu. Scripts must specify `--target` or `--agent` and use `--yes` to skip confirmation. |
| `agent-onboard update` | Check and self-update with strict SemVer 2.0.0 anti-downgrade, per-hop HTTPS redirect verification, and SHA-256 verification (`--check`, `--manifest <URL>`) |
| `agent-onboard version` | Print version, commit, and build date |

## Security & Trust Principles

- **Secrets never enter CLI arguments, logs, or shell history**: Plaintext CLI secret flags and embedded `user:pass@` BaseURL credentials are rejected upfront. Public-internet plaintext `http://` gateways require explicit confirmation.
- **Immutable first-touch `.bak` backups & atomic commit**: Existing config files are backed up prior to first modification with atomic writes, rollback on failure, and schema-versioned backup manifests.
- **Unified diagnostic redaction (`internal/redact`)**: Diagnostic logs (`logs/run-*.jsonl`), terminal errors, and `doctor --json` output scrub credentials, proxy userinfo, and local path PII (`<APPHOME>`, `<HOME>`, `<TEMP>`) through a single zero-dependency redaction engine.
- **Checksum, SemVer 2.0.0 & redirect verification before run**: Runtime archives, `scripts/install.ps1`, and `agent-onboard update` validate 64-hex SHA-256 digests before extraction or execution, enforce strict SemVer 2.0.0 anti-downgrade rules, and block `https://` → `http://` redirect downgrades.
- **Least-privilege user-space installs**: Embedded `asInvoker` manifest; all installs and managed runtimes live under `%LOCALAPPDATA%\agent-onboard` (fenced by `fsutil.EnsureStrictDescendant`) and user-level `HKCU\Environment\Path`. UAC elevation is only requested on demand when the user explicitly confirms uninstalling an existing system-directory installation on Windows.

## Architecture & Package Layout

The map below describes the current Go packages. Contributors and AI agents should start with [AGENTS.md](AGENTS.md), [HANDOFF.md](HANDOFF.md), the [product principles](docs/product-decisions.md), and the [engineering roadmap](docs/engineering-roadmap.md) (Chinese). The roadmap tracks phased engineering progress and decisions, not end-user usage. Historical audits live in `docs/audit/` and the [earlier architecture proposal](docs/architecture.md) is archived/on hold.

```text
cmd/agent-onboard/         Composition root, console/signal lifecycle, post-pause self-delete hook, Registry wiring
internal/
  cli/                     Single-pass CLI parser -> Invocation, secret-flag/echo guards, subcommand dispatch
  gui/                     Loopback-only authenticated native WebView2 workbench (flat 3-agent nav, inline target switch, floating log drawer, Edge --app fallback + SSE logs)
  catalog/                 GlobalComponent catalog (GlobalCatalog), TargetRecipe definitions, and dual-tier EnvState evaluation
  engine/                  Wires operations and coordinates sign-in, rollback, and single-item uninstall
  inspect/                 Read-only environment detection, version/update checks, and doctor reports
  setup/                   Runtime & target install/update/uninstall, state.json, managed PATH (zero user config writes)
  cfgflow/                 100% offline verbatim config save, .bak backup/restore, 0600 vault, Official OAuth/API-Key switching
  netprobe/                Pure in-memory active network probing (URL/auth detection, model discovery, minimal chat & 402 diagnosis)
  launch/                  Binary and dependency checks, working directories, terminal/app launch, and child-process environment
  agent/                   Adapter contract, declarative Meta, and agent Registry
  agents/{codex,claude,antigravity}/ First-class flat target adapters (codex-cli / codex-app / claude-cli / antigravity-cli)
  selfupdate/              Strict SemVer 2.0.0, per-hop HTTPS redirect policy, atomic self-update
  config/                  Standard encoding/json & stable go-toml/v2 merge, immutable .bak backup, atomic commit
  profile/                 Local 0600 private API Key vault (<AppHome>/profiles/<auth_scope>.json) for <10ms lossless switching
  install/                 Portable Node.js LTS, PortableGit, portable PowerShell 7 (pwsh), Antigravity CLI native installer, unified msstore driver (Codex App & Windows Terminal), PATH front-hoisting & .cmd shim rebinding
  detect/                  Agent-agnostic read-only OS, proxy, clock, mirror, Win32 PE ProductVersion reader, and AppX/MSIX detection
  provider/ & verify/      BaseURL transport classification, zero-billing OpenAI/Anthropic/Gemini preflight & model discovery, live probes
  download/ & netutil/     Resumable SHA-256 HTTP fetcher, quota-guarded ZIP extractor, local proxy sniffer, geo-block probe, WinINET & NO_PROXY
  cmdutil/ & state/        Win32 JobObject / Unix pgid process-tree runner, v3 flat Targets + Runtimes state store & disk fallback
  i18n/                    Stateless bilingual (zh-CN / en) locale auto-detection & message catalog
  ui/, fsutil/, redact/    Bilingual terminal UX & UserError, atomic writes/locks/containment, unified redaction
scripts/, web/, winres/    Bootstrap install.ps1 & install.sh, release/R2 builders, Cloudflare Worker router, test-delivery.ps1, PE winres
```

## Development, Testing & Contributing

Requires **Go 1.23+** (see [go.mod](go.mod); CI runs Go 1.23 — if your machine uses a newer Go toolchain, verify formatting with `GOTOOLCHAIN=go1.23.6 gofmt -l .`). All Go unit tests run inside isolated temporary directories (`t.TempDir()`, `httptest.NewServer`), never touching the host's `~/.codex`, `~/.claude`, `~/.claude.json`, `~/.gemini/antigravity-cli`, `%LOCALAPPDATA%\agent-onboard`, or `HKCU\Environment\Path`:

```powershell
# 1. Format, 6-platform vet (matching CI), and isolated unit tests
gofmt -l .
go vet ./...
go test -race -count=1 ./...

# 2. Static check of delivery/workflow scripts (safe on any host; full suite runs in CI or a disposable Windows Sandbox/VM)
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/test-delivery.ps1 -CheckStaticOnly

# 3. Local candidate build (6-platform binaries + checksums + manifest into dist/)
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/build-release.ps1 -Phase all -Version v0.0.0-dev
```

- **Adding a new AI assistant**: Register component & recipe metadata in `internal/catalog/`, implement an `agent.Adapter` + `config.Writer` under `internal/agents/<name>/` (keeping config writes 100% offline verbatim and obeying the AST import boundaries in `internal/arch_boundary_test.go`), wire it in `cmd/agent-onboard/`, and add co-located subpackage tests.
- **Public releases are stable-only**: Tagged releases accept strict `vX.Y.Z` only; candidate builds (`vX.Y.Z-dev`) are strictly for internal verification and never published to public channels.
- **AI collaboration rules**: Follow [AGENTS.md](AGENTS.md) and `.agents/rules/*.md` (orthogonal module boundaries, zero-trace testing hygiene, and Engine anti-bloat ratchets).

## Security & Verification

- **Open-source GitHub Actions builds & mandatory SHA-256 verification**: Every stable release binary (`vX.Y.Z`) is compiled directly in public [GitHub Actions](https://github.com/dingjiai/agent-onboard/actions/workflows/release.yml) from tagged source commits with published `checksums.txt` and `manifest.json` SHA-256 digests.
- **Privacy**: This program does not transmit telemetry or personal data to any networked system unless specifically requested by the user. API keys are stored strictly on the local machine (`~/.codex/config.toml`, `~/.claude/settings.json`, `~/.gemini/antigravity-cli/.agent-onboard.env`, and the `0600` vault `<AppHome>/profiles`), and are never uploaded or logged.
- **Reporting security issues**: Please report suspected vulnerabilities via [GitHub Security Advisories](https://github.com/dingjiai/agent-onboard/security/advisories/new) (or open a minimal issue without posting secrets/exploits if private reporting is unavailable).
- **Uninstall one program at a time**: Check the location in the uninstall dialog before confirming. Removing the last assistant leaves Node.js and Git in place. Only `PATH` entries exclusive to the selected program are removed.

## FAQ & Windows Common Issues

**How do I install OpenAI Codex CLI, Claude Code, and Antigravity CLI on Windows without WSL or admin rights?**
Run `irm https://get.dingjiai.com | iex` in Windows PowerShell or double-click `agent-onboard.exe`. All managed runtimes and CLIs install strictly in user space under `%LOCALAPPDATA%\agent-onboard` and update user-level `HKCU\Environment\Path` only — no WSL and no UAC elevation required.

**How does `agent-onboard` fix the missing Git Bash error for Claude Code on Windows?**
`agent-onboard` automatically detects any existing system Git Bash; if missing, simply click the `+ Git` recommended-dependency pill on the Claude Code card in the GUI workbench (no admin rights required) to download and SHA-256 verify PortableGit into `%LOCALAPPDATA%\agent-onboard`. When launching a Claude Code terminal (`workspace` or GUI Launch), `agent-onboard` dynamically detects `bash.exe` on disk and injects `CLAUDE_CODE_GIT_BASH_PATH` strictly into the child terminal process's in-memory environment — never writing it to `~/.claude/settings.json`.

**How do I safely configure and test a third-party OpenAI / Anthropic / Gemini-compatible BaseURL and API Key?**
Saving configuration (GUI Save or `agent-onboard configure`) is **100% offline verbatim** with zero HTTP requests or URL rewriting, automatically capturing immutable `.bak` backups before writing. Clicking `⚡ Test` in the GUI or running `agent-onboard verify` performs a **pure in-memory active probe** (URL/auth detection, model discovery, minimal live dialogue check, and HTTP 402/quota diagnosis) without modifying any config files on disk.

**Is my API Key safe? Are there built-in commercial relays or telemetry?**
`agent-onboard` is MIT open-source, completely vendor-neutral, and collects zero telemetry. API keys are stored strictly on your local machine and never uploaded or logged; all downloads enforce 64-hex SHA-256 verification.

**Can I use my official ChatGPT / Claude / Google Antigravity subscription instead of a third-party API Key?**
Yes. Codex third-party credentials are physically isolated in `config.toml` without touching `auth.json`. Run `agent-onboard login` (or use the GUI) to snapshot your active API Key into the local private vault and switch to Official OAuth in `<10ms`, and switch back to your saved API Key anytime without re-entering credentials or re-logging in (`--relogin` forces a fresh sign-in after a 3.5s reachability/geo-block preflight).

**Can I remove agent-onboard and keep my assistants?**
Yes. Choose **agent-onboard** in the uninstall dialog or run `agent-onboard uninstall --target self`. This removes the installed tool and the running standalone copy, not your assistants, dependencies, configs, credentials, backups, or work. To restore a particular assistant's original config, use **Restore Initial Backup** in Settings or run, for example, `agent-onboard configure --agent codex --restore`. Do this before removing the tool if you still need it.

## License

[MIT](LICENSE) © 2026 DingJiaAI
