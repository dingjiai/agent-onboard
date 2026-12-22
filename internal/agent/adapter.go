package agent

import (
	"context"
	"net/http"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/verify"
)

// ModelRanker is an optional interface implemented by adapters to rank available
// provider model IDs from most to least recommended for diagnostic & picker UIs.
type ModelRanker interface {
	RankModels(models []string) []string
}

// LaunchEnvProvider is an optional interface implemented by adapters that inject
// target-specific child-process environment variables at workspace launch time.
type LaunchEnvProvider interface {
	LaunchEnv(deps RuntimeDeps) (extra map[string]string, unset []string)
}

// Meta describes static capabilities and security metadata for a first-class AI coding target.
type Meta struct {
	ID                 string
	Kind               catalog.TargetKind
	AuthScope          string
	DisplayName        string
	ShortDesc          string
	BinaryName         string
	NpmPackage         string
	ManagedSubdir      string
	InstallSourceLabel string
	Protocol           provider.Protocol
	SensitiveFileNames []string
	SecretEnvVars      []string
	ConflictEnvVars    []string
	SupportsLiveVerify bool
}

// RuntimeDeps carries injectable runtime dependencies from Engine into Adapter methods
// so adapters remain pure, testable, and isolated from host state.
type RuntimeDeps struct {
	AppHome              string
	ConfigHomeOverride   string
	NpmRegistry          string
	NpmRegistries        []string
	TargetOS             string
	TargetArch           string
	TargetVersion        string
	UsingManagedNode     bool
	HTTPClient           *http.Client
	ProxyConfig          *netutil.ProxyConfig
	PathStore            install.PathStore
	MachinePathStore     install.PathStore
	Runner               install.CommandRunner
	LookPath             func(file string) (string, error)
	LookToolFn           func(ctx context.Context, name string, extraDirs []string, versionArg string) (string, string, bool)
	LookupEnv            func(name string) string
	ConfigWriterOverride config.Writer
	SkipConfigRead       bool
	LogInfo              func(string)
}

// ConfigSnapshot caches read-only configuration metadata gathered during detection
// so inspection views never re-read config files from disk a second time.
type ConfigSnapshot struct {
	ConfigDir       string
	ConfigPaths     []string
	ConfigExists    bool
	Configured      bool
	BaseURL         string
	Model           string
	OpusModel       string
	SonnetModel     string
	HaikuModel      string
	AuthMode        config.AuthMode
	KeyConfigured   bool
	CredentialState config.CredentialState
	OAuthConfigured bool
	ConflictReason  string
}

// DetectResult summarizes per-target environment detection findings.
type DetectResult struct {
	TargetID       string
	Installed      bool
	Managed        bool
	Version        string
	Location       string
	Configured     bool
	NeedsInstall   bool
	ConfigSnapshot *ConfigSnapshot
	InstallNotice  *detect.CheckItem
	CheckItems     []detect.CheckItem
	ExtraNotes     []string
}

// WrapUpInfo provides target-specific post-onboarding launch instructions and warnings.
type WrapUpInfo struct {
	LaunchCommand    string
	SamplePrompt     string
	ExtraLaunchNotes []string
	PrereqWarnings   []string
}

// Adapter is the narrow 8-method extension contract implemented per first-class AI target.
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
