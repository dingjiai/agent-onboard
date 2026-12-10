package claude

import (
	"context"
	"errors"
	"os"
	"runtime"
	"slices"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/verify"
)

// Compile-time check that Adapter satisfies agent.Adapter.
var (
	_ agent.Adapter     = (*Adapter)(nil)
	_ agent.ModelRanker = (*Adapter)(nil)
)

// Adapter implements agent.Adapter for Claude Code (@anthropic-ai/claude-code).
type Adapter struct {
	// FindGitBashFn optionally overrides Windows Git Bash detection for isolated unit tests.
	FindGitBashFn func(ctx context.Context, deps agent.RuntimeDeps) (string, bool)
}

// New constructs a Claude Code agent adapter.
func New() *Adapter {
	return &Adapter{}
}

func (a *Adapter) npmSpec() agent.NpmAgentSpec {
	return agent.NpmAgentSpec{
		AgentID:       AgentID,
		DisplayName:   "Claude Code",
		CLILabel:      "Claude Code CLI",
		BinaryName:    BinaryName,
		NpmPackage:    NpmPackage,
		ManagedSubdir: ManagedSubdir,
		ConfigHome:    a.ConfigHome,
		AfterRecord: func(deps agent.RuntimeDeps, ag *state.ManagedAgent) {
			if managedBash := install.GitBashPath(deps.AppHome); managedBash != "" {
				if info, err := os.Stat(managedBash); err == nil && !info.IsDir() && !slices.Contains(ag.RequiredRuntimes, "git") {
					ag.RequiredRuntimes = append(ag.RequiredRuntimes, "git")
				}
			}
		},
	}
}

// Meta returns static capabilities and security metadata for Claude Code.
func (a *Adapter) Meta() agent.Meta {
	return agent.Meta{
		ID:                 AgentID,
		DisplayName:        "Claude Code",
		ShortDesc:          i18n.T("Anthropic 协议 · 长上下文编程助手", "Anthropic protocol · Long-context coding assistant"),
		BinaryName:         BinaryName,
		NpmPackage:         NpmPackage,
		ManagedSubdir:      ManagedSubdir,
		InstallSourceLabel: i18n.T("npm 软件源", "npm registry"),
		MinNodeMajor:       MinNodeMajor,
		NeedsGitBash:       true,
		Protocol:           provider.ProtocolAnthropicMessages,
		SensitiveFileNames: []string{
			"settings.json",
			"settings.local.json",
			".claude.json",
			".credentials.json",
		},
		ExcludedDirNames: []string{
			config.BackupDirName,
			"backups",
		},
		SecretEnvVars: []string{
			"ANTHROPIC_API_KEY",
			"ANTHROPIC_AUTH_TOKEN",
			"CLAUDE_CODE_OAUTH_TOKEN",
		},
		ConflictEnvVars: []string{
			"ANTHROPIC_API_KEY",
			"ANTHROPIC_AUTH_TOKEN",
			"ANTHROPIC_BASE_URL",
		},
		SupportsLiveVerify: true,
	}
}

// ConfigHome returns the active Claude Code config directory.
func (a *Adapter) ConfigHome(deps agent.RuntimeDeps) (string, error) {
	return agent.ResolveConfigHome(deps, ClaudeConfigDir)
}

// Detect performs read-only checks for Claude Code CLI, existing configuration,
// and (on Windows) the non-blocking Git Bash prerequisite.
func (a *Adapter) Detect(ctx context.Context, deps agent.RuntimeDeps, host *detect.Report) (*agent.DetectResult, error) {
	res := a.npmSpec().DetectCLI(ctx, deps)

	// Read-only check whether Claude Code already has usable configuration.
	if w, err := a.Config(deps); err == nil && w != nil {
		if insp, ok := w.(config.AuthInspector); ok {
			if st, err := insp.InspectAuth(); err == nil && (st.State == config.CredAPIKey || st.State == config.CredOfficialOAuth) {
				res.Configured = true
			}
		} else if cfg, err := w.ReadCurrent(); err == nil && cfg != nil &&
			cfg.BaseURL != "" && cfg.APIKey != "" && cfg.Model != "" {
			res.Configured = true
		}
	}

	// Windows-only read-only Git Bash prerequisite check (non-blocking StatusWarn).
	targetOS := resolveTargetOS(host, deps)
	if strings.EqualFold(targetOS, "windows") {
		bashPath, found := a.findGitBash(ctx, deps)
		checkName := gitBashCheckDisplayName()
		if found {
			res.CompanionFound = true
			res.CompanionPath = bashPath
			res.CompanionVersion = ProbeGitBashVersion(ctx, deps.AppHome, bashPath)
			detail := i18n.Tf("已检测到 Git Bash（%s）", "Git Bash detected (%s)", bashPath)
			if res.CompanionVersion != "" {
				detail = i18n.Tf("已检测到 Git Bash %s（%s）", "Git Bash %s detected (%s)", res.CompanionVersion, bashPath)
			}
			res.CheckItems = append(res.CheckItems, detect.CheckItem{
				ID:     gitBashCheckID,
				Name:   checkName,
				Status: detect.StatusPass,
				Detail: detail,
			})
		} else {
			res.CompanionFound = false
			notice := detect.CheckItem{
				ID:     gitBashCheckID,
				Name:   checkName,
				Status: detect.StatusWarn,
				Detail: i18n.T(
					"未检测到 Git for Windows（Git Bash）；安装阶段将自动优选高速软件源配置免管理员便携版 Git Bash。",
					"Git for Windows (Git Bash) not detected; a portable Git Bash will be installed automatically without admin privileges.",
				),
				Fix: i18n.T(
					"运行 agent-onboard install --agent claude 自动配置便携版 Git Bash，或前往 https://npmmirror.com/mirrors/git-for-windows/（官方 https://git-scm.com/downloads/win）手动安装。",
					"Run `agent-onboard install --agent claude` to install portable Git Bash automatically, or install manually from https://git-scm.com/downloads/win (mirror: https://npmmirror.com/mirrors/git-for-windows/).",
				),
				Blocking: false,
			}
			res.CheckItems = append(res.CheckItems, notice)
			res.InstallNotice = &notice
			res.ExtraNotes = append(res.ExtraNotes, noteWindowsMissingGitBash)
		}
	}

	return res, nil
}

