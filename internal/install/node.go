package install

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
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

var reNodeVersion = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// NodeInstaller installs portable Node.js LTS from domestic/official mirrors into user space.
type NodeInstaller struct {
	AppHome       string
	State         *state.State
	UsedByAgent   string
	MirrorBaseURL string
	Mirrors       []string
	HTTPClient    *http.Client
	PathStore     PathStore
	Runner        CommandRunner
	TargetOS      string
	TargetArch    string
	Progress      download.ProgressFunc
}

func (n *NodeInstaller) ID() string          { return "node" }
func (n *NodeInstaller) DisplayName() string { return "Node.js LTS（便携免管理员版）" }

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
	for _, f := range e.Files {
		if f == tag {
			return true
		}
	}
	return false
}

// Install downloads, verifies SHA-256, extracts portable Node LTS into <AppHome>/runtimes/node,
// updates user PATH, and verifies node -v.
func (n *NodeInstaller) Install(ctx context.Context) error {
	goarch, err := validateWindowsArch(n.TargetOS, n.TargetArch, "便携 Node.js", "请先在本机通过包管理器或 Node 官网安装 Node.js 18+ 后重新运行。")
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

	client := n.HTTPClient
	if client == nil {
		client = download.DefaultHTTPClient()
	}

	mirrors := resolveMirrors(n.MirrorBaseURL, n.Mirrors, DefaultNodeMirrors, DefaultNodeMirrorBase)
	zipPath, err := n.downloadPortableNodeArchive(ctx, client, mirrors, archTag, paths.cacheDir)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(paths.runtimeDir), 0o755); err != nil {
		return fmt.Errorf("创建运行时根目录失败：%w", err)
	}

	_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
	if err := download.ExtractZip(zipPath, paths.stageDir, true); err != nil {
		_ = fsutil.RemoveStrictDescendant(paths.appHome, paths.stageDir)
		return &ui.UserError{
			Title: "解压 Node.js 压缩包失败",
			Cause: err.Error(),
			Fix:   []string{"请检查磁盘空间是否充足，或关闭可能占用该目录的杀毒软件后重试。"},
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
			Title: "Node.js 安装后自检未通过",
			Cause: fmt.Sprintf("执行 %s -v 失败：%v（%s）", stageNodeExe, err, strings.TrimSpace(out)),
			Fix:   []string{"请检查是否有安全软件拦截了新解压的 node.exe。"},
			Err:   err,
		}
	}

	if err := replaceDirectoryAtomically(paths.stageDir, paths.runtimeDir, fsutil.RenameWithRetry); err != nil {
		return fmt.Errorf("部署 Node.js 目录失败：%w", err)
	}
	_ = fsutil.RemoveStrictDescendant(paths.appHome, zipPath)

	return recordRuntimeInstallAndPath(runtimeRegistration{
		AppHome:     paths.appHome,
		RuntimeID:   "node",
		Label:       "Node.js",
		InstallDir:  paths.runtimeDir,
		PathDir:     paths.runtimeDir,
		Version:     strings.TrimSpace(out),
		UsedByAgent: n.UsedByAgent,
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
		Title: "从所有镜像源下载 Node.js 均失败",
		Cause: fmt.Sprintf("已依次尝试 %d 个 Node.js 镜像源均未成功。", len(summaries)),
		Fix: []string{
			"请检查本机网络连接是否通畅，或稍后重试。",
			"如处于企业代理/防火墙环境，请确认系统代理配置正确，或手动安装 Node.js 18+ LTS 后重试。",
		},
		Err: fmt.Errorf("%s (%w)", strings.Join(summaries, "; "), errors.Join(rawErrs...)),
	}
}

