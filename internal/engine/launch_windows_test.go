//go:build windows

package engine

import (
	"reflect"
	"testing"
)

func TestBuildCmdStartArgsUsesExplicitEmptyTitle(t *testing.T) {
	psArgs := buildCmdStartArgs(`C:\Users\Alice\Desktop\AI-Workspace`, `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, `C:\Windows\System32\cmd.exe`, "codex")
	wantPS := []string{"/c", "start", "", "/D", `C:\Users\Alice\Desktop\AI-Workspace`, `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, "-NoExit", "-ExecutionPolicy", "Bypass", "-Command", "codex"}
	if !reflect.DeepEqual(psArgs, wantPS) {
		t.Fatalf("buildCmdStartArgs(ps) = %v, want %v", psArgs, wantPS)
	}

	cmdArgs := buildCmdStartArgs(`C:\Users\Alice\Desktop\AI-Workspace`, "", `C:\Windows\System32\cmd.exe`, "claude")
	wantCmd := []string{"/c", "start", "", "/D", `C:\Users\Alice\Desktop\AI-Workspace`, `C:\Windows\System32\cmd.exe`, "/k", "claude"}
	if !reflect.DeepEqual(cmdArgs, wantCmd) {
		t.Fatalf("buildCmdStartArgs(cmd) = %v, want %v", cmdArgs, wantCmd)
	}
}
