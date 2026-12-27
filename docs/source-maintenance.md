# Upstream Sources & Periodic Maintenance SOP

`agent-onboard` manages a curated set of AI coding assistants and portable runtimes (main binary, Node.js, Git, PowerShell 7, Windows Terminal, Codex CLI/App, Claude Code, Antigravity CLI). Keeping pinned baselines, mirrors, model rankings, client presets, and platform anchors aligned with upstream releases is a lightweight, repeatable routine.

> **Maintenance Rule**: Reference **file paths + Go symbol anchors** here instead of line numbers or ephemeral version numbers so this checklist stays accurate across releases without churn.

---

## 1. Fast Upstream Source Health Check (15 Seconds — Biweekly & Before Every Release)

All mirror pools, fallback model IDs, and pinned release baselines live in one Single Source of Truth: [`internal/catalog/catalog.go`](../internal/catalog/catalog.go) (with script-parsed fallback constants verified by `TestDefaultMirrorBaseConstantsBelongToCatalogPools` in `internal/install/install_test.go`).

- **Windows**:
  ```powershell
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts/check-sources.ps1
  ```
- **Linux / macOS**:
  ```sh
  bash scripts/check-sources.sh
  ```

### What It Verifies
1. Self-update manifests (`DefaultUpdateBases` -> `/manifest.json`).
2. Every npm registry (`DefaultNpmRegistries` -> `/-/ping` and `/@openai/codex/latest`).
3. Every Node.js mirror (`DefaultNodeMirrors` -> `index.json` and 64-byte Range `GET` on the pinned release archive using `User-Agent: agent-onboard/1.0`).
4. Every PortableGit and PowerShell 7 mirror (`DefaultGitMirrors` / `DefaultPwshMirrors` -> pinned release artifacts).
5. Antigravity CLI release manifests (`windows_amd64`, `linux_amd64`, `darwin_arm64`), Codex App direct Windows MSIX (`check-sources.ps1` + `check-sources.sh`), and macOS Sparkle `appcast.xml` / `Codex.dmg` (`check-sources.sh`).

### When a Source Fails
- **DNS NXDOMAIN / permanent 404 / WAF 418**: Remove or replace the dead URL in `internal/catalog/catalog.go` (and matching `Default*Base` constant in `internal/install/` if changed), re-run `scripts/check-sources.ps1`, and run `go test ./internal/catalog ./internal/install ./internal/detect`.
- **Upgrading pinned Node / Git / Pwsh versions**: Update the pinned version/tag + verified SHA-256 constants in `internal/catalog/catalog.go`, then re-run `scripts/check-sources.ps1` across all mirrors before committing.

---

## 2. Periodic Upstream Drift Checklist (Symbol-Anchored)

Use this checklist during biweekly / monthly / pre-release reviews (or hand it directly to an AI agent to diff current code against upstream docs, release notes, and community reports).

### A. High-Frequency (Biweekly / Monthly / Before Every Release)

