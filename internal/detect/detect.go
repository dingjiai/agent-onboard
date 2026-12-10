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
	MinFreeDiskBytes       = 500 * 1024 * 1024
	MinNodeMajor           = 18
	CheckNameNodeJS        = "Node.js"
	DefaultNpmMirror       = "https://registry.npmmirror.com"
	DefaultNodeMirrorIndex = "https://npmmirror.com/mirrors/node/index.json"
	ClockSkewThreshold     = 5 * time.Minute
	mirrorProbeTimeout     = 3 * time.Second
	maxProbeAttempts       = 8
	windowsTimeSyncFix     = "请打开 Windows「设置 → 时间和语言 → 日期和时间 → 立即同步」校准系统时间后重试。"
)

type Status string

const (
	StatusPass Status = "pass"
	StatusWarn Status = "warn"
	StatusFail Status = "fail"
)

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

type CheckItem struct {
	Name     string `json:"name"`
	Status   Status `json:"status"`
	Detail   string `json:"detail"`
	Fix      string `json:"fix,omitempty"`
	Blocking bool   `json:"blocking,omitempty"`
}

type ClockSkewInfo struct {
	Checked       bool   `json:"checked"`
	Skewed        bool   `json:"skewed"`
	OffsetSeconds int64  `json:"offset_seconds"`
	Source        string `json:"source"`
	ServerTime    string `json:"server_time,omitempty"`
}

type AgentReport struct {
	AgentID        string `json:"agent_id"`
	Installed      bool   `json:"installed"`
	Version        string `json:"version,omitempty"`
	BinaryPath     string `json:"binary_path,omitempty"`
	CompanionFound bool   `json:"companion_found,omitempty"`
	CompanionPath  string `json:"companion_path,omitempty"`
	Configured     bool   `json:"configured,omitempty"`
}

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

