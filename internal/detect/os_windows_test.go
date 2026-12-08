//go:build windows

package detect

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveWindowsPowerShellPath(t *testing.T) {
	// 1. Custom SystemRoot when binary exists.
	got := resolveWindowsPowerShellPath(`D:\Win`, func(p string) bool {
		return strings.EqualFold(p, `D:\Win\System32\WindowsPowerShell\v1.0\powershell.exe`)
	})
	want := filepath.Join(`D:\Win`, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// 2. Empty SystemRoot defaults to C:\Windows.
	got = resolveWindowsPowerShellPath("", func(p string) bool {
		return strings.EqualFold(p, `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`)
	})
	wantDefault := filepath.Join(`C:\Windows`, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if got != wantDefault {
		t.Fatalf("default root got %q, want %q", got, wantDefault)
	}

	// 3. Falls back to bare "powershell" only if absolute path doesn't exist.
	got = resolveWindowsPowerShellPath(`C:\NonExistent`, func(string) bool { return false })
	if got != "powershell" {
		t.Fatalf("fallback got %q, want %q", got, "powershell")
	}

	// 4. On a real Windows machine, windowsPowerShellPath resolves to an absolute powershell.exe path.
	realPath := windowsPowerShellPath()
	if !filepath.IsAbs(realPath) || !strings.HasSuffix(strings.ToLower(realPath), `powershell.exe`) {
		t.Fatalf("expected absolute powershell.exe on Windows host, got %q", realPath)
	}
}

func TestSanitizePowerShellBaseEnv(t *testing.T) {
	findEnv := func(env []string, key string) (string, bool) {
		for _, entry := range env {
			if entry == "" {
				continue
			}
			start := 0
			if entry[0] == '=' {
				start = 1
			}
			idx := strings.IndexByte(entry[start:], '=')
			if idx < 0 {
				continue
			}
			k := entry[:start+idx]
			v := entry[start+idx+1:]
			if strings.EqualFold(k, key) {
				return v, true
			}
		}
		return "", false
	}

	// 1. Custom SystemRoot with existing Modules dir replaces poisoned PSModulePath.
	base := []string{
		"=C:=C:\\work",
		"SystemRoot=D:\\Win",
		"PSModulePath=C:\\Users\\me\\Documents\\PowerShell\\Modules;C:\\Program Files\\PowerShell\\7\\Modules",
		"PATH=C:\\Tools",
	}
	wantModules := filepath.Join(`D:\Win`, "System32", "WindowsPowerShell", "v1.0", "Modules")
	got := sanitizePowerShellBaseEnv(base, func(p string) bool {
		return strings.EqualFold(p, wantModules)
	})
	if v, ok := findEnv(got, "PSModulePath"); !ok || v != wantModules {
		t.Fatalf("PSModulePath = (%q, ok=%v), want %q", v, ok, wantModules)
	}
	if v, ok := findEnv(got, "PATH"); !ok || v != `C:\Tools` {
		t.Fatalf("PATH = (%q, ok=%v), want C:\\Tools", v, ok)
	}
	if v, ok := findEnv(got, "=C:"); !ok || v != `C:\work` {
		t.Fatalf("=C: = (%q, ok=%v), want C:\\work", v, ok)
	}

	// 2. Missing SystemRoot falls back to WINDIR, then C:\Windows.
	baseWinDir := []string{
		"WINDIR=E:\\WinAlt",
		"PSMODULEPATH=C:\\poison",
	}
	wantWinDirModules := filepath.Join(`E:\WinAlt`, "System32", "WindowsPowerShell", "v1.0", "Modules")
	gotWinDir := sanitizePowerShellBaseEnv(baseWinDir, func(p string) bool {
		return strings.EqualFold(p, wantWinDirModules)
	})
	if v, ok := findEnv(gotWinDir, "PSModulePath"); !ok || v != wantWinDirModules {
		t.Fatalf("WINDIR fallback PSModulePath = (%q, ok=%v), want %q", v, ok, wantWinDirModules)
	}

	// 3. When canonical Modules dir does not exist, PSModulePath is completely unset.
	gotMissing := sanitizePowerShellBaseEnv([]string{"PSModulePath=C:\\poison"}, func(string) bool {
		return false
	})
	if v, ok := findEnv(gotMissing, "PSModulePath"); ok {
		t.Fatalf("expected PSModulePath unset when modules dir absent, got %q", v)
	}
}

func TestResolveControlledFolderAccessState(t *testing.T) {
	type regResult struct {
		val    uint32
		exists bool
		err    error
	}
	makeReader := func(table map[string]regResult) func(subkey, valueName string) (uint32, bool, error) {
		return func(subkey, valueName string) (uint32, bool, error) {
			if valueName != cfaValueName {
				t.Fatalf("unexpected valueName %q", valueName)
			}
			r := table[subkey]
			return r.val, r.exists, r.err
		}
	}

	cases := []struct {
		name  string
		table map[string]regResult
		want  string
	}{
		{
			name: "policy_zero_overrides_local_enabled",
			table: map[string]regResult{
				cfaPolicySubkey:   {val: 0, exists: true},
				cfaDefenderSubkey: {val: 1, exists: true},
			},
			want: "off",
		},
		{
			name: "policy_missing_falls_back_to_local_enabled",
			table: map[string]regResult{
				cfaPolicySubkey:   {val: 0, exists: false},
				cfaDefenderSubkey: {val: 1, exists: true},
			},
			want: "enabled",
		},
		{
			name: "policy_audit_overrides_local_enabled",
			table: map[string]regResult{
				cfaPolicySubkey:   {val: 2, exists: true},
				cfaDefenderSubkey: {val: 1, exists: true},
			},
			want: "audit",
		},
		{
			name: "neither_exists_is_off",
			table: map[string]regResult{
				cfaPolicySubkey:   {exists: false},
				cfaDefenderSubkey: {exists: false},
			},
			want: "off",
		},
		{
			name: "policy_read_error_is_unknown",
			table: map[string]regResult{
				cfaPolicySubkey:   {err: errors.New("access denied")},
				cfaDefenderSubkey: {val: 1, exists: true},
			},
			want: "unknown",
		},
		{
			name: "local_read_error_is_unknown",
			table: map[string]regResult{
				cfaPolicySubkey:   {exists: false},
				cfaDefenderSubkey: {err: errors.New("access denied")},
			},
			want: "unknown",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveControlledFolderAccessState(makeReader(tc.table))
			if got != tc.want {
				t.Fatalf("resolveControlledFolderAccessState = %q, want %q", got, tc.want)
			}
		})
	}
}
