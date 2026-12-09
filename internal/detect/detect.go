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
	MinFreeDiskBytes       = 500 * 1024 * 1024 // 500 MiB
	MinNodeMajor           = 18
	DefaultNpmMirror       = "https://registry.npmmirror.com"
	DefaultNodeMirrorIndex = "https://npmmirror.com/mirrors/node/index.json"
	ClockSkewThreshold     = 5 * time.Minute
	maxProbeAttempts       = 8
	windowsTimeSyncFix     = "请打开 Windows「设置 → 时间和语言 → 日期和时间 → 立即同步」校准系统时间后重试。"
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

// ClockSkewInfo records passive system clock skew findings derived from mirror probing.
type ClockSkewInfo struct {
	Checked       bool   `json:"checked"`
	Skewed        bool   `json:"skewed"`
	OffsetSeconds int64  `json:"offset_seconds"`
	Source        string `json:"source"`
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
	Agents          map[string]AgentReport `json:"agents,omitempty"`
	Items           []CheckItem            `json:"items"`
}

// PromoteMirrorFailureBlocking marks mirror reachability (and TLS clock skew) as blocking
// when an installation requires downloading runtimes or agent CLIs.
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

// Options configures host-level environment checks without touching host state in tests.
type Options struct {
	AppHome        string
	TargetHome     string
	MirrorCheckURL string
	HTTPClient     *http.Client
	OSOverride     *OSInfo
	ProxyOverride  *netutil.ProxyConfig
	EnvAuditFn     func(appHome, targetHome string) EnvAudit
	FreeDiskFn     func(path string) (uint64, error)
	LookToolFn     func(ctx context.Context, name string, extraDirs []string, versionArg string) (path string, version string, ok bool)
	NowFn          func() time.Time
	ExePathFn      func() (string, error)
}

