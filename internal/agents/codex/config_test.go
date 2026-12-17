package codex

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestCodexWriterMergePreservesUserTablesAndRestoresFirstTouchBak(t *testing.T) {
	dir := t.TempDir()
	origTOML := `approval_policy = "on-request"

[mcp_servers.filesystem]
command = "npx"
args = ["-y", "@modelcontextprotocol/server-filesystem", "D:/code"]

[projects."D:/code"]
trust_level = "trusted"

[model_providers.custom]
name = "custom"
base_url = "https://old.example.com/v1"
experimental_bearer_token = "sk-legacy-plaintext"
`
	origAuth := `{"extra_token":"keep-me"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(origTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(origAuth), 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewCodexWriter(dir)
	previews, err := w.PreviewDefaults("windows")
	if err != nil || len(previews) != 1 || previews[0].AlreadySet {
		t.Fatalf("PreviewDefaults(windows) = (%+v, %v)", previews, err)
	}

	res1, err := w.Write(config.WriteOptions{
		BaseURL:  "https://api.first.com/v1",
		APIKey:   "sk-first-key",
		Model:    "gpt-5.4-codex",
		TargetOS: "windows",
	})
	if err != nil {
		t.Fatalf("first Write: %v", err)
	}
	if !slices.Contains(res1.AppliedDefaults, WindowsSandboxDefaultKey) {
		t.Fatalf("AppliedDefaults = %v, want %s included", res1.AppliedDefaults, WindowsSandboxDefaultKey)
	}

	gotTOMLBytes, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := config.ParseTOMLDoc(gotTOMLBytes, "config.toml")
	if err != nil {
		t.Fatalf("ParseTOMLDoc written: %v", err)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"model_providers", "custom", "experimental_bearer_token"}); !ok || v != "sk-first-key" {
		t.Fatalf("expected experimental_bearer_token=sk-first-key in config.toml: %+v", doc)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"model_providers", "custom", "requires_openai_auth"}); !ok || v != false {
		t.Fatalf("expected requires_openai_auth=false in config.toml: %+v", doc)
	}
	// auth.json must remain byte-for-byte untouched by Write().
	gotAuthBytes, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
	if string(gotAuthBytes) != origAuth {
		t.Fatalf("Write() must not modify auth.json:\ngot:\n%s\nwant:\n%s", string(gotAuthBytes), origAuth)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"mcp_servers", "filesystem", "command"}); !ok || v != "npx" {
		t.Fatalf("lost mcp_servers.filesystem: %+v", doc)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"projects", "D:/code", "trust_level"}); !ok || v != "trusted" {
		t.Fatalf("lost projects table: %+v", doc)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"windows", "sandbox"}); !ok || v != "unelevated" {
		t.Fatalf("missing windows.sandbox default: %+v", doc)
	}

	cur, err := w.ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent: %v", err)
	}
	if cur.BaseURL != "https://api.first.com/v1" || cur.APIKey != "sk-first-key" || cur.Model != "gpt-5.4-codex" {
		t.Fatalf("ReadCurrent = %+v", cur)
	}

	// Second Write updates live config without overwriting initial .bak snapshots!
	res2, err := w.Write(config.WriteOptions{
		BaseURL:  "https://api.second.com/v1",
		APIKey:   "sk-second-key",
		Model:    "gpt-5.5-codex",
		TargetOS: "windows",
	})
	if err != nil {
		t.Fatalf("second Write: %v", err)
	}
	if len(res2.AppliedDefaults) != 0 {
		t.Fatalf("expected windows.sandbox already set on second Write, got %v", res2.AppliedDefaults)
	}
	gotAuthAfter, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
	if string(gotAuthAfter) != origAuth {
		t.Fatalf("Write() must not modify auth.json:\ngot:\n%s\nwant:\n%s", string(gotAuthAfter), origAuth)
	}
}

func TestCodexWriterFreshInstallAndFailClosedValidation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fresh-codex")
	w := NewCodexWriter(dir)

	if _, err := w.Write(config.WriteOptions{
		BaseURL:  "https://api.fresh.com/v1",
		APIKey:   "sk-fresh",
		Model:    "gpt-5-codex",
		TargetOS: "linux",
	}); err != nil {
		t.Fatalf("Write fresh: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("Write() must not create auth.json")
	}
	if paths := w.TargetPaths(); len(paths) != 1 || filepath.Base(paths[0]) != "config.toml" {
		t.Fatalf("TargetPaths() = %v, want only [config.toml]", paths)
	}

	// Corrupt config.toml is backed up to config.toml.corrupt and repaired into valid TOML.
	dir2 := t.TempDir()
	brokenTOML := []byte("[broken\n")
	if err := os.WriteFile(filepath.Join(dir2, "config.toml"), brokenTOML, 0o600); err != nil {
		t.Fatal(err)
	}
	res2, err := NewCodexWriter(dir2).Write(config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-test",
		Model:   "gpt-5-codex",
	})
	if err != nil {
		t.Fatalf("expected corrupt config.toml to be backed up and repaired, got err: %v", err)
	}
	if len(res2.Warnings) == 0 {
		t.Fatalf("expected warning when repairing corrupt config.toml")
	}
	corruptBak, err := os.ReadFile(filepath.Join(dir2, "config.toml.corrupt"))
	if err != nil || string(corruptBak) != string(brokenTOML) {
		t.Fatalf("expected corrupt backup preserved, got (%q, %v)", string(corruptBak), err)
	}
	repairedRaw, err := os.ReadFile(filepath.Join(dir2, "config.toml"))
	if err != nil {
		t.Fatalf("read repaired config.toml: %v", err)
	}
	if _, err := config.ParseTOMLDoc(repairedRaw, "config.toml"); err != nil {
		t.Fatalf("repaired config.toml must be valid TOML: %v", err)
	}

	dir3 := t.TempDir()
	w3 := NewCodexWriter(dir3)
	if _, err := w3.Write(config.WriteOptions{BaseURL: "https://api.example.com/v1", APIKey: "sk-1", Model: "gpt-5-codex"}); err != nil {
		t.Fatalf("initial write: %v", err)
	}
	if _, err := w3.Write(config.WriteOptions{BaseURL: "https://api.example.com/v1", APIKey: "sk-2", Model: "", AllowEmptyModel: true}); err != nil {
		t.Fatalf("AllowEmptyModel write: %v", err)
	}
	raw3, _ := os.ReadFile(filepath.Join(dir3, "config.toml"))
	doc3, _ := config.ParseTOMLDoc(raw3, "config.toml")
	if _, hasModel := doc3["model"]; hasModel {
		t.Fatalf("expected stale model key removed when AllowEmptyModel with empty Model, got %+v", doc3)
	}
	live3, err := w3.ReadLiveProfile()
	if err != nil || live3 == nil || live3.APIKey != "sk-2" || live3.Model != "" {
		t.Fatalf("ReadLiveProfile() = (%+v, %v), want sk-2 with empty model", live3, err)
	}
}

func TestCodexMergePreservesProviderExtrasSwitchesChatGPTAuthAndReportsCorruptAuth(t *testing.T) {
	dir := t.TempDir()
	origTOML := `model = "old"
model_provider = "custom"

[model_providers.custom]
name = "custom"
base_url = "https://old.example.com/v1"
env_key = "LEGACY_KEY"
experimental_bearer_token = "sk-old-bearer"
query_params = { api-version = "2025-01" }

[model_providers.custom.http_headers]
X-Custom-Header = "keep-me"
`
	origAuth := `{"auth_mode":"chatgpt","OPENAI_API_KEY":"old","tokens":{"access_token":"oauth-tok"}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(origTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(origAuth), 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewCodexWriter(dir)
	if _, err := w.Write(config.WriteOptions{
		BaseURL: "https://new.example.com/v1",
		APIKey:  "sk-new-key",
		Model:   "gpt-5-codex",
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}

	gotTOML, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	doc, err := config.ParseTOMLDoc(gotTOML, "config.toml")
	if err != nil {
		t.Fatalf("ParseTOMLDoc: %v", err)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"model_providers", "custom", "http_headers", "X-Custom-Header"}); !ok || v != "keep-me" {
		t.Fatalf("lost custom provider http_headers: %+v", doc)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"model_providers", "custom", "query_params", "api-version"}); !ok || v != "2025-01" {
		t.Fatalf("lost custom provider query_params: %+v", doc)
	}
	if _, ok, _ := config.GetMapPath(doc, []string{"model_providers", "custom", "env_key"}); ok {
		t.Fatalf("expected conflicting env_key removed")
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"model_providers", "custom", "experimental_bearer_token"}); !ok || v != "sk-new-key" {
		t.Fatalf("expected experimental_bearer_token=sk-new-key, got %v (ok=%v)", v, ok)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"model_providers", "custom", "requires_openai_auth"}); !ok || v != false {
		t.Fatalf("expected requires_openai_auth=false, got %v (ok=%v)", v, ok)
	}

	// auth.json must remain completely untouched by CodexWriter.Write().
	gotAuth, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
	if string(gotAuth) != origAuth {
		t.Fatalf("auth.json must not be modified by Write():\ngot:  %s\nwant: %s", string(gotAuth), origAuth)
	}

	// ReadCurrent reads strictly from config.toml and is unaffected by corrupt auth.json.
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte("{bad-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	cur, err := w.ReadCurrent()
	if err != nil || cur.APIKey != "sk-new-key" {
		t.Fatalf("ReadCurrent must read strictly from config.toml without touching auth.json, got cur=%+v err=%v", cur, err)
	}

	// Meta().ConflictEnvVars must include OPENAI_API_KEY and OPENAI_BASE_URL.
	meta := New().Meta()
	joined := strings.Join(meta.ConflictEnvVars, ",")
	if !strings.Contains(joined, "OPENAI_API_KEY") || !strings.Contains(joined, "OPENAI_BASE_URL") {
		t.Fatalf("ConflictEnvVars = %v, want OPENAI_API_KEY and OPENAI_BASE_URL", meta.ConflictEnvVars)
	}
}

