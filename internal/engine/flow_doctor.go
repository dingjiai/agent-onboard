package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/diagbundle"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

type doctorJSONEnvAuditV1 struct {
	SmartAppControl        string                `json:"smart_app_control,omitempty"`
	ControlledFolderAccess string                `json:"controlled_folder_access,omitempty"`
	CmdAutoRun             []string              `json:"cmd_autorun,omitempty"`
	System32InPath         bool                  `json:"system32_in_path"`
	AppHomeWritable        *bool                 `json:"app_home_writable,omitempty"`
	CodexHomeWritable      *bool                 `json:"codex_home_writable,omitempty"`
	ZipPreview             detect.ZipPreviewInfo `json:"zip_preview"`
	HomeHasNonASCII        bool                  `json:"home_has_non_ascii,omitempty"`
	HomeHasSpaces          bool                  `json:"home_has_spaces,omitempty"`
}

// doctorJSONReportV1 projects detect.Report onto the frozen schema_version: 1
// doctor --json wire ABI (UCI-10), keeping internal/detect 100% agent-agnostic.
type doctorJSONReportV1 struct {
	OS              detect.OSInfo                 `json:"os"`
	Proxy           netutil.ProxyConfig           `json:"proxy"`
	EnvAudit        doctorJSONEnvAuditV1          `json:"env_audit"`
	ClockSkew       detect.ClockSkewInfo          `json:"clock_skew"`
	FreeDiskBytes   uint64                        `json:"free_disk_bytes"`
	MirrorReachable bool                          `json:"mirror_reachable"`
	NodeFound       bool                          `json:"node_found"`
	NodeVersion     string                        `json:"node_version,omitempty"`
	NodeMajor       int                           `json:"node_major,omitempty"`
	NodePath        string                        `json:"node_path,omitempty"`
	CodexCLIFound   bool                          `json:"codex_cli_found"`
	CodexCLIVersion string                        `json:"codex_cli_version,omitempty"`
	CodexCLIPath    string                        `json:"codex_cli_path,omitempty"`
	CodexAppFound   bool                          `json:"codex_app_found"`
	CodexAppPath    string                        `json:"codex_app_path,omitempty"`
	Agents          map[string]detect.AgentReport `json:"agents,omitempty"`
	Items           []detect.CheckItem            `json:"items"`
}

type doctorJSONEnvelope struct {
	SchemaVersion  int                 `json:"schema_version"`
	Version        string              `json:"version"`
	Report         *doctorJSONReportV1 `json:"report"`
	BundlePath     string              `json:"bundle_path,omitempty"`
	BundleWarnings []string            `json:"bundle_warnings,omitempty"`
}

func projectDoctorJSONReportV1(rep *detect.Report, codexHomeWritable *bool) *doctorJSONReportV1 {
	if rep == nil {
		return nil
	}
	proj := &doctorJSONReportV1{
		OS:    rep.OS,
		Proxy: rep.Proxy,
		EnvAudit: doctorJSONEnvAuditV1{
			SmartAppControl:        rep.EnvAudit.SmartAppControl,
			ControlledFolderAccess: rep.EnvAudit.ControlledFolderAccess,
			CmdAutoRun:             rep.EnvAudit.CmdAutoRun,
			System32InPath:         rep.EnvAudit.System32InPath,
			AppHomeWritable:        rep.EnvAudit.AppHomeWritable,
			CodexHomeWritable:      codexHomeWritable,
			ZipPreview:             rep.EnvAudit.ZipPreview,
			HomeHasNonASCII:        rep.EnvAudit.HomeHasNonASCII,
			HomeHasSpaces:          rep.EnvAudit.HomeHasSpaces,
		},
		ClockSkew:       rep.ClockSkew,
		FreeDiskBytes:   rep.FreeDiskBytes,
		MirrorReachable: rep.MirrorReachable,
		NodeFound:       rep.NodeFound,
		NodeVersion:     rep.NodeVersion,
		NodeMajor:       rep.NodeMajor,
		NodePath:        rep.NodePath,
		Agents:          rep.Agents,
		Items:           rep.Items,
	}
	if codexRep, ok := rep.Agents["codex"]; ok {
		proj.CodexCLIFound = codexRep.Installed
		proj.CodexCLIVersion = codexRep.Version
		proj.CodexCLIPath = codexRep.BinaryPath
		proj.CodexAppFound = codexRep.CompanionFound
		proj.CodexAppPath = codexRep.CompanionPath
	}
	return proj
}