| Area | Code Symbol Anchors | Where to Check Upstream | Verification |
| :--- | :--- | :--- | :--- |
| **Pinned Runtimes & SHA-256** | `internal/catalog/catalog.go`: `PinnedNodeLTSBaseline`, `PinnedGit*`, `PinnedPwsh*` | Node.js Releases (`nodejs.org/dist/index.json`), Git for Windows Releases, PowerShell Releases | `scripts/check-sources.ps1` / `.sh` + `go test ./internal/catalog ./internal/install` |
| **Fallback Models & Ranking Tiers** | Single source: `internal/catalog/catalog.go` (`DefaultCodexModel`, `DefaultClaudeModel`, `DefaultAntigravityModel`, consumed by `internal/provider/probe.go` & `internal/agents/*`). Ranking: `internal/agents/codex/model.go` (`codexModelTier`), `internal/agents/claude/model.go` (`claudeDefaultModelTier`, `claudeSharedModelTier`), `internal/agents/antigravity/adapter.go` (`gemini4CodenameBonus`, `geminiModelTier`) | OpenAI Codex / API models docs, Anthropic Claude models docs, Google Gemini / Antigravity CLI release notes | `go test ./internal/agents/... ./internal/provider` |
| **Upstream Download Mirror Pools** | `internal/catalog/catalog.go`: `DefaultNpmRegistries`, `DefaultNodeMirrors`, `DefaultGitMirrors`, `DefaultPwshMirrors`, `DefaultAntigravityMirrors`; single-point constants in `internal/install/{installer,git,pwsh,antigravity}.go` | Live probe + community mirror status (npmmirror, Tencent, TUNA, gh-proxy, `mirror.dingjiai.com`) | `scripts/check-sources.ps1` / `.sh` + `go test ./internal/install` |
| **Client Preset Manifests (Per `target_id`)** | `internal/agents/codex/defaults.go` (`DefaultRules`, `AppDefaultRules`), `internal/agents/claude/defaults.go` (`DefaultRules`), `internal/agents/antigravity/config.go` (`DefaultRules`) | Official CLI docs, config JSON/TOML schemas, release notes & community issues (check renamed/deprecated keys, new official defaults, new auto-update toggles) | `go test ./internal/agents/...` + launch target CLI in isolated home with zero unknown-key warnings |
| **CI Action SHAs & Wrangler** | `.github/workflows/{ci,release,sync-antigravity-mirror}.yml` (`uses:` pinned SHAs, `wranglerVersion`) | GitHub Actions releases, SignPath action, Cloudflare Wrangler releases, GitHub runner deprecations | Push branch and verify CI workflow green |

### B. Mid-Frequency (Quarterly)

| Area | Code Symbol Anchors | Where to Check Upstream | Verification |
| :--- | :--- | :--- | :--- |
| **Minimum Runtime / OS Thresholds** | `internal/catalog/catalog.go` (`MacMinVersionCodexApp`, `RequiredDeps` MinVersion for Codex/Claude Node), `internal/detect/detect.go` (`MinNodeMajor`), `internal/agents/antigravity/adapter.go` (`agy >=` gateway note), `go.mod` (`go` toolchain version) | Upstream npm `package.json` `engines.node`, Codex App macOS minimum version, Antigravity CLI changelog | `go test ./internal/catalog ./internal/setup ./internal/detect` |
| **Protocol Auth Modes & Wire Fields** | `internal/agents/claude/config.go` (`DefaultAuthModeForBaseURL`), `internal/agents/codex/config.go` (`wire_api`, `experimental_bearer_token`, `requires_openai_auth`), `internal/agents/antigravity/config.go` (`gateway.apiKey`, `customHeaders["x-goog-api-key"]`, `wireProtocol`) | Codex `config.toml` docs, Claude Code `settings.json` auth docs, Antigravity `config.json` gateway docs | `go test ./internal/agents/... ./internal/verify` |
| **Secret Redaction & Forbidden CLI Flags** | `internal/redact/redact.go` (`DefaultSecretEnvVars`, `reSKOrRKToken`, `reGoogleAPIKey`, `reStandaloneJWT`), `internal/cli/parse.go` (`forbiddenSecretFlags`) | New API key prefixes / OAuth env vars introduced by OpenAI, Anthropic, Google, or major relays | `go test ./internal/redact ./internal/cli` |
| **Conflicting Env Vars & Cleanup Keys** | `internal/agents/claude/config.go` (`claudeCloudRoutingEnvKeys`, `claudeTopConflictKeys`, `isClaudeSkipAuthEnvKey`, official-login stripped `env` model/auth keys), `internal/agents/antigravity/config.go` (`agyGatewayEnvVars`) | Claude Code env-var reference (Bedrock/Vertex/Foundry/Gateway/model overrides), Antigravity CLI env-var reference | `go test ./internal/agents/claude ./internal/agents/antigravity` |
| **Cloudflare Worker, Landing Page & README** | `wrangler.toml` (`compatibility_date`), `web/worker.js` (`HTML_CSP` inline `<script>` SHA-256), `web/index.template.html`, `README.md`, `README.en.md` (screenshots in `.github/assets/`, SmartScreen & DoH notes) | Cloudflare Workers runtime updates; whenever inline JS, GUI screenshots, or signing status changes | CI Worker CSP check + `scripts/test-delivery.ps1 -CheckStaticOnly` |

### C. Low-Frequency (Semi-Annual or Error-Triggered)

