package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/profile"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const officialLoginProbeTimeout = 1500 * time.Millisecond

var (
	networkProbeFn   = netutil.ProbeEndpoint
	defaultProbeURLs = map[string][2]string{
		"codex":  {"https://chatgpt.com/cdn-cgi/trace", "https://api.openai.com/cdn-cgi/trace"},
		"claude": {"https://claude.ai/cdn-cgi/trace", "https://api.anthropic.com/cdn-cgi/trace"},
	}
)

func (e *Engine) resolveLoginAdapter(agentID string) (agent.Adapter, error) {
	if a, _, ok := e.lookupCompanion(strings.ToLower(strings.TrimSpace(agentID))); ok && a != nil {
		return a, nil
	}
	return e.lookupAgent(agentID)
}

func (e *Engine) resolveCLIAgentOrPrompt(flagVal string, silentJSON bool) (string, bool, error) {
	if explicit := resolveExplicitAgent(flagVal); explicit != "" {
		if _, _, ok := e.lookupCompanion(explicit); ok {
			return explicit, true, nil
		}
		a, err := e.lookupAgent(explicit)
		if err != nil {
			return "", false, err
		}
		return a.Meta().ID, true, nil
	}
	if all := e.registry().List(); !silentJSON && e.UI.IsTTY() && len(all) >= 2 {
		parts := make([]string, len(all)+1)
		for i, a := range all {
			parts[i] = fmt.Sprintf("[%d] %s", i+1, a.Meta().DisplayName)
		}
		parts[len(all)] = i18n.T("[0] 返回", "[0] Back")
		e.UI.Println(i18n.T("\n请选择目标助手：", "\nSelect target assistant: ") + strings.Join(parts, "   "))
		if idx, _, eof := e.promptNumberChoice(i18n.Tf("请输入数字编号（0-%d）：", "Enter option number (0-%d): ", len(all)), len(all)); !eof && idx > 0 {
			return all[idx-1].Meta().ID, true, nil
		}
		return "", false, nil
	}
	a, err := e.resolveTargetAgent("", !silentJSON)
	if err != nil {
		return "", false, err
	}
	return a.Meta().ID, true, nil
}

type OfficialLoginOptions struct {
	AgentID          string
	DeviceAuth       bool
	PrepareOnly      bool
	Relogin          bool
	SpawnWindow      bool
	SkipNetworkProbe bool
}

type OfficialLoginResult struct {
	AgentID            string            `json:"agent_id"`
	Command            []string          `json:"command,omitempty"`
	SpawnedWindow      bool              `json:"spawned_window,omitempty"`
	LaunchedDesktopApp bool              `json:"launched_desktop_app,omitempty"`
	CleanedConflict    bool              `json:"cleaned_conflict,omitempty"`
	SavedToVault       bool              `json:"saved_to_vault,omitempty"`
	BackupDir          string            `json:"backup_dir,omitempty"`
	AuthStatus         config.AuthStatus `json:"auth_status"`
	Warnings           []string          `json:"warnings,omitempty"`
}

// AuthSwitchResult reports the outcome of a <10ms local credential projection
// (ActivateOfficialAuth or ActivateSavedAPIKey) with zero network requests.
type AuthSwitchResult struct {
	AgentID         string            `json:"agent_id"`
	AuthStatus      config.AuthStatus `json:"auth_status"`
	SavedToVault    bool              `json:"saved_to_vault,omitempty"`
	CleanedConflict bool              `json:"cleaned_conflict,omitempty"`
	BackupDir       string            `json:"backup_dir,omitempty"`
	Warnings        []string          `json:"warnings,omitempty"`
}

func (e *Engine) readLiveProfileFromWriter(w config.Writer) *config.CurrentConfig {
	if w == nil {
		return nil
	}
	if lr, ok := w.(config.LiveProfileReader); ok {
		if cfg, err := lr.ReadLiveProfile(); err == nil && cfg != nil &&
			strings.TrimSpace(cfg.BaseURL) != "" && strings.TrimSpace(cfg.APIKey) != "" {
			return cfg
		}
		return nil
	}
	if cfg, err := w.ReadCurrent(); err == nil && cfg != nil &&
		strings.TrimSpace(cfg.BaseURL) != "" && strings.TrimSpace(cfg.APIKey) != "" {
		return cfg
	}
	return nil
}