func (r *Report) HasBlockingFailure() bool {
	for _, item := range r.Items {
		if item.Blocking && item.Status == StatusFail {
			return true
		}
	}
	return false
}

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
				Name: "原生架构提示", Status: StatusWarn,
				Detail: fmt.Sprintf("当前正在 %s 宿主机上模拟运行 %s 版本，建议改用原生 windows/%s 版本以获得更好兼容性与性能。", r.OS.HostArch, r.OS.GOARCH, r.OS.HostArch),
				Fix:    fmt.Sprintf("建议下载并运行原生 windows/%s 版本的 agent-onboard。", r.OS.HostArch),
			})
		}
	} else {
		r.Items = append(r.Items, CheckItem{
			Name: "操作系统", Status: StatusFail, Detail: r.OS.Reason,
			Fix: "请更换至 Windows 10 或 Windows 11（64 位）系统后再使用本工具。", Blocking: true,
		})
	}

	// 2. Environment Hygiene Audit
	if opts.EnvAuditFn != nil {
		r.EnvAudit = opts.EnvAuditFn(opts.AppHome, opts.TargetHome)
		if opts.ExePathFn != nil {
			if exePath, err := opts.ExePathFn(); err == nil && strings.TrimSpace(exePath) != "" {
				r.EnvAudit.ZipPreview = DetectZipPreviewLaunch(exePath, DefaultTempRoots()...)
			} else {
				r.EnvAudit.ZipPreview = ZipPreviewInfo{}
			}
		}
	} else {
		r.EnvAudit = runEnvAuditWithExe(opts.AppHome, opts.TargetHome, opts.ExePathFn)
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
			Name: "磁盘空间", Status: StatusFail,
			Detail: fmt.Sprintf("可用空间仅 %.0f MB，低于最低要求 500 MB。", float64(free)/(1024*1024)),
			Fix:    "请清理当前用户目录所在磁盘，至少留出 500 MB 可用空间后重试。", Blocking: true,
		})
	default:
		r.Items = append(r.Items, CheckItem{Name: "磁盘空间", Status: StatusPass, Detail: fmt.Sprintf("可用 %.1f GB", float64(free)/(1024*1024*1024))})
	}

	// 4. Proxy
	proxyCfg := netutil.ProxyConfig{}
	if opts.ProxyOverride != nil {
		proxyCfg = *opts.ProxyOverride
	} else {
		proxyCfg = netutil.ResolveProxy(ctx)
	}
	r.Proxy = proxyCfg
	r.Items = append(r.Items, buildProxyCheckItem(proxyCfg))

	// 5 & 6. Run Domestic Mirror Reachability concurrently with local Node.js Runtime detection.
	mirrorURL := opts.MirrorCheckURL
	if mirrorURL == "" {
		mirrorURL = DefaultNpmMirror
	}
	client := opts.HTTPClient
	createdClient := false
	if client == nil {
		client = netutil.NewHTTPClient(mirrorProbeTimeout, proxyCfg)
		createdClient = true
	}
	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}

	type mirrorResult struct {
		dateHdr    string
		statusCode int
		err        error
	}
	mirrorCh := make(chan mirrorResult, 1)
	go func() {
		if createdClient {
			defer client.CloseIdleConnections()
		}
		d, code, err := checkURLReachable(ctx, client, mirrorURL)
		mirrorCh <- mirrorResult{dateHdr: d, statusCode: code, err: err}
	}()

	var extraNodeDirs []string
	if opts.AppHome != "" {
		nodeRoot := filepath.Join(opts.AppHome, "runtimes", "node")
		extraNodeDirs = []string{nodeRoot, filepath.Join(nodeRoot, "bin")}
	}
	var (
		nodePath string
		nodeVer  string
		nodeOK   bool
	)
	if opts.LookToolFn != nil {
		nodePath, nodeVer, nodeOK = opts.LookToolFn(ctx, "node", extraNodeDirs, "-v")
	} else {
		nodePath, nodeVer, nodeOK = lookBestNode(ctx, extraNodeDirs)
	}

	mr := <-mirrorCh
	dateHdr, statusCode, reachErr := mr.dateHdr, mr.statusCode, mr.err
	safeMirror := redact.ScrubText(redact.StripURLCredentials(mirrorURL))
	if reachErr != nil {
		if netutil.IsClockSkewTLSError(reachErr) {
			r.ClockSkew = ClockSkewInfo{Checked: true, Skewed: true, Source: "tls_cert"}
			r.Items = append(r.Items, CheckItem{Name: "系统时间", Status: StatusFail, Detail: "HTTPS 证书校验因时间异常失败（证书尚未生效或已过期），本机系统日期或时间可能严重偏差。", Fix: windowsTimeSyncFix})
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
			dir, sec := "快", r.ClockSkew.OffsetSeconds
			if sec < 0 {
				dir, sec = "慢", -sec
			}
			span := fmt.Sprintf("约 %d 分钟", max(1, sec/60))
			if sec >= 86400 {
				span = fmt.Sprintf("约 %d 天", sec/86400)
			} else if sec >= 3600 {
				span = fmt.Sprintf("约 %d 小时", sec/3600)
			}
			r.Items = append(r.Items, CheckItem{Name: "系统时间", Status: StatusWarn, Detail: fmt.Sprintf("检测到本机系统时间偏差较大（比服务器时间%s%s），可能导致 HTTPS 证书校验失败或接口鉴权异常。", dir, span), Fix: windowsTimeSyncFix})
		}
		detail := fmt.Sprintf("国内直连正常（%s）", safeMirror)
		if proxyCfg.Mode == netutil.ProxyModeWinINET || proxyCfg.Mode == netutil.ProxyModeEnv {
			detail = fmt.Sprintf("国内镜像连通正常（%s，经代理）", safeMirror)
		}
		r.Items = append(r.Items, CheckItem{Name: "国内镜像网络", Status: StatusPass, Detail: detail})
	}

	if nodeOK {
		r.NodeFound, r.NodePath, r.NodeVersion, r.NodeMajor = true, nodePath, nodeVer, ParseNodeMajor(nodeVer)
		if r.NodeMajor >= MinNodeMajor {
			r.Items = append(r.Items, CheckItem{Name: CheckNameNodeJS, Status: StatusPass, Detail: fmt.Sprintf("已安装 %s（%s）", nodeVer, nodePath)})
		} else {
			r.Items = append(r.Items, CheckItem{Name: CheckNameNodeJS, Status: StatusWarn, Detail: fmt.Sprintf("已检测到 %s，低于要求的 v%d，将自动从国内镜像安装便携版 Node LTS。", nodeVer, MinNodeMajor)})
		}
	} else {
		r.Items = append(r.Items, CheckItem{Name: CheckNameNodeJS, Status: StatusWarn, Detail: "未检测到 Node.js，将自动从国内镜像安装免管理员便携版 Node LTS。"})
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
			Name: "运行位置", Status: StatusWarn,
			Detail: fmt.Sprintf("检测到当前是从压缩包预览临时目录直接运行 agent-onboard.exe（%s），关闭压缩软件后临时目录可能被清理；自动安装时会将工具复制到 %%LOCALAPPDATA%%\\agent-onboard\\bin，但在线更新（update）将拒绝在预览临时目录内执行。", archiver),
			Fix:    `建议先将压缩包完整解压到普通目录（如桌面或下载文件夹）后再双击运行；若已完成安装，后续可直接运行 %LOCALAPPDATA%\agent-onboard\bin\agent-onboard.exe。`,
		})
	}
	if len(audit.CmdAutoRun) > 0 {
		var fixCmds []string
		for _, entry := range audit.CmdAutoRun {
			hive := "HKCU"
			if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(entry)), "HKLM:") {
				hive = "HKLM"
			}
			fixCmds = append(fixCmds, fmt.Sprintf(`reg delete "%s\Software\Microsoft\Command Processor" /v AutoRun /f`, hive))
		}
		r.Items = append(r.Items, CheckItem{
			Name: "CMD AutoRun", Status: StatusWarn,
			Detail: fmt.Sprintf("检测到注册表存在 CMD AutoRun（%s）；agent-onboard 安装时已绕过 cmd.exe，但可能干扰日常执行批处理脚本。", strings.Join(audit.CmdAutoRun, "；")),
			Fix:    fmt.Sprintf("如遇命令执行异常，可在终端清理 AutoRun 项：%s", strings.Join(fixCmds, " ； ")),
		})
	}
	if r.OS.GOOS == "windows" && !audit.System32InPath {
		r.Items = append(r.Items, CheckItem{
			Name: "系统目录 PATH", Status: StatusWarn,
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
			Name: "目录写入权限", Status: StatusFail,
			Detail: fmt.Sprintf("以下目录无写入权限：%s", joined),
			Fix:    fmt.Sprintf("请检查目录写权限或安全软件（如 Windows 受控文件夹访问）是否阻止写入：%s", joined), Blocking: true,
		})
	}
}