// RunDoctor executes read-only environment diagnostics and returns ExitEnvBlocked on blocking failures.
func (e *Engine) RunDoctor(ctx context.Context) (*detect.Report, error) {
	return e.RunDoctorWithOptions(ctx, DoctorOptions{})
}

// RunDoctorWithOptions executes strictly read-only environment diagnostics in either
// human-readable (with MAS root-cause fix deduplication) or pure JSON mode,
// and optionally exports a redacted diagnostic ZIP bundle before returning.
func (e *Engine) RunDoctorWithOptions(ctx context.Context, opts DoctorOptions) (*detect.Report, error) {
	rep, _, err := e.runDoctorInternal(ctx, opts)
	return rep, err
}

func (e *Engine) resolvePrimaryDoctorTargetHome(targetAdapter agent.Adapter) (targetHome string, targetIsCodex bool) {
	primary := targetAdapter
	if primary == nil {
		if codexAdapter, ok := e.registry().Get("codex"); ok && codexAdapter != nil {
			primary = codexAdapter
		} else {
			primary = e.registry().Default()
		}
	}
	if primary == nil {
		return e.configHomeOverrideFor("codex"), true
	}
	id := primary.Meta().ID
	targetIsCodex = id == "codex"
	if override := e.configHomeOverrideFor(id); override != "" {
		return override, targetIsCodex
	}
	deps := e.agentRuntimeDeps(primary, nil, nil, e.resolvedTargetOS(nil), nil)
	if home, err := primary.ConfigHome(deps); err == nil {
		return home, targetIsCodex
	}
	return "", targetIsCodex
}

