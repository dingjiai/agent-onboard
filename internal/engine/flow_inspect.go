package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/selfupdate"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	EnvStateMissing  = "missing"
	EnvStateOutdated = "outdated"
	EnvStateLatest   = "latest"

	EnvCategoryClient     = "client"
	EnvCategoryDependency = "dependency"

	EnvTierRequired = "required"

	inspectUpdateCheckTimeout = 4 * time.Second
)

// InspectOptions configures read-only device inspection behavior.
type InspectOptions struct {
	// CheckUpdates enables a bounded (4s), silent-fallback concurrent check for newer
	// npm versions of installed AI assistant CLIs.
	CheckUpdates bool
}

// ClientDepStatus summarizes a single runtime dependency required by a client variant.
type ClientDepStatus struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Ready   bool   `json:"ready"`
	Warn    bool   `json:"warn,omitempty"`
	Version string `json:"version,omitempty"`
	Detail  string `json:"detail"`
}

// AgentClientStatus summarizes a user-selectable client variant (CLI or desktop App)
// along with its runtime dependencies, version/update state, and launch metadata.
type AgentClientStatus struct {
	ID               string            `json:"id"`
	Kind             string            `json:"kind"` // "cli" or "app"
	Name             string            `json:"name"`
	LaunchLabel      string            `json:"launch_label"`
	Installed        bool              `json:"installed"`
	Managed          bool              `json:"managed,omitempty"`
	Version          string            `json:"version,omitempty"`
	LatestVersion    string            `json:"latest_version,omitempty"`
	UpdateAvailable  bool              `json:"update_available,omitempty"`
	EnvState         string            `json:"env_state"` // "missing", "outdated", or "latest"
	Location         string            `json:"location,omitempty"`
	SupportsUpdate   bool              `json:"supports_update"`
	SharedConfigNote string            `json:"shared_config_note,omitempty"`
	Dependencies     []ClientDepStatus `json:"dependencies"`
}

// RegistryConflictItem describes a read-only Windows registry env conflict and its manual delete command.
type RegistryConflictItem struct {
	Scope     string `json:"scope"`
	Name      string `json:"name"`
	DeleteCmd string `json:"delete_cmd"`
}

// AgentConfigStatus summarizes read-only installation, configuration, and key presence
// for a single AI coding agent. Plaintext API keys are NEVER populated or emitted.
type AgentConfigStatus struct {
	AgentID           string                 `json:"agent_id"`
	ShortName         string                 `json:"short_name"`
	DisplayName       string                 `json:"display_name"`
	ShortDesc         string                 `json:"short_desc"`
	Installed         bool                   `json:"installed"`
	Version           string                 `json:"version,omitempty"`
	BinaryPath        string                 `json:"binary_path,omitempty"`
	CompanionName     string                 `json:"companion_name,omitempty"`
	CompanionFound    bool                   `json:"companion_found"`
	CompanionPath     string                 `json:"companion_path,omitempty"`
	CompanionVersion  string                 `json:"companion_version,omitempty"`
	ConfigDir         string                 `json:"config_dir,omitempty"`
	ConfigPaths       []string               `json:"config_paths,omitempty"`
	ConfigExists      bool                   `json:"config_exists"`
	Configured        bool                   `json:"configured"`
	BaseURL           string                 `json:"base_url,omitempty"`
	Model             string                 `json:"model,omitempty"`
	KeyConfigured     bool                   `json:"key_configured"`
	CredentialState   config.CredentialState `json:"credential_state,omitempty"`
	OAuthConfigured   bool                   `json:"oauth_configured,omitempty"`
	ConflictReason    string                 `json:"conflict_reason,omitempty"`
	NetworkMode       config.NetworkMode     `json:"network_mode,omitempty"`
	ProxyURL          string                 `json:"proxy_url,omitempty"`
	OfflineTuning     bool                   `json:"offline_tuning,omitempty"`
	EnvKeyVars        []string               `json:"env_key_vars,omitempty"`
	RegistryConflicts []RegistryConflictItem `json:"registry_conflicts,omitempty"`
	HasBackup         bool                   `json:"has_backup"`
	Clients           []AgentClientStatus    `json:"clients,omitempty"`
}

// SummaryItem is one row in the concise 6-item read-only device overview.
type SummaryItem struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Status  string `json:"status"` // ok, warn, fail, muted
	Value   string `json:"value"`
	Subtext string `json:"subtext,omitempty"`
}

// InstalledEnvItem represents one currently installed client or runtime dependency
// on the machine, including ownership and safe per-component uninstall eligibility.
type InstalledEnvItem struct {
	ID           string   `json:"id"`
	Category     string   `json:"category"`       // "client" or "dependency"
	Tier         string   `json:"tier,omitempty"` // "", "required", or "recommended"
	Name         string   `json:"name"`
	Version      string   `json:"version,omitempty"`
	Managed      bool     `json:"managed"`
	UsedBy       []string `json:"used_by,omitempty"`
	CanUninstall bool     `json:"can_uninstall"`
	BlockReason  string   `json:"block_reason,omitempty"`
}

