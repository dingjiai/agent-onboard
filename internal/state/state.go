package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
)

var (
	ErrCorruptState        = i18n.NewError("状态文件已损坏", "state file is corrupt")
	ErrFutureSchemaVersion = i18n.NewError("状态文件版本高于当前程序支持的版本", "state file version is newer than supported by this program")
)

const (
	stateFileName        = "state.json"
	CurrentSchemaVersion = 2
	InstallKindNpm       = "npm"
)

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
		return i18n.Tf(
			"%s：检测到 state.json 版本为 v%d（由 %s 写入，当前程序最高支持 v%d）；为避免覆盖丢失新版状态已拒绝操作，请改用已安装的新版程序：%s",
			"%s: detected state.json version v%d (written by %s; this program supports up to v%d); operation refused to avoid overwriting newer state. Please use the installed newer binary: %s",
			ErrFutureSchemaVersion.Error(), e.SchemaVersion, tv, CurrentSchemaVersion, binPath)
	}
	return i18n.Tf(
		"%s：检测到 state.json 版本为 v%d（当前程序最高支持 v%d）；为避免覆盖丢失新版状态已拒绝操作，请改用已安装的新版程序：%s",
		"%s: detected state.json version v%d (this program supports up to v%d); operation refused to avoid overwriting newer state. Please use the installed newer binary: %s",
		ErrFutureSchemaVersion.Error(), e.SchemaVersion, CurrentSchemaVersion, binPath)
}

func (e *FutureSchemaError) Unwrap() error { return ErrFutureSchemaVersion }

type ManagedRuntime struct {
	ID          string   `json:"id"`
	Version     string   `json:"version,omitempty"`
	InstallDir  string   `json:"install_dir,omitempty"`
	PathEntries []string `json:"path_entries,omitempty"`
	UsedBy      []string `json:"used_by,omitempty"`
}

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

// ManagedCompanion records an app companion (such as Windows Codex App MSIX)
// installed by agent-onboard without mixing it into managed filesystem Runtimes.
type ManagedCompanion struct {
	ID          string    `json:"id"`
	AgentID     string    `json:"agent_id,omitempty"`
	PackageName string    `json:"package_name,omitempty"`
	Channel     string    `json:"channel,omitempty"`
	InstalledAt time.Time `json:"installed_at,omitempty"`
}

type State struct {
	SchemaVersion   int                          `json:"schema_version"`
	ToolVersion     string                       `json:"tool_version"`
	UpdatedAt       time.Time                    `json:"updated_at"`
	SelfBinDir      string                       `json:"self_bin_dir,omitempty"`
	SelfPathEntries []string                     `json:"self_path_entries,omitempty"`
	CompletedSteps  []string                     `json:"completed_steps,omitempty"`
	Runtimes        map[string]*ManagedRuntime   `json:"runtimes,omitempty"`
	Agents          map[string]*ManagedAgent     `json:"agents,omitempty"`
	Companions      map[string]*ManagedCompanion `json:"companions,omitempty"`
}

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
			return "", fmt.Errorf(i18n.T("无法定位用户数据目录：%w", "failed to locate user data directory: %w"), err)
		}
		dir = filepath.Join(cfgDir, "agent-onboard")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf(i18n.T("无法解析用户数据目录绝对路径：%w", "failed to resolve absolute user data directory path: %w"), err)
	}
	return filepath.Clean(abs), nil
}

func New(toolVersion string) *State {
	return &State{
		SchemaVersion: CurrentSchemaVersion,
		ToolVersion:   toolVersion,
		Runtimes:      map[string]*ManagedRuntime{},
		Agents:        map[string]*ManagedAgent{},
		Companions:    map[string]*ManagedCompanion{},
	}
}

func Load(home, toolVersion string) (*State, error) {
	return LoadReadOnly(home, toolVersion)
}

func LoadReadOnly(home, toolVersion string) (*State, error) {
	data, err := os.ReadFile(filepath.Join(home, stateFileName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return New(toolVersion), nil
		}
		return nil, fmt.Errorf(i18n.T("读取状态文件失败：%w", "failed to read state file: %w"), err)
	}
	return parseStateBytes(home, data)
}

