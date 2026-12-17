# `agent-onboard` Repository Agent Guide

For ongoing engineering work, start with [HANDOFF.md](HANDOFF.md) and check the current checkpoint in the [engineering roadmap](docs/engineering-roadmap.md) before choosing the next task.

Before modifying code, follow all three repository-wide rule constitutions:
- [`.agents/rules/architecture-decoupling.md`](.agents/rules/architecture-decoupling.md) — Orthogonal module boundaries, zero cross-boundary config writes, offline verbatim save, pure in-memory probing, and cross-platform isolation.
- [`.agents/rules/testing-hygiene.md`](.agents/rules/testing-hygiene.md) — Host machine protection (`~/.codex`, `~/.claude`, `~/.claude.json`, `~/.gemini/config`, `~/.gemini/antigravity-cli`, `HKCU\Environment\Path`) and zero-trace cleanup.
- [`.agents/rules/anti-bloat.md`](.agents/rules/anti-bloat.md) — Straightforward code over clever abstractions, Engine field/test freeze ratchets, and minimal diff discipline.

## Module Responsibility Quick Reference

| Area | Allowed Responsibility | Strictly Forbidden |
|---|---|---|
| **Inspect / Doctor** | Read-only environment detection, version/update checks, redacted doctor & JSON output | Writing user config files or mutating PATH |
| **Install / Update / Uninstall** | Managing runtimes (`node`, `git`, `pwsh`), CLIs, Store apps, `state.json`, managed PATH | Reading/writing `~/.codex`, `~/.claude`, `~/.claude.json`, `~/.gemini/config`, `~/.gemini/antigravity-cli`; implicit self-copy of `agent-onboard.exe` |
| **Configure / Official Login** | Offline verbatim config write, atomic commit, corrupt-file rescue, `0600` profile vault, OAuth/API-key switching | Any HTTP request, URL rewriting (`/v1` add/strip), writing `CLAUDE_CODE_GIT_BASH_PATH`, installing runtimes |
| **Active Probe (`⚡ 检测` / `verify`)** | Pure in-memory URL/auth probing, model discovery, minimal chat & 402/quota diagnosis | Writing config files or modifying installation state |
| **Launch (GUI Launch)** | Checking main binary + required deps, launching terminal/app, injecting child-process env (`CLAUDE_CODE_GIT_BASH_PATH`) | Checking Card 2 config/API keys/network connectivity |

## Verification Gates Before Committing
1. `gofmt -l .` returns empty
2. `go vet ./...` passes
3. `go test -count=1 ./...` passes with zero host-machine side effects
4. `powershell -NoProfile -ExecutionPolicy Bypass -File scripts/test-delivery.ps1 -CheckStaticOnly` locally (and full `scripts/test-delivery.ps1` in CI Windows runners or a disposable Windows Sandbox/VM when touching delivery/installer/workflow scripts)