// RunHost performs agent-agnostic host environment checks (OS, Windows hygiene,
// disk space, proxy, domestic mirror/TLS reachability & clock skew, and Node.js).
func RunHost(ctx context.Context, opts Options) *Report {
	r := &Report{}

	// 1. OS & Architecture
	if opts.OSOverride != nil {
		r.OS = *opts.OSOverride
	} else {
		r.OS = DetectOS()
	}
	if r.OS.Supported {
		r.Items = append(r.Items, CheckItem{Name: "操作系统", Status: StatusPass, Detail: r.OS.Display})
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

	// 2. Environment Hygiene Audit (ZIP preview, CMD AutoRun, System32 PATH, dir writability)
	auditFn := opts.EnvAuditFn
	if auditFn == nil {
		auditFn = RunEnvAudit
	}
	r.EnvAudit = auditFn(opts.AppHome, opts.TargetHome)
	if opts.ExePathFn != nil {
		if exePath, err := opts.ExePathFn(); err == nil && strings.TrimSpace(exePath) != "" {
			r.EnvAudit.ZipPreview = DetectZipPreviewLaunch(exePath, DefaultTempRoots()...)
		} else {
			r.EnvAudit.ZipPreview = ZipPreviewInfo{}
		}
	}
	appendEnvAuditItems(r, opts)

	// 3. Disk Space
	diskFn := opts.FreeDiskFn
	if diskFn == nil {
		diskFn = FreeDiskBytes
	}
	free, diskErr := diskFn(opts.AppHome)
	r.FreeDiskBytes = free
	switch {
	case diskErr != nil:
		r.Items = append(r.Items, CheckItem{Name: "磁盘空间", Status: StatusWarn, Detail: fmt.Sprintf("未能读取可用空间（%v），将继续尝试。", diskErr)})
	case free < MinFreeDiskBytes:
		r.Items = append(r.Items, CheckItem{
			Name:     "磁盘空间",
			Status:   StatusFail,
			Detail:   fmt.Sprintf("可用空间仅 %.0f MB，低于最低要求 500 MB。", float64(free)/(1024*1024)),
			Fix:      "请清理当前用户目录所在磁盘，至少留出 500 MB 可用空间后重试。",
			Blocking: true,
		})
	default:
		r.Items = append(r.Items, CheckItem{Name: "磁盘空间", Status: StatusPass, Detail: fmt.Sprintf("可用 %.1f GB", float64(free)/(1024*1024*1024))})
	}

	// 4. Proxy (Env / WinINET with dead-proxy fallback)
	var proxyCfg netutil.ProxyConfig
	if opts.ProxyOverride != nil {
		proxyCfg = *opts.ProxyOverride
	} else {
		proxyCfg = netutil.ResolveProxy(ctx)
	}
	r.Proxy = proxyCfg
	r.Items = append(r.Items, buildProxyCheckItem(proxyCfg))

	// 5. Domestic Mirror Reachability & Passive Clock Skew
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
	dateHdr, statusCode, reachErr := checkURLReachable(ctx, client, mirrorURL)
	safeMirror := redact.ScrubText(redact.StripURLCredentials(mirrorURL))
	if reachErr != nil {
		r.MirrorReachable = false
		if netutil.IsClockSkewTLSError(reachErr) {
			r.ClockSkew = ClockSkewInfo{Checked: true, Skewed: true, Source: "tls_cert"}
			r.Items = append(r.Items, CheckItem{
				Name:   "系统时间",
				Status: StatusFail,
				Detail: "HTTPS 证书校验因时间异常失败（证书尚未生效或已过期），本机系统日期或时间可能严重偏差。",
				Fix:    windowsTimeSyncFix,
			})
		}
		cat, hint := netutil.ClassifyNetworkError(reachErr, proxyCfg)
		detail := fmt.Sprintf("无法连接国内镜像 %s（%v）", safeMirror, reachErr)
		if cat != "" {
			detail = fmt.Sprintf("无法连接国内镜像 %s [%s]（%v）", safeMirror, cat, reachErr)
		}
		if hint == "" {
			hint = "请检查本机联网状态、系统时间是否准确，或检查系统代理/防火墙是否拦截了 HTTPS 请求。"
		}
		r.Items = append(r.Items, CheckItem{Name: "国内镜像网络", Status: StatusFail, Detail: detail, Fix: hint})
	} else {
		r.MirrorReachable = true
		r.ClockSkew = evaluateClockSkew(dateHdr, statusCode, nowFn())
		if r.ClockSkew.Skewed {
			dir := "快"
			if r.ClockSkew.OffsetSeconds < 0 {
				dir = "慢"
			}
			r.Items = append(r.Items, CheckItem{
				Name:   "系统时间",
				Status: StatusWarn,
				Detail: fmt.Sprintf("检测到本机系统时间偏差较大（比服务器时间%s%s），可能导致 HTTPS 证书校验失败或接口鉴权异常。", dir, formatClockOffset(r.ClockSkew.OffsetSeconds)),
				Fix:    windowsTimeSyncFix,
			})
		}
		detail := fmt.Sprintf("国内直连正常（%s）", safeMirror)
		if proxyCfg.Mode == netutil.ProxyModeWinINET || proxyCfg.Mode == netutil.ProxyModeEnv {
			detail = fmt.Sprintf("国内镜像连通正常（%s，经代理）", safeMirror)
		}
		r.Items = append(r.Items, CheckItem{Name: "国内镜像网络", Status: StatusPass, Detail: detail})
	}

	// 6. Node.js Runtime
	var extraNodeDirs []string
	if opts.AppHome != "" {
		extraNodeDirs = append(extraNodeDirs, filepath.Join(opts.AppHome, "runtimes", "node"))
	}
	lookFn := opts.LookToolFn
	if lookFn == nil {
		lookFn = LookTool
	}
	if nodePath, nodeVer, ok := lookFn(ctx, "node", extraNodeDirs, "-v"); ok {
		r.NodeFound, r.NodePath, r.NodeVersion = true, nodePath, nodeVer
		r.NodeMajor = ParseNodeMajor(nodeVer)
		if r.NodeMajor >= MinNodeMajor {
			r.Items = append(r.Items, CheckItem{Name: "Node.js 环境", Status: StatusPass, Detail: fmt.Sprintf("已安装 %s（%s）", nodeVer, nodePath)})
		} else {
			r.Items = append(r.Items, CheckItem{Name: "Node.js 环境", Status: StatusWarn, Detail: fmt.Sprintf("已检测到 %s，低于要求的 v%d，将自动从国内镜像安装便携版 Node LTS。", nodeVer, MinNodeMajor)})
		}
	} else {
		r.Items = append(r.Items, CheckItem{Name: "Node.js 环境", Status: StatusWarn, Detail: "未检测到 Node.js，将自动从国内镜像安装免管理员便携版 Node LTS。"})
	}
	return r
}

func appendEnvAuditItems(r *Report, opts Options) {
	audit := r.EnvAudit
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
	if len(audit.CmdAutoRun) > 0 {
		var fixCmds []string
		for _, entry := range audit.CmdAutoRun {
			if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(entry)), "HKLM:") {
				fixCmds = append(fixCmds, `reg delete "HKLM\Software\Microsoft\Command Processor" /v AutoRun /f`)
			} else {
				fixCmds = append(fixCmds, `reg delete "HKCU\Software\Microsoft\Command Processor" /v AutoRun /f`)
			}
		}
		r.Items = append(r.Items, CheckItem{
			Name:   "CMD AutoRun",
			Status: StatusWarn,
			Detail: fmt.Sprintf("检测到注册表存在 CMD AutoRun（%s）；agent-onboard 安装时已绕过 cmd.exe，但可能干扰日常执行批处理脚本。", strings.Join(audit.CmdAutoRun, "；")),
			Fix:    fmt.Sprintf("如遇命令执行异常，可在终端清理 AutoRun 项：%s", strings.Join(fixCmds, " ； ")),
		})
	}
	if r.OS.GOOS == "windows" && !audit.System32InPath {
		r.Items = append(r.Items, CheckItem{
			Name:   "系统目录 PATH",
			Status: StatusWarn,
			Detail: `当前 PATH 环境变量中缺少 %SystemRoot%\System32，可能导致系统自带命令或子进程执行异常。`,
			Fix:    `请在「系统环境变量 → Path」中补回 %SystemRoot%\System32 后重开终端。`,
		})
	}
	var unwritable []string
	if audit.AppHomeWritable != nil && !*audit.AppHomeWritable {
		p := opts.AppHome
		if p == "" {
			p = "应用数据目录"
		}
		unwritable = append(unwritable, p)
	}
	if audit.TargetHomeWritable != nil && !*audit.TargetHomeWritable {
		p := opts.TargetHome
		if p == "" {
			p = "配置目录"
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
		if addr != "" {
			return CheckItem{Name: "网络代理", Status: StatusPass, Detail: fmt.Sprintf("已使用环境变量代理（%s）", addr)}
		}
		return CheckItem{Name: "网络代理", Status: StatusPass, Detail: "已使用环境变量代理"}
	case netutil.ProxyModeWinINET:
		addr := cfg.HTTPSProxy
		if addr == "" {
			addr = cfg.HTTPProxy
		}
		if addr == "" {
			addr = cfg.ProbeTarget
		}
		return CheckItem{Name: "网络代理", Status: StatusPass, Detail: fmt.Sprintf("已识别 Windows 系统代理（%s），端口连通正常", redact.ScrubText(redact.StripURLCredentials(addr)))}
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
		if cfg.AutoConfigURL != "" {
			return CheckItem{Name: "网络代理", Status: StatusPass, Detail: fmt.Sprintf("未启用系统代理（直连；检测到 PAC：%s）", redact.ScrubText(redact.StripURLCredentials(cfg.AutoConfigURL)))}
		}
		return CheckItem{Name: "网络代理", Status: StatusPass, Detail: "未启用系统代理（直连）"}
	}
}

