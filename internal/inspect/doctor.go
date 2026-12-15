package inspect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/diagbundle"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

type doctorJSONEnvelope struct {
	SchemaVersion  int            `json:"schema_version"`
	Version        string         `json:"version"`
	Report         *detect.Report `json:"report"`
	BundlePath     string         `json:"bundle_path,omitempty"`
	BundleWarnings []string       `json:"bundle_warnings,omitempty"`
}

// RunDoctorWithOptions executes strictly read-only environment diagnostics in human-readable
// or pure JSON mode (`schema_version: 3`), optionally exporting a redacted diagnostic ZIP bundle.
func (r *Runner) RunDoctorWithOptions(ctx context.Context, opts DoctorOptions) (*detect.Report, error) {
	rep, _, _, err := r.RunDoctorInternal(ctx, opts)
	return rep, err
}

// ExportDiagnosticBundle runs read-only diagnostics with bundle export enabled and returns the ZIP path.
func (r *Runner) ExportDiagnosticBundle(ctx context.Context, opts DoctorOptions) (string, error) {
	opts.Bundle = true
	_, _, bundlePath, err := r.RunDoctorInternal(ctx, opts)
	return bundlePath, err
}

func (r *Runner) resolvePrimaryDoctorTargetHome(targetAdapter agent.Adapter) string {
	primary := targetAdapter
	if primary == nil {
		if codexAdapter, ok := r.registry().Get("codex"); ok && codexAdapter != nil {
			primary = codexAdapter
		} else {
			primary = r.registry().Default()
		}
	}
	if primary == nil {
		return agent.ResolveConfigHomeOverride(r.AgentHomes, r.AgentHomeRoot, "codex")
	}
	if override := agent.ResolveConfigHomeOverride(r.AgentHomes, r.AgentHomeRoot, primary.Meta().ID); override != "" {
		return override
	}
	deps := r.agentRuntimeDeps(primary, nil, nil, r.resolvedTargetOS(nil), nil, false)
	if home, err := primary.ConfigHome(deps); err == nil {
		return home
	}
	return ""
}

// CollectInstallPreflight runs scoped, read-only host + single-target preflight for installation.
func (r *Runner) CollectInstallPreflight(ctx context.Context, agentID string) (*detect.Report, map[string]*agent.DetectResult, error) {
	trimmed := strings.TrimSpace(agentID)
	if trimmed == "" {
		return nil, nil, &ui.UserError{
			Title: i18n.T("缺少安装预检目标", "Missing install preflight target"),
			Cause: i18n.T("安装预检必须指定明确的目标程序。", "Install preflight requires an explicit target component."),
		}
	}
	rep, dets, _, _, err := r.collectDoctor(ctx, DoctorOptions{Agent: trimmed}, true)
	return rep, dets, err
}

// RunInstallPreflight executes scoped install preflight, renders human-readable items, and enforces blocking checks.
func (r *Runner) RunInstallPreflight(ctx context.Context, agentID string) (*detect.Report, map[string]*agent.DetectResult, error) {
	trimmed := strings.TrimSpace(agentID)
	if trimmed == "" {
		return nil, nil, &ui.UserError{
			Title: i18n.T("缺少安装预检目标", "Missing install preflight target"),
			Cause: i18n.T("安装预检必须指定明确的目标程序。", "Install preflight requires an explicit target component."),
		}
	}
	rep, dets, _, err := r.runDoctorInternal(ctx, DoctorOptions{Agent: trimmed}, true)
	return rep, dets, err
}

// CollectDoctor runs read-only host + per-agent detection and returns the report and target results.
func (r *Runner) CollectDoctor(ctx context.Context, opts DoctorOptions) (*detect.Report, map[string]*agent.DetectResult, agent.Adapter, error) {
	rep, dets, _, targetAdapter, err := r.collectDoctor(ctx, opts, false)
	return rep, dets, targetAdapter, err
}

// CollectDoctorWithProbes performs a single-pass read-only host, component, and adapter detection.
func (r *Runner) CollectDoctorWithProbes(ctx context.Context, opts DoctorOptions) (*detect.Report, map[string]*agent.DetectResult, map[string]ComponentProbeResult, agent.Adapter, error) {
	return r.collectDoctor(ctx, opts, false)
}

