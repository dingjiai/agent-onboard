package claude

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/verify"
)

// Compile-time check that Adapter satisfies agent.Adapter.
var _ agent.Adapter = (*Adapter)(nil)

// Adapter implements agent.Adapter for Claude Code (@anthropic-ai/claude-code).
type Adapter struct {
	// FindGitBashFn optionally overrides Windows Git Bash detection for isolated unit tests.
	FindGitBashFn func(ctx context.Context, deps agent.RuntimeDeps) (string, bool)
}

// New constructs a Claude Code agent adapter.
func New() *Adapter {
	return &Adapter{}
}

// InstallDir returns the isolated managed npm prefix for Claude Code under appHome.
func InstallDir(appHome string) string {
	trimmed := strings.TrimSpace(appHome)
	if trimmed == "" {
		return ""
	}
	return install.ManagedInstallDir(filepath.Clean(trimmed), ManagedSubdir)
}

// Meta returns static capabilities and security metadata for Claude Code.
func (a *Adapter) Meta() agent.Meta {
	return agent.Meta{
		ID:                 AgentID,
		DisplayName:        "Claude Code",
		ShortDesc:          "Anthropic 协议 · 长上下文编程助手",
		BinaryName:         BinaryName,
		ManagedSubdir:      ManagedSubdir,
		InstallSourceLabel: "国内 npm 镜像",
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
			"ANTHROPIC_AUTH_TOKEN",
		},
		SupportsLiveVerify: true,
	}
}

// ConfigHome returns the active Claude Code config directory.
func (a *Adapter) ConfigHome(deps agent.RuntimeDeps) (string, error) {
	if override := strings.TrimSpace(deps.ConfigHomeOverride); override != "" {
		return filepath.Clean(override), nil
	}
	return ClaudeConfigDir()
}

