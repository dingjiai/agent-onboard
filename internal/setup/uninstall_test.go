package setup

import (
	"context"
	"errors"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestUninstallManagedStoreAppAllowlistAndSiblingBackupPreservation(t *testing.T) {
	r := &Runner{TargetOS: "windows"}
	err := r.UninstallManagedStoreApp(context.Background(), catalog.ComponentCodexApp, "OpenAI.ChatGPT")
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected allowlist UserError for OpenAI.ChatGPT, got %v", err)
	}

	st := state.New("0.2.0-test")
	cli := st.EnsureTarget(catalog.ComponentCodexCLI)
	cli.AuthScope = catalog.AuthScopeCodex
	cli.BackupDir = "/tmp/codex-bak"
	cli.ConfigHome = "/tmp/codex-home"
	app := st.EnsureTarget(catalog.ComponentCodexApp)
	app.AuthScope = catalog.AuthScopeCodex

	PreserveSiblingAuthScopeBackup(st, catalog.ComponentCodexCLI, catalog.AuthScopeCodex)
	if app.BackupDir != "/tmp/codex-bak" || app.ConfigHome != "/tmp/codex-home" {
		t.Fatalf("sibling backup metadata not preserved: %+v", app)
	}
}
