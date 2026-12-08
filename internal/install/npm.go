package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	managedNodeShimMarker       = "REM agent-onboard:managed-node"
	managedNodeShimTargetMarker = "REM agent-onboard:managed-node-target"
)

// NpmPackageInstaller installs any npm-based agent CLI package into an isolated
// user-level npm prefix via domestic/official npm registries.
type NpmPackageInstaller struct {
	AppHome            string
	InstallDir         string
	PackageName        string
	BinaryName         string
	DisplayNameStr     string
	AgentID            string
	LegacyCompatFields bool
	State              *state.State
	NpmRegistry        string
	NpmRegistries      []string
	ProxyConfig        *netutil.ProxyConfig
	PathStore          PathStore
	Runner             CommandRunner
	LookPath           func(file string) (string, error)
}

func (n *NpmPackageInstaller) ID() string {
	if id := strings.TrimSpace(n.AgentID); id != "" {
		return id + "-cli"
	}
	if bin := strings.TrimSpace(n.BinaryName); bin != "" {
		return bin + "-cli"
	}
	return "npm-cli"
}

func (n *NpmPackageInstaller) DisplayName() string {
	if d := strings.TrimSpace(n.DisplayNameStr); d != "" {
		return d
	}
	if pkg := strings.TrimSpace(n.PackageName); pkg != "" {
		return pkg
	}
	return "npm CLI"
}

// ManagedInstallDir joins appHome with an adapter's declarative ManagedSubdir.
func ManagedInstallDir(appHome, managedSubdir string) string {
	sub := strings.TrimSpace(managedSubdir)
	if sub == "" {
		sub = "npm-global"
	}
	return filepath.Join(filepath.Clean(appHome), filepath.FromSlash(sub))
}

func (n *NpmPackageInstaller) resolvedInstallDir() string {
	if dir := strings.TrimSpace(n.InstallDir); dir != "" {
		return filepath.Clean(dir)
	}
	if n.LegacyCompatFields || strings.TrimSpace(n.AgentID) == "" {
		return ManagedInstallDir(n.AppHome, "npm-global")
	}
	return ManagedInstallDir(n.AppHome, "agents/"+strings.ToLower(strings.TrimSpace(n.AgentID))+"/npm")
}

func (n *NpmPackageInstaller) resolvedRegistries() []string {
	if explicit := strings.TrimSpace(n.NpmRegistry); explicit != "" {
		return []string{explicit}
	}
	source := DefaultNpmRegistries
	if len(n.NpmRegistries) > 0 {
		source = n.NpmRegistries
	}
	out := make([]string, 0, len(source))
	for _, r := range source {
		if clean := strings.TrimSpace(r); clean != "" {
			out = append(out, clean)
		}
	}
	if len(out) == 0 {
		return []string{DefaultNpmRegistry}
	}
	return out
}

func (n *NpmPackageInstaller) managedNodeDir() string {
	if n.State != nil {
		if rt := n.State.Runtimes["node"]; rt != nil && strings.TrimSpace(rt.InstallDir) != "" {
			return strings.TrimSpace(rt.InstallDir)
		}
		if strings.TrimSpace(n.State.ManagedNodeDir) != "" {
			return strings.TrimSpace(n.State.ManagedNodeDir)
		}
	}
	return ""
}

func ensureEmptyFile(path string) error {
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() == 0 {
		return nil
	}
	return os.WriteFile(path, []byte{}, 0o600)
}

