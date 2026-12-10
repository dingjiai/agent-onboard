package agent

import (
	"context"
	"net/http"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/verify"
)

// CompanionMeta describes an optional companion desktop application paired with an agent
// (for example, Codex App alongside Codex CLI).
type CompanionMeta struct {
	ID               string   // Component ID, e.g. "codex-app"
	Name             string   // Short label for summary rows & sub-tabs, e.g. "Codex App"
	DisplayName      string   // Full UI label, e.g. "Codex App（桌面端）"
	Description      string   // User-facing description in component lists
	SharedConfigNote string   // Subtle hint when companion shares config with CLI
	Platforms        []string // Supported GOOS values (e.g. ["windows"]); empty means all
	ManualGuide      []string // Fallback manual installation instructions
}

// ClientVariantMeta describes a user-selectable client form offered by an agent
// (e.g. Codex CLI / Codex App under Codex, or Claude Code under Claude).
type ClientVariantMeta struct {
	ID               string
	Kind             string // "cli" or "app"
	Name             string
	LaunchLabel      string
	SupportsUpdate   bool
	RequiresNode     bool
	RequiresGitBash  bool
	SharedConfigNote string
	Platforms        []string
}

// CompanionDetector is an optional interface implemented by adapters that declare
// Meta().Companion and support read-only detection of that companion desktop app.
type CompanionDetector interface {
	DetectCompanion(ctx context.Context) (found bool, location string)
}

// ModelRanker is an optional interface implemented by adapters to rank available
// provider model IDs from most to least recommended for diagnostic & picker UIs.
type ModelRanker interface {
	RankModels(models []string) []string
}

// Meta describes static capabilities and security metadata for an AI coding agent adapter.
type Meta struct {
	ID                 string
	DisplayName        string
	ShortDesc          string
	BinaryName         string
	NpmPackage         string
	ManagedSubdir      string
	InstallSourceLabel string
	MinNodeMajor       int
	NeedsGitBash       bool
	Protocol           provider.Protocol
	SensitiveFileNames []string
	ExcludedDirNames   []string
	SecretEnvVars      []string
	ConflictEnvVars    []string
	SupportsLiveVerify bool
	Companion          *CompanionMeta
}

// EffectiveClients returns the platform-filtered client variants for this agent,
// derived strictly from Meta and Meta.Companion as the single source of truth.
func (m Meta) EffectiveClients(targetOS string) []ClientVariantMeta {
	cliName := strings.TrimSpace(m.DisplayName)
	if cliName == "" {
		cliName = m.ID
	}
	raw := []ClientVariantMeta{{
		ID:              m.ID,
		Kind:            "cli",
		Name:            cliName,
		LaunchLabel:     i18n.T("打开 ", "Open ") + cliName,
		SupportsUpdate:  strings.TrimSpace(m.NpmPackage) != "",
		RequiresNode:    m.MinNodeMajor > 0,
		RequiresGitBash: m.NeedsGitBash,
	}}
	if comp := m.Companion; comp != nil {
		compName := strings.TrimSpace(comp.Name)
		if compName == "" {
			compName = comp.DisplayName
		}
		plats := comp.Platforms
		if len(plats) == 0 {
			plats = []string{"windows"}
		}
		raw = append(raw, ClientVariantMeta{
			ID:               comp.ID,
			Kind:             "app",
			Name:             compName,
			LaunchLabel:      i18n.T("打开 ", "Open ") + compName,
			SupportsUpdate:   false,
			SharedConfigNote: comp.SharedConfigNote,
			Platforms:        plats,
		})
	}

	normOS := strings.ToLower(strings.TrimSpace(targetOS))
	out := make([]ClientVariantMeta, 0, len(raw))
	for _, c := range raw {
		if len(c.Platforms) > 0 && normOS != "" {
			matched := false
			for _, p := range c.Platforms {
				if strings.EqualFold(strings.TrimSpace(p), normOS) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}

// RuntimeDeps carries injectable runtime dependencies from Engine into Adapter methods
// so adapters remain pure, testable, and isolated from host state.
type RuntimeDeps struct {
	AppHome              string
	ConfigHomeOverride   string
	NpmRegistry          string
	NpmRegistries        []string
	TargetOS             string
	UsingManagedNode     bool
	HTTPClient           *http.Client
	ProxyConfig          *netutil.ProxyConfig
	PathStore            install.PathStore
	MachinePathStore     install.PathStore
	Runner               install.CommandRunner
	LookPath             func(file string) (string, error)
	LookToolFn           func(ctx context.Context, name string, extraDirs []string, versionArg string) (string, string, bool)
	DetectAppFn          func(ctx context.Context) (bool, string)
	ConfigWriterOverride config.Writer
}

// ConfigSnapshot caches read-only configuration metadata gathered during detection
// so inspection views never re-read config files from disk a second time.
type ConfigSnapshot struct {
	ConfigDir       string
	ConfigPaths     []string
	ConfigExists    bool
	HasBackup       bool
	Configured      bool
	BaseURL         string
	Model           string
	KeyConfigured   bool
	CredentialState config.CredentialState
	OAuthConfigured bool
	ConflictReason  string
	NetworkMode     config.NetworkMode
	ProxyURL        string
	OfflineTuning   bool
}

// DetectResult summarizes per-agent environment detection findings.
type DetectResult struct {
	AgentID          string
	Installed        bool
	Version          string
	BinaryPath       string
	CompanionFound   bool
	CompanionPath    string
	CompanionVersion string
	Configured       bool
	NeedsInstall     bool
	ConfigSnapshot   *ConfigSnapshot
	InstallNotice    *detect.CheckItem
	CheckItems       []detect.CheckItem
	ExtraNotes       []string
}

// WrapUpInfo provides agent-specific post-onboarding launch instructions and warnings.
type WrapUpInfo struct {
	LaunchCommand    string
	SamplePrompt     string
	ExtraLaunchNotes []string
	CompanionTitle   string
	CompanionLines   []string
	PrereqWarnings   []string
}

// Adapter is the narrow 8-method extension contract implemented per AI coding agent.
type Adapter interface {
	Meta() Meta
	ConfigHome(deps RuntimeDeps) (string, error)
	Detect(ctx context.Context, deps RuntimeDeps, host *detect.Report) (*DetectResult, error)
	Install(ctx context.Context, deps RuntimeDeps, det *DetectResult, st *state.State) error
	Config(deps RuntimeDeps) (config.Writer, error)
	SelectModel(models []string) (selected string, isFallback bool)
	Verify(ctx context.Context, deps RuntimeDeps, cfg *config.CurrentConfig) (*verify.ProbeResult, error)
	WrapUpHints(det *DetectResult, writeRes *config.WriteResult) WrapUpInfo
}
