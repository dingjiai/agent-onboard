---
trigger: always_on
---

# Anti-Bloat & Simplicity Constitution (`agent-onboard`)

Keep code small, direct, and easy to delete. Avoid speculative abstractions, defensive ceremony, and god-object growth.

1. **Straightforward ("Dumb") Code Over Clever Abstractions**:
   - Prefer flat `if` / `switch` statements, concrete structs, and direct function calls over wrapper interfaces, generics, factories, or speculative hooks for unrequested future features.
   - `agent-onboard` targets a boutique set of 3–4 AI coding assistants; explicit, readable per-agent branches beat dynamic meta-frameworks.
2. **Zero Defensive Paranoia & Lock Nesting**:
   - Never add inner mutexes or request-eviction slots when an outer lock (`withExclusiveOp`, `shutdownOnce`, `withInstanceLock`) already serializes access.
   - Never deep-copy freshly allocated local slices, add unrequested sleep-polling loops, or hand-roll fallback Win32 windows / `MessageBox` dialogs unless explicitly asked.
3. **`engine.Engine` Freeze & Co-Located Unit Tests**:
   - `engine.Engine` struct field count is frozen by an AST ratchet in `internal/arch_boundary_test.go` (fields may be removed, NEVER added). Push new logic and test seams down into the target subpackage (`inspect`, `setup`, `cfgflow`, `netprobe`, `launch`, `install`, `gui`, etc.).
   - Write new unit tests directly inside the modified subpackage's `*_test.go` files so single-package test runs stay under 1 second. Do NOT create new `*_test.go` files in `internal/engine/`.
4. **Minimal Diff & File Discipline**:
   - Do not create new `.go` source files when existing package files (`*_windows.go` / `*_other.go`) already cover that concern.
   - Never add direct or indirect dependencies to `go.mod` without explicit user approval.
