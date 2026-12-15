package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// CommandKind identifies the resolved CLI subcommand or top-level action.
type CommandKind string

const (
	CommandDefault   CommandKind = "default"
	CommandHelp      CommandKind = "help"
	CommandVersion   CommandKind = "version"
	CommandDoctor    CommandKind = "doctor"
	CommandInstall   CommandKind = "install"
	CommandConfigure CommandKind = "configure"
	CommandVerify    CommandKind = "verify"
	CommandWorkspace CommandKind = "workspace"
	CommandUninstall CommandKind = "uninstall"
	CommandUpdate    CommandKind = "update"
	CommandLogin     CommandKind = "login"
	CommandGUI       CommandKind = "gui"
)

// Invocation is the single-pass parsed representation of CLI arguments.
type Invocation struct {
	Command         CommandKind
	HelpTopic       CommandKind
	Agent           string
	WorkspaceClient string
	ShowHelp        bool
	ShowVersion     bool
	ForceCLI        bool
	JSONMode        bool
	EnableDiagLog   bool
	ShowBundleHint  bool

	Doctor    engine.DoctorOptions
	Install   engine.InstallOptions
	Configure engine.ConfigureOptions
	Verify    engine.VerifyOptions
	Uninstall engine.UninstallOptions
	Update    engine.UpdateOptions
	Login     engine.OfficialLoginOptions
}

type excessArgsStyle int

const (
	excessArgsSubcommand excessArgsStyle = iota
	excessArgsConfigure
	excessArgsFlagError
)

type subcmdSpec struct {
	kind      CommandKind
	helpCmd   CommandKind
	helpTopic CommandKind
	diagOnErr bool
	excess    excessArgsStyle
	noAgent   bool
	bind      func(fs *flag.FlagSet, inv *Invocation)
	finalize  func(inv *Invocation)
	validate  func(inv *Invocation) error
}

