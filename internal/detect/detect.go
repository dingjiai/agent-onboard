package detect

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/redact"
)

const (
	MinFreeDiskBytes            = 500 * 1024 * 1024 // 500 MiB
	MinNodeMajor                = 18
	DefaultNpmMirror            = "https://registry.npmmirror.com"
	DefaultNodeMirrorIndex      = "https://npmmirror.com/mirrors/node/index.json"
	ClockSkewThreshold          = 5 * time.Minute
	maxClockSkewCacheAgeSeconds = 3600
	maxProbeAttempts            = 8
	windowsTimeSyncFix          = "请打开 Windows「设置 → 时间和语言 → 日期和时间 → 立即同步」校准系统时间后重试。"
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

// ClockSkewInfo records passive system clock skew findings derived from
// the mirror reachability probe (HTTP Date header or TLS certificate validity error).
type ClockSkewInfo struct {
	Checked       bool   `json:"checked"`
	Skewed        bool   `json:"skewed"`
	OffsetSeconds int64  `json:"offset_seconds"` // signed: local minus server
	Source        string `json:"source"`         // "http_date", "tls_cert", or ""
	ServerTime    string `json:"server_time,omitempty"`
}

// AgentReport captures per-agent detection findings inside Report.Agents.
type AgentReport struct {
	AgentID        string `json:"agent_id"`
	Installed      bool   `json:"installed"`
	Version        string `json:"version,omitempty"`
	BinaryPath     string `json:"binary_path,omitempty"`
	CompanionFound bool   `json:"companion_found,omitempty"`
	CompanionPath  string `json:"companion_path,omitempty"`
	Configured     bool   `json:"configured,omitempty"`
}

// Report aggregates all read-only environment checks.
type Report struct {
	OS              OSInfo                 `json:"os"`
	Proxy           netutil.ProxyConfig    `json:"proxy"`
	EnvAudit        EnvAudit               `json:"env_audit"`
	ClockSkew       ClockSkewInfo          `json:"clock_skew"`
	FreeDiskBytes   uint64                 `json:"free_disk_bytes"`
	MirrorReachable bool                   `json:"mirror_reachable"`
	NodeFound       bool                   `json:"node_found"`
	NodeVersion     string                 `json:"node_version,omitempty"`
	NodeMajor       int                    `json:"node_major,omitempty"`
	NodePath        string                 `json:"node_path,omitempty"`
	CodexCLIFound   bool                   `json:"codex_cli_found"`
	CodexCLIVersion string                 `json:"codex_cli_version,omitempty"`
	CodexCLIPath    string                 `json:"codex_cli_path,omitempty"`
	CodexAppFound   bool                   `json:"codex_app_found"`
	CodexAppPath    string                 `json:"codex_app_path,omitempty"`
	Agents          map[string]AgentReport `json:"agents,omitempty"`
	Items           []CheckItem            `json:"items"`
}

// PromoteMirrorFailureBlocking marks mirror reachability failures (and any TLS
// clock-skew root cause) as blocking when an installation still requires network access.
func (r *Report) PromoteMirrorFailureBlocking() {
	if r == nil || r.MirrorReachable {
		return
	}
	for i := range r.Items {
		if r.Items[i].Name == "国内镜像网络" || (r.Items[i].Name == "系统时间" && r.Items[i].Status == StatusFail) {
			r.Items[i].Blocking = true
		}
	}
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
	NowFn          func() time.Time
	ExePathFn      func() (string, error)
}

// RunHost performs host-level read-only environment checks (OS, Windows/env audit,
// disk space, proxy, domestic mirror/TLS reachability & clock skew, and Node.js)
// without assuming any specific AI coding agent.
func RunHost(ctx context.Context, opts Options) *Report {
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
	if opts.ExePathFn != nil {
		if exePath, err := opts.ExePathFn(); err == nil && strings.TrimSpace(exePath) != "" {
			r.EnvAudit.ZipPreview = DetectZipPreviewLaunch(exePath, DefaultTempRoots()...)
		} else {
			r.EnvAudit.ZipPreview = ZipPreviewInfo{}
		}
	}
	if pathsHaveNonASCII(opts.AppHome, opts.CodexHome) {
		r.EnvAudit.HomeHasNonASCII = true
	}
	if pathsHaveSpaces(opts.AppHome, opts.CodexHome) {
		r.EnvAudit.HomeHasSpaces = true
	}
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

	// 5. Domestic Mirror / TLS 1.2 Reachability & Passive Clock Skew Check (zero extra RTTs)
	mirrorURL := opts.MirrorCheckURL
	if mirrorURL == "" {
		mirrorURL = DefaultNpmMirror
	}
	client := opts.HTTPClient
	if client == nil {
		client = netutil.NewHTTPClient(10*time.Second, proxyCfg)
	}
	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	probeRes, reachErr := checkURLReachable(ctx, client, mirrorURL, nowFn)
	if reachErr != nil {
		r.MirrorReachable = false
		if netutil.IsClockSkewTLSError(reachErr) {
			r.ClockSkew = ClockSkewInfo{
				Checked: true,
				Skewed:  true,
				Source:  "tls_cert",
			}
			// Place "系统时间" BEFORE "国内镜像网络" so selectDoctorFixes picks
			// Windows clock-sync steps as primaryFix instead of a generic mirror error.
			r.Items = append(r.Items, CheckItem{
				Name:     "系统时间",
				Status:   StatusFail,
				Detail:   "HTTPS 证书校验因时间异常失败（证书尚未生效或已过期），本机系统日期或时间可能严重偏差。",
				Fix:      windowsTimeSyncFix,
				Blocking: false, // Promoted to blocking alongside mirror failure if Node or Agent CLI must be installed.
			})
		}
		safeMirrorURL := redact.ScrubText(redact.StripURLCredentials(mirrorURL))
		cat, hint := netutil.ClassifyNetworkError(reachErr, proxyCfg)
		detail := fmt.Sprintf("无法连接国内镜像 %s（%v）", safeMirrorURL, reachErr)
		if cat != "" {
			detail = fmt.Sprintf("无法连接国内镜像 %s [%s]（%v）", safeMirrorURL, cat, reachErr)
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
			Blocking: false, // Becomes blocking only if Node or Agent CLI must be installed.
		})
	} else {
		r.MirrorReachable = true
		r.ClockSkew = evaluateHTTPDateClockSkew(probeRes)
		if r.ClockSkew.Skewed {
			offset := time.Duration(r.ClockSkew.OffsetSeconds) * time.Second
			dir := "快"
			if offset < 0 {
				dir = "慢"
			}
			r.Items = append(r.Items, CheckItem{
				Name:   "系统时间",
				Status: StatusWarn,
				Detail: fmt.Sprintf("检测到本机系统时间偏差较大（比服务器时间%s%s），可能导致 HTTPS 证书校验失败或接口鉴权异常。", dir, formatClockOffsetZH(offset)),
				Fix:    windowsTimeSyncFix,
			})
		}
		safeMirrorURL := redact.ScrubText(redact.StripURLCredentials(mirrorURL))
		detail := fmt.Sprintf("国内直连正常（%s）", safeMirrorURL)
		if proxyCfg.Mode == netutil.ProxyModeWinINET || proxyCfg.Mode == netutil.ProxyModeEnv {
			detail = fmt.Sprintf("国内镜像连通正常（%s，经代理）", safeMirrorURL)
		}
		r.Items = append(r.Items, CheckItem{
			Name:   "国内镜像网络",
			Status: StatusPass,
			Detail: detail,
		})
	}

	// 6. Node.js
	extraNodeDirs := []string{}
	if opts.AppHome != "" {
		extraNodeDirs = append(extraNodeDirs, filepath.Join(opts.AppHome, "node"))
	}
	lookFn := opts.LookToolFn
	if lookFn == nil {
		lookFn = LookTool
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

	return r
}

// Run performs a full read-only environment diagnosis (backward-compatible with Codex checks).
func Run(ctx context.Context, opts Options) *Report {
	r := RunHost(ctx, opts)

	extraCodexDirs := []string{}
	if opts.AppHome != "" {
		extraCodexDirs = append(extraCodexDirs,
			filepath.Join(opts.AppHome, "npm-global"),
			filepath.Join(opts.AppHome, "npm-global", "bin"),
		)
	}
	lookFn := opts.LookToolFn
	if lookFn == nil {
		lookFn = LookTool
	}

	// Codex CLI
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

	// Codex App (Desktop, detection only)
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

	// If mirror is unreachable AND we still need to install Node or Codex CLI, mark mirror failure
	// (and any TLS clock-skew root cause) as blocking.
	needsInstall := (!r.NodeFound || r.NodeMajor < MinNodeMajor) || !r.CodexCLIFound
	if needsInstall {
		r.PromoteMirrorFailureBlocking()
	}

	return r
}

func appendEnvAuditItems(r *Report, opts Options) {
	audit := r.EnvAudit

	// ZIP-preview temporary launch check
	if audit.ZipPreview.Detected {
		archiver := strings.TrimSpace(audit.ZipPreview.Archiver)
		if archiver == "" {
			archiver = "压缩包预览"
		}
		r.Items = append(r.Items, CheckItem{
			Name:   "运行位置",
			Status: StatusWarn,
			Detail: fmt.Sprintf("检测到当前是从压缩包预览临时目录直接运行 agent-onboard.exe（%s），关闭压缩软件后临时目录可能被清理；自动安装时会将工具复制到 %%LOCALAPPDATA%%\\agent-onboard\\bin，但在线更新（update）将拒绝在预览临时目录内执行。", archiver),
			Fix:    `建议先将压缩包完整解压到普通目录（如桌面或下载文件夹）后再双击运行；若已完成安装，后续可直接运行 %LOCALAPPDATA%\agent-onboard\bin\agent-onboard.exe。`,
		})
	}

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

	// Windows Defender Controlled Folder Access (CFA)
	switch audit.ControlledFolderAccess {
	case "enabled":
		r.Items = append(r.Items, CheckItem{
			Name:   "受控文件夹访问 (CFA)",
			Status: StatusWarn,
			Detail: "已开启 Windows Defender 受控文件夹访问（Controlled Folder Access），可能会阻止在桌面导出诊断包或拦截写入受保护的用户目录。",
			Fix:    "如遇写入被拒或无法导出诊断包到桌面，请在「Windows 安全中心 → 病毒和威胁防护 → 勒索软件防护 → 允许应用通过受控文件夹访问」放行 agent-onboard.exe。",
		})
	case "audit":
		r.Items = append(r.Items, CheckItem{
			Name:   "受控文件夹访问 (CFA)",
			Status: StatusPass,
			Detail: "当前处于审核模式（Audit），仅记录日志，不会主动拦截写入。",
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
		addr = redact.ScrubText(redact.StripURLCredentials(addr))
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
		addr = redact.ScrubText(redact.StripURLCredentials(addr))
		return CheckItem{
			Name:   "网络代理",
			Status: StatusPass,
			Detail: fmt.Sprintf("已识别 Windows 系统代理（%s），端口连通正常", addr),
		}
	case netutil.ProxyModeWinINETDead:
		detail := strings.TrimSpace(redact.ScrubText(cfg.Warning))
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
			safePAC := redact.ScrubText(redact.StripURLCredentials(cfg.AutoConfigURL))
			detail = fmt.Sprintf("未启用系统代理（直连；检测到 PAC：%s）", safePAC)
		}
		return CheckItem{
			Name:   "网络代理",
			Status: StatusPass,
			Detail: detail,
		}
	}
}

type reachProbeResult struct {
	StatusCode int
	DateHeader string
	AgeHeader  string
	StartedAt  time.Time
	EndedAt    time.Time
}

func checkURLReachable(ctx context.Context, client *http.Client, targetURL string, nowFn func() time.Time) (reachProbeResult, error) {
	if nowFn == nil {
		nowFn = time.Now
	}
	doProbe := func(method string) (reachProbeResult, error) {
		reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, method, targetURL, nil)
		if err != nil {
			return reachProbeResult{}, err
		}
		start := nowFn()
		resp, err := client.Do(req)
		end := nowFn()
		if err != nil {
			return reachProbeResult{}, err
		}
		res := reachProbeResult{
			StatusCode: resp.StatusCode,
			DateHeader: resp.Header.Get("Date"),
			AgeHeader:  resp.Header.Get("Age"),
			StartedAt:  start,
			EndedAt:    end,
		}
		_ = resp.Body.Close()
		return res, nil
	}

	res, err := doProbe(http.MethodHead)
	if err != nil {
		if ctx.Err() != nil {
			return reachProbeResult{}, err
		}
		res, err = doProbe(http.MethodGet)
		if err != nil {
			return reachProbeResult{}, err
		}
	} else if shouldRetryMirrorHeadWithGet(res.StatusCode) && ctx.Err() == nil {
		res, err = doProbe(http.MethodGet)
		if err != nil {
			return reachProbeResult{}, err
		}
	}

	if res.StatusCode == http.StatusProxyAuthRequired {
		return res, fmt.Errorf("HTTP %d (proxy authentication required)", res.StatusCode)
	}
	if isMirrorAccessBlockedStatus(res.StatusCode) {
		return res, fmt.Errorf("HTTP %d (mirror access denied or blocked by firewall/WAF)", res.StatusCode)
	}
	if res.StatusCode >= 500 {
		return res, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return res, nil
}

func shouldRetryMirrorHeadWithGet(code int) bool {
	switch code {
	case http.StatusMethodNotAllowed,
		http.StatusNotImplemented,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusUnavailableForLegalReasons:
		return true
	default:
		return false
	}
}

func isMirrorAccessBlockedStatus(code int) bool {
	switch code {
	case http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusUnavailableForLegalReasons:
		return true
	default:
		return false
	}
}

func evaluateHTTPDateClockSkew(res reachProbeResult) ClockSkewInfo {
	if res.StatusCode < 200 || res.StatusCode >= 400 {
		return ClockSkewInfo{}
	}
	dateStr := strings.TrimSpace(res.DateHeader)
	if dateStr == "" {
		return ClockSkewInfo{}
	}
	parsedDate, err := http.ParseTime(dateStr)
	if err != nil {
		return ClockSkewInfo{}
	}
	serverNow := parsedDate.UTC()

	if ageStr := strings.TrimSpace(res.AgeHeader); ageStr != "" {
		ageSec, err := strconv.ParseInt(ageStr, 10, 64)
		if err != nil || ageSec < 0 || ageSec > maxClockSkewCacheAgeSeconds {
			return ClockSkewInfo{}
		}
		if ageSec > 0 {
			serverNow = serverNow.Add(time.Duration(ageSec) * time.Second)
		}
	}

	localMid := res.StartedAt
	if !res.EndedAt.IsZero() && !res.StartedAt.IsZero() {
		localMid = res.StartedAt.Add(res.EndedAt.Sub(res.StartedAt) / 2)
	}
	offset := localMid.UTC().Sub(serverNow)
	absOffset := offset
	if absOffset < 0 {
		absOffset = -absOffset
	}
	return ClockSkewInfo{
		Checked:       true,
		Skewed:        absOffset > ClockSkewThreshold,
		OffsetSeconds: int64(offset.Round(time.Second) / time.Second),
		Source:        "http_date",
		ServerTime:    serverNow.Format(time.RFC3339),
	}
}

func formatClockOffsetZH(offset time.Duration) string {
	if offset < 0 {
		offset = -offset
	}
	totalSec := int64(offset.Round(time.Second) / time.Second)
	days := totalSec / 86400
	rem := totalSec % 86400
	hours := rem / 3600
	rem %= 3600
	mins := rem / 60
	secs := rem % 60
	switch {
	case days > 0:
		if hours > 0 {
			return fmt.Sprintf("约 %d 天 %d 小时", days, hours)
		}
		return fmt.Sprintf("约 %d 天", days)
	case hours > 0:
		if mins > 0 {
			return fmt.Sprintf("约 %d 小时 %d 分钟", hours, mins)
		}
		return fmt.Sprintf("约 %d 小时", hours)
	case mins > 0:
		if secs > 0 {
			return fmt.Sprintf("约 %d 分 %d 秒", mins, secs)
		}
		return fmt.Sprintf("约 %d 分钟", mins)
	default:
		return fmt.Sprintf("%d 秒", secs)
	}
}

// LookTool searches extraDirs and PATH for name and probes its version via versionArg.
func LookTool(ctx context.Context, name string, extraDirs []string, versionArg string) (string, string, bool) {
	return defaultLookTool(ctx, name, extraDirs, versionArg)
}

func defaultLookTool(ctx context.Context, name string, extraDirs []string, versionArg string) (string, string, bool) {
	pathDirs := pathDirsFromEnv(os.Getenv("PATH"))
	dirs := make([]string, 0, len(extraDirs)+len(pathDirs))
	dirs = append(dirs, extraDirs...)
	dirs = append(dirs, pathDirs...)

	candidates := candidateBinaries(name, dirs)
	seen := map[string]struct{}{}
	probes := 0
	for _, bin := range candidates {
		if ctx.Err() != nil {
			return "", "", false
		}
		clean := filepath.Clean(bin)
		key := clean
		if runtime.GOOS == "windows" {
			key = strings.ToLower(clean)
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}

		info, err := os.Stat(clean)
		if err != nil || info.IsDir() {
			continue
		}
		if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
			continue
		}
		if info.Size() == 0 && info.Mode().IsRegular() {
			continue
		}
		if isWindowsAppsReparseStub(clean, info) {
			continue
		}
		if probes >= maxProbeAttempts {
			break
		}
		probes++

		var args []string
		if versionArg != "" {
			args = []string{versionArg}
		}
		qCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		ver, err := cmdutil.RunVersionProbe(qCtx, clean, args, nil)
		cancel()
		if err != nil {
			continue
		}
		if versionArg != "" && strings.TrimSpace(ver) == "" {
			continue
		}
		return clean, ver, true
	}
	return "", "", false
}

func pathDirsFromEnv(pathEnv string) []string {
	if strings.TrimSpace(pathEnv) == "" {
		return nil
	}
	raw := filepath.SplitList(pathEnv)
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		d := strings.TrimSpace(entry)
		d = strings.Trim(d, `"`)
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		out = append(out, d)
	}
	return out
}

