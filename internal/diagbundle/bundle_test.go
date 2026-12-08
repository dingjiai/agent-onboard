package diagbundle

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func isolateDiagBundleEnv(t *testing.T) (fakeHome, fakeTemp string) {
	t.Helper()
	envRoot := t.TempDir()
	fakeHome = filepath.Join(envRoot, "Users", "testuser")
	fakeLocal := filepath.Join(fakeHome, "AppData", "Local")
	fakeRoaming := filepath.Join(fakeHome, "AppData", "Roaming")
	fakeTemp = filepath.Join(envRoot, "Temp")
	for _, d := range []string{fakeHome, fakeLocal, fakeRoaming, fakeTemp} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("HOME", fakeHome)
	t.Setenv("LOCALAPPDATA", fakeLocal)
	t.Setenv("APPDATA", fakeRoaming)
	t.Setenv("TEMP", fakeTemp)
	t.Setenv("TMP", fakeTemp)
	for _, k := range []string{
		"AGENT_ONBOARD_API_KEY",
		"OPENAI_API_KEY",
		"ANTHROPIC_API_KEY",
		"ANTHROPIC_AUTH_TOKEN",
		"CLAUDE_CODE_OAUTH_TOKEN",
	} {
		t.Setenv(k, "")
	}
	return fakeHome, fakeTemp
}

func readZipMap(t *testing.T, zipPath string) map[string]string {
	t.Helper()
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatalf("zip.OpenReader(%s): %v", zipPath, err)
	}
	defer zr.Close()

	files := make(map[string]string, len(zr.File))
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read zip entry %s: %v", f.Name, err)
		}
		files[f.Name] = string(data)
	}
	return files
}

