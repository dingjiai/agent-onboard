package catalog

import (
	"slices"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

// DriverKind identifies the installation and probing backend for a GlobalCatalog component.
type DriverKind string

const (
	DriverNpm         DriverKind = "npm"
	DriverMSStore     DriverKind = "msstore"
	DriverMacApp      DriverKind = "macos-app"
	DriverPortableZip DriverKind = "portable-zip"
	DriverPortableGit DriverKind = "portable-git"
	DriverAntigravity DriverKind = "antigravity"
)

// ComponentRole distinguishes primary AI assistant targets from shared runtime/recommended tools.
type ComponentRole string

const (
	RoleApp     ComponentRole = "app"
	RoleRuntime ComponentRole = "runtime"
)

// TargetKind distinguishes terminal CLI targets from desktop GUI applications.
type TargetKind string

const (
	TargetKindCLI TargetKind = "cli"
	TargetKindApp TargetKind = "app"
)

// Canonical environment states for Card 1 (strict 3-state iron law).
const (
	EnvStateMissing  = "missing"
	EnvStateOutdated = "outdated"
	EnvStateLatest   = "latest"
)

// Canonical component / target IDs.
const (
	ComponentCodexCLI       = "codex-cli"
	ComponentCodexApp       = "codex-app"
	ComponentClaudeCLI      = "claude-cli"
	ComponentAntigravityCLI = "antigravity-cli"
	ComponentNode           = "node"
	ComponentGit            = "git"
	ComponentPwsh           = "pwsh"
	ComponentWT             = "wt"

	AuthScopeCodex          = "codex"
	AuthScopeClaudeCLI      = "claude-cli"
	AuthScopeAntigravityCLI = "antigravity-cli"
)

const (
	CodexCLIName          = "Codex CLI"
	CodexCLIBinary        = "codex"
	CodexCLINpmPackage    = "@openai/codex"
	CodexCLIManagedSubdir = "agents/codex-cli/npm"

	ClaudeCLIName          = "Claude Code CLI"
	ClaudeCLIBinary        = "claude"
	ClaudeCLINpmPackage    = "@anthropic-ai/claude-code"
	ClaudeCLIManagedSubdir = "agents/claude-cli/npm"

	// Conservative fallback/probe model IDs shared by protocol probes and agent adapters.
	DefaultCodexModel       = "gpt-6.2-sol"
	DefaultClaudeModel      = "claude-sonnet-5-5"
	DefaultAntigravityModel = "gemini-4-hydrogen"
)

// Verified pinned release constants for deterministic, zero-metadata-dependency installs.
const (
	PinnedNodeLTSBaseline = "26.15.0"

	PinnedGitTag         = "v2.56.1.windows.2"
	PinnedGitVersion     = "2.56.1.2"
	PinnedGitSHA256AMD64 = "61c3b2828a05e801c8b0f70abfd6df3d8af8c25dfd117d96aadb28f6f326f391"
	PinnedGitSHA256ARM64 = "6f417e0941afd7fb2db81ffea2984bb77b8df23e595cb183bc38fb3b6d43e30e"

	PinnedPwshTag         = "v7.7.1"
	PinnedPwshVersion     = "7.7.1"
	PinnedPwshSHA256AMD64 = "8f4c3878c8da9a5a599c23294fd585ab3c4269a4ec140cf18b7904cdca132a48"
	PinnedPwshSHA256ARM64 = "b0717912547d5ec7c1cf02ab61543fe1034ac6d1e91a4bba96d317cab5b9fe42"

	StoreProductIDCodexApp = "9PLM9XGG6VKS"
	StoreProductIDWT       = "9N0DX20HK701"

	AppxNameCodexApp = "OpenAI.Codex"
	AppxNameWT       = "Microsoft.WindowsTerminal"

	MacAppNameCodexApp        = "Codex.app"
	MacAppCompatNameChatGPT   = "ChatGPT.app"
	MacBundleIDCodexApp       = "com.openai.codex"
	MacTeamIDCodexApp         = "2DC432GLL2"
	MacAppcastURLCodexApp     = "https://persistent.oaistatic.com/codex-app-prod/appcast.xml"
	MacMinVersionCodexApp     = "13.0"
	MacURLOverrideEnvCodexApp = "AGENT_ONBOARD_CODEX_APP_URL"
)

// Mirror pools for portable runtime downloads and npm registries (single source of truth).
var (
	DefaultNpmRegistries = []string{
		"https://registry.npmjs.org",
		"https://registry.npmmirror.com",
		"https://mirrors.cloud.tencent.com/npm",
	}
	DefaultNodeMirrors = []string{
		"https://nodejs.org/dist",
		"https://npmmirror.com/mirrors/node",
		"https://mirrors.cloud.tencent.com/nodejs-release",
		"https://mirrors.tuna.tsinghua.edu.cn/nodejs-release",
	}
	DefaultGitMirrors = []string{
		"https://github.com/git-for-windows/git/releases/download",
		"https://registry.npmmirror.com/-/binary/git-for-windows",
		"https://npmmirror.com/mirrors/git-for-windows",
	}
	DefaultPwshMirrors = []string{
		"https://github.com/PowerShell/PowerShell/releases/download",
		"https://gh-proxy.com/https://github.com/PowerShell/PowerShell/releases/download",
		"https://gh-proxy.org/https://github.com/PowerShell/PowerShell/releases/download",
	}
	DefaultAntigravityMirrors = []string{
		"https://mirror.dingjiai.com/antigravity-cli/manifests",
		"https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests",
	}
)

// NpmRegistryProbeURL returns the standard npm health-check endpoint (/-/ping)
// for a registry base URL so registries without a bare root landing page
// (such as Tencent Cloud's /npm mirror) report reachability accurately.
func NpmRegistryProbeURL(base string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(base), "/")
	if trimmed == "" {
		return ""
	}
	if strings.HasSuffix(trimmed, "/-/ping") {
		return trimmed
	}
	return trimmed + "/-/ping"
}