func (e *Engine) snapshotLiveProfileToVault(w config.Writer, agentID string) (bool, error) {
	cfg := e.readLiveProfileFromWriter(w)
	if cfg == nil {
		return false, nil
	}
	if e.UI != nil {
		e.UI.RegisterSecret(cfg.APIKey)
	}
	if err := profile.Save(e.AppHome, profile.SavedProfile{
		AgentID:           agentID,
		BaseURL:           cfg.BaseURL,
		APIKey:            cfg.APIKey,
		Model:             cfg.Model,
		AuthMode:          cfg.AuthMode,
		AllowInsecureHTTP: strings.HasPrefix(strings.ToLower(strings.TrimSpace(cfg.BaseURL)), "http://"),
	}); err != nil {
		return false, err
	}
	return true, nil
}

// ActivateOfficialAuth performs a pure-local (<10ms, zero network) switch to an
// already-present official OAuth session: snapshots any live third-party API key into
// the private vault, then strips third-party routing fields from the live config.
func (e *Engine) ActivateOfficialAuth(ctx context.Context, agentID string) (*AuthSwitchResult, error) {
	if err := e.ensureDefaults(); err != nil {
		return nil, err
	}
	adapter, err := e.resolveLoginAdapter(agentID)
	if err != nil {
		return nil, err
	}
	meta, targetOS := adapter.Meta(), e.resolvedTargetOS(nil)
	deps := e.agentRuntimeDeps(adapter, nil, nil, targetOS, nil)
	res := &AuthSwitchResult{AgentID: meta.ID}

	if err := e.withInstanceLock(func() error {
		writer, wErr := adapter.Config(deps)
		if wErr != nil {
			return wErr
		}
		insp, ok := writer.(config.AuthInspector)
		if !ok {
			return &ui.UserError{
				Title: i18n.Tf("%s 暂不支持官方账号切换", "%s does not support official account switching", meta.DisplayName),
				Cause: i18n.T("当前适配器未实现凭证状态检查接口。", "The adapter does not implement AuthInspector."),
			}
		}
		st, aErr := insp.InspectAuth()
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
		saved, sErr := e.snapshotLiveProfileToVault(writer, meta.ID)
		if sErr != nil {
			return sErr
		}
		res.SavedToVault = saved
		if prep, ok := writer.(config.OfficialLoginPreparer); ok {
			prepRes, pErr := prep.PrepareOfficialLogin()
			if pErr != nil {
				return pErr
			}
			if prepRes != nil && len(prepRes.WrittenPaths) > 0 {
				res.CleanedConflict = true
				res.BackupDir = prepRes.BackupDir
				res.Warnings = append(res.Warnings, prepRes.Warnings...)
				e.recordAgentBackupDir(adapter, deps, prepRes.BackupDir)
			}
		}
		if updated, uErr := insp.InspectAuth(); uErr == nil {
			res.AuthStatus = updated
		} else {
			res.AuthStatus = st
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return res, nil
}

// ActivateSavedAPIKey performs a pure-local (<10ms, zero network) switch back to the
// API key profile stored in <AppHome>/profiles/<id>.json, preserving empty models cleanly.
func (e *Engine) ActivateSavedAPIKey(ctx context.Context, agentID string) (*AuthSwitchResult, error) {
	if err := e.ensureDefaults(); err != nil {
		return nil, err
	}
	adapter, err := e.resolveLoginAdapter(agentID)
	if err != nil {
		return nil, err
	}
	meta, targetOS := adapter.Meta(), e.resolvedTargetOS(nil)
	prof, err := profile.Load(e.AppHome, meta.ID)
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
	if e.UI != nil {
		e.UI.RegisterSecret(prof.APIKey)
	}
	deps := e.agentRuntimeDeps(adapter, nil, nil, targetOS, nil)
	res := &AuthSwitchResult{AgentID: meta.ID}

	if err := e.withInstanceLock(func() error {
		writer, wErr := adapter.Config(deps)
		if wErr != nil {
			return wErr
		}
		writeRes, wrErr := writer.Write(config.WriteOptions{
			BaseURL:         prof.BaseURL,
			APIKey:          prof.APIKey,
			Model:           prof.Model,
			TargetOS:        targetOS,
			AuthMode:        prof.AuthMode,
			GitBashPath:     e.managedGitBashForWrite(targetOS, meta.NeedsGitBash),
			AllowEmptyModel: true,
		})
		if wrErr != nil {
			return wrErr
		}
		if writeRes != nil {
			res.BackupDir = writeRes.BackupDir
			res.Warnings = append(res.Warnings, writeRes.Warnings...)
			if writeRes.BackupDir != "" {
				e.recordAgentBackupDir(adapter, deps, writeRes.BackupDir)
			}
		}
		if insp, ok := writer.(config.AuthInspector); ok {
			if st, aErr := insp.InspectAuth(); aErr == nil {
				res.AuthStatus = st
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return res, nil
}

func (e *Engine) RunOfficialLogin(ctx context.Context, opts OfficialLoginOptions) (*OfficialLoginResult, error) {
	if err := e.ensureDefaults(); err != nil {
		return nil, err
	}
	adapter, err := e.resolveLoginAdapter(opts.AgentID)
	if err != nil {
		return nil, err
	}
	meta, targetOS := adapter.Meta(), e.resolvedTargetOS(nil)
	det := e.detectAgentForWorkspace(ctx, adapter)
	wantDesktop := strings.EqualFold(strings.TrimSpace(opts.AgentID), ComponentIDCodexApp)
	useDesktop := meta.ID == "codex" && strings.EqualFold(targetOS, "windows") && !opts.DeviceAuth && det != nil && det.CompanionFound && (wantDesktop || !det.Installed)

	args := []string{"login"}
	if meta.ID == "claude" {
		args = []string{"auth", "login"}
	} else if useDesktop {
		args = nil
	} else if opts.DeviceAuth {
		args = append(args, "--device-auth")
	}
	if !opts.PrepareOnly && !useDesktop && (det == nil || !det.Installed) {
		return nil, &ui.UserError{
			Title: i18n.Tf("尚未安装 %s", "%s is not installed", meta.DisplayName),
			Cause: i18n.Tf("未在本机检测到可用的 %s 命令，无法执行官方账号登录。", "Could not find `%s` on this machine to run official login.", meta.BinaryName),
			Fix:   []string{i18n.Tf("请先运行 agent-onboard install --agent %s 完成安装。", "Run `agent-onboard install --agent %s` first.", meta.ID)},
		}
	}

	res := &OfficialLoginResult{AgentID: meta.ID}
	e.appendOfficialLoginRegistryWarnings(adapter, res)
	if !opts.PrepareOnly && !opts.SkipNetworkProbe {
		if gateErr := e.checkOfficialLoginNetworkGate(ctx, adapter); gateErr != nil {
			return nil, gateErr
		}
	}

	type fileSnap struct {
		path    string
		data    []byte
		existed bool
	}
	type preLoginSnapshot struct {
		targets         []fileSnap
		backupDir       string
		hadBackupDir    bool
		manifestPath    string
		manifestData    []byte
		manifestExisted bool
		existingBaks    map[string]struct{}
	}

	deps := e.agentRuntimeDeps(adapter, nil, nil, targetOS, nil)
	var (
		writer config.Writer
		snap   *preLoginSnapshot
	)
	if err := e.withInstanceLock(func() error {
		e.ensureAgentBaselineAfterInstall(adapter, nil, det)
		var wErr error
		if writer, wErr = adapter.Config(deps); wErr != nil {
			return wErr
		}
		if saved, sErr := e.snapshotLiveProfileToVault(writer, meta.ID); sErr != nil {
			return sErr
		} else {
			res.SavedToVault = saved
		}
		if prep, ok := writer.(config.OfficialLoginPreparer); ok {
			bDir := strings.TrimSpace(writer.BackupDir())
			curSnap := &preLoginSnapshot{
				backupDir:    bDir,
				existingBaks: map[string]struct{}{},
			}
			for _, tp := range writer.TargetPaths() {
				if strings.TrimSpace(tp) == "" {
					continue
				}
				if raw, existed, rErr := config.ReadOptional(tp); rErr == nil {
					curSnap.targets = append(curSnap.targets, fileSnap{path: tp, data: raw, existed: existed})
				}
			}
			if bDir != "" {
				if info, sErr := os.Stat(bDir); sErr == nil && info.IsDir() {
					curSnap.hadBackupDir = true
					curSnap.manifestPath = filepath.Join(bDir, config.ManifestFile)
					if raw, existed, rErr := config.ReadOptional(curSnap.manifestPath); rErr == nil {
						curSnap.manifestData = raw
						curSnap.manifestExisted = existed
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
			prepRes, pErr := prep.PrepareOfficialLogin()
			if pErr != nil {
				return pErr
			}
			if prepRes != nil && len(prepRes.WrittenPaths) > 0 {
				snap = curSnap
				res.CleanedConflict, res.BackupDir = true, prepRes.BackupDir
				res.Warnings = append(res.Warnings, prepRes.Warnings...)
				e.recordAgentBackupDir(adapter, deps, prepRes.BackupDir)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	var runErr error
	if !opts.PrepareOnly && useDesktop {
		if _, runErr = e.launchClientInternal(ctx, meta.ID, ComponentIDCodexApp, true); runErr == nil {
			res.LaunchedDesktopApp = true
			e.UI.Info(i18n.T("已打开 Codex App 桌面端，请在窗口中点击「Sign in with ChatGPT」完成官方账号登录。", "Opened Codex App desktop; click 'Sign in with ChatGPT' in the window to complete official login."))
		}
	} else if !opts.PrepareOnly {
		wsDir := ""
		if opts.SpawnWindow {
			if dir, dErr := e.resolveDefaultWorkspaceDir(); dErr == nil && strings.TrimSpace(dir) != "" && os.MkdirAll(dir, 0o755) == nil {
				wsDir = dir
			}
		}
		req := e.buildWorkspaceLaunchRequest(adapter, nil, det, wsDir)
		req.Args = args
		for _, v := range meta.ConflictEnvVars {
			req.UnsetEnv = append(req.UnsetEnv, v, strings.ToLower(v))
		}
		req.MergedEnv = e.BuildWorkspaceEnv(req)
		bin := strings.TrimSpace(req.BinaryPath)
		if bin == "" {
			bin = strings.TrimSpace(req.BinaryName)
		}
		res.Command = append([]string{bin}, args...)
		if opts.SpawnWindow {
			launchFn := defaultLaunchWorkspace
			if e.LaunchWorkspaceFn != nil {
				launchFn = e.LaunchWorkspaceFn
			}
			if runErr = launchFn(req); runErr == nil {
				res.SpawnedWindow = true
			}
		} else {
			e.UI.Info(i18n.T("正在启动官方账号登录（若浏览器未自动打开，可复制终端中的链接完成授权，或按提示粘贴授权码）。", "Starting official login (if your browser does not open automatically, copy the URL from the terminal and complete authorization)."))
			execFn := e.defaultLoginExec
			if e.LoginExecFn != nil {
				execFn = e.LoginExecFn
			}
			runErr = execFn(ctx, bin, args, req.MergedEnv)
		}
	}
	if insp, ok := writer.(config.AuthInspector); ok {
		if st, aErr := insp.InspectAuth(); aErr == nil {
			res.AuthStatus = st
		}
	}
	if runErr != nil {
		if !opts.PrepareOnly && !opts.SpawnWindow && !useDesktop && res.CleanedConflict && res.AuthStatus.State != config.CredOfficialOAuth && snap != nil {
			_ = e.withInstanceLock(func() error {
				for _, t := range snap.targets {
					if t.existed {
						_ = fsutil.AtomicWriteFile(t.path, t.data, 0o600)
					} else {
						_ = fsutil.RemoveAllWithRetry(t.path)
					}
				}
				if snap.backupDir != "" {
					if !snap.hadBackupDir {
						_ = fsutil.RemoveAllWithRetry(snap.backupDir)
						if st, stErr := e.loadOrRecoverState(); stErr == nil && st != nil {
							if ag := st.Agents[meta.ID]; ag != nil && ag.BackupDir == snap.backupDir {
								ag.BackupDir = ""
								if !ag.ManagedInstall && strings.TrimSpace(ag.InstallDir) == "" && len(ag.PathEntries) == 0 {
									delete(st.Agents, meta.ID)
								}
								_ = state.Save(e.AppHome, st)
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
				return nil
			})
			if insp, ok := writer.(config.AuthInspector); ok {
				if st, aErr := insp.InspectAuth(); aErr == nil {
					res.AuthStatus = st
				}
			}
			return res, &ui.UserError{
				Title: i18n.Tf("%s 官方账号登录未完成", "%s official login did not complete", meta.DisplayName),
				Cause: i18n.T("官方登录进程已中断或失败，已自动恢复登录前的 API Key / Base URL 配置。", "The official login process was interrupted or failed; your previous API Key / Base URL configuration has been restored automatically."),
				Fix: []string{
					i18n.T("请检查网络与代理出口（建议使用 US/JP/SG 节点）后重试。", "Check your network or proxy exit region (US/JP/SG recommended) and try again."),
				},
				Err: runErr,
			}
		}
		return res, runErr
	}
	if !opts.PrepareOnly && !opts.SpawnWindow && !useDesktop && res.AuthStatus.State == config.CredOfficialOAuth {
		e.UI.OK(i18n.Tf("%s 官方账号 OAuth 登录已就绪。", "%s official OAuth login is ready.", meta.DisplayName))
	}
	return res, nil
}

func (e *Engine) appendOfficialLoginRegistryWarnings(adapter agent.Adapter, res *OfficialLoginResult) {
	warn := func(msg string) { res.Warnings = append(res.Warnings, msg); e.UI.Warn(msg) }
	auditFn := detect.RunEnvAudit
	if e.EnvAuditFn != nil {
		auditFn = e.EnvAuditFn
	} else if e.DetectOpts != nil && e.DetectOpts.EnvAuditFn != nil {
		auditFn = e.DetectOpts.EnvAuditFn
	}
	if names, cmds, adminHint := formatRegistryConflicts(filterRegistryConflicts(auditFn(e.AppHome, "").RegistryEnvConflicts, adapter.Meta().ConflictEnvVars)); names != "" {
		warn(i18n.Tf("检测到注册表残留冲突环境变量（%s），本次登录已临时屏蔽；建议手动清理%s：%s", "Persistent registry env vars detected (%s); temporarily masked for this login. To remove%s: %s", names, adminHint, cmds))
	}
}

func (e *Engine) checkOfficialLoginNetworkGate(ctx context.Context, adapter agent.Adapter) error {
	probeCtx, cancel := context.WithTimeout(ctx, officialLoginProbeTimeout)
	defer cancel()
	traceURL := defaultProbeURLs[adapter.Meta().ID][0]
	if traceURL == "" {
		traceURL = defaultProbeURLs["codex"][0]
	}
	probeFn := networkProbeFn
	if e.NetworkProbeFn != nil {
		probeFn = e.NetworkProbeFn
	}
	pr := probeFn(probeCtx, traceURL, e.resolveProxy(probeCtx), true)
	if !pr.Reachable {
		cause := i18n.T("1.5 秒内无法连通官方登录端点，当前网络可能未开启 VPN / 系统代理或节点不可用。", "Could not reach the official login endpoint within 1.5s; your VPN or system proxy may be off or unreachable.")
		if detail := strings.TrimSpace(pr.ErrorDetail); detail != "" {
			cause += " (" + detail + ")"
		}
		return &ui.UserError{
			Code:  "official_login_network_blocked",
			Title: i18n.T("未连通官方登录网络，已中止登录（本地配置未做任何修改）", "Official login endpoint unreachable; login aborted (local config untouched)"),
			Cause: cause,
			Fix: []string{
				i18n.T("请先开启 VPN 或系统代理（推荐 US / JP / SG 节点）后重试。", "Enable your VPN or system proxy (US / JP / SG exit recommended) and try again."),
				i18n.T("如改用第三方中转 API Key，可直接切换到「API Key 接入」配置。", "If you use a third-party API Key relay instead, switch to the API Key tab."),
			},
		}
	}
	if pr.GeoBlocked {
		return &ui.UserError{
			Code:  "official_login_geo_blocked",
			Title: i18n.Tf("当前代理出口地区（%s）不支持官方登录，已中止（本地配置未改动）", "Current exit region (%s) is geo-blocked for official login; aborted (local config untouched)", pr.ExitLoc),
			Cause: i18n.Tf("检测到当前出口地区为 %s，继续登录将触发 403 unsupported_country_region_territory。", "Detected exit region %s, which triggers 403 unsupported_country_region_territory on official login.", pr.ExitLoc),
			Fix: []string{
				i18n.T("请将 VPN / 代理节点切换至 US / JP / SG 等支持地区后重试。", "Switch your VPN/proxy node to a supported region such as US, JP, or SG and try again."),
			},
		}
	}
	return nil
}

func (e *Engine) defaultLoginExec(ctx context.Context, bin string, args, env []string) error {
	cmd, err := cmdutil.PrepareCommandWithBaseEnv(ctx, bin, args, env, nil)
	if err != nil {
		return err
	}
	tty := func(v any, def *os.File) *os.File {
		if f, ok := v.(*os.File); ok {
			return f
		}
		return def
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if e.UI != nil {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = tty(e.UI.In, os.Stdin), tty(e.UI.Out, os.Stdout), tty(e.UI.Err, os.Stderr)
	}
	return cmd.Run()
}

func (e *Engine) RunLoginCLI(ctx context.Context, opts OfficialLoginOptions) error {
	if err := e.ensureDefaults(); err != nil {
		return err
	}
	targetID, ok, err := e.resolveCLIAgentOrPrompt(opts.AgentID, false)
	if err != nil || !ok {
		return err
	}
	opts.AgentID, opts.SpawnWindow = targetID, false

	// Fast path (<10ms, zero network, works even without TTY): when local OAuth already
	// exists and user did not request --relogin / --device-auth / --prepare-only.
	if !opts.PrepareOnly && !opts.Relogin && !opts.DeviceAuth {
		if adapter, aErr := e.resolveLoginAdapter(targetID); aErr == nil && adapter != nil {
			deps := e.agentRuntimeDeps(adapter, nil, nil, e.resolvedTargetOS(nil), nil)
			if w, wErr := adapter.Config(deps); wErr == nil && w != nil {
				if insp, ok := w.(config.AuthInspector); ok {
					if st, iErr := insp.InspectAuth(); iErr == nil && st.OAuthPresent {
						if st.State == config.CredOfficialOAuth {
							e.UI.OK(i18n.Tf("%s 当前已处于官方账号登录状态（如需重新登录或切换账号，请附加 --relogin）。", "%s is already signed in with an official account (pass --relogin to sign in again).", adapter.Meta().DisplayName))
							return nil
						}
						if _, swErr := e.ActivateOfficialAuth(ctx, targetID); swErr != nil {
							return swErr
						}
						e.UI.OK(i18n.Tf("已自动保存原 API Key 并秒切至本地 %s 官方账号（如需重新登录，请运行 agent-onboard login --agent %s --relogin）。", "Saved your API Key and switched to the local %s official account (run `agent-onboard login --agent %s --relogin` to sign in again).", adapter.Meta().DisplayName, adapter.Meta().ID))
						return nil
					}
				}
			}
		}
	}

	if !e.UI.IsTTY() && !opts.PrepareOnly && e.LoginExecFn == nil {
		return &ui.UserError{
			Title: i18n.T("非交互终端无法直接执行官方 OAuth 登录", "Cannot run interactive official OAuth login in a non-interactive terminal"),
			Cause: i18n.T("官方账号登录需要交互式终端或浏览器回调，当前标准输入并非交互式终端（TTY）。", "Official login requires an interactive terminal or browser callback, but stdin is not a TTY."),
			Fix: []string{
				i18n.T("请在交互式终端中运行 `agent-onboard login`，或在自动化脚本中使用 `--prepare-only` 仅清理冲突配置。", "Run `agent-onboard login` in an interactive terminal, or pass `--prepare-only` in automation to only clear conflicting configs."),
			},
		}
	}
	if e.UI.IsTTY() && !opts.DeviceAuth && !opts.PrepareOnly && strings.EqualFold(targetID, "codex") {
		e.UI.Println(i18n.T("\n请选择 Codex 登录方式：[1] 浏览器授权（默认）   [2] 设备码 (--device-auth)   [0] 取消", "\nSelect Codex login mode: [1] Browser OAuth (default)   [2] Device Auth (--device-auth)   [0] Cancel"))
		raw, pErr := e.UI.PromptLine(i18n.T("请输入选项（回车默认 1）：", "Enter choice (Enter for 1): "))
		if pErr != nil || strings.TrimSpace(raw) == "0" {
			return nil
		}
		opts.DeviceAuth = strings.TrimSpace(raw) == "2"
	}
	res, err := e.RunOfficialLogin(ctx, opts)
	if err == nil && opts.PrepareOnly && res != nil {
		if res.CleanedConflict {
			e.UI.OK(i18n.T("已备份并清理冲突的第三方 API Key/BaseURL 配置。", "Backed up and cleared conflicting third-party API Key/BaseURL settings."))
		} else {
			e.UI.OK(i18n.T("未检测到冲突的第三方密钥配置，已就绪。", "No conflicting third-party key settings detected; ready."))
		}
	}
	return err
}
