package engine

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// RunVerify explicitly sends a minimal live probe using the default agent's saved configuration.
func (e *Engine) RunVerify(ctx context.Context) error {
	return e.RunVerifyWithOptions(ctx, VerifyOptions{})
}

// RunVerifyWithOptions delegates to the unified two-phase Engine.TestConfigDirect engine:
//   - Without --base-url: probes the selected agent's saved local configuration (never mutating disk).
//   - With --base-url: performs a pure in-memory probe using AGENT_ONBOARD_API_KEY or an interactive
//     no-echo prompt (never accepting --api-key on CLI and never modifying local config files).
//
// When Phase A passes and Phase B fails (e.g. HTTP 402 / zero balance), full structured diagnosis
// is rendered before returning a non-zero exit error for strict scripting semantics.
func (e *Engine) RunVerifyWithOptions(ctx context.Context, opts VerifyOptions) error {
	if err := e.ensureDefaults(); err != nil {
		return err
	}
	var (
		adapter agent.Adapter
		err     error
	)
	baseURL := strings.TrimSpace(opts.BaseURL)
	if resolveExplicitAgent(opts.Agent) == "" && baseURL == "" {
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

	req := DirectConfigureOptions{
		Agent:             adapter.Meta().ID,
		BaseURL:           baseURL,
		Model:             strings.TrimSpace(opts.Model),
		AllowInsecureHTTP: opts.AllowInsecureHTTP,
	}

	if baseURL != "" {
		apiKey := strings.TrimSpace(os.Getenv("AGENT_ONBOARD_API_KEY"))
		if apiKey == "" {
			if e.UI.IsTTY() {
				secret, pErr := e.UI.PromptSecret("请输入待测 API Key（纯内存检测、不落盘，输入已关闭回显）：")
				if pErr != nil {
					return pErr
				}
				apiKey = strings.TrimSpace(secret)
			} else {
				return &ui.UserError{
					Title: "缺少待测 API Key",
					Cause: "非交互终端下已指定 --base-url，但未检测到环境变量 AGENT_ONBOARD_API_KEY。",
					Fix: []string{
						"出于安全红线，禁止通过命令行参数传入 API Key。",
						"请先设置环境变量 AGENT_ONBOARD_API_KEY 后重试，或在交互终端中直接运行以隐藏输入。",
					},
				}
			}
		}
		if apiKey != "" {
			e.UI.RegisterSecret(apiKey)
		}
		req.APIKey = apiKey
	}

	res, err := e.TestConfigDirect(ctx, req)
	if err != nil {
		return err
	}
	e.RenderTestConfigResult(res)

	if !res.ChatOK {
		fixes := []string{
			"如上方已列出可用模型，可通过 --model <模型ID> 切换模型重试。",
			"请核对服务商接口状态或模型权限。",
		}
		if res.QuotaLikely {
			fixes = []string{
				"请登录服务商后台检查账户余额、额度或预扣费设置（0 元/欠费会导致接口可连通但对话被拒）。",
				"充值或恢复额度后重新运行 agent-onboard verify 即可。",
			}
		}
		title := "接口与密钥连通正常，但大模型对话未通过"
		if res.ChatStatusCode > 0 {
			title = fmt.Sprintf("接口与密钥连通正常，但大模型返回 HTTP %d", res.ChatStatusCode)
		}
		return &ui.UserError{
			Title: title,
			Cause: res.ChatError,
			Fix:   fixes,
		}
	}
	return nil
}

// RenderTestConfigResult prints the structured 4-part two-phase connectivity diagnostic card
// mirroring the GUI diagnostic dialog (verdict, resolved endpoint + latency, models, live reply/error).
func (e *Engine) RenderTestConfigResult(res *TestConfigResult) {
	if res == nil || e.UI == nil {
		return
	}

	var rows []ui.CardRow
	if res.ChatOK {
		rows = append(rows, ui.CardRow{
			Label:  "检测结论",
			Value:  "连通通过 · 模型对话正常",
			Status: ui.StatusOK,
		})
	} else {
		verdict := "接口与密钥连通正常，但大模型对话失败"
		if res.ChatStatusCode > 0 {
			verdict = fmt.Sprintf("接口与密钥连通正常，但大模型返回 HTTP %d", res.ChatStatusCode)
		}
		sub := ""
		if res.QuotaLikely {
			sub = "提示：命中余额/额度/欠费关键词，请检查服务商账户余额是否充足。"
		}
		rows = append(rows, ui.CardRow{
			Label:   "检测结论",
			Value:   verdict,
			Status:  ui.StatusWarn,
			Subtext: sub,
		})
	}

	addrSub := fmt.Sprintf("耗时 %d ms", res.LatencyMs)
	if res.AuthMode != "" {
		if res.AuthMode == provider.AuthModeBearer {
			addrSub += " · 鉴权 Bearer"
		} else {
			addrSub += " · 鉴权 " + res.AuthMode
		}
	}
	if res.URLCorrected {
		addrSub = fmt.Sprintf("已自动补全接口地址为：%s（%s）", res.BaseURL, addrSub)
	}
	rows = append(rows, ui.CardRow{
		Label:   "生效地址",
		Value:   res.BaseURL,
		Status:  ui.StatusOK,
		Subtext: addrSub,
	})

	if res.ModelCount > 0 {
		previewLimit := min(6, len(res.Models))
		preview := strings.Join(res.Models[:previewLimit], "、")
		if res.ModelCount > previewLimit {
			preview += fmt.Sprintf(" 等（共 %d 个）", res.ModelCount)
		} else {
			preview += fmt.Sprintf("（共 %d 个）", res.ModelCount)
		}
		rows = append(rows, ui.CardRow{
			Label:  "可用模型",
			Value:  preview,
			Status: ui.StatusOK,
		})
	} else {
		rows = append(rows, ui.CardRow{
			Label:  "可用模型",
			Value:  fmt.Sprintf("%s（接口未开放模型列表）", res.TestedModel),
			Status: ui.StatusInfo,
		})
	}

	if res.ChatOK {
		rows = append(rows, ui.CardRow{
			Label:   "模型回复",
			Value:   fmt.Sprintf("“%s”", res.ReplyText),
			Status:  ui.StatusOK,
			Subtext: "测试模型：" + res.TestedModel,
		})
	} else {
		errText := strings.TrimSpace(res.ChatError)
		if errText == "" {
			errText = "上游未返回具体错误详情"
		}
		rows = append(rows, ui.CardRow{
			Label:   "对话详情",
			Value:   errText,
			Status:  ui.StatusWarn,
			Subtext: "测试模型：" + res.TestedModel,
		})
	}

	e.UI.CardStart("连通性诊断结果（纯内存 · 不改本地配置）")
	e.UI.CardRows(rows)
	e.UI.CardEnd()
}
