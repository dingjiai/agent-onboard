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

	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/selfupdate"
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

// NodeInstaller installs portable Node.js LTS from domestic/official mirrors into user space.
type NodeInstaller struct {
	AppHome        string
	State          *state.State
	UsedByAgent    string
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

// FetchLatestNodeLTSVersion queries Node.js /index.json across mirrors in priority order
// and returns the normalized latest LTS version (without leading "v").
func FetchLatestNodeLTSVersion(ctx context.Context, client *http.Client, explicitBase string, mirrors []string, targetOS, targetArch string) (string, error) {
	fileTag := ""
	if strings.EqualFold(strings.TrimSpace(targetOS), "windows") {
		archTag := "x64"
		if strings.EqualFold(strings.TrimSpace(targetArch), "arm64") {
			archTag = "arm64"
		}
		fileTag = "win-" + archTag + "-zip"
	}
	var lastErr error
	for _, m := range resolveMirrors(explicitBase, mirrors, DefaultNodeMirrors, DefaultNodeMirrorBase) {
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
	goarch, err := validateWindowsArch(
		n.TargetOS,
		n.TargetArch,
		i18n.T("便携 Node.js", "Portable Node.js"),
		i18n.T("请先在本机通过包管理器或 Node 官网安装 Node.js 18+ 后重新运行。", "Please install Node.js 18+ via your package manager or the official Node.js website, then run again."),
	)
	if err != nil {
		return err
	}
	archTag := "x64"
	if goarch == "arm64" {
		archTag = "arm64"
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
		mirrors = netutil.RankMirrors(ctx, client, mirrors, func(base string) string {
			return strings.TrimRight(base, "/") + "/index.json"
		}, netutil.RankOptions{CacheKey: proxyCfg.CacheKey()})
	}
	zipPath, err := n.downloadPortableNodeArchive(ctx, client, mirrors, archTag, paths.cacheDir)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(paths.runtimeDir), 0o755); err != nil {
		return fmt.Errorf(i18n.T("创建运行时根目录失败：%w", "failed to create runtime root directory: %w"), err)
	}

	_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
	if err := download.ExtractZip(zipPath, paths.stageDir, true); err != nil {
		_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
		return &ui.UserError{
			Title: i18n.T("解压 Node.js 压缩包失败", "Failed to extract Node.js archive"),
			Cause: err.Error(),
			Fix:   []string{i18n.T("请检查磁盘空间是否充足，或关闭可能占用该目录的杀毒软件后重试。", "Check that you have enough disk space, or temporarily disable antivirus software locking this directory and retry.")},
			Err:   err,
		}
	}

	// Remove PowerShell .ps1 shims in stageDir so default Restricted ExecutionPolicy on fresh Windows
	// cleanly falls through to npm.cmd / npx.cmd without red security errors.
	for _, shim := range []string{"npm.ps1", "npx.ps1", "corepack.ps1"} {
		_ = fsutil.RemoveStrictDescendant(paths.appHome, filepath.Join(paths.stageDir, shim))
	}

	// Verify node.exe in stageDir with a bounded timeout BEFORE swapping into nodeDir or mutating user PATH.
	stageNodeExe := filepath.Join(paths.stageDir, "node.exe")
	out, err := runBoundedVersionProbe(ctx, n.Runner, nodeVersionProbeTimeout, stageNodeExe, []string{"-v"}, []string{"NODE_OPTIONS="})
	if err != nil {
		_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
		return &ui.UserError{
			Title: i18n.T("Node.js 安装后自检未通过", "Node.js post-install self-check failed"),
			Cause: i18n.Tf("执行 %s -v 失败：%v（%s）", "Failed to run %s -v: %v (%s)", stageNodeExe, err, strings.TrimSpace(out)),
			Fix:   []string{i18n.T("请检查是否有安全软件拦截了新解压的 node.exe。", "Check whether security software blocked the newly extracted node.exe.")},
			Err:   err,
		}
	}

	if err := replaceDirectoryAtomically(paths.stageDir, paths.runtimeDir, fsutil.RenameWithRetry); err != nil {
		low := strings.ToLower(err.Error())
		if runtime.GOOS == "windows" && (errors.Is(err, os.ErrPermission) || strings.Contains(low, "access is denied") || strings.Contains(low, "being used by another process")) {
			return &ui.UserError{
				Title: i18n.T("更新托管 Node.js 失败：文件正被占用", "Failed to update managed Node.js: files are in use"),
				Cause: i18n.Tf("替换 %s 时被系统拒绝访问（%v），通常是因为有终端正在运行 Node.js / Claude Code / Codex。", "Access denied while replacing %s (%v), usually because another terminal is running Node.js / Claude Code / Codex.", paths.runtimeDir, err),
				Fix: []string{
					i18n.T("请先关闭正在运行 Claude Code、Codex 或 node.exe 的终端窗口，然后重试。", "Close any terminal running Claude Code, Codex, or node.exe, then try again."),
				},
				Err: err,
			}
		}
		return fmt.Errorf(i18n.T("部署 Node.js 目录失败：%w", "failed to deploy Node.js directory: %w"), err)
	}
	_ = fsutil.RemoveStrictDescendant(paths.appHome, zipPath)

	if err := RebindAllManagedNpmShims(paths.appHome, paths.runtimeDir); err != nil {
		return fmt.Errorf(i18n.T("重绑托管 CLI 启动脚本失败：%w", "failed to rebind managed CLI shims: %w"), err)
	}

	return recordRuntimeInstallAndPath(runtimeRegistration{
		AppHome:     paths.appHome,
		RuntimeID:   "node",
		InstallKind: state.InstallKindPortableZip,
		Label:       "Node.js",
		InstallDir:  paths.runtimeDir,
		PathDir:     paths.runtimeDir,
		Version:     strings.TrimSpace(out),
		State:       n.State,
		PathStore:   n.PathStore,
	})
}

func (n *NodeInstaller) downloadPortableNodeArchive(
	ctx context.Context,
	client *http.Client,
	mirrors []string,
	archTag, cacheDir string,
) (string, error) {
	var (
		summaries []string
		rawErrs   []error
		lastErr   error
	)

	for i, mirror := range mirrors {
		zipPath, err := n.downloadFromSingleMirror(ctx, client, mirror, archTag, cacheDir)
		if err == nil {
			return zipPath, nil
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
	mirror, archTag, cacheDir string,
) (string, error) {
	ver, err := fetchLatestNodeVersion(ctx, client, mirror, "win-"+archTag+"-zip", n.RequiredEngine)
	if err != nil {
		return "", err
	}

	archiveName := fmt.Sprintf("node-%s-win-%s.zip", ver, archTag)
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

func parseNodeVersionTriplet(ver string) (selfupdate.SemVer, bool) {
	if !strings.HasPrefix(ver, "v") {
		return selfupdate.SemVer{}, false
	}
	sv, err := selfupdate.ParseSemVer(ver)
	if err != nil || !sv.IsStable() || sv.Build != "" {
		return selfupdate.SemVer{}, false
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
		bestLTS       selfupdate.SemVer
		bestLTSRaw    string
		bestStable    selfupdate.SemVer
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
