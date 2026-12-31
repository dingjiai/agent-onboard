package install

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/detect"
)

const sampleOpenAIAppcast = `<?xml version='1.0' encoding='utf-8'?>
<rss xmlns:sparkle="http://www.andymatuschak.org/xml-namespaces/sparkle" version="2.0">
  <channel>
    <title>Codex</title>
    <item>
      <title>26.1212.42035</title>
      <sparkle:version>42895</sparkle:version>
      <sparkle:shortVersionString>26.1212.42035</sparkle:shortVersionString>
      <sparkle:minimumSystemVersion>13.0</sparkle:minimumSystemVersion>
      <sparkle:hardwareRequirements>arm64</sparkle:hardwareRequirements>
      <enclosure url="https://persistent.oaistatic.com/codex-app-prod/ChatGPT-darwin-arm64-26.1212.42035.zip" length="719001886" type="application/octet-stream" />
    </item>
    <item>
      <title>26.9999.0-beta</title>
      <sparkle:channel>beta</sparkle:channel>
      <sparkle:version>99999</sparkle:version>
      <sparkle:shortVersionString>26.9999.0</sparkle:shortVersionString>
      <sparkle:minimumSystemVersion>13.0</sparkle:minimumSystemVersion>
      <sparkle:hardwareRequirements>arm64</sparkle:hardwareRequirements>
      <enclosure url="https://persistent.oaistatic.com/codex-app-prod/ChatGPT-darwin-arm64-beta.zip" length="746315347" type="application/octet-stream" />
    </item>
    <item>
      <title>26.1215.22330</title>
      <sparkle:version>43690</sparkle:version>
      <sparkle:shortVersionString>26.1215.22330</sparkle:shortVersionString>
      <sparkle:minimumSystemVersion>13.0</sparkle:minimumSystemVersion>
      <sparkle:hardwareRequirements>arm64</sparkle:hardwareRequirements>
      <enclosure url="https://persistent.oaistatic.com/codex-app-prod/ChatGPT-darwin-arm64-26.1215.22330.zip" length="746315347" type="application/octet-stream" />
      <sparkle:deltas>
        <enclosure url="https://persistent.oaistatic.com/codex-app-prod/ChatGPT43690-42895-arm64.delta" sparkle:deltaFrom="42895" length="150302802" type="application/octet-stream" />
      </sparkle:deltas>
    </item>
  </channel>
</rss>`

// extractTestMacAppZip is a test-only pure-Go zip extractor hooked into extractMacAppFn
// so macOS .app lifecycle tests run reliably on non-darwin hosts without shipping a
// second production zip extractor in macapp_other.go.
func extractTestMacAppZip(_ context.Context, zipPath, stageDir string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	absStage, err := filepath.Abs(stageDir)
	if err != nil {
		return err
	}
	for _, f := range zr.File {
		rel := filepath.FromSlash(strings.TrimPrefix(f.Name, "/"))
		dest := filepath.Join(absStage, rel)
		relCheck, relErr := filepath.Rel(absStage, dest)
		if relErr != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(os.PathSeparator)) {
			return fmt.Errorf("zip entry escapes stage dir: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(dest, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		if f.Mode()&os.ModeSymlink != 0 {
			linkBytes, rErr := io.ReadAll(rc)
			_ = rc.Close()
			if rErr != nil {
				return rErr
			}
			if sErr := os.Symlink(string(linkBytes), dest); sErr != nil {
				// Non-privileged Windows hosts may disallow symlink creation; write a marker file in tests.
				if wErr := os.WriteFile(dest, linkBytes, 0o644); wErr != nil {
					return sErr
				}
			}
			continue
		}
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, f.Mode().Perm()|0o600)
		if err != nil {
			_ = rc.Close()
			return err
		}
		_, cErr := io.Copy(out, rc)
		_ = rc.Close()
		clErr := out.Close()
		if cErr != nil {
			return cErr
		}
		if clErr != nil {
			return clErr
		}
	}
	return nil
}

