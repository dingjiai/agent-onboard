# Upstream Sources & Pre-Release Verification SOP

`agent-onboard` manages ~10 fixed components (main binary, Node.js, Git, PowerShell 7, Windows Terminal, Codex CLI/App, Claude Code, Antigravity CLI). Keeping their mirrors and pinned SHA-256 checksums fresh is an ongoing, low-effort maintenance routine.

## 1. Fast Upstream Source Health Check (15 Seconds — Run Monthly & Before Every Release)

All mirror pools and pinned release baselines live in one Single Source of Truth: [`internal/catalog/catalog.go`](../internal/catalog/catalog.go) (plus `internal/install/antigravity.go` and `internal/selfupdate/update.go`).

- **Windows**:
  ```powershell
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts/check-sources.ps1
  ```
- **Linux / macOS**:
  ```sh
  bash scripts/check-sources.sh
  ```

### What It Verifies
1. Self-update manifests (`DefaultUpdateBases` → `/manifest.json`).
2. Every npm registry (`DefaultNpmRegistries` → `/-/ping` and `/@openai/codex/latest`).
3. Every Node.js mirror (`DefaultNodeMirrors` → `index.json` and 64-byte Range `GET` on the pinned release archive using `User-Agent: agent-onboard/1.0`).
4. Every PortableGit and PowerShell 7 mirror (`DefaultGitMirrors` / `DefaultPwshMirrors` → pinned release artifacts).
5. Antigravity CLI release manifests (`windows_amd64`, `linux_amd64`, `darwin_arm64`), Codex App direct Windows MSIX, and macOS Sparkle `appcast.xml` / `Codex.dmg` (in `check-sources.sh`).

### When a Source Fails
- **DNS NXDOMAIN / permanent 404 / WAF 418**: Remove or replace the dead URL in `internal/catalog/catalog.go`, re-run `scripts/check-sources.ps1`, and run `go test ./internal/catalog ./internal/install ./internal/detect`.
- **Upgrading pinned Node / Git / Pwsh versions**: Update the pinned version/tag + verified SHA-256 constants in `internal/catalog/catalog.go`, then re-run `scripts/check-sources.ps1` across all mirrors before committing.

## 2. Full Pre-Release Torture Suite (Windows Sandbox + Linux + macOS — Before Major Releases)

The reusable multi-furnace real-world test harness lives in [`scripts/bench/`](../scripts/bench/):

- **Quick smoke (~30–45 min)**: Double-click `scripts/bench/1-快速冒烟压测-smoke.cmd` or run:
  ```powershell
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts/bench/run-bench.ps1 -Profile smoke
  ```
- **Full 2-hour+ matrix** (every mirror isolated × 4 rounds, No-VPN, dead/blackhole/flaky-drop proxies, hardware-offline Sandbox, dirty dependencies/configs, no-PowerShell `cmd.exe`, non-admin standard user, simulated AV file locks & quarantine, 8-round soak + Linux suite): Double-click `scripts/bench/2-全量压测-Win和Linux-full.cmd` or run:
  ```powershell
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts/bench/run-bench.ps1 -Profile full
  ```
- **Linux-only run** (supports WSL Ubuntu/Debian or Docker `ubuntu:24.04` automatically): Double-click `scripts/bench/3-仅Linux全量压测-wsl.cmd` or run:
  ```powershell
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts/bench/run-bench.ps1 -Profile full -Furnaces linux
  ```
- **macOS native run** (Bash 3.2 compatible, zero Homebrew/PowerShell required, strict host-isolation & zero-mutation audit): Double-click `scripts/bench/4-macOS压测-macos.command` or run:
  ```sh
  bash scripts/bench/run-bench-macos.sh --profile smoke
  # Full matrix (add --live-codex-app on networks with OpenAI CDN access to verify live Apple codesign):
  bash scripts/bench/run-bench-macos.sh --profile full
  ```

Compiled test payloads (`scripts/bench/payload/`) and raw run telemetry (`scripts/bench/runs/`) are gitignored so the repository stays clean.

## 3. Out-of-Box Preset Manifests Periodic Review (Monthly & Before Releases)

Preset rules are maintained **explicitly per `target_id`** (never via shared `if isApp` branches):
- `codex-cli`: `DefaultRules()` in [`internal/agents/codex/defaults.go`](../internal/agents/codex/defaults.go)
- `codex-app`: `AppDefaultRules()` in [`internal/agents/codex/defaults.go`](../internal/agents/codex/defaults.go)
- `claude-cli`: `DefaultRules()` in [`internal/agents/claude/defaults.go`](../internal/agents/claude/defaults.go)
- `antigravity-cli`: `DefaultRules()` in [`internal/agents/antigravity/config.go`](../internal/agents/antigravity/config.go)

When a new desktop App target (e.g., Claude App or Antigravity App) is added in the future, give it its own explicit preset list instead of assuming config-file compatibility with the CLI.

### Inclusion & Pruning Criteria
1. **Curated high-signal only**: Only include keys that clearly eliminate first-run friction / interruptions or enable broadly beneficial capabilities with zero known downside. Never dump every upstream config key into the UI.
2. **Control selection rule**:
   - `switch`: Boolean flags or single-purpose quiet/trust presets.
   - `select`: Fixed official enums with **<= 20 options** (`config.MaxSelectPresetOptions`), pre-selected to the recommended default and always paired with a client-default unset option.
   - `text`: Free-form values, comma-separated lists, numbers, or enums with **> 20 options**, pre-filled with the recommended default.
3. **Periodic upstream audit**: Check official docs, JSON/TOML schemas, and release notes for each client. Remove keys that became official defaults, were renamed, or were deprecated, and verify in an isolated sandbox that the target client launches cleanly with zero unknown-key or schema validation warnings.
