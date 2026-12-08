package config

// WriteOptions holds the connection elements to apply to a client configuration.
type WriteOptions struct {
	BaseURL string
	APIKey  string
	Model   string
}

// WriteResult describes what paths were written and where the backup lives.
type WriteResult struct {
	WrittenPaths []string
	BackupDir    string
	Warnings     []string
}

// RestoreOptions controls configuration rollback behavior.
type RestoreOptions struct {
	Force bool
}

// CurrentConfig captures the currently configured connection details read back from disk.
type CurrentConfig struct {
	BaseURL string
	APIKey  string
	Model   string
}

// Writer is the strategy interface implemented per AI coding client.
type Writer interface {
	ClientID() string
	TargetPaths() []string
	Write(opts WriteOptions) (*WriteResult, error)
	Restore(opts RestoreOptions) error
	ReadCurrent() (*CurrentConfig, error)
}
