package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// EngineRunner is the narrow command execution boundary between CLI parsing and Engine flows.
type EngineRunner interface {
	RunDefault(ctx context.Context) error
	RunOnboarding(ctx context.Context, opts engine.ConfigureOptions) error
	RunDoctor(ctx context.Context, opts engine.DoctorOptions) error
	RunInstall(ctx context.Context, opts engine.InstallOptions) error
	RunConfigure(ctx context.Context, opts engine.ConfigureOptions) error
	RunVerify(ctx context.Context, opts engine.VerifyOptions) error
	RunWorkspace(ctx context.Context, agentID, clientID string) error
	RunUninstall(ctx context.Context, opts engine.UninstallOptions) error
	RunUpdate(ctx context.Context, opts engine.UpdateOptions) error
	RunNetwork(ctx context.Context, opts engine.NetworkCLIOptions) error
	RunLogin(ctx context.Context, opts engine.OfficialLoginOptions) error
}

type engineRunnerAdapter struct {
	eng *engine.Engine
}

func (r engineRunnerAdapter) RunDefault(ctx context.Context) error {
	return r.eng.RunDefault(ctx)
}

func (r engineRunnerAdapter) RunOnboarding(ctx context.Context, opts engine.ConfigureOptions) error {
	return r.eng.RunOnboarding(ctx, opts)
}

func (r engineRunnerAdapter) RunDoctor(ctx context.Context, opts engine.DoctorOptions) error {
	_, err := r.eng.RunDoctorWithOptions(ctx, opts)
	return err
}

func (r engineRunnerAdapter) RunInstall(ctx context.Context, opts engine.InstallOptions) error {
	_, err := r.eng.RunInstallWithOptions(ctx, opts)
	return err
}

func (r engineRunnerAdapter) RunConfigure(ctx context.Context, opts engine.ConfigureOptions) error {
	return r.eng.RunConfigure(ctx, opts)
}

func (r engineRunnerAdapter) RunVerify(ctx context.Context, opts engine.VerifyOptions) error {
	return r.eng.RunVerifyWithOptions(ctx, opts)
}

func (r engineRunnerAdapter) RunWorkspace(ctx context.Context, agentID, clientID string) error {
	target, err := r.eng.LaunchClient(ctx, agentID, clientID)
	if err != nil {
		return err
	}
	if r.eng.UI != nil {
		if strings.TrimSpace(clientID) != "" && !strings.EqualFold(strings.TrimSpace(clientID), strings.TrimSpace(agentID)) {
			r.eng.UI.OK(i18n.Tf("已为你启动客户端：%s", "Launched client: %s", target))
		} else {
			r.eng.UI.OK(i18n.Tf("已为你打开新终端并进入工作目录：%s", "Opened a new terminal in workspace: %s", target))
		}
		r.eng.UI.SkipExitPause = true
	}
	return nil
}

func (r engineRunnerAdapter) RunUninstall(ctx context.Context, opts engine.UninstallOptions) error {
	return r.eng.RunUninstall(ctx, opts)
}

func (r engineRunnerAdapter) RunUpdate(ctx context.Context, opts engine.UpdateOptions) error {
	return r.eng.RunUpdate(ctx, opts)
}
func (r engineRunnerAdapter) RunNetwork(ctx context.Context, opts engine.NetworkCLIOptions) error {
	return r.eng.RunNetworkCLI(ctx, opts)
}
func (r engineRunnerAdapter) RunLogin(ctx context.Context, opts engine.OfficialLoginOptions) error {
	return r.eng.RunLoginCLI(ctx, opts)
}

