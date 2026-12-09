package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestInspectDeviceReadOnlySixCoreItemsAndZeroSecretLeak(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")

	secretKey := "sk-inspect-super-secret-value-987654321"
	cw := codex.NewCodexWriter(codexHome)
	if _, err := cw.Write(config.WriteOptions{
		BaseURL:  "https://api.example.com/v1",
		APIKey:   secretKey,
		Model:    "gpt-5-codex",
		TargetOS: "windows",
	}); err != nil {
		t.Fatalf("seed codex config: %v", err)
	}

	var out, errOut bytes.Buffer
	printer := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	trueVal := true
	printer.ForceRichStyle = &trueVal

	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer mirrorSrv.Close()

	eng := &Engine{
		Version:  "0.2.0-test",
		UI:       printer,
		Registry: agent.NewRegistry(&codex.Adapter{DetectAppFn: func(_ context.Context) (bool, string) { return true, "Microsoft Store (OpenAI.Codex_1.0)" }}, claude.New()),
		AppHome:  appHome,
		AgentHomes: map[string]string{
			"codex":  codexHome,
			"claude": claudeHome,
		},
		HTTPClient: mirrorSrv.Client(),
		DetectOpts: &detect.Options{
			AppHome:        appHome,
			TargetHome:     codexHome,
			MirrorCheckURL: mirrorSrv.URL,
			HTTPClient:     mirrorSrv.Client(),
			OSOverride: &detect.OSInfo{
				GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true,
			},
			ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				switch name {
				case "node":
					return `C:\node\node.exe`, "v22.14.0", true
				case "codex":
					return `C:\npm\codex.cmd`, "0.25.0", true
				default:
					return "", "", false
				}
			},
			FreeDiskFn: func(_ string) (uint64, error) { return 50 << 30, nil },
			EnvAuditFn: func(_, _ string) detect.EnvAudit {
				ok := true
				return detect.EnvAudit{System32InPath: true, AppHomeWritable: &ok, TargetHomeWritable: &ok}
			},
		},
	}

	summary, err := eng.InspectDevice(context.Background())
	if err != nil {
		t.Fatalf("InspectDevice failed: %v", err)
	}

	// Strictly read-only: AppHome and ClaudeHome must NOT be created.
	if _, statErr := os.Stat(appHome); !os.IsNotExist(statErr) {
		t.Fatalf("InspectDevice mutated disk by creating AppHome: %v", statErr)
	}
	if _, statErr := os.Stat(claudeHome); !os.IsNotExist(statErr) {
		t.Fatalf("InspectDevice mutated disk by creating ClaudeHome: %v", statErr)
	}

	// Exactly 6 core items in deterministic order.
	wantKeys := []string{"os", "node", "codex_cli", "codex_app", "claude_cli", "config_key"}
	if len(summary.CoreItems) != len(wantKeys) {
		t.Fatalf("CoreItems len = %d, want %d: %+v", len(summary.CoreItems), len(wantKeys), summary.CoreItems)
	}
	for i, wk := range wantKeys {
		if summary.CoreItems[i].Key != wk {
			t.Fatalf("CoreItems[%d].Key = %q, want %q", i, summary.CoreItems[i].Key, wk)
		}
	}

	// Verify codex config & key presence, zero secret leak in JSON.
	rawJSON, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("marshal summary: %v", err)
	}
	if strings.Contains(string(rawJSON), secretKey) {
		t.Fatalf("DeviceSummary JSON leaked plaintext secret!")
	}
	if summary.CoreItems[5].Status != string(ui.StatusOK) || !strings.Contains(summary.CoreItems[5].Value, "Codex") {
		t.Fatalf("unexpected config_key item: %+v", summary.CoreItems[5])
	}

	// Render both collapsed and expanded views and assert zero secret leak.
	eng.RenderDeviceSummary(summary, false)
	eng.RenderDeviceSummary(summary, true)
	rendered := out.String()
	if strings.Contains(rendered, secretKey) {
		t.Fatalf("RenderDeviceSummary leaked plaintext secret!")
	}
	for _, want := range []string{"设备环境检测（纯只读）", "Windows 11", "v22.14.0", "Codex App", "高级检测详情"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered output missing %q:\n%s", want, rendered)
		}
	}
}
