package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/dingjiai/agent-onboard/internal/cli"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

var (
	version = "0.1.0-dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	printer := ui.NewPrinter(os.Stdin, os.Stdout, os.Stderr)
	app := &cli.App{
		Engine: &engine.Engine{
			Version: version,
			UI:      printer,
		},
		Commit: commit,
		Date:   date,
	}

	err := app.Run(ctx, os.Args[1:])
	if err != nil {
		ui.RenderError(os.Stderr, err, printer.Secrets()...)
	}
	ui.PauseBeforeExit(os.Stdin, os.Stdout)
	os.Exit(ui.ErrorExitCode(err))
}
