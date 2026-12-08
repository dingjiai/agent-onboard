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

	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	managedNodeShimMarker       = "REM agent-onboard:managed-node"
	managedNodeShimTargetMarker = "REM agent-onboard:managed-node-target"
)

// CodexCLIInstaller installs @openai/codex into a user-level npm prefix via domestic/official npm registries.
type CodexCLIInstaller struct {
	AppHome       string
	State         *state.State
	NpmRegistry   string
	NpmRegistries []string
	ProxyConfig   *netutil.ProxyConfig
	PathStore     PathStore
	Runner        CommandRunner
	LookPath      func(file string) (string, error)
}

func (c *CodexCLIInstaller) ID() string          { return "codex-cli" }
func (c *CodexCLIInstaller) DisplayName() string { return "Codex CLI (@openai/codex)" }

func (c *CodexCLIInstaller) resolvedRegistries() []string {
	if explicit := strings.TrimSpace(c.NpmRegistry); explicit != "" {
		return []string{explicit}
	}
	source := DefaultNpmRegistries
	if len(c.NpmRegistries) > 0 {
		source = c.NpmRegistries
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

// Install runs npm install -g @openai/codex with multi-registry failover, isolated npmrc/cache,
// direct node.exe <npm-cli.js> invocation (bypassing cmd.exe), and managed-Node pinning on Windows.
func (c *CodexCLIInstaller) Install(ctx context.Context) error {
	npmGlobalDir := filepath.Join(c.AppHome, "npm-global")
	if err := os.MkdirAll(npmGlobalDir, 0o755); err != nil {
		return fmt.Errorf("创建 Codex 安装目录失败：%w", err)
	}

	cacheDir := filepath.Join(c.AppHome, "cache")
	npmCacheDir := filepath.Join(cacheDir, "npm-cache")
	if err := os.MkdirAll(npmCacheDir, 0o755); err != nil {
		return fmt.Errorf("创建 npm 隔离缓存目录失败：%w", err)
	}
	emptyNpmrc := filepath.Join(cacheDir, "empty.npmrc")
	if _, err := os.Stat(emptyNpmrc); os.IsNotExist(err) {
		if err := os.WriteFile(emptyNpmrc, []byte{}, 0o600); err != nil {
			return fmt.Errorf("创建隔离 npmrc 文件失败：%w", err)
		}
	}

	cmdBin, prefixArgs, err := c.findNpmCommand()
	if err != nil {
		return err
	}

	runner := c.Runner
	if runner == nil {
		runner = DefaultCommandRunner
	}

	var proxyCfg netutil.ProxyConfig
	if c.ProxyConfig != nil {
		proxyCfg = *c.ProxyConfig
	} else {
		proxyCfg = netutil.ResolveProxy(ctx)
	}

	extraEnv := []string{
		"CI=1",
		"FORCE_COLOR=0",
		"npm_config_yes=true",
		"npm_config_update_notifier=false",
		"npm_config_userconfig=" + emptyNpmrc,
		"npm_config_cache=" + npmCacheDir,
	}
	extraEnv = append(extraEnv, proxyCfg.ChildProxyEnv()...)

	registries := c.resolvedRegistries()
	var (
		summaries []string
		rawErrs   []error
		installed bool
	)
	for i, registry := range registries {
		installCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		args := make([]string, 0, len(prefixArgs)+7)
		args = append(args, prefixArgs...)
		args = append(args,
			"install", "-g", CodexNpmPackage,
			"--registry="+registry,
			"--prefix", npmGlobalDir,
			"--no-audit",
			"--no-fund",
		)
		out, runErr := runner(installCtx, cmdBin, args, extraEnv)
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
			Title: "安装 Codex CLI 失败",
			Cause: fmt.Sprintf("尝试 %d 个 npm 镜像源安装 %s 均未成功。", len(summaries), CodexNpmPackage),
			Fix: []string{
				"检查网络是否能访问 npm 镜像：" + strings.Join(registries, " / "),
				"如曾配置过异常代理，尝试关闭系统代理后重新运行。",
				"若输出提示权限/杀毒拦截，可临时放行用户目录：" + npmGlobalDir,
			},
			Err: fmt.Errorf("%s (%w)", strings.Join(summaries, "; "), errors.Join(rawErrs...)),
		}
	}

	binDir := npmGlobalDir
	if runtime.GOOS != "windows" {
		binDir = filepath.Join(npmGlobalDir, "bin")
	} else {
		// Remove npm's codex.ps1 shim so fresh Windows PowerShell (default Restricted policy)
		// invokes codex.cmd seamlessly without requiring Set-ExecutionPolicy or admin rights.
		_ = state.RemoveAllWithRetry(filepath.Join(npmGlobalDir, "codex.ps1"))
		if c.State != nil && strings.TrimSpace(c.State.ManagedNodeDir) != "" {
			if err := PinCodexCmdToManagedNode(filepath.Join(npmGlobalDir, "codex.cmd"), c.State.ManagedNodeDir); err != nil {
				return &ui.UserError{
					Title: "加固 Codex CLI 启动脚本失败",
					Cause: err.Error(),
					Fix:   []string{"请检查安全软件是否锁定了目录：" + npmGlobalDir},
					Err:   err,
				}
			}
		}
	}

	pathStore := c.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}
	added, err := AddUserPathEntries(pathStore, []string{binDir})
	if err != nil {
		return &ui.UserError{
			Title: "将 Codex CLI 加入用户 PATH 失败",
			Cause: err.Error(),
			Fix:   []string{"请手动将目录加入当前用户 PATH：" + binDir},
			Err:   err,
		}
	}

	codexBin := c.resolveInstalledCodex(binDir)
	verCtx, verCancel := context.WithTimeout(ctx, 15*time.Second)
	defer verCancel()
	verOut, verErr := runner(verCtx, codexBin, []string{"--version"}, nil)
	if verErr != nil {
		return &ui.UserError{
			Title: "Codex CLI 安装后验证失败",
			Cause: fmt.Sprintf("执行 %s --version 失败：%v（%s）", codexBin, verErr, strings.TrimSpace(verOut)),
			Fix:   []string{"请尝试重新打开一个终端窗口后输入 codex --version 检查。"},
			Err:   verErr,
		}
	}

	if c.State != nil {
		c.State.ManagedNpmDir = npmGlobalDir
		c.State.ManagedCodex = true
		for _, p := range added {
			c.State.AddPathEntry(p)
		}
		c.State.AddPathEntry(binDir)
	}
	return nil
}

