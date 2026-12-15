package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// RunInvocation dispatches a pre-parsed Invocation without re-parsing argv.
func (a *App) RunInvocation(ctx context.Context, inv Invocation) error {
	eng, out, ver := a.resolveRuntime()

	if inv.ShowHelp || inv.Command == CommandHelp {
		topic := inv.HelpTopic
		if topic == "" {
			topic = inv.Command
		}
		renderHelp(out, topic)
		return nil
	}

	if inv.ShowVersion || inv.Command == CommandVersion {
		printVersion(out, ver, a.Commit, a.Date)
		return nil
	}

	switch inv.Command {
	case CommandDefault:
		if err := a.validateResolvedAgent(""); err != nil {
			return err
		}
		return RunInteractiveMenu(ctx, eng)

	case CommandDoctor:
		if strings.TrimSpace(inv.Doctor.Agent) != "" {
			if err := a.validateExplicitAgent(inv.Doctor.Agent); err != nil {
				return err
			}
		}
		_, err := eng.RunDoctorWithOptions(ctx, inv.Doctor)
		return err

	case CommandInstall:
		if err := a.validateResolvedAgent(inv.Install.Agent); err != nil {
			return err
		}
		_, err := eng.RunInstallWithOptions(ctx, inv.Install)
		return err

	case CommandConfigure:
		if err := a.validateResolvedAgent(inv.Configure.Agent); err != nil {
			return err
		}
		return eng.RunConfigure(ctx, inv.Configure)

	case CommandVerify:
		if err := a.validateResolvedAgent(inv.Verify.Agent); err != nil {
			return err
		}
		return eng.RunVerifyWithOptions(ctx, inv.Verify)

	case CommandWorkspace:
		if err := a.validateResolvedAgent(inv.Agent); err != nil {
			return err
		}
		target, err := eng.LaunchClient(ctx, inv.Agent, inv.WorkspaceClient)
		if err != nil {
			return err
		}
		if eng.UI != nil {
			if strings.TrimSpace(inv.WorkspaceClient) != "" && !strings.EqualFold(strings.TrimSpace(inv.WorkspaceClient), strings.TrimSpace(inv.Agent)) {
				eng.UI.OK(i18n.Tf("已为你启动客户端：%s", "Launched client: %s", target))
			} else if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
				eng.UI.OK(i18n.Tf("已为你打开新终端并进入工作目录：%s", "Opened a new terminal in workspace: %s", target))
			} else {
				eng.UI.OK(i18n.Tf("已在工作目录运行完成：%s", "Finished session in workspace: %s", target))
			}
			eng.UI.SkipExitPause = true
		}
		return nil

	case CommandUninstall:
		if err := a.validateExplicitAgent(inv.Uninstall.Agent); err != nil {
			return err
		}
		return eng.RunUninstall(ctx, inv.Uninstall)

	case CommandUpdate:
		return eng.RunUpdate(ctx, inv.Update)

	case CommandLogin:
		if err := a.validateResolvedAgent(inv.Login.AgentID); err != nil {
			return err
		}
		return eng.RunLoginCLI(ctx, inv.Login)

	case CommandGUI:
		if a.GUILauncher == nil {
			return errors.New(i18n.T("当前版本未启用图形界面工作台，请使用命令行模式（agent-onboard --cli）。", "The GUI workbench is not enabled in this build. Please use CLI mode (agent-onboard --cli)."))
		}
		return a.GUILauncher(ctx, eng)

	default:
		return RunInteractiveMenu(ctx, eng)
	}
}

func (a *App) resolveRuntime() (eng *engine.Engine, out io.Writer, ver string) {
	if a.Engine == nil {
		a.Engine = &engine.Engine{}
	}
	if a.Engine.UI == nil {
		a.Engine.UI = ui.NewPrinter(nil, nil, nil)
	}
	out = a.Out
	if out == nil {
		out = a.Engine.UI.Out
	}
	return a.Engine, out, a.Engine.Version
}

func (a *App) validateResolvedAgent(flagVal string) error {
	candidate := strings.TrimSpace(flagVal)
	if candidate == "" {
		candidate = strings.TrimSpace(os.Getenv("AGENT_ONBOARD_AGENT"))
	}
	if candidate == "" {
		return nil
	}
	return a.validateExplicitAgent(candidate)
}

func (a *App) validateExplicitAgent(candidate string) error {
	norm := catalog.ResolveAlias(candidate)
	if norm == "" || a.Engine == nil || a.Engine.Registry == nil {
		return nil
	}
	if _, ok := a.Engine.Registry.Get(norm); ok {
		return nil
	}
	supportedIDs := a.Engine.Registry.IDs()
	return &ui.UserError{
		Title: i18n.T("不支持的 AI 助手（未知参数值已隐藏）", "Unsupported AI assistant (unknown value hidden)"),
		Cause: i18n.Tf("当前支持的助手为：%s。", "Currently supported assistants: %s.", strings.Join(supportedIDs, i18n.T("、", ", "))),
		Fix: []string{
			i18n.Tf("请使用 --target 指定目标助手（可选：%s）。", "Use --target to specify a target assistant (options: %s).", strings.Join(supportedIDs, " / ")),
			i18n.T("运行 agent-onboard --help 查看完整用法。", "Run agent-onboard --help to see full usage."),
		},
	}
}
