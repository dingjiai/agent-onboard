# Security Policy

## Supported Versions

Security fixes are provided for the latest release line:

| Version | Supported |
| --- | --- |
| `v1.x` (planned) | :white_check_mark: |
| `v0.2.x` / `v0.1.x` (latest release) | :white_check_mark: |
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

`agent-onboard` is built around defense-in-depth for non-technical users operating in untrusted or constrained network environments:

- **No CLI secret arguments & cleartext transport guards**: Passing plaintext secret flags on the command line (such as `-k`, `--api-key`, `--apikey`, `--key`, `--token`, `--auth-token`, or `--secret`) or embedding `user:pass@` userinfo inside an API BaseURL is explicitly rejected so credentials never enter shell history, process lists, or plaintext URL fields. API keys are read interactively with terminal echo disabled or via `AGENT_ONBOARD_API_KEY`. Non-loopback, non-private plaintext `http://` gateways require explicit interactive confirmation (or fail closed in unattended `--yes` runs unless explicitly permitted) before transmitting keys.
- **Scoped Manifest v2 SHA-256 tamper protection & crash-safe backups**: Before first modifying `~/.codex/config.toml` & `~/.codex/auth.json` (Codex CLI & Codex App) or `~/.claude/settings.json` & `~/.claude.json` / `$CLAUDE_CONFIG_DIR/.claude.json` (Claude Code), `agent-onboard` snapshots the originals under `backup-agent-onboard/` (never overwriting an existing backup if an earlier run was interrupted before committing `manifest.json`). Manifest v2 stores zero plaintext secrets and replaces arbitrary absolute `target_path` strings with enumerated `target_scope` (`config_home` / `user_home`) plus symlink rejection (`os.Lstat`) and canonical parent containment checks. On `--restore` or `uninstall`, lossless TOML AST byte-span patching and surgical JSON rollback verify whole-file and per-field `written_sha256` digests before reverting managed entries.
- **NTFS Protected DACL secret isolation & strict path containment (`internal/fsutil`)**: On Windows NTFS volumes, sensitive configuration files, backup snapshots, and `manifest.json` are written atomically with a Protected DACL (`PROTECTED_DACL_SECURITY_INFORMATION`) restricting access to the current user (`TokenUser`), `SYSTEM`, and `Administrators` while stripping inherited `Users` / `Everyone` / `Authenticated Users` ACEs (degrading gracefully with a non-blocking warning on non-ACL filesystems such as WSL 9P, exFAT, or SMB). Managed runtime and CLI removals enforce symlink-aware `EnsureStrictDescendant` containment strictly beneath `%LOCALAPPDATA%\agent-onboard`.
- **Unified `internal/redact` credential & PII scrubbing**: All diagnostic logs (`logs/run-*.jsonl`), terminal error messages, and `doctor --bundle` diagnostic `.zip` archives pass through a single zero-dependency redaction engine (`internal/redact`). It scrubs API keys, Bearer/Authorization tokens, JWTs, TOML triple-quoted secrets, tokenized sensitive JSON/TOML fields, grammar-anchored proxy & URL credentials (including passwords containing `/`, `?`, `#`, or `@`), and local filesystem PII (`<APPHOME>`, `<HOME>`, `<TEMP>`, escaped backslashes, and Windows 8.3 short paths), while enforcing `CheckNoSymlinkAncestors` on bundle directories and outputs.
- **Strict SemVer 2.0.0, SHA-256 pre-verification & per-hop HTTPS redirect guards**: Portable Node.js archives, bootstrap binaries (`scripts/install.ps1`), and `agent-onboard update` (`internal/selfupdate`) validate 64-hex SHA-256 format upfront and verify the full cryptographic SHA-256 digest before extraction or execution (alongside bounded decompression quotas and symlink rejection on ZIP archives). Both the PowerShell bootstrapper and Go self-updater enforce strict SemVer 2.0.0 anti-downgrade rules (blocking malformed versions and unintended stable-to-prerelease jumps) and validate every HTTP redirect hop to block `https://` → `http://` downgrade or cross-host redirect attacks.
- **Least privilege & local-only privacy**: `agent-onboard` embeds an `asInvoker` Windows PE manifest (no UAC elevation or administrator permissions requested), installs exclusively under `%LOCALAPPDATA%\agent-onboard` and user-level `HKCU\Environment\Path`, and sends zero telemetry. API keys remain strictly on the local machine (`~/.codex` and `~/.claude`) and are only sent directly to the user-configured API BaseURL during validation or explicit `verify` probes.
- **Optional Authenticode verification & code signing policy**: Official signed release builds stamp `selfupdate.ExpectedSignerSubject` at compile time to enforce Win32 `WinVerifyTrust` (`wintrust.dll`) and embedded PKCS#7 primary signer subject verification during self-updates, while unsigned community/development builds remain runnable without a stamped subject. See [Security & Verification](README.md#security--verification) in the main README for release signing governance and manual verification details.
