package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// EngineRunner is the narrow command execution boundary between CLI parsing and Engine flows.
type EngineRunner interface {
	RunDefault(ctx context.Context) error
	RunOnboarding(ctx context.Context, opts engine.ConfigureOptions) error
	RunDoctor(ctx context.Context, opts engine.DoctorOptions) error
	RunInstall(ctx context.Context, opts engine.InstallOptions) error
	RunConfigure(ctx context.Context, opts engine.ConfigureOptions) error
	RunVerify(ctx context.Context, opts engine.VerifyOptions) error
	RunUninstall(ctx context.Context, opts engine.UninstallOptions) error
	RunUpdate(ctx context.Context, opts engine.UpdateOptions) error
}

type engineRunnerAdapter struct {
	eng *engine.Engine
}

func (r engineRunnerAdapter) RunDefault(ctx context.Context) error {
	return r.eng.RunDefault(ctx)
}

func (r engineRunnerAdapter) RunOnboarding(ctx context.Context, opts engine.ConfigureOptions) error {
	return r.eng.RunOnboarding(ctx, opts)
}

func (r engineRunnerAdapter) RunDoctor(ctx context.Context, opts engine.DoctorOptions) error {
	_, err := r.eng.RunDoctorWithOptions(ctx, opts)
	return err
}

func (r engineRunnerAdapter) RunInstall(ctx context.Context, opts engine.InstallOptions) error {
	_, err := r.eng.RunInstallWithOptions(ctx, opts)
	return err
}

func (r engineRunnerAdapter) RunConfigure(ctx context.Context, opts engine.ConfigureOptions) error {
	return r.eng.RunConfigure(ctx, opts)
}

func (r engineRunnerAdapter) RunVerify(ctx context.Context, opts engine.VerifyOptions) error {
	return r.eng.RunVerifyWithOptions(ctx, opts)
}

func (r engineRunnerAdapter) RunUninstall(ctx context.Context, opts engine.UninstallOptions) error {
	return r.eng.RunUninstall(ctx, opts)
}

func (r engineRunnerAdapter) RunUpdate(ctx context.Context, opts engine.UpdateOptions) error {
	return r.eng.RunUpdate(ctx, opts)
}

var (
	commitGuardMu     sync.Mutex
	commitGuardActive int
	commitGuardIdleCh chan struct{}
)

// AcquireCommitGuard increments the active atomic config/manifest commit counter (`UCI-3` / `RT-NEW-8`).
// Every call must be paired with ReleaseCommitGuard (prefer EnterCommitGuard for an idempotent closure).
func AcquireCommitGuard() {
	commitGuardMu.Lock()
	if commitGuardActive == 0 {
		commitGuardIdleCh = make(chan struct{})
	}
	commitGuardActive++
	commitGuardMu.Unlock()
}

// ReleaseCommitGuard decrements the active atomic config/manifest commit counter and unblocks
// any 2nd-`Ctrl+C` WaitForCommitGuard waiter once all active commits complete.
func ReleaseCommitGuard() {
	commitGuardMu.Lock()
	if commitGuardActive > 0 {
		commitGuardActive--
		if commitGuardActive == 0 && commitGuardIdleCh != nil {
			close(commitGuardIdleCh)
			commitGuardIdleCh = nil
		}
	}
	commitGuardMu.Unlock()
}

// EnterCommitGuard marks the start of a short atomic configuration/manifest commit critical
// section (`UCI-3` / `RT-NEW-8`). While active, `cmd/agent-onboard/main.go`'s 2nd-`Ctrl+C`
// handler waits up to a bounded grace window (`WaitForCommitGuard`) before calling `os.Exit(130)`.
func EnterCommitGuard() (release func()) {
	AcquireCommitGuard()
	return sync.OnceFunc(ReleaseCommitGuard)
}

// WaitForCommitGuard waits up to timeout for any active commit critical sections to complete.
// Returns true immediately (0ns) when no commit section is active, true if all active commits
// complete before timeout, or false if the grace timeout expires.
func WaitForCommitGuard(timeout time.Duration) bool {
	commitGuardMu.Lock()
	if commitGuardActive == 0 || commitGuardIdleCh == nil {
		commitGuardMu.Unlock()
		return true
	}
	waitCh := commitGuardIdleCh
	commitGuardMu.Unlock()

	if timeout <= 0 {
		select {
		case <-waitCh:
			return true
		default:
			return false
		}
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-waitCh:
		return true
	case <-timer.C:
		return false
	}
}

