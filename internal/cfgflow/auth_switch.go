package cfgflow

import (
	"bytes"
	"context"
	"fmt"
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
	Warnings        []string          `json:"warnings,omitempty"`
}

type fileSnap struct {
	path     string
	data     []byte
	existed  bool
	prepared []byte
}

// PreLoginSnapshot captures pre-login target files and managed presets for atomic rollback.
type PreLoginSnapshot struct {
	targets     []fileSnap
	scope       string
	prevManaged []string
}

// PrepareLoginResult summarizes the offline preparation step before launching an official login process.
type PrepareLoginResult struct {
	SavedToVault    bool
	CleanedConflict bool
	PresetsApplied  bool
	Warnings        []string
	Snapshot        *PreLoginSnapshot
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
			res.CleanedConflict = true
			res.Warnings = append(res.Warnings, prepRes.Warnings...)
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
				res.Warnings = append(res.Warnings, pRes.Warnings...)
				prevManaged := stCfg.ScopeManagedPresets(scope)
				stCfg.SetScopeManagedPresets(scope, pRes.ManagedPresets)
				if !slices.Equal(prevManaged, stCfg.ScopeManagedPresets(scope)) {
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
			res.Warnings = append(res.Warnings, writeRes.Warnings...)
			prevManaged := st.ScopeManagedPresets(scope)
			st.SetScopeManagedPresets(scope, writeRes.ManagedPresets)
			if !slices.Equal(prevManaged, st.ScopeManagedPresets(scope)) {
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
		stSnap, err := r.loadOrRecoverState()
		if err != nil {
			return err
		}
		curSnap := &PreLoginSnapshot{scope: scope, prevManaged: stSnap.ScopeManagedPresets(scope)}
		for _, tp := range config.OfficialLoginSnapshotPaths(writer) {
			raw, existed, err := config.ReadOptional(tp)
			if err != nil {
				return err
			}
			curSnap.targets = append(curSnap.targets, fileSnap{path: tp, data: raw, existed: existed})
		}
		out.SavedToVault, err = r.snapshotLiveProfileToVault(writer, scope)
		if err != nil {
			return err
		}
		prepRes, pErr := writer.PrepareOfficialLogin()
		if pErr != nil {
			return pErr
		}
		if prepRes != nil && len(prepRes.WrittenPaths) > 0 {
			out.Snapshot, out.CleanedConflict = curSnap, true
			out.Warnings = append(out.Warnings, prepRes.Warnings...)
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
				} else if sErr != nil {
					return sErr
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
							prepared, err := os.ReadFile(wp)
							if err != nil {
								return err
							}
							curSnap.targets = append(curSnap.targets, fileSnap{path: wp, prepared: prepared})
							break
						}
					}
				}
				out.PresetsApplied = true
				out.Warnings = append(out.Warnings, pRes.Warnings...)
				if out.Snapshot == nil {
					out.Snapshot = curSnap
				}
				st.SetScopeManagedPresets(scope, pRes.ManagedPresets)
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

func (r *Runner) RollbackOfficialLogin(adapter agent.Adapter, snap *PreLoginSnapshot) error {
	if snap == nil || adapter == nil {
		return nil
	}
	return r.withLock(func() error {
		for _, target := range snap.targets {
			if target.existed {
				if err := fsutil.AtomicWriteFile(target.path, target.data, 0o600); err != nil {
					return fmt.Errorf(i18n.T("写回 %s 失败：%w", "failed to restore %s: %w"), target.path, err)
				}
				continue
			}
			if target.prepared != nil {
				current, exists, err := config.ReadOptional(target.path)
				if err != nil {
					return err
				}
				if exists && !bytes.Equal(current, target.prepared) {
					return fmt.Errorf(i18n.T("登录期间 %s 已更改，已保留该文件", "%s changed during login; the file was retained"), target.path)
				}
			}
			if err := fsutil.RemoveFilePreservingSymlink(target.path); err != nil {
				return err
			}
			if strings.EqualFold(filepath.Base(filepath.Dir(target.path)), "cache") {
				_ = os.Remove(filepath.Dir(target.path))
			}
		}
		st, err := state.LoadReadOnly(r.AppHome, r.Version)
		if err != nil {
			return err
		}
		if !slices.Equal(st.ScopeManagedPresets(snap.scope), snap.prevManaged) {
			st.SetScopeManagedPresets(snap.scope, snap.prevManaged)
			if err := state.Save(r.AppHome, st); err != nil {
				return err
			}
		}
		return nil
	})
}
