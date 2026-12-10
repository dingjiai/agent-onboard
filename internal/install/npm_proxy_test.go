package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncNpmCmdProxyAndPinPreservation(t *testing.T) {
	dir := t.TempDir()
	cmdPath := filepath.Join(dir, "codex.cmd")
	rawNpmShim := strings.Join([]string{
		"@ECHO off",
		"GOTO start",
		":find_dp0",
		"SET dp0=%~dp0",
		"EXIT /b",
		":start",
		"SETLOCAL",
		"CALL :find_dp0",
		`IF EXIST "%dp0%\node.exe" (`,
		`  SET "_prog=%dp0%\node.exe"`,
		") ELSE (",
		`  SET "_prog=node"`,
		")",
		`endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & "%_prog%"  "%dp0%\node_modules\@openai\codex\bin\codex.js" %*`,
		"",
	}, "\r\n")
	if err := os.WriteFile(cmdPath, []byte(rawNpmShim), 0o755); err != nil {
		t.Fatal(err)
	}

	// Inherit when no proxy block exists must be a no-op (file untouched).
	if err := SyncNpmCmdProxy(cmdPath, "inherit", "", ""); err != nil {
		t.Fatalf("inherit no-op failed: %v", err)
	}
	got, _ := os.ReadFile(cmdPath)
	if string(got) != rawNpmShim {
		t.Fatal("inherit without proxy block should not modify raw npm shim")
	}

	// Batch injection rejection.
	for _, bad := range []string{"http://127.0.0.1:7890\" & calc", "http://127.0.0.1:7890\ncalc"} {
		if err := SyncNpmCmdProxy(cmdPath, "proxy", bad, ""); err == nil {
			t.Fatalf("expected injection error for %q", bad)
		}
	}

	// Proxy mode with %40 percent-encoded password on raw system-Node shim:
	// must normalize without managed-node marker, escape % -> %%, and strip endLocal.
	if err := SyncNpmCmdProxy(cmdPath, "proxy", "http://u:p%40ss@127.0.0.1:7897", ""); err != nil {
		t.Fatalf("SyncNpmCmdProxy(proxy) failed: %v", err)
	}
	got, _ = os.ReadFile(cmdPath)
	s := string(got)
	if strings.Contains(s, managedNodeShimMarker) {
		t.Fatalf("system-Node normalized shim must NOT include %s:\n%s", managedNodeShimMarker, s)
	}
	if strings.Contains(strings.ToLower(s), "endlocal") {
		t.Fatalf("normalized shim must not keep endLocal before %%_prog%%:\n%s", s)
	}
	if !strings.Contains(s, `SET "HTTP_PROXY=http://u:p%%40ss@127.0.0.1:7897"`) ||
		!strings.Contains(s, `SET "HTTPS_PROXY=http://u:p%%40ss@127.0.0.1:7897"`) ||
		!strings.Contains(s, `SET "NODE_USE_ENV_PROXY=1"`) {
		t.Fatalf("expected percent-escaped HTTP(S)_PROXY and NODE_USE_ENV_PROXY:\n%s", s)
	}
	if err := SyncNpmCmdProxy(cmdPath, "proxy", "socks5://127.0.0.1:10808", ""); err == nil {
		t.Fatal("expected SyncNpmCmdProxy to reject socks5 proxy")
	}

	// PinNpmCmdToManagedNode must preserve existing proxy block; subsequent SyncNpmCmdProxy must preserve managed-node marker.
	nodeDir := filepath.Join(dir, "node")
	if err := PinNpmCmdToManagedNode(cmdPath, nodeDir); err != nil {
		t.Fatalf("PinNpmCmdToManagedNode failed: %v", err)
	}
	got, _ = os.ReadFile(cmdPath)
	s = string(got)
	if !strings.Contains(s, managedNodeShimMarker) || !strings.Contains(s, proxyShimBeginMarker) || !strings.Contains(s, `p%%40ss`) {
		t.Fatalf("PinNpmCmdToManagedNode lost proxy block:\n%s", s)
	}
	if err := SyncNpmCmdProxy(cmdPath, "direct", "", ""); err != nil {
		t.Fatalf("SyncNpmCmdProxy(direct) failed: %v", err)
	}
	got, _ = os.ReadFile(cmdPath)
	if !strings.Contains(string(got), managedNodeShimMarker) || !strings.Contains(string(got), `SET "HTTP_PROXY="`) || !strings.Contains(string(got), `SET "NODE_USE_ENV_PROXY="`) || !strings.Contains(string(got), `SET "NO_PROXY=*"`) {
		t.Fatalf("expected direct mode to preserve managed-node marker, clear proxy env vars, and set NO_PROXY=*:\n%s", string(got))
	}

	// Inherit strips proxy block cleanly.
	if err := SyncNpmCmdProxy(cmdPath, "inherit", "", ""); err != nil {
		t.Fatalf("SyncNpmCmdProxy(inherit) failed: %v", err)
	}
	got, _ = os.ReadFile(cmdPath)
	if strings.Contains(string(got), proxyShimBeginMarker) || strings.Contains(string(got), "HTTP_PROXY") {
		t.Fatalf("inherit should strip proxy block:\n%s", string(got))
	}

	// UTF-8 BOM in .cmd shim must be stripped cleanly on SyncNpmCmdProxy.
	bomCmd := filepath.Join(dir, "bom.cmd")
	if err := os.WriteFile(bomCmd, []byte(utf8BOM+rawNpmShim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := SyncNpmCmdProxy(bomCmd, "direct", "", ""); err != nil {
		t.Fatalf("SyncNpmCmdProxy on BOM .cmd failed: %v", err)
	}
	gotBOM, _ := os.ReadFile(bomCmd)
	if strings.HasPrefix(string(gotBOM), utf8BOM) || !strings.Contains(string(gotBOM), `SET "NO_PROXY=*"`) {
		t.Fatalf("expected BOM stripped and NO_PROXY=* injected:\n%q", string(gotBOM))
	}

	// POSIX shell shim (Windows Git Bash): LF-only idempotent proxy/direct/inherit sync, ignoring non-sh files.
	shPath := filepath.Join(dir, "codex")
	rawSh := "#!/bin/sh\nbasedir=$(dirname \"$0\")\nexec node \"$basedir/codex.js\" \"$@\"\n"
	if err := os.WriteFile(shPath, []byte(rawSh), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := SyncNpmShProxy(shPath, "proxy", "http://127.0.0.1:7897", ""); err != nil {
		t.Fatalf("SyncNpmShProxy(proxy) failed: %v", err)
	}
	gotSh, _ := os.ReadFile(shPath)
	shStr := string(gotSh)
	if strings.Contains(shStr, "\r\n") || !strings.HasPrefix(shStr, "#!/bin/sh\n") || !strings.Contains(shStr, "export HTTPS_PROXY='http://127.0.0.1:7897'") {
		t.Fatalf("unexpected POSIX shim after proxy sync:\n%q", shStr)
	}
	if err := SyncNpmShProxy(shPath, "direct", "", ""); err != nil {
		t.Fatalf("SyncNpmShProxy(direct) failed: %v", err)
	}
	gotSh, _ = os.ReadFile(shPath)
	if !strings.Contains(string(gotSh), "export NO_PROXY='*'") || strings.Contains(string(gotSh), "\r\n") {
		t.Fatalf("unexpected POSIX shim after direct sync:\n%q", string(gotSh))
	}
	if err := SyncNpmShProxy(shPath, "inherit", "", ""); err != nil {
		t.Fatalf("SyncNpmShProxy(inherit) failed: %v", err)
	}
	gotSh, _ = os.ReadFile(shPath)
	if string(gotSh) != rawSh {
		t.Fatalf("expected POSIX shim restored to original after inherit:\ngot:\n%q\nwant:\n%q", string(gotSh), rawSh)
	}

	// sanitizeNpmBaseEnv must strip NODE_USE_ENV_PROXY.
	cleanedEnv := sanitizeNpmBaseEnv([]string{"PATH=C:\\bin", "NODE_USE_ENV_PROXY=1", "NODE_OPTIONS=--max-old-space-size=4096"})
	for _, kv := range cleanedEnv {
		if strings.HasPrefix(kv, "NODE_USE_ENV_PROXY=") {
			t.Fatalf("sanitizeNpmBaseEnv leaked NODE_USE_ENV_PROXY: %v", cleanedEnv)
		}
	}
}