func buildProxyCheckItem(cfg netutil.ProxyConfig) CheckItem {
	addr := cfg.HTTPSProxy
	if addr == "" {
		addr = cfg.HTTPProxy
	}
	switch cfg.Mode {
	case netutil.ProxyModeEnv:
		if safe := redact.ScrubText(redact.StripURLCredentials(addr)); safe != "" {
			return CheckItem{Name: "网络代理", Status: StatusPass, Detail: fmt.Sprintf("已使用环境变量代理（%s）", safe)}
		}
		return CheckItem{Name: "网络代理", Status: StatusPass, Detail: "已使用环境变量代理"}
	case netutil.ProxyModeWinINET:
		if addr == "" {
			addr = cfg.ProbeTarget
		}
		return CheckItem{Name: "网络代理", Status: StatusPass, Detail: fmt.Sprintf("已识别 Windows 系统代理（%s），端口连通正常", redact.ScrubText(redact.StripURLCredentials(addr)))}
	case netutil.ProxyModeWinINETDead:
		detail := strings.TrimSpace(redact.ScrubText(cfg.Warning))
		if detail == "" {
			detail = "检测到 Windows 系统代理但端口无响应，已自动回退直连。"
		}
		return CheckItem{Name: "网络代理", Status: StatusWarn, Detail: detail, Fix: "请重新启动代理软件，或关闭 Windows 设置中的「使用代理服务器」开关；本工具已自动回退直连。"}
	default:
		if cfg.AutoConfigURL != "" {
			return CheckItem{Name: "网络代理", Status: StatusPass, Detail: fmt.Sprintf("未启用系统代理（直连；检测到 PAC：%s）", redact.ScrubText(redact.StripURLCredentials(cfg.AutoConfigURL)))}
		}
		return CheckItem{Name: "网络代理", Status: StatusPass, Detail: "未启用系统代理（直连）"}
	}
}

