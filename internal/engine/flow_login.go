package engine

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/inspect"
	"github.com/dingjiai/agent-onboard/internal/launch"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// OfficialLoginOptions controls official OAuth login preparation and execution.
type OfficialLoginOptions struct {
	AgentID          string
	DeviceAuth       bool
	PrepareOnly      bool
	Relogin          bool
	SpawnWindow      bool
	SkipNetworkProbe bool
}

// OfficialLoginResult summarizes an official OAuth login orchestration run.
type OfficialLoginResult struct {
	AgentID            string            `json:"agent_id"`
	Command            []string          `json:"command,omitempty"`
	SpawnedWindow      bool              `json:"spawned_window,omitempty"`
	LaunchedDesktopApp bool              `json:"launched_desktop_app,omitempty"`
	CleanedConflict    bool              `json:"cleaned_conflict,omitempty"`
	SavedToVault       bool              `json:"saved_to_vault,omitempty"`
	AuthStatus         config.AuthStatus `json:"auth_status"`
	Warnings           []string          `json:"warnings,omitempty"`
}

func (e *Engine) promptLoginChoice(prompt string, maxChoice int) (int, bool) {
	if maxChoice >= 1 && maxChoice <= 9 {
		var allowed strings.Builder
		allowed.WriteByte('0')
		for i := 1; i <= maxChoice; i++ {
			allowed.WriteByte(byte('0' + i))
		}
		ch, err := e.UI.PromptKey(prompt, allowed.String(), false)
		if err != nil {
			return 0, true
		}
		if ch >= '1' && ch <= byte('0'+maxChoice) {
			return int(ch - '0'), false
		}
		return 0, false
	}
	for attempt := 1; attempt <= 3; attempt++ {
		raw, err := e.UI.PromptLine(prompt)
		if err != nil {
			return 0, true
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || trimmed == "0" {
			return 0, false
		}
		if idx, parseErr := strconv.Atoi(trimmed); parseErr == nil && idx >= 1 && idx <= maxChoice {
			return idx, false
		}
		e.UI.Warn(i18n.Tf("请输入 0 到 %d 之间的数字编号。", "Please enter a number between 0 and %d.", maxChoice))
	}
	return 0, false
}

func (e *Engine) resolveCLIAgentOrPrompt(flagVal string, silentJSON bool) (string, bool, error) {
	if explicit := launch.ResolveExplicitAgent(flagVal); explicit != "" {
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
		if idx, eof := e.promptLoginChoice(i18n.Tf("请输入数字编号（0-%d）：", "Enter option number (0-%d): ", len(all)), len(all)); !eof && idx > 0 {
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

// RunOfficialLogin orchestrates official OAuth login across netprobe, cfgflow, and launch
// while keeping each sibling subpackage strictly decoupled.
func (e *Engine) RunOfficialLogin(ctx context.Context, opts OfficialLoginOptions) (*OfficialLoginResult, error) {
	if err := e.ensureDefaults(); err != nil {
		return nil, err
	}
	adapter, err := e.lookupAgent(opts.AgentID)
	if err != nil {
		return nil, err
	}
	meta, targetOS := adapter.Meta(), e.resolvedTargetOS()
	recipe, _ := catalog.GetTargetRecipe(meta.ID)
	devAuth := opts.DeviceAuth && recipe.SupportsDevAuth
	launcher := e.launchRunner()
	det := launcher.DetectAgentForWorkspace(ctx, adapter)
	useDesktop := meta.Kind == catalog.TargetKindApp && (strings.EqualFold(targetOS, "windows") || strings.EqualFold(targetOS, "darwin")) && !devAuth

	args := []string{"login"}
	if meta.ID == catalog.ComponentClaudeCLI {
		args = []string{"auth", "login"}
	} else if meta.ID == catalog.ComponentAntigravityCLI || useDesktop {
		args = nil
	} else if devAuth {
		args = append(args, "--device-auth")
	}
	if !opts.PrepareOnly && (det == nil || !det.Installed) {
		return nil, &ui.UserError{
			Title: i18n.Tf("尚未安装 %s", "%s is not installed", meta.DisplayName),
			Cause: i18n.Tf("未在本机检测到已安装的 %s，无法执行官方账号登录。", "Could not find `%s` on this machine to run official login.", meta.DisplayName),
			Fix:   []string{i18n.Tf("请先运行 agent-onboard install --target %s 完成安装。", "Run `agent-onboard install --target %s` first.", meta.ID)},
		}
	}
	if !opts.PrepareOnly && useDesktop && e.IsDesktopAppRunning(ctx, meta.ID) {
		quitFix := i18n.Tf("请先完全退出 %s（含系统托盘图标），然后再点击「官方账号登录」。", "Quit %s completely (including its system tray icon), then click 'Official Login' again.", meta.DisplayName)
		if strings.EqualFold(targetOS, "darwin") {
			quitFix = i18n.Tf("请先切换到 %s 并按 ⌘Q 完全退出（确认程序坞无运行小圆点），然后再重试官方账号登录。", "Quit %s completely with ⌘Q (no running dot in Dock), then retry official login.", meta.DisplayName)
		}
		return nil, &ui.UserError{
			Title: i18n.Tf("检测到 %s 正在运行，请先退出后再登录官方账号", "%s is currently running; quit it before signing in with an official account", meta.DisplayName),
			Cause: i18n.Tf("%s 正在使用旧会话运行，直接切换登录不会自动刷新已打开的窗口。", "%s is running with an existing session and will not reload into the sign-in screen automatically.", meta.DisplayName),
			Fix:   []string{quitFix},
		}
	}

	res := &OfficialLoginResult{AgentID: meta.ID}
	e.appendOfficialLoginRegistryWarnings(adapter, res, useDesktop)

	// Stage 1: pure in-memory 3.5s network/geo gate (netprobe).
	if !opts.PrepareOnly && !opts.SkipNetworkProbe {
		if gateErr := e.netprobeRunner().CheckOfficialLoginGate(ctx, authScopeForAdapter(adapter)); gateErr != nil {
			return nil, gateErr
		}
	}

	// Stage 2: strictly offline vault snapshot, conflict cleanup & onboarding presets (cfgflow).
	cfg := e.cfgflowRunner()
	wsDir, _, _ := launcher.ResolveEffectiveWorkspaceDir()
	prepRes, err := cfg.PrepareOfficialLoginWithWorkspace(adapter, wsDir)
	if err != nil {
		return nil, err
	}
	res.SavedToVault = prepRes.SavedToVault
	res.CleanedConflict = prepRes.CleanedConflict
	res.Warnings = append(res.Warnings, prepRes.Warnings...)
	for _, w := range prepRes.Warnings {
		if strings.TrimSpace(w) != "" {
			e.UI.Warn(w)
		}
	}
	if !opts.PrepareOnly && (prepRes.CleanedConflict || prepRes.PresetsApplied) {
		e.stopCodexDaemonIfNeeded(ctx, adapter)
	}

	// Stage 3: pure process / desktop app launch (launch).
	var runErr error
	if !opts.PrepareOnly && useDesktop {
		if _, runErr = launcher.LaunchClient(ctx, meta.ID, meta.ID, true); runErr == nil {
			res.LaunchedDesktopApp = true
			e.UI.Info(i18n.T("已打开 Codex App 桌面端，请在窗口中点击「Sign in with ChatGPT」完成官方账号登录。", "Opened Codex App desktop; click 'Sign in with ChatGPT' in the window to complete official login."))
		}
	} else if !opts.PrepareOnly {
		res.Command, res.SpawnedWindow, runErr = launcher.ExecOfficialLogin(ctx, adapter, det, args, opts.SpawnWindow)
	}

	if st, ok := cfg.InspectAuth(adapter); ok {
		res.AuthStatus = st
	}
	if runErr != nil {
		if !opts.PrepareOnly && !opts.SpawnWindow && !useDesktop && (res.CleanedConflict || prepRes.PresetsApplied) && !res.AuthStatus.OAuthPresent && prepRes.Snapshot != nil {
			rollbackErr := cfg.RollbackOfficialLogin(adapter, prepRes.Snapshot)
			if st, ok := cfg.InspectAuth(adapter); ok {
				res.AuthStatus = st
			}
			if rollbackErr != nil {
				return res, &ui.UserError{
					Title: i18n.Tf("%s 官方账号登录未完成", "%s official login did not complete", meta.DisplayName),
					Cause: i18n.T("登录进程失败，自动恢复登录前配置也未完成。", "The login process failed and the previous configuration could not be fully restored."),
					Fix:   []string{i18n.T("请检查配置文件和写入权限，再确认登录方式。", "Check the configuration files and write permissions, then verify your sign-in method.")},
					Err:   errors.Join(runErr, rollbackErr),
				}
			}
			if res.CleanedConflict {
				return res, &ui.UserError{
					Title: i18n.Tf("%s 官方账号登录未完成", "%s official login did not complete", meta.DisplayName),
					Cause: i18n.T("官方登录进程已中断或失败，已自动恢复登录前的 API Key / Base URL 配置。", "The official login process was interrupted or failed; your previous API Key / Base URL configuration has been restored automatically."),
					Fix:   []string{i18n.T("请检查网络与代理出口（建议使用 US/JP/SG 节点）后重试。", "Check your network or proxy exit region (US/JP/SG recommended) and try again.")},
					Err:   runErr,
				}
			}
		}
		return res, runErr
	}
	if !opts.PrepareOnly && !opts.SpawnWindow && !useDesktop && res.AuthStatus.State == config.CredOfficialOAuth {
		e.UI.OK(i18n.Tf("%s 官方账号 OAuth 登录已就绪。", "%s official OAuth login is ready.", meta.DisplayName))
	}
	return res, nil
}

func (e *Engine) appendOfficialLoginRegistryWarnings(adapter agent.Adapter, res *OfficialLoginResult, useDesktop bool) {
	auditFn := detect.RunEnvAudit
	if e.EnvAuditFn != nil {
		auditFn = e.EnvAuditFn
	} else if e.DetectOpts != nil && e.DetectOpts.EnvAuditFn != nil {
		auditFn = e.DetectOpts.EnvAuditFn
	}
	if names, cmds, adminHint := inspect.FormatRegistryConflicts(inspect.FilterRegistryConflicts(auditFn(e.AppHome, "").RegistryEnvConflicts, adapter.Meta().ConflictEnvVars)); names != "" {
		var msg string
		if useDesktop {
			msg = i18n.Tf(
				"检测到注册表残留冲突环境变量（%s），桌面商店应用启动时无法临时屏蔽注册表环境变量，请先手动清理%s并重新打开应用：%s",
				"Persistent registry env vars detected (%s); Windows Store desktop apps cannot mask registry env vars on launch. Please remove them manually%s and reopen the app: %s",
				names, adminHint, cmds,
			)
		} else {
			msg = i18n.Tf("检测到注册表残留冲突环境变量（%s），本次登录已临时屏蔽；建议手动清理%s：%s", "Persistent registry env vars detected (%s); temporarily masked for this login. To remove%s: %s", names, adminHint, cmds)
		}
		res.Warnings = append(res.Warnings, msg)
		e.UI.Warn(msg)
	}
}

func (e *Engine) RunLoginCLI(ctx context.Context, opts OfficialLoginOptions) error {
	_, _, err := e.RunLoginCLIFromMenu(ctx, opts)
	return err
}

func (e *Engine) RunLoginCLIFromMenu(ctx context.Context, opts OfficialLoginOptions) (acted bool, eof bool, err error) {
	if err := e.ensureDefaults(); err != nil {
		return false, false, err
	}
	targetID, ok, err := e.resolveCLIAgentOrPrompt(opts.AgentID, false)
	if err != nil {
		return true, false, err
	}
	if !ok {
		return false, false, nil
	}
	opts.AgentID, opts.SpawnWindow = targetID, false
	if opts.DeviceAuth {
		if recipe, ok := catalog.GetTargetRecipe(targetID); ok && !recipe.SupportsDevAuth {
			return true, false, &ui.UserError{
				Title: i18n.T("当前目标不支持 --device-auth 设备码登录", "Current target does not support --device-auth login"),
				Cause: i18n.T("--device-auth 仅支持 Codex CLI，当前选中的客户端不提供设备码登录流程。", "--device-auth is only supported for Codex CLI."),
				Fix:   []string{i18n.T("请去掉 --device-auth 参数重试，或改用 --target codex-cli。", "Retry without --device-auth, or use --target codex-cli.")},
			}
		}
	}

	if !opts.PrepareOnly && !opts.Relogin && !opts.DeviceAuth {
		if adapter, aErr := e.lookupAgent(targetID); aErr == nil && adapter != nil {
			if st, ok := e.cfgflowRunner().InspectAuth(adapter); ok && st.OAuthPresent {
				if st.State == config.CredOfficialOAuth {
					e.UI.OK(i18n.Tf("%s 当前已处于官方账号登录状态（如需重新登录或切换账号，请附加 --relogin）。", "%s is already signed in with an official account (pass --relogin to sign in again).", adapter.Meta().DisplayName))
					return true, false, nil
				}
				swRes, swErr := e.ActivateOfficialAuth(ctx, targetID)
				if swErr != nil {
					return true, false, swErr
				}
				if swRes != nil {
					for _, w := range swRes.Warnings {
						if strings.TrimSpace(w) != "" {
							e.UI.Warn(w)
						}
					}
				}
				if swRes != nil && swRes.AuthStatus.State == config.CredConflict {
					reason := strings.TrimSpace(swRes.AuthStatus.ConflictReason)
					if reason == "" {
						reason = i18n.T("本地配置文件冲突已清理，但仍存在环境变量冲突，请手动清理后重试。", "Local file conflicts were cleaned, but conflicting environment variables remain; please remove them manually.")
					}
					e.UI.Warn(reason)
					return true, false, nil
				}
				e.UI.OK(i18n.Tf("已自动保存原 API Key 并秒切至本地 %s 官方账号（如需重新登录，请运行 agent-onboard login --agent %s --relogin）。", "Saved your API Key and switched to the local %s official account (run `agent-onboard login --agent %s --relogin` to sign in again).", adapter.Meta().DisplayName, adapter.Meta().ID))
				return true, false, nil
			}
		}
	}

	if !e.UI.IsTTY() && !opts.PrepareOnly && e.LoginExecFn == nil {
		return true, false, &ui.UserError{
			Title: i18n.T("非交互终端无法直接执行官方 OAuth 登录", "Cannot run interactive official OAuth login in a non-interactive terminal"),
			Cause: i18n.T("官方账号登录需要交互式终端或浏览器回调，当前标准输入并非交互式终端（TTY）。", "Official login requires an interactive terminal or browser callback, but stdin is not a TTY."),
			Fix:   []string{i18n.T("请在交互式终端中运行 `agent-onboard login`，或在自动化脚本中使用 `--prepare-only` 仅清理冲突配置。", "Run `agent-onboard login` in an interactive terminal, or pass `--prepare-only` in automation to only clear conflicting configs.")},
		}
	}
	if e.UI.IsTTY() && !opts.DeviceAuth && !opts.PrepareOnly && targetID == catalog.ComponentCodexCLI {
		e.UI.Println(i18n.T("\n请选择 Codex 登录方式：[1] 浏览器授权（默认）   [2] 设备码 (--device-auth)   [0] 取消", "\nSelect Codex login mode: [1] Browser OAuth (default)   [2] Device Auth (--device-auth)   [0] Cancel"))
		raw, pErr := e.UI.PromptLine(i18n.T("请输入选项（回车默认 1）：", "Enter choice (Enter for 1): "))
		if pErr != nil {
			return false, true, nil
		}
		if strings.TrimSpace(raw) == "0" {
			return false, false, nil
		}
		opts.DeviceAuth = strings.TrimSpace(raw) == "2"
	}
	res, err := e.RunOfficialLogin(ctx, opts)
	if err == nil && opts.PrepareOnly && res != nil {
		if res.CleanedConflict {
			e.UI.OK(i18n.T("已清理冲突的第三方 API Key/BaseURL 配置。", "Cleared conflicting third-party API Key/BaseURL settings."))
		} else {
			e.UI.OK(i18n.T("未检测到冲突的第三方密钥配置，已就绪。", "No conflicting third-party key settings detected; ready."))
		}
	}
	return true, false, err
}
