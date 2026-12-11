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
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const officialLoginProbeTimeout = 2500 * time.Millisecond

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
	SpawnWindow      bool
	SkipNetworkProbe bool
}

type OfficialLoginResult struct {
	AgentID            string            `json:"agent_id"`
	Command            []string          `json:"command,omitempty"`
	SpawnedWindow      bool              `json:"spawned_window,omitempty"`
	LaunchedDesktopApp bool              `json:"launched_desktop_app,omitempty"`
	CleanedConflict    bool              `json:"cleaned_conflict,omitempty"`
	BackupDir          string            `json:"backup_dir,omitempty"`
	AuthStatus         config.AuthStatus `json:"auth_status"`
	Warnings           []string          `json:"warnings,omitempty"`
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
	e.appendOfficialLoginWarnings(ctx, adapter, targetOS, opts.SkipNetworkProbe || opts.PrepareOnly, res)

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

func (e *Engine) appendOfficialLoginWarnings(ctx context.Context, adapter agent.Adapter, targetOS string, skipProbe bool, res *OfficialLoginResult) {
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
	if skipProbe {
		return
	}
	probeCtx, cancel := context.WithTimeout(ctx, officialLoginProbeTimeout)
	defer cancel()
	traceURL := defaultProbeURLs[adapter.Meta().ID][0]
	if traceURL == "" {
		traceURL = defaultProbeURLs["codex"][0]
	}
	if pr := networkProbeFn(probeCtx, traceURL, e.resolveProxy(probeCtx), true); !pr.Reachable {
		warn(i18n.T("当前网络暂时无法直达官方登录域名，如登录失败请先开启 VPN 或系统代理（仍将尝试继续登录）。", "Cannot reach the official login domain directly; enable your VPN or system proxy if login fails (continuing anyway)."))
	} else if pr.GeoBlocked {
		warn(i18n.Tf("当前出口地区为 %s，官方账号可能触发 403 unsupported_country_region_territory，建议将代理节点切换至 US/JP/SG（仍将尝试继续登录）。", "Current exit region is %s, which may trigger 403 unsupported_country_region_territory; switch your proxy to US/JP/SG (continuing anyway).", pr.ExitLoc))
	}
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
	if !e.UI.IsTTY() && !opts.PrepareOnly && e.LoginExecFn == nil {
		return &ui.UserError{
			Title: i18n.T("非交互终端无法直接执行官方 OAuth 登录", "Cannot run interactive official OAuth login in a non-interactive terminal"),
			Cause: i18n.T("官方账号登录需要交互式终端或浏览器回调，当前标准输入并非交互式终端（TTY）。", "Official login requires an interactive terminal or browser callback, but stdin is not a TTY."),
			Fix: []string{
				i18n.T("请在交互式终端中运行 `agent-onboard login`，或在自动化脚本中使用 `--prepare-only` 仅清理冲突配置。", "Run `agent-onboard login` in an interactive terminal, or pass `--prepare-only` in automation to only clear conflicting configs."),
			},
		}
	}
	targetID, ok, err := e.resolveCLIAgentOrPrompt(opts.AgentID, false)
	if err != nil || !ok {
		return err
	}
	opts.AgentID, opts.SpawnWindow = targetID, false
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
