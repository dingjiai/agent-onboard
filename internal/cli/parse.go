package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"reflect"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// CommandKind identifies the resolved CLI subcommand or top-level action.
type CommandKind string

const (
	CommandDefault    CommandKind = "default"
	CommandOnboarding CommandKind = "onboarding"
	CommandHelp       CommandKind = "help"
	CommandVersion    CommandKind = "version"
	CommandDoctor     CommandKind = "doctor"
	CommandInstall    CommandKind = "install"
	CommandConfigure  CommandKind = "configure"
	CommandVerify     CommandKind = "verify"
	CommandUninstall  CommandKind = "uninstall"
	CommandUpdate     CommandKind = "update"
)

// Invocation is the single-pass parsed representation of CLI arguments (`ENG-P1-5`).
// Both cmd/agent-onboard/main.go (for JSON output purity, diagnostic log gating, and
// fatal bundle-hint gating) and internal/cli/dispatch.go consume Invocation directly
// so pre-execution console/logger lifecycle and subcommand flag parsing can never drift.
type Invocation struct {
	Command           CommandKind
	HelpTopic         CommandKind
	Agent             string
	ShowHelp          bool
	ShowVersion       bool
	JSONMode          bool
	BundleMode        bool
	EnableDiagLog     bool
	ShowBundleHint    bool
	AllowInsecureHTTP bool

	Doctor    engine.DoctorOptions
	Install   engine.InstallOptions
	Configure engine.ConfigureOptions
	Verify    engine.VerifyOptions
	Uninstall engine.UninstallOptions
	Update    engine.UpdateOptions
}

type excessArgsStyle int

const (
	excessArgsSubcommand excessArgsStyle = iota
	excessArgsConfigure
	excessArgsFlagError
)

// InspectInvocation parses args in a single pass and returns its lifecycle metadata
// (JSONMode, BundleMode, EnableDiagLog, ShowBundleHint, Command, etc.).
func InspectInvocation(args []string) Invocation {
	inv, _ := Parse(args)
	return inv
}