// Install installs @anthropic-ai/claude-code into <AppHome>/agents/claude/npm
// using the shared NpmPackageInstaller, or idempotently repairs shims/PATH when
// already installed inside the managed prefix.
func (a *Adapter) Install(ctx context.Context, deps agent.RuntimeDeps, det *agent.DetectResult, st *state.State) error {
	return a.npmSpec().InstallCLI(ctx, deps, det, st)
}

// Config returns the config.Writer for Claude Code.
func (a *Adapter) Config(deps agent.RuntimeDeps) (config.Writer, error) {
	if deps.ConfigWriterOverride != nil {
		return deps.ConfigWriterOverride, nil
	}
	home, err := a.ConfigHome(deps)
	if err != nil {
		return nil, err
	}
	return NewClaudeWriter(home), nil
}

// SelectModel picks the best available Claude or domestic coding model from models,
// falling back to FallbackModel when none match.
func (a *Adapter) SelectModel(models []string) (string, bool) {
	if selected := SelectDefaultClaudeModel(models); selected != "" {
		return selected, false
	}
	return FallbackModel, true
}

// RankModels sorts candidate provider models from most to least recommended for Claude Code.
func (a *Adapter) RankModels(models []string) []string {
	return RankClaudeModels(models)
}

// Verify runs a minimal live Anthropic Messages probe honoring cfg.AuthMode (x-api-key or Bearer).
func (a *Adapter) Verify(ctx context.Context, deps agent.RuntimeDeps, cfg *config.CurrentConfig) (*verify.ProbeResult, error) {
	if cfg == nil {
		return nil, errors.New(i18n.T("Claude Code 配置为空，无法执行验活", "Claude Code configuration is empty; cannot verify"))
	}
	if deps.ProxyConfig != nil {
		return verify.ProbeAnthropicMessagesWithAuth(ctx, deps.HTTPClient, cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.AuthMode, *deps.ProxyConfig)
	}
	return verify.ProbeAnthropicMessagesWithAuth(ctx, deps.HTTPClient, cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.AuthMode)
}

// WrapUpHints returns post-onboarding launch instructions and conditional warnings.
func (a *Adapter) WrapUpHints(det *agent.DetectResult, writeRes *config.WriteResult) agent.WrapUpInfo {
	var applied []string
	if writeRes != nil {
		applied = writeRes.AppliedDefaults
	}
	info := agent.WrapUpInfo{
		LaunchCommand:    BinaryName,
		SamplePrompt:     i18n.T("帮我介绍一下当前文件夹里都有什么文件，并用通俗中文解释", "Summarize the files in the current directory in plain English"),
		ExtraLaunchNotes: config.CollectWrapUpNotes(DefaultRules(), applied),
	}

	if hasMissingGitBashWarning(det) {
		info.PrereqWarnings = []string{
			i18n.T("[提示] 当前未检测到 Git for Windows（Git Bash），Claude Code 在 Windows 上运行依赖它：", "[Note] Git for Windows (Git Bash) is not detected; Claude Code requires it on Windows:"),
			i18n.T(" • 请先前往 https://npmmirror.com/mirrors/git-for-windows/ 或 https://git-scm.com/downloads/win 安装 Git（一路默认下一步即可）", " • Install Git from https://git-scm.com/downloads/win (or mirror https://npmmirror.com/mirrors/git-for-windows/) using default options."),
			i18n.T(" • 装完后新开终端输入 claude 即可使用，无需重新运行本工具", " • Then open a new terminal and run `claude`; no need to re-run this tool."),
		}
	}

	return info
}

func resolveTargetOS(host *detect.Report, deps agent.RuntimeDeps) string {
	if host != nil && strings.TrimSpace(host.OS.GOOS) != "" {
		return strings.TrimSpace(host.OS.GOOS)
	}
	if strings.TrimSpace(deps.TargetOS) != "" {
		return strings.TrimSpace(deps.TargetOS)
	}
	return runtime.GOOS
}

func hasMissingGitBashWarning(det *agent.DetectResult) bool {
	if det == nil {
		return false
	}
	for _, note := range det.ExtraNotes {
		if note == noteWindowsMissingGitBash {
			return true
		}
	}
	return false
}
