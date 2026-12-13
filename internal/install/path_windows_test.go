//go:build windows

package install

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"golang.org/x/sys/windows/registry"
)

func TestChooseWindowsPathRegType(t *testing.T) {
	cases := []struct {
		name       string
		origType   uint32
		origExists bool
		origValue  string
		value      string
		want       uint32
	}{
		{
			name:       "existing_REG_SZ_without_percent_preserves_REG_SZ",
			origType:   registry.SZ,
			origExists: true,
			origValue:  `C:\Tools`,
			value:      `C:\Users\Alice\bin;C:\Tools`,
			want:       registry.SZ,
		},
		{
			name:       "existing_REG_SZ_with_new_env_var_upgrades_to_EXPAND_SZ",
			origType:   registry.SZ,
			origExists: true,
			origValue:  `C:\Tools`,
			value:      `%LOCALAPPDATA%\agent-onboard\node;C:\Tools`,
			want:       registry.EXPAND_SZ,
		},
		{
			name:       "existing_REG_SZ_with_preexisting_literal_percent_var_preserves_REG_SZ",
			origType:   registry.SZ,
			origExists: true,
			origValue:  `%FOO%\bar;C:\Tools`,
			value:      `C:\Users\Alice\bin;%FOO%\bar;C:\Tools`,
			want:       registry.SZ,
		},
		{
			name:       "existing_EXPAND_SZ_stays_EXPAND_SZ",
			origType:   registry.EXPAND_SZ,
			origExists: true,
			origValue:  `C:\Tools`,
			value:      `C:\Users\Alice\bin;C:\Tools`,
			want:       registry.EXPAND_SZ,
		},
		{
			name:       "missing_value_defaults_to_EXPAND_SZ",
			origType:   0,
			origExists: false,
			origValue:  "",
			value:      `C:\Users\Alice\bin`,
			want:       registry.EXPAND_SZ,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := chooseWindowsPathRegType(tc.origType, tc.origExists, tc.origValue, tc.value); got != tc.want {
				t.Fatalf("chooseWindowsPathRegType(%d, %v, %q, %q) = %d, want %d",
					tc.origType, tc.origExists, tc.origValue, tc.value, got, tc.want)
			}
		})
	}
}

func TestBroadcastEnvChangeCapsHungWait(t *testing.T) {
	origCallFn := broadcastEnvCallFn
	origTimeout := broadcastEnvTimeout
	t.Cleanup(func() {
		broadcastEnvCallFn = origCallFn
		broadcastEnvTimeout = origTimeout
	})

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	broadcastEnvTimeout = 50 * time.Millisecond
	broadcastEnvCallFn = func() {
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}

	start := time.Now()
	broadcastEnvChange()
	elapsed := time.Since(start)
	if elapsed >= 250*time.Millisecond {
		t.Fatalf("broadcastEnvChange waited %v, expected <= 250ms cap on hung window", elapsed)
	}

	// Fast completion returns immediately without waiting for timeout.
	broadcastEnvTimeout = 2 * time.Second
	broadcastEnvCallFn = func() {}
	startFast := time.Now()
	broadcastEnvChange()
	if fastElapsed := time.Since(startFast); fastElapsed >= 250*time.Millisecond {
		t.Fatalf("fast broadcastEnvChange took %v, expected immediate return", fastElapsed)
	}
}