func parseStateBytes(home string, data []byte) (*State, error) {
	if len(data) >= 2 && ((data[0] == 0xFF && data[1] == 0xFE) || (data[0] == 0xFE && data[1] == 0xFF)) {
		return nil, fmt.Errorf(i18n.T("%w: 检测到 UTF-16 编码，状态文件必须为 UTF-8 编码的 JSON 对象", "%w: detected UTF-16 encoding; state file must be a UTF-8 encoded JSON object"), ErrCorruptState)
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}))
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf(i18n.T("%w: 状态文件不是有效的 JSON 对象", "%w: state file is not a valid JSON object"), ErrCorruptState)
	}
	var s State
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorruptState, err)
	}
	s.normalize()
	if s.SchemaVersion > CurrentSchemaVersion {
		return &s, &FutureSchemaError{SchemaVersion: s.SchemaVersion, ToolVersion: s.ToolVersion, AppHome: home, ReadOnlyState: &s}
	}
	s.SchemaVersion = CurrentSchemaVersion
	return &s, nil
}

// HasManagedDirs reports whether appHome already contains any managed subdirectories
// (bin, runtimes, agents, companions) even when state.json is missing.
func HasManagedDirs(appHome string) bool {
	appHome = cleanNonEmptyPath(appHome)
	if appHome == "" {
		return false
	}
	for _, rel := range []string{"bin", "runtimes", "agents", "companions"} {
		if dirExists(filepath.Join(appHome, rel)) {
			return true
		}
	}
	return false
}