func checkURLReachable(ctx context.Context, client *http.Client, targetURL string) (string, int, error) {
	totalCtx, cancelTotal := context.WithTimeout(ctx, mirrorProbeTimeout)
	defer cancelTotal()
	probe := func(method string) (string, int, error) {
		req, err := http.NewRequestWithContext(totalCtx, method, targetURL, nil)
		if err != nil {
			return "", 0, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return "", 0, err
		}
		d, code := resp.Header.Get("Date"), resp.StatusCode
		_ = resp.Body.Close()
		return d, code, nil
	}

	dateHdr, code, err := probe(http.MethodHead)
	if err != nil {
		if totalCtx.Err() != nil {
			return "", 0, err
		}
		if dateHdr, code, err = probe(http.MethodGet); err != nil {
			return "", 0, err
		}
	} else if totalCtx.Err() == nil && (code == http.StatusMethodNotAllowed || code == http.StatusNotImplemented ||
		code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusUnavailableForLegalReasons) {
		if dateHdr, code, err = probe(http.MethodGet); err != nil {
			return "", 0, err
		}
	}

	switch {
	case code == http.StatusProxyAuthRequired:
		return dateHdr, code, fmt.Errorf("HTTP %d (proxy authentication required)", code)
	case code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusUnavailableForLegalReasons:
		return dateHdr, code, fmt.Errorf("HTTP %d (mirror access denied or blocked by firewall/WAF)", code)
	case code >= 500:
		return dateHdr, code, fmt.Errorf("HTTP %d", code)
	default:
		return dateHdr, code, nil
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
		Checked: true, Skewed: abs > ClockSkewThreshold,
		OffsetSeconds: int64(offset.Round(time.Second) / time.Second),
		Source:        "http_date", ServerTime: serverTime.UTC().Format(time.RFC3339),
	}
}

func LookTool(ctx context.Context, name string, extraDirs []string, versionArg string) (string, string, bool) {
	return lookToolMatching(ctx, name, extraDirs, versionArg, nil)
}

func lookBestNode(ctx context.Context, extraDirs []string) (string, string, bool) {
	var bestPath, bestVer string
	bestMajor := -1
	path, ver, ok := lookToolMatching(ctx, "node", extraDirs, "-v", func(p, v string) bool {
		major := ParseNodeMajor(v)
		if major > bestMajor {
			bestPath, bestVer, bestMajor = p, v, major
		}
		return major >= MinNodeMajor
	})
	if ok {
		return path, ver, true
	}
	if bestPath != "" {
		return bestPath, bestVer, true
	}
	return "", "", false
}

func lookToolMatching(ctx context.Context, name string, extraDirs []string, versionArg string, accept func(path, ver string) bool) (string, string, bool) {
	dirs := append([]string{}, extraDirs...)
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		if d := strings.TrimSpace(strings.Trim(strings.TrimSpace(entry), `"`)); d != "" {
			dirs = append(dirs, d)
		}
	}
	seen := map[string]bool{}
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
		if seen[key] {
			continue
		}
		seen[key] = true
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
		if accept != nil && !accept(clean, ver) {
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
	if name = strings.TrimSpace(name); name == "" {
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

func ParseNodeMajor(version string) int {
	majorStr, _, _ := strings.Cut(strings.TrimLeft(strings.TrimSpace(version), "vV"), ".")
	n, _ := strconv.Atoi(majorStr)
	return n
}