// MacAppSpec holds macOS .app bundle metadata for components that support DriverMacApp.
type MacAppSpec struct {
	AppNames       []string // Allowlisted .app names; AppNames[0] is the canonical managed install name.
	BundleID       string   // Exact required CFBundleIdentifier.
	TeamID         string   // Pinned Apple Developer TeamIdentifier.
	AppcastURL     string   // Default Sparkle appcast.xml feed URL.
	MinVersion     string   // Fallback minimum macOS product version (e.g. "13.0").
	URLOverrideEnv string   // Optional environment variable overriding AppcastURL.
}

// ComponentSpec defines a single component in GlobalCatalog (single source of truth
// for probing, version comparison, mirror racing, installation, update, and uninstall).
type ComponentSpec struct {
	ID            string
	DisplayName   string
	Role          ComponentRole
	Driver        DriverKind
	Platforms     []string
	BinaryName    string
	ManagedSubdir string

	// npm driver fields
	NpmPackage string

	// portable-zip / portable-git driver fields
	PinnedVersion    string
	PinnedTag        string
	Mirrors          []string
	PinnedSHA256     map[string]string
	StripTopDir      bool
	PathSubdir       string
	DynamicRemoteVer bool

	// msstore driver fields
	StoreProductID      string
	AppxPackageName     string
	MainPackageKeywords []string
	DirectFallbackBase  string

	// macos-app driver metadata (nil for components without a macOS .app bundle)
	MacApp *MacAppSpec
}

// SupportsPlatform reports whether this component is applicable on goos (empty means all).
func (c ComponentSpec) SupportsPlatform(goos string) bool {
	return supportsPlatformArch(c.Platforms, goos, "")
}

// SupportsTarget reports whether this component is applicable on the given OS/architecture pair.
func (c ComponentSpec) SupportsTarget(goos, goarch string) bool {
	return supportsPlatformArch(c.Platforms, goos, goarch)
}