// DeviceSummary is the strictly read-only, secret-free device snapshot shared by
// both the CLI modular menu and the lightweight GUI workbench.
type DeviceSummary struct {
	Version           string              `json:"version"`
	Locale            string              `json:"locale"`
	Agents            []AgentConfigStatus `json:"agents"`
	InstalledEnv      []InstalledEnvItem  `json:"installed_env,omitempty"`
	CanFullUninstall  bool                `json:"can_full_uninstall"`
	CoreItems         []SummaryItem       `json:"core_items"`
	AdvancedItems     []detect.CheckItem  `json:"advanced_items"`
	AdvancedWarnCount int                 `json:"advanced_warn_count"`
	AdvancedFailCount int                 `json:"advanced_fail_count"`
	PrimaryFix        string              `json:"primary_fix,omitempty"`
	OtherFixes        []string            `json:"other_fixes,omitempty"`
}

// InspectDevice performs a fast, strictly read-only inspection of the current machine
// without querying remote package registries for updates.
func (e *Engine) InspectDevice(ctx context.Context) (*DeviceSummary, error) {
	return e.InspectDeviceWithOptions(ctx, InspectOptions{})
}

// InspectDeviceWithOptions performs a strictly read-only inspection of the current machine:
// OS, Node.js, registered AI agents (Codex CLI, Codex App, Claude Code), versions,
// existing configuration files, key presence (never plaintext), optional bounded update checks
// for installed npm CLIs, and collapsible advanced diagnostics.
func (e *Engine) InspectDeviceWithOptions(ctx context.Context, opts InspectOptions) (*DeviceSummary, error) {
	rep, agentDets, _, err := e.collectDoctor(ctx, DoctorOptions{})
	if err != nil {
		return nil, err
	}

	summary := &DeviceSummary{
		Version: e.Version,
		Locale:  i18n.Current(),
	}
	osName := strings.TrimSpace(rep.OS.Display)
	if osName == "" {
		osName = fmt.Sprintf("%s/%s", rep.OS.GOOS, rep.OS.GOARCH)
	}

	targetOS := rep.OS.GOOS
	var stState *state.State
	if strings.TrimSpace(e.AppHome) != "" {
		statePath := filepath.Join(e.AppHome, "state.json")
		if _, statErr := os.Stat(statePath); errors.Is(statErr, os.ErrNotExist) && state.HasManagedDirs(e.AppHome) {
			stState = state.FallbackFromDisk(e.AppHome, e.Version, e.registry().IDs())
		} else {
			loaded, stErr := state.LoadReadOnly(e.AppHome, e.Version)
			if errors.Is(stErr, state.ErrCorruptState) {
				stState = state.FallbackFromDisk(e.AppHome, e.Version, e.registry().IDs())
			} else if stErr == nil {
				stState = loaded
			}
		}
	}

	var agentCoreItems []SummaryItem
	coreDupIDs := map[string]struct{}{
		detect.CheckIDOS:   {},
		detect.CheckIDNode: {},
	}
	coreDupNames := map[string]struct{}{
		"操作系统":                 {},
		detect.CheckNameNodeJS: {},
	}

	for _, a := range e.registry().List() {
		meta := a.Meta()
		det := agentDets[meta.ID]

		st := AgentConfigStatus{
			AgentID:     meta.ID,
			ShortName:   strings.TrimSpace(strings.TrimSuffix(meta.DisplayName, " CLI")),
			DisplayName: meta.DisplayName,
			ShortDesc:   meta.ShortDesc,
		}
		if meta.Companion != nil {
			st.CompanionName = meta.Companion.Name
		}
		if det != nil {
			st.Installed = det.Installed
			st.Version = det.Version
			st.BinaryPath = det.BinaryPath
			st.CompanionFound = det.CompanionFound
			st.CompanionPath = det.CompanionPath
			st.CompanionVersion = det.CompanionVersion
			st.Configured = det.Configured
			if snap := det.ConfigSnapshot; snap != nil {
				st.ConfigDir = snap.ConfigDir
				st.ConfigPaths = snap.ConfigPaths
				st.ConfigExists = snap.ConfigExists
				st.HasBackup = snap.HasBackup
				if snap.Configured {
					st.Configured = true
				}
				st.BaseURL = snap.BaseURL
				st.Model = snap.Model
				st.KeyConfigured = snap.KeyConfigured
				st.CredentialState = snap.CredentialState
				st.OAuthConfigured = snap.OAuthConfigured
				st.ConflictReason = snap.ConflictReason
				st.NetworkMode = snap.NetworkMode
				st.ProxyURL = snap.ProxyURL
				st.OfflineTuning = snap.OfflineTuning
			}
		}
		if st.CompanionFound && st.CompanionVersion == "" {
			st.CompanionVersion = extractStorePackageVersion(st.CompanionPath)
		}

		for _, envVar := range meta.SecretEnvVars {
			if trimmed := strings.TrimSpace(envVar); trimmed != "" && strings.TrimSpace(os.Getenv(trimmed)) != "" {
				st.EnvKeyVars = append(st.EnvKeyVars, trimmed)
			}
		}
		st.RegistryConflicts = filterRegistryConflicts(rep.EnvAudit.RegistryEnvConflicts, meta.ConflictEnvVars)

		managedDir := e.managedInstallDirForAdapter(a)
		st.Clients = buildAgentClientStatuses(meta, targetOS, managedDir, stState, rep, st)
		summary.Agents = append(summary.Agents, st)

		coreDupIDs["agent_cli:"+meta.ID] = struct{}{}
		coreDupNames[meta.DisplayName] = struct{}{}
		if !strings.HasSuffix(meta.DisplayName, " CLI") {
			coreDupNames[meta.DisplayName+" CLI"] = struct{}{}
		}
		cliItem := SummaryItem{Key: meta.ID + "_cli", Label: meta.DisplayName}
		if st.Installed {
			cliItem.Status = string(ui.StatusOK)
			cliItem.Value = formatInstalledVersion(st.Version)
			cliItem.Subtext = st.BinaryPath
		} else {
			cliItem.Status = string(ui.StatusMuted)
			cliItem.Value = i18n.T("未安装", "Not installed")
		}
		agentCoreItems = append(agentCoreItems, cliItem)

		if comp := meta.Companion; comp != nil {
			coreDupIDs["agent_companion:"+comp.ID] = struct{}{}
			coreDupNames[comp.DisplayName] = struct{}{}
			coreDupNames[comp.Name] = struct{}{}
			compItem := SummaryItem{
				Key:   strings.ReplaceAll(comp.ID, "-", "_"),
				Label: comp.Name,
			}
			if st.CompanionFound {
				compItem.Status = string(ui.StatusOK)
				if st.CompanionVersion != "" {
					compItem.Value = i18n.Tf("已安装 %s（桌面端）", "Installed %s (Desktop)", st.CompanionVersion)
				} else {
					compItem.Value = i18n.T("已安装（桌面端）", "Installed (Desktop)")
				}
				compItem.Subtext = st.CompanionPath
			} else {
				compItem.Status = string(ui.StatusMuted)
				compItem.Value = i18n.T("未安装", "Not installed")
			}
			agentCoreItems = append(agentCoreItems, compItem)
		}
	}

	// Build the concise core summary table:
	// OS, Node.js, each registered agent (+ optional companion app), Config & API Key.
	osStatus := string(ui.StatusOK)
	osValue := osName
	if rep.OS.GOARCH != "" && !strings.Contains(strings.ToLower(osValue), strings.ToLower(rep.OS.GOARCH)) {
		osValue = fmt.Sprintf("%s (%s)", osValue, rep.OS.GOARCH)
	}
	if !rep.OS.Supported {
		osStatus = string(ui.StatusFail)
	}
	summary.CoreItems = append(summary.CoreItems, SummaryItem{
		Key:    "os",
		Label:  i18n.T("操作系统", "OS"),
		Status: osStatus,
		Value:  osValue,
	})

	nodeItem := SummaryItem{Key: "node", Label: "Node.js"}
	if rep.NodeFound {
		if rep.NodeMajor >= 18 {
			nodeItem.Status = string(ui.StatusOK)
			nodeItem.Value = rep.NodeVersion
		} else {
			nodeItem.Status = string(ui.StatusWarn)
			nodeItem.Value = i18n.Tf("%s（低于推荐 v18）", "%s (below recommended v18)", rep.NodeVersion)
		}
		nodeItem.Subtext = rep.NodePath
	} else {
		nodeItem.Status = string(ui.StatusMuted)
		nodeItem.Value = i18n.T("未安装", "Not installed")
		nodeItem.Subtext = i18n.T("安装 CLI 时会自动补齐便携版", "Portable Node LTS will be installed automatically with the CLI")
	}
	summary.CoreItems = append(summary.CoreItems, nodeItem)
	summary.CoreItems = append(summary.CoreItems, agentCoreItems...)
	summary.CoreItems = append(summary.CoreItems, buildConfigKeySummaryItem(summary.Agents))

	// Collect collapsible advanced details (disk, clock, proxy, mirror, permissions, Windows security, Git Bash, etc.)
	for _, item := range rep.Items {
		if item.ID != "" {
			if _, dup := coreDupIDs[item.ID]; dup {
				continue
			}
		}
		if _, dup := coreDupNames[strings.TrimSpace(item.Name)]; dup {
			continue
		}
		summary.AdvancedItems = append(summary.AdvancedItems, item)
		switch item.Status {
		case detect.StatusWarn:
			summary.AdvancedWarnCount++
		case detect.StatusFail:
			summary.AdvancedFailCount++
		}
	}
	summary.PrimaryFix, summary.OtherFixes = selectDoctorFixes(summary.AdvancedItems)

	summary.InstalledEnv = buildInstalledEnv(e.AppHome, stState, rep, summary.Agents)
	summary.CanFullUninstall = computeCanFullUninstall(e.AppHome, stState, summary.Agents, summary.InstalledEnv)

	if opts.CheckUpdates {
		e.populateCLIUpdateStates(ctx, summary, rep)
	}

	return summary, nil
}

