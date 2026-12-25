package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
)

var (
	ErrCorruptState        = i18n.NewError("状态文件已损坏", "state file is corrupt")
	ErrFutureSchemaVersion = i18n.NewError("状态文件版本高于当前程序支持的版本", "state file version is newer than supported by this program")
)

const (
	stateFileName        = "state.json"
	CurrentSchemaVersion = 3
	maxStateFileBytes    = 4 << 20

	InstallKindNpm            = "npm"
	InstallKindMSStore        = "msstore"
	InstallKindMacApp         = "macos-app"
	InstallKindPortableZip    = "portable-zip"
	InstallKindPortableGit    = "portable-git"
	InstallKindNativeManifest = "native-manifest"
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

// ManagedRuntime records a managed shared runtime or recommended tool (node, git, pwsh, wt).
type ManagedRuntime struct {
	ID          string    `json:"id"`
	Version     string    `json:"version,omitempty"`
	InstallKind string    `json:"install_kind,omitempty"`
	InstallDir  string    `json:"install_dir,omitempty"`
	PackageName string    `json:"package_name,omitempty"`
	PathEntries []string  `json:"path_entries,omitempty"`
	InstalledAt time.Time `json:"installed_at,omitempty"`
}

// ManagedTarget records a first-class managed AI assistant target (codex-cli, codex-app, claude-cli).
type ManagedTarget struct {
	ID             string    `json:"id"`
	AuthScope      string    `json:"auth_scope,omitempty"`
	InstallKind    string    `json:"install_kind,omitempty"`
	ManagedInstall bool      `json:"managed_install,omitempty"`
	InstallDir     string    `json:"install_dir,omitempty"`
	PackageName    string    `json:"package_name,omitempty"`
	Channel        string    `json:"channel,omitempty"`
	PathEntries    []string  `json:"path_entries,omitempty"`
	ConfigHome     string    `json:"config_home,omitempty"`
	CompletedSteps []string  `json:"completed_steps,omitempty"`
	InstalledAt    time.Time `json:"installed_at,omitempty"`
}

// State is the v3 persisted installation state stored at <AppHome>/state.json.
type State struct {
	SchemaVersion   int                        `json:"schema_version"`
	ToolVersion     string                     `json:"tool_version"`
	UpdatedAt       time.Time                  `json:"updated_at"`
	SelfBinDir      string                     `json:"self_bin_dir,omitempty"`
	SelfPathEntries []string                   `json:"self_path_entries,omitempty"`
	WorkspaceDir    string                     `json:"workspace_dir,omitempty"`
	CompletedSteps  []string                   `json:"completed_steps,omitempty"`
	Runtimes        map[string]*ManagedRuntime `json:"runtimes,omitempty"`
	Targets         map[string]*ManagedTarget  `json:"targets,omitempty"`
	PresetPrefs     map[string]map[string]bool `json:"preset_prefs,omitempty"`
	ManagedPresets  map[string][]string        `json:"managed_presets,omitempty"`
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
		Targets:       map[string]*ManagedTarget{},
	}
}

func Load(home, toolVersion string) (*State, error) {
	return LoadReadOnly(home, toolVersion)
}

func readStateFileNoFollow(statePath string) ([]byte, error) {
	info, err := os.Lstat(statePath)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf(i18n.T("状态文件路径 %s 不是普通文件", "state file path %s is not a regular file"), statePath)
	}
	if info.Size() > maxStateFileBytes {
		return nil, fmt.Errorf(i18n.T("%w: 状态文件超过 %d 字节上限", "%w: state file exceeds %d-byte limit"), ErrCorruptState, maxStateFileBytes)
	}
	f, err := os.Open(statePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxStateFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxStateFileBytes {
		return nil, fmt.Errorf(i18n.T("%w: 状态文件超过 %d 字节上限", "%w: state file exceeds %d-byte limit"), ErrCorruptState, maxStateFileBytes)
	}
	return data, nil
}

