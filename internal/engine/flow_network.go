package engine

import (
	"context"
	"net/url"
	"path/filepath"
	"strings"
	"sync"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
)

var (
	networkSniffFn   = netutil.SniffLocalProxies
	networkProbeFn   = netutil.ProbeEndpoint
	defaultProbeURLs = map[string][2]string{
		"codex":  {"https://chatgpt.com/cdn-cgi/trace", "https://api.openai.com/cdn-cgi/trace"},
		"claude": {"https://claude.ai/cdn-cgi/trace", "https://api.anthropic.com/cdn-cgi/trace"},
	}
)

type NetworkCandidate struct {
	netutil.LocalProxyCandidate
	Compatible         bool   `json:"compatible"`
	IncompatibleReason string `json:"incompatible_reason,omitempty"`
}

type AgentNetworkDiagnosis struct {
	AgentID         string                      `json:"agent_id"`
	CurrentStatus   config.NetworkStatus        `json:"current_status"`
	SystemProxy     netutil.ProxyConfig         `json:"system_proxy"`
	LocalCandidates []NetworkCandidate          `json:"local_candidates,omitempty"`
	TraceProbe      netutil.EndpointProbeResult `json:"trace_probe"`
	APIProbe        netutil.EndpointProbeResult `json:"api_probe"`
}

func (e *Engine) resolveNetworkAdapter(agentID string) (agent.Adapter, error) {
	if a, _, ok := e.lookupCompanion(strings.ToLower(strings.TrimSpace(agentID))); ok && a != nil {
		return a, nil
	}
	return e.lookupAgent(agentID)
}

func (e *Engine) readAgentNetwork(adapter agent.Adapter, targetOS string) (config.Writer, config.NetworkStatus, error) {
	w, err := adapter.Config(e.agentRuntimeDeps(adapter, nil, nil, targetOS, nil))
	st := config.NetworkStatus{Mode: config.NetworkModeInherit}
	if nc, ok := w.(config.NetworkConfigurator); err == nil && ok {
		if r, rErr := nc.ReadNetwork(); rErr == nil {
			st = r
		}
	}
	return w, st, err
}

func (e *Engine) registerProxySecrets(rawURL string) {
	if e.UI != nil && strings.ContainsRune(rawURL, '@') {
		e.UI.RegisterSecret(rawURL)
		if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil && u.User != nil {
			if pw, ok := u.User.Password(); ok && pw != "" {
				e.UI.RegisterSecret(pw)
			}
		}
	}
}

func isOfficialAgentEndpoint(agentID, rawBaseURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawBaseURL))
	if err != nil || u.Hostname() == "" {
		return true
	}
	switch strings.ToLower(u.Hostname()) {
	case "api.anthropic.com", "claude.ai":
		return agentID == "claude"
	case "api.openai.com", "chatgpt.com":
		return agentID != "claude"
	default:
		return false
	}
}

func (e *Engine) effectiveAgentProxy(ctx context.Context, cur config.NetworkStatus) netutil.ProxyConfig {
	switch {
	case cur.Mode == config.NetworkModeProxy && cur.RawProxyURL != "":
		if cfg, err := netutil.NewExplicitProxyConfig(cur.RawProxyURL, cur.NoProxy); err == nil {
			return cfg
		}
	case cur.Mode == config.NetworkModeDirect:
		return netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	}
	return e.resolveProxy(ctx)
}

func (e *Engine) DiagnoseAgentNetwork(ctx context.Context, agentID, overrideProxyURL string) (*AgentNetworkDiagnosis, error) {
	if err := e.ensureDefaults(); err != nil {
		return nil, err
	}
	adapter, err := e.resolveNetworkAdapter(agentID)
	if err != nil {
		return nil, err
	}
	id := adapter.Meta().ID
	writer, cur, err := e.readAgentNetwork(adapter, e.resolvedTargetOS(nil))
	if err != nil {
		return nil, err
	}
	sysProxy := e.resolveProxy(ctx)
	probeProxy := e.effectiveAgentProxy(ctx, cur)
	if ov := strings.TrimSpace(overrideProxyURL); ov != "" {
		e.registerProxySecrets(ov)
		if probeProxy, err = netutil.NewExplicitProxyConfig(ov, ""); err != nil {
			return nil, err
		}
	}

	var cands []NetworkCandidate
	for _, c := range networkSniffFn(ctx, "", nil) {
		nc := NetworkCandidate{LocalProxyCandidate: c, Compatible: c.Protocol != "socks5"}
		if !nc.Compatible {
			nc.IncompatibleReason = i18n.T("AI 编程助手不支持 SOCKS5 代理，请改用 HTTP/混合端口", "AI coding assistants do not support SOCKS5 proxies; use an HTTP/Mixed port")
		}
		cands = append(cands, nc)
	}

	urls := defaultProbeURLs[id]
	if urls[0] == "" {
		urls = defaultProbeURLs["codex"]
	}
	traceURL, apiURL, apiCheckGeo := urls[0], urls[1], true
	if insp, ok := writer.(config.AuthInspector); ok {
		if aSt, aErr := insp.InspectAuth(); aErr == nil && !isOfficialAgentEndpoint(id, aSt.BaseURL) {
			apiURL, apiCheckGeo = strings.TrimSpace(aSt.BaseURL), false
		}
	}

	var traceRes, apiRes netutil.EndpointProbeResult
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); traceRes = networkProbeFn(ctx, traceURL, probeProxy, true) }()
	go func() { defer wg.Done(); apiRes = networkProbeFn(ctx, apiURL, probeProxy, apiCheckGeo) }()
	wg.Wait()
	return &AgentNetworkDiagnosis{
		AgentID: id, CurrentStatus: cur, SystemProxy: sysProxy,
		LocalCandidates: cands, TraceProbe: traceRes, APIProbe: apiRes,
	}, nil
}

func (e *Engine) ConfigureAgentNetwork(ctx context.Context, agentID string, opts config.NetworkOptions) (*config.WriteResult, error) {
	var res *config.WriteResult
	return res, e.withInstanceLock(func() error {
		adapter, err := e.resolveNetworkAdapter(agentID)
		if err != nil {
			return err
		}
		e.registerProxySecrets(opts.ProxyURL)
		w, err := adapter.Config(e.agentRuntimeDeps(adapter, nil, nil, e.resolvedTargetOS(nil), nil))
		if err != nil {
			return err
		}
		if nc, ok := w.(config.NetworkConfigurator); ok {
			if res, err = nc.WriteNetwork(opts); err != nil {
				return err
			}
			e.syncManagedAgentLauncherProxy(adapter)
		}
		return nil
	})
}

func (e *Engine) syncManagedAgentLauncherProxy(adapter agent.Adapter) {
	if adapter != nil && adapter.Meta().ID == "codex" && strings.EqualFold(e.resolvedTargetOS(nil), "windows") {
		if managedDir := e.managedInstallDirForAdapter(adapter); managedDir != "" {
			_, netSt, _ := e.readAgentNetwork(adapter, "windows")
			_ = install.SyncNpmCmdProxy(filepath.Join(managedDir, adapter.Meta().BinaryName+".cmd"), string(netSt.Mode), netSt.RawProxyURL, netSt.NoProxy)
		}
	}
}