// EffectiveDriver returns the OS-specific installation/probing driver for this component.
func (c ComponentSpec) EffectiveDriver(goos string) DriverKind {
	if strings.EqualFold(strings.TrimSpace(goos), "darwin") && c.MacApp != nil && strings.TrimSpace(c.MacApp.BundleID) != "" {
		return DriverMacApp
	}
	return c.Driver
}

// SupportsVersionHistory reports whether this component supports on-demand historical version installs.
func (c ComponentSpec) SupportsVersionHistory() bool {
	return c.Role == RoleApp && c.Driver == DriverNpm && strings.TrimSpace(c.NpmPackage) != ""
}

// DepRequirement declares a required runtime dependency and its minimum launch version floor.
type DepRequirement struct {
	ComponentID string
	MinVersion  string
}

// RecommendedDep declares an optional recommended dependency and its rationale for a Target.
type RecommendedDep struct {
	ComponentID string
	ReasonZH    string
	ReasonEN    string
}

// Reason returns the localized recommendation rationale.
func (r RecommendedDep) Reason() string {
	return i18n.T(r.ReasonZH, r.ReasonEN)
}

// TargetRecipe defines a first-class flat target_id, its visual group metadata,
// authentication scope, required dependencies, and orthogonal recommended dependencies.
type TargetRecipe struct {
	ID               string
	GroupID          string
	GroupName        string
	DisplayName      string
	ShortDescZH      string
	ShortDescEN      string
	Kind             TargetKind
	Platforms        []string
	MainComponentID  string
	AuthScope        string
	SharedAuthNote   bool
	SupportsDevAuth  bool
	DefaultBaseURL   string
	SupportsAuthMode bool
	ConfigFileLabel  string
	RequiredDeps     []DepRequirement
	RecommendedDeps  []RecommendedDep
}

// ShortDesc returns the localized short description of the target.
func (t TargetRecipe) ShortDesc() string {
	return i18n.T(t.ShortDescZH, t.ShortDescEN)
}

// SupportsPlatform reports whether this target is applicable on goos (empty means all).
func (t TargetRecipe) SupportsPlatform(goos string) bool {
	return supportsPlatformArch(t.Platforms, goos, "")
}

// SupportsTarget reports whether this target is applicable on the given OS/architecture pair.
func (t TargetRecipe) SupportsTarget(goos, goarch string) bool {
	return supportsPlatformArch(t.Platforms, goos, goarch)
}

func supportsPlatformArch(platforms []string, goos, goarch string) bool {
	if len(platforms) == 0 {
		return true
	}
	normOS := strings.ToLower(strings.TrimSpace(goos))
	if normOS == "" {
		return true
	}
	normArch := strings.ToLower(strings.TrimSpace(goarch))
	for _, p := range platforms {
		entry := strings.ToLower(strings.TrimSpace(p))
		if entry == "" {
			continue
		}
		if pOS, pArch, hasSlash := strings.Cut(entry, "/"); hasSlash {
			if pOS == normOS && (normArch == "" || pArch == normArch) {
				return true
			}
			continue
		}
		if entry == normOS {
			return true
		}
	}
	return false
}

// ComponentEval is the minimal evaluation snapshot of a single component used by
// ComputeTargetEnvState.
type ComponentEval struct {
	Installed       bool
	Version         string
	UpdateAvailable bool
}

// RequiredDepEval pairs a required dependency's detected state with its MinVersion floor.
type RequiredDepEval struct {
	ComponentEval
	MinVersion string
}

// MeetsMin reports whether this required dependency is installed and satisfies MinVersion.
func (d RequiredDepEval) MeetsMin() bool {
	if !d.Installed {
		return false
	}
	return MeetsMinVersion(d.Version, d.MinVersion)
}

// TargetEvalInput aggregates main program, required dependencies, and recommended dependencies
// for pure 3-state Card 1 computation. RecommendedDeps are intentionally ignored by the state machine.
type TargetEvalInput struct {
	Main            ComponentEval
	RequiredDeps    []RequiredDepEval
	RecommendedDeps []ComponentEval
}

