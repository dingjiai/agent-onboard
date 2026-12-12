//go:build windows

package antigravity

import (
	"os"
	"path/filepath"
	"testing"
)

type memWinEnvStore struct {
	reg        map[string]string
	proc       map[string]string
	broadcasts int
}

func (m *memWinEnvStore) Get(name string) (string, bool, error) {
	v, ok := m.reg[name]
	return v, ok, nil
}
func (m *memWinEnvStore) Set(name, value string) error     { m.reg[name] = value; return nil }
func (m *memWinEnvStore) Delete(name string) error         { delete(m.reg, name); return nil }
func (m *memWinEnvStore) SetProcessEnv(name, value string) { m.proc[name] = value }
func (m *memWinEnvStore) UnsetProcessEnv(name string)      { delete(m.proc, name) }
func (m *memWinEnvStore) Broadcast()                       { m.broadcasts++ }

func TestProjectWindowsEnvBaselineAndRestore(t *testing.T) {
	dir := t.TempDir()
	backupDir := filepath.Join(dir, ".agent-onboard-bak")
	envPath := filepath.Join(dir, envFileName)

	store := &memWinEnvStore{
		reg:  map[string]string{envKeyAPIKey: "AIzaSyOriginalUserKey01234567890123456"},
		proc: map[string]string{},
	}

	// Write custom endpoint + new key.
	if err := os.WriteFile(envPath, formatManagedEnvFile("AIzaSyManagedNewKey0123456789012345678", "https://gw.example.com"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := projectWindowsEnv(backupDir, envPath, false, store); err != nil {
		t.Fatalf("projectWindowsEnv(active): %v", err)
	}
	if store.reg[envKeyAPIKey] != "AIzaSyManagedNewKey0123456789012345678" || store.reg[envKeyBaseURL] != "https://gw.example.com" {
		t.Fatalf("unexpected reg after active write: %+v", store.reg)
	}
	if store.proc[envKeyAPIKey] != "AIzaSyManagedNewKey0123456789012345678" || store.broadcasts != 1 {
		t.Fatalf("expected process env synced and broadcast=1, got proc=%+v broadcasts=%d", store.proc, store.broadcasts)
	}

	// Switch to official default URL: GOOGLE_GEMINI_BASE_URL must be deleted.
	if err := os.WriteFile(envPath, formatManagedEnvFile("AIzaSyManagedNewKey0123456789012345678", DefaultBaseURL), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := projectWindowsEnv(backupDir, envPath, false, store); err != nil {
		t.Fatalf("projectWindowsEnv(default url): %v", err)
	}
	if _, exists := store.reg[envKeyBaseURL]; exists {
		t.Fatalf("expected GOOGLE_GEMINI_BASE_URL deleted for official default URL, got %+v", store.reg)
	}

	// Remove .agent-onboard.env + restore: original user GEMINI_API_KEY must be restored and baseline deleted.
	_ = os.Remove(envPath)
	if err := projectWindowsEnv(backupDir, envPath, true, store); err != nil {
		t.Fatalf("projectWindowsEnv(restore): %v", err)
	}
	if store.reg[envKeyAPIKey] != "AIzaSyOriginalUserKey01234567890123456" {
		t.Fatalf("expected original GEMINI_API_KEY restored, got %+v", store.reg)
	}
	if _, err := os.Stat(filepath.Join(backupDir, baselineFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected env_baseline.json cleaned on restore, err=%v", err)
	}
}
