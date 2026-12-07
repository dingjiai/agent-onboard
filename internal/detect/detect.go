package detect

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	MinFreeDiskBytes       = 500 * 1024 * 1024 // 500 MiB
	MinNodeMajor           = 18
	DefaultNpmMirror       = "https://registry.npmmirror.com"
	DefaultNodeMirrorIndex = "https://npmmirror.com/mirrors/node/index.json"
)

// Status represents a check outcome.
type Status string

const (
	StatusPass Status = "pass"
	StatusWarn Status = "warn"
	StatusFail Status = "fail"
)

// OSInfo describes the operating system check result.
type OSInfo struct {
	GOOS      string
	GOARCH    string
	Display   string
	Major     int
	Build     int
	Supported bool
	Reason    string
}

// CheckItem is a single human-readable diagnostic entry.
type CheckItem struct {
	Name     string
	Status   Status
	Detail   string
	Fix      string
	Blocking bool
}

// Report aggregates all read-only environment checks.
type Report struct {
	OS              OSInfo
	FreeDiskBytes   uint64
	MirrorReachable bool
	NodeFound       bool
	NodeVersion     string
	NodeMajor       int
	NodePath        string
	CodexCLIFound   bool
	CodexCLIVersion string
	CodexCLIPath    string
	CodexAppFound   bool
	CodexAppPath    string
	Items           []CheckItem
}

// HasBlockingFailure reports whether any blocking check failed.
func (r *Report) HasBlockingFailure() bool {
	for _, item := range r.Items {
		if item.Blocking && item.Status == StatusFail {
			return true
		}
	}
	return false
}

// Options allows injecting test doubles without touching host paths or live networks.
type Options struct {
	AppHome         string
	MirrorCheckURL  string
	HTTPClient      *http.Client
	SkipAppDetect   bool
	OSOverride      *OSInfo
	FreeDiskFn      func(path string) (uint64, error)
	LookToolFn      func(ctx context.Context, name string, extraDirs []string, versionArg string) (path string, version string, ok bool)
	DetectAppFn     func(ctx context.Context) (bool, string)
}

