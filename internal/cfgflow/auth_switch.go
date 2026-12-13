package cfgflow

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/profile"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// AuthSwitchResult reports the outcome of a <10ms local credential projection
// (ActivateOfficialAuth or ActivateSavedAPIKey) with zero network requests.
type AuthSwitchResult struct {
	AgentID         string            `json:"agent_id"`
	AuthStatus      config.AuthStatus `json:"auth_status"`
	SavedToVault    bool              `json:"saved_to_vault,omitempty"`
	CleanedConflict bool              `json:"cleaned_conflict,omitempty"`
	PresetsApplied  bool              `json:"presets_applied,omitempty"`
	BackupDir       string            `json:"backup_dir,omitempty"`
	Warnings        []string          `json:"warnings,omitempty"`
}

type fileSnap struct {
	path    string
	data    []byte
	existed bool
}

// PreLoginSnapshot captures pre-login target files and backup directory metadata for atomic rollback.
type PreLoginSnapshot struct {
	targets         []fileSnap
	backupDir       string
	hadBackupDir    bool
	manifestPath    string
	manifestData    []byte
	manifestExisted bool
	existingBaks    map[string]struct{}
	scope           string
	prevManaged     []string
	hadPrevState    bool
}

// PrepareLoginResult summarizes the offline preparation step before launching an official login process.
type PrepareLoginResult struct {
	SavedToVault    bool
	CleanedConflict bool
	PresetsApplied  bool
	BackupDir       string
	Warnings        []string
	Snapshot        *PreLoginSnapshot
}

func (r *Runner) recordTargetBackupDir(adapter agent.Adapter, deps agent.RuntimeDeps, backupDir string) error {
	if backupDir == "" || adapter == nil {
		return nil
	}
	st, stErr := r.loadOrRecoverState()
	if stErr != nil {
		return stErr
	}
	if st == nil {
		return nil
	}
	if recordTargetBackupMeta(st, adapter, deps, backupDir) {
		return state.Save(r.AppHome, st)
	}
	return nil
}

func (r *Runner) snapshotLiveProfileToVault(w config.Writer, authScope string) (bool, error) {
	cfg := config.ReadLiveProfile(w)
	if cfg == nil {
		return false, nil
	}
	if r.UI != nil {
		r.UI.RegisterSecret(cfg.APIKey)
	}
	if err := profile.Save(r.AppHome, profile.SavedProfile{
		AgentID:           authScope,
		BaseURL:           cfg.BaseURL,
		APIKey:            cfg.APIKey,
		Model:             cfg.Model,
		OpusModel:         cfg.OpusModel,
		SonnetModel:       cfg.SonnetModel,
		HaikuModel:        cfg.HaikuModel,
		AuthMode:          cfg.AuthMode,
		AllowInsecureHTTP: strings.HasPrefix(strings.ToLower(strings.TrimSpace(cfg.BaseURL)), "http://"),
	}); err != nil {
		return false, err
	}
	return true, nil
}

// InspectAuth reads the current local AuthStatus for adapter without network I/O.
func (r *Runner) InspectAuth(adapter agent.Adapter) (config.AuthStatus, bool) {
	if adapter == nil {
		return config.AuthStatus{}, false
	}
	deps := r.offlineDeps(adapter)
	w, err := adapter.Config(deps)
	if err != nil || w == nil {
		return config.AuthStatus{}, false
	}
	st, err := w.InspectAuth()
	if err != nil {
		return config.AuthStatus{}, false
	}
	return st, true
}

// ActivateOfficialAuth performs a pure-local (<10ms, zero network) switch to an
// already-present official OAuth session.
func (r *Runner) ActivateOfficialAuth(ctx context.Context, adapter agent.Adapter) (*AuthSwitchResult, error) {
	return r.ActivateOfficialAuthWithWorkspace(ctx, adapter, "")
}

