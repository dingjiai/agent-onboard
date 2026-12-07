# Contributing to `agent-onboard`

Thank you for your interest in contributing to `agent-onboard`! This project aims to make onboarding AI coding agents safe, transparent, and effortless for users who may never have opened a terminal before.

## Ways to Contribute

- **Report a bug**: Open an issue on [GitHub Issues](https://github.com/dingjiai/agent-onboard/issues) with your OS version, architecture, command output (with any API keys redacted), and reproduction steps.
- **Suggest an improvement**: Share ideas for clearer prompts, better diagnostics, or cross-platform support.
- **Submit a pull request**: Fix bugs, improve test coverage, or enhance documentation.

## Project Principles

Before submitting changes, please keep these core principles in mind:

1. **Zero built-in commercial vendors (v1)**: `agent-onboard` is strictly vendor-neutral. Do not bundle commercial provider presets, affiliate links, or hard-coded vendor endpoints.
2. **Security non-negotiables**:
   - API keys must **never** be accepted via CLI flags or written to logs/shell history.
   - Always back up existing user configuration files before modifying them.
   - Always verify SHA-256 checksums before extracting or executing downloaded artifacts.
   - Never require administrator privileges (`HKCU\Environment` and user-owned directories only).
3. **Zero surprise billing**: Default onboarding only calls free discovery endpoints (`GET /models`). Paid inference probes belong exclusively behind `agent-onboard verify`.

## Local Development

### Prerequisites

- Go **1.23** or later
- Git

### Build & Test

All local unit and integration tests run in complete isolation using `t.TempDir()`, `httptest.NewServer`, and mock `PathStore` / `CommandRunner` doubles. They must **never** read, modify, or delete the host machine's `~/.codex`, Node/Codex installation, or registry/PATH.

```powershell
# Run static checks
go vet ./...

# Run all tests
go test -v ./...

# Build local Windows binary
go build -o agent-onboard.exe ./cmd/agent-onboard
```

Cross-platform compilation checks (matching CI):

```bash
GOOS=linux   GOARCH=amd64 go build ./cmd/agent-onboard
GOOS=darwin  GOARCH=arm64 go build ./cmd/agent-onboard
GOOS=windows GOARCH=amd64 go build ./cmd/agent-onboard
```

## Pull Request Checklist

- [ ] Code is formatted with `gofmt`.
- [ ] `go vet ./...` and `go test ./...` pass with zero host-machine side effects.
- [ ] New behavior is covered by isolated unit or integration tests.
- [ ] User-facing documentation (`README.md` / `README.zh-CN.md`) is updated if commands or flags changed.
- [ ] No build artifacts, binaries, or local test directories (`dist/`, `*.exe`, `.vm/`) are committed.

## Code of Conduct

Participation in this repository is governed by the [Code of Conduct](CODE_OF_CONDUCT.md).

## License

By contributing, you agree that your contributions will be licensed under the [MIT License](LICENSE).
