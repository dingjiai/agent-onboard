package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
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
		if err == nil {
			printPostInstallHint(eng, resolveTargetIDOrDefault(inv.Install.Agent))
		}
		return err

	case CommandConfigure:
		if err := a.validateResolvedAgent(inv.Configure.Agent); err != nil {
			return err
		}
		if err := eng.RunConfigure(ctx, inv.Configure); err != nil {
			return err
		}
		printPostConfigureHintIfNeeded(eng, resolveTargetIDOrDefault(inv.Configure.Agent))
		return nil

	case CommandVerify:
		if err := a.validateResolvedAgent(inv.Verify.Agent); err != nil {
			return err
		}
		return eng.RunVerifyWithOptions(ctx, inv.Verify)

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

func resolveTargetIDOrDefault(flagVal string) string {
	candidate := strings.TrimSpace(flagVal)
	if candidate == "" {
		candidate = strings.TrimSpace(os.Getenv("AGENT_ONBOARD_AGENT"))
	}
	if candidate == "" {
		return catalog.ComponentCodexCLI
	}
	return catalog.ResolveAlias(candidate)
}

func effectiveTargetOS(eng *engine.Engine) string {
	if eng != nil && eng.DetectOpts != nil && eng.DetectOpts.OSOverride != nil {
		if goos := strings.ToLower(strings.TrimSpace(eng.DetectOpts.OSOverride.GOOS)); goos != "" {
			return goos
		}
	}
	return runtime.GOOS
}

func cliLookupEnv(eng *engine.Engine, name string) string {
	if eng != nil && eng.LookupEnvFn != nil {
		return strings.TrimSpace(eng.LookupEnvFn(name))
	}
	return strings.TrimSpace(os.Getenv(name))
}

func printPostInstallHint(eng *engine.Engine, targetID string) {
	if eng == nil || eng.UI == nil {
		return
	}
	resolved := catalog.ResolveAlias(targetID)
	recipe, ok := catalog.GetTargetRecipe(resolved)
	if !ok {
		return
	}
	if recipe.Kind == catalog.TargetKindApp {
		eng.UI.Info(i18n.Tf(
			"提示：安装完成后，可从开始菜单直接打开 %s。",
			"Tip: Open %s directly from the Start menu.",
			recipe.DisplayName,
		))
		return
	}
	spec, ok := catalog.GetComponent(recipe.MainComponentID)
	if !ok {
		return
	}
	bin := strings.TrimSpace(spec.BinaryName)
	if bin == "" {
		return
	}
	switch effectiveTargetOS(eng) {
	case "windows":
		eng.UI.Info(i18n.Tf(
			"提示：请新开一个终端窗口刷新 PATH，然后直接运行 %s。",
			"Tip: Open a new terminal window to refresh PATH, then run `%s`.",
			bin,
		))
	case "darwin":
		eng.UI.Info(i18n.Tf(
			"提示：请执行 source ~/.zshrc（或新开终端），然后直接运行 %s。",
			"Tip: Run `source ~/.zshrc` (or open a new terminal), then run `%s`.",
			bin,
		))
	default:
		rcFile := "~/.bashrc"
		if strings.EqualFold(filepath.Base(cliLookupEnv(eng, "SHELL")), "zsh") {
			rcFile = "~/.zshrc"
		}
		eng.UI.Info(i18n.Tf(
			"提示：请执行 source %s（或新开终端），然后直接运行 %s。",
			"Tip: Run `source %s` (or open a new terminal), then run `%s`.",
			rcFile, bin,
		))
	}
	if resolved == catalog.ComponentClaudeCLI {
		printClaudePortableGitBashHintIfNeeded(eng)
	}
}

func printClaudePortableGitBashHintIfNeeded(eng *engine.Engine) {
	if eng == nil || eng.UI == nil || effectiveTargetOS(eng) != "windows" {
		return
	}
	if cliLookupEnv(eng, "CLAUDE_CODE_GIT_BASH_PATH") != "" {
		return
	}
	managedBash := install.GitBashPath(eng.AppHome)
	if managedBash == "" {
		return
	}
	if info, err := os.Stat(managedBash); err != nil || info.IsDir() {
		return
	}
	if hasStandardSystemGitBash(eng) {
		return
	}
	eng.UI.Info(i18n.Tf(
		"提示：当前仅检测到托管便携版 Git Bash；如直接运行 claude 提示找不到 bash，请先在当前终端执行 $env:CLAUDE_CODE_GIT_BASH_PATH = '%s'，或通过 agent-onboard gui 启动（自动注入）。",
		"Tip: Only managed Portable Git Bash was detected; if running `claude` directly cannot find bash, run `$env:CLAUDE_CODE_GIT_BASH_PATH = '%s'` in your terminal or launch via `agent-onboard gui`.",
		managedBash,
	))
}

func hasStandardSystemGitBash(eng *engine.Engine) bool {
	var cands []string
	if pf := cliLookupEnv(eng, "ProgramFiles"); pf != "" {
		cands = append(cands, filepath.Join(pf, "Git", "bin", "bash.exe"), filepath.Join(pf, "Git", "usr", "bin", "bash.exe"))
	}
	if pf86 := cliLookupEnv(eng, "ProgramFiles(x86)"); pf86 != "" {
		cands = append(cands, filepath.Join(pf86, "Git", "bin", "bash.exe"), filepath.Join(pf86, "Git", "usr", "bin", "bash.exe"))
	}
	if localApp := cliLookupEnv(eng, "LOCALAPPDATA"); localApp != "" {
		cands = append(cands, filepath.Join(localApp, "Programs", "Git", "bin", "bash.exe"), filepath.Join(localApp, "Programs", "Git", "usr", "bin", "bash.exe"))
	}
	for _, p := range cands {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func printPostConfigureHintIfNeeded(eng *engine.Engine, agentID string) {
	if eng == nil || eng.UI == nil {
		return
	}
	resolved := catalog.ResolveAlias(agentID)
	if resolved != catalog.ComponentAntigravityCLI {
		return
	}
	adapter, ok := menuRegistry(eng).Get(resolved)
	if !ok {
		return
	}
	st, ok := eng.InspectAuth(adapter)
	if !ok || st.State != config.CredAPIKey {
		return
	}
	if effectiveTargetOS(eng) == "windows" {
		eng.UI.Info(i18n.T(
			"提示：Antigravity CLI（agy）的第三方 API Key 保存在本机 0600 文件中，直接敲 agy 不会自动注入；请通过 agent-onboard gui 启动，或在当前终端手动设置 GEMINI_API_KEY（及 GOOGLE_GEMINI_BASE_URL）后再运行 agy。",
			"Tip: Antigravity CLI (agy) third-party API Key is saved in a local 0600 file and is not auto-injected when running `agy` directly; launch via `agent-onboard gui` or set GEMINI_API_KEY (and GOOGLE_GEMINI_BASE_URL) in your current terminal first.",
		))
		return
	}
	eng.UI.Info(i18n.T(
		"提示：Antigravity CLI（agy）的第三方 API Key 保存在本机 0600 文件中，直接敲 agy 不会自动注入；请在当前终端执行 source ~/.gemini/antigravity-cli/.agent-onboard.env 后再运行 agy。",
		"Tip: Antigravity CLI (agy) third-party API Key is saved in a local 0600 file and is not auto-injected when running `agy` directly; run `source ~/.gemini/antigravity-cli/.agent-onboard.env` in your current terminal before running `agy`.",
	))
}