func LoadReadOnly(home, toolVersion string) (*State, error) {
	data, err := readStateFileNoFollow(filepath.Join(home, stateFileName))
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
// (bin, runtimes, agents) even when state.json is missing.
func HasManagedDirs(appHome string) bool {
	appHome = cleanNonEmptyPath(appHome)
	if appHome == "" {
		return false
	}
	for _, rel := range []string{"bin", "runtimes", "agents"} {
		if dirExists(filepath.Join(appHome, rel)) {
			return true
		}
	}
	return false
}

// InstallKindForDriver maps a catalog.DriverKind to the persisted state InstallKind.
func InstallKindForDriver(driver catalog.DriverKind) string {
	switch driver {
	case catalog.DriverAntigravity:
		return InstallKindNativeManifest
	case catalog.DriverMSStore:
		return InstallKindMSStore
	case catalog.DriverMacApp:
		return InstallKindMacApp
	case catalog.DriverPortableZip:
		return InstallKindPortableZip
	case catalog.DriverPortableGit:
		return InstallKindPortableGit
	default:
		return InstallKindNpm
	}
}

// FallbackFromDisk reconstructs a best-effort v3 State by scanning managed directories under appHome
// (bin, runtimes/node, runtimes/git, runtimes/pwsh, agents/<target_id>/<subdir>) when state.json is missing or corrupt.
func FallbackFromDisk(appHome, toolVersion string, targetIDs []string) *State {
	return FallbackFromDiskForOS(appHome, "", toolVersion, targetIDs)
}

// FallbackFromDiskForOS behaves like FallbackFromDisk while allowing an explicit targetOS
// override (e.g. "windows" vs "linux") to select OS-specific managed PATH layouts.
func FallbackFromDiskForOS(appHome, targetOS, toolVersion string, targetIDs []string) *State {
	s := New(toolVersion)
	appHome = cleanNonEmptyPath(appHome)
	if appHome == "" {
		return s
	}

	normOS := strings.ToLower(strings.TrimSpace(targetOS))
	isWinPath := func(p string) bool {
		if normOS != "" {
			return normOS == "windows"
		}
		return runtime.GOOS == "windows" || (len(p) >= 2 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':')
	}

	nodeDir := filepath.Join(appHome, "runtimes", "node")
	if dirExists(nodeDir) {
		rt := s.EnsureRuntime("node")
		rt.InstallKind = InstallKindPortableZip
		rt.InstallDir = nodeDir
		if !isWinPath(nodeDir) {
			s.AddRuntimePathEntry("node", filepath.Join(nodeDir, "bin"))
		} else {
			s.AddRuntimePathEntry("node", nodeDir)
		}
	}

	gitDir := filepath.Join(appHome, "runtimes", "git")
	if dirExists(gitDir) {
		rt := s.EnsureRuntime("git")
		rt.InstallKind = InstallKindPortableGit
		rt.InstallDir = gitDir
		s.AddRuntimePathEntry("git", filepath.Join(gitDir, "cmd"))
	}

	pwshDir := filepath.Join(appHome, "runtimes", "pwsh")
	if dirExists(pwshDir) {
		rt := s.EnsureRuntime("pwsh")
		rt.InstallKind = InstallKindPortableZip
		rt.InstallDir = pwshDir
		s.AddRuntimePathEntry("pwsh", pwshDir)
	}

	if binDir := filepath.Join(appHome, "bin"); dirExists(binDir) {
		s.SelfBinDir = binDir
		s.AddSelfPathEntry(binDir)
	}

	seen := map[string]struct{}{}
	for _, rawID := range targetIDs {
		id := strings.ToLower(strings.TrimSpace(rawID))
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		managedSubdir := filepath.Join("agents", id, "npm")
		installKind := InstallKindNpm
		isNpm := true
		if spec, ok := catalog.GetComponent(id); ok {
			effDriver := spec.EffectiveDriver(normOS)
			if strings.TrimSpace(spec.ManagedSubdir) != "" {
				managedSubdir = filepath.FromSlash(strings.TrimSpace(spec.ManagedSubdir))
			} else if effDriver == catalog.DriverMSStore || effDriver == catalog.DriverMacApp {
				continue
			}
			installKind = InstallKindForDriver(effDriver)
			isNpm = effDriver == catalog.DriverNpm
		}
		targetDir := filepath.Join(appHome, managedSubdir)
		if !dirExists(targetDir) {
			continue
		}
		tg := s.EnsureTarget(id)
		tg.InstallKind = installKind
		tg.ManagedInstall = true
		tg.InstallDir = targetDir
		pathEntry := targetDir
		if isNpm && !isWinPath(targetDir) {
			pathEntry = filepath.Join(targetDir, "bin")
		}
		s.AddTargetPathEntry(id, pathEntry)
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
	if s.Targets == nil {
		s.Targets = map[string]*ManagedTarget{}
	}
	s.SelfBinDir = cleanNonEmptyPath(s.SelfBinDir)
	s.SelfPathEntries = dedupePaths(s.SelfPathEntries)
	s.WorkspaceDir = cleanNonEmptyPath(s.WorkspaceDir)
	s.CompletedSteps = dedupeStrings(s.CompletedSteps)
	for id, rt := range s.Runtimes {
		if rt == nil {
			delete(s.Runtimes, id)
			continue
		}
		if rt.ID == "" {
			rt.ID = id
		}
		rt.InstallKind = strings.TrimSpace(rt.InstallKind)
		rt.PackageName = strings.TrimSpace(rt.PackageName)
		rt.PathEntries = dedupePaths(rt.PathEntries)
	}
	for id, tg := range s.Targets {
		if tg == nil {
			delete(s.Targets, id)
			continue
		}
		if tg.ID == "" {
			tg.ID = id
		}
		tg.AuthScope = strings.TrimSpace(tg.AuthScope)
		tg.InstallKind = strings.TrimSpace(tg.InstallKind)
		tg.PackageName = strings.TrimSpace(tg.PackageName)
		tg.Channel = strings.TrimSpace(tg.Channel)
		tg.CompletedSteps = dedupeStrings(tg.CompletedSteps)
		tg.PathEntries = dedupePaths(tg.PathEntries)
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
	existingRaw, err := readStateFileNoFollow(statePath)
	if err == nil {
		if _, parseErr := parseStateBytes(home, existingRaw); errors.Is(parseErr, ErrFutureSchemaVersion) {
			return parseErr
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf(i18n.T("读取状态文件失败：%w", "failed to read state file: %w"), err)
	}
	s.UpdatedAt = time.Now().UTC()
	s.SchemaVersion = CurrentSchemaVersion
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf(i18n.T("序列化状态失败：%w", "failed to serialize state: %w"), err)
	}
	return fsutil.AtomicWriteFileNoFollow(statePath, append(data, '\n'), 0o600)
}

func (s *State) MarkStep(step string) { s.CompletedSteps = appendUniqueString(s.CompletedSteps, step) }
func (s *State) AddSelfPathEntry(e string) {
	s.SelfPathEntries = appendUniquePath(s.SelfPathEntries, e)
}

func (s *State) EnsureTarget(id string) *ManagedTarget {
	if id = strings.TrimSpace(id); id == "" {
		return nil
	}
	if s.Targets == nil {
		s.Targets = map[string]*ManagedTarget{}
	}
	if tg := s.Targets[id]; tg != nil {
		if tg.ID == "" {
			tg.ID = id
		}
		return tg
	}
	tg := &ManagedTarget{ID: id}
	s.Targets[id] = tg
	return tg
}

func (s *State) HasManagedTarget(id string) bool {
	if s == nil {
		return false
	}
	tg := s.Targets[strings.TrimSpace(id)]
	return tg != nil && tg.ManagedInstall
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

func (s *State) AddTargetPathEntry(targetID, entry string) {
	if tg := s.EnsureTarget(targetID); tg != nil {
		tg.PathEntries = appendUniquePath(tg.PathEntries, entry)
	}
}

func (s *State) AddRuntimePathEntry(runtimeID, entry string) {
	if rt := s.EnsureRuntime(runtimeID); rt != nil {
		rt.PathEntries = appendUniquePath(rt.PathEntries, entry)
	}
}

func (s *State) MarkTargetStep(targetID, step string) {
	if tg := s.EnsureTarget(targetID); tg != nil {
		tg.CompletedSteps = appendUniqueString(tg.CompletedSteps, step)
	}
	s.MarkStep(step)
}

func (s *State) RemoveTarget(targetID string) {
	if targetID = strings.TrimSpace(targetID); targetID == "" {
		return
	}
	delete(s.Targets, targetID)
}

func (s *State) RemoveRuntime(runtimeID string) {
	if runtimeID = strings.TrimSpace(runtimeID); runtimeID == "" {
		return
	}
	delete(s.Runtimes, runtimeID)
}

func (s *State) ScopePresetPrefs(scope string) map[string]bool {
	if s == nil || len(s.PresetPrefs) == 0 {
		return nil
	}
	src := s.PresetPrefs[strings.TrimSpace(scope)]
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]bool, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// MergeScopePresetPrefs updates only the provided preset preference keys for scope,
// preserving existing keys owned by sibling targets that share the same config file.
func (s *State) MergeScopePresetPrefs(scope string, prefs map[string]bool) {
	scope = strings.TrimSpace(scope)
	if s == nil || scope == "" || len(prefs) == 0 {
		return
	}
	if s.PresetPrefs == nil {
		s.PresetPrefs = map[string]map[string]bool{}
	}
	dst := s.PresetPrefs[scope]
	if dst == nil {
		dst = make(map[string]bool, len(prefs))
	}
	for k, v := range prefs {
		if tk := strings.TrimSpace(k); tk != "" {
			dst[tk] = v
		}
	}
	if len(dst) > 0 {
		s.PresetPrefs[scope] = dst
	}
}

func (s *State) ScopeManagedPresets(scope string) []string {
	if s == nil || len(s.ManagedPresets) == 0 {
		return nil
	}
	return dedupeStrings(s.ManagedPresets[strings.TrimSpace(scope)])
}

func (s *State) SetScopeManagedPresets(scope string, managed []string) {
	scope = strings.TrimSpace(scope)
	if s == nil || scope == "" {
		return
	}
	clean := dedupeStrings(managed)
	if len(clean) == 0 {
		delete(s.ManagedPresets, scope)
		return
	}
	if s.ManagedPresets == nil {
		s.ManagedPresets = map[string][]string{}
	}
	s.ManagedPresets[scope] = clean
}

func (s *State) exclusivePaths(target []string, skipTarget, skipRuntime string) []string {
	if len(target) == 0 {
		return nil
	}
	kept := append([]string{}, s.SelfPathEntries...)
	if bin := cleanNonEmptyPath(s.SelfBinDir); bin != "" {
		kept = append(kept, bin)
	}
	for id, tg := range s.Targets {
		if tg != nil && id != skipTarget {
			kept = append(kept, tg.PathEntries...)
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

func (s *State) ExclusivePathEntriesForTarget(targetID string) []string {
	targetID = strings.TrimSpace(targetID)
	if tg := s.Targets[targetID]; tg != nil {
		return s.exclusivePaths(tg.PathEntries, targetID, "")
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
	for _, tg := range s.Targets {
		if tg != nil {
			for _, p := range tg.PathEntries {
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

// LoadOrRecover loads state.json, recovering from disk if missing (with managed dirs) or corrupt.
func LoadOrRecover(appHome, version string, ids []string, onCorrupt func()) (*State, error) {
	statePath := filepath.Join(appHome, "state.json")
	if _, statErr := os.Lstat(statePath); errors.Is(statErr, os.ErrNotExist) && HasManagedDirs(appHome) {
		return FallbackFromDisk(appHome, version, ids), nil
	}
	st, err := Load(appHome, version)
	if err != nil {
		if errors.Is(err, ErrCorruptState) {
			_ = fsutil.ReplaceFile(statePath, filepath.Join(appHome, "state.json.corrupt"))
			if onCorrupt != nil {
				onCorrupt()
			}
			return FallbackFromDisk(appHome, version, ids), nil
		}
		return nil, err
	}
	return st, nil
}
