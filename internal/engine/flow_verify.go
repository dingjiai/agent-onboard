package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/netutil"
)

// RunVerify explicitly sends a minimal live probe using the default agent's saved configuration.
func (e *Engine) RunVerify(ctx context.Context) error {
	return e.RunVerifyWithOptions(ctx, VerifyOptions{})
}

// RunVerifyWithOptions explicitly sends a minimal live probe using the selected agent's saved configuration.
func (e *Engine) RunVerifyWithOptions(ctx context.Context, opts VerifyOptions) error {
	if err := e.ensureDefaults(); err != nil {
		return err
	}
	var (
		adapter agent.Adapter
		err     error
	)
	if resolveExplicitAgent(opts.Agent) == "" {
		if configured := e.configuredAgents(); len(configured) == 1 {
			adapter = configured[0]
		}
	}
	if adapter == nil {
		adapter, err = e.resolveTargetAgent(opts.Agent, true)
		if err != nil {
			return err
		}
	}

	proxyCfg := e.resolveProxy(ctx)
	verifyClient := e.httpClientFor(30*time.Second, proxyCfg)
	var proxyPtr *netutil.ProxyConfig
	if proxyCfg.Mode != "" || proxyCfg.HTTPProxy != "" || proxyCfg.HTTPSProxy != "" {
		pc := proxyCfg
		proxyPtr = &pc
	}
	deps := e.agentRuntimeDeps(adapter, verifyClient, proxyPtr, e.resolvedTargetOS(nil), nil)

	writer, err := adapter.Config(deps)
	if err != nil {
		return err
	}
	cfg, err := writer.ReadCurrent()
	if err != nil {
		return err
	}
	e.UI.RegisterSecret(cfg.APIKey)
	e.emitProxyNoticeOnce(proxyCfg)

	e.UI.Info(fmt.Sprintf("即将对 %s（模型：%s）发送一次极小额真实对话请求（会产生极少正常调用费用）...", cfg.BaseURL, cfg.Model))
	res, err := adapter.Verify(ctx, deps, cfg)
	if err != nil {
		return err
	}

	e.UI.OK(fmt.Sprintf("真实验活通过！（耗时 %dms）", res.Latency.Milliseconds()))
	e.UI.Printf("  模型回复：%s\n", res.ReplyText)
	return nil
}