// Run performs a full read-only environment diagnosis.
func Run(ctx context.Context, opts Options) *Report {
	r := &Report{}

	// 1. OS & Arch
	if opts.OSOverride != nil {
		r.OS = *opts.OSOverride
	} else {
		r.OS = DetectOS()
	}
	if r.OS.Supported {
		r.Items = append(r.Items, CheckItem{
			Name:   "操作系统",
			Status: StatusPass,
			Detail: r.OS.Display,
		})
	} else {
		r.Items = append(r.Items, CheckItem{
			Name:     "操作系统",
			Status:   StatusFail,
			Detail:   r.OS.Reason,
			Fix:      "请更换至 Windows 10 或 Windows 11（64 位）系统后再使用本工具。",
			Blocking: true,
		})
	}

	// 2. Disk Space
	diskFn := opts.FreeDiskFn
	if diskFn == nil {
		diskFn = FreeDiskBytes
	}
	free, diskErr := diskFn(opts.AppHome)
	r.FreeDiskBytes = free
	if diskErr != nil {
		r.Items = append(r.Items, CheckItem{
			Name:   "磁盘空间",
			Status: StatusWarn,
			Detail: fmt.Sprintf("未能读取可用空间（%v），将继续尝试。", diskErr),
		})
	} else if free < MinFreeDiskBytes {
		r.Items = append(r.Items, CheckItem{
			Name:     "磁盘空间",
			Status:   StatusFail,
			Detail:   fmt.Sprintf("可用空间仅 %.0f MB，低于最低要求 500 MB。", float64(free)/(1024*1024)),
			Fix:      "请清理当前用户目录所在磁盘，至少留出 500 MB 可用空间后重试。",
			Blocking: true,
		})
	} else {
		r.Items = append(r.Items, CheckItem{
			Name:   "磁盘空间",
			Status: StatusPass,
			Detail: fmt.Sprintf("可用 %.1f GB", float64(free)/(1024*1024*1024)),
		})
	}

	// 3. Domestic Mirror / TLS 1.2 Reachability
	mirrorURL := opts.MirrorCheckURL
	if mirrorURL == "" {
		mirrorURL = DefaultNpmMirror
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	if err := checkURLReachable(ctx, client, mirrorURL); err != nil {
		r.MirrorReachable = false
		r.Items = append(r.Items, CheckItem{
			Name:     "国内镜像网络",
			Status:   StatusFail,
			Detail:   fmt.Sprintf("无法连接国内镜像 %s（%v）", mirrorURL, err),
			Fix:      "请检查本机联网状态、系统时间是否准确，或检查系统代理/防火墙是否拦截了 HTTPS 请求。",
			Blocking: false, // Becomes blocking only if Node or Codex CLI must be installed.
		})
	} else {
		r.MirrorReachable = true
		r.Items = append(r.Items, CheckItem{
			Name:   "国内镜像网络",
			Status: StatusPass,
			Detail: fmt.Sprintf("国内直连正常（%s）", mirrorURL),
		})
	}

	// 4. Node.js
	extraNodeDirs := []string{}
	extraCodexDirs := []string{}
	if opts.AppHome != "" {
		extraNodeDirs = append(extraNodeDirs, filepath.Join(opts.AppHome, "node"))
		extraCodexDirs = append(extraCodexDirs,
			filepath.Join(opts.AppHome, "npm-global"),
			filepath.Join(opts.AppHome, "npm-global", "bin"),
		)
	}
	lookFn := opts.LookToolFn
	if lookFn == nil {
		lookFn = defaultLookTool
	}

	nodePath, nodeVer, nodeOK := lookFn(ctx, "node", extraNodeDirs, "-v")
	if nodeOK {
		r.NodeFound = true
		r.NodePath = nodePath
		r.NodeVersion = nodeVer
		r.NodeMajor = ParseNodeMajor(nodeVer)
		if r.NodeMajor >= MinNodeMajor {
			r.Items = append(r.Items, CheckItem{
				Name:   "Node.js 环境",
				Status: StatusPass,
				Detail: fmt.Sprintf("已安装 %s（%s）", nodeVer, nodePath),
			})
		} else {
			r.Items = append(r.Items, CheckItem{
				Name:   "Node.js 环境",
				Status: StatusWarn,
				Detail: fmt.Sprintf("已检测到 %s，低于要求的 v%d，将自动从国内镜像安装便携版 Node LTS。", nodeVer, MinNodeMajor),
			})
		}
	} else {
		r.Items = append(r.Items, CheckItem{
			Name:   "Node.js 环境",
			Status: StatusWarn,
			Detail: "未检测到 Node.js，将自动从国内镜像安装免管理员便携版 Node LTS。",
		})
	}

	// 5. Codex CLI
	codexPath, codexVer, codexOK := lookFn(ctx, "codex", extraCodexDirs, "--version")
	if codexOK {
		r.CodexCLIFound = true
		r.CodexCLIPath = codexPath
		r.CodexCLIVersion = codexVer
		r.Items = append(r.Items, CheckItem{
			Name:   "Codex CLI",
			Status: StatusPass,
			Detail: fmt.Sprintf("已安装 %s（%s）", codexVer, codexPath),
		})
	} else {
		r.Items = append(r.Items, CheckItem{
			Name:   "Codex CLI",
			Status: StatusWarn,
			Detail: "未检测到 Codex CLI，将自动从国内 npm 镜像安装 @openai/codex。",
		})
	}

	// 6. Codex App (Desktop, detection only in v1)
	if !opts.SkipAppDetect {
		appFn := opts.DetectAppFn
		if appFn == nil {
			appFn = DetectCodexApp
		}
		if ok, loc := appFn(ctx); ok {
			r.CodexAppFound = true
			r.CodexAppPath = loc
			r.Items = append(r.Items, CheckItem{
				Name:   "Codex App（桌面端）",
				Status: StatusPass,
				Detail: fmt.Sprintf("已检测到桌面端（%s），将共享同一份配置。", loc),
			})
		} else {
			r.Items = append(r.Items, CheckItem{
				Name:   "Codex App（桌面端）",
				Status: StatusWarn,
				Detail: "未检测到桌面端（v1 不自动下载桌面端，配完后将提供手动安装指引；装好即可共享配置）。",
			})
		}
	}

	// If mirror is unreachable AND we still need to install Node or Codex CLI, mark mirror failure as blocking.
	needsInstall := (!r.NodeFound || r.NodeMajor < MinNodeMajor) || !r.CodexCLIFound
	if !r.MirrorReachable && needsInstall {
		for i := range r.Items {
			if r.Items[i].Name == "国内镜像网络" {
				r.Items[i].Blocking = true
			}
		}
	}

	return r
}

func checkURLReachable(ctx context.Context, client *http.Client, targetURL string) error {
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodHead, targetURL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		// Fallback to GET if HEAD is rejected or fails cleanly.
		req2, err2 := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
		if err2 != nil {
			return err
		}
		resp2, err2 := client.Do(req2)
		if err2 != nil {
			return err2
		}
		_ = resp2.Body.Close()
		if resp2.StatusCode >= 500 {
			return fmt.Errorf("HTTP %d", resp2.StatusCode)
		}
		return nil
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 500 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func defaultLookTool(ctx context.Context, name string, extraDirs []string, versionArg string) (string, string, bool) {
	candidates := candidateBinaries(name, extraDirs)
	if p, err := exec.LookPath(name); err == nil {
		candidates = append(candidates, p)
	}
	seen := map[string]struct{}{}
	for _, bin := range candidates {
		clean := filepath.Clean(bin)
		key := strings.ToLower(clean)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if _, err := os.Stat(clean); err != nil {
			continue
		}
		qCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		out, err := exec.CommandContext(qCtx, clean, versionArg).CombinedOutput()
		cancel()
		if err == nil {
			ver := strings.TrimSpace(string(out))
			if lines := strings.Split(ver, "\n"); len(lines) > 0 {
				ver = strings.TrimSpace(lines[0])
			}
			return clean, ver, true
		}
	}
	return "", "", false
}

func candidateBinaries(name string, dirs []string) []string {
	var names []string
	if runtime.GOOS == "windows" {
		names = []string{name + ".exe", name + ".cmd", name + ".bat", name}
	} else {
		names = []string{name}
	}
	var out []string
	for _, d := range dirs {
		if strings.TrimSpace(d) == "" {
			continue
		}
		for _, n := range names {
			out = append(out, filepath.Join(d, n))
		}
	}
	return out
}

// ParseNodeMajor parses major version number from strings like "v22.14.0" or "20.11.1".
func ParseNodeMajor(version string) int {
	s := strings.TrimSpace(version)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	majorStr, _, _ := strings.Cut(s, ".")
	n, err := strconv.Atoi(majorStr)
	if err != nil {
		return 0
	}
	return n
}
