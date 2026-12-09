package config

import (
	"errors"
	"strings"
)

// DefaultPreview describes a single out-of-box default that a Writer will apply
// (or leave untouched if already configured by the user).
type DefaultPreview struct {
	Key        string
	Label      string
	AlreadySet bool
	Tier       int
}

// WriteOptions holds the connection elements and generic platform facts
// to apply to a client configuration.
type WriteOptions struct {
	BaseURL  string
	APIKey   string
	Model    string
	TargetOS string
}

// NormalizeWriteOptions trims leading/trailing whitespace from all WriteOptions
// fields and validates that BaseURL, APIKey, and Model are non-empty.
func NormalizeWriteOptions(opts WriteOptions) (WriteOptions, error) {
	opts.BaseURL = strings.TrimSpace(opts.BaseURL)
	opts.APIKey = strings.TrimSpace(opts.APIKey)
	opts.Model = strings.TrimSpace(opts.Model)
	opts.TargetOS = strings.TrimSpace(opts.TargetOS)
	if opts.BaseURL == "" || opts.APIKey == "" || opts.Model == "" {
		return opts, errors.New("BaseURL、APIKey 和 Model 均不能为空")
	}
	return opts, nil
}

// WriteResult describes what paths were written and where the backup lives.
type WriteResult struct {
	WrittenPaths    []string
	BackupDir       string
	Warnings        []string
	AppliedDefaults []string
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
