//go:build windows

package launch

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsStoreAUMIDParsing(t *testing.T) {
	pfn, ok := packageFamilyNameFromFullName("OpenAI.Codex_1.2.3.0_x64__2p2nqsd0c76g0")
	if !ok || pfn != "OpenAI.Codex_2p2nqsd0c76g0" {
		t.Fatalf("packageFamilyNameFromFullName = %q, %v", pfn, ok)
	}
	manifest := []byte(`<?xml version="1.0" encoding="utf-8"?>
<Package xmlns="http://schemas.microsoft.com/appx/manifest/foundation/windows10">
  <Applications>
    <Application Id="CodexDesktop" Executable="Codex.exe" />
  </Applications>
</Package>`)
	appID, ok := parseFirstAppIDFromManifest(manifest)
	if !ok || appID != "CodexDesktop" {
		t.Fatalf("parseFirstAppIDFromManifest = %q, %v", appID, ok)
	}

	cases := []struct {
		name     string
		manifest string
		wantID   string
	}{
		{
			name: "prefers_chatgpt_exe_over_helper",
			manifest: `<?xml version="1.0" encoding="utf-8"?>
<Package xmlns="http://schemas.microsoft.com/appx/manifest/foundation/windows10">
  <Applications>
    <Application Id="BackgroundHelper" Executable="Helper.exe" />
    <Application Id="ChatGPTApp" Executable="app\ChatGPT.exe" />
  </Applications>
</Package>`,
			wantID: "ChatGPTApp",
		},
		{
			name: "prefers_codex_exe_over_helper",
			manifest: `<?xml version="1.0" encoding="utf-8"?>
<Package xmlns="http://schemas.microsoft.com/appx/manifest/foundation/windows10">
  <Applications>
    <Application Id="BackgroundHelper" Executable="Helper.exe" />
    <Application Id="CodexMain" Executable="bin\Codex.exe" />
  </Applications>
</Package>`,
			wantID: "CodexMain",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseFirstAppIDFromManifest([]byte(tc.manifest))
			if !ok || got != tc.wantID {
				t.Fatalf("parseFirstAppIDFromManifest = (%q, %v), want (%q, true)", got, ok, tc.wantID)
			}
		})
	}
}

func TestParseStoreAppFromManifestAndPathMatching(t *testing.T) {
	manifest := []byte(`<?xml version="1.0" encoding="utf-8"?>
<Package xmlns="http://schemas.microsoft.com/appx/manifest/foundation/windows10">
  <Applications>
    <Application Id="BackgroundHelper" Executable="Helper.exe" />
    <Application Id="CodexMain" Executable="app\Codex.exe" />
  </Applications>
</Package>`)
	appID, exeRel, ok := parseStoreAppFromManifest(manifest)
	if !ok || appID != "CodexMain" || exeRel != `app\Codex.exe` {
		t.Fatalf("parseStoreAppFromManifest = (%q, %q, %v), want (CodexMain, app\\Codex.exe, true)", appID, exeRel, ok)
	}

	storeLoc := `Microsoft Store (OpenAI.Codex_1.0_x64__2p2nqsd0c76g0)`
	storeRoot := `C:\Program Files\WindowsApps\OpenAI.Codex_1.0`
	storeMainExe := `C:\Program Files\WindowsApps\OpenAI.Codex_1.0\app\Codex.exe`
	standaloneLoc := `C:\Users\alice\AppData\Local\Programs\Codex\Codex.exe`

	cases := []struct {
		name       string
		procPath   string
		location   string
		rootFolder string
		mainExe    string
		want       bool
	}{
		{
			name:       "store_main_exe_exact_match_case_insensitive",
			procPath:   `c:\program files\windowsapps\openai.codex_1.0\app\codex.exe`,
			location:   storeLoc,
			rootFolder: storeRoot,
			mainExe:    storeMainExe,
			want:       true,
		},
		{
			name:       "store_embedded_cli_helper_excluded_when_main_exe_known",
			procPath:   `C:\Program Files\WindowsApps\OpenAI.Codex_1.0\resources\bin\codex.exe`,
			location:   storeLoc,
			rootFolder: storeRoot,
			mainExe:    storeMainExe,
			want:       false,
		},
		{
			name:       "managed_codex_cli_excluded",
			procPath:   `C:\Users\alice\AppData\Local\agent-onboard\agents\codex-cli\npm\node_modules\@openai\codex\vendor\codex.exe`,
			location:   storeLoc,
			rootFolder: storeRoot,
			mainExe:    storeMainExe,
			want:       false,
		},
		{
			name:       "global_npm_codex_cli_excluded",
			procPath:   `C:\Users\alice\AppData\Roaming\npm\codex.exe`,
			location:   storeLoc,
			rootFolder: storeRoot,
			mainExe:    "",
			want:       false,
		},
		{
			name:       "similar_root_prefix_dir_not_matched",
			procPath:   `C:\Program Files\WindowsApps\OpenAI.Codex_1.0_x64\Codex.exe`,
			location:   storeLoc,
			rootFolder: storeRoot,
			mainExe:    "",
			want:       false,
		},
		{
			name:       "store_fallback_root_matches_codex_exe_when_main_exe_empty",
			procPath:   `C:\Program Files\WindowsApps\OpenAI.Codex_1.0\Codex.exe`,
			location:   storeLoc,
			rootFolder: storeRoot,
			mainExe:    "",
			want:       true,
		},
		{
			name:       "store_fallback_root_excludes_non_app_exe",
			procPath:   `C:\Program Files\WindowsApps\OpenAI.Codex_1.0\Helper.exe`,
			location:   storeLoc,
			rootFolder: storeRoot,
			mainExe:    "",
			want:       false,
		},
		{
			name:       "standalone_exe_exact_match",
			procPath:   `C:\Users\alice\AppData\Local\Programs\Codex\codex.exe`,
			location:   standaloneLoc,
			rootFolder: "",
			mainExe:    "",
			want:       true,
		},
		{
			name:       "standalone_exe_excludes_cli_same_name",
			procPath:   `C:\Users\alice\AppData\Local\agent-onboard\agents\codex-cli\npm\codex.exe`,
			location:   standaloneLoc,
			rootFolder: "",
			mainExe:    "",
			want:       false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchRunningDesktopAppPath(tc.procPath, tc.location, tc.rootFolder, tc.mainExe); got != tc.want {
				t.Fatalf("matchRunningDesktopAppPath(%q) = %v, want %v", tc.procPath, got, tc.want)
			}
		})
	}

	if defaultIsDesktopAppRunning(storeLoc) {
		t.Fatalf("defaultIsDesktopAppRunning must return false under testing.Testing() to protect host isolation")
	}
}

func TestResolveExplorerExeValidatesRegularFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := resolveExplorerExe("relative-win"); err == nil {
		t.Fatal("expected relative system root rejected")
	}
	if _, err := resolveExplorerExe(dir); err == nil {
		t.Fatal("expected missing explorer.exe rejected")
	}
	exePath := filepath.Join(dir, "explorer.exe")
	if err := os.MkdirAll(exePath, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveExplorerExe(dir); err == nil {
		t.Fatal("expected directory explorer.exe rejected")
	}
	if err := os.Remove(exePath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exePath, []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := resolveExplorerExe(dir)
	if err != nil || got != exePath {
		t.Fatalf("resolveExplorerExe = (%q, %v), want (%q, nil)", got, err, exePath)
	}
}