func (r *Runner) collectDoctor(ctx context.Context, opts DoctorOptions, preflight bool) (*detect.Report, map[string]*agent.DetectResult, map[string]ComponentProbeResult, agent.Adapter, error) {
	var targetAdapter agent.Adapter
	if trimmedAgent := strings.TrimSpace(opts.Agent); trimmedAgent != "" {
		a, err := r.registry().LookupOrUserError(trimmedAgent)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		targetAdapter = a
	}

	mirrorCheckURL := strings.TrimSpace(r.NpmRegistry)
	var dOpts detect.Options
	if r.DetectOpts != nil {
		dOpts = *r.DetectOpts
	}
	setIfEmpty := func(dst *string, val string) {
		if *dst == "" && val != "" {
			*dst = val
		}
	}
	setIfEmpty(&dOpts.AppHome, r.AppHome)
	if preflight {
		dOpts.TargetHome = ""
	} else {
		setIfEmpty(&dOpts.TargetHome, r.resolvePrimaryDoctorTargetHome(targetAdapter))
	}
	setIfEmpty(&dOpts.MirrorCheckURL, mirrorCheckURL)
	if dOpts.HTTPClient == nil {
		dOpts.HTTPClient = r.HTTPClient
	}
	if dOpts.ProxyOverride == nil {
		dOpts.ProxyOverride = r.ProxyOverride
	}
	if dOpts.EnvAuditFn == nil {
		dOpts.EnvAuditFn = r.EnvAuditFn
	}
	if dOpts.NowFn == nil {
		dOpts.NowFn = r.NowFn
	}
	if dOpts.ExePathFn == nil {
		dOpts.ExePathFn = r.ExePathFn
	}

	rep := detect.RunHost(ctx, dOpts)
	rep.Agents = map[string]detect.AgentReport{}
	agentDets := map[string]*agent.DetectResult{}

	if !preflight {
		if _, stErr := state.LoadReadOnly(r.AppHome, r.Version); stErr != nil {
			if errors.Is(stErr, state.ErrFutureSchemaVersion) {
				installedBin := filepath.Join(r.AppHome, "bin", install.SelfBinaryName(rep.OS.GOOS))
				rep.Items = append(rep.Items, detect.CheckItem{
					ID: "state_file", Name: i18n.T("状态文件 (state.json)", "State File (state.json)"), Status: detect.StatusWarn,
					Detail: stErr.Error(), Fix: i18n.Tf("请改用已安装的新版程序（%s）或运行 agent-onboard update 升级当前工具。", "Use the newer installed binary (%s) or run `agent-onboard update`.", installedBin),
				})
			} else {
				rep.Items = append(rep.Items, detect.CheckItem{
					ID: "state_file", Name: i18n.T("状态文件 (state.json)", "State File (state.json)"), Status: detect.StatusWarn,
					Detail: i18n.Tf("读取状态文件异常（%v）；后续执行 install 时将自动备份损坏文件并按磁盘现状重建。", "Failed to read state file (%v); install will back it up and rebuild from disk.", stErr),
					Fix:    i18n.T("可运行 agent-onboard install 自动修复状态文件。", "Run `agent-onboard install` to repair the state file automatically."),
				})
			}
		}
	}

	adaptersToDetect := r.registry().List()
	if targetAdapter != nil {
		adaptersToDetect = []agent.Adapter{targetAdapter}
	}

	stReadOnly := r.loadStateReadOnlyBestEffort()
	var memoizedLook func(context.Context, string, []string, string) (string, string, bool)
	if r.ProbeComponentFn == nil {
		baseLook := dOpts.LookToolFn
		if baseLook == nil {
			baseLook = detect.LookTool
		}
		memoizedLook = memoizeLookTool(baseLook)
		dOpts.LookToolFn = memoizedLook
	}
	var probes map[string]ComponentProbeResult
	if preflight && targetAdapter != nil {
		probes = map[string]ComponentProbeResult{}
		if spec, ok := catalog.GetComponent(targetAdapter.Meta().ID); ok && spec.SupportsPlatform(rep.OS.GOOS) {
			probes[spec.ID] = r.probeComponentWithState(ctx, spec, rep.OS.GOOS, stReadOnly, rep, memoizedLook)
		}
	} else {
		probes = r.probeAllComponentsOnce(ctx, rep.OS.GOOS, stReadOnly, rep, memoizedLook)
	}

	var proxyPtr *netutil.ProxyConfig
	if rep.Proxy.Mode != "" {
		pc := rep.Proxy
		proxyPtr = &pc
	}

	hasCustomEnvAudit := dOpts.EnvAuditFn != nil
	anyInstalled := false
	var extraUnwritable []string
	seenAuditedDir := map[string]struct{}{}
	if rep.EnvAudit.TargetHomeWritable != nil && strings.TrimSpace(dOpts.TargetHome) != "" {
		seenAuditedDir[fsutil.NormalizePath(dOpts.TargetHome)] = struct{}{}
	}
	if rep.EnvAudit.AppHomeWritable != nil && strings.TrimSpace(dOpts.AppHome) != "" {
		seenAuditedDir[fsutil.NormalizePath(dOpts.AppHome)] = struct{}{}
	}

	type slotResult struct {
		adapter    agent.Adapter
		det        *agent.DetectResult
		err        error
		unwritable string
	}
	slots := make([]slotResult, len(adaptersToDetect))
	var auditMu sync.Mutex
	var wg sync.WaitGroup

	for i, a := range adaptersToDetect {
		wg.Add(1)
		go func(idx int, adapter agent.Adapter) {
			defer wg.Done()
			deps := r.agentRuntimeDeps(adapter, dOpts.HTTPClient, proxyPtr, rep.OS.GOOS, &dOpts, preflight)
			var (
				unwritable string
				cfgHome    string
				hErr       error
			)
			if !preflight {
				cfgHome, hErr = adapter.ConfigHome(deps)
				if !hasCustomEnvAudit && hErr == nil && strings.TrimSpace(cfgHome) != "" {
					key := fsutil.NormalizePath(cfgHome)
					auditMu.Lock()
					_, already := seenAuditedDir[key]
					if !already {
						seenAuditedDir[key] = struct{}{}
					}
					auditMu.Unlock()
					if !already {
						if writable := detect.InspectDirWritableReadOnly(cfgHome); writable != nil && !*writable {
							unwritable = cfgHome
						}
					}
				}
			}

			det, err := adapter.Detect(ctx, deps, rep)
			if err == nil && det != nil {
				if pr, ok := probes[adapter.Meta().ID]; ok {
					if adapter.Meta().Kind == catalog.TargetKindApp {
						det.Installed, det.Managed, det.Version, det.Location, det.NeedsInstall = pr.Installed, pr.Managed, pr.Version, pr.Location, !pr.Installed
						if strings.EqualFold(rep.OS.GOOS, "windows") {
							checkID := "target_app:" + adapter.Meta().ID
							if pr.Installed {
								det.CheckItems = append(det.CheckItems, detect.CheckItem{
									ID: checkID, Name: adapter.Meta().DisplayName, Status: detect.StatusPass,
									Detail: i18n.Tf("已安装 %s（%s）", "Installed %s (%s)", pr.Version, pr.Location),
								})
							} else {
								det.CheckItems = append(det.CheckItems, detect.CheckItem{
									ID: checkID, Name: adapter.Meta().DisplayName, Status: detect.StatusWarn,
									Detail: i18n.Tf("未检测到 %s 桌面端。", "%s desktop not detected.", adapter.Meta().DisplayName),
								})
							}
						}
					} else if !det.Installed && pr.Installed {
						det.Installed, det.Managed, det.Version, det.Location, det.NeedsInstall = pr.Installed, pr.Managed, pr.Version, pr.Location, false
					}
				}
				if !preflight {
					if hErr != nil {
						cfgHome = ""
					}
					writer, writerErr := adapter.Config(deps)
					if writerErr != nil {
						writer = nil
					}
					snap := r.readConfigSnapshot(cfgHome, writer)
					if snap.CredentialState == config.CredOfficialOAuth || snap.CredentialState == config.CredAPIKey {
						det.Configured = true
					}
					if snap.CredentialState == config.CredConflict {
						det.CheckItems = append(det.CheckItems, detect.CheckItem{
							ID:     "auth_conflict:" + adapter.Meta().ID,
							Name:   adapter.Meta().DisplayName + i18n.T(" 凭证冲突", " Auth Conflict"),
							Status: detect.StatusWarn,
							Detail: snap.ConflictReason,
							Fix:    i18n.T("如需保留官方登录请清理自定义 API Key / Base URL 配置；如需改用第三方中转请先登出官方账号或重新运行 configure。", "Remove custom API Key / Base URL settings to keep official login, or sign out / re-run configure to use an API key."),
						})
					}
					snap.Configured = snap.Configured || det.Configured
					det.ConfigSnapshot = snap
				}
			}
			slots[idx] = slotResult{adapter: adapter, det: det, err: err, unwritable: unwritable}
		}(i, a)
	}
	wg.Wait()

	for _, slot := range slots {
		if slot.unwritable != "" {
			extraUnwritable = append(extraUnwritable, slot.unwritable)
		}
		if slot.err != nil {
			rep.Items = append(rep.Items, detect.CheckItem{
				Name:   slot.adapter.Meta().DisplayName,
				Status: detect.StatusWarn,
				Detail: i18n.Tf("环境检测异常：%v", "Detection error: %v", slot.err),
			})
			continue
		}
		det := slot.det
		if det == nil {
			continue
		}
		id := slot.adapter.Meta().ID
		agentDets[id] = det
		agRep := detect.AgentReport{AgentID: id, Installed: det.Installed, Version: det.Version, BinaryPath: det.Location, Configured: det.Configured}
		if snap := det.ConfigSnapshot; snap != nil {
			agRep.CredentialState, agRep.OAuthConfigured, agRep.ConflictReason, agRep.HasBackup = string(snap.CredentialState), snap.OAuthConfigured, snap.ConflictReason, snap.HasBackup
		}
		rep.Agents[id] = agRep
		if det.Installed {
			anyInstalled = true
		}
		rep.Items = append(rep.Items, det.CheckItems...)
	}

	if len(extraUnwritable) > 0 {
		joined := strings.Join(extraUnwritable, i18n.T("、", ", "))
		rep.Items = append(rep.Items, detect.CheckItem{
			ID: detect.CheckIDWritable, Name: i18n.T("目录写入权限", "Directory Permissions"), Status: detect.StatusFail, Blocking: true,
			Detail: i18n.Tf("以下目录无写入权限：%s", "The following directories are not writable: %s", joined),
			Fix:    i18n.Tf("请检查目录写权限或安全软件（如 Windows 受控文件夹访问）是否阻止写入：%s", "Check write permissions or security software (such as Windows Controlled Folder Access) for: %s", joined),
		})
	}

	needsInstall := false
	if targetAdapter != nil {
		minNodeVer := agent.RequiredNodeMinVersion(targetAdapter.Meta().ID)
		needsNode := minNodeVer != "" && (!rep.NodeFound || !catalog.MeetsMinVersion(rep.NodeVersion, minNodeVer))
		det := agentDets[targetAdapter.Meta().ID]
		needsInstall = needsNode || det == nil || !det.Installed || det.NeedsInstall
	} else {
		maxMinVer := ""
		for _, a := range adaptersToDetect {
			if mv := agent.RequiredNodeMinVersion(a.Meta().ID); mv != "" {
				if maxMinVer == "" || catalog.IsUpdateAvailable(maxMinVer, mv) {
					maxMinVer = mv
				}
			}
		}
		needsNode := maxMinVer != "" && (!rep.NodeFound || !catalog.MeetsMinVersion(rep.NodeVersion, maxMinVer))
		needsInstall = needsNode || !anyInstalled
	}
	if needsInstall {
		rep.PromoteMirrorFailureBlocking()
	}

	return rep, agentDets, probes, targetAdapter, nil
}

