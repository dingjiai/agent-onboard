# Security Policy

## Supported Versions

Security fixes are provided for the latest release line:

| Version | Supported |
| --- | --- |
| `v1.x` (planned) | :white_check_mark: |
| `v0.1.x` (pre-release) | :white_check_mark: |
| Earlier snapshots | :x: |

## Reporting a Vulnerability

**Please do not report security vulnerabilities through public GitHub issues.**

If you discover a security issue in `agent-onboard` (for example, secret leakage, checksum bypass, unsafe path handling, or release integrity concerns), please report it privately via:

- **GitHub Private Vulnerability Reporting**: [Open a Security Advisory](https://github.com/dingjiai/agent-onboard/security/advisories/new)

Please include as much of the following as possible:

- A clear description of the vulnerability and its potential impact
- Steps to reproduce or a proof-of-concept
- Affected version(s), OS, and architecture
- Any suggested fix or mitigation (optional)

### Response Expectations

- **Initial acknowledgement**: Within 3 business days
- **Triage & status updates**: Within 7 business days
- **Coordinated disclosure**: We will work with you to verify the fix and publish an advisory once a patched release is available.

## Security Design Guarantees

`agent-onboard` is designed with defense-in-depth for non-technical users:

- **No CLI secret arguments**: Passing `-k` or `--api-key` is explicitly rejected so secrets cannot leak into shell history or process lists. Keys are read with terminal echo disabled or from `AGENT_ONBOARD_API_KEY`.
- **Backup before write**: Existing `~/.codex/config.toml` and `auth.json` are backed up before first modification and protected with SHA-256 integrity checks on restore.
- **Checksum before run**: Downloaded Node.js archives and self-update binaries are verified against SHA-256 checksums before extraction or execution.
- **Least privilege**: No UAC elevation or administrator permissions are requested; managed files live strictly under `%LOCALAPPDATA%\agent-onboard` and user-level `HKCU\Environment\Path`.
- **Local-only privacy**: API keys are stored only on the local machine (`~/.codex`) and are never logged or transmitted to any third-party telemetry service.
- **Code signing policy**: See [Code signing policy](README.md#code-signing-policy) in the main README for release signing governance and verification details.