func isWindowsAppsReparseStub(path string, info os.FileInfo) bool {
	return isWindowsAppsReparseStubForOS(runtime.GOOS, path, info)
}

func isWindowsAppsReparseStubForOS(goos, path string, info os.FileInfo) bool {
	if goos != "windows" || info == nil {
		return false
	}
	return info.Size() == 0 && info.Mode()&os.ModeIrregular != 0 && containsWindowsAppsSegment(path)
}

func containsWindowsAppsSegment(path string) bool {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(path)), `\`, "/")
	if norm == "" {
		return false
	}
	parts := strings.Split(norm, "/")
	for i := 0; i < len(parts)-1; i++ {
		if parts[i] == "windowsapps" {
			return true
		}
	}
	return false
}

func candidateBinaries(name string, dirs []string) []string {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	var names []string
	if runtime.GOOS == "windows" {
		ext := strings.ToLower(filepath.Ext(name))
		switch ext {
		case ".exe", ".cmd", ".bat", ".com":
			names = []string{name}
		default:
			if ext != "" {
				names = []string{name, name + ".exe", name + ".cmd", name + ".bat"}
			} else {
				names = []string{name + ".exe", name + ".cmd", name + ".bat"}
			}
		}
	} else {
		names = []string{name}
	}
	var out []string
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" {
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