// RunDoctorInternal executes doctor collection, optional bundle export, rendering, and blocking checks.
func (r *Runner) RunDoctorInternal(ctx context.Context, opts DoctorOptions) (*detect.Report, map[string]*agent.DetectResult, string, error) {
	return r.runDoctorInternal(ctx, opts, false)
}

func (r *Runner) runDoctorInternal(ctx context.Context, opts DoctorOptions, preflight bool) (*detect.Report, map[string]*agent.DetectResult, string, error) {
	rep, agentDets, _, targetAdapter, err := r.collectDoctor(ctx, opts, preflight)
	if err != nil {
		return nil, nil, "", err
	}

	env := doctorJSONEnvelope{
		SchemaVersion: state.CurrentSchemaVersion,
		Version:       r.Version,
		Report:        rep,
	}

	if !opts.JSON {
		for _, item := range rep.Items {
			line := fmt.Sprintf("%s%s%s", item.Name, i18n.T("：", ": "), item.Detail)
			switch item.Status {
			case detect.StatusPass:
				r.UI.OK(line)
			case detect.StatusWarn:
				r.UI.Warn(line)
			case detect.StatusFail:
				r.UI.Fail(line)
			}
		}

		primaryFix, otherFixes := SelectDoctorFixes(rep.Items)
		if primaryFix != "" {
			if rep.HasBlockingFailure() {
				r.UI.Printf(i18n.T("\n  主要修复建议（根因优先）：%s\n", "\n  Primary fix (root cause first): %s\n"), primaryFix)
			} else {
				r.UI.Printf(i18n.T("\n  环境提示（不阻断继续执行）：%s\n", "\n  Environment note (non-blocking): %s\n"), primaryFix)
			}
			if len(otherFixes) > 0 {
				r.UI.Println(i18n.T("  其他提示：", "  Additional notes:"))
				for _, fix := range otherFixes {
					r.UI.Printf("    • %s\n", fix)
				}
			}
		}
	}

	bundleOut := strings.TrimSpace(opts.BundleOut)
	if opts.Bundle || bundleOut != "" {
		if r.UI.Logger != nil {
			_ = r.UI.Logger.Sync()
		}
		agentHomes, deniedFiles, excludedDirs := r.collectBundleSecurityRules(targetAdapter)
		var hooks BundlePathHooks
		if r.BundlePaths != nil {
			hooks = *r.BundlePaths
		}
		bundleRes, bundleErr := diagbundle.Create(diagbundle.Options{
			AppHome: r.AppHome, CodexHome: agent.ResolveConfigHomeOverride(r.AgentHomes, r.AgentHomeRoot, "codex"),
			AgentHomes: agentHomes, ExtraDeniedFiles: deniedFiles, ExtraExcludedDirs: excludedDirs,
			Version: r.Version, Report: env, OutputPath: bundleOut, Secrets: r.UI.Secrets(),
			NowFn: r.NowFn, DesktopDirFn: hooks.DesktopDirFn, UserHomeDirFn: hooks.UserHomeDirFn,
			CwdFn: hooks.CwdFn, TempDirFn: hooks.TempDirFn,
		})
		if bundleErr != nil {
			var ue *ui.UserError
			if errors.As(bundleErr, &ue) {
				return rep, agentDets, "", bundleErr
			}
			return rep, agentDets, "", &ui.UserError{
				Title: i18n.T("导出脱敏诊断包失败", "Failed to export diagnostic bundle"),
				Cause: bundleErr.Error(),
				Fix:   []string{i18n.T("请检查目标路径是否可写，或通过 --bundle-out 指定其他可写目录。", "Check write permissions for the target path, or specify another directory via --bundle-out.")},
				Err:   bundleErr,
			}
		}
		env.BundlePath = bundleRes.Path
		env.BundleWarnings = bundleRes.Warnings
		if !opts.JSON {
			r.UI.OK(i18n.T("已导出脱敏诊断包：", "Exported redacted diagnostic bundle: ") + bundleRes.Path)
			if len(bundleRes.TruncatedLogs) > 0 {
				r.UI.Info(i18n.Tf("提示：以下较长日志已仅保留尾部最新内容：%s", "Note: large logs were truncated to recent tail lines: %s", strings.Join(bundleRes.TruncatedLogs, i18n.T("、", ", "))))
			}
			for _, w := range bundleRes.Warnings {
				if trimmed := strings.TrimSpace(w); trimmed != "" {
					r.UI.Warn(trimmed)
				}
			}
		}
	}

	if opts.JSON {
		raw, err := json.Marshal(env)
		if err != nil {
			return rep, agentDets, env.BundlePath, err
		}
		scrubbed, _, err := redact.ScrubJSONBytes(raw, true, r.UI.Secrets()...)
		if err != nil {
			return rep, agentDets, env.BundlePath, err
		}
		if _, err := r.UI.Out.Write(scrubbed); err != nil {
			return rep, agentDets, env.BundlePath, err
		}
	}

	if rep.HasBlockingFailure() {
		var fixes, causes []string
		seenFix := map[string]struct{}{}
		for _, item := range rep.Items {
			if item.Blocking && item.Status == detect.StatusFail {
				causes = append(causes, item.Name+i18n.T("（", " (")+item.Detail+i18n.T("）", ")"))
				if f := strings.TrimSpace(item.Fix); f != "" {
					if _, dup := seenFix[f]; !dup {
						seenFix[f] = struct{}{}
						fixes = append(fixes, f)
					}
				}
			}
		}
		title := i18n.T("当前电脑环境暂不满足自动安装条件，已安全退出", "Environment does not meet auto-install requirements")
		if env.BundlePath != "" {
			title = i18n.Tf("当前电脑环境暂不满足自动安装条件，已安全退出（脱敏诊断包已成功生成：%s）", "Environment does not meet auto-install requirements (diagnostic bundle saved to %s)", env.BundlePath)
		}
		return rep, agentDets, env.BundlePath, &ui.UserError{
			Title: title, Cause: strings.Join(causes, i18n.T("；", "; ")), Fix: fixes,
			DocURL: "https://github.com/dingjiai/agent-onboard#v1-scope-windows", ExitCode: ui.ExitEnvBlocked,
		}
	}
	return rep, agentDets, env.BundlePath, nil
}

