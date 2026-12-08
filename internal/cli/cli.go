package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"runtime"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// App wraps CLI parsing and dispatches into Engine.
type App struct {
	Engine *engine.Engine
	Commit string
	Date   string
}

// ExtractLeadingAgentFlag extracts a leading --agent <id> or --agent=<id>
// (also accepting single-dash -agent) placed before any subcommand.
// It is shared between cmd/agent-onboard/main.go (for JSON/bundle/diag-log detection)
// and internal/cli/cli.go so pre-subcommand and post-subcommand --agent behave identically.
func ExtractLeadingAgentFlag(args []string) (agentID string, rest []string, err error) {
	i := 0
	for i < len(args) {
		a := strings.TrimSpace(args[i])
		lower := strings.ToLower(a)
		switch {
		case lower == "--agent" || lower == "-agent":
			if i+1 >= len(args) {
				return "", nil, errors.New("--agent 缺少目标助手名称（例如 --agent codex 或 --agent claude）")
			}
			val := strings.TrimSpace(args[i+1])
			if val == "" || strings.HasPrefix(val, "-") {
				return "", nil, errors.New("--agent 缺少目标助手名称（例如 --agent codex 或 --agent claude）")
			}
			if agentID != "" && !strings.EqualFold(agentID, val) {
				return "", nil, fmt.Errorf("重复指定了不同的 --agent 参数：%q 与 %q", agentID, val)
			}
			agentID = strings.ToLower(val)
			i += 2
		case strings.HasPrefix(lower, "--agent=") || strings.HasPrefix(lower, "-agent="):
			idx := strings.IndexByte(a, '=')
			val := strings.TrimSpace(a[idx+1:])
			if val == "" {
				return "", nil, errors.New("--agent 缺少目标助手名称（例如 --agent=codex 或 --agent=claude）")
			}
			if agentID != "" && !strings.EqualFold(agentID, val) {
				return "", nil, fmt.Errorf("重复指定了不同的 --agent 参数：%q 与 %q", agentID, val)
			}
			agentID = strings.ToLower(val)
			i++
		default:
			return agentID, args[i:], nil
		}
	}
	return agentID, nil, nil
}

func mergeAgentFlag(cmd, leading, trailing string) (string, error) {
	l := strings.ToLower(strings.TrimSpace(leading))
	t := strings.ToLower(strings.TrimSpace(trailing))
	if l != "" && t != "" && l != t {
		return "", flagError(cmd, fmt.Errorf("重复指定了不同的 --agent 参数：%q 与 %q", l, t))
	}
	if t != "" {
		return t, nil
	}
	return l, nil
}

