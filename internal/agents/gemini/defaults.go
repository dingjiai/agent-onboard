package gemini

import "github.com/dingjiai/agent-onboard/internal/catalog"

const (
	AgentID        = catalog.ComponentGeminiCLI
	TargetID       = catalog.ComponentGeminiCLI
	AuthScope      = catalog.AuthScopeGeminiCLI
	BinaryName     = "gemini"
	NpmPackage     = "@google/gemini-cli"
	ManagedSubdir  = "agents/gemini-cli/npm"
	DefaultBaseURL = "https://generativelanguage.googleapis.com"
	FallbackModel  = "gemini-2.5-flash"

	settingsFileName   = "settings.json"
	envFileName        = ".env"
	oauthCredsFileName = "oauth_creds.json"
	accountsFileName   = "google_accounts.json"

	authTypeAPIKey = "gemini-api-key"
	authTypeOAuth  = "oauth-personal"
)