// Parse resolves leading `--agent`, security red-line secret flags, top-level help/version
// shortcuts, subcommands, and per-command FlagSets in a single deterministic pass.
func Parse(args []string) (Invocation, error) {
	// 1. Reject plaintext API key / token / secret flags globally without echoing any value (RT-NEW-5).
	for _, arg := range args {
		trimmed := strings.TrimSpace(arg)
		if trimmed == "--" {
			// Even after `--`, reject obvious secret flags below? No, keep scanning all `-` tokens
			// so accidental `configure -- --api-key=...` is also caught safely.
			continue
		}
		if !strings.HasPrefix(trimmed, "-") {
			continue
		}
		if isForbiddenSecretFlagToken(trimmed) {
			return Invocation{
				EnableDiagLog:  false,
				ShowBundleHint: false,
			}, newForbiddenSecretFlagError()
		}
	}

	// 2. Extract leading `--agent` once (called 1x total instead of up to 7x).
	leadingAgent, rest, err := ExtractLeadingAgentFlag(args)
	if err != nil {
		return Invocation{
			EnableDiagLog:  true,
			ShowBundleHint: true,
		}, flagError("agent-onboard", err)
	}

	// 3. Zero remaining args: default onboarding/quick-menu or explicit `--agent` onboarding.
	if len(rest) == 0 {
		if leadingAgent != "" {
			return Invocation{
				Command:        CommandOnboarding,
				Agent:          leadingAgent,
				EnableDiagLog:  true,
				ShowBundleHint: true,
				Configure:      engine.ConfigureOptions{Agent: leadingAgent},
			}, nil
		}
		return Invocation{
			Command:        CommandDefault,
			EnableDiagLog:  true,
			ShowBundleHint: true,
		}, nil
	}

	first := strings.TrimSpace(rest[0])
	switch {
	case isRootHelpToken(first):
		return Invocation{
			Command:        CommandHelp,
			HelpTopic:      CommandDefault,
			ShowHelp:       true,
			EnableDiagLog:  false,
			ShowBundleHint: false,
		}, nil

	case isRootVersionToken(first):
		return Invocation{
			Command:        CommandVersion,
			ShowVersion:    true,
			EnableDiagLog:  false,
			ShowBundleHint: false,
		}, nil
	}

	switch first {
	case "doctor":
		opts, showHelp, err := parseDoctorFlags(rest[1:])
		if err != nil {
			return Invocation{
				Command:        CommandDoctor,
				EnableDiagLog:  true,
				ShowBundleHint: true,
			}, err
		}
		if showHelp {
			return Invocation{
				Command:        CommandDoctor,
				HelpTopic:      CommandDoctor,
				ShowHelp:       true,
				EnableDiagLog:  false,
				ShowBundleHint: false,
			}, nil
		}
		opts.Agent, err = mergeAgentFlag("doctor", leadingAgent, opts.Agent)
		if err != nil {
			return Invocation{
				Command:        CommandDoctor,
				EnableDiagLog:  true,
				ShowBundleHint: true,
			}, err
		}
		return Invocation{
			Command:        CommandDoctor,
			Agent:          opts.Agent,
			JSONMode:       opts.JSON,
			BundleMode:     opts.Bundle,
			EnableDiagLog:  !opts.JSON,
			ShowBundleHint: !opts.JSON && !opts.Bundle,
			Doctor:         opts,
		}, nil

	case "install":
		opts, showHelp, err := parseInstallFlags(rest[1:])
		if err != nil {
			return Invocation{
				Command:        CommandInstall,
				EnableDiagLog:  true,
				ShowBundleHint: true,
			}, err
		}
		if showHelp {
			return Invocation{
				Command:        CommandInstall,
				HelpTopic:      CommandInstall,
				ShowHelp:       true,
				EnableDiagLog:  false,
				ShowBundleHint: false,
			}, nil
		}
		opts.Agent, err = mergeAgentFlag("install", leadingAgent, opts.Agent)
		if err != nil {
			return Invocation{
				Command:        CommandInstall,
				EnableDiagLog:  true,
				ShowBundleHint: true,
			}, err
		}
		return Invocation{
			Command:        CommandInstall,
			Agent:          opts.Agent,
			EnableDiagLog:  true,
			ShowBundleHint: true,
			Install:        opts,
		}, nil

	case "configure":
		opts, allowInsecureHTTP, showHelp, err := parseConfigureFlags("configure", rest[1:])
		if err != nil {
			return Invocation{
				Command:        CommandConfigure,
				EnableDiagLog:  true,
				ShowBundleHint: true,
			}, err
		}
		if showHelp {
			return Invocation{
				Command:        CommandConfigure,
				HelpTopic:      CommandConfigure,
				ShowHelp:       true,
				EnableDiagLog:  false,
				ShowBundleHint: false,
			}, nil
		}
		opts.Agent, err = mergeAgentFlag("configure", leadingAgent, opts.Agent)
		if err != nil {
			return Invocation{
				Command:        CommandConfigure,
				EnableDiagLog:  true,
				ShowBundleHint: true,
			}, err
		}
		setConfigureAllowInsecureHTTP(&opts, allowInsecureHTTP)
		return Invocation{
			Command:           CommandConfigure,
			Agent:             opts.Agent,
			AllowInsecureHTTP: allowInsecureHTTP,
			EnableDiagLog:     true,
			ShowBundleHint:    true,
			Configure:         opts,
		}, nil

	case "verify":
		opts, showHelp, err := parseVerifyFlags(rest[1:])
		if err != nil {
			return Invocation{
				Command:        CommandVerify,
				EnableDiagLog:  true,
				ShowBundleHint: true,
			}, err
		}
		if showHelp {
			return Invocation{
				Command:        CommandVerify,
				HelpTopic:      CommandVerify,
				ShowHelp:       true,
				EnableDiagLog:  false,
				ShowBundleHint: false,
			}, nil
		}
		opts.Agent, err = mergeAgentFlag("verify", leadingAgent, opts.Agent)
		if err != nil {
			return Invocation{
				Command:        CommandVerify,
				EnableDiagLog:  true,
				ShowBundleHint: true,
			}, err
		}
		return Invocation{
			Command:        CommandVerify,
			Agent:          opts.Agent,
			EnableDiagLog:  true,
			ShowBundleHint: true,
			Verify:         opts,
		}, nil

	case "uninstall":
		opts, showHelp, err := parseUninstallFlags(rest[1:])
		if err != nil {
			return Invocation{
				Command:        CommandUninstall,
				EnableDiagLog:  false,
				ShowBundleHint: true,
			}, err
		}
		if showHelp {
			return Invocation{
				Command:        CommandUninstall,
				HelpTopic:      CommandUninstall,
				ShowHelp:       true,
				EnableDiagLog:  false,
				ShowBundleHint: false,
			}, nil
		}
		opts.Agent, err = mergeAgentFlag("uninstall", leadingAgent, opts.Agent)
		if err != nil {
			return Invocation{
				Command:        CommandUninstall,
				EnableDiagLog:  false,
				ShowBundleHint: true,
			}, err
		}
		return Invocation{
			Command:        CommandUninstall,
			Agent:          opts.Agent,
			EnableDiagLog:  false,
			ShowBundleHint: true,
			Uninstall:      opts,
		}, nil

	case "update":
		opts, showHelp, err := parseUpdateFlags(rest[1:])
		if err != nil {
			return Invocation{
				Command:        CommandUpdate,
				EnableDiagLog:  true,
				ShowBundleHint: true,
			}, err
		}
		if leadingAgent != "" {
			return Invocation{
				Command:        CommandUpdate,
				EnableDiagLog:  true,
				ShowBundleHint: true,
			}, flagError("update", errors.New("update 命令不支持 --agent 参数"))
		}
		if showHelp {
			return Invocation{
				Command:        CommandUpdate,
				HelpTopic:      CommandUpdate,
				ShowHelp:       true,
				EnableDiagLog:  false,
				ShowBundleHint: false,
			}, nil
		}
		return Invocation{
			Command:        CommandUpdate,
			EnableDiagLog:  true,
			ShowBundleHint: true,
			Update:         opts,
		}, nil

	default:
		if strings.HasPrefix(first, "-") {
			opts, allowInsecureHTTP, showHelp, err := parseConfigureFlags("agent-onboard", rest)
			if err != nil {
				return Invocation{
					Command:        CommandOnboarding,
					EnableDiagLog:  true,
					ShowBundleHint: true,
				}, err
			}
			if showHelp {
				return Invocation{
					Command:        CommandHelp,
					HelpTopic:      CommandDefault,
					ShowHelp:       true,
					EnableDiagLog:  false,
					ShowBundleHint: false,
				}, nil
			}
			opts.Agent, err = mergeAgentFlag("agent-onboard", leadingAgent, opts.Agent)
			if err != nil {
				return Invocation{
					Command:        CommandOnboarding,
					EnableDiagLog:  true,
					ShowBundleHint: true,
				}, err
			}
			setConfigureAllowInsecureHTTP(&opts, allowInsecureHTTP)
			cmdKind := CommandOnboarding
			if opts.Restore {
				cmdKind = CommandConfigure
			}
			return Invocation{
				Command:           cmdKind,
				Agent:             opts.Agent,
				AllowInsecureHTTP: allowInsecureHTTP,
				EnableDiagLog:     true,
				ShowBundleHint:    true,
				Configure:         opts,
			}, nil
		}

		// Never echo unknown root positional tokens verbatim: a user who mistakenly pastes
		// `agent-onboard <non-sk-api-secret>` must never have `<secret>` written to logs/run-*.jsonl (RT-NEW-5).
		return Invocation{
				EnableDiagLog:  true,
				ShowBundleHint: true,
			}, &ui.UserError{
				Title: "检测到未知子命令",
				Cause: "请检查命令拼写（为保护潜在敏感输入，已隐藏原始参数回显）。",
				Fix:   []string{"运行 agent-onboard --help 查看所有可用命令。"},
			}
	}
}

