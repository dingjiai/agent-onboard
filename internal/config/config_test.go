package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTOMLAndJSONMapMergeAndValidation(t *testing.T) {
	// Reject UTF-16 BOM on both JSON and TOML.
	utf16 := []byte{0xFF, 0xFE, 'm', 0x00}
	if _, err := ParseTOMLDoc(utf16, "config.toml"); err == nil {
		t.Fatalf("expected UTF-16 TOML rejected")
	}
	if _, err := ParseJSONObject(utf16, "settings.json"); err == nil {
		t.Fatalf("expected UTF-16 JSON rejected")
	}

	// Corrupt syntax fails closed.
	if _, err := ParseTOMLDoc([]byte("model = [broken\n"), "config.toml"); err == nil {
		t.Fatalf("expected broken TOML rejected")
	}
	if _, err := ParseJSONObject([]byte(`["not-an-object"]`), "settings.json"); err == nil {
		t.Fatalf("expected non-object JSON rejected")
	}

	// Preserve unrelated TOML tables while setting managed paths and defaults.
	origTOML := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`
approval_policy = "on-request"

[mcp_servers.github]
command = "npx"
args = ["-y", "@modelcontextprotocol/server-github"]

[projects."D:\\work\\demo"]
trust_level = "trusted"
`)...)
	doc, err := ParseTOMLDoc(origTOML, "config.toml")
	if err != nil {
		t.Fatalf("ParseTOMLDoc: %v", err)
	}
	if err := SetMapPath(doc, []string{"model"}, "gpt-5.4"); err != nil {
		t.Fatal(err)
	}
	rules := []DefaultRule{
		{
			Key:      "windows.sandbox",
			FileKey:  "config.toml",
			Path:     []string{"windows", "sandbox"},
			Value:    "unelevated",
			TargetOS: "windows",
		},
	}
	syncRes, err := SyncPresetsInMap(doc, rules, "config.toml", PresetSyncOptions{TargetOS: "windows"})
	if err != nil || len(syncRes.Applied) != 1 || syncRes.Applied[0] != "windows.sandbox" {
		t.Fatalf("SyncPresetsInMap = (%+v, %v)", syncRes, err)
	}

	out, err := MarshalTOMLDoc(doc)
	if err != nil {
		t.Fatalf("MarshalTOMLDoc: %v", err)
	}
	reparsed, err := ParseTOMLDoc(out, "config.toml")
	if err != nil {
		t.Fatalf("re-parse TOML: %v", err)
	}
	if v, ok, _ := GetMapPath(reparsed, []string{"mcp_servers", "github", "command"}); !ok || v != "npx" {
		t.Fatalf("lost mcp_servers.github: %+v", reparsed)
	}
	if v, ok, _ := GetMapPath(reparsed, []string{"projects", `D:\work\demo`, "trust_level"}); !ok || v != "trusted" {
		t.Fatalf("lost projects table: %+v", reparsed)
	}
	if v, ok, _ := GetMapPath(reparsed, []string{"windows", "sandbox"}); !ok || v != "unelevated" {
		t.Fatalf("missing windows.sandbox: %+v", reparsed)
	}
}