var subcmdSpecs = map[string]subcmdSpec{
	"doctor": {
		kind: CommandDoctor, diagOnErr: true, excess: excessArgsSubcommand,
		bind: func(fs *flag.FlagSet, inv *Invocation) {
			fs.BoolVar(&inv.Doctor.JSON, "json", false, "")
			fs.BoolVar(&inv.Doctor.Bundle, "bundle", false, "")
			fs.StringVar(&inv.Doctor.BundleOut, "bundle-out", "", "")
		},
		finalize: func(inv *Invocation) {
			inv.Doctor.Agent = inv.Agent
			inv.Doctor.BundleOut = strings.TrimSpace(inv.Doctor.BundleOut)
			if inv.Doctor.BundleOut != "" {
				inv.Doctor.Bundle = true
			}
			inv.JSONMode = inv.Doctor.JSON
			inv.EnableDiagLog = !inv.Doctor.JSON
			inv.ShowBundleHint = !inv.Doctor.JSON && !inv.Doctor.Bundle
		},
	},
	"install": {
		kind: CommandInstall, diagOnErr: true, excess: excessArgsSubcommand,
		finalize: func(inv *Invocation) { inv.Install.Agent = inv.Agent },
	},
	"configure": {
		kind: CommandConfigure, diagOnErr: true, excess: excessArgsConfigure,
		bind: bindConfigureFlags,
		finalize: func(inv *Invocation) {
			inv.Configure.Agent = inv.Agent
			inv.Configure.AuthMode = strings.ToLower(strings.TrimSpace(inv.Configure.AuthMode))
		},
		validate: func(inv *Invocation) error {
			switch inv.Configure.AuthMode {
			case "", "x_api_key", "bearer":
				return nil
			default:
				return flagError("configure", errors.New(i18n.T("--auth-mode 仅支持 x_api_key 或 bearer", "--auth-mode must be x_api_key or bearer")))
			}
		},
	},
	"verify": {
		kind: CommandVerify, diagOnErr: true, excess: excessArgsSubcommand,
		bind: func(fs *flag.FlagSet, inv *Invocation) {
			fs.StringVar(&inv.Verify.BaseURL, "base-url", "", "")
			fs.StringVar(&inv.Verify.Model, "model", "", "")
			fs.StringVar(&inv.Verify.AuthMode, "auth-mode", "", "")
			fs.BoolVar(&inv.Verify.AllowInsecureHTTP, "allow-insecure-http", false, "")
		},
		finalize: func(inv *Invocation) {
			inv.Verify.Agent = inv.Agent
			inv.Verify.AuthMode = strings.ToLower(strings.TrimSpace(inv.Verify.AuthMode))
		},
		validate: func(inv *Invocation) error {
			switch inv.Verify.AuthMode {
			case "", "x_api_key", "bearer":
				return nil
			default:
				return flagError("verify", errors.New(i18n.T("--auth-mode 仅支持 x_api_key 或 bearer", "--auth-mode must be x_api_key or bearer")))
			}
		},
	},
	"workspace": {
		kind: CommandWorkspace, diagOnErr: true, excess: excessArgsSubcommand,
		bind: func(fs *flag.FlagSet, inv *Invocation) {
			fs.StringVar(&inv.WorkspaceClient, "client", "", "")
		},
		finalize: func(inv *Invocation) {
			inv.WorkspaceClient = strings.ToLower(strings.TrimSpace(inv.WorkspaceClient))
		},
	},
	"uninstall": {
		kind: CommandUninstall, diagOnErr: false, excess: excessArgsFlagError,
		bind: func(fs *flag.FlagSet, inv *Invocation) {
			fs.Func("target", "", func(raw string) error {
				target := strings.ToLower(strings.TrimSpace(raw))
				if target == "" || strings.HasPrefix(target, "-") || (inv.Uninstall.Target != "" && inv.Uninstall.Target != target) {
					return errors.New(i18n.T("请只指定一个 --target <id>", "Specify exactly one --target <id>"))
				}
				inv.Uninstall.Target = target
				return nil
			})
			retired := func(string) error {
				inv.Uninstall.All = true
				return nil
			}
			fs.BoolFunc("all", "", retired)
			fs.BoolFunc("force", "", retired)
			fs.BoolVar(&inv.Uninstall.Yes, "yes", false, "")
		},
		finalize: func(inv *Invocation) {
			inv.Uninstall.Agent = inv.Agent
			inv.EnableDiagLog = false
		},
		validate: func(inv *Invocation) error {
			if inv.Uninstall.Target != "" && inv.Uninstall.Agent != "" {
				return flagError("uninstall", errors.New(i18n.T("--target 与 --agent 不能同时使用", "--target and --agent cannot be combined")))
			}
			return nil
		},
	},
	"update": {
		kind: CommandUpdate, diagOnErr: true, excess: excessArgsFlagError, noAgent: true,
		bind: func(fs *flag.FlagSet, inv *Invocation) {
			fs.BoolVar(&inv.Update.CheckOnly, "check", false, "")
			fs.StringVar(&inv.Update.ManifestURL, "manifest", "", "")
		},
	},
	"login": {
		kind: CommandLogin, diagOnErr: true, excess: excessArgsSubcommand,
		bind: func(fs *flag.FlagSet, inv *Invocation) {
			fs.BoolVar(&inv.Login.DeviceAuth, "device-auth", false, "")
			fs.BoolVar(&inv.Login.PrepareOnly, "prepare-only", false, "")
			fs.BoolVar(&inv.Login.Relogin, "relogin", false, "")
		},
		finalize: func(inv *Invocation) { inv.Login.AgentID = inv.Agent },
		validate: func(inv *Invocation) error {
			resolved := catalog.ResolveAlias(inv.Agent)
			if inv.Login.DeviceAuth && resolved != "" {
				if recipe, ok := catalog.GetTargetRecipe(resolved); ok && !recipe.SupportsDevAuth {
					return flagError("login", errors.New(i18n.T("--device-auth 仅支持 Codex CLI，当前目标不支持设备码登录", "--device-auth is only supported for Codex CLI")))
				}
			}
			return nil
		},
	},
	"gui": {
		kind: CommandGUI, diagOnErr: true, excess: excessArgsFlagError, noAgent: true,
		finalize: func(inv *Invocation) { inv.ShowBundleHint = false },
	},
}