// ExtractLeadingAgentFlag extracts a leading `--agent <id>` or `--agent=<id>`
// (also accepting single-dash `-agent`) placed before any subcommand.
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
				return "", nil, errors.New("重复指定了不同的 --agent 参数")
			}
			agentID = strings.ToLower(val)
			i += 2
		case strings.HasPrefix(lower, "--agent=") || strings.HasPrefix(lower, "-agent="):
			idx := strings.IndexByte(a, '=')
			val := strings.TrimSpace(a[idx+1:])
			if val == "" || strings.HasPrefix(val, "-") {
				return "", nil, errors.New("--agent 缺少目标助手名称（例如 --agent=codex 或 --agent=claude）")
			}
			if agentID != "" && !strings.EqualFold(agentID, val) {
				return "", nil, errors.New("重复指定了不同的 --agent 参数")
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
		return "", flagError(cmd, errors.New("重复指定了不同的 --agent 参数"))
	}
	if t != "" {
		return t, nil
	}
	return l, nil
}

type agentFlagValue struct {
	val string
}

func (a *agentFlagValue) String() string {
	if a == nil {
		return ""
	}
	return a.val
}

func (a *agentFlagValue) Set(raw string) error {
	v := strings.TrimSpace(raw)
	if v == "" || strings.HasPrefix(v, "-") {
		return errors.New("--agent 缺少目标助手名称（例如 --agent codex 或 --agent claude）")
	}
	norm := strings.ToLower(v)
	if a.val != "" && a.val != norm {
		return errors.New("重复指定了不同的 --agent 参数")
	}
	a.val = norm
	return nil
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func runSubcommandFlagSet(name string, args []string, excessStyle excessArgsStyle, register func(fs *flag.FlagSet)) (showHelp bool, err error) {
	fs := newFlagSet(name)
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
			Title: fmt.Sprintf("检测到未知参数（共 %d 个多余位置参数）", count),
			Cause: "参数格式不被识别（为保护潜在敏感输入，已隐藏原始参数回显）。",
			Fix:   []string{"运行 agent-onboard --help 查看支持的参数列表。"},
		}
	case excessArgsFlagError:
		return flagError(cmd, fmt.Errorf("命令 %s 不接受多余位置参数（共 %d 个）", cmd, count))
	default:
		helpCmd := "agent-onboard --help"
		if cmd != "" && cmd != "agent-onboard" {
			helpCmd = fmt.Sprintf("agent-onboard %s --help", cmd)
		}
		return &ui.UserError{
			Title: fmt.Sprintf("命令 %s 不接受多余参数（共 %d 个）", cmd, count),
			Cause: "参数数量超出预期（为保护潜在敏感输入，已隐藏原始参数回显）。",
			Fix:   []string{fmt.Sprintf("运行 %s 查看正确用法。", helpCmd)},
		}
	}
}

