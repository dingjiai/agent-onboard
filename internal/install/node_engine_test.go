package install

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/state"
)

func TestMatchesNodeEngine(t *testing.T) {
	tests := []struct {
		name        string
		expr        string
		version     string
		wantMatch   bool
		wantParseOK bool
	}{
		// Basic >=
		{"gte major match", ">=18", "v20.18.1", true, true},
		{"gte major exact", ">=18", "18.0.0", true, true},
		{"gte major fail", ">=22", "v20.18.1", false, true},
		{"gte full match", ">=22.19.0", "v22.19.0", true, true},
		{"gte full higher", ">=22.19.0", "22.20.1", true, true},
		{"gte full fail", ">=22.19.0", "v22.18.9", false, true},

		// Union (||) + Caret (^)
		{"caret union match lower branch", "^20.19.0 || >=22.12.0", "v20.19.0", true, true},
		{"caret union match upper minor", "^20.19.0 || >=22.12.0", "20.25.3", true, true},
		{"caret union reject gap 21", "^20.19.0 || >=22.12.0", "v21.7.3", false, true},
		{"caret union reject 22.11", "^20.19.0 || >=22.12.0", "v22.11.0", false, true},
		{"caret union match 22.12", "^20.19.0 || >=22.12.0", "v22.12.0", true, true},
		{"caret union match 24", "^20.19.0 || >=22.12.0", "v24.0.0", true, true},

		// Wildcards (x, X, *)
		{"wildcard union 20.x match", "20.x || 22.*", "v20.0.0", true, true},
		{"wildcard union 22.* match", "20.x || 22.*", "22.14.0", true, true},
		{"wildcard union 21 fail", "20.x || 22.*", "v21.0.0", false, true},
		{"wildcard star match any", "*", "v18.0.0", true, true},
		{"major only match", "22", "v22.5.1", true, true},
		{"major only fail", "22", "v23.0.0", false, true},

		// Intersection (space & comma)
		{"range intersection match", ">=20.0.0 <23.0.0", "v22.14.0", true, true},
		{"range intersection fail high", ">=20.0.0 <23.0.0", "v23.0.0", false, true},
		{"range intersection fail low", ">=20.0.0 <23.0.0", "v19.9.9", false, true},
		{"comma intersection match", ">=20.10.0, <=22.19.0", "v22.19.0", true, true},
		{"comma intersection fail", ">=20.10.0, <=22.19.0", "v22.19.1", false, true},
		{"space after operator", ">= 20.19.0 < 23.0.0", "v22.0.0", true, true},

		// Tilde (~)
		{"tilde match", "~20.19.0", "v20.19.5", true, true},
		{"tilde fail next minor", "~20.19.0", "v20.20.0", false, true},

		// Partial bounds (<=22, >22) and hyphen range
		{"lte partial major includes minor", "<=22", "v22.19.0", true, true},
		{"lte partial major rejects next major", "<=22", "v23.0.0", false, true},
		{"gt partial major rejects same major", ">22", "v22.19.0", false, true},
		{"gt partial major accepts next major", ">22", "v23.0.0", true, true},
		{"hyphen range match", "20.19.0 - 22.12.0", "v21.0.0", true, true},
		{"hyphen range fail", "20.19.0 - 22.12.0", "v22.12.1", false, true},

		// v prefix and prerelease Node rejection
		{"v prefix in expr", ">=v20.18.0", "20.18.0", true, true},
		{"prerelease node rejected", ">=22.0.0", "v22.0.0-rc.1", false, true},
		{"nightly node rejected", ">=22.0.0", "v24.0.0-nightly", false, true},

		// Prerelease comparators in range expression (B2-9: must not fail open)
		{"gte prerelease match same release", ">=20.0.0-rc.1", "v20.0.0", true, true},
		{"gte prerelease reject older", ">=20.0.0-rc.1", "v18.19.0", false, true},
		{"gt prerelease match same release", ">20.0.0-rc.1", "v20.0.0", true, true},
		{"lte prerelease reject same release", "<=20.0.0-rc.1", "v20.0.0", false, true},
		{"lte prerelease match older", "<=20.0.0-rc.1", "v19.9.9", true, true},
		{"exact prerelease never matches stable", "20.0.0-rc.1", "v20.0.0", false, true},
		{"caret prerelease union reject older", "^20.0.0-rc.1 || >=22.0.0", "v18.20.0", false, true},
		{"caret prerelease union match 20", "^20.0.0-rc.1 || >=22.0.0", "v20.0.0", true, true},

		// Compact comparators without space & wildcard/zero-major edge cases (B2-9)
		{"compact range match", ">=18.18.0<23.0.0", "v20.18.0", true, true},
		{"compact range reject high", ">=18.18.0<23.0.0", "v23.0.0", false, true},
		{"compact range reject low", ">=18.18.0<23.0.0", "v18.17.9", false, true},
		{"lt star always false", "<*", "v20.0.0", false, true},
		{"gt star always false", ">*", "v20.0.0", false, true},
		{"caret 0.y.z locks minor match", "^0.20.0", "v0.20.5", true, true},
		{"caret 0.y.z locks minor reject", "^0.20.0", "v0.21.0", false, true},
		{"caret 0.0.z locks patch match", "^0.0.3", "v0.0.3", true, true},
		{"caret 0.0.z locks patch reject", "^0.0.3", "v0.0.4", false, true},

		// Fail-open cases
		{"empty expr fail open", "", "v18.0.0", true, false},
		{"whitespace expr fail open", "   ", "v18.0.0", true, false},
		{"invalid syntax fail open", "not-a-semver-range", "v18.0.0", true, false},
		{"trailing or fail open", ">=20 ||", "v18.0.0", true, false},
		{"invalid node version fail open", ">=22.0.0", "unknown", true, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotMatch, gotOK := MatchesNodeEngine(tc.expr, tc.version)
			if gotMatch != tc.wantMatch || gotOK != tc.wantParseOK {
				t.Fatalf("MatchesNodeEngine(%q, %q) = (%v, %v), want (%v, %v)",
					tc.expr, tc.version, gotMatch, gotOK, tc.wantMatch, tc.wantParseOK)
			}
		})
	}
}