| Area | Code Symbol Anchors | Where to Check Upstream | Verification |
| :--- | :--- | :--- | :--- |
| **MSIX Self-Healing HRESULTs** | `internal/install/msstore/installer.go` (`isAppxMissingDepErr`, corrupt-cache retry HRESULTs, elevation retry `0x80073d28`), `internal/setup/store_windows.go` (`isAdminRequiredStoreAppxErr`) | Windows AppX / MSIX deployment error logs from real users or Sandbox bench | `go test ./internal/install/msstore ./internal/setup` |
| **Store IDs, npm Packages & Apple Codesign Anchors** | `internal/catalog/catalog.go` (`CodexCLINpmPackage`, `ClaudeCLINpmPackage`, `StoreProductID*`, `AppxName*`, `MacAppNameCodexApp`, `MacBundleIDCodexApp`, `MacTeamIDCodexApp`, `MacAppcastURLCodexApp`) | Microsoft Store listing, npm registry, OpenAI macOS Sparkle `appcast.xml` & `codesign -dv` | `scripts/check-sources.sh` + `go test ./internal/catalog ./internal/install` |
| **Upstream API & Connectivity Probe Endpoints** | `internal/install/msstore/installer.go` (`DefaultDisplayCatalogBase`, `DefaultFE3Endpoint`, `DefaultOpenAICDNBase`), `internal/netprobe/login_gate.go` (`DefaultProbeURLs`), `internal/selfupdate/update.go` (`DefaultManifestURL`, `DefaultUpdateBases`) | Microsoft Store API behavior, OpenAI/Anthropic/Google trace/204 endpoints, `get.dingjiai.com` | `go test ./internal/netprobe ./internal/selfupdate ./internal/install/msstore` |
| **Client Config Paths, Keyring & Admin Policies** | `~/.codex/{config.toml,auth.json}`, `~/.claude/{settings.json,.credentials.json}` + `~/.claude.json`, `~/.gemini/{config/config.json,antigravity-cli/settings.json}`; Keyring/Keychain: `internal/agents/antigravity/platform_{windows,unix}.go` (`gemini:antigravity`, `admin_settings.json`), `internal/agents/claude/platform_unix.go` (`Claude Code-credentials*`); Intel Mac notice in `internal/setup/store.go` | Official client storage & credential migration release notes | `go test ./internal/agents/... ./internal/setup` |
| **Delivery & Mirror Sync Scripts** | `scripts/install.sh` (`PRIMARY_BASE`, GitHub fallback), `scripts/install.ps1` (`$primaryBase`, DoH `1.1.1.1` hint), `scripts/sync-antigravity-mirror.py` (`DEFAULT_UPSTREAM_BASE`, `DEFAULT_PLATFORMS`, `DEFAULT_MAX_VERSION_MB`), `scripts/check-sources.{sh,ps1}` | Upstream Antigravity Cloud Run manifest schema/size growth, curl/PowerShell delivery changes | `powershell -NoProfile -ExecutionPolicy Bypass -File scripts/test-delivery.ps1 -CheckStaticOnly` |
| **Go Direct Dependencies** | `go.mod` (`go-toml/v2`, `go-webview2`, `golang.org/x/sys`, `golang.org/x/term`) | Security advisories, WebView2 Runtime compatibility notes, Go minor releases | `go vet ./...` + `go test -count=1 ./...` |

---

## 3. Out-of-Box Preset Manifests Review Criteria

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

---

## 4. Full Pre-Release Torture Suite (Windows Sandbox + Linux + macOS — Before Major Releases)

The reusable multi-furnace real-world test harness lives in [`scripts/bench/`](../scripts/bench/):

- **Quick smoke (~30–45 min)**: Double-click `scripts/bench/1-快速冒烟压测-smoke.cmd` or run:
  ```powershell
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts/bench/run-bench.ps1 -Profile smoke
  ```
- **Full 2-hour+ matrix** (every mirror isolated x 4 rounds, No-VPN, dead/blackhole/flaky-drop proxies, hardware-offline Sandbox, dirty dependencies/configs, no-PowerShell `cmd.exe`, non-admin standard user, simulated AV file locks & quarantine, 8-round soak + Linux suite): Double-click `scripts/bench/2-全量压测-Win和Linux-full.cmd` or run:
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