// Run parses args strictly (zero-cobra, stdlib flag) and executes the requested command.
func (a *App) Run(ctx context.Context, args []string) error {
	if a.Engine == nil {
		a.Engine = &engine.Engine{}
	}
	if a.Engine.UI == nil {
		a.Engine.UI = ui.NewPrinter(nil, nil, nil)
	}

	// Reject plaintext API key flags globally so secrets never enter shell history or process lists.
	for _, arg := range args {
		norm := strings.ToLower(strings.TrimSpace(arg))
		if !strings.HasPrefix(norm, "-") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(norm, "-"), "-"), "=")
		if name == "k" || name == "api-key" {
			return &ui.UserError{
				Title: "出于安全红线，禁止通过命令行参数传入 API Key",
				Cause: "命令行参数会被记录在终端历史与系统进程列表中，存在明文泄露风险。",
				Fix: []string{
					"直接运行命令并在交互提示中粘贴（输入过程已自动关闭回显）。",
					"如需脚本无交互运行，请改用环境变量 AGENT_ONBOARD_API_KEY。",
				},
			}
		}
	}

	leadingAgent, rest, err := ExtractLeadingAgentFlag(args)
	if err != nil {
		return flagError("agent-onboard", err)
	}

	if len(rest) == 0 {
		if leadingAgent != "" {
			return a.Engine.RunOnboarding(ctx, engine.ConfigureOptions{Agent: leadingAgent})
		}
		return a.Engine.RunDefault(ctx)
	}

	first := rest[0]
	switch first {
	case "-h", "--help", "help":
		a.printHelp(a.Engine.UI.Out)
		return nil
	case "-v", "-V", "--version", "version":
		a.printVersion(a.Engine.UI.Out)
		return nil
	case "doctor":
		opts, showHelp, err := parseDoctorFlags(rest[1:])
		if err != nil {
			return err
		}
		if showHelp {
			fmt.Fprintln(a.Engine.UI.Out, `用法：agent-onboard doctor [选项]

只读检查系统版本、架构、系统代理、环境健康度、系统时间、磁盘空间、国内镜像连通性、Node.js 以及已支持 AI 助手（Codex CLI/App、Claude Code）状态，不修改任何文件。

选项：
  --agent <名称>          仅诊断指定助手（不填则诊断全部已支持助手）
  --json                  以机器可读的 JSON 格式输出诊断报告（不输出额外提示文本）
  --bundle                导出脱敏诊断包 ZIP 到桌面（不含 API Key 与敏感配置）
  --bundle-out <路径>     指定脱敏诊断包 ZIP 的输出文件或目录路径（自动启用 --bundle）`)
			return nil
		}
		opts.Agent, err = mergeAgentFlag("doctor", leadingAgent, opts.Agent)
		if err != nil {
			return err
		}
		_, err = a.Engine.RunDoctorWithOptions(ctx, opts)
		return err
	case "install":
		opts, showHelp, err := parseInstallFlags(rest[1:])
		if err != nil {
			return err
		}
		if showHelp {
			fmt.Fprintln(a.Engine.UI.Out, `用法：agent-onboard install [选项]

自动从国内镜像安装便携版 Node.js LTS（如缺失或 <18）与指定 AI 助手 CLI，仅修改当前用户级目录与 PATH。

选项：
  --agent <名称>       指定目标助手：codex（默认）或 claude`)
			return nil
		}
		opts.Agent, err = mergeAgentFlag("install", leadingAgent, opts.Agent)
		if err != nil {
			return err
		}
		_, err = a.Engine.RunInstallWithOptions(ctx, opts)
		return err
	case "configure":
		opts, showHelp, err := parseConfigureFlags("configure", rest[1:])
		if err != nil {
			return err
		}
		if showHelp {
			a.printConfigureHelp(a.Engine.UI.Out)
			return nil
		}
		opts.Agent, err = mergeAgentFlag("configure", leadingAgent, opts.Agent)
		if err != nil {
			return err
		}
		return a.Engine.RunConfigure(ctx, opts)
	case "verify":
		opts, showHelp, err := parseVerifyFlags(rest[1:])
		if err != nil {
			return err
		}
		if showHelp {
			fmt.Fprintln(a.Engine.UI.Out, `用法：agent-onboard verify [选项]

读取当前已保存的助手配置并显式发送一次极小额真实对话探针以验证连通性（会产生极少正常调用费用）。

选项：
  --agent <名称>       指定目标助手：codex（默认）或 claude`)
			return nil
		}
		opts.Agent, err = mergeAgentFlag("verify", leadingAgent, opts.Agent)
		if err != nil {
			return err
		}
		return a.Engine.RunVerifyWithOptions(ctx, opts)
	case "uninstall":
		opts, showHelp, err := parseUninstallFlags(rest[1:])
		if err != nil {
			return err
		}
		if showHelp {
			fmt.Fprintln(a.Engine.UI.Out, `用法：agent-onboard uninstall [选项]

还原首次写入前的配置备份，并清理 agent-onboard 托管的运行环境、助手 CLI 与用户级 PATH。

选项：
  --agent <名称>       仅卸载指定助手（codex / claude；共享 Node 仍有引用时自动保留）
  --all                还原并彻底卸载本机所有已托管助手、运行环境与工具本体
  --yes                跳过交互确认
  --force              忽略防篡改检查，强制还原备份配置`)
			return nil
		}
		opts.Agent, err = mergeAgentFlag("uninstall", leadingAgent, opts.Agent)
		if err != nil {
			return err
		}
		return a.Engine.RunUninstall(ctx, opts)
	case "update":
		opts, showHelp, err := parseUpdateFlags(rest[1:])
		if err != nil {
			return err
		}
		if showHelp {
			fmt.Fprintln(a.Engine.UI.Out, `用法：agent-onboard update [选项]

检查并更新 agent-onboard 本体（下载前强制验证 SHA-256）。

选项：
  --check             仅检查是否有新版本，不下载替换
  --manifest <URL>    指定自定义更新清单地址`)
			return nil
		}
		if leadingAgent != "" {
			return flagError("update", errors.New("update 命令不支持 --agent 参数"))
		}
		return a.Engine.RunUpdate(ctx, opts)
	default:
		if strings.HasPrefix(first, "-") {
			opts, showHelp, err := parseConfigureFlags("agent-onboard", rest)
			if err != nil {
				return err
			}
			if showHelp {
				a.printHelp(a.Engine.UI.Out)
				return nil
			}
			opts.Agent, err = mergeAgentFlag("agent-onboard", leadingAgent, opts.Agent)
			if err != nil {
				return err
			}
			if opts.Restore {
				return a.Engine.RunConfigure(ctx, opts)
			}
			return a.Engine.RunOnboarding(ctx, opts)
		}
		return &ui.UserError{
			Title: fmt.Sprintf("未知子命令：%s", first),
			Cause: "请检查命令拼写。",
			Fix:   []string{"运行 agent-onboard --help 查看所有可用命令。"},
		}
	}
}