// ComputeTargetEnvState implements the strict 3-state Card 1 iron law over
// R = RequiredDeps ∪ {Main}. Recommended dependencies are strictly orthogonal and
// never affect envState or canLaunch.
func ComputeTargetEnvState(in TargetEvalInput) (envState string, canLaunch bool) {
	if !in.Main.Installed {
		return EnvStateMissing, false
	}
	for _, dep := range in.RequiredDeps {
		if !dep.MeetsMin() {
			return EnvStateMissing, false
		}
	}
	if in.Main.UpdateAvailable {
		return EnvStateOutdated, true
	}
	for _, dep := range in.RequiredDeps {
		if dep.UpdateAvailable {
			return EnvStateOutdated, true
		}
	}
	return EnvStateLatest, true
}

// ResolveAlias maps short CLI aliases ("codex", "claude", "git-bash") to canonical
// catalog / target IDs ("codex-cli", "claude-cli", "git").
func ResolveAlias(raw string) string {
	norm := strings.ToLower(strings.TrimSpace(raw))
	switch norm {
	case "codex":
		return ComponentCodexCLI
	case "claude":
		return ComponentClaudeCLI
	case "antigravity", "agy":
		return ComponentAntigravityCLI
	case "git-bash":
		return ComponentGit
	default:
		return norm
	}
}