func parseWithSpec(name, leadingAgent, leadingTarget string, flagArgs []string, spec subcmdSpec) (Invocation, error) {
	inv := Invocation{Command: spec.kind, EnableDiagLog: spec.diagOnErr, ShowBundleHint: true}
	var agentFlag agentFlagValue
	showHelp, err := runSubcommandFlagSet(name, flagArgs, spec.excess, func(fs *flag.FlagSet) {
		if !spec.noAgent {
			fs.Var(&agentFlag, "agent", "")
			if name != "uninstall" {
				fs.Var(&agentFlag, "target", "")
			}
		}
		if spec.bind != nil {
			spec.bind(fs, &inv)
		}
	})
	if err != nil {
		return errInvocation(spec.kind, spec.diagOnErr, true), err
	}
	if spec.noAgent && (leadingAgent != "" || leadingTarget != "") {
		return errInvocation(spec.kind, spec.diagOnErr, true), flagError(name, errors.New(i18n.Tf("%s 命令不支持 --agent 参数", "command %s does not support the --agent option", name)))
	}
	if showHelp {
		cmd, topic := spec.helpCmd, spec.helpTopic
		if cmd == "" {
			cmd, topic = spec.kind, spec.kind
		}
		return helpInvocation(cmd, topic), nil
	}
	if !spec.noAgent {
		if name == "uninstall" {
			inv.Agent, err = mergeAgentFlag(name, leadingAgent, agentFlag.val)
			if err != nil {
				return errInvocation(spec.kind, spec.diagOnErr, true), err
			}
			lt := strings.ToLower(strings.TrimSpace(leadingTarget))
			tt := strings.ToLower(strings.TrimSpace(inv.Uninstall.Target))
			if lt != "" && tt != "" && lt != tt {
				return errInvocation(spec.kind, spec.diagOnErr, true), flagError(name, errors.New(i18n.T("重复指定了不同的 --target 参数", "conflicting --target options specified")))
			}
			if tt == "" {
				inv.Uninstall.Target = lt
			}
		} else {
			combinedLeading, mErr := mergeAgentFlag(name, leadingAgent, leadingTarget)
			if mErr != nil {
				return errInvocation(spec.kind, spec.diagOnErr, true), mErr
			}
			inv.Agent, err = mergeAgentFlag(name, combinedLeading, agentFlag.val)
			if err != nil {
				return errInvocation(spec.kind, spec.diagOnErr, true), err
			}
		}
	}
	if spec.finalize != nil {
		spec.finalize(&inv)
	}
	if spec.validate != nil {
		if err := spec.validate(&inv); err != nil {
			return errInvocation(spec.kind, spec.diagOnErr, true), err
		}
	}
	return inv, nil
}

func helpInvocation(cmd, topic CommandKind) Invocation {
	return Invocation{Command: cmd, HelpTopic: topic, ShowHelp: true}
}

func errInvocation(cmd CommandKind, diagLog, bundleHint bool) Invocation {
	return Invocation{Command: cmd, EnableDiagLog: diagLog, ShowBundleHint: bundleHint}
}