// FallbackFromDisk reconstructs a best-effort State by scanning managed directories under appHome
// (bin, runtimes/node, runtimes/git, agents/<id>/npm, companions) when state.json is missing or corrupt.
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

	gitDir := filepath.Join(appHome, "runtimes", "git")
	hasGit := dirExists(gitDir)
	if hasGit {
		rt := s.EnsureRuntime("git")
		rt.InstallDir = gitDir
		s.AddRuntimePathEntry("git", filepath.Join(gitDir, "cmd"))
	}

	if binDir := filepath.Join(appHome, "bin"); dirExists(binDir) {
		s.SelfBinDir = binDir
		s.AddSelfPathEntry(binDir)
	}

	isWinPath := func(p string) bool {
		return runtime.GOOS == "windows" || (len(p) >= 2 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':')
	}

	seen := map[string]struct{}{}
	for _, rawID := range agentIDs {
		id := strings.ToLower(strings.TrimSpace(rawID))
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		agentNpmDir := filepath.Join(appHome, "agents", id, "npm")
		if !dirExists(agentNpmDir) {
			continue
		}
		ag := s.EnsureAgent(id)
		ag.InstallKind = InstallKindNpm
		ag.ManagedInstall = true
		ag.InstallDir = agentNpmDir
		pathEntry := agentNpmDir
		if !isWinPath(agentNpmDir) {
			pathEntry = filepath.Join(agentNpmDir, "bin")
		}
		s.AddAgentPathEntry(id, pathEntry)
		if hasNode {
			s.AddRuntimeUser("node", id)
		}
		if hasGit && id == "claude" {
			s.AddRuntimeUser("git", id)
		}
	}
	if entries, err := os.ReadDir(filepath.Join(appHome, "companions")); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			raw, rErr := os.ReadFile(filepath.Join(appHome, "companions", entry.Name()))
			if rErr != nil {
				continue
			}
			var comp ManagedCompanion
			if json.Unmarshal(raw, &comp) == nil && strings.TrimSpace(comp.ID) != "" {
				c := comp
				s.Companions[c.ID] = &c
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
	if s.Companions == nil {
		s.Companions = map[string]*ManagedCompanion{}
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
	for id, comp := range s.Companions {
		if comp == nil {
			delete(s.Companions, id)
			continue
		}
		if comp.ID == "" {
			comp.ID = id
		}
		comp.AgentID = strings.TrimSpace(comp.AgentID)
		comp.PackageName = strings.TrimSpace(comp.PackageName)
		comp.Channel = strings.TrimSpace(comp.Channel)
	}
}

func Save(home string, s *State) error {
	if s == nil {
		return errors.New("state cannot be nil")
	}
	if s.SchemaVersion > CurrentSchemaVersion {
		return &FutureSchemaError{SchemaVersion: s.SchemaVersion, ToolVersion: s.ToolVersion, AppHome: home, ReadOnlyState: s}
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
		return fmt.Errorf(i18n.T("序列化状态失败：%w", "failed to serialize state: %w"), err)
	}
	if err := fsutil.AtomicWriteFile(statePath, append(data, '\n'), 0o600); err != nil {
		return err
	}
	syncCompanionMarkers(home, s.Companions)
	return nil
}

func syncCompanionMarkers(home string, companions map[string]*ManagedCompanion) {
	dir := filepath.Join(home, "companions")
	if len(companions) == 0 {
		_ = os.RemoveAll(dir)
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	active := map[string]struct{}{}
	for id, comp := range companions {
		if comp == nil || strings.TrimSpace(id) == "" {
			continue
		}
		name := id + ".json"
		active[name] = struct{}{}
		if raw, err := json.Marshal(comp); err == nil {
			_ = fsutil.AtomicWriteFile(filepath.Join(dir, name), append(raw, '\n'), 0o600)
		}
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if _, ok := active[e.Name()]; !ok {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
}

func (s *State) MarkStep(step string) { s.CompletedSteps = appendUniqueString(s.CompletedSteps, step) }
func (s *State) AddSelfPathEntry(e string) {
	s.SelfPathEntries = appendUniquePath(s.SelfPathEntries, e)
}

func (s *State) EnsureAgent(id string) *ManagedAgent {
	if id = strings.TrimSpace(id); id == "" {
		return nil
	}
	if s.Agents == nil {
		s.Agents = map[string]*ManagedAgent{}
	}
	if ag := s.Agents[id]; ag != nil {
		if ag.ID == "" {
			ag.ID = id
		}
		return ag
	}
	ag := &ManagedAgent{ID: id}
	s.Agents[id] = ag
	return ag
}

func (s *State) EnsureRuntime(id string) *ManagedRuntime {
	if id = strings.TrimSpace(id); id == "" {
		return nil
	}
	if s.Runtimes == nil {
		s.Runtimes = map[string]*ManagedRuntime{}
	}
	if rt := s.Runtimes[id]; rt != nil {
		if rt.ID == "" {
			rt.ID = id
		}
		return rt
	}
	rt := &ManagedRuntime{ID: id}
	s.Runtimes[id] = rt
	return rt
}

func (s *State) AddRuntimeUser(runtimeID, agentID string) {
	runtimeID, agentID = strings.TrimSpace(runtimeID), strings.TrimSpace(agentID)
	if runtimeID == "" || agentID == "" {
		return
	}
	rt := s.EnsureRuntime(runtimeID)
	rt.UsedBy = appendUniqueString(rt.UsedBy, agentID)
	if ag := s.Agents[agentID]; ag != nil {
		ag.RequiredRuntimes = appendUniqueString(ag.RequiredRuntimes, runtimeID)
	}
}

func (s *State) RemoveRuntimeUser(runtimeID, agentID string) int {
	runtimeID, agentID = strings.TrimSpace(runtimeID), strings.TrimSpace(agentID)
	if runtimeID == "" || agentID == "" {
		return 0
	}
	if ag := s.Agents[agentID]; ag != nil {
		ag.RequiredRuntimes = removeString(ag.RequiredRuntimes, runtimeID)
	}
	rt := s.Runtimes[runtimeID]
	if rt == nil {
		return 0
	}
	rt.UsedBy = removeString(rt.UsedBy, agentID)
	return len(rt.UsedBy)
}

func (s *State) AddAgentPathEntry(agentID, entry string) {
	if ag := s.EnsureAgent(agentID); ag != nil {
		ag.PathEntries = appendUniquePath(ag.PathEntries, entry)
	}
}

func (s *State) AddRuntimePathEntry(runtimeID, entry string) {
	if rt := s.EnsureRuntime(runtimeID); rt != nil {
		rt.PathEntries = appendUniquePath(rt.PathEntries, entry)
	}
}

func (s *State) MarkAgentStep(agentID, step string) {
	if ag := s.EnsureAgent(agentID); ag != nil {
		ag.CompletedSteps = appendUniqueString(ag.CompletedSteps, step)
	}
	s.MarkStep(step)
}

func (s *State) RemoveAgent(agentID string) {
	if agentID = strings.TrimSpace(agentID); agentID == "" {
		return
	}
	for _, rt := range s.Runtimes {
		if rt != nil {
			rt.UsedBy = removeString(rt.UsedBy, agentID)
		}
	}
	delete(s.Agents, agentID)
}

func (s *State) RemoveRuntime(runtimeID string) {
	if runtimeID = strings.TrimSpace(runtimeID); runtimeID == "" {
		return
	}
	for _, ag := range s.Agents {
		if ag != nil {
			ag.RequiredRuntimes = removeString(ag.RequiredRuntimes, runtimeID)
		}
	}
	delete(s.Runtimes, runtimeID)
}

func (s *State) EnsureCompanion(id string) *ManagedCompanion {
	if id = strings.TrimSpace(id); id == "" {
		return nil
	}
	if s.Companions == nil {
		s.Companions = map[string]*ManagedCompanion{}
	}
	if comp := s.Companions[id]; comp != nil {
		if comp.ID == "" {
			comp.ID = id
		}
		return comp
	}
	comp := &ManagedCompanion{ID: id}
	s.Companions[id] = comp
	return comp
}

func (s *State) RemoveCompanion(id string) {
	if id = strings.TrimSpace(id); id == "" {
		return
	}
	delete(s.Companions, id)
}

func (s *State) HasManagedCompanion(id string) bool {
	if s == nil {
		return false
	}
	return s.Companions[strings.TrimSpace(id)] != nil
}

func (s *State) exclusivePaths(target []string, skipAgent, skipRuntime string) []string {
	if len(target) == 0 {
		return nil
	}
	kept := append([]string{}, s.SelfPathEntries...)
	if bin := cleanNonEmptyPath(s.SelfBinDir); bin != "" {
		kept = append(kept, bin)
	}
	for id, ag := range s.Agents {
		if ag != nil && id != skipAgent {
			kept = append(kept, ag.PathEntries...)
		}
	}
	for id, rt := range s.Runtimes {
		if rt != nil && id != skipRuntime {
			kept = append(kept, rt.PathEntries...)
		}
	}
	var out []string
	for _, p := range target {
		if !containsPathEntry(kept, p) {
			out = appendUniquePath(out, p)
		}
	}
	return out
}

func (s *State) ExclusivePathEntriesForAgent(agentID string) []string {
	agentID = strings.TrimSpace(agentID)
	if ag := s.Agents[agentID]; ag != nil {
		return s.exclusivePaths(ag.PathEntries, agentID, "")
	}
	return nil
}

func (s *State) ExclusivePathEntriesForRuntime(runtimeID string) []string {
	runtimeID = strings.TrimSpace(runtimeID)
	if rt := s.Runtimes[runtimeID]; rt != nil {
		return s.exclusivePaths(rt.PathEntries, "", runtimeID)
	}
	return nil
}

func (s *State) AllTrackedPathEntries() []string {
	var all []string
	for _, p := range s.SelfPathEntries {
		all = appendUniquePath(all, p)
	}
	if bin := cleanNonEmptyPath(s.SelfBinDir); bin != "" {
		all = appendUniquePath(all, bin)
	}
	for _, rt := range s.Runtimes {
		if rt != nil {
			for _, p := range rt.PathEntries {
				all = appendUniquePath(all, p)
			}
		}
	}
	for _, ag := range s.Agents {
		if ag != nil {
			for _, p := range ag.PathEntries {
				all = appendUniquePath(all, p)
			}
		}
	}
	return all
}

func cleanNonEmptyPath(p string) string {
	clean := fsutil.NormalizePath(p)
	if clean == "." {
		return ""
	}
	return clean
}

func appendUniquePath(list []string, entry string) []string {
	clean := cleanNonEmptyPath(entry)
	if clean == "" || containsPathEntry(list, clean) {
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
		if fsutil.SamePath(existing, cleanTarget) {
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
	if item = strings.TrimSpace(item); item == "" || slices.Contains(list, item) {
		return list
	}
	return append(list, item)
}

func removeString(list []string, target string) []string {
	out := slices.DeleteFunc(slices.Clone(list), func(s string) bool { return s == target })
	if len(out) == 0 {
		return nil
	}
	return out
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