func checkURLReachable(ctx context.Context, client *http.Client, targetURL string) (dateHeader string, statusCode int, err error) {
	probe := func(method string) (string, int, error) {
		reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, method, targetURL, nil)
		if err != nil {
			return "", 0, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return "", 0, err
		}
		d := resp.Header.Get("Date")
		code := resp.StatusCode
		_ = resp.Body.Close()
		return d, code, nil
	}

	dateHeader, statusCode, err = probe(http.MethodHead)
	if err != nil {
		if ctx.Err() != nil {
			return "", 0, err
		}
		dateHeader, statusCode, err = probe(http.MethodGet)
		if err != nil {
			return "", 0, err
		}
	} else if ctx.Err() == nil && (statusCode == http.StatusMethodNotAllowed || statusCode == http.StatusNotImplemented ||
		statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden || statusCode == http.StatusUnavailableForLegalReasons) {
		dateHeader, statusCode, err = probe(http.MethodGet)
		if err != nil {
			return "", 0, err
		}
	}

	switch {
	case statusCode == http.StatusProxyAuthRequired:
		return dateHeader, statusCode, fmt.Errorf("HTTP %d (proxy authentication required)", statusCode)
	case statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden || statusCode == http.StatusUnavailableForLegalReasons:
		return dateHeader, statusCode, fmt.Errorf("HTTP %d (mirror access denied or blocked by firewall/WAF)", statusCode)
	case statusCode >= 500:
		return dateHeader, statusCode, fmt.Errorf("HTTP %d", statusCode)
	default:
		return dateHeader, statusCode, nil
	}
}

