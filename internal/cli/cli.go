// Package cli provides single-pass stdlib-flag CLI parsing (`Parse -> Invocation`),
// help/version rendering, secret-echo hardening, and narrow command dispatch into Engine.
package cli

import (
	"context"
	"io"

	"github.com/dingjiai/agent-onboard/internal/engine"
)

// App wraps single-pass CLI parsing and dispatches parsed Invocations into Engine.
type App struct {
	Engine      *engine.Engine
	Runner      EngineRunner // Optional narrow runner override for pure dispatch tests; defaults to Engine.
	GUILauncher func(ctx context.Context, eng *engine.Engine) error
	Out         io.Writer // Optional output override when Runner is used without Engine.
	Commit      string
	Date        string
}

// Run parses args in a single pass and executes the resolved Invocation.
func (a *App) Run(ctx context.Context, args []string) error {
	inv, err := Parse(args)
	if err != nil {
		return err
	}
	return a.RunInvocation(ctx, inv)
}
