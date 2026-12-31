package netprobe

import (
	"context"
	"sync"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/verify"
)

// AuditReport aliases verify.AuditReport for upper layers (engine/GUI/CLI).
type AuditReport = verify.AuditReport

// AuditModelOptions configures an in-memory model link & protocol audit.
type AuditModelOptions struct {
	Agent             string `json:"agent"`
	BaseURL           string `json:"base_url"`
	APIKey            string `json:"api_key"`
	Model             string `json:"model"`
	AuthMode          string `json:"auth_mode,omitempty"`
	ReasoningEffort   string `json:"reasoning_effort,omitempty"`
	AllowInsecureHTTP bool   `json:"allow_insecure_http,omitempty"`
}

// AuditModelDirect runs the pure in-memory model link & protocol audit without
// writing any local config files or mutating managed installation state.
func (r *Runner) AuditModelDirect(ctx context.Context, adapter agent.Adapter, req AuditModelOptions) (*AuditReport, error) {
	creds, err := r.resolveDirectCreds(ctx, adapter, req.BaseURL, req.APIKey, req.Model, req.AuthMode, req.AllowInsecureHTTP)
	if err != nil {
		return nil, err
	}
	meta := adapter.Meta()
	model := creds.Model
	if model == "" {
		model, _ = adapter.SelectModel(nil)
	}
	var logMu sync.Mutex
	if r.UI != nil {
		r.UI.Info(i18n.Tf("开始模型链路与协议体检（%s · 模型：%s · 纯内存只读）...", "Starting model link & protocol audit (%s · model: %s · read-only in-memory)...", meta.DisplayName, model))
	}
	rep, err := verify.RunModelAudit(ctx, verify.AuditRunOptions{
		Protocol:        meta.Protocol,
		BaseURL:         creds.RawBase,
		APIKey:          creds.APIKey,
		Model:           model,
		AuthMode:        config.AuthMode(creds.AuthMode),
		ReasoningEffort: req.ReasoningEffort,
		HTTPClient:      r.HTTPClient,
		ProxyConfig:     &creds.ProxyCfg,
		OnProgress: func(done, total int, stage string) {
			if r.UI == nil {
				return
			}
			logMu.Lock()
			defer logMu.Unlock()
			r.UI.Info(i18n.Tf("[%d/%d] 已完成：%s", "[%d/%d] Completed: %s", done, total, stage))
		},
	})
	if err != nil {
		return nil, err
	}
	if r.UI != nil {
		if rep.AllPassed {
			r.UI.OK(i18n.Tf("体检完成：全部 9 项通过（首字 %d ms · %.1f t/s）", "Audit completed: all 9 checks passed (TTFT %d ms · %.1f tok/s)", rep.Stream.TrueTTFTMs, rep.Stream.TokensPerSec))
		} else {
			r.UI.Warn(i18n.Tf("体检完成：发现 %d 项异常提示", "Audit completed: %d issue(s) found", len(rep.Findings)))
		}
	}
	return rep, nil
}
