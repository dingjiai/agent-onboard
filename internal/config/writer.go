package config

import (
	"errors"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

// AuthMode specifies how an API key/token is sent and persisted for an agent.
type AuthMode string

const (
	AuthModeDefault AuthMode = ""
	AuthModeXAPIKey AuthMode = "x_api_key"
	AuthModeBearer  AuthMode = "bearer"
)

// DefaultPreview describes a single out-of-box default that a Writer will apply
// (or leave untouched if already configured by the user).
type DefaultPreview struct {
	Key        string
	Label      string
	AlreadySet bool
	Tier       int
}

// WriteOptions holds the connection elements, authentication mode, and platform facts
// to apply to a client configuration.
type WriteOptions struct {
	BaseURL         string
	APIKey          string
	Model           string
	TargetOS        string
	AuthMode        AuthMode
	GitBashPath     string
	AllowEmptyModel bool
}

// NormalizeWriteOptions trims whitespace from all WriteOptions fields and validates
// that BaseURL and APIKey are non-empty (and Model unless AllowEmptyModel is true).
func NormalizeWriteOptions(opts WriteOptions) (WriteOptions, error) {
	opts.BaseURL = strings.TrimSpace(opts.BaseURL)
	opts.APIKey = strings.TrimSpace(opts.APIKey)
	opts.Model = strings.TrimSpace(opts.Model)
	opts.TargetOS = strings.TrimSpace(opts.TargetOS)
	opts.AuthMode = AuthMode(strings.ToLower(strings.TrimSpace(string(opts.AuthMode))))
	opts.GitBashPath = strings.TrimSpace(opts.GitBashPath)
	if opts.BaseURL == "" || opts.APIKey == "" || (!opts.AllowEmptyModel && opts.Model == "") {
		if opts.AllowEmptyModel {
			return opts, errors.New(i18n.T("BaseURL 和 APIKey 均不能为空", "BaseURL and APIKey must both be non-empty"))
		}
		return opts, errors.New(i18n.T("BaseURL、APIKey 和 Model 均不能为空", "BaseURL, APIKey, and Model must all be non-empty"))
	}
	return opts, nil
}

// WriteResult describes what paths were written and where the backup lives.
type WriteResult struct {
	WrittenPaths    []string
	BackupDir       string
	Warnings        []string
	AppliedDefaults []string
	BaseURL         string
	URLCorrected    bool
}

// RestoreOptions controls configuration rollback behavior.
type RestoreOptions struct {
	Force bool
}

// CurrentConfig captures the currently configured connection details read back from disk.
type CurrentConfig struct {
	BaseURL     string
	APIKey      string
	Model       string
	AuthMode    AuthMode
	GitBashPath string
}

// BaselineOptions holds platform-level facts used to initialize credential-free
// baseline configuration (such as onboarding flags, sandbox defaults, and Git Bash path).
type BaselineOptions struct {
	TargetOS    string
	GitBashPath string
}

// BaselineWriter is an optional interface implemented by Writers that support
// idempotent, Set-if-Absent platform baseline initialization without credentials.
type BaselineWriter interface {
	EnsureBaseline(opts BaselineOptions) (*WriteResult, error)
}

type CredentialState string

const (
	CredUnconfigured  CredentialState = "unconfigured"
	CredOfficialOAuth CredentialState = "official_oauth"
	CredAPIKey        CredentialState = "api_key"
	CredConflict      CredentialState = "conflict"
)

// AuthStatus describes a read-only, secret-free snapshot of on-disk auth state.
type AuthStatus struct {
	State          CredentialState `json:"state"`
	BaseURL        string          `json:"base_url,omitempty"`
	Model          string          `json:"model,omitempty"`
	KeyConfigured  bool            `json:"key_configured,omitempty"`
	OAuthPresent   bool            `json:"oauth_present,omitempty"`
	ConflictReason string          `json:"conflict_reason,omitempty"`
}

// AuthInspector inspects on-disk OAuth/API-key/conflict states without exposing secrets.
type AuthInspector interface {
	InspectAuth() (AuthStatus, error)
}

// OfficialLoginPreparer safely clears conflicting third-party API Key / Base URL fields
// before official OAuth login while preserving platform baselines.
type OfficialLoginPreparer interface {
	PrepareOfficialLogin() (*WriteResult, error)
}

// LiveProfileReader reads the currently active on-disk API key profile permissively
// (requiring BaseURL and APIKey, allowing an empty Model) so hand-edited configs can
// be snapshotted losslessly before switching to official OAuth.
type LiveProfileReader interface {
	ReadLiveProfile() (*CurrentConfig, error)
}

// Writer is the unified 7-method configuration contract implemented per AI coding client.
type Writer interface {
	ClientID() string
	TargetPaths() []string
	BackupDir() string
	PreviewDefaults(targetOS string) ([]DefaultPreview, error)
	Write(opts WriteOptions) (*WriteResult, error)
	Restore(opts RestoreOptions) error
	ReadCurrent() (*CurrentConfig, error)
}