// Install runs npm install -g <PackageName> with multi-registry failover, isolated npmrc/cache,
// direct node.exe <npm-cli.js> invocation (bypassing cmd.exe), and managed-Node pinning on Windows.
func (n *NpmPackageInstaller) Install(ctx context.Context) error {
	pkgName := strings.TrimSpace(n.PackageName)
	binName := strings.TrimSpace(n.BinaryName)
	if pkgName == "" || binName == "" {
		return errors.New("npm 安装参数不完整：PackageName 和 BinaryName 均不能为空")
	}
	label := n.DisplayName()

	appHome := strings.TrimSpace(n.AppHome)
	installDir := n.resolvedInstallDir()
	if appHome != "" {
		if _, err := fsutil.EnsureStrictDescendant(appHome, installDir); err != nil {
			return fmt.Errorf("校验 %s 安装目录安全边界失败：%w", label, err)
		}
	}
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		return fmt.Errorf("创建 %s 安装目录失败：%w", label, err)
	}

	cacheDir := filepath.Join(n.AppHome, "cache")
	npmCacheDir := filepath.Join(cacheDir, "npm-cache")
	if err := os.MkdirAll(npmCacheDir, 0o755); err != nil {
		return fmt.Errorf("创建 npm 隔离缓存目录失败：%w", err)
	}
	// Use two distinct empty npmrc files for userconfig and globalconfig:
	// npm v11+ (bundled with Node 24+/26+) aborts with "double-loading config ... as global,
	// previously loaded as user" if both point to the exact same path.
	emptyNpmrc := filepath.Join(cacheDir, "empty.npmrc")
	if err := ensureEmptyFile(emptyNpmrc); err != nil {
		return fmt.Errorf("创建隔离 npmrc 文件失败：%w", err)
	}
	emptyGlobalNpmrc := filepath.Join(cacheDir, "empty-global.npmrc")
	if err := ensureEmptyFile(emptyGlobalNpmrc); err != nil {
		return fmt.Errorf("创建隔离全局 npmrc 文件失败：%w", err)
	}

	cmdBin, prefixArgs, err := n.findNpmCommand()
	if err != nil {
		return err
	}

	var proxyCfg netutil.ProxyConfig
	if n.ProxyConfig != nil {
		proxyCfg = *n.ProxyConfig
	} else {
		proxyCfg = netutil.ResolveProxy(ctx)
	}

	extraEnv := []string{
		"CI=1",
		"FORCE_COLOR=0",
		"npm_config_yes=true",
		"npm_config_update_notifier=false",
		"npm_config_userconfig=" + emptyNpmrc,
		"npm_config_globalconfig=" + emptyGlobalNpmrc,
		"npm_config_cache=" + npmCacheDir,
	}
	if _, ok := os.LookupEnv("NODE_USE_SYSTEM_CA"); !ok {
		extraEnv = append(extraEnv, "NODE_USE_SYSTEM_CA=1")
	}
	extraEnv = append(extraEnv, proxyCfg.ChildProxyEnv()...)

	registries := n.resolvedRegistries()
	var (
		summaries []string
		rawErrs   []error
		installed bool
	)
	for i, registry := range registries {
		installCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		args := make([]string, 0, len(prefixArgs)+8)
		args = append(args, prefixArgs...)
		args = append(args,
			"install", "-g", pkgName,
			"--registry="+registry,
			"--prefix", installDir,
			"--include=optional",
			"--no-audit",
			"--no-fund",
		)
		var (
			out    string
			runErr error
		)
		if n.Runner != nil {
			out, runErr = n.Runner(installCtx, cmdBin, args, extraEnv)
		} else {
			out, runErr = runNpmInstallCommand(installCtx, installDir, cmdBin, args, extraEnv)
		}
		cancel()
		if runErr == nil {
			installed = true
			break
		}
		redactedTail := trimTail(ui.ScrubLogText(out), 300)
		if redactedTail != "" {
			summaries = append(summaries, fmt.Sprintf("[%d] %s: %v (%s)", i+1, registry, runErr, redactedTail))
			rawErrs = append(rawErrs, fmt.Errorf("%s: %w: %s", registry, runErr, redactedTail))
		} else {
			summaries = append(summaries, fmt.Sprintf("[%d] %s: %v", i+1, registry, runErr))
			rawErrs = append(rawErrs, fmt.Errorf("%s: %w", registry, runErr))
		}
		if ctx.Err() != nil {
			break
		}
	}

	if !installed {
		return &ui.UserError{
			Title: fmt.Sprintf("安装 %s 失败", label),
			Cause: fmt.Sprintf("尝试 %d 个 npm 镜像源安装 %s 均未成功。", len(summaries), pkgName),
			Fix: []string{
				"检查网络是否能访问 npm 镜像：" + strings.Join(registries, " / "),
				"如曾配置过异常代理，尝试关闭系统代理后重新运行。",
				"若输出提示权限/杀毒拦截，可临时放行用户目录：" + installDir,
			},
			Err: fmt.Errorf("%s (%w)", strings.Join(summaries, "; "), errors.Join(rawErrs...)),
		}
	}

	agentID := strings.TrimSpace(n.AgentID)
	managedNode := n.managedNodeDir()

	// Record disk installation immediately so uninstall cleans installDir if any
	// post-install hardening, verification, or PATH mutation fails.
	if n.State != nil {
		if agentID != "" {
			ag := n.State.EnsureAgent(agentID)
			ag.InstallKind = state.InstallKindNpm
			ag.ManagedInstall = true
			ag.InstallDir = installDir
		}
		if n.LegacyCompatFields {
			n.State.ManagedNpmDir = installDir
			n.State.ManagedCodex = true
		}
	}
	saveStateBestEffort := func() {
		if n.State != nil && appHome != "" {
			_ = state.Save(appHome, n.State)
		}
	}

	binDir := installDir
	if runtime.GOOS != "windows" {
		binDir = filepath.Join(installDir, "bin")
	} else {
		// Remove npm's <bin>.ps1 shim so fresh Windows PowerShell (default Restricted policy)
		// invokes <bin>.cmd seamlessly without requiring Set-ExecutionPolicy or admin rights.
		ps1Shim := filepath.Join(installDir, binName+".ps1")
		if appHome != "" {
			_ = fsutil.RemoveStrictDescendant(appHome, ps1Shim)
		} else {
			_ = fsutil.RemoveAllWithRetry(ps1Shim)
		}
		if managedNode != "" {
			if err := PinNpmCmdToManagedNode(filepath.Join(installDir, binName+".cmd"), managedNode); err != nil {
				saveStateBestEffort()
				return &ui.UserError{
					Title: fmt.Sprintf("加固 %s 启动脚本失败", label),
					Cause: err.Error(),
					Fix:   []string{"请检查安全软件是否锁定了目录：" + installDir},
					Err:   err,
				}
			}
		}
	}

	// Verify installed binary BEFORE mutating user PATH so failed installs never pollute PATH.
	installedBin := n.resolveInstalledBinary(binDir)
	verCtx, verCancel := context.WithTimeout(ctx, 15*time.Second)
	defer verCancel()
	var (
		verOut string
		verErr error
	)
	if n.Runner != nil {
		verOut, verErr = n.Runner(verCtx, installedBin, []string{"--version"}, nil)
	} else {
		var probeExtraEnv []string
		if managedNode != "" {
			curPath := os.Getenv("PATH")
			if curPath != "" {
				probeExtraEnv = []string{"PATH=" + managedNode + string(os.PathListSeparator) + curPath}
			} else {
				probeExtraEnv = []string{"PATH=" + managedNode}
			}
		}
		verOut, verErr = cmdutil.RunVersionProbe(verCtx, installedBin, []string{"--version"}, probeExtraEnv)
	}
	if verErr != nil {
		saveStateBestEffort()
		return &ui.UserError{
			Title: fmt.Sprintf("%s 安装后验证失败", label),
			Cause: fmt.Sprintf("执行 %s --version 失败：%v（%s）", installedBin, verErr, strings.TrimSpace(verOut)),
			Fix:   []string{fmt.Sprintf("请尝试重新打开一个终端窗口后输入 %s --version 检查。", binName)},
			Err:   verErr,
		}
	}

	pathStore := n.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}
	added, err := AddUserPathEntries(pathStore, []string{binDir})
	if err != nil {
		saveStateBestEffort()
		return &ui.UserError{
			Title: fmt.Sprintf("将 %s 加入用户 PATH 失败", label),
			Cause: err.Error(),
			Fix:   []string{"请手动将目录加入当前用户 PATH：" + binDir},
			Err:   err,
		}
	}

	if n.State != nil {
		if agentID != "" {
			ag := n.State.EnsureAgent(agentID)
			ag.InstalledAt = time.Now().UTC()
			for _, p := range added {
				n.State.AddAgentPathEntry(agentID, p)
			}
			n.State.AddAgentPathEntry(agentID, binDir)
			if managedNode != "" {
				n.State.AddRuntimeUser("node", agentID)
			}
		} else {
			for _, p := range added {
				n.State.AddPathEntry(p)
			}
			n.State.AddPathEntry(binDir)
		}
		if appHome != "" {
			if err := state.Save(appHome, n.State); err != nil {
				return fmt.Errorf("保存 %s 安装状态失败：%w", label, err)
			}
		}
	}
	return nil
}