func (n *NodeInstaller) downloadFromSingleMirror(
	ctx context.Context,
	client *http.Client,
	mirror, archTag, cacheDir string,
) (string, error) {
	ver, err := fetchLatestNodeLTS(ctx, client, mirror, "win-"+archTag+"-zip")
	if err != nil {
		return "", err
	}

	archiveName := fmt.Sprintf("node-%s-win-%s.zip", ver, archTag)
	shasumsURL := fmt.Sprintf("%s/%s/SHASUMS256.txt", mirror, ver)
	archiveURL := fmt.Sprintf("%s/%s/%s", mirror, ver, archiveName)

	shasumsText, err := fetchText(ctx, client, shasumsURL)
	if err != nil {
		return "", &ui.UserError{
			Title: "获取 Node.js 校验清单失败",
			Cause: fmt.Sprintf("请求 %s 失败：%v", shasumsURL, err),
			Fix:   []string{"请检查网络连接是否通畅后重试。"},
			Err:   err,
		}
	}
	expectedHash, err := download.ParseSHASUMS256(shasumsText, archiveName)
	if err != nil {
		return "", &ui.UserError{
			Title: "解析 Node.js SHA-256 校验清单失败",
			Cause: err.Error(),
			Fix:   []string{"镜像源索引可能正在同步，请稍后重试。"},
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

// Uninstall removes the managed portable Node directory (and any .old / .staging leftovers)
// strictly within AppHome.
func (n *NodeInstaller) Uninstall(_ context.Context) error {
	return uninstallManagedRuntime(n.AppHome, "node", "Node.js", n.State)
}

type parsedNodeTriplet struct {
	raw   string
	major uint64
	minor uint64
	patch uint64
}

func parseNodeVersionTriplet(ver string) (parsedNodeTriplet, bool) {
	if !reNodeVersion.MatchString(ver) {
		return parsedNodeTriplet{}, false
	}
	parts := strings.Split(ver[1:], ".")
	if len(parts) != 3 {
		return parsedNodeTriplet{}, false
	}
	maj, err1 := strconv.ParseUint(parts[0], 10, 64)
	min, err2 := strconv.ParseUint(parts[1], 10, 64)
	pat, err3 := strconv.ParseUint(parts[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return parsedNodeTriplet{}, false
	}
	return parsedNodeTriplet{raw: ver, major: maj, minor: min, patch: pat}, true
}

func compareNodeTriplet(a, b parsedNodeTriplet) int {
	if c := cmp.Compare(a.major, b.major); c != 0 {
		return c
	}
	if c := cmp.Compare(a.minor, b.minor); c != 0 {
		return c
	}
	return cmp.Compare(a.patch, b.patch)
}

func fetchLatestNodeLTS(ctx context.Context, client *http.Client, mirrorBase, requiredFileTag string) (string, error) {
	indexURL := mirrorBase + "/index.json"
	text, err := fetchText(ctx, client, indexURL)
	if err != nil {
		return "", &ui.UserError{
			Title: "无法获取国内镜像的 Node.js 版本目录",
			Cause: fmt.Sprintf("请求 %s 失败：%v", indexURL, err),
			Fix:   []string{"检查本机网络是否通畅，或稍后重试。"},
			Err:   err,
		}
	}
	var entries []nodeIndexEntry
	if err := json.Unmarshal([]byte(strings.TrimPrefix(text, "\xef\xbb\xbf")), &entries); err != nil {
		return "", fmt.Errorf("解析 Node.js 版本索引失败：%w", err)
	}
	var best parsedNodeTriplet
	hasBest := false
	for _, entry := range entries {
		if entry.isLTS() && entry.hasFile(requiredFileTag) {
			ver := strings.TrimSpace(entry.Version)
			parsed, ok := parseNodeVersionTriplet(ver)
			if !ok {
				return "", fmt.Errorf("镜像源返回了非法的 Node.js 版本号：%q", entry.Version)
			}
			if parsed.major < minSupportedNodeMajor {
				continue
			}
			if !hasBest || compareNodeTriplet(parsed, best) > 0 {
				best = parsed
				hasBest = true
			}
		}
	}
	if hasBest {
		return best.raw, nil
	}
	return "", &ui.UserError{
		Title: "未在镜像源找到匹配的 Node.js LTS 便携包",
		Cause: fmt.Sprintf("索引 %s 中未找到包含 %s 的 Node.js %d+ LTS 版本。", indexURL, requiredFileTag, minSupportedNodeMajor),
		Fix:   []string{"请稍后重试，或手动从 https://nodejs.org 下载 Node.js LTS 后再运行本工具。"},
	}
}

func fetchText(ctx context.Context, client *http.Client, targetURL string) (string, error) {
	const maxAttempts = 3
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		text, err := fetchTextOnce(ctx, client, targetURL)
		if err == nil {
			return text, nil
		}
		lastErr = err
		if !download.IsRetryableError(err) {
			break
		}
		if attempt < maxAttempts && ctx.Err() == nil {
			delay := time.Duration(attempt) * fetchTextRetryDelay
			if delay > 0 {
				t := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					t.Stop()
					return "", ctx.Err()
				case <-t.C:
				}
			}
		}
	}
	return "", lastErr
}

func fetchTextOnce(ctx context.Context, client *http.Client, targetURL string) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &download.HTTPStatusError{StatusCode: resp.StatusCode}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxNodeIndexTextBytes+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxNodeIndexTextBytes {
		return "", fmt.Errorf("远端文本响应超过 %d MiB 安全上限", maxNodeIndexTextBytes>>20)
	}
	return string(b), nil
}