// CLIUpdateInfo holds lightweight remote-only update status for a single installed CLI agent.
type CLIUpdateInfo struct {
	LatestVersion   string `json:"latest_version,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
}

// CheckCLIUpdatesOnly concurrently queries remote npm registries for installed npm CLIs
// without re-running host environment detection or local disk inspection.
func (e *Engine) CheckCLIUpdatesOnly(ctx context.Context) map[string]CLIUpdateInfo {
	out := map[string]CLIUpdateInfo{}
	if err := e.ensureDefaults(); err != nil {
		return out
	}
	checkCtx, cancel := context.WithTimeout(ctx, inspectUpdateCheckTimeout)
	defer cancel()

	proxyCfg := e.resolveProxy(checkCtx)
	client := e.httpClientFor(inspectUpdateCheckTimeout, proxyCfg)
	registries := e.resolvedNpmRegistries(checkCtx, client, proxyCfg)
	targetOS := e.resolvedTargetOS(nil)

	type target struct {
		agentID string
		pkg     string
		curVer  string
	}
	var targets []target
	for _, a := range e.registry().List() {
		meta := a.Meta()
		pkg := strings.TrimSpace(meta.NpmPackage)
		if pkg == "" {
			continue
		}
		deps := e.agentRuntimeDeps(a, nil, nil, targetOS, e.DetectOpts)
		lookFn := deps.LookToolFn
		if lookFn == nil {
			lookFn = detect.LookTool
		}
		var extraDirs []string
		if mdir := e.managedInstallDirForAdapter(a); mdir != "" {
			extraDirs = []string{mdir, filepath.Join(mdir, "bin")}
		}
		if _, ver, ok := lookFn(checkCtx, meta.BinaryName, extraDirs, "--version"); ok {
			targets = append(targets, target{agentID: meta.ID, pkg: pkg, curVer: ver})
		}
	}
	if len(targets) == 0 {
		return out
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, t := range targets {
		wg.Add(1)
		go func(tr target) {
			defer wg.Done()
			remoteVer, _, err := install.FetchLatestNpmVersion(checkCtx, client, registries, tr.pkg)
			if err != nil || strings.TrimSpace(remoteVer) == "" {
				return
			}
			avail := isRemoteVersionNewer(tr.curVer, remoteVer)
			mu.Lock()
			out[tr.agentID] = CLIUpdateInfo{
				LatestVersion:   strings.TrimSpace(remoteVer),
				UpdateAvailable: avail,
			}
			mu.Unlock()
		}(t)
	}
	wg.Wait()
	return out
}

func (e *Engine) populateCLIUpdateStates(ctx context.Context, summary *DeviceSummary, rep *detect.Report) {
	if summary == nil || len(summary.Agents) == 0 {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, inspectUpdateCheckTimeout)
	defer cancel()

	var proxyCfg = e.resolveProxy(checkCtx)
	if rep != nil && rep.Proxy.Mode != "" {
		proxyCfg = rep.Proxy
	}
	client := e.httpClientFor(inspectUpdateCheckTimeout, proxyCfg)
	registries := e.resolvedNpmRegistries(checkCtx, client, proxyCfg)

	type targetRef struct {
		agentIdx  int
		clientIdx int
		pkg       string
		curVer    string
	}
	var targets []targetRef
	for ai := range summary.Agents {
		ag := &summary.Agents[ai]
		a, ok := e.registry().Get(ag.AgentID)
		if !ok || a == nil {
			continue
		}
		pkg := strings.TrimSpace(a.Meta().NpmPackage)
		if pkg == "" {
			continue
		}
		for ci := range ag.Clients {
			cl := &ag.Clients[ci]
			if cl.Kind == "cli" && cl.Installed && cl.SupportsUpdate {
				targets = append(targets, targetRef{
					agentIdx:  ai,
					clientIdx: ci,
					pkg:       pkg,
					curVer:    cl.Version,
				})
			}
		}
	}
	if len(targets) == 0 {
		return
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, t := range targets {
		wg.Add(1)
		go func(tr targetRef) {
			defer wg.Done()
			remoteVer, _, err := install.FetchLatestNpmVersion(checkCtx, client, registries, tr.pkg)
			if err != nil || strings.TrimSpace(remoteVer) == "" {
				return
			}
			avail := isRemoteVersionNewer(tr.curVer, remoteVer)

			mu.Lock()
			cl := &summary.Agents[tr.agentIdx].Clients[tr.clientIdx]
			cl.LatestVersion = remoteVer
			cl.UpdateAvailable = avail
			cl.EnvState = computeClientEnvState(*cl)
			mu.Unlock()
		}(t)
	}
	wg.Wait()
}

func isRemoteVersionNewer(curVer, remoteVer string) bool {
	remoteVer = strings.TrimSpace(remoteVer)
	if remoteVer == "" {
		return false
	}
	if curSemVer, hasSemVer := selfupdate.ExtractSemVer(curVer); hasSemVer {
		if upd, evalErr := selfupdate.EvaluateUpdate(curSemVer, remoteVer, false); evalErr == nil {
			return upd
		}
		return strings.TrimPrefix(remoteVer, "v") != strings.TrimPrefix(curSemVer, "v")
	}
	curTrim := strings.TrimSpace(curVer)
	return curTrim != "" && remoteVer != curTrim
}

func extractStorePackageInner(location string) (string, bool) {
	s := strings.TrimSpace(location)
	if !strings.HasPrefix(s, "Microsoft Store (") || !strings.HasSuffix(s, ")") {
		return "", false
	}
	inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, "Microsoft Store ("), ")"))
	if inner == "" {
		return "", false
	}
	return inner, true
}

func extractStorePackageVersion(location string) string {
	inner, ok := extractStorePackageInner(location)
	if !ok {
		return ""
	}
	parts := strings.Split(inner, "_")
	if len(parts) < 2 {
		return ""
	}
	ver := strings.TrimSpace(parts[1])
	if ver == "" || ver[0] < '0' || ver[0] > '9' || !strings.Contains(ver, ".") {
		return ""
	}
	return ver
}

func computeClientEnvState(cs AgentClientStatus) string {
	if !cs.Installed {
		return EnvStateMissing
	}
	hasDepWarn := false
	for _, d := range cs.Dependencies {
		if d.Warn {
			hasDepWarn = true
			continue
		}
		if !d.Ready {
			return EnvStateMissing
		}
	}
	if hasDepWarn {
		return EnvStateOutdated
	}
	// Only managed CLIs can be upgraded in-place by agent-onboard; external global
	// installs surface UpdateAvailable/LatestVersion as informational badges without
	// lighting up an ineffectual "点击更新" action button.
	if cs.Managed && cs.UpdateAvailable {
		return EnvStateOutdated
	}
	return EnvStateLatest
}

func buildAgentClientStatuses(meta agent.Meta, targetOS, managedDir string, stState *state.State, rep *detect.Report, st AgentConfigStatus) []AgentClientStatus {
	variants := meta.EffectiveClients(targetOS)
	out := make([]AgentClientStatus, 0, len(variants))
	isWin := strings.EqualFold(strings.TrimSpace(targetOS), "windows")

	for _, v := range variants {
		cs := AgentClientStatus{
			ID:               v.ID,
			Kind:             v.Kind,
			Name:             v.Name,
			LaunchLabel:      v.LaunchLabel,
			SupportsUpdate:   v.SupportsUpdate,
			SharedConfigNote: v.SharedConfigNote,
			Dependencies:     []ClientDepStatus{},
		}
		if v.Kind == "app" {
			cs.Installed = st.CompanionFound
			cs.Version = st.CompanionVersion
			cs.Location = st.CompanionPath
			if cs.Installed && stState != nil && stState.HasManagedCompanion(v.ID) {
				if pkg := extractStorePackageName(cs.Location); pkg == "" || isSafeCodexAppxPackageName(pkg) {
					cs.Managed = true
				}
			}
		} else {
			cs.Installed = st.Installed
			cs.Version = st.Version
			cs.Location = st.BinaryPath
			cs.Managed = st.Installed && managedDir != "" && fsutil.IsSameOrDescendant(managedDir, st.BinaryPath)
		}
		if v.RequiresNode {
			dep := ClientDepStatus{ID: "node", Label: "Node.js"}
			if rep != nil && rep.NodeFound {
				dep.Version = strings.TrimSpace(rep.NodeVersion)
				if rep.NodeMajor >= meta.MinNodeMajor || meta.MinNodeMajor == 0 {
					dep.Ready = true
					dep.Detail = dep.Version
					if dep.Detail == "" {
						dep.Detail = i18n.T("已就绪", "Ready")
					}
				} else {
					dep.Warn = true
					dep.Detail = i18n.Tf("%s（需 ≥v%d）", "%s (requires v%d+)", dep.Version, meta.MinNodeMajor)
				}
			} else {
				dep.Detail = i18n.T("未安装", "Not installed")
			}
			cs.Dependencies = append(cs.Dependencies, dep)
		}
		if v.RequiresGitBash && isWin {
			dep := ClientDepStatus{ID: "git-bash", Label: "Git Bash"}
			if st.CompanionFound {
				dep.Ready = true
				dep.Version = strings.TrimSpace(st.CompanionVersion)
				if dep.Version != "" {
					dep.Detail = dep.Version
				} else {
					dep.Detail = i18n.T("已就绪", "Ready")
				}
			} else {
				dep.Detail = i18n.T("未安装", "Not installed")
			}
			cs.Dependencies = append(cs.Dependencies, dep)
		}
		cs.EnvState = computeClientEnvState(cs)
		out = append(out, cs)
	}
	return out
}

func formatInstalledVersion(ver string) string {
	trimmed := strings.TrimSpace(ver)
	if trimmed == "" {
		return i18n.T("已安装", "Installed")
	}
	return i18n.T("已安装 ", "Installed ") + trimmed
}

func buildConfigKeySummaryItem(agents []AgentConfigStatus) SummaryItem {
	item := SummaryItem{
		Key:   "config_key",
		Label: i18n.T("配置与密钥", "Config & API Key"),
	}
	var readyParts []string
	var partialParts []string
	var subParts []string

	for _, ag := range agents {
		short := strings.TrimSpace(strings.TrimSuffix(ag.DisplayName, " CLI"))
		switch {
		case ag.CredentialState == config.CredConflict:
			partialParts = append(partialParts, short+i18n.T(" 凭证冲突", " Auth Conflict"))
		case ag.CredentialState == config.CredOfficialOAuth || (ag.Configured && ag.OAuthConfigured && !ag.KeyConfigured):
			readyParts = append(readyParts, short+i18n.T(" 已就绪（官方登录）", " Ready (Official Login)"))
			subParts = append(subParts, short+i18n.T(" 官方账号 OAuth", " Official OAuth"))
		case ag.Configured && ag.KeyConfigured:
			readyParts = append(readyParts, short+i18n.T(" 已就绪", " Ready"))
			desc := short
			if ag.Model != "" {
				desc += " " + ag.Model
			}
			if ag.BaseURL != "" {
				desc += " @ " + ag.BaseURL
			}
			subParts = append(subParts, desc)
		case ag.BaseURL != "" || ag.KeyConfigured || len(ag.EnvKeyVars) > 0:
			if len(ag.EnvKeyVars) > 0 && !ag.ConfigExists && ag.BaseURL == "" && !ag.KeyConfigured {
				partialParts = append(partialParts, short+i18n.T(" 仅环境变量(", " env only (")+strings.Join(ag.EnvKeyVars, ",")+")")
			} else {
				partialParts = append(partialParts, short+i18n.T(" 配置不完整", " incomplete"))
			}
		}
	}

	switch {
	case len(readyParts) > 0 && len(partialParts) == 0:
		item.Status = string(ui.StatusOK)
		item.Value = strings.Join(readyParts, " · ")
	case len(readyParts) > 0 && len(partialParts) > 0:
		item.Status = string(ui.StatusWarn)
		item.Value = strings.Join(append(readyParts, partialParts...), " · ")
	case len(partialParts) > 0:
		item.Status = string(ui.StatusWarn)
		item.Value = strings.Join(partialParts, " · ")
	default:
		item.Status = string(ui.StatusMuted)
		item.Value = i18n.T("未配置（无本地配置与密钥）", "Not configured (no local config or API key)")
	}

	if len(subParts) > 0 {
		item.Subtext = strings.Join(subParts, " | ")
	}
	return item
}

// RenderDeviceSummary renders the concise read-only device card in the CLI,
// symmetrically consuming Agents[].Clients[] and EnvState (runtime dependencies +
// main program versions & update state) alongside optional advanced diagnostics.
func (e *Engine) RenderDeviceSummary(summary *DeviceSummary, showAdvanced bool) {
	if summary == nil || e.UI == nil {
		return
	}

	var rows []ui.CardRow
	for _, it := range summary.CoreItems {
		if it.Key == "os" {
			rows = append(rows, ui.CardRow{
				Label:   it.Label,
				Value:   it.Value,
				Status:  ui.StatusKind(it.Status),
				Subtext: it.Subtext,
			})
			break
		}
	}

	if len(summary.Agents) > 0 {
		for _, ag := range summary.Agents {
			for _, cl := range ag.Clients {
				rows = append(rows, buildClientSummaryCardRow(cl, e.UI.RichStyle()))
			}
		}
	} else {
		for _, it := range summary.CoreItems {
			if it.Key == "os" || it.Key == "config_key" {
				continue
			}
			rows = append(rows, ui.CardRow{
				Label:   it.Label,
				Value:   it.Value,
				Status:  ui.StatusKind(it.Status),
				Subtext: it.Subtext,
			})
		}
	}

	for _, it := range summary.CoreItems {
		if it.Key == "config_key" {
			rows = append(rows, ui.CardRow{
				Label:   it.Label,
				Value:   it.Value,
				Status:  ui.StatusKind(it.Status),
				Subtext: it.Subtext,
			})
			break
		}
	}

	e.UI.CardStart(i18n.T("设备环境检测（纯只读）", "Device Environment (Read-Only)"))
	for _, ag := range summary.Agents {
		rows = append(rows, buildAgentAuthNetworkRow(ag))
	}
	e.UI.CardRows(rows)
	e.UI.CardEnd()
	for _, ag := range summary.Agents {
		if names, cmds, adminHint := formatRegistryConflicts(ag.RegistryConflicts); len(names) > 0 {
			e.UI.Warn(i18n.Tf("%s 检测到注册表冲突变量（%s），手动清理%s：%s", "%s registry env conflicts (%s); remove manually%s: %s", ag.ShortName, names, adminHint, cmds))
		}
	}

	if !showAdvanced {
		if summary.AdvancedFailCount > 0 {
			e.UI.Fail(i18n.Tf(
				"高级详情中有 %d 项异常、%d 项提醒（如权限/网络/系统安全），输入 d 可展开查看。",
				"Advanced details: %d failed, %d warnings (permissions/network/security). Press d to expand.",
				summary.AdvancedFailCount, summary.AdvancedWarnCount,
			))
		} else if summary.AdvancedWarnCount > 0 {
			e.UI.Warn(i18n.Tf(
				"高级详情中有 %d 项提醒（如磁盘/代理/系统策略），输入 d 可展开查看。",
				"Advanced details: %d warnings (disk/proxy/policy). Press d to expand.",
				summary.AdvancedWarnCount,
			))
		} else if len(summary.AdvancedItems) > 0 {
			e.UI.Muted(i18n.Tf(
				"高级详情（网络镜像、磁盘、权限、系统安全等 %d 项）全部正常，输入 d 可展开查看。",
				"Advanced details (%d checks: mirror, disk, permissions, security) all passed. Press d to expand.",
				len(summary.AdvancedItems),
			))
		}
		return
	}

	e.UI.CardStart(i18n.T("高级检测详情", "Advanced Diagnostics"))
	advRows := make([]ui.CardRow, 0, len(summary.AdvancedItems))
	for _, it := range summary.AdvancedItems {
		st := ui.StatusOK
		switch it.Status {
		case detect.StatusWarn:
			st = ui.StatusWarn
		case detect.StatusFail:
			st = ui.StatusFail
		}
		advRows = append(advRows, ui.CardRow{
			Label:  it.Name,
			Value:  it.Detail,
			Status: st,
		})
	}
	e.UI.CardRows(advRows)
	e.UI.CardEnd()

	if summary.PrimaryFix != "" {
		e.UI.Warn(i18n.T("主要建议：", "Primary fix: ") + summary.PrimaryFix)
		for _, fix := range summary.OtherFixes {
			e.UI.Muted("  • " + fix)
		}
	}
}

func filterRegistryConflicts(conflicts []detect.RegistryEnvConflict, conflictVars []string) []RegistryConflictItem {
	var out []RegistryConflictItem
	for _, c := range conflicts {
		if !slices.ContainsFunc(conflictVars, func(v string) bool { return strings.EqualFold(strings.TrimSpace(v), strings.TrimSpace(c.Name)) }) {
			continue
		}
		scope, keyPath := strings.ToUpper(strings.TrimSpace(c.Scope)), `HKCU\Environment`
		if scope == "HKLM" {
			keyPath = `HKLM\SYSTEM\CurrentControlSet\Control\Session Manager\Environment`
		}
		out = append(out, RegistryConflictItem{Scope: scope, Name: c.Name, DeleteCmd: fmt.Sprintf(`reg delete "%s" /v %s /f`, keyPath, c.Name)})
	}
	return out
}

func formatRegistryConflicts(items []RegistryConflictItem) (namesStr, cmdsStr, adminHint string) {
	if len(items) == 0 {
		return "", "", ""
	}
	names, cmds := make([]string, len(items)), make([]string, len(items))
	hasHKLM := false
	for i, c := range items {
		names[i], cmds[i] = c.Scope+`\`+c.Name, c.DeleteCmd
		if strings.EqualFold(c.Scope, "HKLM") {
			hasHKLM = true
		}
	}
	if hasHKLM {
		adminHint = i18n.T("（含 HKLM 系统变量，需以管理员身份运行终端）", " (includes HKLM system vars; run terminal as Administrator)")
	}
	if len(cmds) == 1 {
		return strings.Join(names, ", "), cmds[0], adminHint
	}
	return strings.Join(names, ", "), "\n  " + strings.Join(cmds, "\n  "), adminHint
}

func buildAgentAuthNetworkRow(ag AgentConfigStatus) ui.CardRow {
	auth, st := i18n.T("未配置", "Unconfigured"), ui.StatusMuted
	if ag.CredentialState == config.CredOfficialOAuth {
		auth, st = i18n.T("官方 OAuth", "Official OAuth"), ui.StatusOK
	} else if ag.CredentialState == config.CredAPIKey {
		auth, st = i18n.T("API Key", "API Key"), ui.StatusOK
	} else if ag.CredentialState == config.CredConflict {
		auth, st = i18n.T("双凭证冲突", "Auth Conflict"), ui.StatusWarn
	}
	netLbl := i18n.T("跟随系统", "Inherit")
	if ag.NetworkMode == config.NetworkModeProxy {
		netLbl = i18n.Tf("独立代理 (%s)", "Proxy (%s)", ag.ProxyURL)
	} else if ag.NetworkMode == config.NetworkModeDirect {
		netLbl = i18n.T("直连", "Direct")
	}
	if len(ag.RegistryConflicts) > 0 && st != ui.StatusFail {
		st = ui.StatusWarn
	}
	return ui.CardRow{Label: ag.ShortName + i18n.T(" 认证/网络", " Auth/Net"), Value: auth + " · " + netLbl, Status: st, Subtext: ag.ConflictReason}
}

func buildClientSummaryCardRow(cl AgentClientStatus, rich bool) ui.CardRow {
	var val string
	st := ui.StatusMuted

	if !cl.Installed {
		val = i18n.T("未安装", "Not installed")
		st = ui.StatusMuted
	} else {
		ver := strings.TrimSpace(cl.Version)
		baseLabel := i18n.T("已安装", "Installed")
		if ver != "" {
			baseLabel = ver + i18n.T(" [已安装]", " [Installed]")
		}
		switch {
		case cl.EnvState == EnvStateOutdated && cl.Managed && cl.UpdateAvailable && cl.LatestVersion != "":
			if ver != "" {
				val = i18n.Tf("%s  ↑ 可更新至 %s", "%s  ↑ Update to %s", ver, cl.LatestVersion)
			} else {
				val = i18n.Tf("已安装  ↑ 可更新至 %s", "Installed  ↑ Update to %s", cl.LatestVersion)
			}
			st = ui.StatusWarn
		case cl.EnvState == EnvStateOutdated:
			val = baseLabel + i18n.T("（运行依赖需升级）", " (dependency update needed)")
			st = ui.StatusWarn
		case cl.EnvState == EnvStateMissing:
			val = baseLabel + i18n.T("（缺少必需运行依赖）", " (missing required dependency)")
			st = ui.StatusWarn
		case !cl.Managed && cl.UpdateAvailable && cl.LatestVersion != "":
			val = i18n.Tf("%s（外部安装，新版 %s）", "%s (external, latest %s)", baseLabel, cl.LatestVersion)
			st = ui.StatusWarn
		default:
			val = baseLabel
			st = ui.StatusOK
		}
	}

	return ui.CardRow{
		Label:   cl.Name,
		Value:   val,
		Status:  st,
		Subtext: formatClientDepsSummary(cl.Dependencies, rich),
	}
}

func formatClientDepsSummary(deps []ClientDepStatus, rich bool) string {
	if len(deps) == 0 {
		return i18n.T("运行依赖：免额外依赖", "Dependencies: none required")
	}
	parts := make([]string, 0, len(deps))
	for _, d := range deps {
		icon := "○"
		if !rich {
			icon = i18n.T("[未装]", "[Missing]")
		}
		switch {
		case d.Ready:
			if rich {
				icon = "✓"
			} else {
				icon = i18n.T("[就绪]", "[Ready]")
			}
		case d.Warn:
			if rich {
				icon = "⚠"
			} else {
				icon = i18n.T("[偏低]", "[Outdated]")
			}
		}
		detail := strings.TrimSpace(d.Detail)
		if detail != "" {
			parts = append(parts, fmt.Sprintf("%s %s %s", icon, d.Label, detail))
		} else {
			parts = append(parts, fmt.Sprintf("%s %s", icon, d.Label))
		}
	}
	return i18n.T("运行依赖：", "Dependencies: ") + strings.Join(parts, " · ")
}

func buildInstalledEnv(appHome string, _ *state.State, rep *detect.Report, agents []AgentConfigStatus) []InstalledEnvItem {
	var clients []InstalledEnvItem
	var deps []InstalledEnvItem
	depIndex := map[string]int{}

	managedNodeDir := ""
	managedGitDir := ""
	if strings.TrimSpace(appHome) != "" {
		managedNodeDir = install.RuntimeDir(appHome, "node")
		managedGitDir = install.RuntimeDir(appHome, "git")
	}

	for _, ag := range agents {
		for _, cl := range ag.Clients {
			if cl.Installed {
				item := InstalledEnvItem{
					ID:           cl.ID,
					Category:     EnvCategoryClient,
					Name:         cl.Name,
					Version:      strings.TrimSpace(cl.Version),
					Managed:      cl.Managed,
					CanUninstall: cl.Managed,
				}
				if !item.Managed {
					item.BlockReason = i18n.T("系统已有", "Pre-existing on system")
				}
				clients = append(clients, item)
			}

			for _, d := range cl.Dependencies {
				if !d.Ready && !d.Warn {
					continue
				}
				depID := strings.TrimSpace(d.ID)
				if depID == "" {
					continue
				}

				managed := false
				switch depID {
				case "node":
					managed = rep != nil && rep.NodeFound && managedNodeDir != "" && fsutil.IsSameOrDescendant(managedNodeDir, rep.NodePath)
				case "git-bash":
					managed = ag.CompanionFound && managedGitDir != "" && fsutil.IsSameOrDescendant(managedGitDir, ag.CompanionPath)
				}

				idx, exists := depIndex[depID]
				if !exists {
					idx = len(deps)
					depIndex[depID] = idx
					deps = append(deps, InstalledEnvItem{
						ID:       depID,
						Category: EnvCategoryDependency,
						Tier:     EnvTierRequired,
						Name:     strings.TrimSpace(d.Label),
						Version:  strings.TrimSpace(d.Version),
						Managed:  managed,
					})
				} else {
					if managed {
						deps[idx].Managed = true
					}
					if deps[idx].Version == "" && strings.TrimSpace(d.Version) != "" {
						deps[idx].Version = strings.TrimSpace(d.Version)
					}
				}

				if deps[idx].Tier == EnvTierRequired && cl.Installed && cl.Managed && !slices.Contains(deps[idx].UsedBy, cl.Name) {
					deps[idx].UsedBy = append(deps[idx].UsedBy, cl.Name)
				}
			}
		}
	}

	for i := range deps {
		if !deps[i].Managed {
			deps[i].UsedBy = nil
			deps[i].CanUninstall = false
			deps[i].BlockReason = i18n.T("系统已有", "Pre-existing on system")
			continue
		}
		deps[i].CanUninstall = len(deps[i].UsedBy) == 0
		if len(deps[i].UsedBy) > 0 {
			deps[i].BlockReason = i18n.Tf("供 %s 使用中", "Used by %s", strings.Join(deps[i].UsedBy, " / "))
		}
	}

	out := make([]InstalledEnvItem, 0, len(clients)+len(deps))
	out = append(out, clients...)
	out = append(out, deps...)
	return out
}

func computeCanFullUninstall(appHome string, st *state.State, agents []AgentConfigStatus, installed []InstalledEnvItem) bool {
	for _, it := range installed {
		if it.Managed {
			return true
		}
	}
	for _, ag := range agents {
		if ag.HasBackup {
			return true
		}
	}
	if st != nil {
		if len(st.Agents) > 0 || len(st.Runtimes) > 0 || len(st.Companions) > 0 ||
			strings.TrimSpace(st.SelfBinDir) != "" || len(st.SelfPathEntries) > 0 {
			return true
		}
	}
	if home := strings.TrimSpace(appHome); home != "" {
		if _, err := os.Stat(filepath.Join(home, "state.json")); err == nil {
			return true
		}
		if info, err := os.Stat(filepath.Join(home, "bin")); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}