func parseInstallFlags(args []string) (engine.InstallOptions, bool, error) {
	var (
		opts      engine.InstallOptions
		agentFlag agentFlagValue
	)
	showHelp, err := runSubcommandFlagSet("install", args, excessArgsSubcommand, func(fs *flag.FlagSet) {
		fs.Var(&agentFlag, "agent", "")
	})
	opts.Agent = agentFlag.val
	return opts, showHelp, err
}

func parseVerifyFlags(args []string) (engine.VerifyOptions, bool, error) {
	var (
		opts      engine.VerifyOptions
		agentFlag agentFlagValue
	)
	showHelp, err := runSubcommandFlagSet("verify", args, excessArgsSubcommand, func(fs *flag.FlagSet) {
		fs.Var(&agentFlag, "agent", "")
	})
	opts.Agent = agentFlag.val
	return opts, showHelp, err
}

func parseDoctorFlags(args []string) (engine.DoctorOptions, bool, error) {
	var (
		opts      engine.DoctorOptions
		agentFlag agentFlagValue
	)
	showHelp, err := runSubcommandFlagSet("doctor", args, excessArgsSubcommand, func(fs *flag.FlagSet) {
		fs.Var(&agentFlag, "agent", "")
		fs.BoolVar(&opts.JSON, "json", false, "")
		fs.BoolVar(&opts.Bundle, "bundle", false, "")
		fs.StringVar(&opts.BundleOut, "bundle-out", "", "")
	})
	if err != nil || showHelp {
		return opts, showHelp, err
	}
	opts.Agent = agentFlag.val
	opts.BundleOut = strings.TrimSpace(opts.BundleOut)
	if opts.BundleOut != "" {
		opts.Bundle = true
	}
	return opts, false, nil
}