var (
	catalogOrder = []string{
		ComponentCodexCLI,
		ComponentClaudeCLI,
		ComponentAntigravityCLI,
		ComponentCodexApp,
		ComponentNode,
		ComponentGit,
		ComponentPwsh,
		ComponentWT,
	}

	globalCatalog = map[string]ComponentSpec{
		ComponentCodexCLI: {
			ID:               ComponentCodexCLI,
			DisplayName:      CodexCLIName,
			Role:             RoleApp,
			Driver:           DriverNpm,
			BinaryName:       CodexCLIBinary,
			ManagedSubdir:    CodexCLIManagedSubdir,
			NpmPackage:       CodexCLINpmPackage,
			Mirrors:          slices.Clone(DefaultNpmRegistries),
			DynamicRemoteVer: true,
		},
		ComponentClaudeCLI: {
			ID:               ComponentClaudeCLI,
			DisplayName:      ClaudeCLIName,
			Role:             RoleApp,
			Driver:           DriverNpm,
			BinaryName:       ClaudeCLIBinary,
			ManagedSubdir:    ClaudeCLIManagedSubdir,
			NpmPackage:       ClaudeCLINpmPackage,
			Mirrors:          slices.Clone(DefaultNpmRegistries),
			DynamicRemoteVer: true,
		},
		ComponentAntigravityCLI: {
			ID:               ComponentAntigravityCLI,
			DisplayName:      "Antigravity CLI",
			Role:             RoleApp,
			Driver:           DriverAntigravity,
			BinaryName:       "agy",
			ManagedSubdir:    "agents/antigravity-cli/bin",
			DynamicRemoteVer: true,
		},
		ComponentCodexApp: {
			ID:                  ComponentCodexApp,
			DisplayName:         "Codex App",
			Role:                RoleApp,
			Driver:              DriverMSStore,
			Platforms:           []string{"windows", "darwin/arm64"},
			StoreProductID:      StoreProductIDCodexApp,
			AppxPackageName:     AppxNameCodexApp,
			MainPackageKeywords: []string{"openai", "codex", "chatgpt"},
			DirectFallbackBase:  "https://persistent.oaistatic.com/codex-app-prod",
			MacApp: &MacAppSpec{
				AppNames:       []string{MacAppNameCodexApp, MacAppCompatNameChatGPT},
				BundleID:       MacBundleIDCodexApp,
				TeamID:         MacTeamIDCodexApp,
				AppcastURL:     MacAppcastURLCodexApp,
				MinVersion:     MacMinVersionCodexApp,
				URLOverrideEnv: MacURLOverrideEnvCodexApp,
			},
			DynamicRemoteVer: true,
		},
		ComponentNode: {
			ID:               ComponentNode,
			DisplayName:      "Node.js",
			Role:             RoleRuntime,
			Driver:           DriverPortableZip,
			BinaryName:       "node",
			ManagedSubdir:    "runtimes/node",
			PinnedVersion:    PinnedNodeLTSBaseline,
			Mirrors:          slices.Clone(DefaultNodeMirrors),
			StripTopDir:      true,
			DynamicRemoteVer: true,
		},
		ComponentGit: {
			ID:            ComponentGit,
			DisplayName:   "Git",
			Role:          RoleRuntime,
			Driver:        DriverPortableGit,
			Platforms:     []string{"windows"},
			BinaryName:    "git",
			ManagedSubdir: "runtimes/git",
			PathSubdir:    "cmd",
			PinnedTag:     PinnedGitTag,
			PinnedVersion: PinnedGitVersion,
			Mirrors:       slices.Clone(DefaultGitMirrors),
			PinnedSHA256: map[string]string{
				"amd64": PinnedGitSHA256AMD64,
				"arm64": PinnedGitSHA256ARM64,
			},
		},
		ComponentPwsh: {
			ID:            ComponentPwsh,
			DisplayName:   "PowerShell 7",
			Role:          RoleRuntime,
			Driver:        DriverPortableZip,
			Platforms:     []string{"windows"},
			BinaryName:    "pwsh",
			ManagedSubdir: "runtimes/pwsh",
			PinnedTag:     PinnedPwshTag,
			PinnedVersion: PinnedPwshVersion,
			Mirrors:       slices.Clone(DefaultPwshMirrors),
			PinnedSHA256: map[string]string{
				"amd64": PinnedPwshSHA256AMD64,
				"arm64": PinnedPwshSHA256ARM64,
			},
			StripTopDir: false,
		},
		ComponentWT: {
			ID:                  ComponentWT,
			DisplayName:         "Windows Terminal",
			Role:                RoleRuntime,
			Driver:              DriverMSStore,
			Platforms:           []string{"windows"},
			BinaryName:          "wt",
			StoreProductID:      StoreProductIDWT,
			AppxPackageName:     AppxNameWT,
			MainPackageKeywords: []string{"microsoft.windowsterminal"},
			DynamicRemoteVer:    true,
		},
	}

	targetRecipes = []TargetRecipe{
		{
			ID:               ComponentCodexCLI,
			GroupID:          "codex",
			GroupName:        "Codex",
			DisplayName:      CodexCLIName,
			ShortDescZH:      "OpenAI 协议 · 终端代码生成与编辑",
			ShortDescEN:      "OpenAI protocol · Terminal code generation & editing",
			Kind:             TargetKindCLI,
			MainComponentID:  ComponentCodexCLI,
			AuthScope:        AuthScopeCodex,
			SharedAuthNote:   true,
			SupportsDevAuth:  true,
			DefaultBaseURL:   "https://api.openai.com/v1",
			SupportsAuthMode: false,
			ConfigFileLabel:  "config.toml",
			RequiredDeps: []DepRequirement{
				{ComponentID: ComponentNode, MinVersion: "18.0.0"},
			},
			RecommendedDeps: []RecommendedDep{
				{
					ComponentID: ComponentGit,
					ReasonZH:    "提供 Git 版本控制与 diff 审查能力，让 Codex CLI 更好地管理代码变更。",
					ReasonEN:    "Provides Git version control and diff inspection so Codex CLI can manage code changes cleanly.",
				},
				{
					ComponentID: ComponentPwsh,
					ReasonZH:    "原生 UTF-8 编码并支持 && 链式命令，彻底避免旧版 Windows PowerShell 5.1 乱码与语法报错。",
					ReasonEN:    "Native UTF-8 encoding and && chaining, avoiding legacy Windows PowerShell 5.1 garbled text and syntax errors.",
				},
				{
					ComponentID: ComponentWT,
					ReasonZH:    "现代 GPU 加速终端，完整支持 Unicode 图标、真彩色渲染与多标签页工作区。",
					ReasonEN:    "Modern GPU-accelerated terminal with full Unicode, true-color, and multi-tab workspace support.",
				},
			},
		},
		{
			ID:               ComponentCodexApp,
			GroupID:          "codex",
			GroupName:        "Codex",
			DisplayName:      "Codex App",
			ShortDescZH:      "OpenAI 官方图形界面桌面端，与 Codex CLI 共用 ~/.codex 配置",
			ShortDescEN:      "Official OpenAI desktop GUI app sharing ~/.codex config with Codex CLI",
			Kind:             TargetKindApp,
			Platforms:        []string{"windows", "darwin/arm64"},
			MainComponentID:  ComponentCodexApp,
			AuthScope:        AuthScopeCodex,
			SharedAuthNote:   true,
			SupportsDevAuth:  false,
			DefaultBaseURL:   "https://api.openai.com/v1",
			SupportsAuthMode: false,
			ConfigFileLabel:  "config.toml",
			RequiredDeps:     nil,
			RecommendedDeps: []RecommendedDep{
				{
					ComponentID: ComponentGit,
					ReasonZH:    "为 Codex App 内置工作树、代码对比与提交操作提供完整的 Git 工具链。",
					ReasonEN:    "Provides the full Git toolchain for Codex App worktrees, diffs, and commits.",
				},
				{
					ComponentID: ComponentPwsh,
					ReasonZH:    "原生 UTF-8 与 && 语法支持，让 Codex App 执行本地命令更稳定、无乱码。",
					ReasonEN:    "Native UTF-8 and && syntax support for more reliable local command execution inside Codex App.",
				},
			},
		},
		{
			ID:               ComponentClaudeCLI,
			GroupID:          "claude",
			GroupName:        "Claude Code",
			DisplayName:      ClaudeCLIName,
			ShortDescZH:      "Anthropic 协议 · 长上下文终端编程助手",
			ShortDescEN:      "Anthropic protocol · Long-context terminal coding assistant",
			Kind:             TargetKindCLI,
			MainComponentID:  ComponentClaudeCLI,
			AuthScope:        AuthScopeClaudeCLI,
			SharedAuthNote:   false,
			SupportsDevAuth:  false,
			DefaultBaseURL:   "https://api.anthropic.com",
			SupportsAuthMode: true,
			ConfigFileLabel:  "settings.json",
			RequiredDeps: []DepRequirement{
				{ComponentID: ComponentNode, MinVersion: "22.0.0"},
			},
			RecommendedDeps: []RecommendedDep{
				{
					ComponentID: ComponentGit,
					ReasonZH:    "提供 Git 版本管理与便携 Git Bash，增强 Claude Code 执行 shell 脚本与仓库操作的兼容性。",
					ReasonEN:    "Provides Git version control and portable Git Bash for enhanced shell and repository compatibility.",
				},
				{
					ComponentID: ComponentPwsh,
					ReasonZH:    "原生 UTF-8 编码并支持 && 链式命令，彻底避免旧版 Windows PowerShell 5.1 乱码与语法报错。",
					ReasonEN:    "Native UTF-8 encoding and && chaining, avoiding legacy Windows PowerShell 5.1 garbled text and syntax errors.",
				},
				{
					ComponentID: ComponentWT,
					ReasonZH:    "现代 GPU 加速终端，提供更流畅的 Claude Code TUI 界面渲染与中文显示。",
					ReasonEN:    "Modern GPU-accelerated terminal for smoother Claude Code TUI rendering and Unicode display.",
				},
			},
		},
		{
			ID:               ComponentAntigravityCLI,
			GroupID:          "antigravity",
			GroupName:        "Antigravity",
			DisplayName:      "Antigravity CLI",
			ShortDescZH:      "Google Antigravity · 官方新一代终端 AI 编程助手",
			ShortDescEN:      "Google Antigravity · Official terminal AI coding agent",
			Kind:             TargetKindCLI,
			MainComponentID:  ComponentAntigravityCLI,
			AuthScope:        AuthScopeAntigravityCLI,
			SharedAuthNote:   true,
			SupportsDevAuth:  false,
			DefaultBaseURL:   "https://generativelanguage.googleapis.com",
			SupportsAuthMode: true,
			ConfigFileLabel:  "settings.json",
			RequiredDeps:     nil,
			RecommendedDeps: []RecommendedDep{
				{
					ComponentID: ComponentGit,
					ReasonZH:    "提供 Git 版本控制与代码差异审查能力，增强 Antigravity CLI 仓库协作体验。",
					ReasonEN:    "Provides Git version control and diff inspection for Antigravity CLI repository workflows.",
				},
				{
					ComponentID: ComponentPwsh,
					ReasonZH:    "原生 UTF-8 编码并支持 && 链式命令，彻底避免旧版 Windows PowerShell 5.1 乱码与语法报错。",
					ReasonEN:    "Native UTF-8 encoding and && chaining, avoiding legacy Windows PowerShell 5.1 garbled text and syntax errors.",
				},
				{
					ComponentID: ComponentWT,
					ReasonZH:    "现代 GPU 加速终端，提供更流畅的 Antigravity CLI TUI 界面渲染与中文显示。",
					ReasonEN:    "Modern GPU-accelerated terminal for smoother Antigravity CLI TUI rendering and Unicode display.",
				},
			},
		},
	}
)

