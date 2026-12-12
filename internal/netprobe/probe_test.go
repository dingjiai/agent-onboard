package netprobe

import (
	"context"
	"errors"
	"testing"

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
