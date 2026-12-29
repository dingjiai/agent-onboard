<div align="center">

<img src=".github/assets/logo-badge-dark.svg" alt="agent-onboard" width="76" height="76">

# agent-onboard

**Open-source, single-binary installer, configurator, and API protocol auditor for AI coding agents**

[简体中文](README.md) | English · [Website](https://get.dingjiai.com) · [Quick Start](#quick-start) · [Supported Agents](#supported-agents--platforms) · [CLI Reference](#cli-reference) · [FAQ](#faq)

[![Release](https://img.shields.io/github/v/release/dingjiai/agent-onboard?label=Release&style=flat-square&color=0078D4)](https://github.com/dingjiai/agent-onboard/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/dingjiai/agent-onboard/ci.yml?branch=main&label=CI&style=flat-square)](https://github.com/dingjiai/agent-onboard/actions/workflows/ci.yml)
[![Platform](https://img.shields.io/badge/Platform-Windows%2010%2F11%20%C2%B7%20macOS%20%C2%B7%20Linux%20%7C%20amd64%20%C2%B7%20arm64-2b3137?style=flat-square)](#supported-agents--platforms)
[![Go](https://img.shields.io/github/go-mod/go-version/dingjiai/agent-onboard?label=Go&style=flat-square&color=00ADD8)](go.mod)
[![License](https://img.shields.io/github/license/dingjiai/agent-onboard?label=License&style=flat-square&color=blue)](LICENSE)

</div>

`agent-onboard` installs, configures, verifies, updates, and cleanly uninstalls **OpenAI Codex (CLI & Desktop App)**, **Anthropic Claude Code**, and **Google Antigravity CLI** across **Windows, macOS, and Linux (`amd64` / `arm64`)**.

It requires **no WSL, no admin rights, and no pre-installed Node.js**, with built-in multi-mirror racing for portable runtimes. Double-click on Windows for the native GUI workbench, or run a single command in any terminal for the interactive CLI. **Zero background daemons, zero local proxy interception, zero telemetry, and zero bundled commercial relays** — set up your environment and close it, or uninstall `agent-onboard` itself while keeping everything you installed.

<table align="center">
  <tr>
    <td align="center" width="44%">
      <img src=".github/assets/gui-codex.png" alt="agent-onboard Windows GUI workbench preview" width="310"><br>
      <sub><b>Windows GUI Workbench</b> (Desktop App / CLI toggle · Official OAuth &amp; API Key)</sub>
    </td>
    <td align="center" width="56%">
      <img src=".github/assets/cli-menu.png" alt="agent-onboard cross-platform terminal menu preview" width="430"><br>
      <sub><b>Cross-Platform CLI Menu</b> (Windows / macOS / Linux · rootless one-liner)</sub>
    </td>
  </tr>
</table>
<p align="center"><sub>Previews are rendered with synthetic redacted demo data (no real paths, domains, or keys).</sub></p>

---

## Quick Start

**Windows (PowerShell one-liner — verifies SHA-256 and opens the GUI workbench)**:

```powershell
irm https://get.dingjiai.com | iex
```

**macOS & Linux (rootless — verifies SHA-256, installs to user space, and opens the CLI menu)**:

```sh
curl --proto =https --proto-redir =https -fsSL https://get.dingjiai.com/install.sh | sh
```

**Standalone binaries**: Download `agent-onboard.exe` / `.zip` (Windows `x64` / `arm64`), `agent-onboard-darwin-*` (Apple Silicon / Intel), or `agent-onboard-linux-*` from [GitHub Releases](https://github.com/dingjiai/agent-onboard/releases) and verify SHA-256 digests against `checksums.txt`.

<details>
<summary>Script inspection, DNS-over-HTTPS (DoH) fallback &amp; unattended CI examples</summary>

- **Inspect bootstrap scripts first**: View [`https://get.dingjiai.com/install.ps1`](https://get.dingjiai.com/install.ps1), [`https://get.dingjiai.com/install.sh`](https://get.dingjiai.com/install.sh), or [`scripts/install.ps1`](scripts/install.ps1) and [`scripts/install.sh`](scripts/install.sh) in this repository.
- **Windows DoH fallback when DNS is blocked (Windows 11 / `curl 7.62+`)**:
  ```powershell
  curl.exe --proto =https --proto-redir =https -fsSL --doh-url https://1.1.1.1/dns-query https://get.dingjiai.com/install.ps1 | Out-String | iex
  ```
- **Unattended install & offline configure** (pass secrets strictly via `AGENT_ONBOARD_API_KEY`; plaintext `-k` / `--api-key` CLI flags are rejected; on macOS / Linux pass `sh -s -- --no-launch` or set `AGENT_ONBOARD_NO_LAUNCH=1` to skip launching the interactive menu):
  ```powershell
  $env:AGENT_ONBOARD_API_KEY = "sk-..."
  & ([ScriptBlock]::Create((irm https://get.dingjiai.com))) install --target codex
  & ([ScriptBlock]::Create((irm https://get.dingjiai.com))) configure --target codex --yes --base-url https://api.example.com/v1
  ```

</details>

---

## Supported Agents & Platforms

| Target (`target_id`) | Client | Required Runtime | Supported Platforms | Config & Auth Notes |
| --- | --- | --- | --- | --- |
| `codex-cli` | OpenAI Codex CLI (`@openai/codex`) | Node.js `>=18` | Windows / macOS / Linux | Isolates third-party keys in `~/.codex/config.toml` (untouched `auth.json`); Official OAuth / `--device-auth` & `<10ms` switching |
| `codex-app` | OpenAI Codex Desktop App | None | Windows 10/11 · macOS Apple Silicon (`arm64`, 13+) | 4-tier admin-free Store/MSIX on Windows; rootless `~/Applications/Codex.app` with Apple Developer ID `codesign` pinning on macOS; shares `~/.codex` |
| `claude-cli` | Anthropic Claude Code (`@anthropic-ai/claude-code`) | Node.js `>=22` | Windows / macOS / Linux | Lossless merge into `~/.claude/settings.json` & `~/.claude.json`; `x-api-key` / `Bearer` dual-auth & Opus / Sonnet / Haiku slot mapping |
| `antigravity-cli` | Google Antigravity CLI (`agy`) | **None (zero Node.js)** | Windows / macOS / Linux | Native single binary (SHA-512 verified); writes `~/.gemini/config/config.json` (mode `0600` on macOS/Linux, shared with Desktop, zero shell RC edits); Gemini dual-auth probing |

On Windows, portable **Git for Windows / Git Bash** (`git`), **PowerShell 7** (`pwsh`), and **Windows Terminal** (`wt`) can also be managed independently on demand.

---

## Key Capabilities

- **Clean user-space runtime management**: Managed runtimes install strictly under user directories (`%LOCALAPPDATA%\agent-onboard` on Windows, `~/Library/Application Support/agent-onboard` on macOS, `~/.config/agent-onboard` on Linux) and touch user-level `PATH` only (via removable `# >>> agent-onboard >>>` shell fences on Unix). Compatible existing Node.js is reused automatically, and external CLIs are never silently hijacked. Handles common platform blockers out of the box: injects `CLAUDE_CODE_GIT_BASH_PATH` **strictly in child-process memory** on Windows Claude Code launch (never hardcoded in `settings.json`), recovers automatically from dead Windows WinINET system proxies after closing a VPN, resumes interrupted downloads, and cleans temporary caches after installation.
- **`<10ms` lossless switching between Official OAuth & API Keys**: Switching to Official sign-in snapshots your active API key into the `profiles/` local vault inside that user directory (mode `0600` on macOS/Linux) for instant round-trip switching without re-logging in or re-entering keys. Includes a 3.5s pre-login reachability/geo-block check, read-only registry/env conflict alerts, and non-destructive "set-if-absent" presets (preserving hooks/plugins and rescuing malformed files to `.corrupt`).
- **Offline verbatim save vs. 7-check in-memory protocol audit**: Saving (`configure` / GUI Save) is **100% offline verbatim** with atomic multi-file commits and zero HTTP requests. Active probing (`verify` / `⚡ Test`) and the GUI **7-check protocol audit** run **purely in memory** with zero disk writes — testing cold DNS/TCP/TLS handshake, 5x concurrency throttling, silent prompt injection / input token inflation, System + native Tool Call, Vision PNG input, genuine vs. buffered SSE streaming, and true TTFT + live **Pelican-on-a-Bicycle SVG** generation in a zero-script isolated canvas (with one-click redacted report copy).
- **Verify-first security & single-item uninstall**: Enforces SHA-256 / SHA-512 / Apple `codesign` verification, strict SemVer 2.0.0 anti-downgrade, and anti-HTTPS-downgrade redirects, while automatically masking secrets in logs and `doctor --json`. Uninstalls verify the exact binary path and impact of a single target — including `agent-onboard uninstall --target self` to remove only `agent-onboard`.

<details>
<summary>Preview the 7-check protocol audit &amp; Pelican SVG sandbox UI</summary>

<p align="center">
  <img src=".github/assets/gui-audit.png" alt="agent-onboard 7-check protocol audit and Pelican SVG sandbox preview" width="720"><br>
  <sub>7-check protocol audit UI (left Pelican SVG is an illustrative demo; live runs render real model output)</sub>
</p>

</details>

---

## CLI Reference

| Command | Description |
| --- | --- |
| `agent-onboard` | Launches the native WebView2 GUI workbench on Windows (automatic Edge `--app` fallback), or the bilingual CLI menu in terminals (`--cli` forces CLI) |
| `agent-onboard gui` | Explicitly launch the local loopback Web GUI workbench (Windows) |
| `agent-onboard doctor [--json] [--target <id>]` | Read-only environment diagnostics (OS, proxy, clock, mirrors, Node.js & assistants; `--json` outputs redacted JSON; on `doctor` / `install` / `login` / `configure` / `verify`, `--target` also accepts `--agent` and `codex\|claude\|agy` shorthands) |
| `agent-onboard install [--target <id>]` | Install target and required runtimes (`--version <ver>` installs a specific historical npm CLI version) with zero user config writes |
| `agent-onboard login [--target <id>]` | Switch to an existing local Official OAuth session in `<10ms` (snapshotting active API keys), or run a 3.5s preflight and launch sign-in (`--relogin`, `--device-auth`, `--prepare-only`) |
| `agent-onboard configure [--target <id>]` | Save API Key config 100% offline verbatim (`--base-url`, `--model`, `--auth-mode <x_api_key\|bearer>`, `--yes`) |
| `agent-onboard verify [--target <id>]` | Pure in-memory probe: URL/dual-auth detection, model discovery, minimal live reply & HTTP 402/quota diagnosis (`--base-url`, `--model`, `--auth-mode`; `--allow-insecure-http` explicitly permits plaintext HTTP in controlled test setups only) |
| `agent-onboard uninstall --target <id> [--yes]` | Remove a single confirmed program (dedicated `--target` scope: `codex-cli`, `codex-app`, `claude-cli`, `antigravity-cli`, `node`, `git`, `pwsh`, `wt`, or `self`; or mutually exclusive `--agent` for assistants only) |
| `agent-onboard update [--check] [--manifest <URL>]` | Self-update with strict SemVer 2.0.0 anti-downgrade and SHA-256 verification |
| `agent-onboard version` | Print version, Git commit, and build date |

---

## FAQ

<details>
<summary><strong>1. How does it differ from CC Switch? Can I use both?</strong></summary>

They solve complementary stages. [`CC Switch`](https://github.com/farion1231/cc-switch) is a **daily multi-provider control plane** (tray app, local cross-protocol proxy routing, hot-switching across dozens of provider presets, and unified MCP / Skills / Prompts management) assuming clients are already installed. `agent-onboard` focuses on **zero-to-one environment installation & relay verification** (admin-free Node / Git Bash / Win & macOS Codex App setup, mirror racing, dead-proxy recovery, and 7-check read-only protocol audits) with zero daemon, zero proxy, and zero built-in vendors. You can install everything cleanly with `agent-onboard`, pair it with `CC Switch` daily, or run `agent-onboard uninstall --target self` anytime.

</details>

<details>
<summary><strong>2. Can it get my Claude / ChatGPT / Google account banned or leak my API Key?</strong></summary>

`agent-onboard` introduces no third-party proxy ban risk — it installs official clients and writes standard local config files without extracting OAuth tokens, proxying assistant traffic, or bundling shared pools (account safety still depends on your own IP, payment method, and official Terms of Service). It is MIT open-source with zero telemetry and zero commercial relays; API keys stay strictly on your local disk with automatic redaction in logs.

</details>

<details>
<summary><strong>3. Why does Windows SmartScreen show "Unknown publisher"?</strong></summary>

Community releases are currently unsigned, so new builds can trigger SmartScreen warnings (**More info** → **Run anyway**) before building download reputation. Every stable tag is built via public [GitHub Actions runs](https://github.com/dingjiai/agent-onboard/actions/workflows/release.yml) — download only from `github.com/dingjiai/agent-onboard/releases` or `get.dingjiai.com`, verify SHA-256 against `checksums.txt`, or build from source with Go 1.23+.

</details>

<details>
<summary><strong>4. Do I need WSL or a VPN? How does it fix Claude Code's missing Git Bash error on Windows?</strong></summary>

No WSL and no admin rights are needed. Runtime downloads (`node`, `npm`, `git`, `pwsh`) race global and China-accessible mirrors automatically and usually work without a VPN; **Antigravity CLI downloads, Official OAuth sign-in, and geo-blocked APIs** still require a compliant network. If Git Bash is missing on Windows, click `+ Git` on the Claude Code card to install SHA-256 verified PortableGit in user space — GUI launches inject `CLAUDE_CODE_GIT_BASH_PATH` in memory only.

</details>

<details>
<summary><strong>5. Why does a third-party relay pass a "hello" test but fail during real coding?</strong></summary>

Misconfigured relays often buffer fake SSE streams, strip system prompts, break native tool calling, reject images, queue concurrent requests, or inject hidden prefixes that inflate input tokens. Click `⚡ Test` and then **Inspect More Details** in the Windows GUI to run the read-only 7-check protocol audit and copy a redacted diagnostic report.

</details>

---

## Build, Security & Acknowledgements

- **Build from source**: Requires **Go 1.23+** (only 4 direct dependencies in [`go.mod`](go.mod)); run `go vet ./...` and `go test -race -count=1 ./...`. See [CONTRIBUTING.md](CONTRIBUTING.md) for architecture boundaries, test hygiene, and release gates.
- **Security**: Report vulnerabilities privately via [GitHub Security Advisories](https://github.com/dingjiai/agent-onboard/security/advisories/new) — never post real credentials in public issues.
- **Acknowledgements**: Thanks to the [LINUX DO](https://linux.do/) community, [CC Switch](https://github.com/farion1231/cc-switch), [`go-webview2`](https://github.com/wailsapp/go-webview2), [`go-toml/v2`](https://github.com/pelletier/go-toml), [`basecoat`](https://basecoatui.com/), and [Simon Willison](https://simonwillison.net/)'s Pelican-on-a-Bicycle SVG benchmark. OpenAI Codex, Anthropic Claude Code, Google Antigravity, and managed runtimes belong to their respective maintainers. Licensed under [MIT](LICENSE) (© 2026 DingJiaAI).