func TestCreateAllowlistDenylistScrubbingAndPathMasking(t *testing.T) {
	root := t.TempDir()
	fakeHome := filepath.Join(root, "Users", "alice")
	fakeLocal := filepath.Join(fakeHome, "AppData", "Local")
	fakeAppData := filepath.Join(fakeHome, "AppData", "Roaming")
	fakeTemp := filepath.Join(fakeLocal, "Temp")
	appHome := filepath.Join(fakeLocal, "agent-onboard")
	codexHome := filepath.Join(fakeHome, ".codex")
	logsDir := filepath.Join(appHome, "logs")
	desktopDir := filepath.Join(fakeHome, "Desktop")

	for _, dir := range []string{fakeTemp, logsDir, codexHome, filepath.Join(codexHome, "backup-agent-onboard"), filepath.Join(appHome, "backup-agent-onboard"), desktopDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("HOME", fakeHome)
	t.Setenv("LOCALAPPDATA", fakeLocal)
	t.Setenv("APPDATA", fakeAppData)
	t.Setenv("TEMP", fakeTemp)
	t.Setenv("TMP", fakeTemp)
	for _, k := range []string{
		"OPENAI_API_KEY",
		"ANTHROPIC_API_KEY",
		"ANTHROPIC_AUTH_TOKEN",
		"CLAUDE_CODE_OAUTH_TOKEN",
	} {
		t.Setenv(k, "")
	}
	t.Setenv("AGENT_ONBOARD_API_KEY", "env-secret-ao-999888")

	// Seed denied / sensitive files inside BOTH AppHome and CodexHome — NONE may enter the zip.
	deniedSeeds := map[string]string{
		filepath.Join(codexHome, "auth.json"):                         `{"OPENAI_API_KEY":"sk-codex-auth-leak-1234567890"}`,
		filepath.Join(codexHome, "config.toml"):                       `api_key = "sk-codex-toml-leak-1234567890"`,
		filepath.Join(codexHome, "backup-agent-onboard", "auth.json"): `{"OPENAI_API_KEY":"sk-backup-auth-leak-1234567890"}`,
		filepath.Join(appHome, "auth.json"):                           `{"OPENAI_API_KEY":"sk-apphome-auth-leak-1234567890"}`,
		filepath.Join(appHome, "config.toml"):                         `secret = "apphome-toml-leak"`,
		filepath.Join(appHome, "secret.key"):                          `PRIVATE KEY LEAK`,
		filepath.Join(appHome, "cert.pem"):                            `PEM LEAK`,
		filepath.Join(appHome, "backup-agent-onboard", "auth.json"):   `{"OPENAI_API_KEY":"sk-apphome-backup-leak-1234567890"}`,
		filepath.Join(logsDir, "auth.json"):                           `{"OPENAI_API_KEY":"sk-logs-auth-leak-1234567890"}`,
		filepath.Join(logsDir, "secret.key"):                          `LOGS KEY LEAK`,
		filepath.Join(logsDir, "other.txt"):                           `NON-ALLOWLISTED TEXT`,
	}
	for p, content := range deniedSeeds {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Seed state.json with paths and a sensitive key.
	statePayload := map[string]any{
		"schema_version":  1,
		"tool_version":    "v0.9.9",
		"managed_bin_dir": filepath.Join(appHome, "bin"),
		"config_backups": map[string]string{
			"codex": filepath.Join(codexHome, "backup-agent-onboard"),
		},
		"api_key":        "raw-state-key-should-be-redacted",
		"has_api_key":    true,
		"proxy_endpoint": "http://proxyuser:proxypass@127.0.0.1:7890",
	}
	stateRaw, err := json.MarshalIndent(statePayload, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appHome, "state.json"), stateRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	// Seed a JSONL log containing multiple secret forms + paths.
	logEntry1, _ := json.Marshal(map[string]any{
		"ts":    "2026-12-07T10:00:00Z",
		"level": "error",
		"msg": fmt.Sprintf(
			`request failed: Authorization: Bearer bearer-tok-12345 key=sk-test-secret-1234567890 env=env-secret-ao-999888 explicit=my-explicit-cred-777 proxy=http://u1:p1@127.0.0.1:7890 path=%s local=%s temp=%s home=%s appdata=%s json={"api_key":"nested-json-secret"}`,
			filepath.Join(appHome, "bin"),
			filepath.Join(fakeLocal, "Programs", "Git"),
			filepath.Join(fakeTemp, "download.tmp"),
			filepath.Join(codexHome, "auth.json"),
			filepath.Join(fakeAppData, "npm"),
		),
		"token": "direct-log-token-field",
	})
	logEntry2, _ := json.Marshal(map[string]any{
		"ts":    "2026-12-07T10:00:01Z",
		"level": "info",
		"msg":   "all clear",
	})
	logContent := string(logEntry1) + "\n" + string(logEntry2) + "\n"
	if err := os.WriteFile(filepath.Join(logsDir, "run-20261207-100000-123.jsonl"), []byte(logContent), 0o600); err != nil {
		t.Fatal(err)
	}

	report := map[string]any{
		"ok":             false,
		"app_home":       appHome,
		"codex_home":     codexHome,
		"temp_file":      filepath.Join(fakeTemp, "probe.zip"),
		"roaming_dir":    filepath.Join(fakeAppData, "npm"),
		"error_detail":   "dial failed via http://bob:secretpass@proxy.corp:8080 with Bearer report-bearer-999 and sk-test-secret-1234567890 and env-secret-ao-999888",
		"openai_api_key": "report-direct-key-123",
	}

	fixedNow := time.Date(2026, 12, 7, 11, 22, 33, 0, time.UTC)
	res, err := Create(Options{
		AppHome:       appHome,
		CodexHome:     codexHome,
		Version:       "v0.9.9",
		Report:        report,
		Secrets:       []string{"my-explicit-cred-777"},
		NowFn:         func() time.Time { return fixedNow },
		DesktopDirFn:  func() (string, error) { return desktopDir, nil },
		UserHomeDirFn: func() (string, error) { return fakeHome, nil },
		CwdFn:         func() (string, error) { return filepath.Join(root, "cwd"), nil },
		TempDirFn:     func() string { return fakeTemp },
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	wantPath := filepath.Join(desktopDir, "agent-onboard-diag-20261207-112233.zip")
	if res.Path != wantPath {
		t.Fatalf("res.Path = %q, want %q", res.Path, wantPath)
	}
	if res.BytesWritten <= 0 {
		t.Fatalf("expected BytesWritten > 0, got %d", res.BytesWritten)
	}

	files := readZipMap(t, res.Path)

	// Strict allowlist check: ONLY README.txt, doctor.json, state.json, logs/run-20261207-100000-123.jsonl.
	wantEntries := []string{
		"README.txt",
		"doctor.json",
		"state.json",
		"logs/run-20261207-100000-123.jsonl",
	}
	if len(files) != len(wantEntries) {
		t.Fatalf("unexpected zip entry count %d, got keys: %v", len(files), res.FilesIncluded)
	}
	for _, name := range wantEntries {
		if _, ok := files[name]; !ok {
			t.Fatalf("missing expected entry %q in zip", name)
		}
	}

	// Zero secret / denied content leaks across EVERY file in the zip.
	forbiddenSubstrings := []string{
		"sk-codex-auth-leak-1234567890",
		"sk-codex-toml-leak-1234567890",
		"sk-backup-auth-leak-1234567890",
		"sk-apphome-auth-leak-1234567890",
		"apphome-toml-leak",
		"PRIVATE KEY LEAK",
		"PEM LEAK",
		"sk-apphome-backup-leak-1234567890",
		"sk-logs-auth-leak-1234567890",
		"LOGS KEY LEAK",
		"NON-ALLOWLISTED TEXT",
		"raw-state-key-should-be-redacted",
		"proxyuser:proxypass",
		"bearer-tok-12345",
		"sk-test-secret-1234567890",
		"env-secret-ao-999888",
		"my-explicit-cred-777",
		"u1:p1@",
		"nested-json-secret",
		"direct-log-token-field",
		"bob:secretpass",
		"report-bearer-999",
		"report-direct-key-123",
		fakeHome,
		fakeLocal,
		fakeTemp,
		fakeAppData,
	}
	for name, body := range files {
		for _, bad := range forbiddenSubstrings {
			if strings.Contains(body, bad) {
				t.Fatalf("entry %q leaked forbidden substring %q:\n%s", name, bad, body)
			}
		}
	}

	// Verify doctor.json is valid JSON with expected path prefix masking and redaction.
	var parsedDoctor map[string]any
	if err := json.Unmarshal([]byte(files["doctor.json"]), &parsedDoctor); err != nil {
		t.Fatalf("doctor.json is not valid JSON: %v\n%s", err, files["doctor.json"])
	}
	if !strings.HasPrefix(parsedDoctor["app_home"].(string), "<APPHOME>") {
		t.Fatalf("doctor.json app_home not masked with <APPHOME>: %q", parsedDoctor["app_home"])
	}
	if !strings.HasPrefix(parsedDoctor["codex_home"].(string), "<HOME>") {
		t.Fatalf("doctor.json codex_home not masked with <HOME>: %q", parsedDoctor["codex_home"])
	}
	if !strings.HasPrefix(parsedDoctor["temp_file"].(string), "<TEMP>") {
		t.Fatalf("doctor.json temp_file not masked with <TEMP>: %q", parsedDoctor["temp_file"])
	}
	if !strings.HasPrefix(parsedDoctor["roaming_dir"].(string), "<APPDATA>") {
		t.Fatalf("doctor.json roaming_dir not masked with <APPDATA>: %q", parsedDoctor["roaming_dir"])
	}
	if parsedDoctor["openai_api_key"] != "[已脱敏]" {
		t.Fatalf("doctor.json openai_api_key = %v", parsedDoctor["openai_api_key"])
	}
	// Ensure <HOME> wasn't HTML-escaped as \u003cHOME\u003e.
	if strings.Contains(files["doctor.json"], `\u003c`) {
		t.Fatalf("doctor.json HTML-escaped angle brackets:\n%s", files["doctor.json"])
	}

	// Verify state.json is valid JSON, keeps has_api_key bool, redacts api_key, and masks paths.
	var parsedState map[string]any
	if err := json.Unmarshal([]byte(files["state.json"]), &parsedState); err != nil {
		t.Fatalf("state.json is not valid JSON: %v\n%s", err, files["state.json"])
	}
	if parsedState["api_key"] != "[已脱敏]" {
		t.Fatalf("state.json api_key = %v", parsedState["api_key"])
	}
	if parsedState["has_api_key"] != true {
		t.Fatalf("state.json has_api_key = %v, want true", parsedState["has_api_key"])
	}
	if !strings.HasPrefix(parsedState["managed_bin_dir"].(string), "<APPHOME>") {
		t.Fatalf("state.json managed_bin_dir = %q", parsedState["managed_bin_dir"])
	}

	// Verify JSONL log lines are 100% valid JSONL after scrubbing.
	scanner := bufio.NewScanner(strings.NewReader(files["logs/run-20261207-100000-123.jsonl"]))
	lineCount := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		lineCount++
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("log line %d is not valid JSON: %v\n%s", lineCount, err, line)
		}
		if lineCount == 1 {
			if obj["token"] != "[已脱敏]" {
				t.Fatalf("log line 1 token = %v", obj["token"])
			}
			msg := obj["msg"].(string)
			for _, want := range []string{"<APPHOME>", "<LOCALAPPDATA>", "<TEMP>", "<HOME>", "<APPDATA>", "http://***@127.0.0.1:7890"} {
				if !strings.Contains(msg, want) {
					t.Fatalf("log line 1 msg missing %q:\n%s", want, msg)
				}
			}
		}
	}
	if lineCount != 2 {
		t.Fatalf("expected 2 valid JSONL lines, got %d", lineCount)
	}

	// Verify README.txt contains version and included files.
	if !strings.Contains(files["README.txt"], "v0.9.9") || !strings.Contains(files["README.txt"], "doctor.json") {
		t.Fatalf("unexpected README.txt:\n%s", files["README.txt"])
	}
}

type fakeSymlinkInfo struct {
	os.FileInfo
}

func (f fakeSymlinkInfo) Mode() os.FileMode {
	return os.ModeSymlink | 0o777
}

func TestCreateSkipsSymlinkInLogs(t *testing.T) {
	t.Run("deterministic lstat symlink guard", func(t *testing.T) {
		fakeHome, fakeTemp := isolateDiagBundleEnv(t)
		root := t.TempDir()
		appHome := filepath.Join(root, "app")
		logsDir := filepath.Join(appHome, "logs")
		outDir := filepath.Join(root, "out")
		if err := os.MkdirAll(logsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(outDir, 0o700); err != nil {
			t.Fatal(err)
		}

		symlinkLog := filepath.Join(logsDir, "run-20261207-110000-1.jsonl")
		if err := os.WriteFile(symlinkLog, []byte(`{"secret":"symlink-log-must-never-be-read"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		symlinkState := filepath.Join(appHome, "state.json")
		if err := os.WriteFile(symlinkState, []byte(`{"secret":"symlink-state-must-never-be-read"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		normalLog := filepath.Join(logsDir, "run-20261207-100000-1.jsonl")
		if err := os.WriteFile(normalLog, []byte(`{"ts":"2026-12-07T10:00:00Z","level":"info","msg":"normal"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		origLstat := lstatFn
		lstatFn = func(p string) (os.FileInfo, error) {
			info, err := origLstat(p)
			if err != nil {
				return nil, err
			}
			clean := filepath.Clean(p)
			if clean == filepath.Clean(symlinkLog) || clean == filepath.Clean(symlinkState) {
				return fakeSymlinkInfo{FileInfo: info}, nil
			}
			return info, nil
		}
		t.Cleanup(func() { lstatFn = origLstat })

		res, err := Create(Options{
			AppHome:       appHome,
			Version:       "v0.1.0",
			OutputPath:    outDir,
			UserHomeDirFn: func() (string, error) { return fakeHome, nil },
			TempDirFn:     func() string { return fakeTemp },
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}

		files := readZipMap(t, res.Path)
		if _, ok := files["logs/run-20261207-110000-1.jsonl"]; ok {
			t.Fatalf("symlink log must NOT be included in bundle")
		}
		if _, ok := files["state.json"]; ok {
			t.Fatalf("symlink state.json must NOT be included in bundle")
		}
		if _, ok := files["logs/run-20261207-100000-1.jsonl"]; !ok {
			t.Fatalf("normal log should be included in bundle")
		}
		for name, body := range files {
			if strings.Contains(body, "must-never-be-read") {
				t.Fatalf("entry %q leaked symlink content", name)
			}
		}
		symlinkWarns := 0
		for _, w := range res.Warnings {
			if strings.Contains(w, "符号链接") {
				symlinkWarns++
			}
		}
		if symlinkWarns < 2 {
			t.Fatalf("expected >=2 symlink skip warnings (state + log), got %v", res.Warnings)
		}
	})

	t.Run("real os symlink", func(t *testing.T) {
		fakeHome, fakeTemp := isolateDiagBundleEnv(t)
		root := t.TempDir()
		appHome := filepath.Join(root, "app")
		logsDir := filepath.Join(appHome, "logs")
		outDir := filepath.Join(root, "out")
		if err := os.MkdirAll(logsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(outDir, 0o700); err != nil {
			t.Fatal(err)
		}

		secretTarget := filepath.Join(root, "outside-secret.json")
		if err := os.WriteFile(secretTarget, []byte(`{"secret":"symlink-target-secret-value"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		symlinkLog := filepath.Join(logsDir, "run-20261207-110000-1.jsonl")
		if err := os.Symlink(secretTarget, symlinkLog); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("os.Symlink requires elevated privileges or Developer Mode on Windows: %v", err)
			}
			t.Fatalf("os.Symlink: %v", err)
		}

		normalLog := filepath.Join(logsDir, "run-20261207-100000-1.jsonl")
		if err := os.WriteFile(normalLog, []byte(`{"ts":"2026-12-07T10:00:00Z","level":"info","msg":"normal"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		res, err := Create(Options{
			AppHome:       appHome,
			Version:       "v0.1.0",
			OutputPath:    outDir,
			UserHomeDirFn: func() (string, error) { return fakeHome, nil },
			TempDirFn:     func() string { return fakeTemp },
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}

		files := readZipMap(t, res.Path)
		if _, ok := files["logs/run-20261207-110000-1.jsonl"]; ok {
			t.Fatalf("symlink log must NOT be included in bundle")
		}
		if _, ok := files["logs/run-20261207-100000-1.jsonl"]; !ok {
			t.Fatalf("normal log should be included in bundle")
		}
		for name, body := range files {
			if strings.Contains(body, "symlink-target-secret-value") {
				t.Fatalf("entry %q leaked symlink target content", name)
			}
		}
		foundWarn := false
		for _, w := range res.Warnings {
			if strings.Contains(w, "符号链接") {
				foundWarn = true
				break
			}
		}
		if !foundWarn {
			t.Fatalf("expected symlink skip warning, got warnings: %v", res.Warnings)
		}
	})
}

func TestCreateOversizedStateFileSkipped(t *testing.T) {
	fakeHome, fakeTemp := isolateDiagBundleEnv(t)
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	if err := os.MkdirAll(appHome, 0o700); err != nil {
		t.Fatal(err)
	}
	hugeState := fmt.Sprintf(`{"pad":"%s"}`, strings.Repeat("a", maxStateBytes+1024))
	if err := os.WriteFile(filepath.Join(appHome, "state.json"), []byte(hugeState), 0o600); err != nil {
		t.Fatal(err)
	}

	outZip := filepath.Join(root, "out.zip")
	res, err := Create(Options{
		AppHome:       appHome,
		Version:       "v0.4.0",
		OutputPath:    outZip,
		UserHomeDirFn: func() (string, error) { return fakeHome, nil },
		TempDirFn:     func() string { return fakeTemp },
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	files := readZipMap(t, res.Path)
	if _, ok := files["state.json"]; ok {
		t.Fatalf("oversized state.json (> 256 KiB) should have been skipped")
	}
	foundWarn := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "256 KiB") {
			foundWarn = true
			break
		}
	}
	if !foundWarn {
		t.Fatalf("expected 256 KiB warning for oversized state.json, got %v", res.Warnings)
	}
}

func TestCreateLogTailTruncationAndFiveFileCap(t *testing.T) {
	origCap := maxLogFileBytes
	maxLogFileBytes = 32 << 10 // 32 KiB exercises the exact tail-truncation path ~30x faster under -race
	t.Cleanup(func() { maxLogFileBytes = origCap })

	fakeHome, fakeTemp := isolateDiagBundleEnv(t)
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	logsDir := filepath.Join(appHome, "logs")
	outZip := filepath.Join(root, "diag.zip")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Create 7 log files with distinct ModTimes so only the 5 newest are included.
	baseTime := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	for i := 1; i <= 7; i++ {
		name := fmt.Sprintf("run-20261207-00000%d-1.jsonl", i)
		p := filepath.Join(logsDir, name)
		var content []byte
		if i == 7 {
			// Oversized (> maxLogFileBytes) newest log: verify tail complete lines are kept and head is dropped.
			var buf bytes.Buffer
			pad := strings.Repeat("x", 900)
			for lineNo := 1; lineNo <= 60; lineNo++ {
				fmt.Fprintf(&buf, `{"seq":%d,"level":"info","msg":"line-%04d-%s"}`+"\n", lineNo, lineNo, pad)
			}
			content = buf.Bytes()
			if len(content) <= maxLogFileBytes {
				t.Fatalf("test fixture must exceed maxLogFileBytes (%d), got %d", maxLogFileBytes, len(content))
			}
		} else {
			content = []byte(fmt.Sprintf(`{"file":%d,"msg":"ok"}`+"\n", i))
		}
		if err := os.WriteFile(p, content, 0o600); err != nil {
			t.Fatal(err)
		}
		mt := baseTime.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	res, err := Create(Options{
		AppHome:       appHome,
		Version:       "v0.2.0",
		OutputPath:    outZip,
		UserHomeDirFn: func() (string, error) { return fakeHome, nil },
		TempDirFn:     func() string { return fakeTemp },
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	files := readZipMap(t, res.Path)

	// Verify 5-file cap: files 3..7 present, files 1..2 excluded.
	for i := 1; i <= 2; i++ {
		name := fmt.Sprintf("logs/run-20261207-00000%d-1.jsonl", i)
		if _, ok := files[name]; ok {
			t.Fatalf("older log %s should have been excluded by 5-file cap", name)
		}
	}
	for i := 3; i <= 7; i++ {
		name := fmt.Sprintf("logs/run-20261207-00000%d-1.jsonl", i)
		if _, ok := files[name]; !ok {
			t.Fatalf("expected newest log %s to be included", name)
		}
	}

	// Verify file 7 was tail-truncated <= 1 MiB, reported in TruncatedLogs & README.txt, and stays valid JSONL.
	bigName := "logs/run-20261207-000007-1.jsonl"
	bigBody := files[bigName]
	if len(bigBody) == 0 || len(bigBody) > maxLogFileBytes {
		t.Fatalf("truncated log size = %d, want in (0, %d]", len(bigBody), maxLogFileBytes)
	}
	if len(res.TruncatedLogs) != 1 || res.TruncatedLogs[0] != bigName {
		t.Fatalf("TruncatedLogs = %v, want [%s]", res.TruncatedLogs, bigName)
	}
	if !strings.Contains(files["README.txt"], bigName) {
		t.Fatalf("README.txt missing truncated log entry %s", bigName)
	}
	if strings.Contains(bigBody, "line-0001-") {
		t.Fatalf("expected oldest lines to be dropped when tail-truncating")
	}
	if !strings.Contains(bigBody, "line-0060-") {
		t.Fatalf("expected newest tail line-0060 to be preserved")
	}

	scanner := bufio.NewScanner(strings.NewReader(bigBody))
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	lines := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		lines++
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("truncated log line %d is not valid JSON: %v", lines, err)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scanner error: %v", err)
	}
	if lines == 0 {
		t.Fatalf("expected complete JSONL lines in truncated log")
	}
}

func TestCreateDesktopCFAFallbackChain(t *testing.T) {
	fakeHome, _ := isolateDiagBundleEnv(t)
	root := t.TempDir()
	// Simulate an unwritable Desktop path by pointing to a regular file (blocks both IsDir and file creation).
	blockedDesktop := filepath.Join(fakeHome, "Desktop")
	if err := os.WriteFile(blockedDesktop, []byte("blocker"), 0o600); err != nil {
		t.Fatal(err)
	}
	cwdDir := filepath.Join(root, "cwd-fallback")
	tempDir := filepath.Join(root, "temp-fallback")
	if err := os.MkdirAll(cwdDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tempDir, 0o700); err != nil {
		t.Fatal(err)
	}

	fixedNow := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	res, err := Create(Options{
		Version:       "v0.3.0",
		Report:        map[string]any{"status": "warn"},
		NowFn:         func() time.Time { return fixedNow },
		DesktopDirFn:  func() (string, error) { return blockedDesktop, nil },
		UserHomeDirFn: func() (string, error) { return fakeHome, nil },
		CwdFn:         func() (string, error) { return cwdDir, nil },
		TempDirFn:     func() string { return tempDir },
	})
	if err != nil {
		t.Fatalf("Create fallback failed: %v", err)
	}

	wantPath := filepath.Join(cwdDir, "agent-onboard-diag-20261207-120000.zip")
	if res.Path != wantPath {
		t.Fatalf("fallback res.Path = %q, want %q", res.Path, wantPath)
	}
	if len(res.Warnings) == 0 {
		t.Fatalf("expected fallback warning when Desktop is blocked")
	}
	if !strings.Contains(res.Warnings[0], "桌面") {
		t.Fatalf("expected Chinese Desktop fallback warning, got %q", res.Warnings[0])
	}

	// Now block BOTH Desktop and CWD -> must fall through to TempDir.
	blockedCwd := filepath.Join(root, "blocked-cwd-file")
	if err := os.WriteFile(blockedCwd, []byte("blocker"), 0o600); err != nil {
		t.Fatal(err)
	}
	res2, err := Create(Options{
		Version:       "v0.3.0",
		Report:        map[string]any{"status": "warn"},
		NowFn:         func() time.Time { return fixedNow },
		DesktopDirFn:  func() (string, error) { return blockedDesktop, nil },
		UserHomeDirFn: func() (string, error) { return fakeHome, nil },
		CwdFn:         func() (string, error) { return blockedCwd, nil },
		TempDirFn:     func() string { return tempDir },
	})
	if err != nil {
		t.Fatalf("Create temp fallback failed: %v", err)
	}
	wantTempPath := filepath.Join(tempDir, "agent-onboard-diag-20261207-120000.zip")
	if res2.Path != wantTempPath {
		t.Fatalf("temp fallback res2.Path = %q, want %q", res2.Path, wantTempPath)
	}
	if len(res2.Warnings) < 2 {
		t.Fatalf("expected warnings for both Desktop and CWD fallback, got %v", res2.Warnings)
	}
}

func TestCreateExplicitOutputPathDoesNotFallback(t *testing.T) {
	fakeHome, _ := isolateDiagBundleEnv(t)
	root := t.TempDir()
	blocker := filepath.Join(root, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	badOut := filepath.Join(blocker, "child", "bundle.zip")
	fallbackDir := filepath.Join(root, "should-not-be-used")
	if err := os.MkdirAll(fallbackDir, 0o700); err != nil {
		t.Fatal(err)
	}

	_, err := Create(Options{
		Version:       "v0.3.0",
		OutputPath:    badOut,
		Report:        map[string]any{"ok": true},
		DesktopDirFn:  func() (string, error) { return fallbackDir, nil },
		UserHomeDirFn: func() (string, error) { return fakeHome, nil },
		CwdFn:         func() (string, error) { return fallbackDir, nil },
		TempDirFn:     func() string { return fallbackDir },
	})
	if err == nil {
		t.Fatalf("expected error for invalid explicit OutputPath, got nil")
	}
	entries, err := os.ReadDir(fallbackDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("explicit OutputPath must not fall back, found %d files in fallbackDir", len(entries))
	}
}

func TestCreateAtomicPartCleanupOnReplaceError(t *testing.T) {
	fakeHome, fakeTemp := isolateDiagBundleEnv(t)
	root := t.TempDir()
	targetZip := filepath.Join(root, "atomic-test.zip")

	origReplace := replaceFileFn
	partSeen := false
	seenSource := ""
	replaceFileFn = func(source, target string) error {
		seenSource = source
		if _, err := os.Stat(source); err == nil {
			partSeen = true
		}
		return errors.New("simulated replace failure")
	}
	t.Cleanup(func() {
		replaceFileFn = origReplace
	})

	_, err := Create(Options{
		Version:       "v0.3.0",
		OutputPath:    targetZip,
		Report:        map[string]any{"ok": true},
		UserHomeDirFn: func() (string, error) { return fakeHome, nil },
		TempDirFn:     func() string { return fakeTemp },
	})
	if err == nil {
		t.Fatalf("expected error from simulated ReplaceFile failure")
	}
	if !partSeen || seenSource == "" || seenSource == targetZip+".part" {
		t.Fatalf("expected unique temp .part file before ReplaceFile, partSeen=%v seenSource=%q", partSeen, seenSource)
	}
	if _, err := os.Stat(seenSource); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected temp .part file to be cleaned up on error, stat err=%v", err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(root, "*.part")); len(leftovers) != 0 {
		t.Fatalf("expected zero leftover .part files, got %v", leftovers)
	}
	if _, err := os.Stat(targetZip); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected target zip not to exist after failed replace, stat err=%v", err)
	}
}

func TestDeniedNamesCoverClaudeSecretsAndExtraRules(t *testing.T) {
	for _, denied := range []string{
		"settings.json",
		"sub/settings.local.json",
		".claude.json",
		".credentials.json",
		"backups/old.json",
		"backup-agent-onboard/manifest.json",
		"auth.json",
		"config.toml",
	} {
		if !isDeniedName(denied) {
			t.Fatalf("expected %q to be denied by default", denied)
		}
	}
	if !isDeniedNameWithExtras("custom-secret.yaml", []string{"custom-secret.yaml"}, nil) {
		t.Fatalf("expected ExtraDeniedFiles to block custom-secret.yaml")
	}
	if !isDeniedNameWithExtras("agent-vault/info.txt", nil, []string{"agent-vault"}) {
		t.Fatalf("expected ExtraExcludedDirs to block agent-vault/info.txt")
	}
	if isDeniedNameWithExtras("logs/run-1.jsonl", []string{"custom-secret.yaml"}, []string{"agent-vault"}) {
		t.Fatalf("expected allowlisted log file not to be denied")
	}

	// Create externalRoot before isolateDiagBundleEnv overrides TEMP so external-vault paths stay outside fakeHome/fakeTemp.
	externalRoot := t.TempDir()
	initHome, initTemp := isolateDiagBundleEnv(t)

	// Verify Create accepts AgentHomes, ExtraDeniedFiles, ExtraExcludedDirs cleanly and redacts Anthropic keys.
	outZip := filepath.Join(t.TempDir(), "multi-agent.zip")
	claudeHome := filepath.Join(t.TempDir(), ".claude")
	res, err := Create(Options{
		Version:           "v0.4.0",
		OutputPath:        outZip,
		AgentHomes:        []string{claudeHome},
		ExtraDeniedFiles:  []string{"settings.json", ".claude.json"},
		ExtraExcludedDirs: []string{"backups"},
		UserHomeDirFn:     func() (string, error) { return initHome, nil },
		TempDirFn:         func() string { return initTemp },
		Report: map[string]any{
			"anthropic_api_key":    "sk-ant-leak-123456",
			"anthropic_auth_token": "tok-ant-leak-789012",
		},
	})
	if err != nil {
		t.Fatalf("Create multi-agent bundle: %v", err)
	}
	files := readZipMap(t, res.Path)
	if strings.Contains(files["doctor.json"], "sk-ant-leak") || strings.Contains(files["doctor.json"], "tok-ant-leak") {
		t.Fatalf("doctor.json leaked anthropic credentials:\n%s", files["doctor.json"])
	}

	// Verify custom AgentHomes / CodexHome outside <HOME>/<TEMP> are masked with <AGENT_HOME>.
	fakeHome := filepath.Join(externalRoot, "userhome")
	fakeTemp := filepath.Join(externalRoot, "customtemp")
	if err := os.MkdirAll(fakeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fakeTemp, 0o700); err != nil {
		t.Fatal(err)
	}
	customClaudeDir := filepath.Join(externalRoot, "external-vault", "my-claude-dir")
	customCodexDir := filepath.Join(externalRoot, "external-vault", "my-codex-dir")
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("HOME", fakeHome)
	t.Setenv("LOCALAPPDATA", filepath.Join(fakeHome, "AppData", "Local"))
	t.Setenv("APPDATA", filepath.Join(fakeHome, "AppData", "Roaming"))
	t.Setenv("TEMP", fakeTemp)
	t.Setenv("TMP", fakeTemp)

	outZip2 := filepath.Join(t.TempDir(), "custom-agent-homes.zip")
	res2, err := Create(Options{
		Version:       "v0.4.0",
		OutputPath:    outZip2,
		CodexHome:     customCodexDir,
		AgentHomes:    []string{customClaudeDir},
		UserHomeDirFn: func() (string, error) { return fakeHome, nil },
		TempDirFn:     func() string { return fakeTemp },
		Report: map[string]any{
			"claude_cfg": filepath.Join(customClaudeDir, "settings.json"),
			"codex_cfg":  filepath.Join(customCodexDir, "config.toml"),
		},
	})
	if err != nil {
		t.Fatalf("Create custom agent homes bundle: %v", err)
	}
	files2 := readZipMap(t, res2.Path)
	if strings.Contains(files2["doctor.json"], "my-claude-dir") || strings.Contains(files2["doctor.json"], "my-codex-dir") {
		t.Fatalf("expected custom AgentHomes/CodexHome outside <HOME> to be masked, got:\n%s", files2["doctor.json"])
	}
	if !strings.Contains(files2["doctor.json"], "<AGENT_HOME>") {
		t.Fatalf("expected <AGENT_HOME> placeholder in doctor.json, got:\n%s", files2["doctor.json"])
	}
}

func TestCreateUsesSharedSensitiveKeyRedaction(t *testing.T) {
	fakeHome, fakeTemp := isolateDiagBundleEnv(t)
	outZip := filepath.Join(t.TempDir(), "shared-keys.zip")
	res, err := Create(Options{
		Version:       "v0.5.0",
		OutputPath:    outZip,
		UserHomeDirFn: func() (string, error) { return fakeHome, nil },
		TempDirFn:     func() string { return fakeTemp },
		Report: map[string]any{
			"Cookie":              "sid=bundle-cookie-111; theme=dark",
			"Set-Cookie":          "sid=bundle-setcookie-222; HttpOnly",
			"Proxy-Authorization": "Basic YnVuZGxlOnNlY3JldA==",
			"X-Auth-Token":        "bundle-xauth-333",
			"api-key":             "bundle-hyphen-ak-444",
			"private_key":         "bundle-privkey-555",
			"session_id":          "bundle-sessid-666",
			"has_token":           true,
			"is_secret":           false,
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	files := readZipMap(t, res.Path)
	body := files["doctor.json"]
	for _, leaked := range []string{
		"bundle-cookie-111",
		"bundle-setcookie-222",
		"YnVuZGxlOnNlY3JldA==",
		"bundle-xauth-333",
		"bundle-hyphen-ak-444",
		"bundle-privkey-555",
		"bundle-sessid-666",
	} {
		if strings.Contains(body, leaked) {
			t.Fatalf("doctor.json leaked %q:\n%s", leaked, body)
		}
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("doctor.json invalid JSON: %v\n%s", err, body)
	}
	for _, k := range []string{"Cookie", "Set-Cookie", "Proxy-Authorization", "X-Auth-Token", "api-key", "private_key", "session_id"} {
		if parsed[k] != "[已脱敏]" {
			t.Fatalf("doctor.json[%q] = %#v, want [已脱敏]", k, parsed[k])
		}
	}
	if parsed["has_token"] != true || parsed["is_secret"] != false {
		t.Fatalf("boolean flags corrupted: has_token=%v is_secret=%v", parsed["has_token"], parsed["is_secret"])
	}
}

type irregularFileInfo struct {
	os.FileInfo
	mode os.FileMode
}

func (i irregularFileInfo) Mode() os.FileMode { return i.mode }
func (i irregularFileInfo) IsDir() bool       { return i.mode.IsDir() }

func TestCreateRejectsModeIrregularReparsePoints(t *testing.T) {
	fakeHome, fakeTemp := isolateDiagBundleEnv(t)
	appHome := t.TempDir()
	logsDir := filepath.Join(appHome, "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(appHome, "state.json")
	if err := os.WriteFile(statePath, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logsDir, "run-20260101.jsonl")
	if err := os.WriteFile(logPath, []byte(`{"msg":"ok"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Case 1: state.json and logsDir marked ModeIrregular (NTFS junction).
	origLstat := lstatFn
	t.Cleanup(func() { lstatFn = origLstat })
	lstatFn = func(name string) (os.FileInfo, error) {
		fi, err := origLstat(name)
		if err != nil {
			return nil, err
		}
		if name == statePath {
			return irregularFileInfo{FileInfo: fi, mode: os.ModeIrregular}, nil
		}
		if name == logsDir {
			return irregularFileInfo{FileInfo: fi, mode: os.ModeDir | os.ModeIrregular}, nil
		}
		return fi, nil
	}

	res, err := Create(Options{
		Version:       "v0.5.0",
		AppHome:       appHome,
		OutputPath:    filepath.Join(t.TempDir(), "irregular-dir.zip"),
		Report:        map[string]any{"ok": true},
		UserHomeDirFn: func() (string, error) { return fakeHome, nil },
		TempDirFn:     func() string { return fakeTemp },
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	files := readZipMap(t, res.Path)
	if _, ok := files["state.json"]; ok {
		t.Fatalf("expected ModeIrregular state.json to be excluded")
	}
	if _, ok := files["logs/run-20260101.jsonl"]; ok {
		t.Fatalf("expected logs inside ModeIrregular logsDir to be excluded")
	}
	if len(res.Warnings) < 2 {
		t.Fatalf("expected warnings for irregular state.json and logsDir, got %v", res.Warnings)
	}

	// Case 2: normal logsDir, individual log file marked ModeIrregular.
	lstatFn = func(name string) (os.FileInfo, error) {
		fi, err := origLstat(name)
		if err != nil {
			return nil, err
		}
		if name == logPath {
			return irregularFileInfo{FileInfo: fi, mode: os.ModeIrregular}, nil
		}
		return fi, nil
	}
	res2, err := Create(Options{
		Version:       "v0.5.0",
		AppHome:       appHome,
		OutputPath:    filepath.Join(t.TempDir(), "irregular-log.zip"),
		Report:        map[string]any{"ok": true},
		UserHomeDirFn: func() (string, error) { return fakeHome, nil },
		TempDirFn:     func() string { return fakeTemp },
	})
	if err != nil {
		t.Fatalf("Create case 2: %v", err)
	}
	files2 := readZipMap(t, res2.Path)
	if _, ok := files2["logs/run-20260101.jsonl"]; ok {
		t.Fatalf("expected ModeIrregular log file to be excluded")
	}
	if len(res2.Warnings) == 0 {
		t.Fatalf("expected warning for irregular log file")
	}
}

func TestCreateCustomAppHomeEscapedJSONAndShortPathMasking(t *testing.T) {
	// Allocate externalRoot BEFORE isolateDiagBundleEnv overrides TEMP so customAppHome
	// sits completely outside <HOME>, <LOCALAPPDATA>, and <TEMP> (DU-P0-2).
	externalRoot := t.TempDir()
	fakeHome, fakeTemp := isolateDiagBundleEnv(t)

	customAppHome := filepath.Join(externalRoot, "corp-sandbox", "Long Custom AppHome Directory")
	logsDir := filepath.Join(customAppHome, "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}

	nodeExe := filepath.Join(customAppHome, "node", "node.exe")
	nestedPayloadBytes, err := json.Marshal(map[string]string{
		"managed_node": nodeExe,
	})
	if err != nil {
		t.Fatal(err)
	}

	stateJSON, err := json.Marshal(map[string]any{
		"schema_version":   2,
		"managed_node_dir": filepath.Join(customAppHome, "node"),
		"nested_escaped":   string(nestedPayloadBytes),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customAppHome, "state.json"), stateJSON, 0o600); err != nil {
		t.Fatal(err)
	}

	shortHome, _ := resolvePlatformPathAliases(customAppHome)
	logLineMap := map[string]string{
		"ts":    "2026-12-08T01:00:00Z",
		"level": "info",
		"msg":   "using node at " + nodeExe,
	}
	if shortHome != "" && !strings.EqualFold(shortHome, customAppHome) {
		logLineMap["short_msg"] = "short=" + filepath.Join(shortHome, "bin", "agent-onboard.exe")
	}
	logLineBytes, err := json.Marshal(logLineMap)
	if err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(logsDir, "run-20261208-010000-1.jsonl")
	if err := os.WriteFile(logFile, append(logLineBytes, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	reportMap := map[string]any{
		"app_home_bin":   filepath.Join(customAppHome, "bin", "agent-onboard.exe"),
		"nested_escaped": string(nestedPayloadBytes),
	}
	if shortHome != "" && !strings.EqualFold(shortHome, customAppHome) {
		reportMap["short_app_home"] = filepath.Join(shortHome, "node", "node.exe")
	}

	outZip := filepath.Join(t.TempDir(), "apphome-mask.zip")
	res, err := Create(Options{
		Version:       "v0.5.0",
		AppHome:       customAppHome,
		OutputPath:    outZip,
		Report:        reportMap,
		UserHomeDirFn: func() (string, error) { return fakeHome, nil },
		TempDirFn:     func() string { return fakeTemp },
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	files := readZipMap(t, res.Path)
	for _, entryName := range []string{"doctor.json", "state.json", "logs/run-20261208-010000-1.jsonl"} {
		body := files[entryName]
		if body == "" {
			t.Fatalf("missing %s in diagnostic zip", entryName)
		}
		if strings.Contains(body, "Long Custom AppHome Directory") || strings.Contains(body, "corp-sandbox") {
			t.Fatalf("%s leaked custom AppHome path:\n%s", entryName, body)
		}
		if shortHome != "" && !strings.EqualFold(shortHome, customAppHome) {
			shortBase := filepath.Base(shortHome)
			if strings.Contains(strings.ToLower(body), strings.ToLower(shortBase)) {
				t.Fatalf("%s leaked Windows 8.3 short AppHome segment %q:\n%s", entryName, shortBase, body)
			}
		}
		if !strings.Contains(body, "<APPHOME>") {
			t.Fatalf("expected <APPHOME> placeholder in %s:\n%s", entryName, body)
		}
	}
}

func TestCreateRejectsSymlinkOrIrregularAppHomeAndOutputPath(t *testing.T) {
	fakeHome, fakeTemp := isolateDiagBundleEnv(t)
	appHome := t.TempDir()
	logsDir := filepath.Join(appHome, "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appHome, "state.json"), []byte(`{"schema_version":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "run-20261208-020000-1.jsonl"), []byte(`{"msg":"hi"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	origLstat := lstatFn
	t.Cleanup(func() { lstatFn = origLstat })

	// 1. AppHome itself is a symlink/junction (DU-P0-3) -> state.json and logs/* must be skipped with warnings.
	lstatFn = func(name string) (os.FileInfo, error) {
		fi, err := origLstat(name)
		if err != nil {
			return nil, err
		}
		if filepath.Clean(name) == filepath.Clean(appHome) {
			return irregularFileInfo{FileInfo: fi, mode: os.ModeSymlink}, nil
		}
		return fi, nil
	}

	res, err := Create(Options{
		Version:       "v0.5.0",
		AppHome:       appHome,
		OutputPath:    filepath.Join(t.TempDir(), "symlink-apphome.zip"),
		Report:        map[string]any{"ok": true},
		UserHomeDirFn: func() (string, error) { return fakeHome, nil },
		TempDirFn:     func() string { return fakeTemp },
	})
	if err != nil {
		t.Fatalf("Create with symlinked AppHome should warn and skip AppHome files, got err: %v", err)
	}
	files := readZipMap(t, res.Path)
	if _, ok := files["state.json"]; ok {
		t.Fatalf("expected state.json skipped when AppHome itself is a symlink")
	}
	if _, ok := files["logs/run-20261208-020000-1.jsonl"]; ok {
		t.Fatalf("expected logs skipped when AppHome itself is a symlink")
	}
	if len(res.Warnings) == 0 {
		t.Fatalf("expected warning when AppHome itself is a symlink")
	}

	// 2. OutputPath parent directory is a symlink/junction -> fail closed!
	outParent := t.TempDir()
	outTarget := filepath.Join(outParent, "escape.zip")
	lstatFn = func(name string) (os.FileInfo, error) {
		fi, err := origLstat(name)
		if err != nil {
			return nil, err
		}
		if filepath.Clean(name) == filepath.Clean(outParent) {
			return irregularFileInfo{FileInfo: fi, mode: os.ModeSymlink}, nil
		}
		return fi, nil
	}
	if _, err := Create(Options{
		Version:       "v0.5.0",
		OutputPath:    outTarget,
		Report:        map[string]any{"ok": true},
		UserHomeDirFn: func() (string, error) { return fakeHome, nil },
		TempDirFn:     func() string { return fakeTemp },
	}); err == nil {
		t.Fatalf("expected Create to reject symlinked OutputPath parent directory")
	}
}
