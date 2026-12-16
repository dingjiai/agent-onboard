---
trigger: always_on
---

# Architecture Decoupling & Orthogonal Boundaries (`agent-onboard`)

Every change in this repository MUST preserve strict orthogonal separation between environment inspection, package installation, local configuration, active network probing, and client launching. Never reintroduce hidden cross-module side effects or serial wizard glue.

## 1. Six Non-Negotiable Product & Architecture Iron Laws
1. **Cross-Platform Core (No Hardcoded Desktop OS Assumptions)**:
   - Windows `.exe` is only the initial desktop target; core logic (catalog, config, profile vault, provider/verify probing, redact) must remain 100% pure cross-platform with zero `golang.org/x/sys/windows` or desktop `os/exec` dependencies.
   - Isolate OS-specific behavior (registry/PATH, Store/Appx, PE version reading, terminal/app launching) behind `*_windows.go` / `*_other.go` / `*_unix.go` platform files; do not scatter `if targetOS == "windows"` across pure business logic.
2. **Row 1 Brand Tabs = Pure Frontend Grouping**:
   - Top-row brand tabs (`Codex` / `Claude Code` / `Antigravity`) are strictly client-side UI filters with zero backend state and zero HTTP requests. All backend operations act on an explicit first-class `target_id`.
3. **Install / Update / Uninstall (Card 1) = Zero User Config Touches & Zero Implicit Self-Copy**:
   - Installing, updating, or uninstalling runtimes (`node`, `git`, `pwsh`) or CLIs/Apps MUST NEVER read, create, modify, or back up `~/.codex`, `~/.claude`, `~/.claude.json`, or `~/.gemini/antigravity-cli`.
   - NEVER reintroduce `EnsureBaseline` / `ensureAgentBaselineAfterInstall`, Git-to-Claude `settings.json` syncing, or implicit `agent-onboard.exe` self-copy during CLI installs. Self-installation and `PATH` registration belong solely to `scripts/install.ps1` and `selfupdate`.
   - **Strict Write Authority**: Only explicit user-triggered Card 2 / CLI `configure` / `login` / config-restore actions may write `~/.codex`, `~/.claude` / `~/.claude.json`, or `~/.gemini/antigravity-cli`.
4. **Save Config (Card 2 & CLI `configure`) = 100% Offline Verbatim Write**:
   - Saving configuration MUST NEVER issue HTTP requests, rewrite/complete user URLs (no `/v1` stripping or appending), or block on offline/plaintext HTTP checks.
   - Only trim whitespace and enforce basic non-empty + serialization safety, then back up `.bak`, atomically write config files, and sync the `0600` local profile vault.
   - `ClaudeWriter.Write` MUST NEVER write `CLAUDE_CODE_GIT_BASH_PATH` to `settings.json` (avoiding dangling paths when Git is uninstalled independently).
5. **`⚡ 检测` Button & CLI `verify` = 100% In-Memory Active Network Probe**:
   - Owns all active network diagnostics: URL sanitization & `/v1` auto-completion probing, `x-api-key` vs `Bearer` dual-auth detection, model listing, and minimal live chat ("你好") + HTTP 402/quota diagnosis.
   - Strictly read-only on disk (zero config writes). Any discovered normalized URL, `auth_mode`, or selected model chip is only populated into UI inputs (`dirty = true`); nothing is persisted until the user clicks Save.
6. **Launch Client (Bottom Button & CLI `workspace`) = Pure Process Launcher**:
   - Checks ONLY whether the target main binary and its required minimum-version dependencies are installed. NEVER inspects or requires Card 2 configuration, API keys, or network connectivity.
   - Dynamically detects an existing `bash.exe` on disk and injects `CLAUDE_CODE_GIT_BASH_PATH` strictly into the child process's in-memory environment when launching `claude-cli`.

## 2. Anti-Bloat & Module Dependency Discipline
- **No Serial Wizard**: Never reintroduce `RunOnboarding`, root-flag implicit onboarding, or interactive multi-step onboarding menus.
- **No Empty Pass-Through Interfaces**: Do not invent wrapper interfaces purely for ceremony. Keep `go.mod` lean (no unnecessary direct dependencies).
- **Strict DAG**: Sibling business modules (`inspect`, `setup`, `cfgflow`, `netprobe`, `launch`) MUST NEVER import each other.
  - Installation/setup modules MUST NOT import `internal/config`, `internal/profile`, `internal/provider`, or `internal/verify`.
  - Configuration save modules MUST NOT import `net/http`, `internal/provider`, `internal/verify`, or `internal/install`.
  - Network probe modules MUST NOT write user config files or import `internal/install`.
  - Launcher modules MUST NOT import `internal/config`, `internal/profile`, `internal/provider`, `internal/verify`, or `net/http`.
