package install

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// NodeInstaller installs portable Node.js LTS from a domestic mirror into user space.
type NodeInstaller struct {
	AppHome       string
	State         *state.State
	MirrorBaseURL string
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

// Install downloads, verifies SHA-256, extracts portable Node LTS, updates user PATH, and verifies node -v.
func (n *NodeInstaller) Install(ctx context.Context) error {
	goos := n.TargetOS
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := n.TargetArch
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	if goos != "windows" {
		return &ui.UserError{
			Title: "当前平台暂不支持自动便携安装 Node.js",
			Cause: fmt.Sprintf("v1 便携 Node 自动安装面向 Windows；当前平台为 %s/%s。", goos, goarch),
			Fix:   []string{"请先在本机通过包管理器或 Node 官网安装 Node.js 18+ 后重新运行。"},
		}
	}

	archTag := "x64"
	if goarch == "arm64" {
		archTag = "arm64"
	} else if goarch != "amd64" {
		return &ui.UserError{
			Title:    "不支持的 CPU 架构",
			Cause:    fmt.Sprintf("当前架构 %s 不受 Windows 便携 Node 支持。", goarch),
			Fix:      []string{"请使用 64 位 Windows（x64 或 arm64）。"},
			ExitCode: ui.ExitEnvBlocked,
		}
	}

	mirror := strings.TrimRight(n.MirrorBaseURL, "/")
	if mirror == "" {
		mirror = DefaultNodeMirrorBase
	}
	client := n.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 0}
	}

	ver, err := fetchLatestNodeLTS(ctx, client, mirror, "win-"+archTag+"-zip")
	if err != nil {
		return err
	}

	archiveName := fmt.Sprintf("node-%s-win-%s.zip", ver, archTag)
	shasumsURL := fmt.Sprintf("%s/%s/SHASUMS256.txt", mirror, ver)
	archiveURL := fmt.Sprintf("%s/%s/%s", mirror, ver, archiveName)

	shasumsText, err := fetchText(ctx, client, shasumsURL)
	if err != nil {
		return &ui.UserError{
			Title: "获取 Node.js 校验清单失败",
			Cause: fmt.Sprintf("请求 %s 失败：%v", shasumsURL, err),
			Fix:   []string{"请检查网络连接是否通畅后重试。"},
			Err:   err,
		}
	}
	expectedHash, err := download.ParseSHASUMS256(shasumsText, archiveName)
	if err != nil {
		return &ui.UserError{
			Title: "解析 Node.js SHA-256 校验清单失败",
			Cause: err.Error(),
			Fix:   []string{"镜像源索引可能正在同步，请稍后重试。"},
			Err:   err,
		}
	}

	cacheDir := filepath.Join(n.AppHome, "cache")
	zipPath := filepath.Join(cacheDir, archiveName)
	if err := download.FetchFile(ctx, download.Options{
		URL:            archiveURL,
		DestPath:       zipPath,
		ExpectedSHA256: expectedHash,
		HTTPClient:     client,
		Progress:       n.Progress,
	}); err != nil {
		return err
	}

	nodeDir := filepath.Join(n.AppHome, "node")
	stageDir := nodeDir + ".staging"
	_ = os.RemoveAll(stageDir)
	if err := download.ExtractZip(zipPath, stageDir, true); err != nil {
		_ = os.RemoveAll(stageDir)
		return &ui.UserError{
			Title: "解压 Node.js 压缩包失败",
			Cause: err.Error(),
			Fix:   []string{"请检查磁盘空间是否充足，或关闭可能占用该目录的杀毒软件后重试。"},
			Err:   err,
		}
	}
	_ = os.RemoveAll(nodeDir)
	if err := os.Rename(stageDir, nodeDir); err != nil {
		_ = os.RemoveAll(stageDir)
		return fmt.Errorf("部署 Node.js 目录失败：%w", err)
	}
	_ = os.Remove(zipPath)
	// Remove PowerShell .ps1 shims so default Restricted ExecutionPolicy on fresh Windows
	// cleanly falls through to npm.cmd / npx.cmd without red security errors.
	for _, shim := range []string{"npm.ps1", "npx.ps1", "corepack.ps1"} {
		_ = os.Remove(filepath.Join(nodeDir, shim))
	}

	npmGlobalDir := filepath.Join(n.AppHome, "npm-global")
	_ = os.MkdirAll(npmGlobalDir, 0o755)

	pathStore := n.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}
	added, err := AddUserPathEntries(pathStore, []string{nodeDir, npmGlobalDir})
	if err != nil {
		return &ui.UserError{
			Title: "写入当前用户 PATH 失败",
			Cause: err.Error(),
			Fix:   []string{"请检查安全软件是否拦截了当前用户环境变量修改，或手动将 " + nodeDir + " 加入用户 PATH。"},
			Err:   err,
		}
	}

	runner := n.Runner
	if runner == nil {
		runner = DefaultCommandRunner
	}
	nodeExe := filepath.Join(nodeDir, "node.exe")
	out, err := runner(ctx, nodeExe, []string{"-v"}, nil)
	if err != nil {
		return &ui.UserError{
			Title: "Node.js 安装后自检未通过",
			Cause: fmt.Sprintf("执行 %s -v 失败：%v（%s）", nodeExe, err, strings.TrimSpace(out)),
			Fix:   []string{"请检查是否有安全软件拦截了新解压的 node.exe。"},
			Err:   err,
		}
	}

	if n.State != nil {
		n.State.ManagedNodeDir = nodeDir
		n.State.ManagedNodeVer = strings.TrimSpace(out)
		n.State.ManagedNpmDir = npmGlobalDir
		for _, p := range added {
			n.State.AddPathEntry(p)
		}
	}
	return nil
}

// Uninstall removes the managed portable Node directory.
func (n *NodeInstaller) Uninstall(_ context.Context) error {
	nodeDir := filepath.Join(n.AppHome, "node")
	if n.State != nil && n.State.ManagedNodeDir != "" {
		nodeDir = n.State.ManagedNodeDir
	}
	if err := os.RemoveAll(nodeDir); err != nil {
		return fmt.Errorf("删除托管 Node.js 目录失败：%w", err)
	}
	if n.State != nil {
		n.State.ManagedNodeDir = ""
		n.State.ManagedNodeVer = ""
	}
	return nil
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
	if err := json.Unmarshal([]byte(text), &entries); err != nil {
		return "", fmt.Errorf("解析 Node.js 版本索引失败：%w", err)
	}
	for _, entry := range entries {
		if entry.isLTS() && entry.hasFile(requiredFileTag) {
			return entry.Version, nil
		}
	}
	return "", &ui.UserError{
		Title: "未在镜像源找到匹配的 Node.js LTS 便携包",
		Cause: fmt.Sprintf("索引 %s 中未找到包含 %s 的 LTS 版本。", indexURL, requiredFileTag),
		Fix:   []string{"请稍后重试，或手动从 https://nodejs.org 下载 Node.js LTS 后再运行本工具。"},
	}
}

func fetchText(ctx context.Context, client *http.Client, targetURL string) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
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
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", err
	}
	return string(b), nil
}