// ActivateOfficialAuthWithWorkspace switches to an already-present official OAuth session
// while honoring persisted preset preferences, managed preset tokens, and effective workspace trust.
func (r *Runner) ActivateOfficialAuthWithWorkspace(_ context.Context, adapter agent.Adapter, workspaceDir string) (*AuthSwitchResult, error) {
	meta := adapter.Meta()
	deps := r.offlineDeps(adapter)
	scope := agent.AuthScope(adapter)
	res := &AuthSwitchResult{AgentID: meta.ID}

	if err := r.withLock(func() error {
		writer, wErr := adapter.Config(deps)
		if wErr != nil {
			return wErr
		}
		st, aErr := writer.InspectAuth()
		if aErr != nil {
			return aErr
		}
		if !st.OAuthPresent {
			return &ui.UserError{
				Title: i18n.Tf("未检测到本地 %s 官方账号凭证", "No local %s official OAuth session found", meta.DisplayName),
				Cause: i18n.T("当前机器尚未完成该助手的官方 OAuth 登录，无法直接切换。", "Official OAuth credentials are not present on disk yet."),
				Fix:   []string{i18n.Tf("请先执行官方账号登录（如 agent-onboard login --agent %s）。", "Run official login first (e.g. `agent-onboard login --agent %s`).", meta.ID)},
			}
		}
		saved, sErr := r.snapshotLiveProfileToVault(writer, scope)
		if sErr != nil {
			return sErr
		}
		res.SavedToVault = saved
		prepRes, pErr := writer.PrepareOfficialLogin()
		if pErr != nil {
			return pErr
		}
		if prepRes != nil && len(prepRes.WrittenPaths) > 0 {
			res.CleanedConflict, res.BackupDir = true, prepRes.BackupDir
			res.Warnings = append(res.Warnings, prepRes.Warnings...)
			if err := r.recordTargetBackupDir(adapter, deps, prepRes.BackupDir); err != nil {
				return err
			}
		}
		stCfg, stErr := r.loadOrRecoverState()
		if stErr != nil {
			return stErr
		}
		if stCfg != nil {
			pRes, pErr := writer.ApplyPresets(config.PresetSyncOptions{
				TargetOS:     r.targetOS(),
				Locale:       i18n.Current(),
				WorkspaceDir: strings.TrimSpace(workspaceDir),
				Prefs:        stCfg.ScopePresetPrefs(scope),
				Managed:      stCfg.ScopeManagedPresets(scope),
			})
			if pErr != nil {
				return pErr
			}
			if pRes != nil && len(pRes.WrittenPaths) > 0 {
				res.PresetsApplied = true
				if res.BackupDir == "" {
					res.BackupDir = pRes.BackupDir
				}
				res.Warnings = append(res.Warnings, pRes.Warnings...)
				prevManaged := stCfg.ScopeManagedPresets(scope)
				stCfg.SetScopeManagedPresets(scope, pRes.ManagedPresets)
				stateChanged := !slices.Equal(prevManaged, stCfg.ScopeManagedPresets(scope))
				if pRes.BackupDir != "" {
					if recordTargetBackupMeta(stCfg, adapter, deps, pRes.BackupDir) {
						stateChanged = true
					}
				}
				if stateChanged {
					if saveErr := state.Save(r.AppHome, stCfg); saveErr != nil {
						return saveErr
					}
				}
			}
		}
		res.AuthStatus = st
		if updated, uErr := writer.InspectAuth(); uErr == nil {
			res.AuthStatus = updated
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return res, nil
}

// ActivateSavedAPIKey performs a pure-local (<10ms, zero network) switch back to the
// API key profile stored in <AppHome>/profiles/<scope>.json.
func (r *Runner) ActivateSavedAPIKey(ctx context.Context, adapter agent.Adapter) (*AuthSwitchResult, error) {
	return r.ActivateSavedAPIKeyWithWorkspace(ctx, adapter, "")
}

// ActivateSavedAPIKeyWithWorkspace switches back to the saved API key profile while honoring
// persisted preset preferences, managed preset tokens, and effective workspace trust.
func (r *Runner) ActivateSavedAPIKeyWithWorkspace(_ context.Context, adapter agent.Adapter, workspaceDir string) (*AuthSwitchResult, error) {
	meta := adapter.Meta()
	scope := agent.AuthScope(adapter)
	prof, err := profile.Load(r.AppHome, scope)
	if err != nil {
		return nil, err
	}
	if prof == nil {
		return nil, &ui.UserError{
			Title: i18n.Tf("未找到已保存的 %s API Key 配置", "No saved %s API Key profile found", meta.DisplayName),
			Cause: i18n.T("本地密钥保险箱中没有可恢复的 API Key 快照。", "The local profile vault does not contain a saved API Key snapshot."),
			Fix:   []string{i18n.Tf("请先填写 Base URL 与 API Key 并保存配置（或运行 agent-onboard configure --agent %s）。", "Enter your Base URL and API Key and save config (or run `agent-onboard configure --agent %s`).", meta.ID)},
		}
	}
	if r.UI != nil {
		r.UI.RegisterSecret(prof.APIKey)
	}
	deps := r.offlineDeps(adapter)
	res := &AuthSwitchResult{AgentID: meta.ID}

	if err := r.withLock(func() error {
		writer, wErr := adapter.Config(deps)
		if wErr != nil {
			return wErr
		}
		st, stErr := r.loadOrRecoverState()
		if stErr != nil {
			return stErr
		}
		writeRes, wrErr := writer.Write(config.WriteOptions{
			BaseURL: prof.BaseURL, APIKey: prof.APIKey, Model: prof.Model,
			OpusModel: prof.OpusModel, SonnetModel: prof.SonnetModel, HaikuModel: prof.HaikuModel,
			TargetOS: r.targetOS(), AuthMode: prof.AuthMode, AllowEmptyModel: true,
			WorkspaceDir: strings.TrimSpace(workspaceDir), Locale: i18n.Current(),
			PresetPrefs: st.ScopePresetPrefs(scope), ManagedPresets: st.ScopeManagedPresets(scope),
		})
		if wrErr != nil {
			return wrErr
		}
		if writeRes != nil {
			res.BackupDir = writeRes.BackupDir
			res.Warnings = append(res.Warnings, writeRes.Warnings...)
			prevManaged := st.ScopeManagedPresets(scope)
			st.SetScopeManagedPresets(scope, writeRes.ManagedPresets)
			stateChanged := !slices.Equal(prevManaged, st.ScopeManagedPresets(scope))
			if writeRes.BackupDir != "" {
				if recordTargetBackupMeta(st, adapter, deps, writeRes.BackupDir) {
					stateChanged = true
				}
			}
			if stateChanged {
				if saveErr := state.Save(r.AppHome, st); saveErr != nil {
					return saveErr
				}
			}
		}
		if authSt, aErr := writer.InspectAuth(); aErr == nil {
			res.AuthStatus = authSt
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return res, nil
}

// PrepareOfficialLogin snapshots any live third-party profile into the 0600 vault and
// strips conflicting API key fields from live config, returning a PreLoginSnapshot for rollback.
func (r *Runner) PrepareOfficialLogin(adapter agent.Adapter) (*PrepareLoginResult, error) {
	return r.PrepareOfficialLoginWithWorkspace(adapter, "")
}

// PrepareOfficialLoginWithWorkspace prepares for official OAuth login and also applies
// the target's enabled onboarding presets (including workspace trust) within the same atomic snapshot.
func (r *Runner) PrepareOfficialLoginWithWorkspace(adapter agent.Adapter, workspaceDir string) (*PrepareLoginResult, error) {
	deps := r.offlineDeps(adapter)
	out := &PrepareLoginResult{}

	if err := r.withLock(func() error {
		writer, wErr := adapter.Config(deps)
		if wErr != nil {
			return wErr
		}
		scope := agent.AuthScope(adapter)
		saved, sErr := r.snapshotLiveProfileToVault(writer, scope)
		if sErr != nil {
			return sErr
		}
		out.SavedToVault = saved
		bDir := strings.TrimSpace(writer.BackupDir())
		curSnap := &PreLoginSnapshot{backupDir: bDir, existingBaks: map[string]struct{}{}, scope: scope}
		if stSnap, stErr := r.loadOrRecoverState(); stErr == nil && stSnap != nil {
			curSnap.prevManaged = stSnap.ScopeManagedPresets(scope)
			curSnap.hadPrevState = true
		}
		for _, tp := range config.OfficialLoginSnapshotPaths(writer) {
			if strings.TrimSpace(tp) == "" {
				continue
			}
			if raw, existed, rErr := config.ReadOptional(tp); rErr == nil {
				curSnap.targets = append(curSnap.targets, fileSnap{path: tp, data: raw, existed: existed})
			}
		}
		if bDir != "" {
			if info, sErr := os.Stat(bDir); sErr == nil && info.IsDir() {
				curSnap.hadBackupDir, curSnap.manifestPath = true, filepath.Join(bDir, config.ManifestFile)
				if raw, existed, rErr := config.ReadOptional(curSnap.manifestPath); rErr == nil {
					curSnap.manifestData, curSnap.manifestExisted = raw, existed
				}
				if entries, dErr := os.ReadDir(bDir); dErr == nil {
					for _, entry := range entries {
						if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".bak") {
							curSnap.existingBaks[entry.Name()] = struct{}{}
						}
					}
				}
			}
		}
		prepRes, pErr := writer.PrepareOfficialLogin()
		if pErr != nil {
			return pErr
		}
		if prepRes != nil && len(prepRes.WrittenPaths) > 0 {
			out.Snapshot, out.CleanedConflict, out.BackupDir = curSnap, true, prepRes.BackupDir
			out.Warnings = append(out.Warnings, prepRes.Warnings...)
			if err := r.recordTargetBackupDir(adapter, deps, prepRes.BackupDir); err != nil {
				return err
			}
		}
		st, stErr := r.loadOrRecoverState()
		if stErr != nil {
			return stErr
		}
		if st != nil {
			// Record target paths (e.g. ~/.claude.json) that did not exist prior to
			// ApplyPresets so RollbackOfficialLogin removes newly created orphan files
			// without ever whole-file overwriting a pre-existing runtime state file.
			preAbsent := make([]string, 0, len(writer.TargetPaths()))
			for _, tp := range writer.TargetPaths() {
				if strings.TrimSpace(tp) == "" {
					continue
				}
				alreadyTracked := false
				for _, snapT := range curSnap.targets {
					if fsutil.SamePath(snapT.path, tp) {
						alreadyTracked = true
						break
					}
				}
				if alreadyTracked {
					continue
				}
				if _, sErr := os.Stat(tp); os.IsNotExist(sErr) {
					preAbsent = append(preAbsent, tp)
				}
			}
			pRes, pErr := writer.ApplyPresets(config.PresetSyncOptions{
				TargetOS:     r.targetOS(),
				Locale:       i18n.Current(),
				WorkspaceDir: strings.TrimSpace(workspaceDir),
				Prefs:        st.ScopePresetPrefs(scope),
				Managed:      st.ScopeManagedPresets(scope),
			})
			if pErr != nil {
				return pErr
			}
			if pRes != nil && len(pRes.WrittenPaths) > 0 {
				for _, wp := range pRes.WrittenPaths {
					for _, absent := range preAbsent {
						if fsutil.SamePath(wp, absent) {
							curSnap.targets = append(curSnap.targets, fileSnap{path: wp, existed: false})
							break
						}
					}
				}
				out.PresetsApplied = true
				out.Warnings = append(out.Warnings, pRes.Warnings...)
				if out.Snapshot == nil {
					out.Snapshot = curSnap
				}
				if out.BackupDir == "" {
					out.BackupDir = pRes.BackupDir
				}
				st.SetScopeManagedPresets(scope, pRes.ManagedPresets)
				if pRes.BackupDir != "" {
					recordTargetBackupMeta(st, adapter, deps, pRes.BackupDir)
				}
				if saveErr := state.Save(r.AppHome, st); saveErr != nil {
					return saveErr
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// RollbackOfficialLogin atomically restores the pre-login config files and backup dir snapshot.
func (r *Runner) RollbackOfficialLogin(adapter agent.Adapter, snap *PreLoginSnapshot) {
	if snap == nil || adapter == nil {
		return
	}
	_ = r.withLock(func() error {
		for _, t := range snap.targets {
			if t.existed {
				_ = fsutil.AtomicWriteFile(t.path, t.data, 0o600)
			} else {
				_ = fsutil.RemoveFilePreservingSymlink(t.path)
				if strings.EqualFold(filepath.Base(filepath.Dir(t.path)), "cache") {
					_ = os.Remove(filepath.Dir(t.path))
				}
			}
		}
		var stateDirty bool
		var st *state.State
		loadSt := func() *state.State {
			if st == nil {
				if loaded, stErr := r.loadOrRecoverState(); stErr == nil {
					st = loaded
				}
			}
			return st
		}
		if snap.backupDir != "" {
			if !snap.hadBackupDir {
				_ = fsutil.RemoveAllWithRetry(snap.backupDir)
				if s := loadSt(); s != nil {
					if clearScopeBackupDirs(s, snap.scope, snap.backupDir) {
						stateDirty = true
					}
				}
			} else {
				if snap.manifestExisted {
					_ = fsutil.AtomicWriteFile(snap.manifestPath, snap.manifestData, 0o600)
				} else if snap.manifestPath != "" {
					_ = fsutil.RemoveAllWithRetry(snap.manifestPath)
				}
				if entries, dErr := os.ReadDir(snap.backupDir); dErr == nil {
					for _, entry := range entries {
						if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".bak") {
							if _, existed := snap.existingBaks[entry.Name()]; !existed {
								_ = fsutil.RemoveAllWithRetry(filepath.Join(snap.backupDir, entry.Name()))
							}
						}
					}
				}
			}
		}
		if snap.hadPrevState && strings.TrimSpace(snap.scope) != "" {
			if s := loadSt(); s != nil {
				if !slices.Equal(s.ScopeManagedPresets(snap.scope), snap.prevManaged) {
					s.SetScopeManagedPresets(snap.scope, snap.prevManaged)
					stateDirty = true
				}
			}
		}
		if stateDirty && st != nil {
			_ = state.Save(r.AppHome, st)
		}
		return nil
	})
}
