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
5. Antigravity CLI release manifests (`windows_amd64`, `linux_amd64`, `darwin_arm64`) and Codex App direct MSIX.

### When a Source Fails
- **DNS NXDOMAIN / permanent 404 / WAF 418**: Remove or replace the dead URL in `internal/catalog/catalog.go`, re-run `scripts/check-sources.ps1`, and run `go test ./internal/catalog ./internal/install ./internal/detect`.
- **Upgrading pinned Node / Git / Pwsh versions**: Update the pinned version/tag + verified SHA-256 constants in `internal/catalog/catalog.go`, then re-run `scripts/check-sources.ps1` across all mirrors before committing.

## 2. Full Pre-Release Torture Suite (Windows Sandbox + Linux — Before Major Releases)

The reusable multi-furnace real-world test harness lives in [`scripts/bench/`](../scripts/bench/):

- **Quick smoke (~30–45 min)**: Double-click `scripts/bench/start-smoke.cmd` or run:
  ```powershell
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts/bench/run-bench.ps1 -Profile smoke
  ```
- **Full 2-hour+ matrix** (every mirror isolated × 4 rounds, No-VPN, dead/blackhole/flaky-drop proxies, hardware-offline Sandbox, dirty dependencies/configs, no-PowerShell `cmd.exe`, non-admin standard user, simulated AV file locks & quarantine, 8-round soak + Linux suite):
  ```powershell
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts/bench/run-bench.ps1 -Profile full
  ```
- **Linux-only run** (supports WSL Ubuntu/Debian or Docker `ubuntu:24.04` automatically):
  ```powershell
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts/bench/run-bench.ps1 -Profile full -Furnaces linux
  ```

Compiled test payloads (`scripts/bench/payload/`) and raw run telemetry (`scripts/bench/runs/`) are gitignored so the repository stays clean.