// Parse resolves leading `--agent`, security red-line secret flags, top-level help/version
// shortcuts, subcommands, and per-command FlagSets in a single deterministic pass.
func Parse(args []string) (Invocation, error) {
	for _, arg := range args {
		trimmed := strings.TrimSpace(arg)
		if trimmed != "--" && strings.HasPrefix(trimmed, "-") && isForbiddenSecretFlagToken(trimmed) {
			return Invocation{}, newForbiddenSecretFlagError()
		}
	}

	forceCLI := false
	start := 0
	for start < len(args) && strings.TrimSpace(args[start]) == "--cli" {
		forceCLI = true
		start++
	}
	cleanedArgs := args[start:]

	leadingAgent, leadingTarget, rest, err := extractLeadingFlags(cleanedArgs)
	if err != nil {
		inv := errInvocation("", true, true)
		inv.ForceCLI = forceCLI
		return inv, flagError("agent-onboard", err)
	}

	if len(rest) == 0 {
		if leadingAgent != "" || leadingTarget != "" {
			return errInvocation("", true, true), &ui.UserError{
				Title: i18n.T("缺少子命令", "Missing subcommand"),
				Cause: i18n.T("指定 --target / --agent 时需要配合具体子命令（如 install / configure / verify / login / workspace）。", "Specifying --target / --agent requires a subcommand (such as install / configure / verify / login / workspace)."),
				Fix:   []string{i18n.T("运行 agent-onboard --help 查看所有可用子命令。", "Run agent-onboard --help to see all available subcommands.")},
			}
		}
		return Invocation{Command: CommandDefault, ForceCLI: forceCLI, EnableDiagLog: true, ShowBundleHint: true}, nil
	}

	first := strings.TrimSpace(rest[0])
	if isRootSwitchToken(first, "help", "h") {
		if strings.EqualFold(first, "help") && len(rest) > 1 {
			if len(rest) > 2 {
				return errInvocation(CommandHelp, false, false), flagError("help", errors.New(i18n.T("help 命令最多接受一个子命令名称", "help accepts at most one subcommand name")))
			}
			target := strings.ToLower(strings.TrimSpace(rest[1]))
			if spec, ok := subcmdSpecs[target]; ok {
				return helpInvocation(CommandHelp, spec.kind), nil
			}
			return errInvocation(CommandHelp, false, false), &ui.UserError{
				Title: i18n.T("未知的帮助主题", "Unknown help topic"),
				Cause: i18n.Tf("未找到名为 %q 的子命令帮助。", "No help topic found for subcommand %q.", target),
				Fix:   []string{i18n.T("运行 agent-onboard --help 查看所有可用子命令。", "Run agent-onboard --help to see all available subcommands.")},
			}
		}
		return helpInvocation(CommandHelp, CommandDefault), nil
	}
	if isRootSwitchToken(first, "version", "v", "V") {
		if len(rest) > 1 {
			if len(rest) == 2 && isRootSwitchToken(rest[1], "help", "h") {
				return helpInvocation(CommandHelp, CommandDefault), nil
			}
			return errInvocation(CommandVersion, false, false), flagError("version", errors.New(i18n.T("version 命令不接受额外参数", "version does not accept extra arguments")))
		}
		return Invocation{Command: CommandVersion, ShowVersion: true}, nil
	}

	if spec, ok := subcmdSpecs[first]; ok {
		return parseWithSpec(first, leadingAgent, leadingTarget, rest[1:], spec)
	}
	if strings.HasPrefix(first, "-") {
		return errInvocation("", true, true), flagError("agent-onboard", errors.New(i18n.T("顶层命令不接受配置参数，请先指定子命令（如 configure / install / verify）", "root command does not accept subcommand flags; specify a subcommand such as configure, install, or verify")))
	}

	return errInvocation("", true, true), &ui.UserError{
		Title: i18n.T("检测到未知子命令", "Unknown subcommand"),
		Cause: i18n.T("请检查命令拼写（为保护潜在敏感输入，已隐藏原始参数回显）。", "Please check the command spelling (raw arguments are hidden to protect potentially sensitive input)."),
		Fix:   []string{i18n.T("运行 agent-onboard --help 查看所有可用命令。", "Run agent-onboard --help to see all available commands.")},
	}
}

func bindConfigureFlags(fs *flag.FlagSet, inv *Invocation) {
	fs.StringVar(&inv.Configure.BaseURL, "base-url", "", "")
	fs.StringVar(&inv.Configure.Model, "model", "", "")
	fs.StringVar(&inv.Configure.AuthMode, "auth-mode", "", "")
	fs.BoolVar(&inv.Configure.Yes, "yes", false, "")
	fs.BoolVar(&inv.Configure.Restore, "restore", false, "")
	fs.BoolVar(&inv.Configure.Force, "force", false, "")
}

