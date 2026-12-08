<div align="center">

# agent-onboard

**Onboard any AI coding agent in one command.**

English (Current) | [简体中文](README.zh-CN.md)

No VPN · No Pre-installed Node.js · No Admin Rights · Zero Built-in Vendors · Zero Surprise Billing

[Quick Start](#quick-start) · [Commands](#commands) · [Security](#security--trust-principles) · [Verification](#security--verification) · [Releases](https://github.com/dingjiai/agent-onboard/releases) · [Issues](https://github.com/dingjiai/agent-onboard/issues)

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
| **Zero surprise billing** | Default onboarding validates your API Key and auto-selects a default model using free `GET /models`. Live dialogue probes run only when you explicitly invoke `agent-onboard verify`. |
| **Safe backup & surgical uninstall** | Backs up `~/.codex/config.toml` & `auth.json` or `~/.claude/settings.json` & `~/.claude.json` before first write (preserving comments and unrelated sections), supporting single-agent `--agent` uninstall (keeping shared Node while referenced) and full zero-trace `--all` uninstall. |

## v1 Scope (Windows)

- **Targets**:
  - **Codex CLI** (`@openai/codex`) + **Codex App** (Windows desktop detection & shared `~/.codex` configuration, manual install guidance when absent, and set-if-absent admin-free `unelevated` Windows sandbox default).
  - **Claude Code** (`@anthropic-ai/claude-code`): manages `~/.claude/settings.json` and `~/.claude.json` (auto-skips first-run English onboarding, supports Bearer / `x-api-key` auth, and checks Windows Git Bash prerequisite with clear guidance).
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
| `agent-onboard` | Default one-command onboarding wizard (interactive agent picker for Codex CLI / Claude Code; runs `doctor` → `install` → `configure`; supports `--agent codex\|claude` or `AGENT_ONBOARD_AGENT`) |
| `agent-onboard doctor` | Read-only environment diagnostics (OS, arch, disk, mirrors, Node.js, Codex CLI/App, and Claude Code) |
| `agent-onboard doctor --json` | Output structured, secret-free JSON diagnostics for automated troubleshooting and issue reports |
| `agent-onboard doctor --bundle` | Export a scrubbed, secret-free diagnostic `.zip` bundle (saved to Desktop by default; use `--bundle-out <path>` to choose a custom path) |
| `agent-onboard install [--agent codex\|claude]` | Install portable Node.js LTS + target agent CLI via domestic mirrors with automatic failover into user directories |
| `agent-onboard configure [--agent codex\|claude]` | Configure or restore target agent settings (`--restore`, `--model`, `--yes`) |
| `agent-onboard verify [--agent codex\|claude]` | Explicitly send a minimal live probe (OpenAI `/responses` or Anthropic `/v1/messages`, small normal token cost) |
| `agent-onboard uninstall [--agent <id> \| --all]` | Restore backups and remove managed runtimes/CLIs & user `PATH` entries; use `--agent` for single-agent uninstall (retaining shared Node if still used) or `--all` for full zero-trace teardown (`--yes`, `--force`) |
| `agent-onboard update` | Check and self-update with SHA-256 verification (`--check`, `--manifest <URL>`) |
| `agent-onboard version` | Print version, commit, and build date |

## Security & Trust Principles

- **Secrets never enter CLI arguments, logs, or shell history**: API Keys are read via hidden terminal input (echo disabled) or `AGENT_ONBOARD_API_KEY`.
- **Backup before write**: Existing `~/.codex/config.toml` & `auth.json` or `~/.claude/settings.json` & `~/.claude.json` are backed up prior to first modification, preserving user comments and unrelated sections, with field-level SHA-256 tamper protection on restore (zero plaintext secrets in manifests).
- **Checksum before run**: Downloads verify SHA-256 before extraction or execution.
- **No admin rights**: Everything lives under user directories and `HKCU\Environment`.
- **Transparent open-source builds**: All release binaries are built directly in public GitHub Actions workflows with published `checksums.txt` and `manifest.json` SHA-256 digests (Windows Authenticode signing will be enabled automatically once a code signing certificate is provisioned).

For vulnerability reporting and full security details, see [SECURITY.md](SECURITY.md).

## Development & Testing

All local tests run in isolated temporary directories (`t.TempDir()`) with mock HTTP servers and mock PATH stores, never touching the host's `~/.codex`, `~/.claude`, `~/.claude.json`, Node/agent installations, or registry:

```powershell
go vet ./...
go test -v ./...
go build -o agent-onboard.exe ./cmd/agent-onboard
```

Interested in contributing? Please read [CONTRIBUTING.md](CONTRIBUTING.md) and our [Code of Conduct](CODE_OF_CONDUCT.md).

## Security & Verification

- **Open-source GitHub Actions builds & mandatory SHA-256 verification**: Every release binary is compiled directly in public [GitHub Actions](https://github.com/dingjiai/agent-onboard/actions/workflows/release.yml) from tagged source commits. Both the PowerShell bootstrap script and `agent-onboard update` enforce SHA-256 verification against `manifest.json`, and you can manually verify downloads against `checksums.txt` in each GitHub Release.
- **Code signing & Windows SmartScreen status**: Community releases are currently **unsigned** while code signing is pending. Windows Defender SmartScreen may display an "Unknown publisher" warning when launching `agent-onboard.exe` — choose **More info** → **Run anyway**, or download and extract the `.zip` archive from GitHub Releases and verify its SHA-256 hash first.
- **Privacy**: This program does not transmit telemetry or personal data to any networked system unless specifically requested by the user. API keys are stored strictly on the local machine (`~/.codex` / `~/.claude`) and are never uploaded or logged.
- **Clean uninstallation**: Run `agent-onboard uninstall --agent <id>` for a single agent or `agent-onboard uninstall --all` at any time to restore backed-up configuration files and remove managed binaries and user-level `PATH` entries.

## License

[MIT](LICENSE) © 2026 DingJiaAI
