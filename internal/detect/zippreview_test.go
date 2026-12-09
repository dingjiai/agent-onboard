package detect

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDetectZipPreviewLaunchArchiversAndGuards(t *testing.T) {
	winTemp := `C:\Users\Alice\AppData\Local\Temp`

	tests := []struct {
		name         string
		exePath      string
		tempRoots    []string
		wantDetected bool
		wantArchiver string
	}{
		{
			name:         "Windows Explorer standard",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\Temp1_agent-onboard.zip\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "Windows Explorer",
		},
		{
			name:         "Windows Explorer versioned archive nested",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\Temp12_agent-onboard_v1.0.0_windows_amd64.zip\bin\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "Windows Explorer",
		},
		{
			name:         "Win11 Explorer native 7z preview",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\Temp1_agent-onboard.7z\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "Windows Explorer",
		},
		{
			name:         "Win11 Explorer native rar preview",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\Temp2_agent-onboard.rar\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "Windows Explorer",
		},
		{
			name:         "Win11 Explorer native tar.gz preview",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\Temp3_agent-onboard.tar.gz\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "Windows Explorer",
		},
		{
			name:         "Win11 Explorer GUID container archive preview",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\8f4e2a10-3b7c-4d91-9e12-123456789abc\agent-onboard_v0.2.0.zip\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "Windows Explorer",
		},
		{
			name:         "Win11 Store MSIX NanaZip AC Temp preview",
			exePath:      `C:\Users\Alice\AppData\Local\Packages\M2Team.NanaZip_gn423d0v9ab0p\AC\Temp\7zO1A2B3C4D.tmp\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "7-Zip / NanaZip",
		},
		{
			name:         "7-Zip open preview 7zO",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\7zO1A2B3C4D.tmp\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "7-Zip / NanaZip",
		},
		{
			name:         "NanaZip / 7-Zip extract preview 7zE lowercase",
			exePath:      `c:/users/alice/appdata/local/temp/7ze9f8e7d6c/agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "7-Zip / NanaZip",
		},
		{
			name:         "WinRAR Rar$EX",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\Rar$EXa1234.5678\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "WinRAR",
		},
		{
			name:         "WinRAR Rar$DI nested",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\Rar$DIa9876.123\agent-onboard\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "WinRAR",
		},
		{
			name:         "WinRAR generic Rar$",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\Rar$12345\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "WinRAR",
		},
		{
			name:         "Bandizip hex directly under temp",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\BZ1A2B3C4D\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "Bandizip",
		},
		{
			name:         "Bandizip tmp suffix directly under temp",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\BZ987654.tmp\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "Bandizip",
		},
		{
			name:         "360Zip dollar temp",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\360zip$temp\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "360Zip",
		},
		{
			name:         "360Zip plain temp",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\360ziptemp\sub\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "360Zip",
		},
		{
			name:         "PeaZip temp",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\peazip-tmp1234\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: true,
			wantArchiver: "PeaZip",
		},
		{
			name:         "8.3 short %TEMP% mismatch anchored via AppData Local Temp",
			exePath:      `C:\Users\ZhangSanLongName\AppData\Local\Temp\Temp1_agent-onboard.zip\agent-onboard.exe`,
			tempRoots:    []string{`C:\Users\ZHANGS~1\AppData\Local\Temp`},
			wantDetected: true,
			wantArchiver: "Windows Explorer",
		},
		{
			name:         "8.3 short exePath anchored via AppData Local Temp",
			exePath:      `C:\Users\ZHANGS~1\AppData\Local\Temp\7zO1234ABCD\agent-onboard.exe`,
			tempRoots:    []string{`C:\Users\ZhangSanLongName\AppData\Local\Temp`},
			wantDetected: true,
			wantArchiver: "7-Zip / NanaZip",
		},
		{
			name:         "Custom non-AppData temp root",
			exePath:      `D:\CustomTemp\Rar$EXa5555\agent-onboard.exe`,
			tempRoots:    []string{`D:\CustomTemp`},
			wantDetected: true,
			wantArchiver: "WinRAR",
		},
		{
			name:         "Unix custom temp root",
			exePath:      `/tmp/custom-temp/peazip-tmp/agent-onboard`,
			tempRoots:    []string{`/tmp/custom-temp`},
			wantDetected: true,
			wantArchiver: "PeaZip",
		},
		// Negative / non-temp / anti-false-positive cases
		{
			name:         "Normal Downloads folder",
			exePath:      `C:\Users\Alice\Downloads\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: false,
		},
		{
			name:         "Managed bin folder",
			exePath:      `C:\Users\Alice\AppData\Local\agent-onboard\bin\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: false,
		},
		{
			name:         "Archiver-like folder outside temp root must not match",
			exePath:      `C:\Users\Alice\Desktop\Temp1_agent-onboard.zip\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: false,
		},
		{
			name:         "Username starting with bz outside temp",
			exePath:      `C:\Users\bz1234\Downloads\agent-onboard.exe`,
			tempRoots:    []string{`C:\Users\bz1234\AppData\Local\Temp`},
			wantDetected: false,
		},
		{
			name:         "Username starting with bz inside temp non-bandizip subfolder",
			exePath:      `C:\Users\bz1234\AppData\Local\Temp\my-tool\agent-onboard.exe`,
			tempRoots:    []string{`C:\Users\bz1234\AppData\Local\Temp`},
			wantDetected: false,
		},
		{
			name:         "Bandizip pattern nested below unrelated folder must not match",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\my-project\BZ1A2B3C4D\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: false,
		},
		{
			name:         "bzip2 folder under temp must not match Bandizip",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\bzip2\agent-onboard.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: false,
		},
		{
			name:         "go test binary under temp must not match",
			exePath:      `C:\Users\Alice\AppData\Local\Temp\go-build12345678\b001\detect.test.exe`,
			tempRoots:    []string{winTemp},
			wantDetected: false,
		},
		{
			name:         "Empty path",
			exePath:      "",
			tempRoots:    []string{winTemp},
			wantDetected: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := DetectZipPreviewLaunch(tc.exePath, tc.tempRoots...)
			if got.Detected != tc.wantDetected {
				t.Fatalf("DetectZipPreviewLaunch(%q, %v) Detected=%v (archiver=%q), want %v", tc.exePath, tc.tempRoots, got.Detected, got.Archiver, tc.wantDetected)
			}
			if tc.wantDetected {
				if got.Archiver != tc.wantArchiver {
					t.Fatalf("Archiver = %q, want %q", got.Archiver, tc.wantArchiver)
				}
				if got.ExePath == "" {
					t.Fatalf("expected non-empty ExePath when Detected=true")
				}
			} else if got.Archiver != "" || got.ExePath != "" {
				t.Fatalf("expected clean zero ZipPreviewInfo when Detected=false, got %+v", got)
			}
		})
	}
}

func TestDetectZipPreviewLaunchRealTempDir(t *testing.T) {
	tmpRoot := t.TempDir()
	previewDir := filepath.Join(tmpRoot, "Temp1_agent-onboard.zip")
	if err := os.MkdirAll(previewDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	fakeExe := filepath.Join(previewDir, "agent-onboard.exe")
	if err := os.WriteFile(fakeExe, []byte("stub"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	got := DetectZipPreviewLaunch(fakeExe, tmpRoot)
	if !got.Detected || got.Archiver != "Windows Explorer" {
		t.Fatalf("expected Windows Explorer detection on real temp dir, got %+v", got)
	}
}

func TestDetectZipPreviewLaunchFallsBackToOrigExeEnv(t *testing.T) {
	tmpRoot := t.TempDir()
	origExe := filepath.Join(tmpRoot, "7zO1234", "agent-onboard.exe")
	curExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	t.Setenv(EnvOrigExe, origExe)
	t.Cleanup(func() {
		origExeMu.Lock()
		capturedOrigExe = ""
		origExeMu.Unlock()
	})

	CaptureOrigExeFromEnv()
	if os.Getenv(EnvOrigExe) != "" {
		t.Fatalf("expected %s to be unset after CaptureOrigExeFromEnv", EnvOrigExe)
	}

	got := DetectZipPreviewLaunch(curExe, tmpRoot)
	if !got.Detected || got.Archiver != "7-Zip / NanaZip" {
		t.Fatalf("expected 7-Zip detection via captured orig exe, got %+v", got)
	}
}