func evaluateClockSkew(dateHeader string, statusCode int, localNow time.Time) ClockSkewInfo {
	if statusCode < 200 || statusCode >= 400 || strings.TrimSpace(dateHeader) == "" {
		return ClockSkewInfo{}
	}
	serverTime, err := http.ParseTime(strings.TrimSpace(dateHeader))
	if err != nil {
		return ClockSkewInfo{}
	}
	offset := localNow.UTC().Sub(serverTime.UTC())
	abs := offset
	if abs < 0 {
		abs = -abs
	}
	return ClockSkewInfo{
		Checked:       true,
		Skewed:        abs > ClockSkewThreshold,
		OffsetSeconds: int64(offset.Round(time.Second) / time.Second),
		Source:        "http_date",
		ServerTime:    serverTime.UTC().Format(time.RFC3339),
	}
}

func formatClockOffset(sec int64) string {
	if sec < 0 {
		sec = -sec
	}
	switch {
	case sec >= 86400:
		return fmt.Sprintf("约 %d 天", sec/86400)
	case sec >= 3600:
		return fmt.Sprintf("约 %d 小时", sec/3600)
	default:
		return fmt.Sprintf("约 %d 分钟", max(1, sec/60))
	}
}

// LookTool searches extraDirs and PATH for name and probes its version via versionArg.
func LookTool(ctx context.Context, name string, extraDirs []string, versionArg string) (string, string, bool) {
	var dirs []string
	dirs = append(dirs, extraDirs...)
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		if d := strings.TrimSpace(strings.Trim(strings.TrimSpace(entry), `"`)); d != "" {
			dirs = append(dirs, d)
		}
	}

	seen := map[string]struct{}{}
	probes := 0
	for _, bin := range candidateBinaries(name, dirs) {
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
		if err != nil || info.IsDir() || (runtime.GOOS != "windows" && info.Mode()&0o111 == 0) {
			continue
		}
		if (info.Size() == 0 && info.Mode().IsRegular()) || isWindowsAppsReparseStubForOS(runtime.GOOS, clean, info) {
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
		if err != nil || (versionArg != "" && strings.TrimSpace(ver) == "") {
			continue
		}
		return clean, ver, true
	}
	return "", "", false
}

func isWindowsAppsReparseStubForOS(goos, path string, info os.FileInfo) bool {
	if goos != "windows" || info == nil || info.Size() != 0 || info.Mode()&os.ModeIrregular == 0 {
		return false
	}
	parts := strings.Split(strings.ReplaceAll(strings.ToLower(strings.TrimSpace(path)), `\`, "/"), "/")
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
	names := []string{name}
	if runtime.GOOS == "windows" {
		switch strings.ToLower(filepath.Ext(name)) {
		case ".exe", ".cmd", ".bat", ".com":
		case "":
			names = []string{name + ".exe", name + ".cmd", name + ".bat"}
		default:
			names = []string{name, name + ".exe", name + ".cmd", name + ".bat"}
		}
	}
	var out []string
	for _, d := range dirs {
		if d = strings.TrimSpace(d); d != "" {
			for _, n := range names {
				out = append(out, filepath.Join(d, n))
			}
		}
	}
	return out
}

// ParseNodeMajor parses major version number from strings like "v22.14.0" or "20.11.1".
func ParseNodeMajor(version string) int {
	s := strings.TrimLeft(strings.TrimSpace(version), "vV")
	majorStr, _, _ := strings.Cut(s, ".")
	n, _ := strconv.Atoi(majorStr)
	return n
}
