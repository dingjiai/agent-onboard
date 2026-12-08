package engine

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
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
	if len(e.AgentHomes) > 0 {
		if v := strings.TrimSpace(e.AgentHomes[norm]); v != "" {
			return filepath.Clean(v)
		}
		for k, v := range e.AgentHomes {
			if strings.EqualFold(strings.TrimSpace(k), norm) && strings.TrimSpace(v) != "" {
				return filepath.Clean(strings.TrimSpace(v))
			}
		}
	}
	switch norm {
	case "codex":
		if v := strings.TrimSpace(e.CodexHome); v != "" {
			return filepath.Clean(v)
		}
	case "claude":
		if v := strings.TrimSpace(e.ClaudeHome); v != "" {
			return filepath.Clean(v)
		}
	}
	if root := strings.TrimSpace(e.DefaultAgentHomeRoot); root != "" {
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
		deps.DetectAppFn = dOpts.DetectAppFn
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
			return fmt.Sprintf("未指定 --agent，默认操作 %s（如需操作 %s 请附加 --agent %s）。", defaultID, a.Meta().DisplayName, a.Meta().ID)
		}
	}
	return fmt.Sprintf("未指定 --agent，默认操作 %s。", defaultID)
}

func (e *Engine) lookupAgent(id string) (agent.Adapter, error) {
	norm := strings.ToLower(strings.TrimSpace(id))
	a, ok := e.registry().Get(norm)
	if !ok || a == nil {
		ids := e.registry().IDs()
		supported := strings.Join(ids, "、")
		return nil, &ui.UserError{
			Title: fmt.Sprintf("不支持的 AI 助手：%s", strings.TrimSpace(id)),
			Cause: fmt.Sprintf("当前支持的助手为：%s。", supported),
			Fix: []string{
				fmt.Sprintf("请使用 --agent 指定目标助手（可选：%s）。", strings.Join(ids, " / ")),
				"运行 agent-onboard --help 查看完整用法。",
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
		return nil, errors.New("未注册任何 AI 助手适配器")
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
	if err != nil || cfg == nil {
		return false
	}
	return strings.TrimSpace(cfg.BaseURL) != "" && strings.TrimSpace(cfg.APIKey) != ""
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
		if dir := strings.TrimSpace(st.ConfigBackups[a.Meta().ID]); dir != "" {
			return dir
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
		if id != "" && id != "codex" {
			sub = "agents/" + id + "/npm"
		} else {
			sub = "npm-global"
		}
	}
	return install.ManagedInstallDir(e.AppHome, sub)
}

func (e *Engine) discoverManagedAgents(st *state.State) []agent.Adapter {
	var out []agent.Adapter
	for _, a := range e.registry().List() {
		meta := a.Meta()
		id := meta.ID
		managed := false
		if st != nil {
			if st.Agents[id] != nil {
				managed = true
			}
			if strings.TrimSpace(st.ConfigBackups[id]) != "" {
				managed = true
			}
			if meta.ManagedSubdir == "npm-global" && (st.ManagedCodex || strings.TrimSpace(st.ManagedNpmDir) != "") {
				managed = true
			}
		}
		if !managed {
			if bdir := e.agentBackupDir(a, st); bdir != "" {
				if _, err := os.Stat(filepath.Join(bdir, config.ManifestFile)); err == nil {
					managed = true
				}
			}
		}
		if !managed {
			if mdir := e.managedInstallDirForAdapter(a); mdir != "" {
				if info, err := os.Stat(mdir); err == nil && info.IsDir() {
					managed = true
				}
			}
		}
		if managed {
			out = append(out, a)
		}
	}
	return out
}

// syncDiscoveredAgentsIntoState hydrates in-memory st.Agents with any on-disk
// managed config backups or managed install prefixes discovered for registered
// adapters so single-agent uninstall never falsely assumes zero agents remain
// when another adapter has active on-disk managed state (ENG-P1-3, A-NEW-3).
func (e *Engine) syncDiscoveredAgentsIntoState(st *state.State) {
	if st == nil {
		return
	}
	hasManagedNode := st.Runtimes["node"] != nil || strings.TrimSpace(st.ManagedNodeDir) != ""
	for _, a := range e.registry().List() {
		meta := a.Meta()
		id := meta.ID
		var (
			hasBackupOnDisk  bool
			backupDir        string
			hasInstallOnDisk bool
			installDir       string
		)
		if bdir := e.agentBackupDir(a, st); bdir != "" {
			if _, err := os.Stat(filepath.Join(bdir, config.ManifestFile)); err == nil {
				hasBackupOnDisk = true
				backupDir = bdir
			}
		}
		if mdir := e.managedInstallDirForAdapter(a); mdir != "" {
			if info, err := os.Stat(mdir); err == nil && info.IsDir() {
				hasInstallOnDisk = true
				installDir = mdir
			}
		}
		if !hasBackupOnDisk && !hasInstallOnDisk {
			continue
		}
		ag := st.EnsureAgent(id)
		if hasBackupOnDisk && strings.TrimSpace(ag.BackupDir) == "" {
			ag.BackupDir = backupDir
			st.ConfigBackups[id] = backupDir
		}
		if hasInstallOnDisk && !ag.ManagedInstall && strings.TrimSpace(ag.InstallDir) == "" {
			ag.InstallKind = state.InstallKindNpm
			ag.ManagedInstall = true
			ag.InstallDir = installDir
			if hasManagedNode && meta.MinNodeMajor > 0 {
				st.AddRuntimeUser("node", id)
			}
		}
	}
}