func buildFakeNodeZip(t *testing.T, ver string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f1, err := zw.Create("node-" + ver + "-win-x64/node.exe")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f1.Write([]byte("fake-node-" + ver))
	f2, err := zw.Create("node-" + ver + "-win-x64/npm.cmd")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f2.Write([]byte("fake-npm-" + ver))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:])
}

func TestNodeInstallerRespectsRequiredEngine(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	t.Run("selects v24 LTS when RequiredEngine >=24.0.0 skipping v22 LTS", func(t *testing.T) {
		zip24, hash24 := buildFakeNodeZip(t, "v24.2.0")
		var requestedVer string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/index.json":
				_, _ = w.Write([]byte(`[
					{"version":"v25.0.0-nightly","lts":false,"files":["win-x64-zip"]},
					{"version":"v24.2.0","lts":"Krypton","files":["win-x64-zip"]},
					{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip"]}
				]`))
			case "/v24.2.0/SHASUMS256.txt":
				requestedVer = "v24.2.0"
				_, _ = w.Write([]byte(hash24 + "  node-v24.2.0-win-x64.zip\n"))
			case "/v24.2.0/node-v24.2.0-win-x64.zip":
				_, _ = w.Write(zip24)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		appHome := t.TempDir()
		st := state.New("0.2.0")
		inst := &NodeInstaller{
			AppHome:        appHome,
			State:          st,
			MirrorBaseURL:  srv.URL,
			HTTPClient:     srv.Client(),
			PathStore:      &memPathStore{},
			TargetOS:       "windows",
			TargetArch:     "amd64",
			RequiredEngine: ">=24.0.0",
			Runner: func(_ context.Context, name string, args []string, _ []string) (string, error) {
				if strings.HasSuffix(name, "node.exe") && len(args) == 1 && args[0] == "-v" {
					return "v24.2.0\n", nil
				}
				return "", nil
			},
		}
		if err := inst.Install(context.Background()); err != nil {
			t.Fatalf("NodeInstaller.Install failed: %v", err)
		}
		if requestedVer != "v24.2.0" {
			t.Fatalf("expected v24.2.0 to be selected, got %q", requestedVer)
		}
		if rt := st.Runtimes["node"]; rt == nil || rt.Version != "v24.2.0" {
			t.Fatalf("expected state runtime version v24.2.0, got %+v", rt)
		}
	})

	t.Run("falls back to non-LTS stable version when no LTS satisfies RequiredEngine", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/index.json" {
				_, _ = w.Write([]byte(`[
					{"version":"v25.1.0-rc.1","lts":false,"files":["win-x64-zip"]},
					{"version":"v25.0.0","lts":false,"files":["win-x64-zip"]},
					{"version":"v24.2.0","lts":"Krypton","files":["win-x64-zip"]}
				]`))
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		ver, err := fetchLatestNodeVersion(context.Background(), srv.Client(), srv.URL, "win-x64-zip", ">=25.0.0")
		if err != nil {
			t.Fatalf("fetchLatestNodeVersion failed: %v", err)
		}
		if ver != "v25.0.0" {
			t.Fatalf("expected fallback non-LTS v25.0.0, got %q", ver)
		}
	})

	t.Run("returns clear error when no version satisfies RequiredEngine", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/index.json" {
				_, _ = w.Write([]byte(`[{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip"]}]`))
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		if _, err := fetchLatestNodeVersion(context.Background(), srv.Client(), srv.URL, "win-x64-zip", ">=28.0.0"); err == nil {
			t.Fatalf("expected error when no version matches >=28.0.0")
		}
	})
}