func (e *Engine) runDoctorInternal(ctx context.Context, opts DoctorOptions) (*detect.Report, map[string]*agent.DetectResult, error) {
	if err := e.ensureDefaults(); err != nil {
		return nil, nil, err
	}

	var targetAdapter agent.Adapter
	if trimmedAgent := strings.TrimSpace(opts.Agent); trimmedAgent != "" {
		a, err := e.lookupAgent(trimmedAgent)
		if err != nil {
			return nil, nil, err
		}
		targetAdapter = a
	}

	mirrorCheckURL := strings.TrimSpace(e.NpmRegistry)
	if mirrorCheckURL == "" {
		mirrorCheckURL = install.DefaultNpmRegistry
	}
	primaryTargetHome, primaryIsCodex := e.resolvePrimaryDoctorTargetHome(targetAdapter)
	exePathFn := e.exePathFunc()
	dOpts := detect.Options{
		AppHome:        e.AppHome,
		TargetHome:     primaryTargetHome,
		MirrorCheckURL: mirrorCheckURL,
		HTTPClient:     e.HTTPClient,
		ProxyOverride:  e.ProxyOverride,
		EnvAuditFn:     e.EnvAuditFn,
		NowFn:          e.NowFn,
		ExePathFn:      exePathFn,
	}
	if e.DetectOpts != nil {
		dOpts = *e.DetectOpts
		if dOpts.AppHome == "" {
			dOpts.AppHome = e.AppHome
		}
		if dOpts.TargetHome == "" {
			dOpts.TargetHome = primaryTargetHome
		}
		if dOpts.HTTPClient == nil {
			dOpts.HTTPClient = e.HTTPClient
		}
		if dOpts.MirrorCheckURL == "" {
			dOpts.MirrorCheckURL = mirrorCheckURL
		}
		if dOpts.ProxyOverride == nil {
			dOpts.ProxyOverride = e.ProxyOverride
		}
		if dOpts.EnvAuditFn == nil {
			dOpts.EnvAuditFn = e.EnvAuditFn
		}
		if dOpts.NowFn == nil {
			dOpts.NowFn = e.NowFn
		}
		if dOpts.ExePathFn == nil {
			dOpts.ExePathFn = exePathFn
		}
	}

	rep := detect.RunHost(ctx, dOpts)
	rep.Agents = map[string]detect.AgentReport{}
	agentDets := map[string]*agent.DetectResult{}

	// Read-only state.json inspection (ENG-P1-8, UCI-7): never crashes RunDoctor on
	// SchemaVersion > 2 or corrupt JSON, and never mutates state.json on disk.
	if _, stErr := state.LoadReadOnly(e.AppHome, e.Version); stErr != nil {
		if errors.Is(stErr, state.ErrFutureSchemaVersion) {
			installedBin := filepath.Join(e.AppHome, "bin", install.SelfBinaryName(rep.OS.GOOS))
			rep.Items = append(rep.Items, detect.CheckItem{
				Name:   "状态文件 (state.json)",
				Status: detect.StatusWarn,
				Detail: stErr.Error(),
				Fix:    fmt.Sprintf("请改用已安装的新版程序（%s）或运行 agent-onboard update 升级当前工具。", installedBin),
			})
		} else {
			rep.Items = append(rep.Items, detect.CheckItem{
				Name:   "状态文件 (state.json)",
				Status: detect.StatusWarn,
				Detail: fmt.Sprintf("读取状态文件异常（%v）；后续执行 install 时将自动备份损坏文件并按磁盘现状重建。", stErr),
				Fix:    "可运行 agent-onboard install 自动修复状态文件。",
			})
		}
	}

	adaptersToDetect := e.registry().List()
	if targetAdapter != nil {
		adaptersToDetect = []agent.Adapter{targetAdapter}
	}

	var proxyPtr *netutil.ProxyConfig
	if rep.Proxy.Mode != "" {
		pc := rep.Proxy
		proxyPtr = &pc
	}

	var codexHomeWritable *bool
	if primaryIsCodex || rep.EnvAudit.TargetHomeWritable != nil {
		codexHomeWritable = rep.EnvAudit.TargetHomeWritable
	}

	hasCustomEnvAudit := dOpts.EnvAuditFn != nil
	anyInstalled := false
	var extraUnwritable []string
	seenAuditedDir := map[string]struct{}{}
	if rep.EnvAudit.TargetHomeWritable != nil && strings.TrimSpace(dOpts.TargetHome) != "" {
		seenAuditedDir[normalizePathKey(dOpts.TargetHome)] = struct{}{}
	}
	if rep.EnvAudit.AppHomeWritable != nil && strings.TrimSpace(dOpts.AppHome) != "" {
		seenAuditedDir[normalizePathKey(dOpts.AppHome)] = struct{}{}
	}

	for _, a := range adaptersToDetect {
		deps := e.agentRuntimeDeps(a, dOpts.HTTPClient, proxyPtr, rep.OS.GOOS, &dOpts)
		if !hasCustomEnvAudit {
			if cfgHome, hErr := a.ConfigHome(deps); hErr == nil && strings.TrimSpace(cfgHome) != "" {
				key := normalizePathKey(cfgHome)
				if _, already := seenAuditedDir[key]; !already {
					seenAuditedDir[key] = struct{}{}
					writable := detect.InspectDirWritableReadOnly(cfgHome)
					if a.Meta().ID == "codex" && codexHomeWritable == nil {
						codexHomeWritable = writable
					}
					if writable != nil && !*writable {
						extraUnwritable = append(extraUnwritable, cfgHome)
					}
				}
			}
		}

		det, err := a.Detect(ctx, deps, rep)
		if err != nil {
			rep.Items = append(rep.Items, detect.CheckItem{
				Name:   a.Meta().DisplayName,
				Status: detect.StatusWarn,
				Detail: fmt.Sprintf("环境检测异常：%v", err),
			})
			continue
		}
		if det == nil {
			continue
		}
		id := a.Meta().ID
		agentDets[id] = det
		rep.Agents[id] = detect.AgentReport{
			AgentID:        id,
			Installed:      det.Installed,
			Version:        det.Version,
			BinaryPath:     det.BinaryPath,
			CompanionFound: det.CompanionFound,
			CompanionPath:  det.CompanionPath,
			Configured:     det.Configured,
		}
		if det.Installed {
			anyInstalled = true
		}
		rep.Items = append(rep.Items, det.CheckItems...)
	}

	if len(extraUnwritable) > 0 {
		joined := strings.Join(extraUnwritable, "、")
		rep.Items = append(rep.Items, detect.CheckItem{
			Name:     "目录写入权限",
			Status:   detect.StatusFail,
			Detail:   fmt.Sprintf("以下目录无写入权限：%s", joined),
			Fix:      fmt.Sprintf("请检查目录写权限或安全软件（如 Windows 受控文件夹访问）是否阻止写入：%s", joined),
			Blocking: true,
		})
	}

	needsInstall := false
	if targetAdapter != nil {
		minNode := targetAdapter.Meta().MinNodeMajor
		needsNode := minNode > 0 && (!rep.NodeFound || rep.NodeMajor < minNode)
		det := agentDets[targetAdapter.Meta().ID]
		needsInstall = needsNode || det == nil || !det.Installed || det.NeedsInstall
	} else {
		maxMinNode := 0
		for _, a := range adaptersToDetect {
			if m := a.Meta().MinNodeMajor; m > maxMinNode {
				maxMinNode = m
			}
		}
		needsNode := maxMinNode > 0 && (!rep.NodeFound || rep.NodeMajor < maxMinNode)
		needsInstall = needsNode || !anyInstalled
	}
	if needsInstall {
		rep.PromoteMirrorFailureBlocking()
	}

	env := doctorJSONEnvelope{
		SchemaVersion: 1,
		Version:       e.Version,
		Report:        projectDoctorJSONReportV1(rep, codexHomeWritable),
	}

	if !opts.JSON {
		for _, item := range rep.Items {
			line := fmt.Sprintf("%s：%s", item.Name, item.Detail)
			switch item.Status {
			case detect.StatusPass:
				e.UI.OK(line)
			case detect.StatusWarn:
				e.UI.Warn(line)
			case detect.StatusFail:
				e.UI.Fail(line)
			}
		}

		primaryFix, otherFixes := selectDoctorFixes(rep.Items)
		if primaryFix != "" {
			if rep.HasBlockingFailure() {
				e.UI.Printf("\n  主要修复建议（根因优先）：%s\n", primaryFix)
			} else {
				e.UI.Printf("\n  环境提示（不阻断继续执行）：%s\n", primaryFix)
			}
			if len(otherFixes) > 0 {
				e.UI.Println("  其他提示：")
				for _, fix := range otherFixes {
					e.UI.Printf("    • %s\n", fix)
				}
			}
		}
	}

	bundleOut := strings.TrimSpace(opts.BundleOut)
	if opts.Bundle || bundleOut != "" {
		if e.UI.Logger != nil {
			_ = e.UI.Logger.Sync()
		}
		agentHomes, deniedFiles, excludedDirs := e.collectBundleSecurityRules(targetAdapter)
		bundleRes, bundleErr := diagbundle.Create(diagbundle.Options{
			AppHome:           e.AppHome,
			CodexHome:         e.configHomeOverrideFor("codex"),
			AgentHomes:        agentHomes,
			ExtraDeniedFiles:  deniedFiles,
			ExtraExcludedDirs: excludedDirs,
			Version:           e.Version,
			Report:            env,
			OutputPath:        bundleOut,
			Secrets:           e.UI.Secrets(),
			NowFn:             e.NowFn,
			DesktopDirFn:      e.DesktopDirFn,
			UserHomeDirFn:     e.BundleUserHomeDirFn,
			CwdFn:             e.BundleCwdFn,
			TempDirFn:         e.BundleTempDirFn,
		})
		if bundleErr != nil {
			var ue *ui.UserError
			if errors.As(bundleErr, &ue) {
				return rep, agentDets, bundleErr
			}
			return rep, agentDets, &ui.UserError{
				Title: "导出脱敏诊断包失败",
				Cause: bundleErr.Error(),
				Fix:   []string{"请检查目标路径是否可写，或通过 --bundle-out 指定其他可写目录。"},
				Err:   bundleErr,
			}
		}
		env.BundlePath = bundleRes.Path
		env.BundleWarnings = bundleRes.Warnings
		if !opts.JSON {
			e.UI.OK("已导出脱敏诊断包：" + bundleRes.Path)
			if len(bundleRes.TruncatedLogs) > 0 {
				e.UI.Info(fmt.Sprintf("提示：以下较长日志已仅保留尾部最新内容：%s", strings.Join(bundleRes.TruncatedLogs, "、")))
			}
			for _, w := range bundleRes.Warnings {
				if trimmed := strings.TrimSpace(w); trimmed != "" {
					e.UI.Warn(trimmed)
				}
			}
		}
	}

	if opts.JSON {
		raw, err := json.Marshal(env)
		if err != nil {
			return rep, agentDets, err
		}
		scrubbed, _, err := ui.ScrubJSONBytes(raw, true, e.UI.Secrets()...)
		if err != nil {
			return rep, agentDets, err
		}
		if _, err := e.UI.Out.Write(scrubbed); err != nil {
			return rep, agentDets, err
		}
	}

	if rep.HasBlockingFailure() {
		var fixes []string
		var causes []string
		seenFix := map[string]struct{}{}
		for _, item := range rep.Items {
			if item.Blocking && item.Status == detect.StatusFail {
				causes = append(causes, item.Name+"（"+item.Detail+"）")
				f := strings.TrimSpace(item.Fix)
				if f != "" {
					if _, dup := seenFix[f]; !dup {
						seenFix[f] = struct{}{}
						fixes = append(fixes, f)
					}
				}
			}
		}
		title := "当前电脑环境暂不满足自动安装条件，已安全退出"
		if env.BundlePath != "" {
			title = fmt.Sprintf("当前电脑环境暂不满足自动安装条件，已安全退出（脱敏诊断包已成功生成：%s）", env.BundlePath)
		}
		return rep, agentDets, &ui.UserError{
			Title:    title,
			Cause:    strings.Join(causes, "；"),
			Fix:      fixes,
			DocURL:   "https://github.com/dingjiai/agent-onboard#v1-scope-windows",
			ExitCode: ui.ExitEnvBlocked,
		}
	}
	return rep, agentDets, nil
}

