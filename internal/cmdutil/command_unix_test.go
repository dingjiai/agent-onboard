//go:build !windows

package cmdutil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func isDeadOrZombiePID(pid int) bool {
	err := syscall.Kill(pid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return true
	}
	if data, rErr := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); rErr == nil {
		if idx := strings.LastIndexByte(string(data), ')'); idx >= 0 {
			fields := strings.Fields(string(data)[idx+1:])
			if len(fields) > 0 && (fields[0] == "Z" || fields[0] == "X") {
				return true
			}
		}
	}
	return false
}

func TestRunCommand_UnixProcessGroupKillsGrandchildTree(t *testing.T) {
	tmpDir := t.TempDir()
	pidFile := filepath.Join(tmpDir, "grandchild.pid")
	script := filepath.Join(tmpDir, "spawn-tree.sh")
	body := "#!/bin/sh\nsleep 30 &\necho $! > \"" + pidFile + "\"\nwait\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	cmd, err := PrepareCommand(ctx, script, nil, nil)
	if err != nil {
		t.Fatalf("PrepareCommand: %v", err)
	}
	cmd.WaitDelay = 200 * time.Millisecond

	_, runErr := CombinedOutput(cmd)
	if runErr == nil {
		t.Fatalf("expected timeout error, got nil")
	}

	rawPID, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("expected grandchild pid file %q: %v", pidFile, err)
	}
	grandPID, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil || grandPID <= 0 {
		t.Fatalf("invalid grandchild pid %q: %v", string(rawPID), err)
	}
	t.Cleanup(func() { _ = syscall.Kill(grandPID, syscall.SIGKILL) })

	deadline := time.Now().Add(1500 * time.Millisecond)
	for {
		if isDeadOrZombiePID(grandPID) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("grandchild pid %d survived process-group kill", grandPID)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestPrepareCommandWithBaseEnv_UnixResolvesCustomPATH(t *testing.T) {
	binDir := t.TempDir()
	tool := filepath.Join(binDir, "my.custom.tool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\necho CUSTOM_UNIX_OK\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd, err := PrepareCommandWithBaseEnv(
		context.Background(),
		` "`+"my.custom.tool"+`" `,
		nil,
		[]string{"PATH=" + binDir},
		nil,
	)
	if err != nil {
		t.Fatalf("PrepareCommandWithBaseEnv: %v", err)
	}
	out, err := CombinedOutput(cmd)
	if err != nil {
		t.Fatalf("CombinedOutput: %v (%s)", err, string(out))
	}
	if strings.TrimSpace(string(out)) != "CUSTOM_UNIX_OK" {
		t.Fatalf("unexpected output: %q", string(out))
	}
}