func useTestMacAppExtractor(t *testing.T) {
	t.Helper()
	orig := extractMacAppFn
	extractMacAppFn = extractTestMacAppZip
	t.Cleanup(func() { extractMacAppFn = orig })
}

type zipExtraEntry struct {
	name    string
	symlink bool
	mode    os.FileMode
	body    string
}

func buildTestMacAppZip(t *testing.T, topAppName, bundleID, ver, build, exeName string, extraEntries []zipExtraEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	writeEntry := func(name string, mode os.FileMode, body string) {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}

	plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>CFBundleIdentifier</key><string>` + bundleID + `</string>
  <key>CFBundleExecutable</key><string>` + exeName + `</string>
  <key>CFBundleShortVersionString</key><string>` + ver + `</string>
  <key>CFBundleVersion</key><string>` + build + `</string>
  <key>LSMinimumSystemVersion</key><string>13.0</string>
</dict></plist>`
	writeEntry(topAppName+"/Contents/Info.plist", 0o644, plist)
	writeEntry(topAppName+"/Contents/MacOS/"+exeName, 0o755, "#!/bin/sh\nexit 0\n")
	writeEntry(topAppName+"/Contents/Frameworks/Helper.framework/Versions/A/Helper", 0o755, "bin")
	writeEntry(topAppName+"/Contents/Frameworks/Helper.framework/Versions/Current", os.ModeSymlink|0o777, "A")
	for _, ex := range extraEntries {
		mode := ex.mode
		if mode == 0 {
			mode = 0o644
			if ex.symlink {
				mode = os.ModeSymlink | 0o777
			}
		}
		writeEntry(ex.name, mode, ex.body)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestParseSparkleAppcastSelectsNewestSkipsBetaChannelAndDeltas(t *testing.T) {
	rel, err := ParseSparkleAppcast([]byte(sampleOpenAIAppcast), "arm64")
	if err != nil {
		t.Fatalf("ParseSparkleAppcast failed: %v", err)
	}
	if rel.Version != "26.1215.22330" || rel.BuildVersion != "43690" || rel.MinSystemVersion != "13.0" {
		t.Fatalf("unexpected release (beta channel must be skipped): %+v", rel)
	}
	if !strings.HasSuffix(rel.DownloadURL, "ChatGPT-darwin-arm64-26.1215.22330.zip") {
		t.Fatalf("expected direct zip enclosure, got %q", rel.DownloadURL)
	}
	if _, err := ParseSparkleAppcast([]byte(sampleOpenAIAppcast), "amd64"); err == nil {
		t.Fatal("expected arm64-only appcast to reject amd64")
	}
}

func TestEvaluateMacAppUpdateDotBuildNumbers(t *testing.T) {
	if !EvaluateMacAppUpdate("26.1215.22330", "43690.1", "26.1215.22330", "43690.2") {
		t.Fatal("expected dot-separated CFBundleVersion increment to be detected as update")
	}
	if EvaluateMacAppUpdate("26.1215.22330", "43690.2", "26.1215.22330", "43690.2") {
		t.Fatal("identical short + build versions must not report update")
	}
	if EvaluateMacAppUpdate("26.1215.22330", "43690.10", "26.1215.22330", "43690.2") {
		t.Fatal("older remote build must not report update")
	}
}

func TestValidateMacAppURLPolicy(t *testing.T) {
	const hostSuffix = "oaistatic.com"
	if err := ValidateMacAppURL("https://persistent.oaistatic.com/codex-app-prod/appcast.xml", hostSuffix, false); err != nil {
		t.Fatalf("official OpenAI HTTPS URL should pass: %v", err)
	}
	if err := ValidateMacAppURL("https://evil.example.com/appcast.xml", hostSuffix, false); err == nil {
		t.Fatal("non-OpenAI host must be rejected in official mode")
	}
	if err := ValidateMacAppURL("http://persistent.oaistatic.com/codex-app-prod/appcast.xml", hostSuffix, false); err == nil {
		t.Fatal("non-HTTPS official URL must be rejected")
	}
	if err := ValidateMacAppURL("http://127.0.0.1:18080/appcast.xml", hostSuffix, true); err != nil {
		t.Fatalf("loopback HTTP override must be allowed: %v", err)
	}
	if err := ValidateMacAppURL("http://evil.example.com/appcast.xml", hostSuffix, true); err == nil {
		t.Fatal("non-loopback HTTP override must be rejected")
	}
}

func TestMacAppRedirectGuardBlocksCrossBoundaryRedirects(t *testing.T) {
	// 1. Loopback -> public redirect must be blocked (prevents skipping codesign via 127.0.0.1 302 -> remote).
	srvLoopToPublic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://persistent.oaistatic.com/evil.zip", http.StatusFound)
	}))
	defer srvLoopToPublic.Close()

	client, _ := wrapMacAppHTTPClient(srvLoopToPublic.Client(), srvLoopToPublic.URL+"/pkg.zip", "oaistatic.com", true, MaxMacAppArchiveBytes)
	if _, err := client.Get(srvLoopToPublic.URL + "/pkg.zip"); err == nil {
		t.Fatal("expected loopback -> public redirect to be rejected")
	}

	// 2. Public -> loopback redirects (including 127.0.0.2, IPv4-mapped IPv6, localhost.) must be rejected.
	client2, _ := wrapMacAppHTTPClient(http.DefaultClient, "https://persistent.oaistatic.com/appcast.xml", "oaistatic.com", true, MaxMacAppArchiveBytes)
	reqPublic, _ := http.NewRequest(http.MethodGet, "https://persistent.oaistatic.com/appcast.xml", nil)
	for _, loopTarget := range []string{
		"http://127.0.0.1:18080/secret",
		"https://127.0.0.2/secret",
		"https://[::ffff:127.0.0.1]/secret",
		"https://localhost./secret",
	} {
		reqLoop, _ := http.NewRequest(http.MethodGet, loopTarget, nil)
		if err := client2.CheckRedirect(reqLoop, []*http.Request{reqPublic}); err == nil {
			t.Fatalf("expected public -> loopback SSRF redirect to %s to be rejected", loopTarget)
		}
	}
}

func TestScanMacAppZipSafetyBlocksPathTraversalAndChainedSymlinks(t *testing.T) {
	dir := t.TempDir()

	safeZip := filepath.Join(dir, "safe.zip")
	if err := os.WriteFile(safeZip, buildTestMacAppZip(t, "ChatGPT.app", catalog.MacBundleIDCodexApp, "26.1.0", "100", "ChatGPT", nil), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ScanMacAppZipSafety(safeZip); err != nil {
		t.Fatalf("safe zip with relative internal symlink should pass: %v", err)
	}

	badCases := []struct {
		name    string
		entries []zipExtraEntry
	}{
		{
			name: "direct symlink escape",
			entries: []zipExtraEntry{
				{name: "ChatGPT.app/Contents/escape", symlink: true, body: "../../../../etc/passwd"},
			},
		},
		{
			name: "absolute symlink target",
			entries: []zipExtraEntry{
				{name: "ChatGPT.app/Contents/abs", symlink: true, body: "/etc/hosts"},
			},
		},
		{
			name: "symlink targeting stage root dot",
			entries: []zipExtraEntry{
				{name: "ChatGPT.app/s1", symlink: true, body: ".."},
			},
		},
		{
			name: "chained symlink zip-slip",
			entries: []zipExtraEntry{
				{name: "ChatGPT.app/Contents/s1", symlink: true, body: ".."},
				{name: "ChatGPT.app/Contents/s1/s2", symlink: true, body: ".."},
				{name: "ChatGPT.app/Contents/s1/s2/evil.txt", symlink: false, body: "pwn"},
			},
		},
		{
			name: "APFS case-insensitive chained symlink bypass",
			entries: []zipExtraEntry{
				{name: "ChatGPT.app/A/s1", symlink: true, body: ".."},
				{name: "ChatGPT.app/A/S1/s2", symlink: true, body: "../.."},
				{name: "ChatGPT.app/A/S1/S2/evil.txt", symlink: false, body: "pwn"},
			},
		},
		{
			name: "case-colliding regular entries on APFS",
			entries: []zipExtraEntry{
				{name: "ChatGPT.app/Contents/Foo.txt", symlink: false, body: "a"},
				{name: "ChatGPT.app/Contents/foo.txt", symlink: false, body: "b"},
			},
		},
		{
			name: "duplicate normalized entry",
			entries: []zipExtraEntry{
				{name: "ChatGPT.app/Contents/dup.txt", symlink: false, body: "a"},
				{name: "ChatGPT.app/Contents/./dup.txt", symlink: false, body: "b"},
			},
		},
		{
			name: "chained symlink hops escaping root without ancestor collision",
			entries: []zipExtraEntry{
				{name: "ChatGPT.app/Contents/s1", symlink: true, body: ".."},
				{name: "ChatGPT.app/Contents/s2", symlink: true, body: "s1/.."},
			},
		},
		{
			name: "mid-path dotdot folded through symlink",
			entries: []zipExtraEntry{
				{name: "ChatGPT.app/Contents/s1", symlink: true, body: ".."},
				{name: "ChatGPT.app/Contents/s1/../../pwn.txt", symlink: false, body: "pwn"},
			},
		},
		{
			name: "forbidden setuid file mode",
			entries: []zipExtraEntry{
				{name: "ChatGPT.app/Contents/MacOS/suid", mode: os.ModeSetuid | 0o755, body: "x"},
			},
		},
		{
			name: "forbidden fifo special file",
			entries: []zipExtraEntry{
				{name: "ChatGPT.app/Contents/pipe", mode: os.ModeNamedPipe | 0o644, body: ""},
			},
		},
		{
			name: "entry traversing through internal symlink directory",
			entries: []zipExtraEntry{
				{name: "ChatGPT.app/Contents/linkdir", symlink: true, body: "MacOS"},
				{name: "ChatGPT.app/Contents/linkdir/payload", symlink: false, body: "pwn"},
			},
		},
		{
			name: "path traversal entry",
			entries: []zipExtraEntry{
				{name: "../outside.txt", symlink: false, body: "pwn"},
			},
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			zPath := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_")+".zip")
			data := buildTestMacAppZip(t, "ChatGPT.app", catalog.MacBundleIDCodexApp, "26.1.0", "100", "ChatGPT", tc.entries)
			if err := os.WriteFile(zPath, data, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := ScanMacAppZipSafety(zPath); err == nil {
				t.Fatalf("expected %s to be rejected by ScanMacAppZipSafety", tc.name)
			}
		})
	}
}

func TestBuildCodesignRequirementPinsAppleTrustAnchorBundleAndTeam(t *testing.T) {
	req, err := BuildCodesignRequirement(catalog.MacBundleIDCodexApp, catalog.MacTeamIDCodexApp)
	if err != nil {
		t.Fatalf("BuildCodesignRequirement failed: %v", err)
	}
	for _, want := range []string{
		`anchor apple generic`,
		`identifier "com.openai.codex"`,
		`certificate 1[field.1.2.840.113635.100.6.2.6] exists`,
		`certificate leaf[field.1.2.840.113635.100.6.1.13] exists`,
		`certificate leaf[subject.OU] = "2DC432GLL2"`,
	} {
		if !strings.Contains(req, want) {
			t.Fatalf("requirement %q missing %q", req, want)
		}
	}
	if _, err := BuildCodesignRequirement("", catalog.MacTeamIDCodexApp); err == nil {
		t.Fatal("empty bundleID must be rejected")
	}
	if _, err := BuildCodesignRequirement(`com.openai.codex" or true`, catalog.MacTeamIDCodexApp); err == nil {
		t.Fatal("quoted injection in bundleID must be rejected")
	}
	if _, err := BuildCodesignRequirement(catalog.MacBundleIDCodexApp, "2DC432GLL2-BAD"); err == nil {
		t.Fatal("non-alphanumeric teamID must be rejected")
	}
}

