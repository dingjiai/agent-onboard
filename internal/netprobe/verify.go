package netprobe

import (
	"context"
	"net/http"
	"os"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// VerifyOptions controls live verification probe behavior.
type VerifyOptions struct {
	Agent             string
	BaseURL           string
	Model             string
	AuthMode          string
	AllowInsecureHTTP bool
}

// RunVerifyWithOptions delegates to the unified two-phase TestConfigDirect engine.
func (r *Runner) RunVerifyWithOptions(ctx context.Context, adapter agent.Adapter, opts VerifyOptions) error {
	baseURL := strings.TrimSpace(opts.BaseURL)
	req := DirectConfigureOptions{
		Agent:             adapter.Meta().ID,
		BaseURL:           baseURL,
		Model:             strings.TrimSpace(opts.Model),
		AuthMode:          strings.TrimSpace(opts.AuthMode),
		AllowInsecureHTTP: opts.AllowInsecureHTTP,
	}

	if baseURL != "" {
		apiKey := strings.TrimSpace(os.Getenv("AGENT_ONBOARD_API_KEY"))
		if apiKey == "" {
			if r.UI.IsTTY() {
				secret, pErr := r.UI.PromptSecret(i18n.T("请输入待测 API Key（纯内存检测、不落盘，输入已关闭回显）：", "Enter API Key to test (in-memory, not saved; input hidden): "))
				if pErr != nil {
					return pErr
				}
				apiKey = strings.TrimSpace(secret)
			} else {
				return &ui.UserError{
					Title: i18n.T("缺少待测 API Key", "Missing API Key for verification"),
					Cause: i18n.T("非交互终端下已指定 --base-url，但未检测到环境变量 AGENT_ONBOARD_API_KEY。", "--base-url was specified in a non-interactive terminal, but AGENT_ONBOARD_API_KEY is not set."),
					Fix: []string{
						i18n.T("出于安全红线，禁止通过命令行参数传入 API Key。", "Passing API Keys via CLI flags is disallowed for security."),
						i18n.T("请先设置环境变量 AGENT_ONBOARD_API_KEY 后重试，或在交互终端中直接运行以隐藏输入。", "Set AGENT_ONBOARD_API_KEY and retry, or run in an interactive terminal for hidden input."),
					},
				}
			}
		}
		if apiKey != "" {
			r.UI.RegisterSecret(apiKey)
		}
		req.APIKey = apiKey
	}

	res, err := r.TestConfigDirect(ctx, adapter, req)
	if err != nil {
		return err
	}
	r.RenderTestConfigResult(res)

	if !res.ChatOK {
		if !res.GatewayOK {
			title := i18n.T("连通性检测未通过", "Connectivity test failed")
			if res.ChatStatusCode > 0 {
				title = i18n.Tf("连通性检测未通过（HTTP %d）", "Connectivity test failed (HTTP %d)", res.ChatStatusCode)
			}
			return &ui.UserError{
				Title: title,
				Cause: res.ChatError,
				Fix: []string{
					i18n.T("请核对接口地址（Base URL）、API Key 及鉴权方式后重试。", "Verify your Base URL, API Key, and auth mode, then retry."),
				},
			}
		}
		fixes := []string{
			i18n.T("如上方已列出可用模型，可通过 --model <模型ID> 切换模型重试。", "If available models are listed above, retry with `--model <model-id>`."),
			i18n.T("请核对服务商接口状态或模型权限。", "Verify provider service status and model permissions."),
		}
		if res.QuotaLikely {
			fixes = []string{
				i18n.T("请登录服务商后台检查账户余额、额度或预扣费设置（0 元/欠费会导致接口可连通但对话被拒）。", "Check your provider billing dashboard for account balance or quota limits (zero balance can allow gateway auth while rejecting chat)."),
				i18n.T("充值或恢复额度后重新运行 agent-onboard verify 即可。", "Top up or restore quota, then re-run `agent-onboard verify`."),
			}
		} else if res.ChatStatusCode == http.StatusTooManyRequests {
			fixes = []string{
				i18n.T("服务商触发了请求频率限制（HTTP 429），请等待几秒后重试。", "Provider rate limit reached (HTTP 429); wait a few seconds and try again."),
				i18n.T("如持续限流，可通过 --model <模型ID> 切换其他模型，或在服务商后台检查并发/RPM 配额。", "If rate limiting persists, try another model with `--model <model-id>` or check your provider RPM/concurrency quota."),
			}
		}
		title := i18n.T("接口与密钥连通正常，但大模型对话未通过", "Endpoint & key OK, but live model chat failed")
		if res.ChatStatusCode > 0 {
			title = i18n.Tf("接口与密钥连通正常，但大模型返回 HTTP %d", "Endpoint & key OK, but model returned HTTP %d", res.ChatStatusCode)
		}
		return &ui.UserError{Title: title, Cause: res.ChatError, Fix: fixes}
	}
	return nil
}

// RenderTestConfigResult prints the structured 4-part two-phase connectivity diagnostic card.
func (r *Runner) RenderTestConfigResult(res *TestConfigResult) {
	if res == nil || r.UI == nil {
		return
	}

	var rows []ui.CardRow
	if res.ChatOK {
		rows = append(rows, ui.CardRow{Label: i18n.T("检测结论", "Verdict"), Value: i18n.T("连通通过 · 模型对话正常", "Connected · Live chat succeeded"), Status: ui.StatusOK})
	} else if !res.GatewayOK {
		verdict := i18n.T("连通性检测未通过", "Connectivity test failed")
		if res.ChatStatusCode > 0 {
			verdict = i18n.Tf("连通性检测未通过（HTTP %d）", "Connectivity test failed (HTTP %d)", res.ChatStatusCode)
		}
		rows = append(rows, ui.CardRow{Label: i18n.T("检测结论", "Verdict"), Value: verdict, Status: ui.StatusFail})
	} else {
		verdict := i18n.T("接口与密钥连通正常，但大模型对话失败", "Endpoint & key OK, but live chat failed")
		if res.ChatStatusCode > 0 {
			verdict = i18n.Tf("接口与密钥连通正常，但大模型返回 HTTP %d", "Endpoint & key OK, but model returned HTTP %d", res.ChatStatusCode)
		}
		sub := ""
		if res.QuotaLikely {
			sub = i18n.T("提示：命中余额/额度/欠费关键词，请检查服务商账户余额是否充足。", "Hint: account balance/quota may be exhausted; check your provider billing dashboard.")
		} else if res.ChatStatusCode == http.StatusTooManyRequests {
			sub = i18n.T("提示：触发请求频率限制（RPM/TPM），等待几秒后重试即可。", "Hint: request rate limit (RPM/TPM) reached; wait a few seconds and retry.")
		}
		rows = append(rows, ui.CardRow{Label: i18n.T("检测结论", "Verdict"), Value: verdict, Status: ui.StatusWarn, Subtext: sub})
	}

	addrSub := i18n.Tf("耗时 %d ms", "Latency %d ms", res.LatencyMs)
	if res.AuthMode != "" {
		authLabel := res.AuthMode
		switch res.AuthMode {
		case provider.AuthModeBearer:
			authLabel = "Bearer"
		case provider.AuthModeXAPIKey:
			if res.AgentID == catalog.ComponentAntigravityCLI {
				authLabel = "x-goog-api-key"
			} else {
				authLabel = "x-api-key"
			}
		}
		addrSub += i18n.T(" · 鉴权 ", " · Auth ") + authLabel
	}
	if res.URLCorrected {
		addrSub = i18n.Tf("已自动补全接口地址为：%s（%s）", "Normalized URL: %s (%s)", res.BaseURL, addrSub)
	}
	rows = append(rows, ui.CardRow{Label: i18n.T("生效地址", "Endpoint"), Value: res.BaseURL, Status: ui.StatusOK, Subtext: addrSub})

	if res.ModelCount > 0 {
		previewLimit := min(6, len(res.Models))
		preview := strings.Join(res.Models[:previewLimit], i18n.T("、", ", "))
		if res.ModelCount > previewLimit {
			preview += i18n.Tf(" 等（共 %d 个）", " etc. (%d total)", res.ModelCount)
		} else {
			preview += i18n.Tf("（共 %d 个）", " (%d total)", res.ModelCount)
		}
		rows = append(rows, ui.CardRow{Label: i18n.T("可用模型", "Models"), Value: preview, Status: ui.StatusOK})
	} else {
		rows = append(rows, ui.CardRow{
			Label:  i18n.T("可用模型", "Models"),
			Value:  i18n.Tf("%s（接口未开放模型列表）", "%s (/models unavailable)", res.TestedModel),
			Status: ui.StatusInfo,
		})
	}

	if res.ChatOK {
		rows = append(rows, ui.CardRow{Label: i18n.T("模型回复", "Reply"), Value: i18n.Tf("“%s”", "\"%s\"", res.ReplyText), Status: ui.StatusOK, Subtext: i18n.T("测试模型：", "Tested model: ") + res.TestedModel})
	} else {
		errText := strings.TrimSpace(res.ChatError)
		if errText == "" {
			errText = i18n.T("上游未返回具体错误详情", "No error details returned by upstream")
		}
		rows = append(rows, ui.CardRow{Label: i18n.T("对话详情", "Chat Error"), Value: errText, Status: ui.StatusWarn, Subtext: i18n.T("测试模型：", "Tested model: ") + res.TestedModel})
	}

	r.UI.CardStart(i18n.T("连通性诊断结果（纯内存 · 不改本地配置）", "Connectivity Diagnostics (In-Memory · Config Unchanged)"))
	r.UI.CardRows(rows)
	r.UI.CardEnd()
}
