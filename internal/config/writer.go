package config

// AuthMode controls how Codex stores the API key.
// Both modes are implemented behind a single option so VM testing can verify
// compatibility with the latest Codex CLI and Codex App before locking one default.
type AuthMode string

const (
	AuthModeAuthJSON    AuthMode = "auth_json"
	AuthModeBearerToken AuthMode = "bearer_token"
)

// WriteOptions holds the connection elements to apply to a client configuration.
type WriteOptions struct {
	BaseURL  string
	APIKey   string
	Model    string
	AuthMode AuthMode
}

// WriteResult describes what paths were written and where the backup lives.
type WriteResult struct {
	WrittenPaths []string
	BackupDir    string
	AuthMode     AuthMode
}

// RestoreOptions controls configuration rollback behavior.
type RestoreOptions struct {
	Force bool
}

// CurrentConfig captures the currently configured connection details read back from disk.
type CurrentConfig struct {
	BaseURL  string
	APIKey   string
	Model    string
	AuthMode AuthMode
}

// Writer is the strategy interface implemented per AI coding client.
type Writer interface {
	ClientID() string
	TargetPaths(mode AuthMode) []string
	Write(opts WriteOptions) (*WriteResult, error)
	Restore(opts RestoreOptions) error
	ReadCurrent() (*CurrentConfig, error)
}
