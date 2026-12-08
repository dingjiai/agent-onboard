package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// RunConfigure prompts for BaseURL & API Key (no echo), enforces transport security
// policy (RT-NEW-2), verifies via free model/token probe, auto-selects the model,
// backs up existing agent config, previews safe out-of-box defaults, and writes merged files.
func (e *Engine) RunConfigure(ctx context.Context, opts ConfigureOptions) error {
	return e.withInstanceLock(func() error {
		adapter, err := e.resolveTargetAgent(opts.Agent, true)
		if err != nil {
			return err
		}
		_, _, err = e.runConfigureInternal(ctx, adapter, opts)
		return err
	})
}

func normalizeBaseURLForProtocol(protocol provider.Protocol, raw string) (string, error) {
	if protocol == provider.ProtocolAnthropicMessages {
		return provider.NormalizeAnthropicBaseURL(raw)
	}
	return provider.NormalizeBaseURL(raw)
}

func (e *Engine) runConfigureInternal(
	ctx context.Context,
	adapter agent.Adapter,
	opts ConfigureOptions,
) (writeRes *config.WriteResult, cancelled bool, err error) {
	meta := adapter.Meta()
	targetOS := e.resolvedTargetOS(nil)

	proxyCfg := e.resolveProxy(ctx)
	probeClient := e.httpClientFor(15*time.Second, proxyCfg)
	var proxyPtr *netutil.ProxyConfig
	if proxyCfg.Mode != "" || proxyCfg.HTTPProxy != "" || proxyCfg.HTTPSProxy != "" {
		pc := proxyCfg
		proxyPtr = &pc
	}
	deps := e.agentRuntimeDeps(adapter, probeClient, proxyPtr, targetOS, nil)

	writer, err := adapter.Config(deps)
	if err != nil {
		return nil, false, err
	}

	if opts.Restore {
		if !opts.Yes {
			ok, err := e.UI.Confirm(fmt.Sprintf("确认将 %s 配置还原到首次写入前的备份？(y/N): ", meta.DisplayName))
			if err != nil {
				return nil, false, err
			}
			if !ok {
				e.UI.Info("已取消还原。")
				return nil, true, nil
			}
		}
		if err := writer.Restore(config.RestoreOptions{Force: opts.Force}); err != nil {
			return nil, false, err
		}
		st, stErr := e.loadOrRecoverState()
		if stErr != nil {
			return nil, false, fmt.Errorf("配置已还原，但读取托管状态文件失败：%w", stErr)
		}
		changed := false
		if st.ConfigBackups != nil {
			if _, exists := st.ConfigBackups[meta.ID]; exists {
				delete(st.ConfigBackups, meta.ID)
				changed = true
			}
		}
		if ag := st.Agents[meta.ID]; ag != nil {
			if ag.BackupDir != "" {
				ag.BackupDir = ""
				changed = true
			}
			if !ag.ManagedInstall && strings.TrimSpace(ag.InstallDir) == "" && len(ag.PathEntries) == 0 {
				delete(st.Agents, meta.ID)
				changed = true
			}
		}
		if changed {
			if saveErr := state.Save(e.AppHome, st); saveErr != nil {
				return nil, false, fmt.Errorf("配置已还原，但更新托管状态文件失败：%w", saveErr)
			}
		}
		e.UI.OK(fmt.Sprintf("%s 配置已成功还原至备份版本。", meta.DisplayName))
		return nil, false, nil
	}

	e.emitProxyNoticeOnce(proxyCfg)

	for _, envVar := range meta.ConflictEnvVars {
		if trimmed := strings.TrimSpace(envVar); trimmed != "" && strings.TrimSpace(os.Getenv(trimmed)) != "" {
			e.UI.Warn(fmt.Sprintf("检测到当前终端环境中已设置 %s，可能与即将写入的 %s 配置凭证冲突；如连接异常请取消该环境变量后重开终端。", trimmed, meta.DisplayName))
		}
	}

	e.UI.Info(fmt.Sprintf("说明：API Key 相当于你使用 AI 服务的账号密码，只会写入你本机的 %s 配置目录，绝不上传。", meta.DisplayName))
	if meta.Protocol == provider.ProtocolAnthropicMessages {
		e.UI.Info("本工具默认只调用免费 /v1/messages/count_tokens 接口校验 Key，不会主动产生对话费用。")
	} else {
		e.UI.Info("本工具默认只调用免费模型列表接口校验 Key 并自动选模，不会主动产生对话费用。")
	}

	rawBase := strings.TrimSpace(opts.BaseURL)
	if rawBase == "" {
		rawBase = strings.TrimSpace(os.Getenv("AGENT_ONBOARD_BASE_URL"))
	}
	rawKey := strings.TrimSpace(os.Getenv("AGENT_ONBOARD_API_KEY"))

	basePrompt := "请输入 API 接口地址（BaseURL，例如 https://api.example.com/v1）："
	if meta.Protocol == provider.ProtocolAnthropicMessages {
		basePrompt = "请输入 API 接口地址（BaseURL，例如 https://api.example.com）："
	}

	fallbackModel, _ := adapter.SelectModel(nil)
	var (
		probeRes              *provider.ModelsResult
		apiKey                string
		notifiedPrivateBase   string
		confirmedInsecureBase string
	)
	for attempt := 1; attempt <= 3; attempt++ {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		if rawBase == "" {
			var pErr error
			rawBase, pErr = e.UI.PromptLine(basePrompt)
			if pErr != nil {
				return nil, false, pErr
			}
		}

		normBase, bErr := normalizeBaseURLForProtocol(meta.Protocol, rawBase)
		if bErr != nil {
			if ctx.Err() != nil {
				return nil, false, ctx.Err()
			}
			if !e.UI.IsTTY() || attempt == 3 {
				return nil, false, bErr
			}
			ui.RenderError(e.UI.Err, bErr, e.UI.Secrets()...)
			e.UI.Warn("请核对接口地址后重新输入（按 Ctrl+C 可随时退出）。")
			rawBase = ""
			continue
		}

		// RT-NEW-2: Inspect BaseURL transport BEFORE transmitting API key over the network.
		switch provider.ClassifyBaseURLTransport(normBase) {
		case provider.TransportHTTPS, provider.TransportLoopbackHTTP:
			// Encrypted HTTPS or local loopback HTTP: silent pass.
		case provider.TransportPrivateHTTP:
			if notifiedPrivateBase != normBase {
				notifiedPrivateBase = normBase
				e.UI.Info(fmt.Sprintf("[提示] 当前接口地址（%s）使用局域网/内网明文 HTTP（未加密），请确认处于可信内网环境。", normBase))
			}
		case provider.TransportPublicPlaintextHTTP:
			if !opts.AllowInsecureHTTP {
				if opts.Yes || !e.UI.IsTTY() {
					return nil, false, &ui.UserError{
						Title: "安全红线：已拒绝通过公网明文 HTTP 传输 API Key",
						Cause: fmt.Sprintf("接口地址 %q 使用未加密的公网 http:// 协议，直接请求会导致 API Key 在公网明文暴露。", normBase),
						Fix: []string{
							"请将接口地址改为 https:// 加密地址（推荐）。",
							"若确需在受控测试环境连接公网明文 HTTP 接口，请移除 --yes 在交互终端中手动确认。",
						},
					}
				}
				if confirmedInsecureBase != normBase {
					e.UI.Warn(fmt.Sprintf("安全警告：接口地址 %s 使用未加密的公网明文 HTTP，继续将导致 API Key 在公网明文传输！", normBase))
					ok, cErr := e.UI.Confirm("仍要继续向该公网明文 HTTP 地址发送 API Key 吗？(y/N): ")
					if cErr != nil {
						return nil, false, cErr
					}
					if !ok {
						e.UI.Info("已取消公网明文 HTTP 连接，未发送 API Key。")
						return nil, true, nil
					}
					confirmedInsecureBase = normBase
				}
			}
		}

		if rawKey == "" {
			var pErr error
			rawKey, pErr = e.UI.PromptSecret("请粘贴你的 API Key（输入时已关闭回显，回车确认）：")
			if pErr != nil {
				return nil, false, pErr
			}
		}

		normKey, kErr := provider.NormalizeKey(rawKey)
		if kErr != nil {
			if ctx.Err() != nil {
				return nil, false, ctx.Err()
			}
			if !e.UI.IsTTY() || attempt == 3 {
				return nil, false, kErr
			}
			ui.RenderError(e.UI.Err, kErr, e.UI.Secrets()...)
			rawKey = ""
			continue
		}
		e.UI.RegisterSecret(normKey)
		apiKey = normKey

		if meta.Protocol == provider.ProtocolAnthropicMessages {
			e.UI.Info("正在通过免费 /v1/messages/count_tokens 接口验证 API Key...")
		} else {
			e.UI.Info("正在通过免费 /models 接口验证 API Key 并自动挑选默认模型...")
		}
		res, pErr := provider.ProbeModelsWithOptions(ctx, probeClient, provider.ProbeModelsOptions{
			Protocol:       meta.Protocol,
			BaseURL:        rawBase,
			APIKey:         apiKey,
			RequestedModel: strings.TrimSpace(opts.Model),
			SelectModel: func(models []string) string {
				picked, isFallback := adapter.SelectModel(models)
				if isFallback {
					return ""
				}
				return picked
			},
			FallbackModel: fallbackModel,
			ProxyConfig:   &proxyCfg,
		})
		if pErr != nil {
			// ENG-P1-4: Immediately abort on context cancellation (TTY Ctrl+C) instead of falling into retry prompt.
			if ctx.Err() != nil || errors.Is(pErr, context.Canceled) {
				return nil, false, pErr
			}
			if !e.UI.IsTTY() || attempt == 3 {
				return nil, false, pErr
			}
			ui.RenderError(e.UI.Err, pErr, e.UI.Secrets()...)
			e.UI.Warn("请核对地址或 Key 后重新输入（按 Ctrl+C 可随时退出）。")
			rawBase = ""
			rawKey = ""
			continue
		}
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		probeRes = res
		break
	}

	explicitModel := strings.TrimSpace(opts.Model)
	selectedModel := explicitModel
	if selectedModel == "" {
		selectedModel = probeRes.SelectedModel
	}
	verifyCmd := "agent-onboard verify"
	if def := e.registry().Default(); def != nil && meta.ID != def.Meta().ID {
		verifyCmd = "agent-onboard verify --agent " + meta.ID
	}
	modelLabel := "已为你使用默认模型"
	autoModelLabel := "已自动为你选择默认模型"
	if explicitModel != "" {
		modelLabel = "已按你的指定设置默认模型"
		autoModelLabel = "已按你的指定设置默认模型"
	}
	if meta.Protocol == provider.ProtocolAnthropicMessages {
		if probeRes.ModelsEndpointAvailable {
			e.UI.OK(fmt.Sprintf("Key 验证通过（免费 /v1/messages/count_tokens 校验），%s：%s（后续随时可改）。", modelLabel, selectedModel))
		} else {
			e.UI.Warn(fmt.Sprintf("该接口未开放 /v1/messages/count_tokens（404/405），%s %s；配置完成后可运行 %s 实测。", modelLabel, selectedModel, verifyCmd))
		}
	} else if probeRes.ModelsEndpointAvailable {
		e.UI.OK(fmt.Sprintf("Key 验证通过（共检测到 %d 个可用模型），已自动为你选择默认模型：%s（后续随时可改）。", len(probeRes.Models), selectedModel))
	} else {
		e.UI.Warn(fmt.Sprintf("该接口未开放 /models 列表（404），已使用默认模型 %s；配置完成后可运行 %s 实测。", selectedModel, verifyCmd))
	}

	previews, pErr := writer.PreviewDefaults(targetOS)
	if pErr != nil {
		return nil, false, pErr
	}

	e.UI.Printf("\n即将写入以下 %s 配置（写前自动备份原配置）：\n", meta.DisplayName)
	e.UI.Printf("  • 目标文件：%s\n", strings.Join(writer.TargetPaths(), ", "))
	e.UI.Printf("  • 接口地址：%s\n", probeRes.ResolvedBaseURL)
	e.UI.Printf("  • API Key ：%s\n", ui.MaskSecret(apiKey))
	e.UI.Printf("  • 默认模型：%s\n", selectedModel)
	for _, p := range previews {
		if label := strings.TrimSpace(p.Label); label != "" {
			e.UI.Printf("  • 开箱优化：%s\n", label)
		}
	}

	if !opts.Yes {
		ok, cErr := e.UI.Confirm("\n确认写入配置？输入 y 继续，其他键取消：")
		if cErr != nil {
			return nil, false, cErr
		}
		if !ok {
			e.UI.Info("已取消写入，未对本机配置做任何修改。")
			return nil, true, nil
		}
	}

	writeRes, err = writer.Write(config.WriteOptions{
		BaseURL:  probeRes.ResolvedBaseURL,
		APIKey:   apiKey,
		Model:    selectedModel,
		TargetOS: targetOS,
	})
	if err != nil {
		return nil, false, err
	}
	for _, w := range writeRes.Warnings {
		if trimmed := strings.TrimSpace(w); trimmed != "" {
			e.UI.Warn(trimmed)
		}
	}

	// ENG-P1-3 + A-NEW-3: Never silently swallow state.Load / state.Save errors after config write.
	st, stErr := e.loadOrRecoverState()
	if stErr != nil {
		return nil, false, fmt.Errorf("配置已写入，但加载托管状态文件失败：%w", stErr)
	}
	ag := st.EnsureAgent(meta.ID)
	if cfgHome, hErr := adapter.ConfigHome(deps); hErr == nil && cfgHome != "" {
		ag.ConfigHome = cfgHome
	}
	if writeRes.BackupDir != "" {
		ag.BackupDir = writeRes.BackupDir
		st.ConfigBackups[meta.ID] = writeRes.BackupDir
	}
	st.MarkAgentStep(meta.ID, "configure")
	st.MarkStep("configure")
	if saveErr := state.Save(e.AppHome, st); saveErr != nil {
		return nil, false, fmt.Errorf("配置已写入，但保存托管状态文件失败：%w", saveErr)
	}

	e.UI.OK("配置写入完成！备份保存在：" + writeRes.BackupDir)
	return writeRes, false, nil
}