func TestCommitFilesAtomicRollbackOnWriteFailure(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.toml")
	authPath := filepath.Join(home, "auth.json")

	origCfg := []byte("approval_policy = \"never\"\n")
	if err := os.WriteFile(cfgPath, origCfg, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := CommitFiles([]StagedWrite{
		{TargetPath: cfgPath, OrigData: origCfg, OrigExisted: true, NewData: []byte("model = \"v1\"\n")},
		{TargetPath: authPath, OrigExisted: false, NewData: []byte("{\"OPENAI_API_KEY\":\"k1\"}\n")},
	}); err != nil {
		t.Fatalf("first CommitFiles: %v", err)
	}

	// Inject fault on second file -> config.toml rolls back to v1!
	prevWriter := writeAtomicFn
	writeAtomicFn = func(path string, data []byte, mode os.FileMode) error {
		if path == authPath {
			return errors.New("disk full")
		}
		return prevWriter(path, data, mode)
	}
	_, err := CommitFiles([]StagedWrite{
		{TargetPath: cfgPath, OrigData: []byte("model = \"v1\"\n"), OrigExisted: true, NewData: []byte("model = \"v2\"\n")},
		{TargetPath: authPath, OrigData: []byte("{\"OPENAI_API_KEY\":\"k1\"}\n"), OrigExisted: true, NewData: []byte("{\"OPENAI_API_KEY\":\"k2\"}\n")},
	})
	writeAtomicFn = prevWriter
	if err == nil {
		t.Fatalf("expected CommitFiles to fail on injected fault")
	}
	afterRollback, _ := os.ReadFile(cfgPath)
	if string(afterRollback) != "model = \"v1\"\n" {
		t.Fatalf("expected config.toml rolled back to v1, got %q", string(afterRollback))
	}

	// Inject fault on second file AND rollback of first file -> both errors joined via errors.Join.
	triggerErr := errors.New("disk full on second")
	rollbackErr := errors.New("rollback io failed")
	writeAtomicFn = func(path string, data []byte, mode os.FileMode) error {
		if path == authPath {
			return triggerErr
		}
		if path == cfgPath && string(data) == "model = \"v1\"\n" {
			return rollbackErr
		}
		return prevWriter(path, data, mode)
	}
	_, err = CommitFiles([]StagedWrite{
		{TargetPath: cfgPath, OrigData: []byte("model = \"v1\"\n"), OrigExisted: true, NewData: []byte("model = \"v2\"\n")},
		{TargetPath: authPath, OrigData: []byte("{\"OPENAI_API_KEY\":\"k1\"}\n"), OrigExisted: true, NewData: []byte("{\"OPENAI_API_KEY\":\"k2\"}\n")},
	})
	writeAtomicFn = prevWriter
	if !errors.Is(err, triggerErr) || !errors.Is(err, rollbackErr) {
		t.Fatalf("expected both trigger and rollback errors joined, got %v", err)
	}
}

func TestSyncPresetsDottedWorkspacePath(t *testing.T) {
	home := t.TempDir()
	rules := []DefaultRule{
		{Key: "theme", FileKey: "state.json", Path: []string{"theme"}, Value: "dark"},
		{Key: "projects.trust", FileKey: "state.json", Path: []string{"projects", "hasTrustDialogAccepted"}, Value: true, Kind: PresetKindWorkspaceMap, WorkspaceSlash: true},
		{Key: "trustedWorkspaces", FileKey: "state.json", Path: []string{"trustedWorkspaces"}, Kind: PresetKindWorkspaceArr},
	}

	// Pre-existing user theme="light" and user trustedWorkspaces entry must never be overwritten or deleted.
	orig := []byte("{\n  \"theme\": \"light\",\n  \"trustedWorkspaces\": [\"D:\\\\user.keep\"],\n  \"other\": 1\n}\n")
	statePath := filepath.Join(home, "state.json")
	if err := os.WriteFile(statePath, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	doc, err := ParseJSONObject(orig, "state.json")
	if err != nil {
		t.Fatal(err)
	}

	ws := `C:\Users\a.b\my.repo`
	sRes, err := SyncPresetsInMap(doc, rules, "state.json", PresetSyncOptions{
		TargetOS: "windows", Locale: "zh-CN", WorkspaceDir: ws,
	})
	if err != nil {
		t.Fatalf("SyncPresetsInMap enable: %v", err)
	}
	if doc["theme"] != "light" {
		t.Fatalf("pre-existing user theme overwritten: %v", doc["theme"])
	}
	if v, ok, _ := GetMapPath(doc, []string{"projects", "C:/Users/a.b/my.repo", "hasTrustDialogAccepted"}); !ok || v != true {
		t.Fatalf("expected dotted workspace trust written with forward slashes, got (%v, %v)", v, ok)
	}

	newData, err := MarshalJSONObject(doc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CommitFiles([]StagedWrite{{
		TargetPath: statePath, OrigData: orig, OrigExisted: true, NewData: newData,
	}}); err != nil {
		t.Fatalf("CommitFiles: %v", err)
	}

	// Unchecking all presets must retract ONLY managed items and preserve user's theme="light" & D:\user.keep.
	rRes, err := SyncPresetsInMap(doc, rules, "state.json", PresetSyncOptions{
		TargetOS: "windows", Locale: "zh-CN", WorkspaceDir: ws,
		Prefs:   map[string]bool{"theme": false, "projects.trust": false, "trustedWorkspaces": false},
		Managed: sRes.Managed,
	})
	if err != nil {
		t.Fatalf("SyncPresetsInMap disable: %v", err)
	}
	if !rRes.Modified || doc["theme"] != "light" {
		t.Fatalf("expected managed retracted and user theme kept, got mod=%v doc=%+v", rRes.Modified, doc)
	}
	if _, exists := doc["projects"]; exists {
		t.Fatalf("expected empty projects table pruned after retraction, got %+v", doc["projects"])
	}
	if tw, _ := doc["trustedWorkspaces"].([]string); len(tw) != 1 || tw[0] != `D:\user.keep` {
		t.Fatalf("expected user trustedWorkspaces preserved, got %#v", doc["trustedWorkspaces"])
	}
}

func TestSyncPresetsExtraFieldsIndependentManagedTokens(t *testing.T) {
	rules := []DefaultRule{
		{
			Key:         "onboardingComplete",
			FileKey:     "onboarding.json",
			Path:        []string{"onboardingComplete"},
			Value:       true,
			ExtraFields: map[string]any{"consumerOnboardingComplete": true},
		},
	}

	// Case 1: consumerOnboardingComplete pre-exists on disk, onboardingComplete does not.
	doc := map[string]any{"consumerOnboardingComplete": true}
	res1, err := SyncPresetsInMap(doc, rules, "onboarding.json", PresetSyncOptions{TargetOS: "windows"})
	if err != nil || !res1.Modified || doc["onboardingComplete"] != true {
		t.Fatalf("enable failed: res=%+v err=%v doc=%+v", res1, err, doc)
	}
	res2, err := SyncPresetsInMap(doc, rules, "onboarding.json", PresetSyncOptions{
		TargetOS: "windows",
		Prefs:    map[string]bool{"onboardingComplete": false},
		Managed:  res1.Managed,
	})
	if err != nil || !res2.Modified {
		t.Fatalf("disable failed: res=%+v err=%v", res2, err)
	}
	if _, exists := doc["onboardingComplete"]; exists {
		t.Fatalf("expected managed onboardingComplete deleted, got %+v", doc)
	}
	if doc["consumerOnboardingComplete"] != true {
		t.Fatalf("pre-existing consumerOnboardingComplete must NOT be deleted: %+v", doc)
	}

	// Case 2: onboardingComplete pre-exists on disk, consumerOnboardingComplete does not.
	doc2 := map[string]any{"onboardingComplete": true}
	res3, err := SyncPresetsInMap(doc2, rules, "onboarding.json", PresetSyncOptions{TargetOS: "windows"})
	if err != nil || !res3.Modified || doc2["consumerOnboardingComplete"] != true {
		t.Fatalf("enable case 2 failed: res=%+v err=%v doc=%+v", res3, err, doc2)
	}
	res4, err := SyncPresetsInMap(doc2, rules, "onboarding.json", PresetSyncOptions{
		TargetOS: "windows",
		Prefs:    map[string]bool{"onboardingComplete": false},
		Managed:  res3.Managed,
	})
	if err != nil || !res4.Modified {
		t.Fatalf("disable case 2 failed: res=%+v err=%v", res4, err)
	}
	if doc2["onboardingComplete"] != true {
		t.Fatalf("pre-existing onboardingComplete must NOT be deleted: %+v", doc2)
	}
	if _, exists := doc2["consumerOnboardingComplete"]; exists {
		t.Fatalf("expected managed consumerOnboardingComplete deleted, got %+v", doc2)
	}
}

func TestPresetControlsFormatParseReflectAndExplicitSync(t *testing.T) {
	rules := []DefaultRule{
		{
			Key:     "theme",
			Control: PresetControlSelect,
			Options: []PresetOption{{Value: "dark"}, {Value: "light"}},
			FileKey: "settings.json",
			Path:    []string{"theme"},
			Value:   "dark",
		},
		{
			Key:     "fallbacks",
			Control: PresetControlText,
			FileKey: "settings.json",
			Path:    []string{"fallbacks"},
			Value:   []string{"CLAUDE.md", "GEMINI.md"},
		},
		{
			Key:     "survey",
			Control: PresetControlSwitch,
			FileKey: "settings.json",
			Path:    []string{"feedbackSurveyRate"},
			Value:   0,
		},
	}

	// 1. ParsePresetValue handles comma lists (ASCII + Chinese comma), empty retract, and control chars.
	parsed, empty, err := ParsePresetValue(rules[1], " CLAUDE.md，CURSOR.md , CLAUDE.md ")
	if err != nil || empty {
		t.Fatalf("ParsePresetValue list failed: val=%#v empty=%v err=%v", parsed, empty, err)
	}
	if FormatPresetValue(parsed) != "CLAUDE.md, CURSOR.md" {
		t.Fatalf("FormatPresetValue = %q, want %q", FormatPresetValue(parsed), "CLAUDE.md, CURSOR.md")
	}
	if _, empty, err := ParsePresetValue(rules[1], "   "); err != nil || !empty {
		t.Fatalf("expected empty=true for blank input, got empty=%v err=%v", empty, err)
	}
	if _, _, err := ParsePresetValue(rules[0], "bad\nval"); err == nil {
		t.Fatal("expected control character rejection")
	}

	// 2. BuildPresetItemsWithDocs reflects real on-disk values (including JSON float64(0) == int(0)).
	docs := map[string]map[string]any{
		"settings.json": {
			"theme":              "light",
			"fallbacks":          []any{"AGENTS.md", "CLAUDE.md"},
			"feedbackSurveyRate": float64(0),
		},
	}
	items := BuildPresetItemsWithDocs(rules, "windows", "zh-CN", nil, docs)
	if len(items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(items))
	}
	if items[0].Control != PresetControlSelect || items[0].Value != "light" || items[0].DefaultValue != "dark" {
		t.Fatalf("unexpected select item: %+v", items[0])
	}
	if items[1].Control != PresetControlText || items[1].Value != "AGENTS.md, CLAUDE.md" || items[1].DefaultValue != "CLAUDE.md, GEMINI.md" {
		t.Fatalf("unexpected text item: %+v", items[1])
	}
	if items[2].Control != PresetControlSwitch || !items[2].Enabled {
		t.Fatalf("expected numeric float64(0) to match int(0) switch rule: %+v", items[2])
	}

	// 3. Explicit=false keeps pre-existing user custom values intact (Set-if-Absent).
	doc := map[string]any{"theme": "light", "feedbackSurveyRate": float64(0)}
	resNoOp, err := SyncPresetsInMap(doc, rules, "settings.json", PresetSyncOptions{
		TargetOS: "windows",
		Prefs:    map[string]bool{"theme": true, "fallbacks": true, "survey": true},
		Explicit: false,
	})
	if err != nil {
		t.Fatalf("SyncPresetsInMap non-explicit: %v", err)
	}
	if doc["theme"] != "light" {
		t.Fatalf("non-explicit sync overwrote existing theme: %+v", doc)
	}

	// 4. Explicit=true writes user-edited values, retracts cleared inputs, and toggles switches WYSIWYG.
	resEdit, err := SyncPresetsInMap(doc, rules, "settings.json", PresetSyncOptions{
		TargetOS: "windows",
		Prefs:    map[string]bool{"theme": true, "fallbacks": false, "survey": false},
		Values:   map[string]string{"theme": "dark", "fallbacks": ""},
		Explicit: true,
		Managed:  resNoOp.Managed,
	})
	if err != nil || !resEdit.Modified {
		t.Fatalf("SyncPresetsInMap explicit edit failed: res=%+v err=%v", resEdit, err)
	}
	if doc["theme"] != "dark" {
		t.Fatalf("expected explicit theme update to dark, got %#v", doc["theme"])
	}
	if _, exists := doc["fallbacks"]; exists {
		t.Fatalf("expected cleared text preset deleted, got %#v", doc["fallbacks"])
	}
	if _, exists := doc["feedbackSurveyRate"]; exists {
		t.Fatalf("expected explicitly disabled switch key deleted, got %#v", doc["feedbackSurveyRate"])
	}

	// 5. DefaultOff & DefaultLocalePrefix + json.Number matching.
	optRules := []DefaultRule{
		{
			Key:                 "language",
			Control:             PresetControlText,
			FileKey:             "settings.json",
			Path:                []string{"language"},
			Value:               "简体中文",
			DefaultLocalePrefix: "zh",
		},
		{
			Key:        "showThinking",
			Control:    PresetControlSwitch,
			DefaultOff: true,
			FileKey:    "settings.json",
			Path:       []string{"showThinking"},
			Value:      true,
		},
		{
			Key:     "survey",
			Control: PresetControlSwitch,
			FileKey: "settings.json",
			Path:    []string{"feedbackSurveyRate"},
			Value:   0,
		},
	}
	parsedJSON, err := ParseJSONObject([]byte(`{"feedbackSurveyRate": 0}`), "settings.json")
	if err != nil {
		t.Fatalf("ParseJSONObject: %v", err)
	}
	zhItems := BuildPresetItemsWithDocs(optRules, "windows", "zh-CN", nil, map[string]map[string]any{"settings.json": parsedJSON})
	if zhItems[0].DefaultValue != "简体中文" || zhItems[0].Value != "简体中文" || !zhItems[0].DefaultOn {
		t.Fatalf("expected zh-CN language default '简体中文', got %+v", zhItems[0])
	}
	if zhItems[1].DefaultOn || zhItems[1].Enabled {
		t.Fatalf("expected DefaultOff rule disabled by default, got %+v", zhItems[1])
	}
	if !zhItems[2].Enabled {
		t.Fatalf("expected json.Number(0) on disk to match int(0) switch rule, got %+v", zhItems[2])
	}
	enItems := BuildPresetItemsWithDocs(optRules, "windows", "en", nil, nil)
	if enItems[0].DefaultOn || enItems[0].DefaultValue != "" || enItems[0].Value != "" {
		t.Fatalf("expected en locale language default empty, got %+v", enItems[0])
	}
}

func TestRetractManagedScalarPreservesUserModifiedValue(t *testing.T) {
	rules := []DefaultRule{
		{
			Key:     "showThinkingSummaries",
			Control: PresetControlSwitch,
			FileKey: "settings.json",
			Path:    []string{"showThinkingSummaries"},
			Value:   true,
		},
	}

	// 1. Agent-onboard applies switch preset initially (tracked in Managed).
	doc := map[string]any{}
	res1, err := SyncPresetsInMap(doc, rules, "settings.json", PresetSyncOptions{TargetOS: "windows"})
	if err != nil || !res1.Modified || doc["showThinkingSummaries"] != true {
		t.Fatalf("initial apply failed: res=%+v err=%v doc=%+v", res1, err, doc)
	}

	// 2. User manually edits the key to a non-preset value (false).
	doc["showThinkingSummaries"] = false

	// 3. Disabling the preset (explicit or implicit) must drop the managed token
	// without deleting the user's manual value.
	res2, err := SyncPresetsInMap(doc, rules, "settings.json", PresetSyncOptions{
		TargetOS: "windows",
		Prefs:    map[string]bool{"showThinkingSummaries": false},
		Explicit: true,
		Managed:  res1.Managed,
	})
	if err != nil {
		t.Fatalf("retract failed: %v", err)
	}
	if res2.Modified {
		t.Fatalf("expected Modified=false when user altered managed value, got res=%+v", res2)
	}
	if v, exists := doc["showThinkingSummaries"]; !exists || v != false {
		t.Fatalf("expected user-modified showThinkingSummaries=false preserved, got exists=%v val=%#v", exists, v)
	}
	if len(res2.Managed) != 0 {
		t.Fatalf("expected managed token removed even when user value preserved, got %v", res2.Managed)
	}
}

func TestSameOrigin(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"https://api.example.com", "https://api.example.com/v1", true},
		{"https://API.EXAMPLE.COM:443/v1", "https://api.example.com/v2", true},
		{"http://localhost:80/a", "http://localhost/b", true},
		{"http://[::1]:8080/v1", "http://[::1]:8080/v2", true},
		{"http://api.example.com/v1", "https://api.example.com/v1", false},
		{"https://api.example.com:8443/v1", "https://api.example.com/v1", false},
		{"https://a.example.com/v1", "https://b.example.com/v1", false},
		{"https://user:pass@api.example.com/v1", "https://api.example.com/v1", false},
		{"", "https://api.example.com", false},
		{"", "", false},
		{"api.example.com/v1", "https://api.example.com/v1", false},
	}
	for _, tc := range cases {
		if got := SameOrigin(tc.a, tc.b); got != tc.want {
			t.Errorf("SameOrigin(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestBackupCorruptFilePreservesEarlierBackupsWithTimestamp(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config.json")

	warn1, err := BackupCorruptFile(target, []byte("{bad-1"), "Antigravity config.json")
	if err != nil {
		t.Fatalf("first BackupCorruptFile: %v", err)
	}
	firstPath := target + ".corrupt"
	if !strings.Contains(warn1, firstPath) {
		t.Fatalf("first warning missing %q: %q", firstPath, warn1)
	}

	warn2, err := BackupCorruptFile(target, []byte("{bad-2"), "Antigravity config.json")
	if err != nil {
		t.Fatalf("second BackupCorruptFile: %v", err)
	}
	warn3, err := BackupCorruptFile(target, []byte("{bad-3"), "Antigravity config.json")
	if err != nil {
		t.Fatalf("third BackupCorruptFile: %v", err)
	}

	// Earlier .corrupt must remain untouched.
	got1, err := os.ReadFile(firstPath)
	if err != nil || string(got1) != "{bad-1" {
		t.Fatalf("first .corrupt overwritten: got=(%q, %v)", string(got1), err)
	}
	matches, err := filepath.Glob(target + ".corrupt*")
	if err != nil || len(matches) != 3 {
		t.Fatalf("expected 3 distinct corrupt backup files, got %v (err=%v)", matches, err)
	}
	if warn2 == warn3 {
		t.Fatalf("expected distinct backup paths in warnings, got identical: %q", warn2)
	}
	seen := map[string]bool{}
	for _, p := range matches {
		raw, rErr := os.ReadFile(p)
		if rErr != nil {
			t.Fatalf("read %s: %v", p, rErr)
		}
		seen[string(raw)] = true
		if p != firstPath && !strings.Contains(warn2, p) && !strings.Contains(warn3, p) {
			t.Fatalf("timestamped backup %q not reported in warnings (%q / %q)", p, warn2, warn3)
		}
	}
	for _, want := range []string{"{bad-1", "{bad-2", "{bad-3"} {
		if !seen[want] {
			t.Fatalf("missing backup content %q across %v", want, matches)
		}
	}
}

func TestDefaultAnthropicAuthMode(t *testing.T) {
	cases := map[string]AuthMode{
		"":                             AuthModeXAPIKey,
		"https://api.anthropic.com":    AuthModeXAPIKey,
		"API.ANTHROPIC.COM/v1":         AuthModeXAPIKey,
		"https://relay.example.com/v1": AuthModeBearer,
		"relay.example.com:8443/v1":    AuthModeBearer,
		"http://127.0.0.1:8080/v1":     AuthModeBearer,
	}
	for in, want := range cases {
		if got := DefaultAnthropicAuthMode(in); got != want {
			t.Fatalf("DefaultAnthropicAuthMode(%q) = %q, want %q", in, got, want)
		}
	}
}
