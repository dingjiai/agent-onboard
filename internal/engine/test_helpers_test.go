package engine

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/verify"
	"net/http"
	"path/filepath"
	"testing"
)

type memPathStore struct{ val string }

func (m *memPathStore) Get() (string, error) { return m.val, nil }

func (m *memPathStore) Set(v string) error { m.val = v; return nil }

type updateTestPathStore = memPathStore

func makeFakeNodeZip(t *testing.T) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range map[string]string{
		"node-v22.14.0-win-x64/node.exe":     "fake-node",
		"node-v22.14.0-win-x64/npm.cmd":      "fake-npm",
		"node-v22.14.0-win-x64/npm.ps1":      "fake-ps1",
		"node-v22.14.0-win-x64/npx.ps1":      "fake-ps1",
		"node-v22.14.0-win-x64/corepack.ps1": "fake-ps1",
	} {
		f, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:])
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type stubWarningWriter struct {
	codexHome string
	warnings  []string
}

func (s *stubWarningWriter) ClientID() string { return "codex" }

func (s *stubWarningWriter) TargetPaths() []string {
	return []string{filepath.Join(s.codexHome, "config.toml"), filepath.Join(s.codexHome, "auth.json")}
}

func (s *stubWarningWriter) Write(opts config.WriteOptions) (*config.WriteResult, error) {
	return &config.WriteResult{
		WrittenPaths: s.TargetPaths(),
		BackupDir:    filepath.Join(s.codexHome, "backup-agent-onboard"),
		Warnings:     append([]string(nil), s.warnings...),
	}, nil
}

func (s *stubWarningWriter) BackupDir() string {
	return filepath.Join(s.codexHome, "backup-agent-onboard")
}

func (s *stubWarningWriter) PreviewDefaults(string) ([]config.DefaultPreview, error) {
	return nil, nil
}

func (s *stubWarningWriter) Restore(config.RestoreOptions) error { return nil }

func (s *stubWarningWriter) ReadCurrent() (*config.CurrentConfig, error) {
	return nil, errors.New("unused")
}

func (s *stubWarningWriter) InspectAuth() (config.AuthStatus, error) {
	return config.AuthStatus{}, nil
}

func (s *stubWarningWriter) PrepareOfficialLogin() (*config.WriteResult, error) {
	return &config.WriteResult{}, nil
}

func (s *stubWarningWriter) OfficialLoginPaths() []string { return s.TargetPaths() }

func (s *stubWarningWriter) PresetItems(string, string, map[string]bool) []config.PresetItem {
	return nil
}

func (s *stubWarningWriter) ApplyPresets(config.PresetSyncOptions) (*config.WriteResult, error) {
	return &config.WriteResult{}, nil
}

func (s *stubWarningWriter) ReadLiveProfile() (*config.CurrentConfig, error) { return nil, nil }

func inspectBundleZip(t *testing.T, zipPath string) map[string][]byte {
	t.Helper()
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatalf("open bundle zip %s: %v", zipPath, err)
	}
	defer zr.Close()
	out := make(map[string][]byte, len(zr.File))
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(rc); err != nil {
			_ = rc.Close()
			t.Fatalf("read zip entry %s: %v", f.Name, err)
		}
		_ = rc.Close()
		out[f.Name] = buf.Bytes()
	}
	return out
}

type stubNonNodeAdapter struct {
	installCalled bool
	seenHome      string
}

func (s *stubNonNodeAdapter) Meta() agent.Meta {
	return agent.Meta{
		ID:          "opencode",
		DisplayName: "OpenCode",
		ShortDesc:   "原生二进制助手",
		BinaryName:  "opencode",
		AuthScope:   "opencode",
	}
}

func (s *stubNonNodeAdapter) ConfigHome(deps agent.RuntimeDeps) (string, error) {
	return deps.ConfigHomeOverride, nil
}

func (s *stubNonNodeAdapter) Detect(_ context.Context, deps agent.RuntimeDeps, _ *detect.Report) (*agent.DetectResult, error) {
	s.seenHome = deps.ConfigHomeOverride
	return &agent.DetectResult{
		TargetID:     "opencode",
		Installed:    false,
		NeedsInstall: true,
		CheckItems: []detect.CheckItem{
			{Name: "OpenCode", Status: detect.StatusWarn, Detail: "未安装 OpenCode"},
		},
	}, nil
}

func (s *stubNonNodeAdapter) Install(_ context.Context, deps agent.RuntimeDeps, _ *agent.DetectResult, st *state.State) error {
	s.installCalled = true
	s.seenHome = deps.ConfigHomeOverride
	ag := st.EnsureTarget("opencode")
	ag.ManagedInstall = true
	return nil
}

func (s *stubNonNodeAdapter) Config(agent.RuntimeDeps) (config.Writer, error) {
	return nil, errors.New("unused")
}

func (s *stubNonNodeAdapter) SelectModel([]string) (string, bool) { return "m1", false }

func (s *stubNonNodeAdapter) Verify(context.Context, agent.RuntimeDeps, *config.CurrentConfig) (*verify.ProbeResult, error) {
	return nil, errors.New("unused")
}

func (s *stubNonNodeAdapter) WrapUpHints(*agent.DetectResult, *config.WriteResult) agent.WrapUpInfo {
	return agent.WrapUpInfo{LaunchCommand: "opencode"}
}

type failTransport struct{ err error }

func (f failTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }
