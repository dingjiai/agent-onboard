package engine

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func (e *Engine) registry() *agent.Registry {
	if e.Registry != nil {
		return e.Registry
	}
	return agent.NewRegistry()
}

func (e *Engine) configHomeOverrideFor(agentID string) string {
	norm := strings.ToLower(strings.TrimSpace(agentID))
	if norm == "" {
		return ""
	}
	for k, v := range e.AgentHomes {
		if strings.EqualFold(strings.TrimSpace(k), norm) && strings.TrimSpace(v) != "" {
			return filepath.Clean(strings.TrimSpace(v))
		}
	}
	if root := strings.TrimSpace(e.AgentHomeRoot); root != "" {
		return filepath.Join(filepath.Clean(root), norm)
	}
	return ""
}

func (e *Engine) resolvedTargetOS(rep *detect.Report) string {
	if rep != nil && strings.TrimSpace(rep.OS.GOOS) != "" {
		return strings.TrimSpace(rep.OS.GOOS)
	}
	if e.DetectOpts != nil && e.DetectOpts.OSOverride != nil && strings.TrimSpace(e.DetectOpts.OSOverride.GOOS) != "" {
		return strings.TrimSpace(e.DetectOpts.OSOverride.GOOS)
	}
	return runtime.GOOS
}

func (e *Engine) agentRuntimeDeps(
	a agent.Adapter,
	httpClient *http.Client,
	proxyCfg *netutil.ProxyConfig,
	targetOS string,
	dOpts *detect.Options,
) agent.RuntimeDeps {
	if strings.TrimSpace(targetOS) == "" {
		targetOS = e.resolvedTargetOS(nil)
	}
	deps := agent.RuntimeDeps{
		AppHome:          e.AppHome,
		NpmRegistry:      e.NpmRegistry,
		TargetOS:         targetOS,
		HTTPClient:       httpClient,
		ProxyConfig:      proxyCfg,
		PathStore:        e.userPathStore(),
		MachinePathStore: e.machinePathStore(),
		Runner:           e.Runner,
	}
	if a != nil {
		id := a.Meta().ID
		deps.ConfigHomeOverride = e.configHomeOverrideFor(id)
		def := e.registry().Default()
		isPrimary := (def != nil && id == def.Meta().ID) || id == "codex"
		if isPrimary && e.ConfigWriterFn != nil {
			home := deps.ConfigHomeOverride
			if home == "" {
				if resolved, err := a.ConfigHome(agent.RuntimeDeps{ConfigHomeOverride: deps.ConfigHomeOverride}); err == nil {
					home = resolved
				}
			}
			deps.ConfigWriterOverride = e.ConfigWriterFn(home)
		}
	}
	if dOpts != nil {
		deps.LookToolFn = dOpts.LookToolFn
	}
	return deps
}

func resolveExplicitAgent(flagVal string) string {
	if v := strings.TrimSpace(flagVal); v != "" {
		return strings.ToLower(v)
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_ONBOARD_AGENT")); v != "" {
		return strings.ToLower(v)
	}
	return ""
}

func (e *Engine) agentDisplayName(id string) string {
	if a, ok := e.registry().Get(id); ok && a != nil {
		return a.Meta().DisplayName
	}
	return id
}

func (e *Engine) defaultAgentIDForHint() string {
	if def := e.registry().Default(); def != nil {
		return def.Meta().ID
	}
	if ids := e.registry().IDs(); len(ids) > 0 {
		return ids[0]
	}
	return "codex"
}

func (e *Engine) defaultFallbackHint(defaultID string) string {
	for _, a := range e.registry().List() {
		if a.Meta().ID != defaultID {
			return i18n.Tf(
				"未指定 --agent，默认操作 %s（如需操作 %s 请附加 --agent %s）。",
				"No --agent specified; defaulting to %s (pass --agent %s for %s).",
				defaultID,
				i18n.T(a.Meta().DisplayName, a.Meta().ID),
				i18n.T(a.Meta().ID, a.Meta().DisplayName),
			)
		}
	}
	return i18n.Tf("未指定 --agent，默认操作 %s。", "No --agent specified; defaulting to %s.", defaultID)
}

func (e *Engine) lookupAgent(id string) (agent.Adapter, error) {
	norm := strings.ToLower(strings.TrimSpace(id))
	a, ok := e.registry().Get(norm)
	if !ok || a == nil {
		ids := e.registry().IDs()
		return nil, &ui.UserError{
			Title: i18n.Tf("不支持的 AI 助手：%s", "Unsupported AI assistant: %s", strings.TrimSpace(id)),
			Cause: i18n.Tf("当前支持的助手为：%s。", "Supported assistants: %s.", strings.Join(ids, i18n.T("、", ", "))),
			Fix: []string{
				i18n.Tf("请使用 --agent 指定目标助手（可选：%s）。", "Specify a target assistant via --agent (%s).", strings.Join(ids, " / ")),
				i18n.T("运行 agent-onboard --help 查看完整用法。", "Run `agent-onboard --help` for full usage."),
			},
		}
	}
	return a, nil
}

func (e *Engine) resolveTargetAgent(flagVal string, warnFallback bool) (agent.Adapter, error) {
	if explicit := resolveExplicitAgent(flagVal); explicit != "" {
		return e.lookupAgent(explicit)
	}
	reg := e.registry()
	def := reg.Default()
	if def == nil {
		return nil, errors.New(i18n.T("未注册任何 AI 助手适配器", "no AI assistant adapters registered"))
	}
	if warnFallback && reg.Len() >= 2 {
		e.UI.Warn(e.defaultFallbackHint(def.Meta().ID))
	}
	return def, nil
}

func (e *Engine) isAgentConfigured(a agent.Adapter) bool {
	if a == nil {
		return false
	}
	deps := e.agentRuntimeDeps(a, nil, nil, e.resolvedTargetOS(nil), nil)
	w, err := a.Config(deps)
	if err != nil || w == nil {
		return false
	}
	cfg, err := w.ReadCurrent()
	return err == nil && cfg != nil && strings.TrimSpace(cfg.BaseURL) != "" && strings.TrimSpace(cfg.APIKey) != ""
}

func (e *Engine) configuredAgents() []agent.Adapter {
	var out []agent.Adapter
	for _, a := range e.registry().List() {
		if e.isAgentConfigured(a) {
			out = append(out, a)
		}
	}
	return out
}

func (e *Engine) agentBackupDir(a agent.Adapter, st *state.State) string {
	if a == nil {
		return ""
	}
	deps := e.agentRuntimeDeps(a, nil, nil, e.resolvedTargetOS(nil), nil)
	if w, err := a.Config(deps); err == nil && w != nil {
		if dir := strings.TrimSpace(w.BackupDir()); dir != "" {
			return dir
		}
	}
	if st != nil {
		if ag := st.Agents[a.Meta().ID]; ag != nil && strings.TrimSpace(ag.BackupDir) != "" {
			return strings.TrimSpace(ag.BackupDir)
		}
	}
	return ""
}

func (e *Engine) managedInstallDirForAdapter(a agent.Adapter) string {
	if a == nil || strings.TrimSpace(e.AppHome) == "" {
		return ""
	}
	sub := strings.TrimSpace(a.Meta().ManagedSubdir)
	if sub == "" {
		id := strings.ToLower(strings.TrimSpace(a.Meta().ID))
		if id == "" {
			id = "default"
		}
		sub = "agents/" + id + "/npm"
	}
	return install.ManagedInstallDir(e.AppHome, sub)
}

type managedAgentDiskInfo struct {
	hasBackup  bool
	backupDir  string
	hasInstall bool
	installDir string
}

func (e *Engine) inspectManagedAgentOnDisk(a agent.Adapter, st *state.State) managedAgentDiskInfo {
	var info managedAgentDiskInfo
	if bdir := e.agentBackupDir(a, st); bdir != "" {
		if _, err := os.Stat(filepath.Join(bdir, config.ManifestFile)); err == nil {
			info.hasBackup = true
			info.backupDir = bdir
		}
	}
	if mdir := e.managedInstallDirForAdapter(a); mdir != "" {
		if stat, err := os.Stat(mdir); err == nil && stat.IsDir() {
			info.hasInstall = true
			info.installDir = mdir
		}
	}
	return info
}

func (e *Engine) discoverManagedAgents(st *state.State) []agent.Adapter {
	var out []agent.Adapter
	for _, a := range e.registry().List() {
		id := a.Meta().ID
		if st != nil && st.Agents[id] != nil {
			out = append(out, a)
			continue
		}
		if disk := e.inspectManagedAgentOnDisk(a, st); disk.hasBackup || disk.hasInstall {
			out = append(out, a)
		}
	}
	return out
}

func hasManagedCompanionForAgent(st *state.State, agentID string) bool {
	if st == nil {
		return false
	}
	for _, comp := range st.Companions {
		if comp != nil && strings.EqualFold(strings.TrimSpace(comp.AgentID), agentID) {
			return true
		}
	}
	return false
}

func (e *Engine) syncDiscoveredAgentsIntoState(st *state.State) {
	if st == nil {
		return
	}
	hasManagedNode := st.Runtimes["node"] != nil
	for _, a := range e.registry().List() {
		meta := a.Meta()
		id := meta.ID
		disk := e.inspectManagedAgentOnDisk(a, st)
		if !disk.hasBackup && !disk.hasInstall {
			continue
		}
		if !disk.hasInstall && st.Agents[id] == nil && hasManagedCompanionForAgent(st, id) {
			continue
		}
		ag := st.EnsureAgent(id)
		if disk.hasBackup && strings.TrimSpace(ag.BackupDir) == "" {
			ag.BackupDir = disk.backupDir
		}
		if disk.hasInstall && !ag.ManagedInstall && strings.TrimSpace(ag.InstallDir) == "" {
			ag.InstallKind = state.InstallKindNpm
			ag.ManagedInstall = true
			ag.InstallDir = disk.installDir
			if hasManagedNode && meta.MinNodeMajor > 0 {
				st.AddRuntimeUser("node", id)
			}
		}
	}
}