// RunInvocation dispatches a pre-parsed Invocation without re-parsing argv.
func (a *App) RunInvocation(ctx context.Context, inv Invocation) error {
	runner, out, ver := a.resolveRuntime()

	if inv.ShowHelp || inv.Command == CommandHelp {
		topic := inv.HelpTopic
		if topic == "" {
			topic = inv.Command
		}
		renderHelp(out, topic)
		return nil
	}

	if inv.ShowVersion || inv.Command == CommandVersion {
		printVersion(out, ver, a.Commit, a.Date)
		return nil
	}

	switch inv.Command {
	case CommandDefault:
		if err := a.validateResolvedAgent(""); err != nil {
			return err
		}
		return runner.RunDefault(ctx)

	case CommandOnboarding:
		if err := a.validateResolvedAgent(inv.Configure.Agent); err != nil {
			return err
		}
		return runner.RunOnboarding(ctx, inv.Configure)

	case CommandDoctor:
		// `doctor` without `--agent` diagnoses all agents; only validate when `--agent` is explicitly given.
		if strings.TrimSpace(inv.Doctor.Agent) != "" {
			if err := a.validateExplicitAgent(inv.Doctor.Agent); err != nil {
				return err
			}
		}
		return runner.RunDoctor(ctx, inv.Doctor)

	case CommandInstall:
		if err := a.validateResolvedAgent(inv.Install.Agent); err != nil {
			return err
		}
		return runner.RunInstall(ctx, inv.Install)

	case CommandConfigure:
		if err := a.validateResolvedAgent(inv.Configure.Agent); err != nil {
			return err
		}
		return runner.RunConfigure(ctx, inv.Configure)

	case CommandVerify:
		if err := a.validateResolvedAgent(inv.Verify.Agent); err != nil {
			return err
		}
		return runner.RunVerify(ctx, inv.Verify)

	case CommandUninstall:
		// Preserve Engine's `--all` vs `--agent` conflict check before validating `--agent`.
		if !inv.Uninstall.All {
			if err := a.validateResolvedAgent(inv.Uninstall.Agent); err != nil {
				return err
			}
		}
		return runner.RunUninstall(ctx, inv.Uninstall)

	case CommandUpdate:
		return runner.RunUpdate(ctx, inv.Update)

	default:
		return runner.RunDefault(ctx)
	}
}

func (a *App) resolveRuntime() (runner EngineRunner, out io.Writer, ver string) {
	if a.Runner != nil {
		out = a.Out
		if out == nil && a.Engine != nil && a.Engine.UI != nil {
			out = a.Engine.UI.Out
		}
		if out == nil {
			out = io.Discard
		}
		if a.Engine != nil {
			ver = a.Engine.Version
		}
		return a.Runner, out, ver
	}

	if a.Engine == nil {
		a.Engine = &engine.Engine{}
	}
	if a.Engine.UI == nil {
		a.Engine.UI = ui.NewPrinter(nil, nil, nil)
	}
	out = a.Out
	if out == nil {
		out = a.Engine.UI.Out
	}
	return engineRunnerAdapter{eng: a.Engine}, out, a.Engine.Version
}

func (a *App) validateResolvedAgent(flagVal string) error {
	candidate := strings.TrimSpace(flagVal)
	if candidate == "" {
		candidate = strings.TrimSpace(os.Getenv("AGENT_ONBOARD_AGENT"))
	}
	if candidate == "" {
		return nil
	}
	return a.validateExplicitAgent(candidate)
}

// validateExplicitAgent checks explicit `--agent` / `AGENT_ONBOARD_AGENT` values against the
// active Registry BEFORE delegating to Engine so unknown values (such as a mistakenly pasted
// secret in `--agent=<secret>`) are never echoed verbatim into UserError or diagnostic logs (RT-NEW-5).
func (a *App) validateExplicitAgent(candidate string) error {
	norm := strings.ToLower(strings.TrimSpace(candidate))
	if norm == "" {
		return nil
	}

	var supportedIDs []string
	if a.Engine != nil && a.Engine.Registry != nil {
		if _, ok := a.Engine.Registry.Get(norm); ok {
			return nil
		}
		supportedIDs = a.Engine.Registry.IDs()
	} else if a.Runner != nil {
		// Custom mock EngineRunner without an attached Engine.Registry manages its own validation.
		return nil
	} else {
		// Fallback default adapter IDs when Engine.Registry has not yet been initialized.
		if norm == "codex" || norm == "claude" {
			return nil
		}
		supportedIDs = []string{"codex", "claude"}
	}

	return &ui.UserError{
		Title: "不支持的 AI 助手（未知参数值已隐藏）",
		Cause: fmt.Sprintf("当前支持的助手为：%s。", strings.Join(supportedIDs, "、")),
		Fix: []string{
			fmt.Sprintf("请使用 --agent 指定目标助手（可选：%s）。", strings.Join(supportedIDs, " / ")),
			"运行 agent-onboard --help 查看完整用法。",
		},
	}
}
