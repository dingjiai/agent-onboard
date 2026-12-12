package netprobe

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agents/antigravity"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestCheckOfficialLoginGateBlocksUnreachableAndGeoBlocked(t *testing.T) {
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}

	t.Run("unreachable", func(t *testing.T) {
		r := &Runner{
			ProxyOverride: &direct,
			NetworkProbeFn: func(context.Context, string, netutil.ProxyConfig, bool) netutil.EndpointProbeResult {
				return netutil.EndpointProbeResult{Reachable: false, ErrorDetail: "timeout"}
			},
		}
		err := r.CheckOfficialLoginGate(context.Background(), catalog.AuthScopeCodex)
		var ue *ui.UserError
		if !errors.As(err, &ue) || ue.Code != "official_login_network_blocked" {
			t.Fatalf("expected official_login_network_blocked, got %v", err)
		}
	})

	t.Run("geo_blocked", func(t *testing.T) {
		r := &Runner{
			ProxyOverride: &direct,
			NetworkProbeFn: func(context.Context, string, netutil.ProxyConfig, bool) netutil.EndpointProbeResult {
				return netutil.EndpointProbeResult{Reachable: true, GeoBlocked: true, ExitLoc: "HK"}
			},
		}
		err := r.CheckOfficialLoginGate(context.Background(), catalog.AuthScopeClaudeCLI)
		var ue *ui.UserError
		if !errors.As(err, &ue) || ue.Code != "official_login_geo_blocked" {
			t.Fatalf("expected official_login_geo_blocked, got %v", err)
		}
	})

	t.Run("antigravity_skips_cloudflare_geo_check", func(t *testing.T) {
		var gotURL string
		var gotCheckGeo bool
		r := &Runner{
			ProxyOverride: &direct,
			NetworkProbeFn: func(_ context.Context, targetURL string, _ netutil.ProxyConfig, checkGeo bool) netutil.EndpointProbeResult {
				gotURL, gotCheckGeo = targetURL, checkGeo
				return netutil.EndpointProbeResult{Reachable: true, StatusCode: 204}
			},
		}
		if err := r.CheckOfficialLoginGate(context.Background(), catalog.AuthScopeAntigravityCLI); err != nil {
			t.Fatalf("expected antigravity gate ok, got %v", err)
		}
		if gotCheckGeo || gotURL != DefaultProbeURLs[catalog.AuthScopeAntigravityCLI][0] {
			t.Fatalf("expected checkGeo=false and Google probe URL, got checkGeo=%v url=%q", gotCheckGeo, gotURL)
		}
	})
}

func TestRankAndCapModels(t *testing.T) {
	claudeAdapter := claude.NewCLI()
	agyAdapter := antigravity.NewCLI()

	t.Run("claude_mixed_list_retains_all_chat_models_and_excludes_non_coding", func(t *testing.T) {
		raw := []string{
			"gemini-3.1-flash-lite",
			"gemini-3.1-pro-preview",
			"gpt-6-base",
			"gpt-6.1-preview",
			"gpt-6.2-turbo",
			"gpt-6.3-astra",
			"gpt-6.3-mini",
			"gpt-6.2-nano",
			"gpt-6.1-lite",
			"gpt-6-mini",
			"gemini-nano-banana-3",
			"text-embedding-3-large",
		}
		models, total := rankAndCapModels(claudeAdapter, raw, maxDiagnosticModels)
		if len(models) != 10 || total != 10 {
			t.Fatalf("rankAndCapModels(claude) = (len=%d, total=%d, models=%v), want (10, 10)", len(models), total, models)
		}
		if models[0] != "gemini-3.1-pro-preview" {
			t.Fatalf("models[0] = %q, want gemini-3.1-pro-preview", models[0])
		}
	})

	t.Run("pure_non_coding_returns_nil_and_zero", func(t *testing.T) {
		raw := []string{
			"text-embedding-3-large",
			"gemini-nano-banana-3",
			"models/veo-2.0",
			"imagen-3.0-generate-002",
		}
		models, total := rankAndCapModels(claudeAdapter, raw, maxDiagnosticModels)
		if models != nil || total != 0 {
			t.Fatalf("rankAndCapModels(non-coding) = (%v, %d), want (nil, 0)", models, total)
		}
	})

	t.Run("antigravity_preserves_non_gemini_chat_alias", func(t *testing.T) {
		models, total := rankAndCapModels(agyAdapter, []string{"gemma-3-27b-it"}, maxDiagnosticModels)
		if len(models) != 1 || total != 1 || models[0] != "gemma-3-27b-it" {
			t.Fatalf("rankAndCapModels(antigravity gemma) = (%v, %d), want ([gemma-3-27b-it], 1)", models, total)
		}
	})

	t.Run("caps_at_limit_while_reporting_valid_chat_total", func(t *testing.T) {
		raw := make([]string, 0, 66)
		raw = append(raw, "text-embedding-3-large", "gemini-nano-banana-3")
		for i := 1; i <= 64; i++ {
			raw = append(raw, fmt.Sprintf("custom-chat-%02d", i))
		}
		models, total := rankAndCapModels(claudeAdapter, raw, maxDiagnosticModels)
		if len(models) != 60 || total != 64 {
			t.Fatalf("rankAndCapModels(over-cap) = (len=%d, total=%d), want (60, 64)", len(models), total)
		}
	})
}
