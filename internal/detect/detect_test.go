package detect

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseNodeMajor(t *testing.T) {
	if got := ParseNodeMajor("v22.14.0"); got != 22 {
		t.Fatalf("got %d, want 22", got)
	}
	if got := ParseNodeMajor("18.20.4"); got != 18 {
		t.Fatalf("got %d, want 18", got)
	}
	if got := ParseNodeMajor("invalid"); got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
}

func TestRunDoctorBlockingOSAndDisk(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	badOS := OSInfo{GOOS: "windows", GOARCH: "386", Display: "Windows 7", Supported: false, Reason: "系统过旧"}
	rep := Run(context.Background(), Options{
		AppHome:        t.TempDir(),
		MirrorCheckURL: srv.URL,
		HTTPClient:     srv.Client(),
		OSOverride:     &badOS,
		FreeDiskFn:     func(string) (uint64, error) { return 100 * 1024 * 1024, nil },
		LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		DetectAppFn:    func(context.Context) (bool, string) { return false, "" },
	})
	if !rep.HasBlockingFailure() {
		t.Fatalf("expected blocking failure for unsupported OS and low disk")
	}
}

func TestRunDoctorAllHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	goodOS := OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	rep := Run(context.Background(), Options{
		AppHome:        t.TempDir(),
		MirrorCheckURL: srv.URL,
		HTTPClient:     srv.Client(),
		OSOverride:     &goodOS,
		FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
		LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
			if name == "node" {
				return `C:\node\node.exe`, "v22.14.0", true
			}
			if name == "codex" {
				return `C:\npm\codex.cmd`, "0.174.0", true
			}
			return "", "", false
		},
		DetectAppFn: func(context.Context) (bool, string) { return true, `C:\ChatGPT\ChatGPT.exe` },
	})
	if rep.HasBlockingFailure() {
		t.Fatalf("expected no blocking failure, got items: %+v", rep.Items)
	}
	if !rep.NodeFound || rep.NodeMajor != 22 || !rep.CodexCLIFound || !rep.CodexAppFound {
		t.Fatalf("unexpected healthy report: %+v", rep)
	}
}

func TestEvaluateWindowsVersionFloor17763(t *testing.T) {
	cases := []struct {
		name      string
		major     uint32
		minor     uint32
		build     uint32
		arch      string
		supported bool
	}{
		{"win7", 6, 1, 7601, "amd64", false},
		{"win10_1709_too_old", 10, 0, 16299, "amd64", false},
		{"win10_1809_exact_floor", 10, 0, 17763, "amd64", true},
		{"win10_ltsc_19044", 10, 0, 19044, "amd64", true},
		{"win11_22631_amd64", 10, 0, 22631, "amd64", true},
		{"win11_22631_arm64", 10, 0, 22631, "arm64", true},
		{"win11_32bit_unsupported", 10, 0, 22631, "386", false},
	}
	for _, tc := range cases {
		got := EvaluateWindowsVersion(tc.major, tc.minor, tc.build, tc.arch)
		if got.Supported != tc.supported {
			t.Fatalf("%s: Supported=%v, want %v (reason=%q)", tc.name, got.Supported, tc.supported, got.Reason)
		}
	}
}