func (r *Runner) collectBundleSecurityRules(targetAdapter agent.Adapter) (homes, deniedFiles, excludedDirs []string) {
	seenHome, seenDenied, seenExcluded := map[string]struct{}{}, map[string]struct{}{}, map[string]struct{}{}
	addUnique := func(dst *[]string, seen map[string]struct{}, val string) {
		if trimmed := strings.TrimSpace(val); trimmed != "" {
			key := strings.ToLower(trimmed)
			if _, dup := seen[key]; !dup {
				seen[key] = struct{}{}
				*dst = append(*dst, trimmed)
			}
		}
	}
	for _, a := range r.registry().List() {
		meta := a.Meta()
		for _, f := range meta.SensitiveFileNames {
			addUnique(&deniedFiles, seenDenied, f)
		}
		for _, d := range meta.ExcludedDirNames {
			addUnique(&excludedDirs, seenExcluded, d)
		}
		if targetAdapter != nil && targetAdapter.Meta().ID != meta.ID {
			if override := agent.ResolveConfigHomeOverride(r.AgentHomes, r.AgentHomeRoot, meta.ID); override != "" {
				addUnique(&homes, seenHome, override)
			}
			continue
		}
		deps := r.agentRuntimeDeps(a, nil, nil, r.resolvedTargetOS(nil), nil, false)
		if home, err := a.ConfigHome(deps); err == nil {
			addUnique(&homes, seenHome, home)
		}
	}
	return homes, deniedFiles, excludedDirs
}

