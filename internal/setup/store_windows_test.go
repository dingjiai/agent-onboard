//go:build windows

package setup

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/install"
)

func TestRunElevatedRemoveStoreAppxNoTempLogClobber(t *testing.T) {
	orig := runElevatedWaitStoreAppxFn
	t.Cleanup(func() { runElevatedWaitStoreAppxFn = orig })

	var gotArgs []string
	var retCode uint32
	var retErr error
	runElevatedWaitStoreAppxFn = func(_ context.Context, _ string, args []string) (uint32, error) {
		gotArgs = args
		return retCode, retErr
	}

	inner := buildRemoveStoreAppxCommand("OpenAI.Codex_26.1209.4107.0_x64__2p2nqsd0c76g0")
	if _, err := runElevatedRemoveStoreAppx(context.Background(), `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, inner); err != nil {
		t.Fatalf("expected success on exit code 0, got %v", err)
	}
	script := gotArgs[len(gotArgs)-1]
	if !strings.HasPrefix(script, cmdutil.PSModulePathPin) {
		t.Fatalf("missing PSModulePathPin: %s", script)
	}
	if strings.Contains(strings.ToLower(script), "out-file") || strings.Contains(strings.ToLower(script), "remove-appx-") {
		t.Fatalf("elevated command must not write to a user-owned temp log file: %s", script)
	}

	retCode = 5
	if _, err := runElevatedRemoveStoreAppx(context.Background(), `ps`, inner); err == nil || !strings.Contains(err.Error(), "code 5") {
		t.Fatalf("expected exit code 5 error, got %v", err)
	}
	retCode, retErr = 1223, install.ErrElevationCanceled
	if _, err := runElevatedRemoveStoreAppx(context.Background(), `ps`, inner); !errors.Is(err, install.ErrElevationCanceled) {
		t.Fatalf("expected ErrElevationCanceled, got %v", err)
	}
}
