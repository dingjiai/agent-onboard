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

// AuditModelOptions configures an in-memory model authenticity & degradation audit.
type AuditModelOptions struct {
	Agent              string `json:"agent"`
	BaseURL            string `json:"base_url"`
	APIKey             string `json:"api_key"`
	Model              string `json:"model"`
	AuthMode           string `json:"auth_mode,omitempty"`
	IncludeLongContext bool   `json:"include_long_context,omitempty"`
	AllowInsecureHTTP  bool   `json:"allow_insecure_http,omitempty"`
}

// AuditModelDirect runs the pure in-memory model authenticity & degradation audit without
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
		r.UI.Info(i18n.Tf("开始大模型掺水深度检测（%s · 模型：%s · 纯内存只读）...", "Starting model authenticity audit (%s · model: %s · read-only in-memory)...", meta.DisplayName, model))
	}
	rep, err := verify.RunModelAudit(ctx, verify.AuditRunOptions{
		Protocol:           meta.Protocol,
		BaseURL:            creds.RawBase,
		APIKey:             creds.APIKey,
		Model:              model,
		AuthMode:           config.AuthMode(creds.AuthMode),
		IncludeLongContext: req.IncludeLongContext,
		HTTPClient:         r.HTTPClient,
		ProxyConfig:        &creds.ProxyCfg,
		OnProgress: func(done, total int, itemTitle string) {
			if r.UI == nil {
				return
			}
			logMu.Lock()
			defer logMu.Unlock()
			r.UI.Info(i18n.Tf("[%d/%d] 已完成：%s", "[%d/%d] Completed: %s", done, total, itemTitle))
		},
	})
	if err != nil {
		return nil, err
	}
	if r.UI != nil {
		summary := i18n.Tf("深度检测完成：%d/%d 分 · %s", "Model audit completed: %d/%d · %s", rep.Score, rep.MaxScore, rep.VerdictTitle)
		if rep.Verdict == verify.VerdictPass || rep.Verdict == verify.VerdictHonestLite {
			r.UI.OK(summary)
		} else {
			r.UI.Warn(summary)
		}
	}
	return rep, nil
}
