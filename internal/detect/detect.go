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

	"github.com/dingjiai/agent-onboard/internal/netutil"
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
	GOOS      string `json:"goos"`
	GOARCH    string `json:"goarch"`
	HostArch  string `json:"host_arch,omitempty"`
	Emulated  bool   `json:"emulated,omitempty"`
	Display   string `json:"display"`
	Major     int    `json:"major,omitempty"`
	Build     int    `json:"build,omitempty"`
	Supported bool   `json:"supported"`
	Reason    string `json:"reason,omitempty"`
}

// CheckItem is a single human-readable diagnostic entry.
type CheckItem struct {
	Name     string `json:"name"`
	Status   Status `json:"status"`
	Detail   string `json:"detail"`
	Fix      string `json:"fix,omitempty"`
	Blocking bool   `json:"blocking,omitempty"`
}

// Report aggregates all read-only environment checks.
type Report struct {
	OS              OSInfo              `json:"os"`
	Proxy           netutil.ProxyConfig `json:"proxy"`
	EnvAudit        EnvAudit            `json:"env_audit"`
	FreeDiskBytes   uint64              `json:"free_disk_bytes"`
	MirrorReachable bool                `json:"mirror_reachable"`
	NodeFound       bool                `json:"node_found"`
	NodeVersion     string              `json:"node_version,omitempty"`
	NodeMajor       int                 `json:"node_major,omitempty"`
	NodePath        string              `json:"node_path,omitempty"`
	CodexCLIFound   bool                `json:"codex_cli_found"`
	CodexCLIVersion string              `json:"codex_cli_version,omitempty"`
	CodexCLIPath    string              `json:"codex_cli_path,omitempty"`
	CodexAppFound   bool                `json:"codex_app_found"`
	CodexAppPath    string              `json:"codex_app_path,omitempty"`
	Items           []CheckItem         `json:"items"`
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
	AppHome        string
	CodexHome      string
	MirrorCheckURL string
	HTTPClient     *http.Client
	SkipAppDetect  bool
	OSOverride     *OSInfo
	ProxyOverride  *netutil.ProxyConfig
	EnvAuditFn     func(appHome, codexHome string) EnvAudit
	FreeDiskFn     func(path string) (uint64, error)
	LookToolFn     func(ctx context.Context, name string, extraDirs []string, versionArg string) (path string, version string, ok bool)
	DetectAppFn    func(ctx context.Context) (bool, string)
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
		if r.OS.Emulated && r.OS.HostArch != "" {
			r.Items = append(r.Items, CheckItem{
				Name:   "原生架构提示",
				Status: StatusWarn,
				Detail: fmt.Sprintf("当前正在 %s 宿主机上模拟运行 %s 版本，建议改用原生 windows/%s 版本以获得更好兼容性与性能。", r.OS.HostArch, r.OS.GOARCH, r.OS.HostArch),
				Fix:    fmt.Sprintf("建议下载并运行原生 windows/%s 版本的 agent-onboard。", r.OS.HostArch),
			})
		}
	} else {
		r.Items = append(r.Items, CheckItem{
			Name:     "操作系统",
			Status:   StatusFail,
			Detail:   r.OS.Reason,
			Fix:      "请更换至 Windows 10 或 Windows 11（64 位）系统后再使用本工具。",
			Blocking: true,
		})
	}

	// 2. Deep Windows / Environment Audit
	auditFn := opts.EnvAuditFn
	if auditFn == nil {
		auditFn = RunEnvAudit
	}
	r.EnvAudit = auditFn(opts.AppHome, opts.CodexHome)
	appendEnvAuditItems(r, opts)

	// 3. Disk Space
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

	// 4. Network Proxy (Env / WinINET with dead-proxy fallback)
	var proxyCfg netutil.ProxyConfig
	if opts.ProxyOverride != nil {
		proxyCfg = *opts.ProxyOverride
	} else {
		proxyCfg = netutil.ResolveProxy(ctx)
	}
	r.Proxy = proxyCfg
	r.Items = append(r.Items, buildProxyCheckItem(proxyCfg))

	// 5. Domestic Mirror / TLS 1.2 Reachability
	mirrorURL := opts.MirrorCheckURL
	if mirrorURL == "" {
		mirrorURL = DefaultNpmMirror
	}
	client := opts.HTTPClient
	if client == nil {
		client = netutil.NewHTTPClient(10*time.Second, proxyCfg)
	}
	if err := checkURLReachable(ctx, client, mirrorURL); err != nil {
		r.MirrorReachable = false
		cat, hint := netutil.ClassifyNetworkError(err, proxyCfg)
		detail := fmt.Sprintf("无法连接国内镜像 %s（%v）", mirrorURL, err)
		if cat != "" {
			detail = fmt.Sprintf("无法连接国内镜像 %s [%s]（%v）", mirrorURL, cat, err)
		}
		fix := hint
		if fix == "" {
			fix = "请检查本机联网状态、系统时间是否准确，或检查系统代理/防火墙是否拦截了 HTTPS 请求。"
		}
		r.Items = append(r.Items, CheckItem{
			Name:     "国内镜像网络",
			Status:   StatusFail,
			Detail:   detail,
			Fix:      fix,
			Blocking: false, // Becomes blocking only if Node or Codex CLI must be installed.
		})
	} else {
		r.MirrorReachable = true
		detail := fmt.Sprintf("国内直连正常（%s）", mirrorURL)
		if proxyCfg.Mode == netutil.ProxyModeWinINET || proxyCfg.Mode == netutil.ProxyModeEnv {
			detail = fmt.Sprintf("国内镜像连通正常（%s，经代理）", mirrorURL)
		}
		r.Items = append(r.Items, CheckItem{
			Name:   "国内镜像网络",
			Status: StatusPass,
			Detail: detail,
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

func appendEnvAuditItems(r *Report, opts Options) {
	audit := r.EnvAudit

	// Smart App Control (Windows 11)
	switch audit.SmartAppControl {
	case "enabled":
		r.Items = append(r.Items, CheckItem{
			Name:   "智能应用控制 (SAC)",
			Status: StatusWarn,
			Detail: "已开启 Windows 11 智能应用控制（Smart App Control），可能会拦截未签名或新发布的可执行文件。",
			Fix:    "若运行或下载组件被系统拦截，请确认使用官方发布版本，或在「Windows 安全中心 → 应用和浏览器控制 → 智能应用控制」查看状态。",
		})
	case "evaluation":
		r.Items = append(r.Items, CheckItem{
			Name:   "智能应用控制 (SAC)",
			Status: StatusPass,
			Detail: "当前处于评估模式（Evaluation），通常不会主动拦截。",
		})
	}

	// CMD AutoRun registry hijack check
	if len(audit.CmdAutoRun) > 0 {
		var hasHKCU, hasHKLM bool
		for _, entry := range audit.CmdAutoRun {
			upper := strings.ToUpper(strings.TrimSpace(entry))
			if strings.HasPrefix(upper, "HKCU:") {
				hasHKCU = true
			} else if strings.HasPrefix(upper, "HKLM:") {
				hasHKLM = true
			}
		}
		var fixCmds []string
		if hasHKCU {
			fixCmds = append(fixCmds, `reg delete "HKCU\Software\Microsoft\Command Processor" /v AutoRun /f`)
		}
		if hasHKLM {
			fixCmds = append(fixCmds, `reg delete "HKLM\Software\Microsoft\Command Processor" /v AutoRun /f`)
		}
		if len(fixCmds) == 0 {
			fixCmds = append(fixCmds, `reg delete "HKCU\Software\Microsoft\Command Processor" /v AutoRun /f`)
		}
		r.Items = append(r.Items, CheckItem{
			Name:   "CMD AutoRun",
			Status: StatusWarn,
			Detail: fmt.Sprintf("检测到注册表存在 CMD AutoRun（%s）；agent-onboard 安装时已绕过 cmd.exe，但可能干扰日常执行批处理脚本。", strings.Join(audit.CmdAutoRun, "；")),
			Fix:    fmt.Sprintf("如遇命令执行异常，可在终端清理 AutoRun 项：%s", strings.Join(fixCmds, " ； ")),
		})
	}

	// %SystemRoot%\System32 in PATH (Windows)
	if r.OS.GOOS == "windows" && !audit.System32InPath {
		r.Items = append(r.Items, CheckItem{
			Name:   "系统目录 PATH",
			Status: StatusWarn,
			Detail: `当前 PATH 环境变量中缺少 %SystemRoot%\System32，可能导致系统自带命令或子进程执行异常。`,
			Fix:    `请在「系统环境变量 → Path」中补回 %SystemRoot%\System32 后重开终端。`,
		})
	}

	// Directory write permissions
	var unwritable []string
	if audit.AppHomeWritable != nil && !*audit.AppHomeWritable {
		p := opts.AppHome
		if p == "" {
			p = "应用数据目录"
		}
		unwritable = append(unwritable, p)
	}
	if audit.CodexHomeWritable != nil && !*audit.CodexHomeWritable {
		p := opts.CodexHome
		if p == "" {
			p = "Codex 配置目录"
		}
		unwritable = append(unwritable, p)
	}
	if len(unwritable) > 0 {
		joined := strings.Join(unwritable, "、")
		r.Items = append(r.Items, CheckItem{
			Name:     "目录写入权限",
			Status:   StatusFail,
			Detail:   fmt.Sprintf("以下目录无写入权限：%s", joined),
			Fix:      fmt.Sprintf("请检查目录写权限或安全软件（如 Windows 受控文件夹访问）是否阻止写入：%s", joined),
			Blocking: true,
		})
	}
}

func buildProxyCheckItem(cfg netutil.ProxyConfig) CheckItem {
	switch cfg.Mode {
	case netutil.ProxyModeEnv:
		addr := cfg.HTTPSProxy
		if addr == "" {
			addr = cfg.HTTPProxy
		}
		detail := "已使用环境变量代理"
		if addr != "" {
			detail = fmt.Sprintf("已使用环境变量代理（%s）", addr)
		}
		return CheckItem{
			Name:   "网络代理",
			Status: StatusPass,
			Detail: detail,
		}
	case netutil.ProxyModeWinINET:
		addr := cfg.HTTPSProxy
		if addr == "" {
			addr = cfg.HTTPProxy
		}
		if addr == "" {
			addr = cfg.ProbeTarget
		}
		return CheckItem{
			Name:   "网络代理",
			Status: StatusPass,
			Detail: fmt.Sprintf("已识别 Windows 系统代理（%s），端口连通正常", addr),
		}
	case netutil.ProxyModeWinINETDead:
		detail := strings.TrimSpace(cfg.Warning)
		if detail == "" {
			detail = "检测到 Windows 系统代理但端口无响应，已自动回退直连。"
		}
		return CheckItem{
			Name:   "网络代理",
			Status: StatusWarn,
			Detail: detail,
			Fix:    "请重新启动代理软件，或关闭 Windows 设置中的「使用代理服务器」开关；本工具已自动回退直连。",
		}
	default:
		detail := "未启用系统代理（直连）"
		if cfg.AutoConfigURL != "" {
			detail = fmt.Sprintf("未启用系统代理（直连；检测到 PAC：%s）", cfg.AutoConfigURL)
		}
		return CheckItem{
			Name:   "网络代理",
			Status: StatusPass,
			Detail: detail,
		}
	}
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