func parseConfigureFlags(name string, args []string) (engine.ConfigureOptions, bool, bool, error) {
	var (
		opts              engine.ConfigureOptions
		agentFlag         agentFlagValue
		allowInsecureHTTP bool
	)
	showHelp, err := runSubcommandFlagSet(name, args, excessArgsConfigure, func(fs *flag.FlagSet) {
		fs.Var(&agentFlag, "agent", "")
		fs.StringVar(&opts.BaseURL, "base-url", "", "")
		fs.StringVar(&opts.Model, "model", "", "")
		fs.BoolVar(&opts.Yes, "yes", false, "")
		fs.BoolVar(&opts.Restore, "restore", false, "")
		fs.BoolVar(&opts.Force, "force", false, "")
		fs.BoolVar(&allowInsecureHTTP, "allow-insecure-http", false, "")
	})
	opts.Agent = agentFlag.val
	return opts, allowInsecureHTTP, showHelp, err
}

func parseUninstallFlags(args []string) (engine.UninstallOptions, bool, error) {
	var (
		opts      engine.UninstallOptions
		agentFlag agentFlagValue
	)
	showHelp, err := runSubcommandFlagSet("uninstall", args, excessArgsFlagError, func(fs *flag.FlagSet) {
		fs.Var(&agentFlag, "agent", "")
		fs.BoolVar(&opts.All, "all", false, "")
		fs.BoolVar(&opts.Yes, "yes", false, "")
		fs.BoolVar(&opts.Force, "force", false, "")
	})
	opts.Agent = agentFlag.val
	return opts, showHelp, err
}

func parseUpdateFlags(args []string) (engine.UpdateOptions, bool, error) {
	var opts engine.UpdateOptions
	showHelp, err := runSubcommandFlagSet("update", args, excessArgsFlagError, func(fs *flag.FlagSet) {
		fs.BoolVar(&opts.CheckOnly, "check", false, "")
		fs.StringVar(&opts.ManifestURL, "manifest", "", "")
	})
	return opts, showHelp, err
}

// setConfigureAllowInsecureHTTP forwards `--allow-insecure-http` into engine.ConfigureOptions
// whenever the target struct defines `AllowInsecureHTTP bool`, keeping CLI compilation clean
// across parallel branches without editing internal/engine.
func setConfigureAllowInsecureHTTP(opts *engine.ConfigureOptions, allow bool) {
	if opts == nil || !allow {
		return
	}
	v := reflect.ValueOf(opts).Elem()
	f := v.FieldByName("AllowInsecureHTTP")
	if f.IsValid() && f.CanSet() && f.Kind() == reflect.Bool {
		f.SetBool(true)
	}
}

