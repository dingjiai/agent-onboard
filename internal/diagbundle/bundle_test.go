package diagbundle

import (
	"archive/zip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCreateAllowlistRedactionAndSymlinkedDesktopSupport(t *testing.T) {
	base := t.TempDir()
	userHome := filepath.Join(base, "Users", "alice")
	appHome := filepath.Join(userHome, "AppData", "Local", "agent-onboard")
	codexHome := filepath.Join(userHome, ".codex")
	claudeHome := filepath.Join(userHome, ".claude")
	realDesktop := filepath.Join(base, "OneDrive", "Desktop")
	linkedDesktop := filepath.Join(userHome, "Desktop")

	for _, d := range []string{filepath.Join(appHome, "logs"), codexHome, claudeHome, realDesktop} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate OneDrive symlinked/redirected Desktop: must succeed without false-positive containment error!
	desktopDir := realDesktop
	if err := os.Symlink(realDesktop, linkedDesktop); err == nil {
		desktopDir = linkedDesktop
	}

	secret := "sk-live-supersecret99887766"
	// Sensitive files that MUST NEVER enter the bundle:
	_ = os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"OPENAI_API_KEY":"`+secret+`"}`), 0o600)
	_ = os.WriteFile(filepath.Join(claudeHome, "settings.json"), []byte(`{"env":{"ANTHROPIC_API_KEY":"`+secret+`"}}`), 0o600)
	_ = os.MkdirAll(filepath.Join(appHome, "profiles"), 0o700)
	_ = os.WriteFile(filepath.Join(appHome, "profiles", "codex.json"), []byte(`{"agent_id":"codex","api_key":"`+secret+`"}`), 0o600)
	if !isDeniedEntry("profiles/codex.json", nil, nil) {
		t.Fatalf("expected profiles/codex.json denied at directory level")
	}
	_ = os.WriteFile(filepath.Join(appHome, "state.json"), []byte(`{"schema_version":2,"managed_node_dir":"`+strings.ReplaceAll(appHome, `\`, `\\`)+`"}`), 0o600)
	_ = os.WriteFile(filepath.Join(appHome, "logs", "run-20261208-120000-1.jsonl"), []byte(`{"level":"error","msg":"key=`+secret+` path=`+strings.ReplaceAll(userHome, `\`, `\\`)+`"}\n`), 0o600)

	res, err := Create(Options{
		AppHome:       appHome,
		CodexHome:     codexHome,
		AgentHomes:    []string{claudeHome},
		Version:       "0.2.0",
		Report:        map[string]any{"node_path": filepath.Join(appHome, "node.exe"), "token_hint": secret},
		Secrets:       []string{secret},
		NowFn:         func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) },
		DesktopDirFn:  func() (string, error) { return desktopDir, nil },
		UserHomeDirFn: func() (string, error) { return userHome, nil },
		CwdFn:         func() (string, error) { return base, nil },
		TempDirFn:     func() string { return base },
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	zr, err := zip.OpenReader(res.Path)
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	defer zr.Close()

	seen := map[string]string{}
	for _, f := range zr.File {
		if strings.Contains(f.Name, "auth.json") || strings.Contains(f.Name, "settings.json") || strings.Contains(f.Name, "profiles/") {
			t.Fatalf("forbidden sensitive file included in bundle: %s", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		content := string(b)
		if strings.Contains(content, secret) || strings.Contains(content, "alice") {
			t.Fatalf("entry %s leaked secret or username:\n%s", f.Name, content)
		}
		seen[f.Name] = content
	}

	for _, req := range []string{"README.txt", "doctor.json", "state.json", "logs/run-20261208-120000-1.jsonl"} {
		if _, ok := seen[req]; !ok {
			t.Fatalf("missing expected entry %q in %v", req, res.FilesIncluded)
		}
	}
}

func TestCreateDesktopFallbackWhenDesktopBlocked(t *testing.T) {
	fallbackDir := t.TempDir()
	res, err := Create(Options{
		Version:       "0.2.0",
		DesktopDirFn:  func() (string, error) { return "", errors.New("CFA blocked") },
		UserHomeDirFn: func() (string, error) { return filepath.Join(fallbackDir, "missing-home"), nil },
		CwdFn:         func() (string, error) { return fallbackDir, nil },
		TempDirFn:     func() string { return fallbackDir },
	})
	if err != nil {
		t.Fatalf("Create fallback failed: %v", err)
	}
	if filepath.Dir(res.Path) != fallbackDir || len(res.Warnings) == 0 {
		t.Fatalf("expected fallback to CWD with warning, got path=%q warnings=%v", res.Path, res.Warnings)
	}
}
