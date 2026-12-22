package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	minSupportedNodeMajor = 18
	maxNodeIndexTextBytes = 8 << 20
)

// fetchTextRetryDelay controls retry backoff in fetchText; exposed for fast tests.
var fetchTextRetryDelay = time.Second

// nodeVersionProbeTimeout bounds post-extract `node.exe -v` self-test execution;
// exposed for deterministic unit tests.
var nodeVersionProbeTimeout = 10 * time.Second

// replaceNodeDirFn swaps node.staging into runtimeDir; exposed for deterministic unit tests.
var replaceNodeDirFn = replaceDirectoryAtomically

// NodeInstaller installs portable Node.js LTS from domestic/official mirrors into user space.
type NodeInstaller struct {
	AppHome        string
	State          *state.State
	MirrorBaseURL  string
	Mirrors        []string
	HTTPClient     *http.Client
	ProxyConfig    *netutil.ProxyConfig
	PathStore      PathStore
	Runner         CommandRunner
	TargetOS       string
	TargetArch     string
	RequiredEngine string
	Progress       download.ProgressFunc
}

type nodeIndexEntry struct {
	Version string          `json:"version"`
	LTS     json.RawMessage `json:"lts"`
	Files   []string        `json:"files"`
}

func (e nodeIndexEntry) isLTS() bool {
	s := strings.TrimSpace(string(e.LTS))
	return s != "" && s != "false" && s != "null"
}

func (e nodeIndexEntry) hasFile(tag string) bool {
	if tag == "" {
		return true
	}
	for _, f := range e.Files {
		if f == tag {
			return true
		}
	}
	return false
}

type nodeArchiveSpec struct {
	goos       string
	archTag    string
	fileTag    string
	archiveOS  string
	archiveExt string
}