func (a *App) printVersion(w io.Writer) {
	ver := a.Engine.Version
	if ver == "" {
		ver = "0.1.0-dev"
	}
	extra := ""
	if a.Commit != "" && a.Commit != "none" {
		extra = " commit=" + a.Commit
	}
	if a.Date != "" && a.Date != "unknown" {
		extra += " date=" + a.Date
	}
	fmt.Fprintf(w, "agent-onboard %s (%s/%s)%s\n", ver, runtime.GOOS, runtime.GOARCH, extra)
}

func (a *App) printHelp(w io.Writer) {
	fmt.Fprintln(w, `agent-onboard — AI 编程助手一键安装与配置工具（开源 · 免管理员 · 国内镜像直连）

用法：
  agent-onboard                  默认一键上手（体检 → 装运行环境与所选助手 → 配 Key）
  agent-onboard verify           发一条极小消息实测对话是否通畅（会产生极少正常费用）
  agent-onboard configure        重新修改接口地址、API Key 或默认模型
  agent-onboard uninstall        还原配置备份，并彻底卸载本工具安装的环境
  agent-onboard doctor           只读环境体检（支持 --json 与 --bundle 导出脱敏诊断包）
  agent-onboard install          仅安装便携版 Node.js 与指定 AI 助手 CLI
  agent-onboard update           检查并更新 agent-onboard 到最新版本
  agent-onboard version          显示版本号

常用选项：
  --agent <名称>                 指定目标助手：codex（默认）或 claude
  --base-url <URL>               提前指定 API 接口地址
  --model <ID>                   手动指定默认模型（不填则自动挑选）
  -h, --help                     显示本帮助信息
  -v, --version                  显示版本号

提示：运行 "agent-onboard <子命令> --help" 可查看该子命令的详细选项。
安全：API Key 仅保存在本机对应助手配置目录，支持交互隐藏输入或环境变量 AGENT_ONBOARD_API_KEY。`)
}

func (a *App) printConfigureHelp(w io.Writer) {
	fmt.Fprintln(w, `用法：agent-onboard configure [选项]

配置或还原指定 AI 助手的接入参数（写前自动备份原配置）。

选项：
  --agent <名称>       指定目标助手：codex（默认）或 claude
  --base-url <URL>     指定 API 接口地址
  --model <ID>         手动覆盖自动选择的默认模型
  --restore            还原首次写入前的配置备份
  --force              配合 --restore 使用，忽略手动修改校验强制还原
  --yes                跳过交互确认（脚本无交互运行时必需）`)
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func parseInstallFlags(args []string) (engine.InstallOptions, bool, error) {
	fs := newFlagSet("install")
	var (
		opts engine.InstallOptions
		help bool
	)
	fs.StringVar(&opts.Agent, "agent", "", "")
	fs.BoolVar(&help, "h", false, "")
	fs.BoolVar(&help, "help", false, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, true, nil
		}
		return opts, false, flagError("install", err)
	}
	if help {
		return opts, true, nil
	}
	if fs.NArg() > 0 {
		return opts, false, &ui.UserError{
			Title: fmt.Sprintf("命令 install 不接受多余参数：%s", strings.Join(fs.Args(), " ")),
			Cause: "参数数量超出预期。",
			Fix:   []string{"运行 agent-onboard --help 查看正确用法。"},
		}
	}
	return opts, false, nil
}

func parseVerifyFlags(args []string) (engine.VerifyOptions, bool, error) {
	fs := newFlagSet("verify")
	var (
		opts engine.VerifyOptions
		help bool
	)
	fs.StringVar(&opts.Agent, "agent", "", "")
	fs.BoolVar(&help, "h", false, "")
	fs.BoolVar(&help, "help", false, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, true, nil
		}
		return opts, false, flagError("verify", err)
	}
	if help {
		return opts, true, nil
	}
	if fs.NArg() > 0 {
		return opts, false, &ui.UserError{
			Title: fmt.Sprintf("命令 verify 不接受多余参数：%s", strings.Join(fs.Args(), " ")),
			Cause: "参数数量超出预期。",
			Fix:   []string{"运行 agent-onboard --help 查看正确用法。"},
		}
	}
	return opts, false, nil
}