// ReconcileManagedInstall idempotently repairs Windows PowerShell/.cmd shims,
// user PATH entries, and state tracking when an already-installed binary resides
// inside this installer's managed prefix directory.
func (n *NpmPackageInstaller) ReconcileManagedInstall(targetOS, detectedBinaryPath string, usingManagedNode bool) (binDir string, reconciled bool, err error) {
	installDir := n.resolvedInstallDir()
	if strings.TrimSpace(installDir) == "" || !isInsideManagedDir(detectedBinaryPath, installDir, targetOS) {
		return "", false, nil
	}
	goos := strings.TrimSpace(targetOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	appHome := strings.TrimSpace(n.AppHome)
	binName := strings.TrimSpace(n.BinaryName)
	binDir = installDir
	if !strings.EqualFold(goos, "windows") {
		binDir = filepath.Join(installDir, "bin")
	} else if binName != "" {
		ps1Shim := filepath.Join(installDir, binName+".ps1")
		if appHome != "" {
			_ = fsutil.RemoveStrictDescendant(appHome, ps1Shim)
		} else {
			_ = fsutil.RemoveAllWithRetry(ps1Shim)
		}
		if managedNode := n.managedNodeDir(); managedNode != "" {
			if err := PinNpmCmdToManagedNode(filepath.Join(installDir, binName+".cmd"), managedNode); err != nil {
				return "", false, &ui.UserError{
					Title: fmt.Sprintf("加固 %s 启动脚本失败", n.DisplayName()),
					Cause: err.Error(),
					Fix:   []string{"请检查安全软件是否锁定了目录：" + installDir},
					Err:   err,
				}
			}
		}
	}

	pathStore := n.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}
	added, addErr := AddUserPathEntries(pathStore, []string{binDir})
	if addErr != nil {
		return "", false, addErr
	}

	if n.State != nil {
		agentID := strings.TrimSpace(n.AgentID)
		if agentID != "" {
			ag := n.State.EnsureAgent(agentID)
			ag.InstallKind = state.InstallKindNpm
			ag.ManagedInstall = true
			ag.InstallDir = installDir
			for _, p := range added {
				n.State.AddAgentPathEntry(agentID, p)
			}
			n.State.AddAgentPathEntry(agentID, binDir)
			if usingManagedNode {
				n.State.AddRuntimeUser("node", agentID)
			}
		} else {
			for _, p := range added {
				n.State.AddPathEntry(p)
			}
			n.State.AddPathEntry(binDir)
		}
		if n.LegacyCompatFields {
			n.State.ManagedNpmDir = installDir
			n.State.ManagedCodex = true
		}
	}
	return binDir, true, nil
}

