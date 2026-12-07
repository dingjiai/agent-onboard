# agent-onboard

> Onboard any AI coding agent in one command.

`agent-onboard` is an independent, open-source single-binary onboarding tool for people who have never opened a terminal: **no VPN, no pre-installed Node.js, no admin rights, and no English required**.

## v1 Scope (Windows)

- **Targets**: **Codex CLI** (`@openai/codex`) + **Codex App** (Windows desktop detection & shared `~/.codex` configuration, with clear Chinese manual install guidance when desktop app is not yet installed).
- **Platform**: Windows 10/11 64-bit (`amd64` / `arm64`). Architecture interfaces and CI compile checks remain cross-platform (`windows` / `macos` / `linux`).
- **Zero built-in vendors**: Bring your own API BaseURL and API Key. No vendor presets or commercial links are bundled in v1.
- **No-VPN installation**: Installs portable Node.js LTS (when missing or `< 18`) and `@openai/codex` via domestic mirrors (`npmmirror.com`) into user-owned directories (`%LOCALAPPDATA%\agent-onboard`) with user-level `PATH` only.
- **Zero surprise billing**: Default onboarding validates your API Key and auto-selects a default Codex model using free `GET /models`. Live `/responses` verification runs only when you explicitly execute `agent-onboard verify`.

## Commands

```text
agent-onboard               Default one-command onboarding wizard (doctor -> install -> configure)
agent-onboard doctor        Read-only environment diagnostics
agent-onboard install       Install portable Node.js LTS + Codex CLI via domestic mirrors
agent-onboard configure     Configure or restore Codex settings (--restore, --auth-mode, --model)
agent-onboard verify        Explicitly send a minimal /responses probe (small token cost)
agent-onboard uninstall     Restore Codex backups and remove managed Node/CLI & user PATH entries
agent-onboard update        Check and self-update with SHA-256 verification
agent-onboard version       Print version information
```

## Security & Trust Principles

- **Secrets never enter CLI arguments, logs, or shell history**: API Keys are read via hidden terminal input (echo disabled) or `AGENT_ONBOARD_API_KEY`.
- **Backup before write**: Existing `~/.codex/config.toml` (and `auth.json`) are backed up prior to first modification, preserving user comments and unrelated sections, with SHA-256 tamper protection on restore.
- **Checksum before run**: Downloads verify SHA-256 before extraction or execution.
- **No admin rights**: Everything lives under user directories and `HKCU\Environment`.
- **Windows code signing gate**: Public v1 release is gated on Windows code signing to prevent SmartScreen warnings.

## Development & Testing

All local tests run in isolated temporary directories (`t.TempDir()`) with mock HTTP servers and mock PATH stores, never touching the host's `~/.codex`, Node/Codex installation, or registry:

```powershell
go vet ./...
go test -v ./...
go build -o agent-onboard.exe ./cmd/agent-onboard
```

## Code signing policy

Free code signing provided by [SignPath.io](https://signpath.io), certificate by [SignPath Foundation](https://signpath.org).

- **Roles & Approval**:
  - **Authors / Committers & Reviewers**: [@dingjiai](https://github.com/dingjiai)
  - **Approvers**: [@dingjiai](https://github.com/dingjiai) (all release signing requests require manual approval; MFA is enabled on GitHub and SignPath accounts).
- **Privacy**: This program will not transfer any information to other networked systems unless specifically requested by the user or the person installing or operating it. API keys are stored strictly on the local machine (`~/.codex`) and never uploaded or logged.
- **Uninstallation**: Run `agent-onboard uninstall` at any time to restore backed-up configuration files and remove managed binaries and user-level `PATH` entries.

## License

MIT
