package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const stateFileName = "state.json"

// State persists everything agent-onboard installed or modified on the machine
// so resume, update, and clean uninstall can operate deterministically.
type State struct {
	SchemaVersion    int               `json:"schema_version"`
	ToolVersion      string            `json:"tool_version"`
	UpdatedAt        time.Time         `json:"updated_at"`
	CompletedSteps   []string          `json:"completed_steps,omitempty"`
	ManagedNodeDir   string            `json:"managed_node_dir,omitempty"`
	ManagedNodeVer   string            `json:"managed_node_version,omitempty"`
	ManagedNpmDir    string            `json:"managed_npm_dir,omitempty"`
	ManagedBinDir    string            `json:"managed_bin_dir,omitempty"`
	ManagedCodex     bool              `json:"managed_codex,omitempty"`
	AddedPathEntries []string          `json:"added_path_entries,omitempty"`
	ConfigBackups    map[string]string `json:"config_backups,omitempty"`
}

// AppHome returns the user-scoped directory for agent-onboard data and managed tools.
func AppHome() (string, error) {
	if override := strings.TrimSpace(os.Getenv("AGENT_ONBOARD_HOME")); override != "" {
		return filepath.Clean(override), nil
	}
	if runtime.GOOS == "windows" {
		if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
			return filepath.Join(local, "agent-onboard"), nil
		}
	}
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("无法定位用户数据目录：%w", err)
	}
	return filepath.Join(cfgDir, "agent-onboard"), nil
}

// New returns an initialized empty State.
func New(toolVersion string) *State {
	return &State{
		SchemaVersion: 1,
		ToolVersion:   toolVersion,
		ConfigBackups: map[string]string{},
	}
}

// Load reads state.json from home. If it does not exist yet, an empty State is returned.
func Load(home, toolVersion string) (*State, error) {
	path := filepath.Join(home, stateFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return New(toolVersion), nil
		}
		return nil, fmt.Errorf("读取状态文件失败：%w", err)
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("解析状态文件失败：%w", err)
	}
	if s.SchemaVersion == 0 {
		s.SchemaVersion = 1
	}
	if s.ConfigBackups == nil {
		s.ConfigBackups = map[string]string{}
	}
	return &s, nil
}

// Save atomically persists s to home/state.json.
func Save(home string, s *State) error {
	if s == nil {
		return errors.New("state cannot be nil")
	}
	s.UpdatedAt = time.Now().UTC()
	if s.SchemaVersion == 0 {
		s.SchemaVersion = 1
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化状态失败：%w", err)
	}
	data = append(data, '\n')
	return AtomicWriteFile(filepath.Join(home, stateFileName), data, 0o600)
}

// MarkStep records step as completed if not already present.
func (s *State) MarkStep(step string) {
	for _, existing := range s.CompletedSteps {
		if existing == step {
			return
		}
	}
	s.CompletedSteps = append(s.CompletedSteps, step)
}

// HasStep reports whether step is marked completed.
func (s *State) HasStep(step string) bool {
	for _, existing := range s.CompletedSteps {
		if existing == step {
			return true
		}
	}
	return false
}

// AddPathEntry tracks a user-level PATH entry added by agent-onboard.
func (s *State) AddPathEntry(entry string) {
	clean := filepath.Clean(strings.TrimSpace(entry))
	if clean == "" || clean == "." {
		return
	}
	for _, existing := range s.AddedPathEntries {
		if strings.EqualFold(filepath.Clean(existing), clean) {
			return
		}
	}
	s.AddedPathEntries = append(s.AddedPathEntries, clean)
}