func isRootHelpToken(tok string) bool {
	if tok == "help" {
		return true
	}
	if !strings.HasPrefix(tok, "-") {
		return false
	}
	body := strings.TrimPrefix(strings.TrimPrefix(tok, "-"), "-")
	name, val, hasEq := strings.Cut(body, "=")
	if !strings.EqualFold(name, "h") && !strings.EqualFold(name, "help") {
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

func isRootVersionToken(tok string) bool {
	if tok == "version" {
		return true
	}
	if !strings.HasPrefix(tok, "-") {
		return false
	}
	body := strings.TrimPrefix(strings.TrimPrefix(tok, "-"), "-")
	name, val, hasEq := strings.Cut(body, "=")
	if name != "v" && name != "V" && !strings.EqualFold(name, "version") {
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
	switch name {
	case "k",
		"api-key", "apikey", "api_key",
		"key",
		"token",
		"auth-token", "auth_token", "authtoken",
		"access-token", "access_token", "accesstoken",
		"bearer", "bearer-token", "bearer_token",
		"secret", "api-secret", "api_secret",
		"password", "passwd",
		"openai-api-key", "openai_api_key",
		"anthropic-api-key", "anthropic_api_key":
		return true
	default:
		return false
	}
}

func newForbiddenSecretFlagError() error {
	return &ui.UserError{
		Title: "出于安全红线，禁止通过命令行参数传入 API Key",
		Cause: "命令行参数会被记录在终端历史与系统进程列表中，存在明文泄露风险。",
		Fix: []string{
			"直接运行命令并在交互提示中粘贴（输入过程已自动关闭回显）。",
			"如需脚本无交互运行，请改用环境变量 AGENT_ONBOARD_API_KEY。",
		},
	}
}

// sanitizeFlagSetError strips any `%q` raw user value echoed by Go stdlib `flag.FlagSet`
// (`invalid boolean value %q for -flag` or `invalid value %q for flag -flag: detail`)
// and scrubs flag names through `internal/redact` so mistyped values never reach logs.
func sanitizeFlagSetError(err error) error {
	if err == nil {
		return nil
	}
	msg := strings.TrimSpace(err.Error())

	if strings.HasPrefix(msg, "invalid boolean value ") {
		if idx := strings.LastIndex(msg, " for -"); idx >= 0 {
			rest := msg[idx+len(" for -"):]
			flagName, _, _ := strings.Cut(rest, ":")
			return fmt.Errorf("布尔选项 -%s 的取值无效（仅支持 true 或 false）", safeFlagLabel(flagName))
		}
		return errors.New("布尔选项取值无效（仅支持 true 或 false）")
	}

	if strings.HasPrefix(msg, "invalid value ") {
		if idx := strings.Index(msg, " for flag -"); idx >= 0 {
			rest := msg[idx+len(" for flag -"):]
			_, detail, hasColon := strings.Cut(rest, ": ")
			if hasColon && strings.TrimSpace(detail) != "" {
				return errors.New(redact.ScrubText(strings.TrimSpace(detail)))
			}
		}
		return errors.New("选项参数取值无效")
	}

	if strings.HasPrefix(msg, "flag needs an argument: -") {
		flagName := strings.TrimPrefix(msg, "flag needs an argument: -")
		return fmt.Errorf("选项 -%s 缺少参数值", safeFlagLabel(flagName))
	}

	if strings.HasPrefix(msg, "flag provided but not defined: -") {
		flagName := strings.TrimPrefix(msg, "flag provided but not defined: -")
		label := safeFlagLabel(flagName)
		if label == redact.RedactedPlaceholder {
			return errors.New("检测到未定义的命令行选项（参数名已隐藏）")
		}
		return fmt.Errorf("未定义的命令行选项：-%s", label)
	}

	return errors.New(redact.ScrubText(msg))
}

func safeFlagLabel(raw string) string {
	name := strings.TrimSpace(raw)
	if name == "" || len(name) > 32 {
		return redact.RedactedPlaceholder
	}
	scrubbed := redact.ScrubText("-" + name)
	if strings.Contains(scrubbed, redact.RedactedPlaceholder) {
		return redact.RedactedPlaceholder
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLower := c >= 'a' && c <= 'z'
		isUpper := c >= 'A' && c <= 'Z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isUpper && !isDigit && c != '-' && c != '_' {
			return redact.RedactedPlaceholder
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
		Title: fmt.Sprintf("命令 %s 参数错误", cmd),
		Cause: cause,
		Fix:   []string{"运行 agent-onboard --help 查看正确参数用法。"},
	}
}