func parseDoctorFlags(args []string) (engine.DoctorOptions, bool, error) {
	fs := newFlagSet("doctor")
	var (
		opts engine.DoctorOptions
		help bool
	)
	fs.StringVar(&opts.Agent, "agent", "", "")
	fs.BoolVar(&opts.JSON, "json", false, "")
	fs.BoolVar(&opts.Bundle, "bundle", false, "")
	fs.StringVar(&opts.BundleOut, "bundle-out", "", "")
	fs.BoolVar(&help, "h", false, "")
	fs.BoolVar(&help, "help", false, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, true, nil
		}
		return opts, false, flagError("doctor", err)
	}
	if help {
		return opts, true, nil
	}
	if fs.NArg() > 0 {
		return opts, false, &ui.UserError{
			Title: fmt.Sprintf("命令 doctor 不接受多余参数：%s", strings.Join(fs.Args(), " ")),
			Cause: "参数数量超出预期。",
			Fix:   []string{"运行 agent-onboard doctor --help 查看正确用法。"},
		}
	}
	opts.BundleOut = strings.TrimSpace(opts.BundleOut)
	if opts.BundleOut != "" {
		opts.Bundle = true
	}
	return opts, false, nil
}

func parseConfigureFlags(name string, args []string) (engine.ConfigureOptions, bool, error) {
	fs := newFlagSet(name)
	var (
		opts engine.ConfigureOptions
		help bool
	)
	fs.StringVar(&opts.Agent, "agent", "", "")
	fs.StringVar(&opts.BaseURL, "base-url", "", "")
	fs.StringVar(&opts.Model, "model", "", "")
	fs.BoolVar(&opts.Yes, "yes", false, "")
	fs.BoolVar(&opts.Restore, "restore", false, "")
	fs.BoolVar(&opts.Force, "force", false, "")
	fs.BoolVar(&help, "h", false, "")
	fs.BoolVar(&help, "help", false, "")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, true, nil
		}
		return opts, false, flagError(name, err)
	}
	if help {
		return opts, true, nil
	}
	if fs.NArg() > 0 {
		return opts, false, &ui.UserError{
			Title: fmt.Sprintf("检测到未知参数：%s", strings.Join(fs.Args(), " ")),
			Cause: "参数格式不被识别。",
			Fix:   []string{"运行 agent-onboard --help 查看支持的参数列表。"},
		}
	}
	return opts, false, nil
}

func parseUninstallFlags(args []string) (engine.UninstallOptions, bool, error) {
	fs := newFlagSet("uninstall")
	var (
		opts engine.UninstallOptions
		help bool
	)
	fs.StringVar(&opts.Agent, "agent", "", "")
	fs.BoolVar(&opts.All, "all", false, "")
	fs.BoolVar(&opts.Yes, "yes", false, "")
	fs.BoolVar(&opts.Force, "force", false, "")
	fs.BoolVar(&help, "h", false, "")
	fs.BoolVar(&help, "help", false, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, true, nil
		}
		return opts, false, flagError("uninstall", err)
	}
	if help {
		return opts, true, nil
	}
	if fs.NArg() > 0 {
		return opts, false, flagError("uninstall", fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " ")))
	}
	return opts, false, nil
}

func parseUpdateFlags(args []string) (engine.UpdateOptions, bool, error) {
	fs := newFlagSet("update")
	var (
		opts engine.UpdateOptions
		help bool
	)
	fs.BoolVar(&opts.CheckOnly, "check", false, "")
	fs.StringVar(&opts.ManifestURL, "manifest", "", "")
	fs.BoolVar(&help, "h", false, "")
	fs.BoolVar(&help, "help", false, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, true, nil
		}
		return opts, false, flagError("update", err)
	}
	if help {
		return opts, true, nil
	}
	if fs.NArg() > 0 {
		return opts, false, flagError("update", fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " ")))
	}
	return opts, false, nil
}

func flagError(cmd string, err error) error {
	return &ui.UserError{
		Title: fmt.Sprintf("命令 %s 参数错误", cmd),
		Cause: err.Error(),
		Fix:   []string{"运行 agent-onboard --help 查看正确参数用法。"},
		Err:   err,
	}
}
