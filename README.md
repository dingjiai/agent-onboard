<div align="center">

<img src=".github/assets/logo-badge-dark.svg" alt="agent-onboard" width="84" height="84">

# agent-onboard

**Onboard any AI coding agent in one command.**

English (Current) | [简体中文](README.zh-CN.md)

No VPN · No Pre-installed Node.js · No Admin Rights · Zero Built-in Vendors · Zero Surprise Billing

[Website](https://get.dingjiai.com) · [Quick Start](#quick-start) · [Commands](#commands) · [FAQ](#faq--windows-common-issues) · [Architecture](#architecture--package-layout) · [Security](#security--trust-principles) · [Verification](#security--verification) · [Releases](https://github.com/dingjiai/agent-onboard/releases) · [Issues](https://github.com/dingjiai/agent-onboard/issues)

[![Release](https://img.shields.io/github/v/release/dingjiai/agent-onboard?include_prereleases&label=Release&style=flat-square&color=0078D4)](https://github.com/dingjiai/agent-onboard/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/dingjiai/agent-onboard/ci.yml?branch=main&label=CI&style=flat-square)](https://github.com/dingjiai/agent-onboard/actions/workflows/ci.yml)
[![Platform](https://img.shields.io/badge/Platform-Windows%2010%2F11%20%7C%20amd64%20%C2%B7%20arm64-2b3137?style=flat-square)](#v1-scope-windows)
[![Go](https://img.shields.io/github/go-mod/go-version/dingjiai/agent-onboard?label=Go&style=flat-square&color=00ADD8)](go.mod)
[![License](https://img.shields.io/github/license/dingjiai/agent-onboard?label=License&style=flat-square&color=blue)](LICENSE)

</div>

---

`agent-onboard` is an independent, open-source single-binary onboarding workbench for people who have never opened a terminal: **no VPN, no pre-installed Node.js, no admin rights, and no English required**.

## Highlights

| Capability | What `agent-onboard` Does |
| --- | --- |
| **Native WebView2 Workbench & Modular CLI** | Double-clicking `agent-onboard.exe` opens a frameless `540×620` native Windows WebView2 workbench (automatic Edge `--app` fallback) with read-only device & registry-conflict inspection, selective component install/update/uninstall, independent client launch, Official OAuth / API Key dual-mode auth, and in-memory two-phase connectivity diagnosis (`⚡ Test`); terminal runs open a decoupled modular menu (`0–8`, `--cli` forces CLI mode). |
| **No-VPN Installation & Baseline Decoupling** | Provisions portable Node.js LTS (auto-upgraded via package `engines.node`, shared across agents), portable Git Bash on Windows (for Claude Code), `@openai/codex`, `@anthropic-ai/claude-code`, and **Codex App** (4-tier admin-free Microsoft CDN / winget / OpenAI CDN / Store pipeline) with multi-mirror racing & ordered failover, credential-free baseline initialization on install, and smart WinINET dead-proxy direct fallback. |
| **Official OAuth Login & Lossless Dual-Auth Switching** | Physically isolates Codex third-party credentials in `config.toml` (leaving `auth.json` untouched), snapshots API keys into a local private vault (`profiles/<id>.json`) for `<10ms` zero-network switching between Official OAuth and API Key, enforces a 1.5s pre-login reachability/geo-block gate, and supports `--relogin`, `--device-auth`, and `--prepare-only`. |
| **Zero Admin Rights** | Installs exclusively under `%LOCALAPPDATA%\agent-onboard` and updates user-level `HKCU\Environment\Path` only. |
| **Vendor-Neutral** | Bring your own API BaseURL and API Key — no commercial vendor presets or affiliate links are bundled. |
| **Zero Surprise Billing & Two-Phase Diagnosis** | Default configuration validates your API Key using zero-cost probes: `GET /models` + zero-token `POST /responses` preflight for **Codex CLI**, and adaptive `x-api-key` / `Bearer` dual-auth `POST /v1/messages/count_tokens` (with zero-billing `POST /v1/messages` preflight fallback when `count_tokens` returns `404/405`) for **Claude Code**. Both GUI (`Test`) and CLI (`verify`) support unified two-phase in-memory diagnostics (model list + live dialogue check without mutating local files). |
| **Safe Backup & Granular Zero-Trace Uninstall** | Captures immutable first-touch `.bak` snapshots before modifying `~/.codex/config.toml` (`~/.codex/auth.json` is reserved exclusively for official OAuth and never modified) or `~/.claude/settings.json` & `~/.claude.json` (structured `go-toml/v2` + `encoding/json` merge with atomic rollback), supporting single-component `--target <id>` uninstall, single-agent `--agent codex\|claude` uninstall (retaining shared Node/Git while referenced), and full zero-trace `--all` teardown. |

## v1 Scope (Windows)

- **Targets**:
  - **Codex CLI** (`@openai/codex`) + **Codex App** (Windows desktop detection, 4-tier admin-free installer, shared `~/.codex` configuration, and set-if-absent admin-free `unelevated` Windows sandbox default).
  - **Claude Code** (`@anthropic-ai/claude-code`): configures `ANTHROPIC_BASE_URL`, `ANTHROPIC_API_KEY` (`x-api-key`) or `ANTHROPIC_AUTH_TOKEN` (`Bearer` relay compatibility), `ANTHROPIC_MODEL` / `model`, and managed `CLAUDE_CODE_GIT_BASH_PATH` in `~/.claude/settings.json` (or `$CLAUDE_CONFIG_DIR/settings.json`), automatically provisioning PortableGit Bash on Windows when absent and setting `hasCompletedOnboarding=true` in `~/.claude.json`.
- **Platform**: Windows 10/11 64-bit (`amd64` / `arm64`). Architecture interfaces and CI `go vet` checks remain cross-platform (`linux/amd64`, `windows/amd64`, `windows/arm64`, `darwin/arm64`).
- **Zero built-in vendors**: Bring your own API BaseURL and API Key.

## Quick Start

### Option 1: PowerShell One-Liner (Recommended)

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
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) --yes --base-url https://api.example.com/v1
# For unattended Claude Code onboarding, pass --agent claude:
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) --agent claude --yes --base-url https://api.anthropic.example.com
```

**DNS-over-HTTPS (DoH) fallback** (Windows 11 / `curl 7.62+`):

```powershell
curl.exe -fsSL --doh-url https://1.1.1.1/dns-query https://get.dingjiai.com/install.ps1 | Out-String | iex
```

### Option 2: Direct `.zip` Archive or `.exe` Download

1. Download from [GitHub Releases](https://github.com/dingjiai/agent-onboard/releases):
   - **Standard 64-bit Windows (Intel / AMD)**: `agent-onboard.exe` (or `agent-onboard-x64.zip`)
   - **ARM64 Windows (Snapdragon / ARM64)**: `agent-onboard-arm64.exe` (or `agent-onboard-arm64.zip`)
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
| `agent-onboard` | Opens the Web GUI workbench when double-clicked, or the interactive modular CLI menu in a terminal (`--cli` forces CLI; passing `--agent` / flags runs the onboarding wizard directly) |
| `agent-onboard gui` | Explicitly launch the local loopback Web GUI workbench |
| `agent-onboard doctor [--agent codex\|claude]` | Read-only environment diagnostics (OS, arch, proxy, clock skew, disk, mirrors, Node.js, Git Bash, Codex CLI/App, and Claude Code) |
| `agent-onboard doctor --json [--agent codex\|claude]` | Output structured, secret-free JSON diagnostics (`schema_version: 2`) |
| `agent-onboard doctor --bundle [--bundle-out <path>]` | Export a scrubbed, secret-free diagnostic `.zip` bundle (saved to Desktop by default) |
| `agent-onboard install [--agent codex\|claude]` | Install portable Node.js LTS, PortableGit Bash (when needed), and target agent CLI via multi-mirror racing & ordered failover, plus credential-free baseline setup |
| `agent-onboard login [--agent codex\|codex-app\|claude]` | Switch back to an existing local official OAuth session in `<10ms` (auto-saving active API Key to local vault), or verify reachability/region (1.5s) and launch official OAuth login (`--relogin` to force fresh login, `--device-auth` for Codex, `--prepare-only` to strip third-party routing only) |
| `agent-onboard configure [--agent codex\|claude]` | Configure or restore target agent API Key settings (`--base-url <URL>`, `--model <ID>`, `--yes`, `--restore`, `--force`, `--allow-insecure-http`) |
| `agent-onboard verify [--agent codex\|claude]` | Run unified two-phase connectivity diagnosis (model discovery + minimal live dialogue probe) |
| `agent-onboard workspace [--agent codex\|claude] [--client <id>]` | Launch the configured CLI workspace or desktop client (e.g., `codex-app`) |
| `agent-onboard uninstall [--target <id> \| --agent codex\|claude \| --all]` | Remove a single managed component, restore & uninstall one agent, or perform full zero-trace teardown (`--yes`, `--force`) |
| `agent-onboard update` | Check and self-update with strict SemVer 2.0.0 anti-downgrade, per-hop HTTPS redirect verification, and SHA-256 verification (`--check`, `--manifest <URL>`) |
| `agent-onboard version` | Print version, commit, and build date |

## Security & Trust Principles

- **Secrets never enter CLI arguments, logs, or shell history**: Plaintext CLI secret flags and embedded `user:pass@` BaseURL credentials are rejected upfront. Public-internet plaintext `http://` gateways require explicit confirmation.
- **Immutable first-touch `.bak` backups & atomic commit**: Existing config files are backed up prior to first modification with atomic writes, rollback on failure, and schema-versioned backup manifests.
- **Unified diagnostic redaction (`internal/redact`)**: Diagnostic logs (`logs/run-*.jsonl`), terminal errors, and `doctor --bundle` `.zip` archives scrub credentials, proxy userinfo, and local path PII (`<APPHOME>`, `<HOME>`, `<TEMP>`) through a single zero-dependency redaction engine.
- **Checksum, SemVer 2.0.0 & redirect verification before run**: Runtime archives, `scripts/install.ps1`, and `agent-onboard update` validate 64-hex SHA-256 digests before extraction or execution, enforce strict SemVer 2.0.0 anti-downgrade rules, and block `https://` → `http://` redirect downgrades.
- **No admin rights**: Embedded `asInvoker` manifest; everything lives under `%LOCALAPPDATA%\agent-onboard` (fenced by `fsutil.EnsureStrictDescendant`) and user-level `HKCU\Environment\Path`.

## Architecture & Package Layout

`agent-onboard` follows a layered, acyclic Go package layout (pinned to 4 direct dependencies in `go.mod`):

```text
cmd/agent-onboard/         Composition root, console/signal lifecycle, post-pause self-delete hook, Registry wiring
internal/
  cli/                     Single-pass CLI parser -> Invocation, secret-flag/echo guards, subcommand dispatch
  gui/                     Loopback-only authenticated native WebView2 workbench (Edge --app fallback + embedded HTML + SSE logs)
  engine/                  Multi-agent workflow orchestration (inspect/doctor/install/login/configure/verify/uninstall/update/menu)
  agent/                   Adapter contract, declarative Meta, and agent Registry
  agents/{codex,claude}/   Agent implementations (defaults, config writers, model selectors, Codex App & Git Bash detection)
  selfupdate/              Strict SemVer 2.0.0, per-hop HTTPS redirect policy, atomic self-update
  config/                  Standard encoding/json & stable go-toml/v2 merge, immutable .bak backup, atomic commit
  profile/                 Local 0600 private API Key vault (<AppHome>/profiles/<id>.json) for <10ms lossless switching
  install/                 Portable Node.js LTS, PortableGit Bash, npm mirror failover, deterministic .cmd shim, msstore Codex App installer
  detect/                  Agent-agnostic read-only OS, proxy, clock, mirror, and archive-preview diagnostics
  provider/ & verify/      BaseURL transport classification, zero-billing OpenAI/Anthropic dual-auth preflight, live probes
  diagbundle/              Allowlisted, credential- & PII-scrubbed diagnostic .zip bundle exporter
  download/ & netutil/     Resumable SHA-256 HTTP fetcher, quota-guarded ZIP extractor, local proxy sniffer, geo-block probe, WinINET & NO_PROXY
  cmdutil/ & state/        Win32 JobObject / Unix pgid process-tree runner, reference-counted v2 state store
  i18n/                    Stateless bilingual (zh-CN / en) locale auto-detection & message catalog
  ui/, fsutil/, redact/    Bilingual terminal UX & UserError, atomic writes/locks/containment, unified redaction
scripts/, web/, winres/    Bootstrap install.ps1, release/R2 builders, Cloudflare Worker router, test-delivery.ps1, PE winres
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
- **Zero-trace uninstallation**: Run `agent-onboard uninstall --target <id>` for a single managed component, `--agent codex` / `--agent claude` for a single agent, or `agent-onboard uninstall --all` for full zero-trace teardown.

## FAQ & Windows Common Issues

**How do I install OpenAI Codex CLI and Claude Code on Windows without WSL or admin rights?**
Run `irm https://get.dingjiai.com | iex` in Windows PowerShell or double-click `agent-onboard.exe`. All managed runtimes and CLIs install strictly in user space under `%LOCALAPPDATA%\agent-onboard` and update user-level `HKCU\Environment\Path` only — no WSL and no UAC elevation required.

**How does `agent-onboard` fix the missing Git Bash error for Claude Code on Windows?**
When Git for Windows is absent, `agent-onboard` automatically downloads and SHA-256 verifies PortableGit into `%LOCALAPPDATA%\agent-onboard` and writes `CLAUDE_CODE_GIT_BASH_PATH` into `~/.claude/settings.json`.

**How do I safely configure and test a third-party OpenAI / Anthropic-compatible BaseURL and API Key?**
Before modifying `~/.codex` or `~/.claude`, `agent-onboard` runs two-phase in-memory connectivity checks (`GET /models` + zero-billing `POST /responses` preflight for Codex; adaptive `x-api-key` / `Bearer` dual-auth `count_tokens` or live probe for Claude) so broken configs are never written.

**Is my API Key safe? Are there built-in commercial relays or telemetry?**
`agent-onboard` is MIT open-source, completely vendor-neutral, and collects zero telemetry. API keys are stored strictly on your local machine and never uploaded or logged; all downloads enforce 64-hex SHA-256 verification.

**Can I use my official ChatGPT / Claude subscription instead of a third-party API Key?**
Yes. Codex third-party credentials are physically isolated in `config.toml` without touching `auth.json`. Run `agent-onboard login` (or use the GUI) to snapshot your active API Key into the local private vault and switch to Official OAuth in `<10ms`, and switch back to your saved API Key anytime without re-entering credentials or re-logging in (`--relogin` forces a fresh sign-in after a 1.5s reachability/geo-block preflight).

**How do I completely uninstall and restore my original configs and PATH?**
Run `agent-onboard uninstall --all` (or `--agent codex` / `--agent claude` / `--target <id>`). Immutable first-touch `.bak` backups are restored automatically, shared portable Node.js / Git Bash runtimes are cleaned up via reference counting, and user `PATH` is reverted cleanly.

## License

[MIT](LICENSE) © 2026 DingJiaAI
