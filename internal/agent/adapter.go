package agent

import (
	"context"
	"net/http"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/verify"
)

// CompanionMeta describes an optional companion desktop application paired with an agent
// (for example, Codex App alongside Codex CLI).
type CompanionMeta struct {
	ID          string   // Component ID, e.g. "codex-app"
	Name        string   // Short label for summary rows, e.g. "Codex App"
	DisplayName string   // Full UI label, e.g. "Codex App（桌面端）"
	Description string   // User-facing description in component lists
	ManualGuide []string // Fallback manual installation instructions
}

// CompanionDetector is an optional interface implemented by adapters that declare
// Meta().Companion and support read-only detection of that companion desktop app.
type CompanionDetector interface {
	DetectCompanion(ctx context.Context) (found bool, location string)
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

// DetectResult summarizes per-agent environment detection findings.
type DetectResult struct {
	AgentID        string
	Installed      bool
	Version        string
	BinaryPath     string
	CompanionFound bool
	CompanionPath  string
	Configured     bool
	NeedsInstall   bool
	InstallNotice  *detect.CheckItem
	CheckItems     []detect.CheckItem
	ExtraNotes     []string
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
