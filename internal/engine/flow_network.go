package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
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

func (e *Engine) resolveEffectiveAgentProxy(ctx context.Context, adapter agent.Adapter, targetOS string) netutil.ProxyConfig {
	if adapter == nil {
		return e.resolveProxy(ctx)
	}
	_, netSt, _ := e.readAgentNetwork(adapter, targetOS)
	return e.effectiveAgentProxy(ctx, netSt)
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
	return e.DiagnoseAgentNetworkWithOptions(ctx, agentID, "", overrideProxyURL)
}

func (e *Engine) DiagnoseAgentNetworkWithOptions(ctx context.Context, agentID, modeOverride, overrideProxyURL string) (*AgentNetworkDiagnosis, error) {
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
	if id == "codex" && (cur.Mode == config.NetworkModeProxy || cur.Mode == config.NetworkModeDirect) {
		_ = e.syncManagedAgentLauncherProxy(adapter)
	}
	sysProxy := e.resolveProxy(ctx)
	probeProxy := e.effectiveAgentProxy(ctx, cur)
	if trimmedMode := strings.TrimSpace(modeOverride); trimmedMode != "" {
		normMode, mErr := config.NormalizeNetworkMode(config.NetworkMode(trimmedMode))
		if mErr != nil {
			return nil, mErr
		}
		switch normMode {
		case config.NetworkModeDirect:
			probeProxy = netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
		case config.NetworkModeInherit:
			probeProxy = sysProxy
		case config.NetworkModeProxy:
			ov := strings.TrimSpace(overrideProxyURL)
			if ov == "" {
				return nil, &ui.UserError{
					Title: i18n.T("请输入独立代理地址", "Proxy URL is required"),
					Cause: i18n.T("独立代理模式下必须填写 HTTP 代理地址才能测速。", "An HTTP proxy URL is required to run network probe in proxy mode."),
					Fix:   []string{i18n.T("请输入有效的 HTTP 代理地址（例如 http://127.0.0.1:7897）后重试。", "Enter a valid HTTP proxy URL (e.g. http://127.0.0.1:7897) and try again.")},
				}
			}
			e.registerProxySecrets(ov)
			if probeProxy, err = netutil.NewExplicitProxyConfig(ov, ""); err != nil {
				return nil, err
			}
		}
	} else if ov := strings.TrimSpace(overrideProxyURL); ov != "" {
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
		deps := e.agentRuntimeDeps(adapter, nil, nil, e.resolvedTargetOS(nil), nil)
		w, err := adapter.Config(deps)
		if err != nil {
			return err
		}
		if nc, ok := w.(config.NetworkConfigurator); ok {
			if res, err = nc.WriteNetwork(opts); err != nil {
				return err
			}
			if res != nil && strings.TrimSpace(res.BackupDir) != "" {
				e.recordAgentBackupDir(adapter, deps, res.BackupDir)
			} else if bDir := strings.TrimSpace(w.BackupDir()); bDir != "" {
				if _, sErr := os.Stat(filepath.Join(bDir, config.ManifestFile)); errors.Is(sErr, os.ErrNotExist) {
					e.clearAgentBackupDirInState(adapter.Meta().ID)
				}
			}
			syncWarnings := e.syncManagedAgentLauncherProxy(adapter)
			if res == nil {
				res = &config.WriteResult{}
			}
			res.Warnings = append(res.Warnings, syncWarnings...)
			normMode, _ := config.NormalizeNetworkMode(opts.Mode)
			if normMode != config.NetworkModeInherit {
				_, _, isCompanion := e.lookupCompanion(strings.ToLower(strings.TrimSpace(agentID)))
				if isCompanion {
					res.Warnings = append(res.Warnings, i18n.T(
						"Microsoft Store 商店版 Codex App 桌面端由系统进程激活，网络策略跟随 Windows 系统代理；直装桌面端或命令行通过 agent-onboard 启动时会自动注入此处配置。",
						"Microsoft Store Codex App is activated by the OS and follows Windows system proxy; direct desktop installs and CLI launched via agent-onboard inherit this per-assistant setting.",
					))
				} else if adapter.Meta().ID == "codex" && (e.managedInstallDirForAdapter(adapter) == "" || !strings.EqualFold(e.resolvedTargetOS(nil), "windows")) {
					res.Warnings = append(res.Warnings, i18n.T(
						"当前 Codex CLI 未检测到 Windows 托管启动垫片；通过 agent-onboard workspace 启动时此网络策略立即生效，外部终端直接运行 codex 时将跟随系统代理。",
						"No Windows managed launcher shim was detected for Codex CLI; this network policy applies when launched via `agent-onboard workspace`, while running `codex` directly in an external terminal follows the system proxy.",
					))
				}
			}
		}
		return nil
	})
}