// ExtractLeadingAgentFlag extracts a leading `--agent <id>` or `--target <id>` placed before any subcommand.
func ExtractLeadingAgentFlag(args []string) (agentID string, rest []string, err error) {
	leadingAgent, leadingTarget, rest, err := extractLeadingFlags(args)
	if err != nil {
		return "", nil, err
	}
	if leadingAgent != "" && leadingTarget != "" && leadingAgent != leadingTarget {
		return "", nil, errors.New(i18n.T("重复指定了不同的 --agent 参数", "conflicting --agent options specified"))
	}
	if leadingTarget != "" {
		return leadingTarget, rest, nil
	}
	return leadingAgent, rest, nil
}

func extractLeadingFlags(args []string) (leadingAgent, leadingTarget string, rest []string, err error) {
	var agentVal, targetVal agentFlagValue
	for i := 0; i < len(args); {
		a := strings.TrimSpace(args[i])
		lower := strings.ToLower(a)
		var val string
		var step int
		var isTarget bool
		switch {
		case lower == "--agent" || lower == "-agent":
			if i+1 < len(args) {
				val = args[i+1]
			}
			step = 2
		case strings.HasPrefix(lower, "--agent=") || strings.HasPrefix(lower, "-agent="):
			_, val, _ = strings.Cut(a, "=")
			step = 1
		case lower == "--target" || lower == "-target":
			if i+1 < len(args) {
				val = args[i+1]
			}
			step = 2
			isTarget = true
		case strings.HasPrefix(lower, "--target=") || strings.HasPrefix(lower, "-target="):
			_, val, _ = strings.Cut(a, "=")
			step = 1
			isTarget = true
		default:
			return agentVal.val, targetVal.val, args[i:], nil
		}
		if isTarget {
			if err := targetVal.Set(val); err != nil {
				return "", "", nil, err
			}
		} else {
			if err := agentVal.Set(val); err != nil {
				return "", "", nil, err
			}
		}
		i += step
	}
	return agentVal.val, targetVal.val, nil, nil
}

func mergeAgentFlag(cmd, leading, trailing string) (string, error) {
	l := strings.ToLower(strings.TrimSpace(leading))
	t := strings.ToLower(strings.TrimSpace(trailing))
	if l != "" && t != "" && l != t {
		return "", flagError(cmd, errors.New(i18n.T("重复指定了不同的 --agent 参数", "conflicting --agent options specified")))
	}
	if t != "" {
		return t, nil
	}
	return l, nil
}

type agentFlagValue struct{ val string }

func (a *agentFlagValue) String() string {
	if a == nil {
		return ""
	}
	return a.val
}

func (a *agentFlagValue) Set(raw string) error {
	v := strings.TrimSpace(raw)
	if v == "" || strings.HasPrefix(v, "-") {
		return errors.New(i18n.T("--agent 缺少目标助手名称（例如 --agent codex 或 --agent claude）", "--agent requires a target assistant name (e.g. --agent codex or --agent claude)"))
	}
	norm := strings.ToLower(v)
	if a.val != "" && a.val != norm {
		return errors.New(i18n.T("重复指定了不同的 --agent 参数", "conflicting --agent options specified"))
	}
	a.val = norm
	return nil
}

func runSubcommandFlagSet(name string, args []string, excessStyle excessArgsStyle, register func(fs *flag.FlagSet)) (bool, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var help bool
	if register != nil {
		register(fs)
	}
	fs.BoolVar(&help, "h", false, "")
	fs.BoolVar(&help, "help", false, "")

	if pErr := fs.Parse(args); pErr != nil {
		if errors.Is(pErr, flag.ErrHelp) {
			return true, nil
		}
		return false, flagError(name, sanitizeFlagSetError(pErr))
	}
	if help {
		return true, nil
	}
	if fs.NArg() > 0 {
		return false, newExcessPositionalArgsError(name, fs.NArg(), excessStyle)
	}
	return false, nil
}