func TestInstallAndUninstallMacAppLifecycleAndChatGPTClassicProtection(t *testing.T) {
	useTestMacAppExtractor(t)

	root := t.TempDir()
	userHome := filepath.Join(root, "home")
	appHome := filepath.Join(root, "app-home")
	sysApps := filepath.Join(root, "sys-apps")
	t.Setenv(detect.EnvMacOSAppsDir, sysApps)

	spec, ok := catalog.GetComponent(catalog.ComponentCodexApp)
	if !ok {
		t.Fatal("missing ComponentCodexApp")
	}

	curVer := "26.1.0"
	curBuild := "100"
	curBundleID := catalog.MacBundleIDCodexApp
	curMinOS := "13.2"
	tamperLength := false

	buildCurZip := func() []byte {
		return buildTestMacAppZip(t, catalog.MacAppCompatNameChatGPT, curBundleID, curVer, curBuild, "ChatGPT", nil)
	}

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/appcast.xml":
			zipLen := len(buildCurZip())
			if tamperLength {
				zipLen += 99
			}
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<rss xmlns:sparkle="http://www.andymatuschak.org/xml-namespaces/sparkle" version="2.0">
  <channel><item>
    <sparkle:version>` + curBuild + `</sparkle:version>
    <sparkle:shortVersionString>` + curVer + `</sparkle:shortVersionString>
    <sparkle:minimumSystemVersion>` + curMinOS + `</sparkle:minimumSystemVersion>
    <sparkle:hardwareRequirements>arm64</sparkle:hardwareRequirements>
    <enclosure url="` + srv.URL + `/pkg.zip" length="` + strconv.Itoa(zipLen) + `" type="application/octet-stream" />
  </item></channel>
</rss>`))
		case "/pkg.zip":
			_, _ = w.Write(buildCurZip())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Intel Mac (amd64), macOS 12.7, and macOS 13.0 (< 13.2) must be blocked before install.
	if _, err := InstallMacApp(context.Background(), MacAppInstallOptions{
		Spec: spec, AppHome: appHome, UserHome: userHome, TargetArch: "amd64", OSVersion: "15.2",
		AppcastURLOverride: srv.URL + "/appcast.xml", HTTPClient: srv.Client(),
	}); err == nil {
		t.Fatal("expected Intel amd64 install to be rejected")
	}
	if _, err := InstallMacApp(context.Background(), MacAppInstallOptions{
		Spec: spec, AppHome: appHome, UserHome: userHome, TargetArch: "arm64", OSVersion: "12.7",
		AppcastURLOverride: srv.URL + "/appcast.xml", HTTPClient: srv.Client(),
	}); err == nil {
		t.Fatal("expected macOS 12.7 install to be rejected against 13.2 floor")
	}
	if _, err := InstallMacApp(context.Background(), MacAppInstallOptions{
		Spec: spec, AppHome: appHome, UserHome: userHome, TargetArch: "arm64", OSVersion: "13.0",
		AppcastURLOverride: srv.URL + "/appcast.xml", HTTPClient: srv.Client(),
	}); err == nil {
		t.Fatal("expected macOS 13.0 install to be rejected against minor-version 13.2 floor")
	}

	// 2. Reject mismatched archive length vs appcast enclosure length.
	tamperLength = true
	if _, err := InstallMacApp(context.Background(), MacAppInstallOptions{
		Spec: spec, AppHome: appHome, UserHome: userHome, TargetArch: "arm64", OSVersion: "15.2",
		AppcastURLOverride: srv.URL + "/appcast.xml", HTTPClient: srv.Client(),
	}); err == nil {
		t.Fatal("expected archive byte length mismatch to be rejected")
	}
	tamperLength = false

	// 3. Reject zip whose bundle ID is com.openai.chat (ChatGPT Classic).
	curBundleID = "com.openai.chat"
	if _, err := InstallMacApp(context.Background(), MacAppInstallOptions{
		Spec: spec, AppHome: appHome, UserHome: userHome, TargetArch: "arm64", OSVersion: "15.2",
		AppcastURLOverride: srv.URL + "/appcast.xml", HTTPClient: srv.Client(),
	}); err == nil {
		t.Fatal("expected com.openai.chat archive to be rejected")
	}

	// 4. Refuse silent overwrite if an unrelated bundle occupies ~/Applications/Codex.app.
	curBundleID = catalog.MacBundleIDCodexApp
	wantDest := filepath.Join(userHome, "Applications", catalog.MacAppNameCodexApp)
	if err := os.MkdirAll(filepath.Join(wantDest, "Contents", "MacOS"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(wantDest, "Contents", "Info.plist"), []byte(`<?xml version="1.0"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>com.other.unrelated</string></dict></plist>`), 0o644)
	if _, err := InstallMacApp(context.Background(), MacAppInstallOptions{
		Spec: spec, AppHome: appHome, UserHome: userHome, TargetArch: "arm64", OSVersion: "15.2",
		AppcastURLOverride: srv.URL + "/appcast.xml", HTTPClient: srv.Client(),
	}); err == nil {
		t.Fatal("expected unrelated bundle occupying ~/Applications/Codex.app to block silent overwrite")
	}
	_ = os.RemoveAll(wantDest)

	// 5. Valid ChatGPT.app (com.openai.codex) installs normalized to ~/Applications/Codex.app.
	res, err := InstallMacApp(context.Background(), MacAppInstallOptions{
		Spec: spec, AppHome: appHome, UserHome: userHome, TargetArch: "arm64", OSVersion: "15.2",
		AppcastURLOverride: srv.URL + "/appcast.xml", HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("InstallMacApp failed: %v", err)
	}
	if res.InstallDir != wantDest || res.Version != "26.1.0" || res.BundleID != catalog.MacBundleIDCodexApp {
		t.Fatalf("unexpected install result: %+v", res)
	}

	// 6. Atomic upgrade to 26.2.0 leaves zero .old / hidden backup residue.
	curVer, curBuild = "26.2.0", "200"
	res2, err := InstallMacApp(context.Background(), MacAppInstallOptions{
		Spec: spec, AppHome: appHome, UserHome: userHome, TargetArch: "arm64", OSVersion: "15.2",
		ExistingManagedDir: wantDest, AppcastURLOverride: srv.URL + "/appcast.xml", HTTPClient: srv.Client(),
	})
	if err != nil || res2.Version != "26.2.0" {
		t.Fatalf("upgrade failed: res=%+v err=%v", res2, err)
	}
	entries, err := os.ReadDir(filepath.Dir(wantDest))
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range entries {
		if ent.Name() != catalog.MacAppNameCodexApp {
			t.Fatalf("unexpected residue left in ~/Applications after atomic upgrade: %s", ent.Name())
		}
	}

	// 7. Uninstall MUST refuse ChatGPT Classic (com.openai.chat) in /Applications/ChatGPT.app.
	classicPath := filepath.Join(sysApps, catalog.MacAppCompatNameChatGPT)
	if err := os.MkdirAll(filepath.Join(classicPath, "Contents", "MacOS"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(classicPath, "Contents", "MacOS", "ChatGPT"), []byte("#!/bin/sh\n"), 0o755)
	_ = os.WriteFile(filepath.Join(classicPath, "Contents", "Info.plist"), []byte(`<?xml version="1.0"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>com.openai.chat</string><key>CFBundleExecutable</key><string>ChatGPT</string></dict></plist>`), 0o644)
	if err := UninstallMacApp(context.Background(), spec, classicPath, userHome); err == nil {
		t.Fatal("UninstallMacApp must refuse com.openai.chat bundle")
	}
	if _, err := os.Stat(classicPath); err != nil {
		t.Fatalf("ChatGPT Classic must remain untouched: %v", err)
	}

	// 8. Uninstall removes verified Codex.app cleanly.
	if err := UninstallMacApp(context.Background(), spec, wantDest, userHome); err != nil {
		t.Fatalf("UninstallMacApp failed: %v", err)
	}
	if _, err := os.Stat(wantDest); !os.IsNotExist(err) {
		t.Fatalf("Codex.app should be removed after uninstall: %v", err)
	}
}

func TestDeriveAllowedHostSuffixAndExtractedSymlinkChain(t *testing.T) {
	if got := DeriveAllowedHostSuffix("https://persistent.oaistatic.com./appcast.xml"); got != "oaistatic.com" {
		t.Fatalf("trailing dot suffix = %q, want oaistatic.com", got)
	}
	if got := DeriveAllowedHostSuffix("https://127.0.0.1:8443/appcast.xml"); got != "127.0.0.1" {
		t.Fatalf("IP literal suffix = %q, want 127.0.0.1", got)
	}

	root := t.TempDir()
	contents := filepath.Join(root, "Contents")
	if err := os.MkdirAll(contents, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..", filepath.Join(contents, "s1")); err != nil {
		t.Skip("symlinks not supported in this environment")
	}
	if err := os.Symlink("s1/..", filepath.Join(contents, "s2")); err != nil {
		t.Fatal(err)
	}
	if err := VerifyExtractedMacAppSymlinks(root); err == nil {
		t.Fatal("expected VerifyExtractedMacAppSymlinks to reject chained symlink escape s2 -> s1/..")
	}

	for _, bad := range []string{"https://user:pass@persistent.oaistatic.com/pkg.zip", "https:persistent.oaistatic.com/pkg.zip"} {
		if err := ValidateMacAppURL(bad, "oaistatic.com", true); err == nil {
			t.Fatalf("expected ValidateMacAppURL to reject %q", bad)
		}
	}

	nulZip := filepath.Join(t.TempDir(), "nul.zip")
	f, err := os.Create(nulZip)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("Codex.app/Contents/bad\x00name")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("x"))
	_ = zw.Close()
	_ = f.Close()
	if err := ScanMacAppZipSafety(nulZip); err == nil {
		t.Fatal("expected ScanMacAppZipSafety to reject NUL byte in zip entry name")
	}
}

func TestSweepStaleMacAppArtifacts(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "cache", "codex-app")
	appsDir := filepath.Join(root, "Applications")
	staleStage := filepath.Join(appsDir, ".codex-app-stage-12345")
	keepApp := filepath.Join(appsDir, "Codex.app")
	for _, d := range []string{cacheDir, staleStage, keepApp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	staleZip := filepath.Join(cacheDir, "codex-app-999.zip")
	stalePart := filepath.Join(cacheDir, "codex-app-999.zip.part")
	staleParallel := filepath.Join(cacheDir, "codex-app-999.zip.part.parallel")
	keepCache := filepath.Join(cacheDir, "other-app-1.zip")
	keepAppFile := filepath.Join(keepApp, "keep.txt")
	staleStageFile := filepath.Join(staleStage, "partial.bin")
	for _, f := range []string{staleZip, stalePart, staleParallel, keepCache, keepAppFile, staleStageFile} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	sweepStaleMacAppArtifacts(cacheDir, appsDir, "codex-app")

	for _, removed := range []string{staleZip, stalePart, staleParallel, staleStage} {
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			t.Fatalf("expected stale artifact %s removed, stat err=%v", removed, err)
		}
	}
	for _, kept := range []string{keepCache, keepAppFile} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("expected unrelated file %s preserved, stat err=%v", kept, err)
		}
	}
}