func isInsideManagedDir(filePath, dirPath, targetOS string) bool {
	if strings.TrimSpace(filePath) == "" || strings.TrimSpace(dirPath) == "" {
		return false
	}
	fp := filepath.Clean(filePath)
	dp := filepath.Clean(dirPath)
	if runtime.GOOS == "windows" || strings.EqualFold(strings.TrimSpace(targetOS), "windows") {
		fp = strings.ToLower(fp)
		dp = strings.ToLower(dp)
	}
	rel, err := filepath.Rel(dp, fp)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Uninstall removes the managed npm install directory strictly within AppHome
// and clears agent install state (INS-P0-1, UCI-8).
func (n *NpmPackageInstaller) Uninstall(_ context.Context) error {
	appHome := strings.TrimSpace(n.AppHome)
	installDir := n.resolvedInstallDir()
	if n.State != nil {
		id := strings.TrimSpace(n.AgentID)
		hasExplicitAgentDir := false
		if id != "" {
			if ag := n.State.Agents[id]; ag != nil && strings.TrimSpace(ag.InstallDir) != "" {
				installDir = strings.TrimSpace(ag.InstallDir)
				hasExplicitAgentDir = true
			}
		}
		if !hasExplicitAgentDir && strings.TrimSpace(n.InstallDir) == "" && strings.TrimSpace(n.State.ManagedNpmDir) != "" &&
			(n.LegacyCompatFields || id == "" || len(n.State.Agents) == 0) {
			installDir = strings.TrimSpace(n.State.ManagedNpmDir)
		}
	}
	if err := fsutil.RemoveStrictDescendant(appHome, installDir); err != nil {
		return fmt.Errorf("删除托管 %s 目录失败：%w", n.DisplayName(), err)
	}
	if n.State != nil {
		if id := strings.TrimSpace(n.AgentID); id != "" {
			if ag := n.State.Agents[id]; ag != nil {
				ag.ManagedInstall = false
				ag.InstallDir = ""
			}
		}
		if n.LegacyCompatFields || (strings.TrimSpace(n.State.ManagedNpmDir) != "" && sameDirPath(normalizeDirPath(installDir), normalizeDirPath(n.State.ManagedNpmDir))) {
			n.State.ManagedCodex = false
			n.State.ManagedNpmDir = ""
		}
	}
	return nil
}

// PinNpmCmdToManagedNode idempotently patches an npm-generated *.cmd shim on Windows
// so that before falling back to bare `node` (which may be shadowed by an older system Node
// in HKLM\Path), it invokes `<managedNodeDir>\node.exe` safely across CP936/CP65001,
// DelayedExpansion (/v:on), special path characters, and poisoned ERRORLEVEL env vars.
func PinNpmCmdToManagedNode(cmdPath, managedNodeDir string) error {
	cmdPath = strings.TrimSpace(cmdPath)
	managedNodeDir = strings.TrimSpace(managedNodeDir)
	if cmdPath == "" || managedNodeDir == "" {
		return nil
	}

	raw, err := os.ReadFile(cmdPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}

	content := string(raw)
	lowerContent := strings.ToLower(content)
	if !strings.Contains(lowerContent, `set "_prog=node"`) &&
		!strings.Contains(content, managedNodeShimMarker) &&
		!strings.Contains(content, managedNodeShimTargetMarker) {
		return nil
	}

	hasDP0 := strings.Contains(lowerContent, "dp0=%~dp0")
	nodeRef := resolveBatchNodeRef(cmdPath, managedNodeDir, hasDP0)

	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	// Strip any previous legacy (V1) or V3 managed-node pin blocks so re-running is strictly
	// byte-idempotent and cleanly upgrades previously pinned shims (UCI-6).
	cleaned := stripManagedNodePinBlocks(lines)

	// Idempotently harden npm boilerplate lines against /v:on (DelayedExpansion), '&', and '^',
	// matching both `SETLOCAL` and `@SETLOCAL` (RT-NEW-10).
	for i, line := range cleaned {
		trimmed := strings.TrimSpace(line)
		prefix := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		switch strings.ToLower(trimmed) {
		case "setlocal":
			cleaned[i] = prefix + "SETLOCAL DISABLEDELAYEDEXPANSION"
		case "@setlocal":
			cleaned[i] = prefix + "@SETLOCAL DISABLEDELAYEDEXPANSION"
		case "set dp0=%~dp0":
			cleaned[i] = prefix + `SET "dp0=%~dp0"`
		case "@set dp0=%~dp0":
			cleaned[i] = prefix + `@SET "dp0=%~dp0"`
		}
	}

	ifExistIdx := findNpmIfExistLine(cleaned)
	launchTail := extractNpmLaunchTail(cleaned)

	var outLines []string
	if ifExistIdx >= 0 && launchTail != "" {
		hasTrailingNL := len(cleaned) > 0 && cleaned[len(cleaned)-1] == ""
		for len(cleaned) > 0 && cleaned[len(cleaned)-1] == "" {
			cleaned = cleaned[:len(cleaned)-1]
		}
		guardLines := []string{
			managedNodeShimMarker,
			fmt.Sprintf(`IF NOT EXIST "%%dp0%%\node.exe" IF EXIST "%s" GOTO ao_managed_node`, nodeRef),
		}
		// Keep the managed-node launch as the final line with NO trailing EXIT /b so cmd.exe
		// propagates exact child exit codes across direct, PS 5.1, CALL, and poisoned ERRORLEVEL.
		targetLines := []string{
			managedNodeShimTargetMarker,
			"GOTO :EOF",
			":ao_managed_node",
			fmt.Sprintf(`"%s"  %s`, nodeRef, launchTail),
		}
		outLines = make([]string, 0, len(cleaned)+len(guardLines)+len(targetLines)+1)
		outLines = append(outLines, cleaned[:ifExistIdx]...)
		outLines = append(outLines, guardLines...)
		outLines = append(outLines, cleaned[ifExistIdx:]...)
		outLines = append(outLines, targetLines...)
		if hasTrailingNL {
			outLines = append(outLines, "")
		}
	} else {
		pinLines := []string{
			managedNodeShimMarker,
			fmt.Sprintf(`IF /I "%%_prog%%"=="node" IF EXIST "%s" SET "_prog=%s"`, nodeRef, nodeRef),
		}
		insertIdx := -1
		for i, line := range cleaned {
			trimmed := strings.TrimSpace(strings.ToLower(line))
			if strings.HasPrefix(trimmed, "endlocal") || strings.HasPrefix(trimmed, "@endlocal") {
				insertIdx = i
				break
			}
		}
		if insertIdx < 0 {
			for i, line := range cleaned {
				if strings.Contains(strings.ToLower(line), `set "_prog=node"`) {
					insertIdx = i + 1
					break
				}
			}
		}
		if insertIdx < 0 {
			return nil
		}
		outLines = make([]string, 0, len(cleaned)+len(pinLines))
		outLines = append(outLines, cleaned[:insertIdx]...)
		outLines = append(outLines, pinLines...)
		outLines = append(outLines, cleaned[insertIdx:]...)
	}

	patched := strings.Join(outLines, "\r\n")
	if patched == content {
		return nil
	}
	return fsutil.AtomicWriteFile(cmdPath, []byte(patched), 0o755)
}

func stripManagedNodePinBlocks(lines []string) []string {
	cleaned := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == managedNodeShimMarker {
			if i+1 < len(lines) {
				nextUpper := strings.ToUpper(lines[i+1])
				if strings.Contains(nextUpper, `IF EXIST "`) &&
					(strings.Contains(nextUpper, `_PROG=`) || strings.Contains(nextUpper, `GOTO AO_MANAGED_NODE`)) {
					i++
				}
			}
			continue
		}
		if trimmed == managedNodeShimTargetMarker {
			i++
			for i < len(lines) {
				t := strings.TrimSpace(strings.ToLower(lines[i]))
				if t == "goto :eof" || strings.HasPrefix(t, "exit /b") {
					i++
					continue
				}
				if t == ":ao_managed_node" {
					i++
					if i < len(lines) {
						i++ // launch line
					}
					if i < len(lines) && strings.HasPrefix(strings.TrimSpace(strings.ToLower(lines[i])), "exit /b") {
						i++
					}
				}
				break
			}
			i--
			continue
		}
		cleaned = append(cleaned, lines[i])
	}
	return cleaned
}