func newExcessPositionalArgsError(cmd string, count int, style excessArgsStyle) error {
	switch style {
	case excessArgsConfigure:
		return &ui.UserError{
			Title: i18n.Tf("检测到未知参数（共 %d 个多余位置参数）", "Unknown arguments (%d unexpected positional argument(s))", count),
			Cause: i18n.T("参数格式不被识别（为保护潜在敏感输入，已隐藏原始参数回显）。", "Unrecognized argument format (raw arguments are hidden to protect potentially sensitive input)."),
			Fix:   []string{i18n.T("运行 agent-onboard --help 查看支持的参数列表。", "Run agent-onboard --help to see supported options.")},
		}
	case excessArgsFlagError:
		return flagError(cmd, errors.New(i18n.Tf("命令 %s 不接受多余位置参数（共 %d 个）", "command %s does not accept extra positional arguments (%d provided)", cmd, count)))
	default:
		helpCmd := "agent-onboard --help"
		if cmd != "" && cmd != "agent-onboard" {
			helpCmd = fmt.Sprintf("agent-onboard %s --help", cmd)
		}
		return &ui.UserError{
			Title: i18n.Tf("命令 %s 不接受多余参数（共 %d 个）", "Command %s does not accept extra arguments (%d provided)", cmd, count),
			Cause: i18n.T("参数数量超出预期（为保护潜在敏感输入，已隐藏原始参数回显）。", "Too many arguments (raw arguments are hidden to protect potentially sensitive input)."),
			Fix:   []string{i18n.Tf("运行 %s 查看正确用法。", "Run %s to see the correct usage.", helpCmd)},
		}
	}
}

func isRootSwitchToken(tok, word string, shortAliases ...string) bool {
	if tok == word {
		return true
	}
	if !strings.HasPrefix(tok, "-") {
		return false
	}
	body := strings.TrimPrefix(strings.TrimPrefix(tok, "-"), "-")
	name, val, hasEq := strings.Cut(body, "=")
	matched := strings.EqualFold(name, word)
	if !matched {
		for _, alias := range shortAliases {
			if (len(alias) == 1 && name == alias) || (len(alias) > 1 && strings.EqualFold(name, alias)) {
				matched = true
				break
			}
		}
		if !matched && len(shortAliases) == 1 && strings.EqualFold(name, shortAliases[0]) {
			matched = true
		}
	}
	if !matched {
		return false
	}
	if !hasEq {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "1", "t", "true":
		return true
	default:
		return false
	}
}

var forbiddenSecretFlags = map[string]struct{}{
	"k": {}, "key": {}, "token": {}, "bearer": {}, "secret": {}, "password": {}, "passwd": {},
	"api-key": {}, "apikey": {}, "api_key": {},
	"auth-token": {}, "auth_token": {}, "authtoken": {},
	"access-token": {}, "access_token": {}, "accesstoken": {},
	"bearer-token": {}, "bearer_token": {},
	"api-secret": {}, "api_secret": {},
	"openai-api-key": {}, "openai_api_key": {},
	"anthropic-api-key": {}, "anthropic_api_key": {},
}

func isForbiddenSecretFlagToken(arg string) bool {
	norm := strings.ToLower(strings.TrimSpace(arg))
	if !strings.HasPrefix(norm, "-") || norm == "-" || norm == "--" {
		return false
	}
	stripped := strings.TrimPrefix(strings.TrimPrefix(norm, "-"), "-")
	if stripped == "" || strings.HasPrefix(stripped, "-") {
		return false
	}
	name, _, _ := strings.Cut(stripped, "=")
	name, _, _ = strings.Cut(name, ":")
	_, forbidden := forbiddenSecretFlags[name]
	return forbidden
}

