package config

import (
	"errors"
	"net/url"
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
	OpusModel       string
	SonnetModel     string
	HaikuModel      string
	TargetOS        string
	AuthMode        AuthMode
	AllowEmptyModel bool
	WorkspaceDir    string
	Locale          string
	PresetPrefs     map[string]bool
	ManagedPresets  []string
}

func containsControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// NormalizeWriteOptions trims whitespace from all WriteOptions fields and validates
// that BaseURL and APIKey are non-empty (and Model unless AllowEmptyModel is true)
// without rewriting URLs or performing network checks.
func NormalizeWriteOptions(opts WriteOptions) (WriteOptions, error) {
	opts.BaseURL = strings.TrimSpace(opts.BaseURL)
	opts.APIKey = strings.TrimSpace(opts.APIKey)
	opts.Model = strings.TrimSpace(opts.Model)
	opts.OpusModel = strings.TrimSpace(opts.OpusModel)
	opts.SonnetModel = strings.TrimSpace(opts.SonnetModel)
	opts.HaikuModel = strings.TrimSpace(opts.HaikuModel)
	opts.TargetOS = strings.TrimSpace(opts.TargetOS)
	opts.AuthMode = AuthMode(strings.ToLower(strings.TrimSpace(string(opts.AuthMode))))
	if opts.BaseURL == "" || opts.APIKey == "" || (!opts.AllowEmptyModel && opts.Model == "") {
		if opts.AllowEmptyModel {
			return opts, errors.New(i18n.T("BaseURL 和 APIKey 均不能为空", "BaseURL and APIKey must both be non-empty"))
		}
		return opts, errors.New(i18n.T("BaseURL、APIKey 和 Model 均不能为空", "BaseURL, APIKey, and Model must all be non-empty"))
	}
	if containsControlChar(opts.BaseURL) || containsControlChar(opts.APIKey) || containsControlChar(opts.Model) ||
		containsControlChar(opts.OpusModel) || containsControlChar(opts.SonnetModel) || containsControlChar(opts.HaikuModel) {
		return opts, errors.New(i18n.T("配置字段不能包含换行符或控制字符", "Configuration fields must not contain newlines or control characters"))
	}
	return opts, nil
}

// WriteResult describes what paths were written and where the backup lives.
type WriteResult struct {
	WrittenPaths    []string
	BackupDir       string
	Warnings        []string
	AppliedDefaults []string
	ManagedPresets  []string
	BaseURL         string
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
	OpusModel   string
	SonnetModel string
	HaikuModel  string
	AuthMode    AuthMode
	GitBashPath string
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
	OpusModel      string          `json:"opus_model,omitempty"`
	SonnetModel    string          `json:"sonnet_model,omitempty"`
	HaikuModel     string          `json:"haiku_model,omitempty"`
	AuthMode       AuthMode        `json:"auth_mode,omitempty"`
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

// OfficialLoginPathProvider optionally reports all file paths that PrepareOfficialLogin
// may mutate (including files intentionally excluded from TargetPaths/manifest.json such as
// Codex's auth.json) so callers can capture an in-memory PreLoginSnapshot for rollback.
type OfficialLoginPathProvider interface {
	OfficialLoginPaths() []string
}

// PresetSyncer optionally exposes declarative toggleable presets and applies/retracts them
// offline with first-touch backup protection without mutating auth credentials.
type PresetSyncer interface {
	PresetItems(targetOS, locale string, prefs map[string]bool) []PresetItem
	ApplyPresets(opts PresetSyncOptions) (*WriteResult, error)
}

// OfficialLoginSnapshotPaths returns the deduplicated list of paths to snapshot in memory
// before running PrepareOfficialLogin.
func OfficialLoginSnapshotPaths(w Writer) []string {
	if w == nil {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	add := func(paths []string) {
		for _, p := range paths {
			trimmed := strings.TrimSpace(p)
			if trimmed == "" {
				continue
			}
			if _, ok := seen[trimmed]; ok {
				continue
			}
			seen[trimmed] = struct{}{}
			out = append(out, trimmed)
		}
	}
	if prov, ok := w.(OfficialLoginPathProvider); ok {
		add(prov.OfficialLoginPaths())
		return out
	}
	add(w.TargetPaths())
	return out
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

// ReadLiveProfile reads the active API key profile from w permissively (requiring BaseURL + APIKey).
func ReadLiveProfile(w Writer) *CurrentConfig {
	if w == nil {
		return nil
	}
	if lr, ok := w.(LiveProfileReader); ok {
		if cfg, err := lr.ReadLiveProfile(); err == nil && cfg != nil &&
			strings.TrimSpace(cfg.BaseURL) != "" && strings.TrimSpace(cfg.APIKey) != "" {
			return cfg
		}
		return nil
	}
	if cfg, err := w.ReadCurrent(); err == nil && cfg != nil &&
		strings.TrimSpace(cfg.BaseURL) != "" && strings.TrimSpace(cfg.APIKey) != "" {
		return cfg
	}
	return nil
}

func parseOrigin(raw string) (scheme, host, port string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", "", false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.User != nil {
		return "", "", "", false
	}
	scheme = strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return "", "", "", false
	}
	host = strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return "", "", "", false
	}
	port = strings.TrimSpace(u.Port())
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return scheme, host, port, true
}

// SameOrigin reports whether two HTTP(S) URLs share the exact same origin
// (scheme + lowercase hostname + effective port), rejecting empty schemes/hosts
// or URLs carrying userinfo credentials.
func SameOrigin(a, b string) bool {
	sa, ha, pa, okA := parseOrigin(a)
	sb, hb, pb, okB := parseOrigin(b)
	return okA && okB && sa == sb && ha == hb && pa == pb
}
