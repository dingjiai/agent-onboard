//go:build windows

package install

import (
	"strings"
	"testing"
)

func TestBuildDeferredSelfDeleteSpecUsesRetryLoopAndEnvVars(t *testing.T) {
	weirdHome := `C:\Users\alice %OS% & (1) !bang!\AppData\Local\agent-onboard`
	weirdBin := weirdHome + `\bin`
	weirdExe := weirdBin + `\agent-onboard.exe`

	cmdLine, extraEnv := buildDeferredSelfDeleteSpec(`C:\Windows\System32\cmd.exe`, weirdExe, weirdBin, weirdHome)

	if !strings.Contains(cmdLine, `/d /v:off /c`) {
		t.Fatalf("expected /d /v:off /c in cmdLine: %s", cmdLine)
	}
	if !strings.Contains(cmdLine, `for /L %i in (1,1,60)`) {
		t.Fatalf("expected bounded retry loop in cmdLine: %s", cmdLine)
	}
	if !strings.Contains(cmdLine, `%AO_DEL_EXE%`) || !strings.Contains(cmdLine, `%AO_DEL_BIN%`) || !strings.Contains(cmdLine, `%AO_DEL_HOME%`) {
		t.Fatalf("expected env var placeholders in cmdLine: %s", cmdLine)
	}
	// Raw user paths must NOT be interpolated directly into cmdLine (passed via env vars instead).
	if strings.Contains(cmdLine, `alice`) {
		t.Fatalf("user path must not be embedded raw in cmdLine: %s", cmdLine)
	}

	envJoined := strings.Join(extraEnv, "\n")
	for _, want := range []string{
		"AO_DEL_EXE=" + weirdExe,
		"AO_DEL_OLD=" + weirdExe + ".old",
		"AO_DEL_BIN=" + weirdBin,
		"AO_DEL_HOME=" + weirdHome,
	} {
		if !strings.Contains(envJoined, want) {
			t.Fatalf("missing expected env var %q in:\n%s", want, envJoined)
		}
	}
}