// Detect performs read-only checks for Claude Code CLI, existing configuration,
// and (on Windows) the non-blocking Git Bash prerequisite.
func (a *Adapter) Detect(ctx context.Context, deps agent.RuntimeDeps, host *detect.Report) (*agent.DetectResult, error) {
	res := &agent.DetectResult{
		AgentID: AgentID,
	}

	var extraDirs []string
	if dir := InstallDir(deps.AppHome); dir != "" {
		extraDirs = append(extraDirs, dir, filepath.Join(dir, "bin"))
	}

	lookTool := deps.LookToolFn
	if lookTool == nil {
		lookTool = detect.LookTool
	}

	binPath, binVer, ok := lookTool(ctx, BinaryName, extraDirs, "--version")
	if ok {
		res.Installed = true
		res.Version = binVer
		res.BinaryPath = binPath
		res.NeedsInstall = false
		res.CheckItems = append(res.CheckItems, detect.CheckItem{
			Name:   "Claude Code CLI",
			Status: detect.StatusPass,
			Detail: fmt.Sprintf("已安装 %s（%s）", binVer, binPath),
		})
	} else {
		res.Installed = false
		res.NeedsInstall = true
		res.CheckItems = append(res.CheckItems, detect.CheckItem{
			Name:   "Claude Code CLI",
			Status: detect.StatusWarn,
			Detail: fmt.Sprintf("未检测到 Claude Code CLI，将自动从国内 npm 镜像安装 %s。", NpmPackage),
		})
	}

	// Read-only check whether Claude Code already has usable configuration.
	if w, err := a.Config(deps); err == nil && w != nil {
		if cfg, err := w.ReadCurrent(); err == nil && cfg != nil &&
			cfg.BaseURL != "" && cfg.APIKey != "" && cfg.Model != "" {
			res.Configured = true
		}
	}

	// Windows-only read-only Git Bash prerequisite check (non-blocking StatusWarn).
	targetOS := resolveTargetOS(host, deps)
	if strings.EqualFold(targetOS, "windows") {
		bashPath, found := a.findGitBash(ctx, deps)
		if found {
			res.CompanionFound = true
			res.CompanionPath = bashPath
			res.CheckItems = append(res.CheckItems, detect.CheckItem{
				Name:   gitBashCheckName,
				Status: detect.StatusPass,
				Detail: fmt.Sprintf("已检测到 Git Bash（%s）", bashPath),
			})
		} else {
			res.CompanionFound = false
			notice := detect.CheckItem{
				Name:     gitBashCheckName,
				Status:   detect.StatusWarn,
				Detail:   "未检测到 Git for Windows（Git Bash）；安装阶段将自动从国内镜像配置免管理员便携版 Git Bash。",
				Fix:      "运行 agent-onboard install --agent claude 自动配置便携版 Git Bash，或前往 https://npmmirror.com/mirrors/git-for-windows/（官方 https://git-scm.com/downloads/win）手动安装。",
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
	appHome := strings.TrimSpace(deps.AppHome)
	installDir := InstallDir(appHome)

	installer := &install.NpmPackageInstaller{
		AppHome:        appHome,
		InstallDir:     installDir,
		PackageName:    NpmPackage,
		BinaryName:     BinaryName,
		DisplayNameStr: "Claude Code",
		AgentID:        AgentID,
		State:          st,
		NpmRegistry:    deps.NpmRegistry,
		NpmRegistries:  deps.NpmRegistries,
		ProxyConfig:    deps.ProxyConfig,
		PathStore:      deps.PathStore,
		Runner:         deps.Runner,
		LookPath:       deps.LookPath,
	}

	if det != nil && det.Installed && !det.NeedsInstall {
		_, reconciled, err := installer.ReconcileManagedInstall(deps.TargetOS, det.BinaryPath, deps.UsingManagedNode)
		if err != nil {
			return err
		}
		if reconciled && st != nil {
			a.recordAgentState(deps, st)
			if appHome != "" {
				if err := state.Save(appHome, st); err != nil {
					return err
				}
			}
		}
		return nil
	}

	if appHome == "" {
		return errors.New("未指定应用数据目录（AppHome），无法安装 Claude Code CLI")
	}
	if err := installer.Install(ctx); err != nil {
		return err
	}

	if st != nil {
		a.recordAgentState(deps, st)
		if err := state.Save(appHome, st); err != nil {
			return err
		}
	}
	return nil
}

func (a *Adapter) recordAgentState(deps agent.RuntimeDeps, st *state.State) {
	ag := st.EnsureAgent(AgentID)
	if ag.ConfigHome == "" {
		if cfgHome, err := a.ConfigHome(deps); err == nil && cfgHome != "" {
			ag.ConfigHome = cfgHome
		}
	}
	if !slices.Contains(ag.RequiredRuntimes, "node") {
		ag.RequiredRuntimes = append(ag.RequiredRuntimes, "node")
	}
	if managedBash := install.GitBashPath(deps.AppHome); managedBash != "" {
		if info, err := os.Stat(managedBash); err == nil && !info.IsDir() && !slices.Contains(ag.RequiredRuntimes, "git") {
			ag.RequiredRuntimes = append(ag.RequiredRuntimes, "git")
		}
	}
	st.MarkAgentStep(AgentID, "install")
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

// Verify runs a minimal live Anthropic Messages probe honoring cfg.AuthMode (x-api-key or Bearer).
func (a *Adapter) Verify(ctx context.Context, deps agent.RuntimeDeps, cfg *config.CurrentConfig) (*verify.ProbeResult, error) {
	if cfg == nil {
		return nil, errors.New("Claude Code 配置为空，无法执行验活")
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
		SamplePrompt:     "帮我介绍一下当前文件夹里都有什么文件，并用通俗中文解释",
		ExtraLaunchNotes: config.CollectWrapUpNotes(DefaultRules, applied),
	}

	if hasMissingGitBashWarning(det) {
		info.PrereqWarnings = []string{
			"[提示] 当前未检测到 Git for Windows（Git Bash），Claude Code 在 Windows 上运行依赖它：",
			" • 请先前往 https://npmmirror.com/mirrors/git-for-windows/ 或 https://git-scm.com/downloads/win 安装 Git（一路默认下一步即可）",
			" • 装完后新开终端输入 claude 即可使用，无需重新运行本工具",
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
