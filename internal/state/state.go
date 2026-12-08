package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ErrCorruptState indicates that state.json exists on disk but could not be parsed as valid JSON.
var ErrCorruptState = errors.New("状态文件已损坏")

const (
	stateFileName        = "state.json"
	CurrentSchemaVersion = 2
	InstallKindNpm       = "npm"
)

// ManagedRuntime tracks a shared managed runtime (e.g. portable Node.js) and the
// deduplicated set of agent IDs currently depending on it.
type ManagedRuntime struct {
	ID          string   `json:"id"`
	Version     string   `json:"version,omitempty"`
	InstallDir  string   `json:"install_dir,omitempty"`
	PathEntries []string `json:"path_entries,omitempty"`
	UsedBy      []string `json:"used_by,omitempty"`
}

// ManagedAgent tracks per-agent installation, config backup, and PATH ownership.
type ManagedAgent struct {
	ID               string    `json:"id"`
	InstallKind      string    `json:"install_kind,omitempty"`
	ManagedInstall   bool      `json:"managed_install,omitempty"`
	InstallDir       string    `json:"install_dir,omitempty"`
	PathEntries      []string  `json:"path_entries,omitempty"`
	RequiredRuntimes []string  `json:"required_runtimes,omitempty"`
	ConfigHome       string    `json:"config_home,omitempty"`
	BackupDir        string    `json:"backup_dir,omitempty"`
	CompletedSteps   []string  `json:"completed_steps,omitempty"`
	InstalledAt      time.Time `json:"installed_at,omitempty"`
}

// State persists everything agent-onboard installed or modified on the machine
// so resume, update, per-agent uninstall, and clean uninstall can operate deterministically.
type State struct {
	SchemaVersion    int                        `json:"schema_version"`
	ToolVersion      string                     `json:"tool_version"`
	UpdatedAt        time.Time                  `json:"updated_at"`
	CompletedSteps   []string                   `json:"completed_steps,omitempty"`
	ManagedNodeDir   string                     `json:"managed_node_dir,omitempty"`
	ManagedNodeVer   string                     `json:"managed_node_version,omitempty"`
	ManagedNpmDir    string                     `json:"managed_npm_dir,omitempty"`
	ManagedBinDir    string                     `json:"managed_bin_dir,omitempty"`
	ManagedCodex     bool                       `json:"managed_codex,omitempty"`
	AddedPathEntries []string                   `json:"added_path_entries,omitempty"`
	ConfigBackups    map[string]string          `json:"config_backups,omitempty"`
	Runtimes         map[string]*ManagedRuntime `json:"runtimes,omitempty"`
	Agents           map[string]*ManagedAgent   `json:"agents,omitempty"`
	SelfPathEntries  []string                   `json:"self_path_entries,omitempty"`
}

// AppHome returns the user-scoped directory for agent-onboard data and managed tools.
func AppHome() (string, error) {
	var dir string
	if override := strings.TrimSpace(os.Getenv("AGENT_ONBOARD_HOME")); override != "" {
		dir = override
	} else if runtime.GOOS == "windows" {
		if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
			dir = filepath.Join(local, "agent-onboard")
		}
	}
	if dir == "" {
		cfgDir, err := os.UserConfigDir()
		if err != nil {
			return "", fmt.Errorf("无法定位用户数据目录：%w", err)
		}
		dir = filepath.Join(cfgDir, "agent-onboard")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("无法解析用户数据目录绝对路径：%w", err)
	}
	return filepath.Clean(abs), nil
}

// New returns an initialized empty State at CurrentSchemaVersion (v2).
func New(toolVersion string) *State {
	return &State{
		SchemaVersion: CurrentSchemaVersion,
		ToolVersion:   toolVersion,
		ConfigBackups: map[string]string{},
		Runtimes:      map[string]*ManagedRuntime{},
		Agents:        map[string]*ManagedAgent{},
	}
}

// Load reads state.json from home. If it does not exist yet, an empty v2 State is returned.
// Legacy schema_version 1 files are losslessly migrated in-memory to schema_version 2.
func Load(home, toolVersion string) (*State, error) {
	path := filepath.Join(home, stateFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return New(toolVersion), nil
		}
		return nil, fmt.Errorf("读取状态文件失败：%w", err)
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorruptState, err)
	}
	s.normalizeAndMigrate()
	return &s, nil
}

