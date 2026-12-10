package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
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
	var best selfupdate.SemVer
	bestRaw := ""
	for _, entry := range entries {
		if entry.isLTS() && entry.hasFile(requiredFileTag) {
			ver := strings.TrimSpace(entry.Version)
			parsed, ok := parseNodeVersionTriplet(ver)
			if !ok {
				return "", fmt.Errorf("镜像源返回了非法的 Node.js 版本号：%q", entry.Version)
			}
			if parsed.Major < minSupportedNodeMajor {
				continue
			}
			if bestRaw == "" || parsed.Compare(best) > 0 {
				best = parsed
				bestRaw = ver
			}
		}
	}
	if bestRaw != "" {
		return bestRaw, nil
	}
	return "", &ui.UserError{
		Title: "未在镜像源找到匹配的 Node.js LTS 便携包",
		Cause: fmt.Sprintf("索引 %s 中未找到包含 %s 的 Node.js %d+ LTS 版本。", indexURL, requiredFileTag, minSupportedNodeMajor),
		Fix:   []string{"请稍后重试，或手动从 https://nodejs.org 下载 Node.js LTS 后再运行本工具。"},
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