func (e *Engine) clearAgentBackupDirInState(agentID string) {
	if st, stErr := e.loadOrRecoverState(); stErr == nil && st != nil {
		if ag := st.Agents[agentID]; ag != nil && ag.BackupDir != "" {
			ag.BackupDir = ""
			if !ag.ManagedInstall && strings.TrimSpace(ag.InstallDir) == "" && len(ag.PathEntries) == 0 {
				delete(st.Agents, agentID)
			}
			_ = state.Save(e.AppHome, st)
		}
	}
}

func (e *Engine) syncManagedAgentLauncherProxy(adapter agent.Adapter) []string {
	if adapter == nil || adapter.Meta().ID != "codex" {
		return nil
	}
	managedDir := e.managedInstallDirForAdapter(adapter)
	if managedDir == "" {
		return nil
	}
	targetOS := e.resolvedTargetOS(nil)
	_, netSt, _ := e.readAgentNetwork(adapter, targetOS)
	binName := adapter.Meta().BinaryName
	var warnings []string
	if strings.EqualFold(targetOS, "windows") {
		if err := install.SyncNpmCmdProxy(filepath.Join(managedDir, binName+".cmd"), string(netSt.Mode), netSt.RawProxyURL, netSt.NoProxy); err != nil {
			warnings = append(warnings, i18n.Tf("同步托管启动垫片（%s.cmd）代理环境失败：%v", "Failed to sync proxy env in managed launcher shim (%s.cmd): %v", binName, err))
		}
		if err := install.SyncNpmShProxy(filepath.Join(managedDir, binName), string(netSt.Mode), netSt.RawProxyURL, netSt.NoProxy); err != nil {
			warnings = append(warnings, i18n.Tf("同步 Git Bash 启动垫片（%s）代理环境失败：%v", "Failed to sync proxy env in Git Bash launcher shim (%s): %v", binName, err))
		}
	} else {
		if err := install.SyncNpmShProxy(filepath.Join(managedDir, "bin", binName), string(netSt.Mode), netSt.RawProxyURL, netSt.NoProxy); err != nil {
			warnings = append(warnings, i18n.Tf("同步托管启动垫片（%s）代理环境失败：%v", "Failed to sync proxy env in managed launcher shim (%s): %v", binName, err))
		}
	}
	return warnings
}

type NetworkCLIOptions struct {
	Agent, ProxyURL, NoProxy             string
	Direct, OfflineTuning, Inherit, JSON bool
}

func (e *Engine) resolveCLIAgentOrPrompt(flagVal string, silentJSON bool) (string, bool, error) {
	if explicit := resolveExplicitAgent(flagVal); explicit != "" {
		if _, _, ok := e.lookupCompanion(explicit); ok {
			return explicit, true, nil
		}
		a, err := e.lookupAgent(explicit)
		if err != nil {
			return "", false, err
		}
		return a.Meta().ID, true, nil
	}
	if all := e.registry().List(); !silentJSON && e.UI.IsTTY() && len(all) >= 2 {
		parts := make([]string, len(all)+1)
		for i, a := range all {
			parts[i] = fmt.Sprintf("[%d] %s", i+1, a.Meta().DisplayName)
		}
		parts[len(all)] = i18n.T("[0] 返回", "[0] Back")
		e.UI.Println(i18n.T("\n请选择目标助手：", "\nSelect target assistant: ") + strings.Join(parts, "   "))
		if idx, _, eof := e.promptNumberChoice(i18n.Tf("请输入数字编号（0-%d）：", "Enter option number (0-%d): ", len(all)), len(all)); !eof && idx > 0 {
			return all[idx-1].Meta().ID, true, nil
		}
		return "", false, nil
	}
	a, err := e.resolveTargetAgent("", !silentJSON)
	if err != nil {
		return "", false, err
	}
	return a.Meta().ID, true, nil
}

