package detect

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDetectAppxFromAppModelSeparatesArchAndBundleAndExcludesPreview(t *testing.T) {
	tmp := t.TempDir()
	wtRoot := filepath.Join(tmp, "Microsoft.WindowsTerminal_1.22.10352.0_x64__8wekyb3d8bbwe")
	previewRoot := filepath.Join(tmp, "Microsoft.WindowsTerminalPreview_1.23.10000.0_x64__8wekyb3d8bbwe")
	if err := os.MkdirAll(wtRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(previewRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	subkeys := []string{
		"Microsoft.WindowsTerminalPreview_1.23.10000.0_x64__8wekyb3d8bbwe",
		"Microsoft.WindowsTerminal_2026.215.100.0_neutral_~_8wekyb3d8bbwe",
		"Microsoft.WindowsTerminal_1.22.10352.0_x64__8wekyb3d8bbwe",
	}
	roots := map[string]string{
		"Microsoft.WindowsTerminalPreview_1.23.10000.0_x64__8wekyb3d8bbwe": previewRoot,
		"Microsoft.WindowsTerminal_1.22.10352.0_x64__8wekyb3d8bbwe":        wtRoot,
	}

	info, found, err := detectAppxFromAppModel(
		AppxMatchOptions{ExactName: "Microsoft.WindowsTerminal"},
		func() ([]string, error) { return subkeys, nil },
		func(sub string) string { return roots[sub] },
		os.Stat,
	)
	if err != nil {
		t.Fatalf("detectAppxFromAppModel error: %v", err)
	}
	if !found {
		t.Fatal("expected Microsoft.WindowsTerminal to be found")
	}
	if info.PackageName != "Microsoft.WindowsTerminal" {
		t.Fatalf("PackageName = %q, want Microsoft.WindowsTerminal", info.PackageName)
	}
	if info.ArchVersion != "1.22.10352.0" {
		t.Fatalf("ArchVersion = %q, want 1.22.10352.0", info.ArchVersion)
	}
	if info.BundleVersion != "2026.215.100.0" {
		t.Fatalf("BundleVersion = %q, want 2026.215.100.0", info.BundleVersion)
	}

	// Bundle-only metadata without an arch package must NOT report installed.
	_, foundBundleOnly, err := detectAppxFromAppModel(
		AppxMatchOptions{ExactName: "Microsoft.WindowsTerminal"},
		func() ([]string, error) {
			return []string{"Microsoft.WindowsTerminal_2026.215.100.0_neutral_~_8wekyb3d8bbwe"}, nil
		},
		func(string) string { return wtRoot },
		os.Stat,
	)
	if err != nil || foundBundleOnly {
		t.Fatalf("bundle-only entry must not be reported as installed: found=%v err=%v", foundBundleOnly, err)
	}

	// Preview-only machine must NOT match ExactName Microsoft.WindowsTerminal.
	_, foundPreviewOnly, err := detectAppxFromAppModel(
		AppxMatchOptions{ExactName: "Microsoft.WindowsTerminal"},
		func() ([]string, error) {
			return []string{"Microsoft.WindowsTerminalPreview_1.23.10000.0_x64__8wekyb3d8bbwe"}, nil
		},
		func(sub string) string { return roots[sub] },
		os.Stat,
	)
	if err != nil || foundPreviewOnly {
		t.Fatalf("preview package must not satisfy ExactName Microsoft.WindowsTerminal: found=%v err=%v", foundPreviewOnly, err)
	}
}

func TestReadPEProductVersionHandlesInvalidAndSystemExe(t *testing.T) {
	// Missing file and corrupt non-PE file must fail safely without panic.
	if v, ok := ReadPEProductVersion(filepath.Join(t.TempDir(), "missing.exe")); ok || v != "" {
		t.Fatalf("expected missing file to return empty/false, got %q %v", v, ok)
	}
	junk := filepath.Join(t.TempDir(), "corrupt.exe")
	if err := os.WriteFile(junk, []byte("not-a-pe-binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	if v, ok := ReadPEProductVersion(junk); ok || v != "" {
		t.Fatalf("expected corrupt file to return empty/false, got %q %v", v, ok)
	}
	zero := filepath.Join(t.TempDir(), "zero-wt.exe")
	if err := os.WriteFile(zero, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if v, ok := ReadPEProductVersionQuad(zero); ok || v != "" {
		t.Fatalf("expected 0-byte stub to return empty/false for Quad, got %q %v", v, ok)
	}
	if v, ok := ReadPEProductVersionQuad(junk); ok || v != "" {
		t.Fatalf("expected corrupt file to return empty/false for Quad, got %q %v", v, ok)
	}

	if runtime.GOOS == "windows" {
		sysRoot := os.Getenv("SystemRoot")
		if sysRoot == "" {
			sysRoot = `C:\Windows`
		}
		cmdExe := filepath.Join(sysRoot, "System32", "cmd.exe")
		if _, err := os.Stat(cmdExe); err == nil {
			v, ok := ReadPEProductVersion(cmdExe)
			if !ok || v == "" || strings.Count(v, ".") != 2 {
				t.Fatalf("expected valid 3-part PE product version for %s, got %q %v", cmdExe, v, ok)
			}
			vq, okQ := ReadPEProductVersionQuad(cmdExe)
			if !okQ || vq == "" || strings.Count(vq, ".") != 3 || !strings.HasPrefix(vq, v+".") {
				t.Fatalf("expected valid 4-part PE product version starting with %q for %s, got %q %v", v+".", cmdExe, vq, okQ)
			}
		}
	}
}