// NodeBinDir returns the directory containing the node executable inside a managed runtimeDir.
func NodeBinDir(runtimeDir, targetOS string) string {
	dir := strings.TrimSpace(runtimeDir)
	if dir == "" {
		return ""
	}
	goos := strings.TrimSpace(targetOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	if strings.EqualFold(goos, "windows") {
		return filepath.Clean(dir)
	}
	return filepath.Join(filepath.Clean(dir), "bin")
}

// NodeBinaryPath returns the full path to the managed node executable inside runtimeDir.
func NodeBinaryPath(runtimeDir, targetOS string) string {
	binDir := NodeBinDir(runtimeDir, targetOS)
	if binDir == "" {
		return ""
	}
	goos := strings.TrimSpace(targetOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	if strings.EqualFold(goos, "windows") {
		return filepath.Join(binDir, "node.exe")
	}
	return filepath.Join(binDir, "node")
}

func resolveNodeArchiveSpec(targetOS, targetArch string) (nodeArchiveSpec, error) {
	goos := strings.ToLower(strings.TrimSpace(targetOS))
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := strings.ToLower(strings.TrimSpace(targetArch))
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	if goarch != "amd64" && goarch != "arm64" {
		return nodeArchiveSpec{}, &ui.UserError{
			Title:    i18n.T("不支持的 CPU 架构", "Unsupported CPU architecture"),
			Cause:    i18n.Tf("当前架构 %s 不受便携 Node.js 支持。", "Architecture %s is not supported for Portable Node.js.", goarch),
			Fix:      []string{i18n.T("请使用 64 位系统（x64 或 arm64）。", "Please use a 64-bit OS (x64 or arm64).")},
			ExitCode: ui.ExitEnvBlocked,
		}
	}
	archTag := "x64"
	if goarch == "arm64" {
		archTag = "arm64"
	}
	switch goos {
	case "windows":
		return nodeArchiveSpec{goos: "windows", archTag: archTag, fileTag: "win-" + archTag + "-zip", archiveOS: "win", archiveExt: ".zip"}, nil
	case "darwin":
		return nodeArchiveSpec{goos: "darwin", archTag: archTag, fileTag: "osx-" + archTag + "-tar", archiveOS: "darwin", archiveExt: ".tar.gz"}, nil
	case "linux":
		return nodeArchiveSpec{goos: "linux", archTag: archTag, fileTag: "linux-" + archTag, archiveOS: "linux", archiveExt: ".tar.gz"}, nil
	default:
		return nodeArchiveSpec{}, &ui.UserError{
			Title: i18n.T("当前平台不支持自动托管便携 Node.js", "Managed Portable Node.js is not supported on this platform"),
			Cause: i18n.Tf("便携 Node.js 自动托管支持 Windows / macOS / Linux（64 位）；当前平台为 %s/%s。", "Managed Portable Node.js supports 64-bit Windows / macOS / Linux; current platform is %s/%s.", goos, goarch),
			Fix:   []string{i18n.T("请先在本机通过包管理器或 Node 官网安装 Node.js 18+ 后重新运行。", "Please install Node.js 18+ via your package manager or the official Node.js website, then run again.")},
		}
	}
}

func nodeIndexProbeURL(base string) string {
	return strings.TrimRight(base, "/") + "/index.json"
}

// FetchLatestNodeLTSVersion queries Node.js /index.json across mirrors in priority order
// and returns the normalized latest LTS version (without leading "v").
func FetchLatestNodeLTSVersion(ctx context.Context, client *http.Client, explicitBase string, mirrors []string, targetOS, targetArch string) (string, error) {
	fileTag := ""
	if spec, err := resolveNodeArchiveSpec(targetOS, targetArch); err == nil {
		fileTag = spec.fileTag
	}
	resolved := resolveMirrors(explicitBase, mirrors, DefaultNodeMirrors, DefaultNodeMirrorBase)
	if strings.TrimSpace(explicitBase) == "" && len(resolved) > 1 {
		proxyCfg := netutil.ResolveProxy(ctx)
		if client == nil {
			client = netutil.NewHTTPClient(0, proxyCfg)
			defer client.CloseIdleConnections()
		}
		resolved = netutil.RankMirrors(ctx, client, resolved, nodeIndexProbeURL, netutil.RankOptions{
			CacheKey: proxyCfg.CacheKey(),
		})
	}
	var lastErr error
	for _, m := range resolved {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		ver, err := fetchLatestNodeLTS(ctx, client, m, fileTag)
		if err == nil && strings.TrimSpace(ver) != "" {
			return strings.TrimLeft(strings.TrimSpace(ver), "vV"), nil
		}
		lastErr = err
	}
	return "", lastErr
}

// Install downloads, verifies SHA-256, extracts portable Node LTS into <AppHome>/runtimes/node,
// updates user PATH, and verifies node -v.
func (n *NodeInstaller) Install(ctx context.Context) error {
	spec, err := resolveNodeArchiveSpec(n.TargetOS, n.TargetArch)
	if err != nil {
		return err
	}

	paths, err := resolveManagedRuntimePaths(n.AppHome, "node", "Node.js")
	if err != nil {
		return err
	}

	var proxyCfg netutil.ProxyConfig
	if n.ProxyConfig != nil {
		proxyCfg = *n.ProxyConfig
	} else {
		proxyCfg = netutil.ResolveProxy(ctx)
	}
	client := n.HTTPClient
	if client == nil {
		client = netutil.NewHTTPClient(0, proxyCfg)
		defer client.CloseIdleConnections()
	}

	mirrors := resolveMirrors(n.MirrorBaseURL, n.Mirrors, DefaultNodeMirrors, DefaultNodeMirrorBase)
	if strings.TrimSpace(n.MirrorBaseURL) == "" && len(n.Mirrors) == 0 && len(mirrors) > 1 {
		mirrors = netutil.RankMirrors(ctx, client, mirrors, nodeIndexProbeURL, netutil.RankOptions{CacheKey: proxyCfg.CacheKey()})
	}
	archivePath, err := n.downloadPortableNodeArchive(ctx, client, mirrors, spec, paths.cacheDir)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(paths.runtimeDir), 0o755); err != nil {
		return fmt.Errorf(i18n.T("创建运行时根目录失败：%w", "failed to create runtime root directory: %w"), err)
	}

	_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
	var extractErr error
	if spec.archiveExt == ".tar.gz" {
		extractErr = download.ExtractTarGz(archivePath, paths.stageDir, true)
	} else {
		extractErr = download.ExtractZip(archivePath, paths.stageDir, true)
	}
	if extractErr != nil {
		_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
		return &ui.UserError{
			Title: i18n.T("解压 Node.js 压缩包失败", "Failed to extract Node.js archive"),
			Cause: extractErr.Error(),
			Fix:   []string{i18n.T("请检查磁盘空间是否充足，或关闭可能占用该目录的杀毒软件后重试。", "Check that you have enough disk space, or temporarily disable antivirus software locking this directory and retry.")},
			Err:   extractErr,
		}
	}

	if spec.goos == "windows" {
		// Remove PowerShell .ps1 shims in stageDir so default Restricted ExecutionPolicy on fresh Windows
		// cleanly falls through to npm.cmd / npx.cmd without red security errors.
		for _, shim := range []string{"npm.ps1", "npx.ps1", "corepack.ps1"} {
			_ = fsutil.RemoveStrictDescendant(paths.appHome, filepath.Join(paths.stageDir, shim))
		}
	}

	// Verify node binary in stageDir with a bounded timeout BEFORE swapping into nodeDir or mutating user PATH.
	stageNodeExe := NodeBinaryPath(paths.stageDir, spec.goos)
	out, err := runBoundedVersionProbe(ctx, n.Runner, nodeVersionProbeTimeout, stageNodeExe, []string{"-v"}, []string{"NODE_OPTIONS="})
	if err != nil {
		_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
		trimmedOut := strings.TrimSpace(out)
		return &ui.UserError{
			Title: i18n.T("Node.js 安装后自检未通过", "Node.js post-install self-check failed"),
			Cause: i18n.Tf("执行 %s -v 失败：%v（%s）", "Failed to run %s -v: %v (%s)", stageNodeExe, err, trimmedOut),
			Fix:   nodeSelfCheckFixHints(spec.goos, trimmedOut),
			Err:   err,
		}
	}

	_, statErr := os.Stat(paths.runtimeDir)
	hadExisting := statErr == nil
	if err := replaceNodeDirFn(paths.stageDir, paths.runtimeDir, fsutil.RenameDirWithRetry); err != nil {
		_ = fsutil.RemoveStrictDescendant(paths.appHome, archivePath)
		low := strings.ToLower(err.Error())
		if runtime.GOOS == "windows" && (errors.Is(err, os.ErrPermission) || strings.Contains(low, "access is denied") || strings.Contains(low, "being used by another process")) {
			title := i18n.T("安装托管 Node.js 失败：文件正被占用", "Failed to install managed Node.js: files are in use")
			if hadExisting {
				title = i18n.T("更新托管 Node.js 失败：文件正被占用", "Failed to update managed Node.js: files are in use")
			}
			return &ui.UserError{
				Title: title,
				Cause: i18n.Tf("替换 %s 时被系统拒绝访问（%v），通常是因为有终端正在运行 Node.js / Claude Code / Codex，或杀毒软件正在扫描该目录。", "Access denied while replacing %s (%v), usually because another terminal is running Node.js / Claude Code / Codex or antivirus software is scanning this directory.", paths.runtimeDir, err),
				Fix: []string{
					i18n.T("请先关闭正在运行 Claude Code、Codex 或 node.exe 的终端窗口（或待杀毒软件扫描完成/临时放行该目录），然后重试。", "Close any terminal running Claude Code, Codex, or node.exe (or wait for antivirus scanning to finish / allow this directory), then try again."),
				},
				Err: err,
			}
		}
		return fmt.Errorf(i18n.T("部署 Node.js 目录失败：%w", "failed to deploy Node.js directory: %w"), err)
	}
	_ = fsutil.RemoveStrictDescendant(paths.appHome, archivePath)

	return FinalizeManagedNode(paths.appHome, paths.runtimeDir, spec.goos, strings.TrimSpace(out), n.State, n.PathStore)
}

// FinalizeManagedNode idempotently rebinds Windows managed npm shims, promotes managed Node on user PATH, and saves state.json.
func FinalizeManagedNode(appHome, runtimeDir, targetOS, version string, st *state.State, pathStore PathStore) error {
	var rebindErr error
	if strings.EqualFold(strings.TrimSpace(targetOS), "windows") {
		rebindErr = RebindAllManagedNpmShims(appHome, runtimeDir)
	}
	regErr := recordRuntimeInstallAndPath(runtimeRegistration{
		AppHome:     appHome,
		RuntimeID:   "node",
		InstallKind: state.InstallKindPortableZip,
		Label:       "Node.js",
		InstallDir:  runtimeDir,
		PathDir:     NodeBinDir(runtimeDir, targetOS),
		Version:     strings.TrimSpace(version),
		State:       st,
		PathStore:   pathStore,
	})
	if rebindErr != nil {
		if regErr != nil {
			return fmt.Errorf(i18n.T("Node.js 目录已更新，但重绑托管 CLI 启动脚本与保存记录均失败：%w", "Node.js directory updated, but rebinding managed CLI shims and saving state/PATH both failed: %w"), errors.Join(rebindErr, regErr))
		}
		return &ui.UserError{
			Title: i18n.T("Node.js 已更新，但重绑托管 CLI 启动脚本失败", "Node.js updated, but rebinding managed CLI shims failed"),
			Cause: i18n.Tf("新的 Node.js 与托管记录已保存，但刷新部分托管 CLI .cmd 启动脚本失败（%v）。", "The new Node.js and managed state were saved, but refreshing one or more managed CLI .cmd shims failed (%v).", rebindErr),
			Fix:   []string{i18n.T("请关闭占用终端或暂时放行杀毒扫描后重试，以重新绑定托管 CLI 启动脚本。", "Close terminals locking the CLI shims or wait for antivirus scanning to finish, then retry.")},
			Err:   rebindErr,
		}
	}
	return regErr
}

func (n *NodeInstaller) downloadPortableNodeArchive(
	ctx context.Context,
	client *http.Client,
	mirrors []string,
	spec nodeArchiveSpec,
	cacheDir string,
) (string, error) {
	var (
		summaries []string
		rawErrs   []error
		lastErr   error
	)

	for i, mirror := range mirrors {
		archivePath, err := n.downloadFromSingleMirror(ctx, client, mirror, spec, cacheDir)
		if err == nil {
			return archivePath, nil
		}
		lastErr = err
		summaries = append(summaries, fmt.Sprintf("[%d] %s: %v", i+1, mirror, err))
		rawErrs = append(rawErrs, fmt.Errorf("%s: %w", mirror, err))
		if ctx.Err() != nil {
			break
		}
	}

	if len(mirrors) == 1 && lastErr != nil {
		return "", lastErr
	}
	return "", &ui.UserError{
		Title: i18n.T("从所有镜像源下载 Node.js 均失败", "Failed to download Node.js from all mirrors"),
		Cause: i18n.Tf("已依次尝试 %d 个 Node.js 镜像源均未成功。", "Tried %d Node.js mirrors in order without success.", len(summaries)),
		Fix: []string{
			i18n.T("请检查本机网络连接是否通畅，或稍后重试。", "Check your network connection and retry later."),
			i18n.T("如处于企业代理/防火墙环境，请确认系统代理配置正确，或手动安装 Node.js 18+ LTS 后重试。", "If behind a corporate proxy or firewall, verify system proxy settings or install Node.js 18+ LTS manually and retry."),
		},
		Err: fmt.Errorf("%s (%w)", strings.Join(summaries, "; "), errors.Join(rawErrs...)),
	}
}

func (n *NodeInstaller) downloadFromSingleMirror(
	ctx context.Context,
	client *http.Client,
	mirror string,
	spec nodeArchiveSpec,
	cacheDir string,
) (string, error) {
	ver, err := fetchLatestNodeVersion(ctx, client, mirror, spec.fileTag, n.RequiredEngine)
	if err != nil {
		return "", err
	}

	archiveName := fmt.Sprintf("node-%s-%s-%s%s", ver, spec.archiveOS, spec.archTag, spec.archiveExt)
	shasumsURL := fmt.Sprintf("%s/%s/SHASUMS256.txt", mirror, ver)
	archiveURL := fmt.Sprintf("%s/%s/%s", mirror, ver, archiveName)

	shasumsText, err := fetchText(ctx, client, shasumsURL)
	if err != nil {
		return "", &ui.UserError{
			Title: i18n.T("获取 Node.js 校验清单失败", "Failed to fetch Node.js checksum manifest"),
			Cause: i18n.Tf("请求 %s 失败：%v", "Request to %s failed: %v", shasumsURL, err),
			Fix:   []string{i18n.T("请检查网络连接是否通畅后重试。", "Check your network connection and retry.")},
			Err:   err,
		}
	}
	expectedHash, err := download.ParseSHASUMS256(shasumsText, archiveName)
	if err != nil {
		return "", &ui.UserError{
			Title: i18n.T("解析 Node.js SHA-256 校验清单失败", "Failed to parse Node.js SHA-256 checksum manifest"),
			Cause: err.Error(),
			Fix:   []string{i18n.T("镜像源索引可能正在同步，请稍后重试。", "The mirror index may be syncing; please retry later.")},
			Err:   err,
		}
	}

	zipPath := filepath.Join(cacheDir, archiveName)
	if err := download.FetchFile(ctx, download.Options{
		URL:            archiveURL,
		DestPath:       zipPath,
		ExpectedSHA256: expectedHash,
		HTTPClient:     client,
		Progress:       n.Progress,
	}); err != nil {
		_ = fsutil.RemoveAllWithRetry(zipPath + ".part")
		return "", err
	}
	return zipPath, nil
}

func parseNodeVersionTriplet(ver string) (catalog.SemVer, bool) {
	if !strings.HasPrefix(ver, "v") {
		return catalog.SemVer{}, false
	}
	sv, err := catalog.ParseSemVer(ver)
	if err != nil || !sv.IsStable() || sv.Build != "" {
		return catalog.SemVer{}, false
	}
	return sv, true
}

func fetchLatestNodeLTS(ctx context.Context, client *http.Client, mirrorBase, requiredFileTag string) (string, error) {
	return fetchLatestNodeVersion(ctx, client, mirrorBase, requiredFileTag, "")
}

func fetchLatestNodeVersion(ctx context.Context, client *http.Client, mirrorBase, requiredFileTag, requiredEngine string) (string, error) {
	indexURL := mirrorBase + "/index.json"
	text, err := fetchText(ctx, client, indexURL)
	if err != nil {
		return "", &ui.UserError{
			Title: i18n.T("无法获取软件源的 Node.js 版本目录", "Unable to fetch Node.js version index from mirror"),
			Cause: i18n.Tf("请求 %s 失败：%v", "Request to %s failed: %v", indexURL, err),
			Fix:   []string{i18n.T("检查本机网络是否通畅，或稍后重试。", "Check your network connection and retry later.")},
			Err:   err,
		}
	}
	var entries []nodeIndexEntry
	if err := json.Unmarshal([]byte(strings.TrimPrefix(text, "\xef\xbb\xbf")), &entries); err != nil {
		return "", fmt.Errorf(i18n.T("解析 Node.js 版本索引失败：%w", "failed to parse Node.js version index: %w"), err)
	}

	engineExpr := strings.TrimSpace(requiredEngine)
	filterByEngine := isValidNodeEngineExpr(engineExpr)

	var (
		bestLTS       catalog.SemVer
		bestLTSRaw    string
		bestStable    catalog.SemVer
		bestStableRaw string
	)
	for _, entry := range entries {
		if !entry.hasFile(requiredFileTag) {
			continue
		}
		ver := strings.TrimSpace(entry.Version)
		if entry.isLTS() {
			parsed, ok := parseNodeVersionTriplet(ver)
			if !ok {
				return "", fmt.Errorf(i18n.T("镜像源返回了非法的 Node.js 版本号：%q", "mirror returned invalid Node.js version: %q"), entry.Version)
			}
			if parsed.Major < minSupportedNodeMajor {
				continue
			}
			if filterByEngine {
				if matched, _ := MatchesNodeEngine(engineExpr, ver); !matched {
					continue
				}
			}
			if bestLTSRaw == "" || parsed.Compare(bestLTS) > 0 {
				bestLTS = parsed
				bestLTSRaw = ver
			}
		} else if filterByEngine {
			parsed, ok := parseNodeVersionTriplet(ver)
			if !ok || parsed.Major < minSupportedNodeMajor {
				continue
			}
			if matched, _ := MatchesNodeEngine(engineExpr, ver); !matched {
				continue
			}
			if bestStableRaw == "" || parsed.Compare(bestStable) > 0 {
				bestStable = parsed
				bestStableRaw = ver
			}
		}
	}
	if bestLTSRaw != "" {
		return bestLTSRaw, nil
	}
	if filterByEngine && bestStableRaw != "" {
		return bestStableRaw, nil
	}
	if filterByEngine {
		return "", &ui.UserError{
			Title: i18n.T("未在镜像源找到满足版本要求的 Node.js 便携包", "No portable Node.js package on mirror satisfies the version requirement"),
			Cause: i18n.Tf("索引 %s 中未找到包含 %s 且满足 Node.js %s 约束的版本。", "Index %s has no matching %s package satisfying Node.js %s.", indexURL, requiredFileTag, engineExpr),
			Fix:   []string{i18n.T("请稍后重试，或手动从 https://nodejs.org 下载满足版本要求的 Node.js 后再运行本工具。", "Please retry later, or manually download a compatible Node.js version from https://nodejs.org and retry.")},
		}
	}
	return "", &ui.UserError{
		Title: i18n.T("未在镜像源找到匹配的 Node.js LTS 便携包", "No matching portable Node.js LTS package found on mirror"),
		Cause: i18n.Tf("索引 %s 中未找到包含 %s 的 Node.js %d+ LTS 版本。", "Index %s has no matching %s package for Node.js %d+ LTS.", indexURL, requiredFileTag, minSupportedNodeMajor),
		Fix:   []string{i18n.T("请稍后重试，或手动从 https://nodejs.org 下载 Node.js LTS 后再运行本工具。", "Please retry later, or manually download Node.js LTS from https://nodejs.org and run this tool again.")},
	}
}

func fetchText(ctx context.Context, client *http.Client, targetURL string) (string, error) {
	body, err := download.FetchBytesFromMirrors(ctx, []string{targetURL}, download.FetchBytesOptions{
		Client:         client,
		MaxBytes:       maxNodeIndexTextBytes,
		Timeout:        15 * time.Second,
		MaxAttempts:    3,
		RetryBaseDelay: fetchTextRetryDelay,
	})
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func nodeSelfCheckFixHints(goos, stderrOut string) []string {
	low := strings.ToLower(stderrOut)
	if goos == "linux" && strings.Contains(low, "libatomic.so") {
		return []string{
			i18n.T(
				"极简 Linux 系统缺少 Node.js 所需的共享库 libatomic.so.1，请先安装对应系统包后重试（Debian/Ubuntu：sudo apt-get install -y libatomic1；RHEL/Fedora：sudo dnf install -y libatomic；Alpine：apk add libatomic）。",
				"This minimal Linux system is missing libatomic.so.1 required by Node.js. Install it first and retry (Debian/Ubuntu: sudo apt-get install -y libatomic1; RHEL/Fedora: sudo dnf install -y libatomic; Alpine: apk add libatomic).",
			),
		}
	}
	if goos == "linux" && strings.Contains(low, "error while loading shared libraries") {
		return []string{
			i18n.T(
				"当前 Linux 系统缺少 Node.js 所需的动态共享库，请按上方报错安装对应的系统运行库包后重试。",
				"This Linux system is missing a shared library required by Node.js. Install the missing system runtime package shown above and retry.",
			),
		}
	}
	return []string{i18n.T("请检查是否有安全软件拦截了新解压的 Node.js 可执行文件。", "Check whether security software blocked the newly extracted Node.js binary.")}
}