func findNpmIfExistLine(lines []string) int {
	for i, line := range lines {
		trimmed := strings.TrimLeft(strings.TrimSpace(strings.ToLower(line)), "@")
		if strings.HasPrefix(trimmed, "if exist") && strings.Contains(trimmed, `%dp0%\node.exe`) {
			return i
		}
	}
	return -1
}

func extractNpmLaunchTail(lines []string) string {
	const progToken = `"%_prog%"`
	for _, line := range lines {
		lower := strings.ToLower(line)
		trimmed := strings.TrimLeft(strings.TrimSpace(lower), "@")
		if !strings.HasPrefix(trimmed, "endlocal") {
			continue
		}
		idx := strings.Index(lower, progToken)
		if idx < 0 {
			continue
		}
		tail := strings.TrimSpace(line[idx+len(progToken):])
		if tail != "" {
			return tail
		}
	}
	return ""
}

func resolveBatchNodeRef(cmdPath, managedNodeDir string, allowRelativeDP0 bool) string {
	managedNodeExe := joinWindowsNodeExe(managedNodeDir)

	if allowRelativeDP0 {
		cleanCmdDir := normalizeDirPath(filepath.Dir(cmdPath))
		cleanNodeDir := normalizeDirPath(managedNodeDir)
		cmdParent := normalizeDirPath(filepath.Dir(cleanCmdDir))
		nodeParent := normalizeDirPath(filepath.Dir(cleanNodeDir))
		// Allow pure-ASCII relative %dp0% path when cmdDir is either a direct sibling
		// of managedNodeDir (e.g. <appHome>\npm-global) or nested inside <appHome>\agents\...
		// under the same appHome (nodeParent).
		if nodeParent != "" && nodeParent != cleanNodeDir {
			sameSibling := cmdParent != "" && cmdParent != cleanCmdDir && sameDirPath(cmdParent, nodeParent)
			insideSameAppHomeAgents := isDescendantOf(cleanCmdDir, normalizeDirPath(filepath.Join(nodeParent, "agents")))
			if sameSibling || insideSameAppHomeAgents {
				if rel, err := filepath.Rel(cleanCmdDir, managedNodeExe); err == nil && rel != "" && isASCII(rel) {
					rel = strings.ReplaceAll(rel, "/", `\`)
					return "%dp0%" + escapeBatchPercent(rel)
				}
			}
		}
	}

	if !isASCII(managedNodeExe) {
		if shortExe, ok := tryWindowsShortPath(managedNodeExe); ok && shortExe != "" && isASCII(shortExe) {
			return escapeBatchPercent(shortExe)
		}
		if shortDir, ok := tryWindowsShortPath(managedNodeDir); ok && shortDir != "" && isASCII(shortDir) {
			return escapeBatchPercent(joinWindowsNodeExe(shortDir))
		}
	}
	return escapeBatchPercent(managedNodeExe)
}

func isDescendantOf(childDir, parentDir string) bool {
	if childDir == "" || parentDir == "" || sameDirPath(childDir, parentDir) {
		return false
	}
	rel, err := filepath.Rel(parentDir, childDir)
	if err != nil || rel == "" || rel == "." || strings.HasPrefix(rel, "..") {
		return false
	}
	return true
}

func escapeBatchPercent(s string) string {
	return strings.ReplaceAll(s, "%", "%%")
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func joinWindowsNodeExe(managedNodeDir string) string {
	trimmed := strings.TrimSpace(managedNodeDir)
	if strings.Contains(trimmed, `\`) {
		return strings.TrimRight(trimmed, `\`) + `\node.exe`
	}
	return filepath.Join(filepath.Clean(trimmed), "node.exe")
}

// findNpmCommand prefers invoking node.exe directly with npm-cli.js (bypassing cmd.exe,
// avoiding CMD AutoRun hijacks, GBK codepage issues, and special-char escaping bugs),
// falling back to npm.cmd / npm only when npm-cli.js cannot be located.
func (n *NpmPackageInstaller) findNpmCommand() (string, []string, error) {
	lookPath := n.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	managedNode := filepath.Join(n.AppHome, "node")
	if fromState := n.managedNodeDir(); fromState != "" {
		managedNode = fromState
	}

	// 1. Managed portable Node: node.exe + node_modules\npm\bin\npm-cli.js (Windows)
	//    or bin/node + lib/node_modules/npm/bin/npm-cli.js (Unix).
	managedDirect := [][2]string{
		{
			filepath.Join(managedNode, "node.exe"),
			filepath.Join(managedNode, "node_modules", "npm", "bin", "npm-cli.js"),
		},
		{
			filepath.Join(managedNode, "bin", "node"),
			filepath.Join(managedNode, "lib", "node_modules", "npm", "bin", "npm-cli.js"),
		},
	}
	for _, pair := range managedDirect {
		if fileExists(pair[0]) && fileExists(pair[1]) {
			return pair[0], []string{pair[1]}, nil
		}
	}

	// 2. Managed npm wrapper fallback (when AppHome\node exists without npm-cli.js).
	managedFallbacks := []string{
		filepath.Join(managedNode, "npm.cmd"),
		filepath.Join(managedNode, "npm.exe"),
		filepath.Join(managedNode, "npm"),
		filepath.Join(managedNode, "bin", "npm"),
	}
	for _, p := range managedFallbacks {
		if fileExists(p) {
			return p, nil, nil
		}
	}

	// 3. System Node: node.exe / node + sibling npm-cli.js (bypasses cmd.exe).
	if nodePath, err := lookPath("node"); err == nil && nodePath != "" {
		sysNodeDir := filepath.Dir(nodePath)
		npmCliCandidates := []string{
			filepath.Join(sysNodeDir, "node_modules", "npm", "bin", "npm-cli.js"),
			filepath.Join(filepath.Dir(sysNodeDir), "lib", "node_modules", "npm", "bin", "npm-cli.js"),
		}
		for _, cliJS := range npmCliCandidates {
			if fileExists(cliJS) {
				return nodePath, []string{cliJS}, nil
			}
		}
	}

	// 4. Final fallback to npm.cmd / npm on PATH.
	if p, err := lookPath("npm"); err == nil && p != "" {
		return p, nil, nil
	}

	return "", nil, &ui.UserError{
		Title: "未找到可用的 npm 命令",
		Cause: "在托管 Node 目录和系统 PATH 中均未检测到 npm。",
		Fix:   []string{"请先重新运行 agent-onboard install 安装 Node.js 环境。"},
	}
}

func (n *NpmPackageInstaller) resolveInstalledBinary(binDir string) string {
	binName := strings.TrimSpace(n.BinaryName)
	if runtime.GOOS == "windows" {
		for _, name := range []string{binName + ".exe", binName + ".cmd", binName} {
			p := filepath.Join(binDir, name)
			if fileExists(p) {
				return p
			}
		}
		return filepath.Join(binDir, binName+".cmd")
	}
	return filepath.Join(binDir, binName)
}

func sanitizeNpmBaseEnv(base []string) []string {
	scrubbed := cmdutil.ScrubEnvPrefixExcept(base, "npm_config_", "npm_config_cafile", "npm_config_ca")
	return cmdutil.UnsetEnv(scrubbed, "NODE_OPTIONS", "NODE_ENV")
}

func runNpmInstallCommand(ctx context.Context, workDir, name string, args []string, extraEnv []string) (string, error) {
	cmd, err := cmdutil.PrepareCommandWithBaseEnv(ctx, name, args, sanitizeNpmBaseEnv(os.Environ()), extraEnv)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(workDir) != "" {
		cmd.Dir = workDir
	}
	out, err := cmdutil.CombinedOutput(cmd)
	return string(out), err
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// trimTail returns at most maxLen trailing bytes of s aligned on a valid UTF-8
// rune boundary so multi-byte CJK output is never sliced mid-rune (INS-P1-6).
func trimTail(s string, maxLen int) string {
	t := strings.TrimSpace(s)
	if maxLen <= 0 {
		return ""
	}
	if len(t) <= maxLen {
		return t
	}
	idx := len(t) - maxLen
	for idx < len(t) && !utf8.RuneStart(t[idx]) {
		idx++
	}
	return "..." + t[idx:]
}
