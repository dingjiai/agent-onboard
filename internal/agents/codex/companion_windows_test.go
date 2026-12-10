//go:build windows

package codex

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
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

	gotMissing := sanitizePowerShellBaseEnv([]string{"PSModulePath=C:\\poison"}, func(string) bool {
		return false
	})
	if v, ok := findEnv(gotMissing, "PSModulePath"); ok {
		t.Fatalf("expected PSModulePath unset when modules dir absent, got %q", v)
	}
}

type fakeAppModelFileInfo struct {
	name  string
	isDir bool
}

func (f fakeAppModelFileInfo) Name() string { return f.name }
func (f fakeAppModelFileInfo) Size() int64  { return 0 }
func (f fakeAppModelFileInfo) Mode() fs.FileMode {
	if f.isDir {
		return fs.ModeDir | 0o755
	}
	return 0o644
}
func (f fakeAppModelFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeAppModelFileInfo) IsDir() bool        { return f.isDir }
func (f fakeAppModelFileInfo) Sys() any           { return nil }

func TestCodexAppFileCandidatesEmptyAndRelativeEnv(t *testing.T) {
	emptyCases := []struct {
		name         string
		localAppData string
		progFiles    string
	}{
		{"both_empty", "", ""},
		{"both_whitespace", "   ", "\t\r\n"},
		{"relative_paths", "Programs", "Codex"},
		{"drive_relative_paths", `\Programs`, `\Program Files`},
		{"dot_relative_paths", `.\AppData\Local`, `..\Program Files`},
	}
	for _, tc := range emptyCases {
		t.Run(tc.name, func(t *testing.T) {
			got := codexAppFileCandidates(tc.localAppData, tc.progFiles)
			if len(got) != 0 {
				t.Fatalf("codexAppFileCandidates(%q, %q) = %v, want 0 candidates", tc.localAppData, tc.progFiles, got)
			}
		})
	}

	gotLocalOnly := codexAppFileCandidates(`C:\Users\Alice\AppData\Local`, `\Program Files`)
	if len(gotLocalOnly) != 2 {
		t.Fatalf("expected 2 local Codex.exe candidates, got %d: %v", len(gotLocalOnly), gotLocalOnly)
	}
	for _, p := range gotLocalOnly {
		if !filepath.IsAbs(p) || strings.Contains(strings.ToLower(p), "chatgpt") {
			t.Fatalf("unexpected candidate %q", p)
		}
	}

	gotBoth := codexAppFileCandidates(`C:\Users\Alice\AppData\Local`, `C:\Program Files`)
	if len(gotBoth) != 3 {
		t.Fatalf("expected 3 Codex.exe candidates for valid abs paths, got %d: %v", len(gotBoth), gotBoth)
	}
	for _, p := range gotBoth {
		if !filepath.IsAbs(p) || strings.Contains(strings.ToLower(p), "chatgpt") {
			t.Fatalf("unexpected candidate %q", p)
		}
	}
}