// SelectDoctorFixes orders doctor fix suggestions with blocking failures first.
func SelectDoctorFixes(items []detect.CheckItem) (string, []string) {
	var ordered []string
	seen := map[string]struct{}{}
	for _, match := range []func(detect.CheckItem) bool{
		func(it detect.CheckItem) bool { return it.Blocking && it.Status == detect.StatusFail },
		func(it detect.CheckItem) bool { return !it.Blocking && it.Status == detect.StatusFail },
		func(it detect.CheckItem) bool { return it.Status == detect.StatusWarn },
	} {
		for _, item := range items {
			if !match(item) {
				continue
			}
			if f := strings.TrimSpace(item.Fix); f != "" {
				if _, dup := seen[f]; !dup {
					seen[f] = struct{}{}
					ordered = append(ordered, f)
				}
			}
		}
	}
	if len(ordered) == 0 {
		return "", nil
	}
	return ordered[0], ordered[1:]
}

type lookToolCacheKey struct {
	name       string
	versionArg string
}

type lookToolCacheVal struct {
	bin string
	ver string
	ok  bool
}

func memoizeLookTool(
	base func(context.Context, string, []string, string) (string, string, bool),
) func(context.Context, string, []string, string) (string, string, bool) {
	var mu sync.Mutex
	cache := map[lookToolCacheKey]lookToolCacheVal{}
	return func(ctx context.Context, name string, extraDirs []string, versionArg string) (string, string, bool) {
		key := lookToolCacheKey{name: strings.ToLower(strings.TrimSpace(name)), versionArg: strings.TrimSpace(versionArg)}
		mu.Lock()
		if hit, ok := cache[key]; ok {
			mu.Unlock()
			return hit.bin, hit.ver, hit.ok
		}
		mu.Unlock()

		bin, ver, ok := base(ctx, name, extraDirs, versionArg)
		mu.Lock()
		cache[key] = lookToolCacheVal{bin: bin, ver: ver, ok: ok}
		mu.Unlock()
		return bin, ver, ok
	}
}