func (e *Engine) RunNetworkCLI(ctx context.Context, opts NetworkCLIOptions) error {
	if err := e.ensureDefaults(); err != nil {
		return err
	}
	targetID, ok, err := e.resolveCLIAgentOrPrompt(opts.Agent, opts.JSON)
	if err != nil || !ok {
		return err
	}
	var writeOpts *config.NetworkOptions
	switch {
	case strings.TrimSpace(opts.ProxyURL) != "":
		writeOpts = &config.NetworkOptions{Mode: config.NetworkModeProxy, ProxyURL: opts.ProxyURL, NoProxy: opts.NoProxy}
	case opts.Direct:
		writeOpts = &config.NetworkOptions{Mode: config.NetworkModeDirect, OfflineTuning: opts.OfflineTuning}
	case opts.Inherit:
		writeOpts = &config.NetworkOptions{Mode: config.NetworkModeInherit}
	}
	if writeOpts == nil {
		diag, err := e.DiagnoseAgentNetwork(ctx, targetID, "")
		if err != nil {
			return err
		}
		if opts.JSON {
			enc := json.NewEncoder(e.UI.Out)
			enc.SetIndent("", "  ")
			return enc.Encode(diag)
		}
		e.renderNetworkDiagnosis(diag)
		if !e.UI.IsTTY() {
			return nil
		}
		e.UI.Println(i18n.T("\n快捷操作：[1] 绑定 HTTP 代理   [2] 设为直连   [3] 恢复跟随系统   [0/回车] 退出", "\nQuick actions: [1] Bind HTTP proxy   [2] Direct   [3] Inherit   [0/Enter] Exit"))
		idx, _, eof := e.promptNumberChoice(i18n.T("请输入数字编号（0-3）：", "Enter option number (0-3): "), 3)
		if eof || idx == 0 {
			return nil
		}
		if idx == 2 {
			writeOpts = &config.NetworkOptions{Mode: config.NetworkModeDirect}
		} else if idx == 3 {
			writeOpts = &config.NetworkOptions{Mode: config.NetworkModeInherit}
		} else {
			firstHTTP := ""
			for _, c := range diag.LocalCandidates {
				if c.Compatible {
					firstHTTP = c.URL
					break
				}
			}
			raw, pErr := e.UI.PromptLine(i18n.Tf("请输入 HTTP 代理地址（默认 %s）：", "Enter HTTP proxy URL (default %s): ", firstHTTP))
			if raw = strings.TrimSpace(raw); raw == "" {
				raw = firstHTTP
			}
			if pErr != nil || raw == "" {
				return nil
			}
			writeOpts = &config.NetworkOptions{Mode: config.NetworkModeProxy, ProxyURL: raw}
		}
	}
	res, err := e.ConfigureAgentNetwork(ctx, targetID, *writeOpts)
	if err == nil {
		e.UI.OK(i18n.Tf("已更新 %s 网络策略为 %s。", "Updated %s network mode to %s.", targetID, writeOpts.Mode))
		if res != nil {
			for _, w := range res.Warnings {
				e.UI.Warn(w)
			}
		}
	}
	return err
}

func (e *Engine) renderNetworkDiagnosis(d *AgentNetworkDiagnosis) {
	if d == nil || e.UI == nil {
		return
	}
	fmtProbe := func(p netutil.EndpointProbeResult) (string, ui.StatusKind) {
		switch {
		case !p.Reachable:
			return i18n.Tf("不可达 (%s)", "Unreachable (%s)", p.ErrorDetail), ui.StatusFail
		case p.GeoBlocked:
			return i18n.Tf("出口 %s 官方锁区 (%dms)", "Exit %s geo-blocked (%dms)", p.ExitLoc, p.LatencyMs), ui.StatusWarn
		case p.ExitLoc != "":
			return i18n.Tf("正常 · %s (%s) · %dms", "OK · %s (%s) · %dms", p.ExitLoc, p.ExitColo, p.LatencyMs), ui.StatusOK
		}
		return i18n.Tf("可达 · HTTP %d · %dms", "Reachable · HTTP %d · %dms", p.StatusCode, p.LatencyMs), ui.StatusOK
	}
	tVal, tSt := fmtProbe(d.TraceProbe)
	aVal, aSt := fmtProbe(d.APIProbe)
	rows := []ui.CardRow{
		{Label: i18n.T("当前策略", "Current Policy"), Value: strings.TrimSpace(string(d.CurrentStatus.Mode) + " " + d.CurrentStatus.ProxyURL), Status: ui.StatusOK},
		{Label: i18n.T("系统代理", "System Proxy"), Value: strings.TrimSpace(string(d.SystemProxy.Mode) + " " + d.SystemProxy.HTTPProxy), Status: ui.StatusMuted},
		{Label: i18n.T("出口/锁区", "Exit / Geo"), Value: tVal, Status: tSt, Subtext: d.TraceProbe.URL},
		{Label: i18n.T("API 探针", "API Probe"), Value: aVal, Status: aSt, Subtext: d.APIProbe.URL},
	}
	if len(d.LocalCandidates) > 0 {
		parts := make([]string, len(d.LocalCandidates))
		for i, c := range d.LocalCandidates {
			tag := i18n.T("可用", "HTTP")
			if !c.Compatible {
				tag = i18n.T("不兼容 SOCKS5", "SOCKS5 unsupported")
			}
			parts[i] = fmt.Sprintf("%s [%s]", c.URL, tag)
		}
		rows = append(rows, ui.CardRow{Label: i18n.T("本机代理", "Local Proxies"), Value: strings.Join(parts, " · "), Status: ui.StatusOK})
	}
	e.UI.CardStart(i18n.Tf("%s 网络通道诊断", "%s Network Diagnostics", d.AgentID))
	e.UI.CardRows(rows)
	e.UI.CardEnd()
}