func TestSameDirAndFilePathHandlesShortPathAndJunction(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	base := t.TempDir()

	// Empty path guard and drive root safety.
	if fsutil.SamePath("", base) || fsutil.SamePath(base, "") || fsutil.SamePath("", "") {
		t.Fatalf("samePath must return false when either input is empty")
	}
	if got := normalizeDirPath(`C:\`); got != `C:\` {
		t.Fatalf("normalizeDirPath(`C:\\`) = %q, want `C:\\`", got)
	}
	if !fsutil.SamePath(`C:\`, `c:\`) {
		t.Fatalf("expected drive root case-insensitive match")
	}

	appHome := filepath.Join(base, "Long App Home Folder Name")
	binDir := filepath.Join(appHome, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realExe := filepath.Join(binDir, "agent-onboard.exe")
	if err := os.WriteFile(realExe, []byte("self-binary-v1"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. NTFS Junction equivalence (dir, file, EnsureSelfInstalled skip, and CleanUninstall runningFromBinDir).
	junctionDir := filepath.Join(base, "bin-junction")
	cmd := exec.Command(resolveSystemExe("cmd.exe"), "/d", "/c", "mklink", "/J", junctionDir, binDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mklink /J failed: %v (%s)", err, string(out))
	}
	t.Cleanup(func() { _ = os.Remove(junctionDir) })

	junctionExe := filepath.Join(junctionDir, "agent-onboard.exe")
	if !sameDirPath(junctionDir, binDir) {
		t.Fatalf("expected sameDirPath(%q, %q) == true for NTFS junction", junctionDir, binDir)
	}
	if !fsutil.SamePath(junctionExe, realExe) {
		t.Fatalf("expected sameFilePath(%q, %q) == true for file inside NTFS junction", junctionExe, realExe)
	}

	// CleanUninstallWithOptions must detect runningFromBinDir via junction and invoke DeferredSelfDelete.
	st := state.New("0.1.0")
	pathStore := &memPathStore{val: filepath.Join(base, "existing")}
	var deferredCalled bool
	if err := CleanUninstallWithOptions(context.Background(), appHome, st, UninstallOptions{
		PathStore:  pathStore,
		CurrentExe: junctionExe,
		DeferredSelfDelete: func(_, _, _ string) error {
			deferredCalled = true
			return nil
		},
	}); err != nil {
		t.Fatalf("CleanUninstallWithOptions via junction: %v", err)
	}
	if !deferredCalled {
		t.Fatalf("expected DeferredSelfDelete invoked when CurrentExe is inside NTFS junction to binDir")
	}

	// 2. Windows 8.3 short path equivalence (when 8.3 names are enabled on the temp volume).
	if shortDir, ok := tryWindowsShortPath(binDir); ok && shortDir != "" && !strings.EqualFold(shortDir, binDir) {
		if !sameDirPath(shortDir, binDir) {
			t.Fatalf("expected sameDirPath(%q, %q) == true for 8.3 short path", shortDir, binDir)
		}
		shortExe := filepath.Join(shortDir, "agent-onboard.exe")
		if !fsutil.SamePath(shortExe, realExe) {
			t.Fatalf("expected sameFilePath(%q, %q) == true for 8.3 short file path", shortExe, realExe)
		}
	}
}

func TestChooseWindowsPathRegTypeLiteralPercentAndExpandRegistryPathList(t *testing.T) {
	// 1. Literal '%' in REG_SZ must NOT upgrade REG_SZ to REG_EXPAND_SZ (INS-P1-7).
	literalPercentCases := []string{
		`C:\Users\100%dev\bin;C:\Tools`,
		`C:\a%1;C:\b%2`,
		`"C:\Program Files\100%Foo;Bar";C:\Tools`,
		`C:\Users\alice\50%\tools;C:\Users\alice\75%\bin`,
	}
	for _, val := range literalPercentCases {
		if got := chooseWindowsPathRegType(registry.SZ, true, "", val); got != registry.SZ {
			t.Fatalf("literal '%%' value %q upgraded REG_SZ to %d; expected registry.SZ (%d)", val, got, registry.SZ)
		}
	}

	// Well-formed %VAR% references inside a newly added entry DO upgrade REG_SZ -> REG_EXPAND_SZ.
	envVarCases := []string{
		`%LOCALAPPDATA%\agent-onboard\bin;C:\Tools`,
		`C:\Users\100%dev\%TEMP%\bin`,
		`%ProgramFiles(x86)%\Vendor\Bin`,
	}
	for _, val := range envVarCases {
		if got := chooseWindowsPathRegType(registry.SZ, true, `C:\Tools`, val); got != registry.EXPAND_SZ {
			t.Fatalf("env-var value %q got type %d, expected registry.EXPAND_SZ (%d)", val, got, registry.EXPAND_SZ)
		}
	}

	// 2. expandRegistryPathList expands per-entry ONLY when expandVars == true.
	t.Setenv("AO_TEST_EXP_DIR", `C:\ExpandedDir`)
	rawMixed := `%AO_TEST_EXP_DIR%\bin;C:\a%1;C:\b%2;"C:\Program Files\Foo;Bar"`

	if gotNoExpand := expandRegistryPathList(rawMixed, false); gotNoExpand != rawMixed {
		t.Fatalf("expandRegistryPathList(expandVars=false) mutated REG_SZ value: got %q, want %q", gotNoExpand, rawMixed)
	}

	gotExpanded := expandRegistryPathList(rawMixed, true)
	wantExpanded := `C:\ExpandedDir\bin;C:\a%1;C:\b%2;"C:\Program Files\Foo;Bar"`
	if gotExpanded != wantExpanded {
		t.Fatalf("expandRegistryPathList(expandVars=true) = %q, want %q", gotExpanded, wantExpanded)
	}

	// 3. typedPathStore with REG_SZ (expandVars=false) preserves literal %AO_TEST_EXP_DIR% in store.
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	literalDir := filepath.Join(t.TempDir(), "100%dev", "bin")
	regSZStore := &spyPathStore{
		val:        `%AO_TEST_EXP_DIR%\bin;C:\a%1;C:\b%2`,
		expandVars: false,
		hasMode:    true,
	}
	added, err := AddUserPathEntries(regSZStore, []string{`C:\ExpandedDir\bin`, literalDir})
	if err != nil {
		t.Fatalf("AddUserPathEntries on REG_SZ typedPathStore: %v", err)
	}
	// Because REG_SZ does NOT expand `%AO_TEST_EXP_DIR%\bin`, `C:\ExpandedDir\bin` is distinct.
	if len(added) != 2 {
		t.Fatalf("expected 2 entries added on unexpanded REG_SZ store, got %v", added)
	}
	if err := RemoveUserPathEntries(regSZStore, added); err != nil {
		t.Fatalf("RemoveUserPathEntries on REG_SZ typedPathStore: %v", err)
	}
	if regSZStore.val != `%AO_TEST_EXP_DIR%\bin;C:\a%1;C:\b%2` {
		t.Fatalf("expected REG_SZ store restored verbatim, got %q", regSZStore.val)
	}
}

func TestTryWindowsShortPathExtendedLengthPaths(t *testing.T) {
	base := t.TempDir()
	// Construct a >= 270-char deep directory hierarchy inside t.TempDir() using \\?\ prefix (RT-NEW-10).
	cur := base
	for len(cur) < 280 {
		cur = filepath.Join(cur, "very_long_nested_segment_for_shortpath_test")
	}
	extDir, _ := toExtendedShortPathInput(cur)
	if !strings.HasPrefix(extDir, `\\?\`) {
		t.Fatalf("expected \\\\?\\ prefix from toExtendedShortPathInput, got %q", extDir)
	}
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatalf("MkdirAll extended path (%d chars): %v", len(extDir), err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(extDir) })

	if gotShort, ok := tryWindowsShortPath(cur); ok {
		if strings.HasPrefix(gotShort, `\\?\`) {
			t.Fatalf("expected non-extended input to strip \\\\?\\ output prefix, got %q", gotShort)
		}
	}
	if gotExtShort, ok := tryWindowsShortPath(extDir); ok {
		if !strings.HasPrefix(gotExtShort, `\\?\`) {
			t.Fatalf("expected extended input to preserve \\\\?\\ output prefix, got %q", gotExtShort)
		}
	}

	uncExt, had := toExtendedShortPathInput(`\\server\share\dir\file.exe`)
	if had || uncExt != `\\?\UNC\server\share\dir\file.exe` {
		t.Fatalf("UNC toExtendedShortPathInput = (%q, %v), want (`\\\\?\\UNC\\server\\share\\dir\\file.exe`, false)", uncExt, had)
	}
	if stripped := stripExtendedShortPathOutput(uncExt); stripped != `\\server\share\dir\file.exe` {
		t.Fatalf("stripExtendedShortPathOutput(UNC) = %q", stripped)
	}
}