// PinCodexCmdToManagedNode idempotently patches npm's generated codex.cmd shim on Windows
// so that before falling back to bare `node` (which may be shadowed by an older system Node
// in HKLM\Path), it invokes `<managedNodeDir>\node.exe` safely across CP936/CP65001,
// DelayedExpansion (/v:on), special path characters, and poisoned ERRORLEVEL env vars.
func PinCodexCmdToManagedNode(cmdPath, managedNodeDir string) error {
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

	// Strip any previous legacy or V3 managed-node pin blocks so re-running is strictly
	// byte-idempotent and cleanly upgrades previously pinned shims.
	cleaned := stripManagedNodePinBlocks(lines)

	// Idempotently harden npm boilerplate lines against /v:on (DelayedExpansion), '&', and '^'.
	for i, line := range cleaned {
		trimmed := strings.TrimSpace(line)
		switch strings.ToLower(trimmed) {
		case "setlocal":
			prefix := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			cleaned[i] = prefix + "SETLOCAL DISABLEDELAYEDEXPANSION"
		case "set dp0=%~dp0":
			prefix := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			cleaned[i] = prefix + `SET "dp0=%~dp0"`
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
			if strings.HasPrefix(trimmed, "endlocal") {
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
	return state.AtomicWriteFile(cmdPath, []byte(patched), 0o755)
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
		trimmed := strings.TrimSpace(strings.ToLower(line))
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
		if !strings.HasPrefix(strings.TrimSpace(lower), "endlocal") {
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
		if cmdParent != "" && cmdParent != cleanCmdDir && nodeParent != cleanNodeDir && sameDirPath(cmdParent, nodeParent) {
			if rel, err := filepath.Rel(cleanCmdDir, managedNodeExe); err == nil && rel != "" && isASCII(rel) {
				rel = strings.ReplaceAll(rel, "/", `\`)
				return "%dp0%" + escapeBatchPercent(rel)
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

// Uninstall removes the managed npm-global directory if Codex CLI was installed by agent-onboard.
func (c *CodexCLIInstaller) Uninstall(_ context.Context) error {
	npmDir := filepath.Join(c.AppHome, "npm-global")
	if c.State != nil && c.State.ManagedNpmDir != "" {
		npmDir = c.State.ManagedNpmDir
	}
	if err := state.RemoveAllWithRetry(npmDir); err != nil {
		return fmt.Errorf("删除托管 Codex CLI 目录失败：%w", err)
	}
	if c.State != nil {
		c.State.ManagedCodex = false
		c.State.ManagedNpmDir = ""
	}
	return nil
}

// findNpmCommand prefers invoking node.exe directly with npm-cli.js (bypassing cmd.exe,
// avoiding CMD AutoRun hijacks, GBK codepage issues, and special-char escaping bugs),
// falling back to npm.cmd / npm only when npm-cli.js cannot be located.
func (c *CodexCLIInstaller) findNpmCommand() (string, []string, error) {
	lookPath := c.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	managedNode := filepath.Join(c.AppHome, "node")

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

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func (c *CodexCLIInstaller) resolveInstalledCodex(binDir string) string {
	if runtime.GOOS == "windows" {
		for _, name := range []string{"codex.exe", "codex.cmd", "codex"} {
			p := filepath.Join(binDir, name)
			if fileExists(p) {
				return p
			}
		}
		return filepath.Join(binDir, "codex.cmd")
	}
	return filepath.Join(binDir, "codex")
}

// CodexAppManualGuide returns clear Chinese installation instructions for Codex App on Windows
// since v1 detects and shares config with Codex App without auto-downloading it.
func CodexAppManualGuide() []string {
	return []string{
		"如果你更习惯图形界面，可随时安装 Windows 版 Codex / ChatGPT 桌面端：",
		"  • 方式一：打开系统自带的 Microsoft Store，搜索 ChatGPT / Codex（商店产品 ID：9PLM9XGG6VKS）并安装。",
		"  • 方式二：在管理员 PowerShell 中运行 winget install --id 9PLM9XGG6VKS -s msstore，或访问 https://chatgpt.com/download。",
		"  • 安装并启动后，它将自动共用本次写好的 Codex 配置（~/.codex），无需重复填写 Key。",
	}
}

func trimTail(s string, maxLen int) string {
	t := strings.TrimSpace(s)
	if len(t) <= maxLen {
		return t
	}
	return "..." + t[len(t)-maxLen:]
}
