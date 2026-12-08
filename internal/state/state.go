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

	"github.com/dingjiai/agent-onboard/internal/fsutil"
)

// ErrCorruptState indicates that state.json exists on disk but could not be parsed as a valid JSON object.
var ErrCorruptState = errors.New("状态文件已损坏")

// ErrFutureSchemaVersion indicates that state.json was written by a newer agent-onboard release
// whose schema_version exceeds CurrentSchemaVersion.
var ErrFutureSchemaVersion = errors.New("状态文件版本高于当前程序支持的版本")

const (
	stateFileName        = "state.json"
	CurrentSchemaVersion = 2
	InstallKindNpm       = "npm"
)

// FutureSchemaError is returned when state.json carries a schema_version newer than
// CurrentSchemaVersion (v2). ReadOnlyState preserves the parsed known fields so read-only
// diagnostics (such as `doctor`) can inspect metadata without risking destructive overwrites.
type FutureSchemaError struct {
	SchemaVersion int
	ToolVersion   string
	AppHome       string
	ReadOnlyState *State
}

func (e *FutureSchemaError) Error() string {
	exeName := "agent-onboard.exe"
	if runtime.GOOS != "windows" {
		exeName = "agent-onboard"
	}
	binPath := `<AppHome>\bin\` + exeName
	if cleanHome := cleanNonEmptyPath(e.AppHome); cleanHome != "" {
		binPath = filepath.Join(cleanHome, "bin", exeName)
	}
	if tv := strings.TrimSpace(e.ToolVersion); tv != "" {
		return fmt.Sprintf(
			"%s：检测到 state.json 版本为 v%d（由 %s 写入，当前程序最高支持 v%d）；为避免覆盖丢失新版状态已拒绝操作，请改用已安装的新版程序：%s",
			ErrFutureSchemaVersion.Error(), e.SchemaVersion, tv, CurrentSchemaVersion, binPath,
		)
	}
	return fmt.Sprintf(
		"%s：检测到 state.json 版本为 v%d（当前程序最高支持 v%d）；为避免覆盖丢失新版状态已拒绝操作，请改用已安装的新版程序：%s",
		ErrFutureSchemaVersion.Error(), e.SchemaVersion, CurrentSchemaVersion, binPath,
	)
}

func (e *FutureSchemaError) Unwrap() error {
	return ErrFutureSchemaVersion
}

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
// Legacy v1/v2 fields are migrated in-memory to canonical v2 structures.
// Non-object JSON payloads (including `"null"`, arrays, scalars, and empty files) fail with
// ErrCorruptState. Future schema versions (> CurrentSchemaVersion) fail closed with
// *FutureSchemaError (unwrapping to ErrFutureSchemaVersion, NEVER ErrCorruptState).
func Load(home, toolVersion string) (*State, error) {
	st, err := LoadReadOnly(home, toolVersion)
	if err != nil {
		return nil, err
	}
	return st, nil
}

// LoadReadOnly parses state.json without modifying disk. When state.json has a future
// schema_version (> CurrentSchemaVersion), LoadReadOnly returns BOTH the best-effort
// read-only *State AND *FutureSchemaError (wrapping ErrFutureSchemaVersion) so read-only
// flows such as `doctor` can inspect known metadata safely.
func LoadReadOnly(home, toolVersion string) (*State, error) {
	path := filepath.Join(home, stateFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return New(toolVersion), nil
		}
		return nil, fmt.Errorf("读取状态文件失败：%w", err)
	}
	return parseStateBytes(home, data)
}

func parseStateBytes(home string, data []byte) (*State, error) {
	if len(data) >= 2 && ((data[0] == 0xFF && data[1] == 0xFE) || (data[0] == 0xFE && data[1] == 0xFF)) {
		return nil, fmt.Errorf("%w: 检测到 UTF-16 编码，状态文件必须为 UTF-8 编码的 JSON 对象", ErrCorruptState)
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("%w: 状态文件不是有效的 JSON 对象", ErrCorruptState)
	}

	var s State
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorruptState, err)
	}
	if s.SchemaVersion > CurrentSchemaVersion {
		s.normalizeMapsAndSlices()
		return &s, &FutureSchemaError{
			SchemaVersion: s.SchemaVersion,
			ToolVersion:   s.ToolVersion,
			AppHome:       home,
			ReadOnlyState: &s,
		}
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

	npmPathEntryFor := func(installDir string) string {
		if runtime.GOOS != "windows" && !isWindowsDrivePath(installDir) {
			return filepath.Join(installDir, "bin")
		}
		return installDir
	}

	registerNpmAgent := func(agentID, installDir string) {
		ag := s.EnsureAgent(agentID)
		if ag == nil {
			return
		}
		ag.InstallKind = InstallKindNpm
		ag.ManagedInstall = true
		if ag.InstallDir == "" {
			ag.InstallDir = installDir
		}
		s.AddAgentPathEntry(agentID, npmPathEntryFor(installDir))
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
		agentNpmDir := filepath.Join(appHome, "agents", id, "npm")
		if dirExists(agentNpmDir) {
			// If codex has both legacy npm-global and agents/codex/npm on disk,
			// registerNpmAgent preserves npm-global as primary InstallDir while also
			// tracking agents/codex/npm's PATH entry so uninstall leaves no orphan PATH.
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

	// UCI-7: Run legacy ManagedNodeDir / ManagedNpmDir / ManagedCodex migration
	// unconditionally for all SchemaVersion <= CurrentSchemaVersion (v1 and v2).
	if s.SchemaVersion <= CurrentSchemaVersion {
		s.migrateLegacyFields()
	}

	s.normalizeMapsAndSlices()
}

func (s *State) normalizeMapsAndSlices() {
	if s.ConfigBackups == nil {
		s.ConfigBackups = map[string]string{}
	}
	if s.Runtimes == nil {
		s.Runtimes = map[string]*ManagedRuntime{}
	}
	if s.Agents == nil {
		s.Agents = map[string]*ManagedAgent{}
	}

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

func (s *State) migrateLegacyFields() {
	wasV1 := s.SchemaVersion < CurrentSchemaVersion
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
		hadCodexRecord := s.Agents["codex"] != nil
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
			npmBin := filepath.Join(npmDir, "bin")
			hasRawInAdded := containsPathEntry(s.AddedPathEntries, npmDir)
			hasBinInAdded := containsPathEntry(s.AddedPathEntries, npmBin)
			switch {
			case hasRawInAdded || hasBinInAdded:
				if hasRawInAdded {
					ag.PathEntries = appendUniquePath(ag.PathEntries, npmDir)
				}
				if hasBinInAdded {
					ag.PathEntries = appendUniquePath(ag.PathEntries, npmBin)
				}
			case wasV1 || !hadCodexRecord:
				if runtime.GOOS != "windows" && !isWindowsDrivePath(npmDir) {
					ag.PathEntries = appendUniquePath(ag.PathEntries, npmBin)
				} else {
					ag.PathEntries = appendUniquePath(ag.PathEntries, npmDir)
				}
			}
		}
		if wasV1 || (!hadCodexRecord && len(ag.CompletedSteps) == 0) {
			for _, step := range s.CompletedSteps {
				ag.CompletedSteps = appendUniqueString(ag.CompletedSteps, step)
			}
		}
		if nodeDir != "" && (wasV1 || s.ManagedCodex || npmDir != "") {
			s.AddRuntimeUser("node", "codex")
		}
	}

	if binDir != "" {
		s.SelfPathEntries = appendUniquePath(s.SelfPathEntries, binDir)
	}

	s.SchemaVersion = CurrentSchemaVersion
}

// Save atomically persists s to home/state.json.
// Fails closed with *FutureSchemaError if s.SchemaVersion > CurrentSchemaVersion OR if
// an existing state.json on disk already has schema_version > CurrentSchemaVersion.
func Save(home string, s *State) error {
	if s == nil {
		return errors.New("state cannot be nil")
	}
	if s.SchemaVersion > CurrentSchemaVersion {
		return &FutureSchemaError{
			SchemaVersion: s.SchemaVersion,
			ToolVersion:   s.ToolVersion,
			AppHome:       home,
			ReadOnlyState: s,
		}
	}

	statePath := filepath.Join(home, stateFileName)
	if existingRaw, err := os.ReadFile(statePath); err == nil {
		if _, parseErr := parseStateBytes(home, existingRaw); errors.Is(parseErr, ErrFutureSchemaVersion) {
			return parseErr
		}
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
	return fsutil.AtomicWriteFile(statePath, data, 0o600)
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

// AddRuntimeUser idempotently registers agentID as a user of runtimeID on both
// Runtimes[runtimeID].UsedBy and Agents[agentID].RequiredRuntimes.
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

// RemoveRuntimeUser symmetrically removes agentID from runtimeID's UsedBy set and
// removes runtimeID from agentID's RequiredRuntimes list, returning the remaining
// runtime user count (0 means the runtime is safe to garbage-collect).
func (s *State) RemoveRuntimeUser(runtimeID, agentID string) int {
	runtimeID = strings.TrimSpace(runtimeID)
	agentID = strings.TrimSpace(agentID)
	if runtimeID == "" || agentID == "" {
		return 0
	}
	if s.Agents != nil {
		if ag := s.Agents[agentID]; ag != nil {
			ag.RequiredRuntimes = removeString(ag.RequiredRuntimes, runtimeID)
		}
	}
	if s.Runtimes == nil {
		return 0
	}
	rt, ok := s.Runtimes[runtimeID]
	if !ok || rt == nil {
		return 0
	}
	rt.UsedBy = removeString(rt.UsedBy, agentID)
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

// RemoveAgent removes agentID from Agents, ConfigBackups, every runtime's UsedBy list,
// and legacy codex fields when agentID == "codex".
func (s *State) RemoveAgent(agentID string) {
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return
	}
	for _, rt := range s.Runtimes {
		if rt != nil {
			rt.UsedBy = removeString(rt.UsedBy, agentID)
		}
	}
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

// RemoveRuntime removes runtimeID from Runtimes, every agent's RequiredRuntimes list,
// and legacy node fields when runtimeID == "node".
func (s *State) RemoveRuntime(runtimeID string) {
	runtimeID = strings.TrimSpace(runtimeID)
	if runtimeID == "" {
		return
	}
	for _, ag := range s.Agents {
		if ag != nil {
			ag.RequiredRuntimes = removeString(ag.RequiredRuntimes, runtimeID)
		}
	}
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
		if !containsPathEntry(kept, p) {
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
		if !containsPathEntry(kept, p) {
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
		if !containsPathEntry(entries, existing) {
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

func isWindowsDrivePath(p string) bool {
	return len(p) >= 2 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':'
}

func samePathEntry(a, b string) bool {
	ca := cleanNonEmptyPath(a)
	cb := cleanNonEmptyPath(b)
	if ca == "" || cb == "" {
		return false
	}
	if runtime.GOOS == "windows" || isWindowsDrivePath(ca) || isWindowsDrivePath(cb) {
		na := strings.TrimRight(strings.ReplaceAll(ca, "/", `\`), `\`)
		nb := strings.TrimRight(strings.ReplaceAll(cb, "/", `\`), `\`)
		return strings.EqualFold(na, nb)
	}
	return ca == cb
}

func appendUniquePath(list []string, entry string) []string {
	clean := cleanNonEmptyPath(entry)
	if clean == "" {
		return list
	}
	if containsPathEntry(list, clean) {
		return list
	}
	return append(list, clean)
}

func containsPathEntry(list []string, target string) bool {
	cleanTarget := cleanNonEmptyPath(target)
	if cleanTarget == "" {
		return false
	}
	for _, existing := range list {
		if samePathEntry(existing, cleanTarget) {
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

func removeString(list []string, target string) []string {
	if len(list) == 0 {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, existing := range list {
		if existing != target {
			out = append(out, existing)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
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
