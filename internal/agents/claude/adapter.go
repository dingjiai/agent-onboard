package claude

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/verify"
)

const (
	// BinaryName is the CLI executable name for Claude Code.
	BinaryName = "claude"
	// MinNodeMajor is the minimum Node.js major version required by Claude Code.
	MinNodeMajor = 18

	gitBashCheckName          = "Git Bash（Claude Code 依赖）"
	noteWindowsMissingGitBash = "windows-missing-git-bash"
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
	return install.DefaultNpmInstallDir(filepath.Clean(trimmed), AgentID)
}

// Meta returns static capabilities and security metadata for Claude Code.
func (a *Adapter) Meta() agent.Meta {
	return agent.Meta{
		ID:           AgentID,
		DisplayName:  "Claude Code",
		ShortDesc:    "Anthropic 协议 · 长上下文编程助手",
		BinaryName:   BinaryName,
		MinNodeMajor: MinNodeMajor,
		Protocol:     provider.ProtocolAnthropicMessages,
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
	if strings.TrimSpace(deps.AppHome) != "" {
		dir := install.DefaultNpmInstallDir(deps.AppHome, a.Meta().ID)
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
			Detail: fmt.Sprintf("未检测到 Claude Code CLI，将自动从国内 npm 镜像安装 %s。", install.ClaudeNpmPackage),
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
				Detail:   "未检测到 Git for Windows（Git Bash）；Claude Code 在 Windows 上运行依赖它（不阻断本次安装与配置）。",
				Fix:      "请先前往 https://git-scm.com/downloads/win 安装 Git（一路默认下一步即可），装完后新开终端输入 claude 即可使用。",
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
// using the shared NpmPackageInstaller unless Claude Code is already installed.
func (a *Adapter) Install(ctx context.Context, deps agent.RuntimeDeps, det *agent.DetectResult, st *state.State) error {
	if det != nil && det.Installed {
		return nil
	}

	installer := &install.NpmPackageInstaller{
		AppHome:        deps.AppHome,
		InstallDir:     install.DefaultNpmInstallDir(deps.AppHome, a.Meta().ID),
		PackageName:    install.ClaudeNpmPackage,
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
	return installer.Install(ctx)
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

// SelectModel picks the best available Claude model from models, falling back to
// provider.FallbackClaudeModel when none match.
func (a *Adapter) SelectModel(models []string) (string, bool) {
	if selected := SelectDefaultClaudeModel(models); selected != "" {
		return selected, false
	}
	return provider.FallbackClaudeModel, true
}

// Verify runs a minimal live Anthropic Messages probe against the configured endpoint.
func (a *Adapter) Verify(ctx context.Context, deps agent.RuntimeDeps, cfg *config.CurrentConfig) (*verify.ProbeResult, error) {
	if cfg == nil {
		return nil, errors.New("Claude Code 配置为空，无法执行验活")
	}
	if deps.ProxyConfig != nil {
		return verify.ProbeAnthropicMessages(ctx, deps.HTTPClient, cfg.BaseURL, cfg.APIKey, cfg.Model, *deps.ProxyConfig)
	}
	return verify.ProbeAnthropicMessages(ctx, deps.HTTPClient, cfg.BaseURL, cfg.APIKey, cfg.Model)
}

// WrapUpHints returns post-onboarding launch instructions and conditional warnings
// strictly aligned with the Chinese UX copy contract.
func (a *Adapter) WrapUpHints(det *agent.DetectResult, writeRes *config.WriteResult) agent.WrapUpInfo {
	info := agent.WrapUpInfo{
		LaunchCommand: BinaryName,
		SamplePrompt:  "帮我介绍一下当前文件夹里都有什么文件，并用通俗中文解释",
	}

	if writeRes != nil {
		for _, key := range writeRes.AppliedDefaults {
			if key == DefaultKeyOnboarding {
				info.ExtraLaunchNote = "已为你跳过首次英文登录引导，打开后可直接开始中文对话"
				break
			}
		}
	}

	if hasMissingGitBashWarning(det) {
		info.PrereqWarnings = []string{
			"[提示] 当前未检测到 Git for Windows（Git Bash），Claude Code 在 Windows 上运行依赖它：",
			" • 请先前往 https://git-scm.com/downloads/win 安装 Git（一路默认下一步即可）",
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

func (a *Adapter) findGitBash(ctx context.Context, deps agent.RuntimeDeps) (string, bool) {
	if a.FindGitBashFn != nil {
		return a.FindGitBashFn(ctx, deps)
	}
	return DetectGitBash(deps.LookPath)
}

// DetectGitBash probes for Git Bash (bash.exe) on Windows in the canonical read-only order:
//  1. CLAUDE_CODE_GIT_BASH_PATH environment variable
//  2. git.exe / git on PATH -> ..\bin\bash.exe / ..\usr\bin\bash.exe
//  3. Common Git for Windows install paths under ProgramFiles / ProgramFiles(x86) / LOCALAPPDATA
func DetectGitBash(lookPath func(string) (string, error)) (string, bool) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return detectGitBashWith(os.Getenv, lookPath, os.Stat)
}

func detectGitBashWith(
	getenv func(string) string,
	lookPath func(string) (string, error),
	stat func(string) (os.FileInfo, error),
) (string, bool) {
	isFile := func(path string) (string, bool) {
		trimmed := strings.TrimSpace(strings.Trim(path, `"`))
		if trimmed == "" {
			return "", false
		}
		clean := filepath.Clean(trimmed)
		info, err := stat(clean)
		if err != nil || info == nil || info.IsDir() {
			return "", false
		}
		return clean, true
	}

	// 1. Explicit CLAUDE_CODE_GIT_BASH_PATH env var.
	if p, ok := isFile(getenv("CLAUDE_CODE_GIT_BASH_PATH")); ok {
		return p, true
	}

	// 2. Infer from git.exe / git on PATH.
	if lookPath != nil {
		var gitPath string
		for _, bin := range []string{"git.exe", "git"} {
			if found, err := lookPath(bin); err == nil && strings.TrimSpace(found) != "" {
				gitPath = filepath.Clean(strings.TrimSpace(found))
				break
			}
		}
		if gitPath != "" {
			gitDir := filepath.Dir(gitPath)
			gitRoot := filepath.Dir(gitDir)
			candidates := []string{
				filepath.Join(gitRoot, "bin", "bash.exe"),
				filepath.Join(gitRoot, "usr", "bin", "bash.exe"),
				filepath.Join(gitDir, "bash.exe"),
			}
			// Handle mingw64\bin\git.exe -> ..\..\bin\bash.exe.
			if grandParent := filepath.Dir(gitRoot); grandParent != "" && grandParent != gitRoot {
				candidates = append(candidates,
					filepath.Join(grandParent, "bin", "bash.exe"),
					filepath.Join(grandParent, "usr", "bin", "bash.exe"),
				)
			}
			for _, cand := range candidates {
				if p, ok := isFile(cand); ok {
					return p, true
				}
			}
		}
	}

	// 3. Common Git for Windows installation locations.
	var commonCandidates []string
	if pf := strings.TrimSpace(getenv("ProgramFiles")); pf != "" {
		commonCandidates = append(commonCandidates,
			filepath.Join(pf, "Git", "bin", "bash.exe"),
			filepath.Join(pf, "Git", "usr", "bin", "bash.exe"),
		)
	}
	if pf86 := strings.TrimSpace(getenv("ProgramFiles(x86)")); pf86 != "" {
		commonCandidates = append(commonCandidates,
			filepath.Join(pf86, "Git", "bin", "bash.exe"),
			filepath.Join(pf86, "Git", "usr", "bin", "bash.exe"),
		)
	}
	if localApp := strings.TrimSpace(getenv("LOCALAPPDATA")); localApp != "" {
		commonCandidates = append(commonCandidates,
			filepath.Join(localApp, "Programs", "Git", "bin", "bash.exe"),
			filepath.Join(localApp, "Programs", "Git", "usr", "bin", "bash.exe"),
		)
	}
	for _, cand := range commonCandidates {
		if p, ok := isFile(cand); ok {
			return p, true
		}
	}

	return "", false
}

// SelectDefaultClaudeModel chooses the best Claude coding model from a list of model IDs
// in priority order:
//
//	claude-sonnet-4* > claude-opus-4* > claude-3-7-sonnet > claude-3-5-sonnet > other non-haiku/non-multimodal claude-*
//
// Returns "" if no suitable Claude model is present (callers fall back to provider.FallbackClaudeModel).
func SelectDefaultClaudeModel(models []string) string {
	if len(models) == 0 {
		return ""
	}
	type scored struct {
		id    string
		tier  int
		major int
		minor int
		date  int
		idx   int
	}
	candidates := make([]scored, 0, len(models))
	for idx, raw := range models {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		lower := strings.ToLower(id)
		tier := claudeModelTier(lower)
		if tier <= 0 {
			continue
		}
		major, minor, date := extractClaudeVersion(lower)
		candidates = append(candidates, scored{
			id:    id,
			tier:  tier,
			major: major,
			minor: minor,
			date:  date,
			idx:   idx,
		})
	}
	if len(candidates) == 0 {
		return ""
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.tier != b.tier {
			return a.tier > b.tier
		}
		if a.major != b.major {
			return a.major > b.major
		}
		if a.minor != b.minor {
			return a.minor > b.minor
		}
		if a.date != b.date {
			return a.date > b.date
		}
		return a.idx < b.idx
	})
	return candidates[0].id
}

func claudeModelTier(lower string) int {
	// Reject non-coding / utility / audio / image / video models.
	for _, blocked := range []string{
		"embedding", "whisper", "tts", "dall-e", "moderation",
		"audio", "image", "realtime", "video", "rerank", "transcribe",
		"speech", "flux", "sora", "midjourney", "haiku",
	} {
		if strings.Contains(lower, blocked) {
			return -1
		}
	}

	// Strip optional provider prefix such as "anthropic/claude-sonnet-4-5".
	name := lower
	if slash := strings.LastIndex(lower, "/"); slash >= 0 {
		name = lower[slash+1:]
	}
	if !strings.HasPrefix(name, "claude-") {
		return 0
	}

	switch {
	case strings.HasPrefix(name, "claude-sonnet-4") ||
		strings.HasPrefix(name, "claude-4-sonnet") ||
		strings.HasPrefix(name, "claude-4.5-sonnet"):
		return 50
	case strings.HasPrefix(name, "claude-opus-4") ||
		strings.HasPrefix(name, "claude-4-opus") ||
		strings.HasPrefix(name, "claude-4.1-opus") ||
		strings.HasPrefix(name, "claude-4.5-opus"):
		return 40
	case strings.HasPrefix(name, "claude-3-7-sonnet") || strings.HasPrefix(name, "claude-3.7-sonnet"):
		return 30
	case strings.HasPrefix(name, "claude-3-5-sonnet") || strings.HasPrefix(name, "claude-3.5-sonnet"):
		return 25
	default:
		return 15
	}
}

func extractClaudeVersion(lower string) (major, minor, date int) {
	name := lower
	if slash := strings.LastIndex(lower, "/"); slash >= 0 {
		name = lower[slash+1:]
	}
	name = strings.TrimPrefix(name, "claude-")
	tokens := strings.FieldsFunc(name, func(r rune) bool {
		return r == '-' || r == '.' || r == '_' || r == ':'
	})
	hasLatest := false
	var nums []int
	for _, tok := range tokens {
		if tok == "latest" {
			hasLatest = true
			continue
		}
		n, err := strconv.Atoi(tok)
		if err != nil {
			continue
		}
		if len(tok) == 8 && n >= 20200000 {
			if n > date {
				date = n
			}
			continue
		}
		if n >= 0 && n < 100 {
			nums = append(nums, n)
		}
	}
	if len(nums) >= 1 {
		major = nums[0]
	}
	if len(nums) >= 2 {
		minor = nums[1]
	}
	if hasLatest && date == 0 {
		date = 99999999
	}
	return major, minor, date
}
