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
// CurrentSchemaVersion (v2). ReadOnlyState preserves known fields so read-only diagnostics
// (such as `doctor`) can inspect metadata without risking destructive overwrites.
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
// using the single clean v0.2 schema (zero v1 legacy fields).
type State struct {
	SchemaVersion   int                        `json:"schema_version"`
	ToolVersion     string                     `json:"tool_version"`
	UpdatedAt       time.Time                  `json:"updated_at"`
	SelfBinDir      string                     `json:"self_bin_dir,omitempty"`
	SelfPathEntries []string                   `json:"self_path_entries,omitempty"`
	CompletedSteps  []string                   `json:"completed_steps,omitempty"`
	Runtimes        map[string]*ManagedRuntime `json:"runtimes,omitempty"`
	Agents          map[string]*ManagedAgent   `json:"agents,omitempty"`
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
		Runtimes:      map[string]*ManagedRuntime{},
		Agents:        map[string]*ManagedAgent{},
	}
}

// Load reads state.json from home. If it does not exist yet, an empty v2 State is returned.
func Load(home, toolVersion string) (*State, error) {
	st, err := LoadReadOnly(home, toolVersion)
	if err != nil {
		return nil, err
	}
	return st, nil
}

// LoadReadOnly parses state.json without modifying disk. When state.json has a future
// schema_version (> CurrentSchemaVersion), LoadReadOnly returns both the best-effort
// read-only *State and *FutureSchemaError.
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
	s.normalize()
	if s.SchemaVersion > CurrentSchemaVersion {
		return &s, &FutureSchemaError{
			SchemaVersion: s.SchemaVersion,
			ToolVersion:   s.ToolVersion,
			AppHome:       home,
			ReadOnlyState: &s,
		}
	}
	s.SchemaVersion = CurrentSchemaVersion
	return &s, nil
}

// FallbackFromDisk reconstructs a best-effort State by scanning canonical v0.2 managed
// directories under appHome (bin, runtimes/node, agents/<id>/npm) when state.json is corrupt.
func FallbackFromDisk(appHome, toolVersion string, agentIDs []string) *State {
	s := New(toolVersion)
	appHome = cleanNonEmptyPath(appHome)
	if appHome == "" {
		return s
	}

	nodeDir := filepath.Join(appHome, "runtimes", "node")
	hasNode := dirExists(nodeDir)
	if hasNode {
		rt := s.EnsureRuntime("node")
		rt.InstallDir = nodeDir
		s.AddRuntimePathEntry("node", nodeDir)
	}

	binDir := filepath.Join(appHome, "bin")
	if dirExists(binDir) {
		s.SelfBinDir = binDir
		s.AddSelfPathEntry(binDir)
	}

	npmPathEntryFor := func(installDir string) string {
		if runtime.GOOS != "windows" && !isWindowsDrivePath(installDir) {
			return filepath.Join(installDir, "bin")
		}
		return installDir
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
			ag := s.EnsureAgent(id)
			ag.InstallKind = InstallKindNpm
			ag.ManagedInstall = true
			ag.InstallDir = agentNpmDir
			s.AddAgentPathEntry(id, npmPathEntryFor(agentNpmDir))
			if hasNode {
				s.AddRuntimeUser("node", id)
			}
		}
	}
	return s
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func (s *State) normalize() {
	if s.Runtimes == nil {
		s.Runtimes = map[string]*ManagedRuntime{}
	}
	if s.Agents == nil {
		s.Agents = map[string]*ManagedAgent{}
	}
	s.SelfBinDir = cleanNonEmptyPath(s.SelfBinDir)
	s.SelfPathEntries = dedupePaths(s.SelfPathEntries)
	s.CompletedSteps = dedupeStrings(s.CompletedSteps)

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
}

// Save atomically persists s to home/state.json.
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
	s.SchemaVersion = CurrentSchemaVersion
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
// removes runtimeID from agentID's RequiredRuntimes list, returning the remaining user count.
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
}

// AddRuntimePathEntry idempotently records a PATH entry owned by runtimeID.
func (s *State) AddRuntimePathEntry(runtimeID, entry string) {
	rt := s.EnsureRuntime(runtimeID)
	if rt == nil {
		return
	}
	rt.PathEntries = appendUniquePath(rt.PathEntries, entry)
}

// AddSelfPathEntry idempotently records a PATH entry owned by agent-onboard itself.
func (s *State) AddSelfPathEntry(entry string) {
	s.SelfPathEntries = appendUniquePath(s.SelfPathEntries, entry)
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

// RemoveAgent removes agentID from Agents and every runtime's UsedBy list.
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
}

// RemoveRuntime removes runtimeID from Runtimes and every agent's RequiredRuntimes list.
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
	if bin := cleanNonEmptyPath(s.SelfBinDir); bin != "" {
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
	if bin := cleanNonEmptyPath(s.SelfBinDir); bin != "" {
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
// across SelfBinDir, SelfPathEntries, Runtimes, and Agents.
func (s *State) AllTrackedPathEntries() []string {
	var all []string
	for _, p := range s.SelfPathEntries {
		all = appendUniquePath(all, p)
	}
	if bin := cleanNonEmptyPath(s.SelfBinDir); bin != "" {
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