// GetComponent returns a defensive copy of the ComponentSpec for id (resolving aliases).
func GetComponent(id string) (ComponentSpec, bool) {
	spec, ok := globalCatalog[ResolveAlias(id)]
	if !ok {
		return ComponentSpec{}, false
	}
	return cloneComponent(spec), true
}

// AllComponents returns all registered GlobalCatalog components in deterministic order.
func AllComponents() []ComponentSpec {
	out := make([]ComponentSpec, 0, len(catalogOrder))
	for _, id := range catalogOrder {
		if spec, ok := globalCatalog[id]; ok {
			out = append(out, cloneComponent(spec))
		}
	}
	return out
}

// GetTargetRecipe returns a defensive copy of the TargetRecipe for id (resolving aliases).
func GetTargetRecipe(id string) (TargetRecipe, bool) {
	want := ResolveAlias(id)
	for _, r := range targetRecipes {
		if r.ID == want {
			return cloneRecipe(r), true
		}
	}
	return TargetRecipe{}, false
}

// AllTargetRecipes returns all registered TargetRecipes in deterministic order.
func AllTargetRecipes() []TargetRecipe {
	out := make([]TargetRecipe, 0, len(targetRecipes))
	for _, r := range targetRecipes {
		out = append(out, cloneRecipe(r))
	}
	return out
}