func (e *Engine) collectBundleSecurityRules(targetAdapter agent.Adapter) (homes, deniedFiles, excludedDirs []string) {
	seenHome := map[string]struct{}{}
	seenDenied := map[string]struct{}{}
	seenExcluded := map[string]struct{}{}

	addUnique := func(dst *[]string, seen map[string]struct{}, val string) {
		trimmed := strings.TrimSpace(val)
		if trimmed == "" {
			return
		}
		key := strings.ToLower(trimmed)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		*dst = append(*dst, trimmed)
	}

	for _, a := range e.registry().List() {
		meta := a.Meta()
		for _, f := range meta.SensitiveFileNames {
			addUnique(&deniedFiles, seenDenied, f)
		}
		for _, d := range meta.ExcludedDirNames {
			addUnique(&excludedDirs, seenExcluded, d)
		}
		if targetAdapter != nil && targetAdapter.Meta().ID != meta.ID {
			if override := e.configHomeOverrideFor(meta.ID); override != "" {
				addUnique(&homes, seenHome, override)
			}
			continue
		}
		deps := e.agentRuntimeDeps(a, nil, nil, e.resolvedTargetOS(nil), nil)
		if home, err := a.ConfigHome(deps); err == nil {
			addUnique(&homes, seenHome, home)
		}
	}
	return homes, deniedFiles, excludedDirs
}

// selectDoctorFixes implements MAS showfix-style root-cause deduplication:
// picks the single highest-priority root-cause fix (Blocking Fail -> Fail -> Warn)
// as the primary fix, and returns any remaining distinct fixes as compact secondary hints.
func selectDoctorFixes(items []detect.CheckItem) (primary string, others []string) {
	var ordered []string
	seen := map[string]struct{}{}
	addTier := func(match func(detect.CheckItem) bool) {
		for _, item := range items {
			if !match(item) {
				continue
			}
			f := strings.TrimSpace(item.Fix)
			if f == "" {
				continue
			}
			if _, dup := seen[f]; dup {
				continue
			}
			seen[f] = struct{}{}
			ordered = append(ordered, f)
		}
	}
	addTier(func(it detect.CheckItem) bool { return it.Blocking && it.Status == detect.StatusFail })
	addTier(func(it detect.CheckItem) bool { return !it.Blocking && it.Status == detect.StatusFail })
	addTier(func(it detect.CheckItem) bool { return it.Status == detect.StatusWarn })

	if len(ordered) == 0 {
		return "", nil
	}
	return ordered[0], ordered[1:]
}
