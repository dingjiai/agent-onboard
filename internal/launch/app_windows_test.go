//go:build windows

package launch

import "testing"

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