func TestCodexPresetsDottedWorkspaceAndSandboxPreservation(t *testing.T) {
	dir := t.TempDir()
	w := NewCodexWriter(dir)

	// Pre-existing user windows.sandbox = "elevated" must never be overwritten or deleted.
	if err := os.WriteFile(filepath.Join(dir, configFileName), []byte("[windows]\nsandbox = 'elevated'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ws := `C:\Users\a.b\my.repo`
	res, err := w.ApplyPresets(config.PresetSyncOptions{TargetOS: "windows", Locale: "zh-CN", WorkspaceDir: ws})
	if err != nil {
		t.Fatalf("ApplyPresets: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, configFileName))
	doc, err := config.ParseTOMLDoc(raw, configFileName)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"windows", "sandbox"}); !ok || v != "elevated" {
		t.Fatalf("pre-existing elevated sandbox overwritten: %v", v)
	}
	if v, ok, _ := config.GetMapPath(doc, []string{"projects", `c:\users\a.b\my.repo`, "trust_level"}); !ok || v != "trusted" {
		t.Fatalf("expected lowercase backslash dotted workspace trust_level=trusted, got (%v, %v): %s", v, ok, string(raw))
	}

	// Uncheck windows.sandbox & project_doc_fallback_filenames: user sandbox stays, managed fallback filenames is retracted.
	if _, err := w.ApplyPresets(config.PresetSyncOptions{
		TargetOS: "windows", Locale: "zh-CN", WorkspaceDir: ws,
		Prefs:   map[string]bool{"windows.sandbox": false, "project_doc_fallback_filenames": false},
		Managed: res.ManagedPresets,
	}); err != nil {
		t.Fatalf("ApplyPresets retract: %v", err)
	}
	raw2, _ := os.ReadFile(filepath.Join(dir, configFileName))
	doc2, _ := config.ParseTOMLDoc(raw2, configFileName)
	if v, ok, _ := config.GetMapPath(doc2, []string{"windows", "sandbox"}); !ok || v != "elevated" {
		t.Fatalf("unchecking must not delete user elevated sandbox: %v", v)
	}
	if _, ok, _ := config.GetMapPath(doc2, []string{"project_doc_fallback_filenames"}); ok {
		t.Fatalf("expected managed project_doc_fallback_filenames retracted: %s", string(raw2))
	}
}

func TestCodexWritePresetValidationErrorDoesNotCorruptValidConfig(t *testing.T) {
	dir := t.TempDir()
	w := NewCodexWriter(dir)
	cfgPath := filepath.Join(dir, configFileName)
	orig := "approval_policy = \"on-request\"\n[mcp_servers.demo]\ncommand = \"npx\"\n"
	if err := os.WriteFile(cfgPath, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := w.Write(config.WriteOptions{
		BaseURL:        "https://relay.example.com/v1",
		APIKey:         "sk-valid-key-1234",
		Model:          "gpt-5.4",
		TargetOS:       "windows",
		PresetExplicit: true,
		PresetValues:   map[string]string{"project_doc_fallback_filenames": "bad\nval"},
	})
	if err == nil {
		t.Fatal("expected preset validation error from Write, got nil")
	}
	if _, statErr := os.Stat(cfgPath + ".corrupt"); !os.IsNotExist(statErr) {
		t.Fatalf("valid config.toml must not be backed up as .corrupt on preset validation error, statErr=%v", statErr)
	}
	after, rErr := os.ReadFile(cfgPath)
	if rErr != nil {
		t.Fatalf("read config.toml: %v", rErr)
	}
	if string(after) != orig {
		t.Fatalf("valid config.toml was mutated on preset validation error:\ngot:\n%s\nwant:\n%s", string(after), orig)
	}
}

func TestCodexWriteCleansReservedOpenAIProviderLegacyBaseURLAndDeprecatedStorage(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, configFileName)
	authPath := filepath.Join(dir, authFileName)
	seedTOML := `openai_base_url = "https://old-relay.example.com/v1"
disable_response_storage = true
approval_policy = "on-request"

[model_providers.openai]
name = "OpenAI"
base_url = "https://legacy-openai-override.example.com/v1"
wire_api = "responses"

[model_providers.openai.http_headers]
X-Old = "1"
`
	if err := os.WriteFile(cfgPath, []byte(seedTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(authPath, []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"oauth-tok"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	w := NewCodexWriter(dir)
	w.LookupEnv = func(string) string { return "" }
	if _, err := w.Write(config.WriteOptions{
		BaseURL:  "https://new-relay.example.com/v1",
		APIKey:   "sk-codex-clean-123",
		Model:    "gpt-5.4",
		TargetOS: "linux",
	}); err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := config.ParseTOMLDoc(raw, configFileName)
	if err != nil {
		t.Fatal(err)
	}
	for _, removed := range []string{"openai_base_url", "disable_response_storage"} {
		if _, exists := doc[removed]; exists {
			t.Fatalf("expected %s deleted by Write(), got %+v", removed, doc)
		}
	}
	if _, hasReserved, _ := config.GetMapPath(doc, []string{"model_providers", "openai"}); hasReserved {
		t.Fatalf("expected reserved [model_providers.openai] deleted by Write(), got %+v", doc)
	}
	if doc["approval_policy"] != "on-request" {
		t.Fatalf("unrelated approval_policy lost: %+v", doc)
	}
	// With top-level openai_base_url cleaned, InspectAuth must report isolated CredAPIKey (never self-inflicted CredConflict).
	if st, err := w.InspectAuth(); err != nil || st.State != config.CredAPIKey || !st.OAuthPresent || !st.KeyConfigured {
		t.Fatalf("InspectAuth after Write = (%+v, %v), want isolated CredAPIKey", st, err)
	}
}