// FallbackFromDisk reconstructs a best-effort State by scanning canonical managed
// directories under appHome when state.json is missing or corrupt.
func FallbackFromDisk(appHome, toolVersion string, agentIDs []string) *State {
	s := New(toolVersion)
	appHome = cleanNonEmptyPath(appHome)
	if appHome == "" {
		return s
	}

	nodeDir := filepath.Join(appHome, "node")
	hasNode := dirExists(nodeDir)
	if hasNode {
		s.ManagedNodeDir = nodeDir
		rt := s.EnsureRuntime("node")
		rt.InstallDir = nodeDir
		s.AddRuntimePathEntry("node", nodeDir)
	}

	binDir := filepath.Join(appHome, "bin")
	if dirExists(binDir) {
		s.ManagedBinDir = binDir
		s.AddSelfPathEntry(binDir)
	}

	registerNpmAgent := func(agentID, installDir string) {
		ag := s.EnsureAgent(agentID)
		if ag == nil {
			return
		}
		ag.InstallKind = InstallKindNpm
		ag.ManagedInstall = true
		ag.InstallDir = installDir
		pathEntry := installDir
		if runtime.GOOS != "windows" {
			pathEntry = filepath.Join(installDir, "bin")
		}
		s.AddAgentPathEntry(agentID, pathEntry)
		if hasNode {
			s.AddRuntimeUser("node", agentID)
		}
	}

	npmGlobalDir := filepath.Join(appHome, "npm-global")
	if dirExists(npmGlobalDir) {
		s.ManagedCodex = true
		s.ManagedNpmDir = npmGlobalDir
		registerNpmAgent("codex", npmGlobalDir)
	}

	seen := map[string]struct{}{}
	for _, rawID := range agentIDs {
		id := strings.ToLower(strings.TrimSpace(rawID))
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		if id == "codex" && s.Agents["codex"] != nil {
			continue
		}
		agentNpmDir := filepath.Join(appHome, "agents", id, "npm")
		if dirExists(agentNpmDir) {
			registerNpmAgent(id, agentNpmDir)
		}
	}

	return s
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func (s *State) normalizeAndMigrate() {
	if s.ConfigBackups == nil {
		s.ConfigBackups = map[string]string{}
	}
	if s.Runtimes == nil {
		s.Runtimes = map[string]*ManagedRuntime{}
	}
	if s.Agents == nil {
		s.Agents = map[string]*ManagedAgent{}
	}

	if s.SchemaVersion < CurrentSchemaVersion {
		s.migrateV1ToV2()
	}

	// Ensure map keys match struct IDs and deduplicate slice fields.
	for id, rt := range s.Runtimes {
		if rt == nil {
			delete(s.Runtimes, id)
			continue
		}
		if rt.ID == "" {
			rt.ID = id
		}
		rt.UsedBy = dedupeStrings(rt.UsedBy)
		rt.PathEntries = dedupePaths(rt.PathEntries)
	}
	for id, ag := range s.Agents {
		if ag == nil {
			delete(s.Agents, id)
			continue
		}
		if ag.ID == "" {
			ag.ID = id
		}
		ag.RequiredRuntimes = dedupeStrings(ag.RequiredRuntimes)
		ag.CompletedSteps = dedupeStrings(ag.CompletedSteps)
		ag.PathEntries = dedupePaths(ag.PathEntries)
	}
	s.SelfPathEntries = dedupePaths(s.SelfPathEntries)
	s.AddedPathEntries = dedupePaths(s.AddedPathEntries)
}

func (s *State) migrateV1ToV2() {
	nodeDir := cleanNonEmptyPath(s.ManagedNodeDir)
	npmDir := cleanNonEmptyPath(s.ManagedNpmDir)
	binDir := cleanNonEmptyPath(s.ManagedBinDir)

	if nodeDir != "" {
		rt := s.EnsureRuntime("node")
		if rt.InstallDir == "" {
			rt.InstallDir = nodeDir
		}
		if rt.Version == "" {
			rt.Version = s.ManagedNodeVer
		}
		rt.PathEntries = appendUniquePath(rt.PathEntries, nodeDir)
	}

	hasLegacyCodex := s.ManagedCodex || npmDir != "" || strings.TrimSpace(s.ConfigBackups["codex"]) != ""
	if hasLegacyCodex {
		ag := s.EnsureAgent("codex")
		if ag.InstallKind == "" {
			ag.InstallKind = InstallKindNpm
		}
		if s.ManagedCodex || npmDir != "" {
			ag.ManagedInstall = true
		}
		if ag.InstallDir == "" && npmDir != "" {
			ag.InstallDir = npmDir
		}
		if ag.BackupDir == "" && strings.TrimSpace(s.ConfigBackups["codex"]) != "" {
			ag.BackupDir = strings.TrimSpace(s.ConfigBackups["codex"])
		}
		if npmDir != "" {
			ag.PathEntries = appendUniquePath(ag.PathEntries, npmDir)
			npmBin := filepath.Join(npmDir, "bin")
			if containsPathFold(s.AddedPathEntries, npmBin) {
				ag.PathEntries = appendUniquePath(ag.PathEntries, npmBin)
			}
		}
		for _, step := range s.CompletedSteps {
			ag.CompletedSteps = appendUniqueString(ag.CompletedSteps, step)
		}
		if nodeDir != "" {
			ag.RequiredRuntimes = appendUniqueString(ag.RequiredRuntimes, "node")
			s.AddRuntimeUser("node", "codex")
		}
	}

	if binDir != "" {
		s.SelfPathEntries = appendUniquePath(s.SelfPathEntries, binDir)
	}

	s.SchemaVersion = CurrentSchemaVersion
}

// Save atomically persists s to home/state.json.
func Save(home string, s *State) error {
	if s == nil {
		return errors.New("state cannot be nil")
	}
	s.UpdatedAt = time.Now().UTC()
	if s.SchemaVersion < CurrentSchemaVersion {
		s.SchemaVersion = CurrentSchemaVersion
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
	s.CompletedSteps = appendUniqueString(s.CompletedSteps, step)
}

// HasStep reports whether step is marked completed.
func (s *State) HasStep(step string) bool {
	return containsString(s.CompletedSteps, step)
}

// AddPathEntry tracks a user-level PATH entry added by agent-onboard.
func (s *State) AddPathEntry(entry string) {
	s.AddedPathEntries = appendUniquePath(s.AddedPathEntries, entry)
}

// EnsureAgent returns the ManagedAgent record for id, creating it if absent.
func (s *State) EnsureAgent(id string) *ManagedAgent {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	if s.Agents == nil {
		s.Agents = map[string]*ManagedAgent{}
	}
	if existing, ok := s.Agents[id]; ok && existing != nil {
		if existing.ID == "" {
			existing.ID = id
		}
		return existing
	}
	ag := &ManagedAgent{ID: id}
	s.Agents[id] = ag
	return ag
}

// EnsureRuntime returns the ManagedRuntime record for id, creating it if absent.
func (s *State) EnsureRuntime(id string) *ManagedRuntime {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	if s.Runtimes == nil {
		s.Runtimes = map[string]*ManagedRuntime{}
	}
	if existing, ok := s.Runtimes[id]; ok && existing != nil {
		if existing.ID == "" {
			existing.ID = id
		}
		return existing
	}
	rt := &ManagedRuntime{ID: id}
	s.Runtimes[id] = rt
	return rt
}

// AddRuntimeUser idempotently registers agentID as a user of runtimeID.
func (s *State) AddRuntimeUser(runtimeID, agentID string) {
	runtimeID = strings.TrimSpace(runtimeID)
	agentID = strings.TrimSpace(agentID)
	if runtimeID == "" || agentID == "" {
		return
	}
	rt := s.EnsureRuntime(runtimeID)
	rt.UsedBy = appendUniqueString(rt.UsedBy, agentID)
	if ag, ok := s.Agents[agentID]; ok && ag != nil {
		ag.RequiredRuntimes = appendUniqueString(ag.RequiredRuntimes, runtimeID)
	}
}

// RemoveRuntimeUser removes agentID from runtimeID's UsedBy set and returns the
// remaining user count (0 means the runtime is safe to garbage-collect).
func (s *State) RemoveRuntimeUser(runtimeID, agentID string) int {
	runtimeID = strings.TrimSpace(runtimeID)
	agentID = strings.TrimSpace(agentID)
	if s.Runtimes == nil {
		return 0
	}
	rt, ok := s.Runtimes[runtimeID]
	if !ok || rt == nil {
		return 0
	}
	filtered := make([]string, 0, len(rt.UsedBy))
	for _, u := range rt.UsedBy {
		if u != agentID {
			filtered = append(filtered, u)
		}
	}
	rt.UsedBy = filtered
	return len(rt.UsedBy)
}

// AddAgentPathEntry idempotently records a PATH entry owned by agentID.
func (s *State) AddAgentPathEntry(agentID, entry string) {
	ag := s.EnsureAgent(agentID)
	if ag == nil {
		return
	}
	ag.PathEntries = appendUniquePath(ag.PathEntries, entry)
	s.AddPathEntry(entry)
}

// AddRuntimePathEntry idempotently records a PATH entry owned by runtimeID.
func (s *State) AddRuntimePathEntry(runtimeID, entry string) {
	rt := s.EnsureRuntime(runtimeID)
	if rt == nil {
		return
	}
	rt.PathEntries = appendUniquePath(rt.PathEntries, entry)
	s.AddPathEntry(entry)
}

// AddSelfPathEntry idempotently records a PATH entry owned by agent-onboard itself.
func (s *State) AddSelfPathEntry(entry string) {
	s.SelfPathEntries = appendUniquePath(s.SelfPathEntries, entry)
	s.AddPathEntry(entry)
}

// MarkAgentStep idempotently records step on both the agent and top-level state.
func (s *State) MarkAgentStep(agentID, step string) {
	ag := s.EnsureAgent(agentID)
	if ag != nil {
		ag.CompletedSteps = appendUniqueString(ag.CompletedSteps, step)
	}
	s.MarkStep(step)
}

// HasAgentStep reports whether step is recorded on agentID.
func (s *State) HasAgentStep(agentID, step string) bool {
	if s.Agents == nil {
		return false
	}
	ag := s.Agents[strings.TrimSpace(agentID)]
	if ag == nil {
		return false
	}
	return containsString(ag.CompletedSteps, step)
}

// RemoveAgent removes agentID from Agents and ConfigBackups (and legacy codex fields when id=="codex").
func (s *State) RemoveAgent(agentID string) {
	agentID = strings.TrimSpace(agentID)
	if s.Agents != nil {
		delete(s.Agents, agentID)
	}
	if s.ConfigBackups != nil {
		delete(s.ConfigBackups, agentID)
	}
	if agentID == "codex" {
		s.ManagedCodex = false
		s.ManagedNpmDir = ""
	}
}

// RemoveRuntime removes runtimeID from Runtimes (and legacy node fields when id=="node").
func (s *State) RemoveRuntime(runtimeID string) {
	runtimeID = strings.TrimSpace(runtimeID)
	if s.Runtimes != nil {
		delete(s.Runtimes, runtimeID)
	}
	if runtimeID == "node" {
		s.ManagedNodeDir = ""
		s.ManagedNodeVer = ""
	}
}

// ExclusivePathEntriesForAgent returns PATH entries owned by agentID that are NOT
// referenced by any other agent, any managed runtime, or agent-onboard itself.
func (s *State) ExclusivePathEntriesForAgent(agentID string) []string {
	agentID = strings.TrimSpace(agentID)
	if s.Agents == nil {
		return nil
	}
	target := s.Agents[agentID]
	if target == nil || len(target.PathEntries) == 0 {
		return nil
	}

	var kept []string
	kept = append(kept, s.SelfPathEntries...)
	if bin := cleanNonEmptyPath(s.ManagedBinDir); bin != "" {
		kept = append(kept, bin)
	}
	for id, ag := range s.Agents {
		if id == agentID || ag == nil {
			continue
		}
		kept = append(kept, ag.PathEntries...)
	}
	for _, rt := range s.Runtimes {
		if rt == nil {
			continue
		}
		kept = append(kept, rt.PathEntries...)
	}

	var exclusive []string
	for _, p := range target.PathEntries {
		if !containsPathFold(kept, p) {
			exclusive = appendUniquePath(exclusive, p)
		}
	}
	return exclusive
}

// ExclusivePathEntriesForRuntime returns PATH entries owned by runtimeID that are NOT
// referenced by any agent, any other runtime, or agent-onboard itself.
func (s *State) ExclusivePathEntriesForRuntime(runtimeID string) []string {
	runtimeID = strings.TrimSpace(runtimeID)
	if s.Runtimes == nil {
		return nil
	}
	target := s.Runtimes[runtimeID]
	if target == nil || len(target.PathEntries) == 0 {
		return nil
	}

	var kept []string
	kept = append(kept, s.SelfPathEntries...)
	if bin := cleanNonEmptyPath(s.ManagedBinDir); bin != "" {
		kept = append(kept, bin)
	}
	for _, ag := range s.Agents {
		if ag == nil {
			continue
		}
		kept = append(kept, ag.PathEntries...)
	}
	for id, rt := range s.Runtimes {
		if id == runtimeID || rt == nil {
			continue
		}
		kept = append(kept, rt.PathEntries...)
	}

	var exclusive []string
	for _, p := range target.PathEntries {
		if !containsPathFold(kept, p) {
			exclusive = appendUniquePath(exclusive, p)
		}
	}
	return exclusive
}

// AllTrackedPathEntries returns the deduplicated union of all PATH entries tracked
// across legacy AddedPathEntries, SelfPathEntries, Runtimes, and Agents.
func (s *State) AllTrackedPathEntries() []string {
	var all []string
	for _, p := range s.AddedPathEntries {
		all = appendUniquePath(all, p)
	}
	for _, p := range s.SelfPathEntries {
		all = appendUniquePath(all, p)
	}
	if bin := cleanNonEmptyPath(s.ManagedBinDir); bin != "" {
		all = appendUniquePath(all, bin)
	}
	for _, rt := range s.Runtimes {
		if rt == nil {
			continue
		}
		for _, p := range rt.PathEntries {
			all = appendUniquePath(all, p)
		}
	}
	for _, ag := range s.Agents {
		if ag == nil {
			continue
		}
		for _, p := range ag.PathEntries {
			all = appendUniquePath(all, p)
		}
	}
	return all
}

// RemoveTrackedPathEntries removes entries from AddedPathEntries (used after partial uninstall).
func (s *State) RemoveTrackedPathEntries(entries []string) {
	if len(entries) == 0 || len(s.AddedPathEntries) == 0 {
		return
	}
	filtered := make([]string, 0, len(s.AddedPathEntries))
	for _, existing := range s.AddedPathEntries {
		if !containsPathFold(entries, existing) {
			filtered = append(filtered, existing)
		}
	}
	s.AddedPathEntries = filtered
}

func cleanNonEmptyPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	clean := filepath.Clean(trimmed)
	if clean == "." {
		return ""
	}
	return clean
}

func appendUniquePath(list []string, entry string) []string {
	clean := cleanNonEmptyPath(entry)
	if clean == "" {
		return list
	}
	if containsPathFold(list, clean) {
		return list
	}
	return append(list, clean)
}

func containsPathFold(list []string, target string) bool {
	cleanTarget := cleanNonEmptyPath(target)
	if cleanTarget == "" {
		return false
	}
	for _, existing := range list {
		if strings.EqualFold(cleanNonEmptyPath(existing), cleanTarget) {
			return true
		}
	}
	return false
}

func dedupePaths(list []string) []string {
	if len(list) == 0 {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, p := range list {
		out = appendUniquePath(out, p)
	}
	return out
}

func appendUniqueString(list []string, item string) []string {
	item = strings.TrimSpace(item)
	if item == "" || containsString(list, item) {
		return list
	}
	return append(list, item)
}

func containsString(list []string, item string) bool {
	for _, existing := range list {
		if existing == item {
			return true
		}
	}
	return false
}

func dedupeStrings(list []string) []string {
	if len(list) == 0 {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, s := range list {
		out = appendUniqueString(out, s)
	}
	return out
}