func cloneComponent(c ComponentSpec) ComponentSpec {
	c.Platforms = slices.Clone(c.Platforms)
	c.Mirrors = slices.Clone(c.Mirrors)
	c.MainPackageKeywords = slices.Clone(c.MainPackageKeywords)
	if c.MacApp != nil {
		cp := *c.MacApp
		cp.AppNames = slices.Clone(c.MacApp.AppNames)
		c.MacApp = &cp
	}
	if c.PinnedSHA256 != nil {
		m := make(map[string]string, len(c.PinnedSHA256))
		for k, v := range c.PinnedSHA256 {
			m[k] = v
		}
		c.PinnedSHA256 = m
	}
	return c
}

func cloneRecipe(r TargetRecipe) TargetRecipe {
	r.Platforms = slices.Clone(r.Platforms)
	r.RequiredDeps = slices.Clone(r.RequiredDeps)
	r.RecommendedDeps = slices.Clone(r.RecommendedDeps)
	return r
}

// ExtractStorePackageInner extracts the package full name from a "Microsoft Store (<pkgFullName>)" location string.
func ExtractStorePackageInner(location string) (string, bool) {
	s := strings.TrimSpace(location)
	if !strings.HasPrefix(s, "Microsoft Store (") || !strings.HasSuffix(s, ")") {
		return "", false
	}
	inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, "Microsoft Store ("), ")"))
	if inner == "" {
		return "", false
	}
	return inner, true
}