// RunInvocation dispatches a pre-parsed Invocation without re-parsing argv.
func (a *App) RunInvocation(ctx context.Context, inv Invocation) error {
	runner, out, ver := a.resolveRuntime()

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
		return runner.RunDefault(ctx)

	case CommandOnboarding:
		if err := a.validateResolvedAgent(inv.Configure.Agent); err != nil {
			return err
		}
		return runner.RunOnboarding(ctx, inv.Configure)

	case CommandDoctor:
		if strings.TrimSpace(inv.Doctor.Agent) != "" {
			if err := a.validateExplicitAgent(inv.Doctor.Agent); err != nil {
				return err
			}
		}
		return runner.RunDoctor(ctx, inv.Doctor)

	case CommandInstall:
		if err := a.validateResolvedAgent(inv.Install.Agent); err != nil {
			return err
		}
		return runner.RunInstall(ctx, inv.Install)

	case CommandConfigure:
		if err := a.validateResolvedAgent(inv.Configure.Agent); err != nil {
			return err
		}
		return runner.RunConfigure(ctx, inv.Configure)

	case CommandVerify:
		if err := a.validateResolvedAgent(inv.Verify.Agent); err != nil {
			return err
		}
		return runner.RunVerify(ctx, inv.Verify)

	case CommandWorkspace:
		if err := a.validateResolvedAgent(inv.Agent); err != nil {
			return err
		}
		return runner.RunWorkspace(ctx, inv.Agent, inv.WorkspaceClient)

	case CommandUninstall:
		if !inv.Uninstall.All && strings.TrimSpace(inv.Uninstall.Target) == "" {
			if err := a.validateResolvedAgent(inv.Uninstall.Agent); err != nil {
				return err
			}
		}
		return runner.RunUninstall(ctx, inv.Uninstall)

	case CommandUpdate:
		return runner.RunUpdate(ctx, inv.Update)

	case CommandNetwork:
		if err := a.validateResolvedAgent(inv.Network.Agent, true); err != nil {
			return err
		}
		return runner.RunNetwork(ctx, inv.Network)

	case CommandLogin:
		if err := a.validateResolvedAgent(inv.Login.AgentID, true); err != nil {
			return err
		}
		return runner.RunLogin(ctx, inv.Login)

	case CommandGUI:
		if a.GUILauncher == nil {
			return errors.New(i18n.T("当前版本未启用图形界面工作台，请使用命令行模式（agent-onboard --cli）。", "The GUI workbench is not enabled in this build. Please use CLI mode (agent-onboard --cli)."))
		}
		if a.Engine == nil {
			a.Engine = &engine.Engine{}
		}
		if a.Engine.UI == nil {
			a.Engine.UI = ui.NewPrinter(nil, nil, nil)
		}
		return a.GUILauncher(ctx, a.Engine)

	default:
		return runner.RunDefault(ctx)
	}
}

func (a *App) resolveRuntime() (runner EngineRunner, out io.Writer, ver string) {
	if a.Runner != nil {
		out = a.Out
		if out == nil && a.Engine != nil && a.Engine.UI != nil {
			out = a.Engine.UI.Out
		}
		if out == nil {
			out = io.Discard
		}
		if a.Engine != nil {
			ver = a.Engine.Version
		}
		return a.Runner, out, ver
	}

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
	return engineRunnerAdapter{eng: a.Engine}, out, a.Engine.Version
}

func (a *App) validateResolvedAgent(flagVal string, allowCompanion ...bool) error {
	candidate := strings.TrimSpace(flagVal)
	if candidate == "" {
		candidate = strings.TrimSpace(os.Getenv("AGENT_ONBOARD_AGENT"))
	}
	if candidate == "" {
		return nil
	}
	return a.validateExplicitAgent(candidate, allowCompanion...)
}

func (a *App) validateExplicitAgent(candidate string, allowCompanion ...bool) error {
	norm := strings.ToLower(strings.TrimSpace(candidate))
	if norm == "" || a.Engine == nil || a.Engine.Registry == nil {
		return nil
	}
	if _, ok := a.Engine.Registry.Get(norm); ok {
		return nil
	}
	if len(allowCompanion) > 0 && allowCompanion[0] {
		for _, ad := range a.Engine.Registry.List() {
			if c := ad.Meta().Companion; c != nil && strings.EqualFold(c.ID, norm) {
				return nil
			}
		}
	}
	supportedIDs := a.Engine.Registry.IDs()
	return &ui.UserError{
		Title: i18n.T("不支持的 AI 助手（未知参数值已隐藏）", "Unsupported AI assistant (unknown value hidden)"),
		Cause: i18n.Tf("当前支持的助手为：%s。", "Currently supported assistants: %s.", strings.Join(supportedIDs, i18n.T("、", ", "))),
		Fix: []string{
			i18n.Tf("请使用 --agent 指定目标助手（可选：%s）。", "Use --agent to specify a target assistant (options: %s).", strings.Join(supportedIDs, " / ")),
			i18n.T("运行 agent-onboard --help 查看完整用法。", "Run agent-onboard --help to see full usage."),
		},
	}
}