func newForbiddenSecretFlagError() error {
	return &ui.UserError{
		Title: i18n.T("出于安全红线，禁止通过命令行参数传入 API Key", "Passing API Keys via command-line arguments is prohibited for security"),
		Cause: i18n.T("命令行参数会被记录在终端历史与系统进程列表中，存在明文泄露风险。", "Command-line arguments are recorded in terminal history and system process lists, risking plaintext exposure."),
		Fix: []string{
			i18n.T("直接运行命令并在交互提示中粘贴（输入过程已自动关闭回显）。", "Run the command directly and paste at the interactive prompt (input echo is automatically hidden)."),
			i18n.T("如需脚本无交互运行，请改用环境变量 AGENT_ONBOARD_API_KEY。", "For non-interactive scripts, use the AGENT_ONBOARD_API_KEY environment variable instead."),
		},
	}
}

func sanitizeFlagSetError(err error) error {
	if err == nil {
		return nil
	}
	msg := strings.TrimSpace(err.Error())
	switch {
	case strings.HasPrefix(msg, "invalid boolean value "):
		if idx := strings.LastIndex(msg, " for -"); idx >= 0 {
			flagName, _, _ := strings.Cut(msg[idx+len(" for -"):], ":")
			label := safeFlagLabel(flagName)
			if redact.IsRedactedPlaceholder(label) {
				return errors.New(i18n.T("布尔选项取值无效（仅支持 true 或 false）", "invalid boolean option value (only true or false is supported)"))
			}
			return errors.New(i18n.Tf("布尔选项 -%s 的取值无效（仅支持 true 或 false）", "invalid boolean value for option -%s (only true or false is supported)", label))
		}
		return errors.New(i18n.T("布尔选项取值无效（仅支持 true 或 false）", "invalid boolean option value (only true or false is supported)"))
	case strings.HasPrefix(msg, "invalid value "):
		if idx := strings.Index(msg, " for flag -"); idx >= 0 {
			if _, detail, ok := strings.Cut(msg[idx+len(" for flag -"):], ": "); ok && strings.TrimSpace(detail) != "" {
				return errors.New(redact.ScrubText(strings.TrimSpace(detail)))
			}
		}
		return errors.New(i18n.T("选项参数取值无效", "invalid option value"))
	case strings.HasPrefix(msg, "flag needs an argument: -"):
		label := safeFlagLabel(strings.TrimPrefix(msg, "flag needs an argument: -"))
		if redact.IsRedactedPlaceholder(label) {
			return errors.New(i18n.T("参数缺少值（参数名已隐藏）", "option requires an argument (flag name hidden)"))
		}
		return errors.New(i18n.Tf("选项 -%s 缺少参数值", "option -%s requires an argument", label))
	case strings.HasPrefix(msg, "flag provided but not defined: -"):
		label := safeFlagLabel(strings.TrimPrefix(msg, "flag provided but not defined: -"))
		if redact.IsRedactedPlaceholder(label) {
			return errors.New(i18n.T("检测到未定义的命令行选项（参数名已隐藏）", "unknown command-line option (flag name hidden)"))
		}
		return errors.New(i18n.Tf("未定义的命令行选项：-%s", "unknown command-line option: -%s", label))
	default:
		return errors.New(redact.ScrubText(msg))
	}
}

func safeFlagLabel(raw string) string {
	name := strings.TrimSpace(raw)
	scrubbed := redact.ScrubText("-" + name)
	if name == "" || len(name) > 32 ||
		strings.Contains(scrubbed, redact.RedactedPlaceholder) ||
		strings.Contains(scrubbed, redact.RedactedPlaceholderEN) {
		return redact.Placeholder()
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return redact.Placeholder()
		}
	}
	return name
}

func flagError(cmd string, err error) error {
	cause := ""
	if err != nil {
		cause = redact.ScrubText(err.Error())
	}
	return &ui.UserError{
		Title: i18n.Tf("命令 %s 参数错误", "Invalid arguments for command %s", cmd),
		Cause: cause,
		Fix:   []string{i18n.T("运行 agent-onboard --help 查看正确参数用法。", "Run agent-onboard --help to see the correct usage.")},
	}
}
