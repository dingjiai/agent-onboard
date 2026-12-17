---
trigger: always_on
---

# Testing Hygiene & Zero-Trace Rules (`agent-onboard`)

Every test run—whether local Go unit/integration tests, WSL tests, or Windows VM end-to-end tests—MUST leave **zero residual traces** so the next test starts from a pristine, unpolluted environment.

## 1. Host Machine Protection (Non-Negotiable)
- NEVER read, modify, or delete the host machine's `%USERPROFILE%\.codex` (`~/.codex`), `%USERPROFILE%\.claude` (`~/.claude`), `%USERPROFILE%\.claude.json` (`~/.claude.json`), `%USERPROFILE%\.gemini\config` (`~/.gemini/config`), `%USERPROFILE%\.gemini\antigravity-cli` (`~/.gemini/antigravity-cli`), host Node/Codex/Claude/Antigravity installation, or host `HKCU\Environment\Path`.
- All local Go tests MUST strictly use `t.TempDir()`, `httptest.NewServer`, and mock `PathStore` / `CommandRunner` doubles.

## 2. Zero-Trace Cleanup After Every Test Run (VM & WSL)
After **every** test execution (pass OR fail, enforced via `try / finally` or `trap EXIT`):
1. **Restore the test environment**: Discard the isolated temporary home and test-only stores, or restore the clean VM snapshot. Never rely on product uninstall for cleanup, delete a real user profile, or stop unrelated processes. Verify individual uninstall behavior before teardown. After teardown assert:
   - `%USERPROFILE%\.codex` (`~/.codex`), `%USERPROFILE%\.claude` (`~/.claude`), `%USERPROFILE%\.claude.json` (`~/.claude.json`), `%USERPROFILE%\.gemini\config` (`~/.gemini/config`), and `%USERPROFILE%\.gemini\antigravity-cli` (`~/.gemini/antigravity-cli`) are restored to their pre-test state (or removed if newly created).
   - `%LOCALAPPDATA%\agent-onboard` (managed `node`, `npm-global`, `cache`, `state.json`) is completely removed.
   - `HKCU\Environment\Path` matches its pre-test value.
2. **Delete Temporary Test Artifacts**: Remove all temporary test folders (`%USERPROFILE%\ao-test`, `/tmp/ao-*`, `$HOME/.ao-wsl-test`), mock HTTP server scripts, temporary logs, and downloaded installers.
3. **Kill Background Test Processes**: Terminate any mock HTTP servers, spy scripts, or child processes started during testing.
4. **Revert Network/Firewall Fault Injections**: Delete every temporary firewall rule (e.g., `agent-onboard-test-*`) or hosts override created to simulate no-VPN / offline scenarios.
5. **Snapshot Discipline for Heavy/Desktop Tests**: Any test that installs desktop applications (such as Codex App / ChatGPT Desktop) or modifies OS state MUST revert to the `clean-base` VM snapshot upon completion so no registry entries, AppData caches, or desktop binaries pollute future runs.

## 3. Clean Git Tree
- Never commit VM disks, SSH keys, ISOs, or local test binaries (`/.vm/`, `/agent-onboard.exe`, `/dist/` remain gitignored).
