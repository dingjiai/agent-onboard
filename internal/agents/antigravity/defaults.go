package antigravity

import "github.com/dingjiai/agent-onboard/internal/catalog"

const (
	TargetID            = catalog.ComponentAntigravityCLI
	AuthScope           = catalog.AuthScopeAntigravityCLI
	BinaryName          = "agy"
	DefaultBaseURL      = "https://generativelanguage.googleapis.com"
	DefaultModel        = "gemini-2.5-pro"
	ManagedSubdir       = "agents/antigravity-cli/bin"
	settingsFileName    = "settings.json"
	envFileName         = ".agent-onboard.env"
	baselineFileName    = "env_baseline.json"
	oauthTokenFileName  = "antigravity-oauth-token"
	envKeyAPIKey        = "GEMINI_API_KEY"
	envKeyBaseURL       = "GOOGLE_GEMINI_BASE_URL"
	providerValueGemini = "gemini"
)
