# Contributing to `agent-onboard`

Thanks for contributing! This guide covers local development, repository layout, verification gates, and release-note conventions.

For ongoing engineering context and architecture rules, read these files first:
- [AGENTS.md](AGENTS.md) — module responsibility matrix and commit gates
- [HANDOFF.md](HANDOFF.md) — current checkpoint and open items
- [docs/product-decisions.md](docs/product-decisions.md) — product decisions and non-goals
- [docs/engineering-roadmap.md](docs/engineering-roadmap.md) — staged engineering roadmap
- `.agents/rules/*.md` — orthogonal import boundaries (`internal/arch_boundary_test.go`), zero-trace testing hygiene, and `Engine` anti-bloat ratchets
- [docs/source-maintenance.md](docs/source-maintenance.md) — upstream source health checks and multi-platform benchmark SOPs
- `docs/audit/` — historical audits; [docs/architecture.md](docs/architecture.md) is archived/on hold

## Prerequisites

- **Go 1.23+** ([go.mod](go.mod) has only 4 direct dependencies; CI pins Go 1.23). If your machine runs a newer Go toolchain, verify formatting with `GOTOOLCHAIN=go1.23.6 gofmt -l .` so indentation matches CI.
- **Zero host side effects**: all Go unit tests run strictly inside `t.TempDir()` and `httptest.NewServer` sandboxes. Never read or modify `~/.codex`, `~/.claude`, `~/.claude.json`, `~/.gemini/config`, `~/.gemini/antigravity-cli`, or host `HKCU\Environment\Path`. Never run real uninstall commands or the full `scripts/test-delivery.ps1` suite on a real developer workstation.

## Verification Gates

Run these before committing:

```powershell
# 1. Format, vet, and isolated race tests
gofmt -l .
go vet ./...
go test -race -count=1 ./...

# 2. Static check of delivery scripts (safe on any host; full suite runs in CI or disposable Sandbox/VM)
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/test-delivery.ps1 -CheckStaticOnly

# 3. Local candidate build (6-platform binaries + checksums.txt + manifest.json into dist/)
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/build-release.ps1 -Phase all -Version v0.0.0-dev
```

## Package Layout

```text
cmd/agent-onboard/         Composition root, console/signal lifecycle, GUI error recovery, post-exit self-delete hook
internal/
  cli/                     Single-pass CLI parser, secret-flag guards, bilingual subcommands & interactive menu
  gui/                     Loopback-authenticated native WebView2 workbench (3-agent nav, inline target switch, 7-check audit canvas, log drawer)
  catalog/                 GlobalCatalog components, TargetRecipe definitions, Required/Recommended dep evaluation
  engine/                  Wires operations and coordinates sign-in, rollback, and single-item uninstall
  inspect/                 Read-only environment detection, version/update checks, and doctor reports
  setup/                   Runtime & target install/update/uninstall, state.json, managed PATH (zero user config writes)
  cfgflow/                 100% offline verbatim config save, out-of-box presets, local profile vault, Official OAuth/API-Key switching
  netprobe/                Pure in-memory active probing & 7-check model protocol audit (zero disk writes)
  launch/                  Binary/dep checks, workspaces, modern terminal/app launch, child-process env injection
  agent/                   Adapter contract, declarative Meta, and Registry
  agents/{codex,claude,antigravity}/ First-class target adapters (codex-cli / codex-app / claude-cli / antigravity-cli)
  selfupdate/              Strict SemVer 2.0.0, per-hop HTTPS redirect policy, atomic self-update
  config/                  encoding/json & go-toml/v2 lossless merge, .corrupt rescue, atomic commit
  profile/                 Local private API Key vault (<AppHome>/profiles/<auth_scope>.json, mode 0600 on macOS/Linux)
  install/                 Portable Node.js LTS / PortableGit / PowerShell 7, Antigravity native installer, msstore & macOS .app drivers
  detect/                  Read-only OS, proxy, clock, mirror, Win32 PE, AppX/MSIX, and macOS .app detection
  provider/ & verify/      BaseURL transport classification, OpenAI/Anthropic/Gemini probing, model discovery & 7-check protocol audit
  download/ & netutil/     Resumable SHA-256 fetcher, quota-guarded extractor, mirror racing & dead WinINET proxy fallback
  cmdutil/ & state/        Win32 JobObject / Unix pgid process-tree runner, v3 flat state store & disk rebuild
  i18n/, ui/, fsutil/, redact/ Bilingual catalog & terminal UX, atomic writes/locks/containment, unified redaction
scripts/, web/, winres/    install.ps1 & install.sh, release/R2 builders, Cloudflare Worker, 3-platform bench suite, PE resources
```

## Adding a New AI Assistant

1. Register component metadata and recipe in `internal/catalog/`.
2. Implement `agent.Adapter` and an offline verbatim `config.Writer` under `internal/agents/<name>/`, obeying `internal/arch_boundary_test.go`.
3. Wire the adapter in `cmd/agent-onboard/`.
4. Add co-located isolated unit tests inside the modified subpackages (do not add new `*_test.go` files in `internal/engine/`).

## Releases

- Public tagged releases accept strict SemVer `vX.Y.Z` only; candidate builds stay internal.
- Every release note should include this 3-line trust checklist:
  1. **What changed**: plain-language summary of the pain point solved or bug fixed.
  2. **Verification**: link to `checksums.txt` (SHA-256) and the public GitHub Actions build run.
  3. **Signing note**: remind Windows users that community releases are currently unsigned, so SmartScreen warnings are expected.
