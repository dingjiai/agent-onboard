<div align="center">

# agent-onboard

**Onboard any AI coding agent in one command.**

English (Current) | [简体中文](README.zh-CN.md)

No VPN · No Pre-installed Node.js · No Admin Rights · Zero Built-in Vendors · Zero Surprise Billing

[Quick Start](#quick-start) · [Commands](#commands) · [Architecture](#architecture--package-layout) · [Security](#security--trust-principles) · [Verification](#security--verification) · [Releases](https://github.com/dingjiai/agent-onboard/releases) · [Issues](https://github.com/dingjiai/agent-onboard/issues)

[![Release](https://img.shields.io/github/v/release/dingjiai/agent-onboard?include_prereleases&label=Release&style=flat-square&color=0078D4)](https://github.com/dingjiai/agent-onboard/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/dingjiai/agent-onboard/ci.yml?branch=main&label=CI&style=flat-square)](https://github.com/dingjiai/agent-onboard/actions/workflows/ci.yml)
[![Platform](https://img.shields.io/badge/Platform-Windows%2010%2F11%20%7C%20amd64%20%C2%B7%20arm64-2b3137?style=flat-square)](#v1-scope-windows)
[![Go](https://img.shields.io/github/go-mod/go-version/dingjiai/agent-onboard?label=Go&style=flat-square&color=00ADD8)](go.mod)
[![License](https://img.shields.io/github/license/dingjiai/agent-onboard?label=License&style=flat-square&color=blue)](LICENSE)

</div>

---

`agent-onboard` is an independent, open-source single-binary onboarding tool for people who have never opened a terminal: **no VPN, no pre-installed Node.js, no admin rights, and no English required**.

## Highlights

| Capability | What `agent-onboard` Does |
| --- | --- |
| **One-command wizard** | Runs diagnostics (`doctor`), installs missing runtimes (`install`), and configures **Codex CLI** or **Claude Code** (`configure`) in a guided Chinese interactive flow. |
| **No-VPN installation** | Fetches portable Node.js LTS (when missing or `< 18`, shared across agents) and `@openai/codex` / `@anthropic-ai/claude-code` with automatic domestic mirror failover (`npmmirror.com`, etc.) and smart WinINET system proxy / dead-proxy direct fallback. |
| **Zero admin rights** | Installs exclusively under `%LOCALAPPDATA%\agent-onboard` and updates user-level `HKCU\Environment\Path` only. |
| **Vendor-neutral** | Bring your own API BaseURL and API Key — no commercial vendor presets or affiliate links are bundled. |
| **Zero surprise billing** | Default onboarding validates your API Key using zero-cost protocol-native endpoints — free `GET /models` (`Bearer`) for **Codex CLI** (with automatic model selection) and free `POST /v1/messages/count_tokens` (`x-api-key`) for **Claude Code**. Live dialogue probes run only when you explicitly invoke `agent-onboard verify`. |
| **Safe backup & zero-trace uninstall** | Backs up `~/.codex/config.toml` & `auth.json` or `~/.claude/settings.json` & `~/.claude.json` before first write (lossless TOML AST & surgical JSON patching preserving comments, BOM/CRLF, and unrelated sections, hardened with Windows NTFS Protected DACLs and scoped Manifest v2 SHA-256 tamper checks), supporting single-agent `--agent codex\|claude` uninstall (retaining shared Node while referenced) and full zero-trace `--all` teardown. |

## v1 Scope (Windows)

- **Targets**:
  - **Codex CLI** (`@openai/codex`) + **Codex App** (Windows desktop detection & shared `~/.codex` configuration, manual install guidance when absent, and set-if-absent admin-free `unelevated` Windows sandbox default).
  - **Claude Code** (`@anthropic-ai/claude-code`): configures `ANTHROPIC_BASE_URL`, `ANTHROPIC_API_KEY` (`x-api-key` auth), and `ANTHROPIC_MODEL` / `model` in `~/.claude/settings.json` (or `$CLAUDE_CONFIG_DIR/settings.json`), warns on conflicting legacy `ANTHROPIC_AUTH_TOKEN` entries, sets `hasCompletedOnboarding=true` in `~/.claude.json` if absent to skip first-run English onboarding, and checks the Windows Git Bash prerequisite with clear install guidance.
- **Platform**: Windows 10/11 64-bit (`amd64` / `arm64`). Architecture interfaces and CI compile checks remain cross-platform (`windows` / `macos` / `linux`).
- **Zero built-in vendors**: Bring your own API BaseURL and API Key. No vendor presets or commercial links are bundled.

## Quick Start

### Option 1: PowerShell One-Liner (Recommended)

Open PowerShell and run:

```powershell
irm https://get.dingjiai.com | iex
```

Opening `https://get.dingjiai.com` in a browser renders a clean installation guide, while piping it in PowerShell executes the verified bootstrap script directly.

**Direct `.ps1` script fallback** (for proxies or environments that prefer a raw script URL):

```powershell
irm https://get.dingjiai.com/install.ps1 | iex
```

**Parameterized / unattended invocation** (pass flags directly to `agent-onboard` while keeping secrets in environment variables):

```powershell
$env:AGENT_ONBOARD_API_KEY = "sk-..."
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) --yes --base-url https://api.example.com/v1
# For unattended Claude Code onboarding, pass --agent claude:
& ([ScriptBlock]::Create((irm https://get.dingjiai.com))) --agent claude --yes --base-url https://api.anthropic.example.com
```

*(Using `https://get.dingjiai.com/install.ps1` works identically.)*

**DNS-over-HTTPS (DoH) fallback** (Windows 11 / `curl 7.62+`, if your local DNS cannot resolve `get.dingjiai.com`):

```powershell
curl.exe -fsSL --doh-url https://1.1.1.1/dns-query https://get.dingjiai.com/install.ps1 | Out-String | iex
```

*(Note: older Windows 10 builds ship `curl 7.55.1`, which does not support `--doh-url`; use the GitHub Releases `.zip` download in Option 2 below instead.)*

### Option 2: Direct `.zip` Archive or `.exe` Download

1. Download the latest Windows release archive (`agent-onboard_<version>_windows_<arch>.zip`, containing `agent-onboard.exe`, `LICENSE`, and `README*`) or the standalone `.exe` binary (`amd64` or `arm64`) from [GitHub Releases](https://github.com/dingjiai/agent-onboard/releases).
2. If you downloaded the `.zip` archive, extract it to a regular folder first, then double-click `agent-onboard.exe` or run it in PowerShell:

```powershell
.\agent-onboard.exe
```

3. Follow the interactive prompts to pick an AI agent (**Codex CLI** or **Claude Code**), complete environment checks, install portable Node.js LTS + the agent CLI, and write local configuration.

> [!TIP]
> For unattended / scripted runs, pass your API key through the `AGENT_ONBOARD_API_KEY` environment variable. Plaintext CLI flags such as `-k` or `--api-key` are intentionally rejected to keep secrets out of shell history and process lists.

> [!NOTE]
> **Windows SmartScreen & Antivirus**: Community releases are currently unsigned while code signing is pending, so Windows SmartScreen may show a warning (**More info** → **Run anyway**) or third-party antivirus heuristics may flag the binary. You can also download the `.zip` archive from GitHub Releases, verify the SHA-256 against `checksums.txt`, and if quarantined, add `%LOCALAPPDATA%\agent-onboard\bin` to your antivirus allowlist/exclusions.

## Commands

| Command | Description |
| --- | --- |
| `agent-onboard [--agent codex\|claude]` | Default one-command onboarding wizard (interactive agent picker for Codex CLI / Claude Code; runs `doctor` → `install` → `configure`; also accepts `--base-url`, `--model`, `--yes`, `--restore`, `--force`, or `AGENT_ONBOARD_AGENT`) |
| `agent-onboard doctor [--agent codex\|claude]` | Read-only environment diagnostics (OS, arch, proxy, clock skew, disk, mirrors, Node.js, Codex CLI/App, and Claude Code; pass `--agent` to scope checks to a single agent) |
| `agent-onboard doctor --json [--agent codex\|claude]` | Output structured, secret-free JSON diagnostics (`schema_version: 1`) for automated troubleshooting and issue reports |
| `agent-onboard doctor --bundle [--bundle-out <path>]` | Export a scrubbed, secret-free diagnostic `.zip` bundle via `internal/redact` (saved to Desktop by default; use `--bundle-out <path>` for a custom path) |
| `agent-onboard install [--agent codex\|claude]` | Install portable Node.js LTS + target agent CLI via domestic mirrors with automatic failover and idempotent shim/PATH repair into user directories |
| `agent-onboard configure [--agent codex\|claude]` | Configure or restore target agent settings (`--base-url <URL>`, `--model <ID>`, `--yes`, `--restore`, `--force`) |
| `agent-onboard verify [--agent codex\|claude]` | Explicitly send a minimal live probe (OpenAI `/responses` or Anthropic `/v1/messages`, small normal token cost) |
| `agent-onboard uninstall [--agent codex\|claude \| --all]` | Restore backups and remove managed runtimes/CLIs & user `PATH` entries; use `--agent codex\|claude` for single-agent uninstall (retaining shared Node while referenced) or `--all` for full zero-trace teardown (`--yes`, `--force`) |
| `agent-onboard update` | Check and self-update with strict SemVer 2.0.0 anti-downgrade, per-hop HTTPS redirect verification, and SHA-256 verification (`--check`, `--manifest <URL>`) |
| `agent-onboard version` | Print version, commit, and build date |

## Security & Trust Principles

- **Secrets never enter CLI arguments, logs, or shell history**: Plaintext CLI secret flags (`-k`, `--api-key`, `--apikey`, `--token`, etc.) and embedded `user:pass@` BaseURL credentials are rejected upfront. API Keys are read via hidden terminal input (echo disabled) or `AGENT_ONBOARD_API_KEY`, and public-internet plaintext `http://` gateways trigger an explicit cleartext-transmission guard.
- **Scoped Manifest v2 backups & NTFS Protected DACL isolation**: Existing `~/.codex/config.toml` & `auth.json` or `~/.claude/settings.json` & `~/.claude.json` are backed up prior to first modification (with crash-safe backup preservation and Windows NTFS Protected DACL isolation), preserving user comments and unrelated sections via lossless TOML AST byte-span and surgical JSON patching with scoped SHA-256 tamper protection on restore (zero plaintext secrets or raw absolute target paths in new manifests).
- **Unified diagnostic redaction (`internal/redact`)**: Diagnostic logs (`logs/run-*.jsonl`), terminal errors, and `doctor --bundle` `.zip` archives scrub credentials, proxy userinfo, and local path PII (`<APPHOME>`, `<HOME>`, `<TEMP>`, including 8.3 short paths) through a single zero-dependency redaction engine.
- **Checksum, SemVer 2.0.0 & redirect verification before run**: Node.js archives, `scripts/install.ps1`, and `agent-onboard update` validate 64-hex SHA-256 digests before extraction or execution, enforce strict SemVer 2.0.0 anti-downgrade rules, and validate every HTTP redirect hop against `https://` → `http://` downgrade.
- **No admin rights**: Embedded `asInvoker` manifest; everything lives under `%LOCALAPPDATA%\agent-onboard` (fenced by `EnsureStrictDescendant` symlink/junction containment) and user-level `HKCU\Environment\Path`.
- **Transparent open-source builds**: All release binaries are built directly in public GitHub Actions workflows with published `checksums.txt` and `manifest.json` SHA-256 digests, plus compile-time support for Win32 `WinVerifyTrust` Authenticode signer verification once a code signing certificate is provisioned.

For vulnerability reporting and full security architecture details, see [SECURITY.md](SECURITY.md).

## Architecture & Package Layout

`agent-onboard` follows a strict layered, acyclic Go package layout (pinned to 3 direct dependencies in `go.mod`):

```text
cmd/agent-onboard/         Composition root, console/signal lifecycle, post-pause self-delete hook, Registry wiring
internal/
  cli/                     Single-pass CLI parser -> Invocation, secret-flag/echo guards, subcommand dispatch
  engine/                  Multi-agent workflow orchestration (doctor/install/configure/verify/uninstall/update/menu)
  agent/                   8-method Adapter contract, declarative Meta, and agent Registry
  agents/{codex,claude}/   Symmetric agent implementations (defaults, config writers, model selectors, companions)
  selfupdate/              Zero-dep strict SemVer 2.0.0, per-hop HTTPS redirect policy, optional WinVerifyTrust check
  config/                  Standard encoding/json & stable go-toml/v2 merge, immutable .bak backup, atomic commit
  install/                 Portable Node.js LTS, npm mirror failover, shim/PATH manager, zero-trace uninstaller
  detect/                  Agent-agnostic read-only OS, proxy, clock, mirror, and archive-preview diagnostics
  provider/ & verify/      BaseURL transport classification, free GET /models & count_tokens checks, live probes
  diagbundle/              Symlink-fenced, credential- & PII-scrubbed diagnostic .zip bundle exporter
  download/ & netutil/     Resumable SHA-256 HTTP fetcher, quota-guarded ZIP extractor, WinINET & net/netip NO_PROXY
  cmdutil/ & state/        Win32 JobObject / Unix pgid process-tree runner, reference-counted v2 state store
  ui/, fsutil/, redact/    Chinese terminal UX & UserError, atomic writes/NTFS DACL/locks/containment, unified redaction
scripts/, web/, winres/    Bootstrap install.ps1, release/web/R2 builders, Cloudflare Worker router, test-delivery.ps1, vm-e2e.ps1, PE winres
```

## Development & Testing

All local Go unit tests and PowerShell delivery tests run inside isolated temporary directories (`t.TempDir()`, `httptest.NewServer`, and hermetic sandbox temp folders), never touching the host's `~/.codex`, `~/.claude`, `~/.claude.json`, `%LOCALAPPDATA%\agent-onboard`, Node/agent installations, or `HKCU\Environment\Path`:

```powershell
gofmt -l .
go vet ./...
go test -count=1 ./...

# Run the 10-suite hermetic delivery, bootstrap (FullLanguage + ConstrainedLanguage),
# R2 secret-atomicity, release packaging, and Worker User-Agent routing verification suite:
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/test-delivery.ps1
# Optional: also verify under PowerShell 7+ (pwsh)
pwsh -NoProfile -File scripts/test-delivery.ps1
```

Interested in contributing? Please read [CONTRIBUTING.md](CONTRIBUTING.md) and our [Code of Conduct](CODE_OF_CONDUCT.md).

## Security & Verification

- **Open-source GitHub Actions builds & mandatory SHA-256 verification**: Every release binary is compiled directly in public [GitHub Actions](https://github.com/dingjiai/agent-onboard/actions/workflows/release.yml) from tagged source commits. Both the PowerShell bootstrap script and `agent-onboard update` enforce strict SemVer 2.0.0 anti-downgrade checks, per-hop HTTPS redirect verification, and SHA-256 verification against `manifest.json`, and you can manually verify downloads against `checksums.txt` in each GitHub Release.
- **Code signing & Windows SmartScreen status**: Official signed builds support compile-time `ExpectedSignerSubject` stamping for Win32 `WinVerifyTrust` Authenticode verification during self-updates. Community releases are currently **unsigned** while certificate provisioning is pending, so Windows Defender SmartScreen may display an "Unknown publisher" warning when launching `agent-onboard.exe` — choose **More info** → **Run anyway**, or download and extract the `.zip` archive from GitHub Releases and verify its SHA-256 hash first.
- **Privacy**: This program does not transmit telemetry or personal data to any networked system unless specifically requested by the user. API keys are stored strictly on the local machine (`~/.codex` / `~/.claude`) and are never uploaded or logged.
- **Zero-trace uninstallation**: Run `agent-onboard uninstall --agent codex` / `--agent claude` for a single agent (preserving shared Node.js while referenced by another agent) or `agent-onboard uninstall --all` for full zero-trace teardown — restoring backed-up configuration files, cleaning user-level `PATH` entries, and removing managed binaries cleanly (including Explorer double-click deferred self-delete after confirmation exit).

## License

[MIT](LICENSE) © 2026 DingJiaAI