func TestDetectCodexAppFromAppModel(t *testing.T) {
	t.Run("skips_runtime_framework_and_picks_real_codex_package", func(t *testing.T) {
		subkeys := []string{
			"Microsoft.WindowsTerminal_1.22.0_x64__8wekyb3d8bbwe",
			"OpenAI.CodexPrimaryRuntime.v26-1123-915-0_26.1123.915.0_x64__3k8sg7r9htsxt",
			"OpenAI.CodexPrimaryRuntime.v26-1130-87-0_26.1130.87.0_x64__3k8sg7r9htsxt",
			"OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0",
		}
		roots := map[string]string{
			"OpenAI.CodexPrimaryRuntime.v26-1123-915-0_26.1123.915.0_x64__3k8sg7r9htsxt": `C:\Program Files\WindowsApps\OpenAI.CodexPrimaryRuntime.v26-1123-915-0_26.1123.915.0_x64__3k8sg7r9htsxt`,
			"OpenAI.CodexPrimaryRuntime.v26-1130-87-0_26.1130.87.0_x64__3k8sg7r9htsxt":   `C:\Program Files\WindowsApps\OpenAI.CodexPrimaryRuntime.v26-1130-87-0_x64__3k8sg7r9htsxt`,
			"OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0":                             `C:\Program Files\WindowsApps\OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0`,
		}
		var readCalls []string
		pkg, found, err := detectCodexAppFromAppModel(
			func() ([]string, error) { return subkeys, nil },
			func(sk string) string {
				readCalls = append(readCalls, sk)
				return roots[sk]
			},
			func(p string) (os.FileInfo, error) {
				return fakeAppModelFileInfo{name: filepath.Base(p), isDir: true}, nil
			},
		)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !found || pkg != "OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0" {
			t.Fatalf("got (%q, %v), want (OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0, true)", pkg, found)
		}
		if len(readCalls) != 1 || readCalls[0] != "OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0" {
			t.Fatalf("expected readRoot only called for non-runtime match, got %v", readCalls)
		}
	})

	t.Run("skips_stale_non_dir_missing_and_relative_root", func(t *testing.T) {
		subkeys := []string{
			"OpenAI.CodexMissingRoot_1.0.0_x64__abc",
			"OpenAI.CodexRelativeRoot_1.0.0_x64__abc",
			"OpenAI.CodexStaleApp_1.0.0_x64__abc",
			"OpenAI.CodexFileRoot_1.0.0_x64__abc",
			"OpenAI.Codex_2.0.0_x64__abc",
		}
		roots := map[string]string{
			"OpenAI.CodexMissingRoot_1.0.0_x64__abc":  "",
			"OpenAI.CodexRelativeRoot_1.0.0_x64__abc": `Programs\Codex`,
			"OpenAI.CodexStaleApp_1.0.0_x64__abc":     `C:\Program Files\WindowsApps\OpenAI.CodexStaleApp_1.0.0_x64__abc`,
			"OpenAI.CodexFileRoot_1.0.0_x64__abc":     `C:\Program Files\WindowsApps\OpenAI.CodexFileRoot_1.0.0_x64__abc`,
			"OpenAI.Codex_2.0.0_x64__abc":             `C:\Program Files\WindowsApps\OpenAI.Codex_2.0.0_x64__abc`,
		}
		pkg, found, err := detectCodexAppFromAppModel(
			func() ([]string, error) { return subkeys, nil },
			func(sk string) string { return roots[sk] },
			func(p string) (os.FileInfo, error) {
				switch {
				case strings.Contains(p, "StaleApp"):
					return nil, os.ErrNotExist
				case strings.Contains(p, "FileRoot"):
					return fakeAppModelFileInfo{name: "file", isDir: false}, nil
				case strings.Contains(p, "OpenAI.Codex_2.0.0"):
					return fakeAppModelFileInfo{name: "dir", isDir: true}, nil
				default:
					t.Fatalf("unexpected stat call for %q", p)
					return nil, os.ErrNotExist
				}
			},
		)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !found || pkg != "OpenAI.Codex_2.0.0_x64__abc" {
			t.Fatalf("got (%q, %v), want (OpenAI.Codex_2.0.0_x64__abc, true)", pkg, found)
		}
	})

	t.Run("accepts_permission_denied_on_hardened_windowsapps", func(t *testing.T) {
		pkg, found, err := detectCodexAppFromAppModel(
			func() ([]string, error) { return []string{"OpenAI.Codex_1.2.3_x64__2p2nqsd0c76g0"}, nil },
			func(string) string {
				return `C:\Program Files\WindowsApps\OpenAI.Codex_1.2.3_x64__2p2nqsd0c76g0`
			},
			func(string) (os.FileInfo, error) { return nil, os.ErrPermission },
		)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !found || pkg != "OpenAI.Codex_1.2.3_x64__2p2nqsd0c76g0" {
			t.Fatalf("got (%q, %v), want hardened ACL package accepted", pkg, found)
		}
	})

	t.Run("ignores_legacy_chatgpt_and_generic_openai_packages", func(t *testing.T) {
		subkeys := []string{
			"OpenAI.ChatGPT-Desktop_1.2.3_x64__2p2nqsd0c76g0",
			"OpenAI.ChatGPT_2.0.0_x64__abc",
			"OpenAI.OtherTool_1.0.0_x64__abc",
		}
		pkg, found, err := detectCodexAppFromAppModel(
			func() ([]string, error) { return subkeys, nil },
			func(sk string) string { return `C:\Program Files\WindowsApps\` + sk },
			func(string) (os.FileInfo, error) { return fakeAppModelFileInfo{isDir: true}, nil },
		)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if found || pkg != "" {
			t.Fatalf("expected non-Codex packages ignored, got (%q, %v)", pkg, found)
		}
	})

	t.Run("readable_key_with_no_match_returns_nil_error_no_ps_fallback", func(t *testing.T) {
		pkg, found, err := detectCodexAppFromAppModel(
			func() ([]string, error) {
				return []string{
					"Microsoft.WindowsStore_1.0.0_x64__8wekyb3d8bbwe",
					"OpenAI.CodexPrimaryRuntime_1.0.0_x64__3k8sg7r9htsxt",
				}, nil
			},
			func(string) string { return `C:\Program Files\WindowsApps\should-not-match` },
			func(string) (os.FileInfo, error) { return fakeAppModelFileInfo{isDir: true}, nil },
		)
		if err != nil {
			t.Fatalf("expected nil err when registry key is readable, got %v", err)
		}
		if found || pkg != "" {
			t.Fatalf("expected (\"\", false), got (%q, %v)", pkg, found)
		}
	})

	t.Run("prefers_codex_package_over_chatgpt_when_both_present", func(t *testing.T) {
		subkeys := []string{
			"OpenAI.ChatGPT_2.0.0_x64__abc",
			"OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0",
		}
		roots := map[string]string{
			"OpenAI.ChatGPT_2.0.0_x64__abc":                  `C:\Program Files\WindowsApps\OpenAI.ChatGPT_2.0.0_x64__abc`,
			"OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0": `C:\Program Files\WindowsApps\OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0`,
		}
		pkg, found, err := detectCodexAppFromAppModel(
			func() ([]string, error) { return subkeys, nil },
			func(sk string) string { return roots[sk] },
			func(p string) (os.FileInfo, error) {
				return fakeAppModelFileInfo{name: filepath.Base(p), isDir: true}, nil
			},
		)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !found || pkg != "OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0" {
			t.Fatalf("got (%q, %v), want Codex package prioritized over ChatGPT", pkg, found)
		}
	})

	t.Run("registry_open_or_read_error_returns_err_to_trigger_fallback", func(t *testing.T) {
		for _, regErr := range []error{registry.ErrNotExist, os.ErrPermission} {
			pkg, found, err := detectCodexAppFromAppModel(
				func() ([]string, error) { return nil, regErr },
				func(string) string { return "" },
				func(string) (os.FileInfo, error) { return nil, os.ErrNotExist },
			)
			if !errors.Is(err, regErr) {
				t.Fatalf("err = %v, want %v", err, regErr)
			}
			if found || pkg != "" {
				t.Fatalf("expected (\"\", false) on error, got (%q, %v)", pkg, found)
			}
		}
	})
}