func TestNodeArchiveSpecAndBinPathsAcrossPlatforms(t *testing.T) {
	cases := []struct {
		goos      string
		goarch    string
		wantTag   string
		wantExt   string
		wantBin   string
		wantNoErr bool
	}{
		{"darwin", "amd64", "osx-x64-tar", ".tar.gz", "bin/node", true},
		{"darwin", "arm64", "osx-arm64-tar", ".tar.gz", "bin/node", true},
		{"linux", "amd64", "linux-x64", ".tar.gz", "bin/node", true},
		{"linux", "arm64", "linux-arm64", ".tar.gz", "bin/node", true},
		{"windows", "amd64", "win-x64-zip", ".zip", "node.exe", true},
		{"windows", "arm64", "win-arm64-zip", ".zip", "node.exe", true},
		{"darwin", "386", "", "", "", false},
		{"freebsd", "amd64", "", "", "", false},
	}

	for _, tc := range cases {
		spec, err := resolveNodeArchiveSpec(tc.goos, tc.goarch)
		if !tc.wantNoErr {
			if err == nil {
				t.Fatalf("resolveNodeArchiveSpec(%s, %s) expected error, got %+v", tc.goos, tc.goarch, spec)
			}
			continue
		}
		if err != nil {
			t.Fatalf("resolveNodeArchiveSpec(%s, %s) unexpected error: %v", tc.goos, tc.goarch, err)
		}
		if spec.fileTag != tc.wantTag || spec.archiveExt != tc.wantExt {
			t.Fatalf("resolveNodeArchiveSpec(%s, %s) = (%q, %q), want (%q, %q)",
				tc.goos, tc.goarch, spec.fileTag, spec.archiveExt, tc.wantTag, tc.wantExt)
		}
		gotBin := strings.ReplaceAll(NodeBinaryPath("/opt/ao/runtimes/node", tc.goos), `\`, "/")
		if !strings.HasSuffix(gotBin, "/"+tc.wantBin) {
			t.Fatalf("NodeBinaryPath(%s) = %q, want suffix /%s", tc.goos, gotBin, tc.wantBin)
		}
	}

	// Counterexample proving npm engines.node cannot be merged with strict SemVer comparison:
	// uppercase V prefix, partial major/minor bounds, and fail-open on unknown syntax.
	if matched, ok := MatchesNodeEngine("^20.19 || >=22.12", "V22.14.0"); !matched || !ok {
		t.Fatalf("expected uppercase V22.14.0 to match npm range, got matched=%v ok=%v", matched, ok)
	}
	if matched, ok := MatchesNodeEngine("2.56.1.2", "v22.14.0"); !matched || ok {
		t.Fatalf("4-part Windows version is not valid npm range and must fail-open (true, false), got (%v, %v)", matched, ok)
	}
}

func TestNodeSelfCheckFixHints(t *testing.T) {
	hints := nodeSelfCheckFixHints("linux", "node: error while loading shared libraries: libatomic.so.1: cannot open shared object file")
	if len(hints) == 0 || !strings.Contains(hints[0], "libatomic1") {
		t.Fatalf("expected libatomic1 install hint on Linux, got %v", hints)
	}
	gen := nodeSelfCheckFixHints("linux", "node: error while loading shared libraries: libstdc++.so.6: cannot open")
	if len(gen) == 0 || strings.Contains(gen[0], "security software") || strings.Contains(gen[0], "安全软件") {
		t.Fatalf("expected shared-library hint instead of AV hint on Linux, got %v", gen)
	}
	win := nodeSelfCheckFixHints("windows", "access denied")
	if len(win) == 0 || (!strings.Contains(win[0], "security software") && !strings.Contains(win[0], "安全软件")) {
		t.Fatalf("expected security software hint on Windows, got %v", win)
	}
}
