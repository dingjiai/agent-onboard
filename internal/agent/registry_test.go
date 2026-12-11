package agent

import (
	"context"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/verify"
)

type stubAdapter struct {
	meta Meta
}

func (s *stubAdapter) Meta() Meta                             { return s.meta }
func (s *stubAdapter) ConfigHome(RuntimeDeps) (string, error) { return "", nil }
func (s *stubAdapter) Detect(context.Context, RuntimeDeps, *detect.Report) (*DetectResult, error) {
	return &DetectResult{TargetID: s.meta.ID}, nil
}
func (s *stubAdapter) Install(context.Context, RuntimeDeps, *DetectResult, *state.State) error {
	return nil
}
func (s *stubAdapter) Config(RuntimeDeps) (config.Writer, error) { return nil, nil }
func (s *stubAdapter) SelectModel([]string) (string, bool)       { return "", true }
func (s *stubAdapter) Verify(context.Context, RuntimeDeps, *config.CurrentConfig) (*verify.ProbeResult, error) {
	return nil, nil
}
func (s *stubAdapter) WrapUpHints(*DetectResult, *config.WriteResult) WrapUpInfo {
	return WrapUpInfo{}
}

func TestRegistryOrderLookupDefaultAndDedup(t *testing.T) {
	codex := &stubAdapter{meta: Meta{ID: "codex", DisplayName: "Codex CLI", Protocol: provider.ProtocolOpenAIResponses}}
	claude := &stubAdapter{meta: Meta{ID: "claude", DisplayName: "Claude Code", Protocol: provider.ProtocolAnthropicMessages}}
	codexV2 := &stubAdapter{meta: Meta{ID: "CODEX", DisplayName: "Codex CLI v2", Protocol: provider.ProtocolOpenAIResponses}}
	empty := &stubAdapter{meta: Meta{ID: "   "}}

	reg := NewRegistry(nil, empty, codex, claude, codexV2)
	if reg.Len() != 2 {
		t.Fatalf("Len() = %d, want 2", reg.Len())
	}
	if got := reg.Default(); got != codexV2 {
		t.Fatalf("Default() = %v, want codexV2 in original slot", got)
	}
	if a, ok := reg.Get(" Claude "); !ok || a != claude {
		t.Fatalf("Get(Claude) = (%v, %v), want claude", a, ok)
	}
	if _, ok := reg.Get("unknown"); ok {
		t.Fatalf("expected unknown adapter lookup to fail")
	}

	list := reg.List()
	if len(list) != 2 || list[0] != codexV2 || list[1] != claude {
		t.Fatalf("List() order mismatch: %+v", list)
	}
	ids := reg.IDs()
	if len(ids) != 2 || ids[0] != "codex" || ids[1] != "claude" {
		t.Fatalf("IDs() = %v, want [codex claude]", ids)
	}

	var nilReg *Registry
	if nilReg.Default() != nil || nilReg.Len() != 0 || nilReg.List() != nil || nilReg.IDs() != nil {
		t.Fatalf("expected nil registry to be safe")
	}
	if a, ok := nilReg.Get("codex"); ok || a != nil {
		t.Fatalf("expected nilReg.Get to return (nil, false), got (%v, %v)", a, ok)
	}

	// Verify returned slices are defensive copies so caller mutation cannot corrupt registry state.
	list[0] = nil
	ids[0] = "mutated"
	if reg.Default() != codexV2 || reg.IDs()[0] != "codex" {
		t.Fatalf("List()/IDs() must return defensive slice copies")
	}
}
