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

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/redact"
)

const (
	MinFreeDiskBytes   = 1536 * 1024 * 1024 // 1.5 GB threshold for doctor & CLI install preflight (Node + CLI ~730 MB + staging/cache)
	MinNodeMajor       = 18
	CheckNameNodeJS    = "Node.js"
	ClockSkewThreshold = 5 * time.Minute
	mirrorProbeTimeout = 5 * time.Second
	maxProbeAttempts   = 8

	CheckIDOS                  = "os"
	CheckIDArch                = "arch"
	CheckIDMirror              = "mirror"
	CheckIDClock               = "clock"
	CheckIDDisk                = "disk"
	CheckIDProxy               = "proxy"
	CheckIDNode                = "nodejs"
	CheckIDRunLocation         = "run_location"
	CheckIDCmdAutoRun          = "cmd_autorun"
	CheckIDSystem32Path        = "system32_path"
	CheckIDWritable            = "dir_writable"
	CheckIDRegistryEnvConflict = "registry_env_conflict"
)

// DefaultMirrorCheckURLs is the global candidate pool probed concurrently by RunHost
// when neither MirrorCheckURL nor MirrorCheckURLs is explicitly provided.
var DefaultMirrorCheckURLs = catalog.DefaultNpmRegistries

func windowsTimeSyncFix() string {
	return i18n.T(
		"请打开 Windows「设置 → 时间和语言 → 日期和时间 → 立即同步」校准系统时间后重试。",
		"Open Windows Settings -> Time & language -> Date & time -> Sync now, then retry.",
	)
}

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
	ID       string `json:"id,omitempty"`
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
	AgentID         string `json:"agent_id"`
	Installed       bool   `json:"installed"`
	Version         string `json:"version,omitempty"`
	BinaryPath      string `json:"binary_path,omitempty"`
	Configured      bool   `json:"configured,omitempty"`
	CredentialState string `json:"credential_state,omitempty"`
	OAuthConfigured bool   `json:"oauth_configured,omitempty"`
	ConflictReason  string `json:"conflict_reason,omitempty"`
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
		isMirror := r.Items[i].ID == CheckIDMirror || (r.Items[i].ID == "" && r.Items[i].Name == "国内镜像网络")
		isClockFail := (r.Items[i].ID == CheckIDClock || (r.Items[i].ID == "" && r.Items[i].Name == "系统时间")) && r.Items[i].Status == StatusFail
		if isMirror || isClockFail {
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
	AppHome         string
	TargetHome      string
	MirrorCheckURL  string
	MirrorCheckURLs []string
	HTTPClient      *http.Client
	OSOverride      *OSInfo
	ProxyOverride   *netutil.ProxyConfig
	EnvAuditFn      func(appHome, targetHome string) EnvAudit
	FreeDiskFn      func(path string) (uint64, error)
	LookToolFn      func(ctx context.Context, name string, extraDirs []string, versionArg string) (path string, version string, ok bool)
	NowFn           func() time.Time
	ExePathFn       func() (string, error)
	MinNodeMajor    int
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
		r.Items = append(r.Items, CheckItem{ID: CheckIDOS, Name: i18n.T("操作系统", "Operating System"), Status: StatusPass, Detail: r.OS.Display})
		if r.OS.Emulated && r.OS.HostArch != "" {
			r.Items = append(r.Items, CheckItem{
				ID:     CheckIDArch,
				Name:   i18n.T("原生架构提示", "Native Architecture"),
				Status: StatusWarn,
				Detail: i18n.Tf(
					"当前正在 %[1]s 宿主机上模拟运行 %[2]s 版本，建议改用原生 %[3]s/%[1]s 版本以获得更好兼容性与性能。",
					"Running %[2]s binary under emulation on a %[1]s host; use the native %[3]s/%[1]s build for better compatibility and performance.",
					r.OS.HostArch, r.OS.GOARCH, r.OS.GOOS,
				),
				Fix: i18n.Tf(
					"建议下载并运行原生 %s/%s 版本的 agent-onboard。",
					"Download and run the native %s/%s build of agent-onboard.",
					r.OS.GOOS, r.OS.HostArch,
				),
			})
		}
	} else {
		r.Items = append(r.Items, CheckItem{
			ID:     CheckIDOS,
			Name:   i18n.T("操作系统", "Operating System"),
			Status: StatusFail,
			Detail: r.OS.Reason,
			Fix: i18n.T(
				"请更换至 Windows 10 或 Windows 11（64 位）系统后再使用本工具。",
				"Use 64-bit Windows 10 or Windows 11 before running this tool.",
			),
			Blocking: true,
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
		r.Items = append(r.Items, CheckItem{
			ID:     CheckIDDisk,
			Name:   i18n.T("磁盘空间", "Disk Space"),
			Status: StatusWarn,
			Detail: i18n.Tf("未能读取可用空间（%v），将继续尝试。", "Unable to read free disk space (%v); continuing.", diskErr),
		})
	case free < MinFreeDiskBytes:
		r.Items = append(r.Items, CheckItem{
			ID:     CheckIDDisk,
			Name:   i18n.T("磁盘空间", "Disk Space"),
			Status: StatusFail,
			Detail: i18n.Tf("可用空间仅 %.0f MB，低于最低要求 1.5 GB。", "Only %.0f MB free, below the 1.5 GB minimum.", float64(free)/(1024*1024)),
			Fix: i18n.T(
				"请清理当前用户目录所在磁盘，至少留出 1.5 GB 可用空间后重试。",
				"Free at least 1.5 GB on the drive containing your user profile, then retry.",
			),
			Blocking: true,
		})
	default:
		r.Items = append(r.Items, CheckItem{
			ID:     CheckIDDisk,
			Name:   i18n.T("磁盘空间", "Disk Space"),
			Status: StatusPass,
			Detail: i18n.Tf("可用 %.1f GB", "%.1f GB free", float64(free)/(1024*1024*1024)),
		})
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

	// 5 & 6. Run Package Registry Reachability concurrently with local Node.js Runtime detection.
	explicitMirrorURL := strings.TrimSpace(opts.MirrorCheckURL)
	var mirrorCandidates []string
	usedDefaultPool := false
	if explicitMirrorURL == "" {
		if len(opts.MirrorCheckURLs) > 0 {
			mirrorCandidates = append([]string(nil), opts.MirrorCheckURLs...)
		} else {
			usedDefaultPool = true
			for _, u := range DefaultMirrorCheckURLs {
				mirrorCandidates = append(mirrorCandidates, catalog.NpmRegistryProbeURL(u))
			}
		}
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
		url        string
		probedURLs []string
		dateHdr    string
		statusCode int
		err        error
	}
	mirrorCh := make(chan mirrorResult, 1)
	go func() {
		if createdClient {
			defer client.CloseIdleConnections()
		}
		if explicitMirrorURL != "" {
			probeCtx, cancel := context.WithTimeout(ctx, mirrorProbeTimeout)
			res := netutil.ProbeURL(probeCtx, client, explicitMirrorURL)
			cancel()
			mirrorCh <- mirrorResult{
				url:        explicitMirrorURL,
				dateHdr:    res.DateHeader,
				statusCode: res.StatusCode,
				err:        res.Err,
			}
			return
		}
		res, err := netutil.RaceFirstReachable(ctx, client, mirrorCandidates, mirrorProbeTimeout)
		chosenURL := res.URL
		if chosenURL == "" && len(mirrorCandidates) > 0 {
			chosenURL = mirrorCandidates[0]
		}
		probed := make([]string, 0, len(mirrorCandidates))
		for _, cand := range mirrorCandidates {
			if usedDefaultPool {
				cand = strings.TrimSuffix(cand, "/-/ping")
			}
			probed = append(probed, cand)
		}
		if usedDefaultPool {
			chosenURL = strings.TrimSuffix(chosenURL, "/-/ping")
		}
		mirrorCh <- mirrorResult{
			url:        chosenURL,
			probedURLs: probed,
			dateHdr:    res.DateHeader,
			statusCode: res.StatusCode,
			err:        err,
		}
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
		nodePath, nodeVer, nodeOK = LookBestNode(ctx, extraNodeDirs)
	}

	mr := <-mirrorCh
	dateHdr, statusCode, reachErr := mr.dateHdr, mr.statusCode, mr.err
	safeMirror := redact.ScrubText(redact.StripURLCredentials(mr.url))
	if reachErr != nil {
		if netutil.IsClockSkewTLSError(reachErr) {
			r.ClockSkew = ClockSkewInfo{Checked: true, Skewed: true, Source: "tls_cert"}
			r.Items = append(r.Items, CheckItem{
				ID:     CheckIDClock,
				Name:   i18n.T("系统时间", "System Clock"),
				Status: StatusFail,
				Detail: i18n.T(
					"HTTPS 证书校验因时间异常失败（证书尚未生效或已过期），本机系统日期或时间可能严重偏差。",
					"HTTPS certificate validation failed due to clock skew (not yet valid or expired). Your system date/time may be severely off.",
				),
				Fix: windowsTimeSyncFix(),
			})
		}
		cat, hint := netutil.ClassifyNetworkError(reachErr, proxyCfg)
		var detail string
		if len(mr.probedURLs) > 1 {
			safeList := make([]string, 0, len(mr.probedURLs))
			for _, u := range mr.probedURLs {
				safeList = append(safeList, redact.ScrubText(redact.StripURLCredentials(u)))
			}
			joined := strings.Join(safeList, ", ")
			detail = i18n.Tf("全部 %d 个软件源均不可达（%s；主错误：%v）", "All %d package registries unreachable (%s; primary error: %v)", len(safeList), joined, reachErr)
			if cat != "" {
				detail = i18n.Tf("全部 %d 个软件源均不可达 [%s]（%s；主错误：%v）", "All %d package registries unreachable [%s] (%s; primary error: %v)", len(safeList), cat, joined, reachErr)
			}
		} else {
			detail = i18n.Tf("无法连接软件源 %s（%v）", "Unable to reach package registry %s (%v)", safeMirror, reachErr)
			if cat != "" {
				detail = i18n.Tf("无法连接软件源 %s [%s]（%v）", "Unable to reach package registry %s [%s] (%v)", safeMirror, cat, reachErr)
			}
		}
		if hint == "" {
			hint = i18n.T(
				"请检查本机联网状态、系统时间是否准确，或检查系统代理/防火墙是否拦截了 HTTPS 请求。",
				"Check your network connection, system clock, and whether a proxy or firewall is blocking HTTPS traffic.",
			)
		}
		r.Items = append(r.Items, CheckItem{ID: CheckIDMirror, Name: i18n.T("软件源网络", "Package Registry"), Status: StatusFail, Detail: detail, Fix: hint})
	} else {
		r.MirrorReachable = true
		r.ClockSkew = evaluateClockSkew(dateHdr, statusCode, nowFn())
		if r.ClockSkew.Skewed {
			dirZH, dirEN, sec := "快", "ahead by", r.ClockSkew.OffsetSeconds
			if sec < 0 {
				dirZH, dirEN, sec = "慢", "behind by", -sec
			}
			spanZH := fmt.Sprintf("约 %d 分钟", max(1, sec/60))
			spanEN := fmt.Sprintf("~%d min", max(1, sec/60))
			if sec >= 86400 {
				spanZH = fmt.Sprintf("约 %d 天", sec/86400)
				spanEN = fmt.Sprintf("~%d days", sec/86400)
			} else if sec >= 3600 {
				spanZH = fmt.Sprintf("约 %d 小时", sec/3600)
				spanEN = fmt.Sprintf("~%d hr", sec/3600)
			}
			r.Items = append(r.Items, CheckItem{
				ID:     CheckIDClock,
				Name:   i18n.T("系统时间", "System Clock"),
				Status: StatusWarn,
				Detail: i18n.T(
					fmt.Sprintf("检测到本机系统时间偏差较大（比服务器时间%s%s），可能导致 HTTPS 证书校验失败或接口鉴权异常。", dirZH, spanZH),
					fmt.Sprintf("System clock skew detected (%s %s vs server time), which may cause HTTPS certificate or API auth errors.", dirEN, spanEN),
				),
				Fix: windowsTimeSyncFix(),
			})
		}
		detail := i18n.Tf("连通正常（%s）", "Reachable (%s)", safeMirror)
		if proxyCfg.Mode == netutil.ProxyModeWinINET || proxyCfg.Mode == netutil.ProxyModeEnv {
			detail = i18n.Tf("连通正常（%s，经代理）", "Reachable via proxy (%s)", safeMirror)
		}
		r.Items = append(r.Items, CheckItem{ID: CheckIDMirror, Name: i18n.T("软件源网络", "Package Registry"), Status: StatusPass, Detail: detail})
	}

	if nodeOK {
		r.NodeFound, r.NodePath, r.NodeVersion, r.NodeMajor = true, nodePath, nodeVer, ParseNodeMajor(nodeVer)
		minNodeMajor := opts.MinNodeMajor
		if minNodeMajor <= 0 {
			minNodeMajor = MinNodeMajor
		}
		if r.NodeMajor >= minNodeMajor {
			r.Items = append(r.Items, CheckItem{
				ID:     CheckIDNode,
				Name:   CheckNameNodeJS,
				Status: StatusPass,
				Detail: i18n.Tf("已安装 %s（%s）", "Installed %s (%s)", nodeVer, nodePath),
			})
		} else {
			r.Items = append(r.Items, CheckItem{
				ID:     CheckIDNode,
				Name:   CheckNameNodeJS,
				Status: StatusWarn,
				Detail: i18n.Tf(
					"已检测到 %s（%s），低于要求的 v%d，请更新这份 Node.js。",
					"Detected %s (%s), below required v%d+. Update this Node.js installation.",
					nodeVer, nodePath, minNodeMajor,
				),
			})
		}
	} else {
		r.Items = append(r.Items, CheckItem{
			ID:     CheckIDNode,
			Name:   CheckNameNodeJS,
			Status: StatusWarn,
			Detail: i18n.T(
				"未检测到 Node.js，将自动优选高速软件源安装免管理员便携版 Node LTS。",
				"Node.js not detected; a portable Node LTS runtime will be installed automatically without admin privileges.",
			),
		})
	}
	return r
}

func appendEnvAuditItems(r *Report, opts Options) {
	audit := r.EnvAudit
	if audit.ZipPreview.Detected {
		archiver := strings.TrimSpace(audit.ZipPreview.Archiver)
		if archiver == "" {
			archiver = i18n.T("压缩包预览", "Archive Preview")
		}
		r.Items = append(r.Items, CheckItem{
			ID:     CheckIDRunLocation,
			Name:   i18n.T("运行位置", "Launch Location"),
			Status: StatusWarn,
			Detail: i18n.Tf(
				"检测到当前是从压缩包预览临时目录直接运行 agent-onboard.exe（%s），关闭压缩软件后临时目录可能被清理；自动安装时会将工具复制到 %%LOCALAPPDATA%%\\agent-onboard\\bin，但在线更新（update）将拒绝在预览临时目录内执行。",
				"Running agent-onboard.exe directly from a temporary archive preview folder (%s), which may be cleaned up when the archiver closes. Installation copies the binary to %%LOCALAPPDATA%%\\agent-onboard\\bin, but self-update is disabled in preview folders.",
				archiver,
			),
			Fix: i18n.T(
				`建议先将压缩包完整解压到普通目录（如桌面或下载文件夹）后再双击运行；若已完成安装，后续可直接运行 %LOCALAPPDATA%\agent-onboard\bin\agent-onboard.exe。`,
				`Extract the archive to a regular folder (such as Desktop or Downloads) before running; if already installed, run %LOCALAPPDATA%\agent-onboard\bin\agent-onboard.exe directly.`,
			),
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
			ID:     CheckIDCmdAutoRun,
			Name:   "CMD AutoRun",
			Status: StatusWarn,
			Detail: i18n.Tf(
				"检测到注册表存在 CMD AutoRun（%s）；agent-onboard 安装时已绕过 cmd.exe，但可能干扰日常执行批处理脚本。",
				"Registry CMD AutoRun detected (%s); agent-onboard bypasses cmd.exe during install, but it may interfere with batch scripts.",
				strings.Join(audit.CmdAutoRun, i18n.T("；", "; ")),
			),
			Fix: i18n.Tf(
				"如遇命令执行异常，可在终端清理 AutoRun 项：%s",
				"If command execution fails, remove the AutoRun value in a terminal: %s",
				strings.Join(fixCmds, i18n.T(" ； ", " ; ")),
			),
		})
	}
	if len(audit.RegistryEnvConflicts) > 0 {
		var entries, hkcuCmds, hklmCmds []string
		for _, c := range audit.RegistryEnvConflicts {
			scope := strings.ToUpper(strings.TrimSpace(c.Scope))
			entries = append(entries, scope+`\`+c.Name)
			if scope == "HKLM" {
				hklmCmds = append(hklmCmds, fmt.Sprintf(`reg delete "HKLM\SYSTEM\CurrentControlSet\Control\Session Manager\Environment" /v %s /f`, c.Name))
			} else {
				hkcuCmds = append(hkcuCmds, fmt.Sprintf(`reg delete "HKCU\Environment" /v %s /f`, c.Name))
			}
		}
		var fixParts []string
		if len(hkcuCmds) > 0 {
			fixParts = append(fixParts, "\n  "+strings.Join(hkcuCmds, "\n  "))
		}
		if len(hklmCmds) > 0 {
			fixParts = append(fixParts, i18n.Tf("\n  管理员终端执行：\n  %s", "\n  Run in elevated terminal:\n  %s", strings.Join(hklmCmds, "\n  ")))
		}
		r.Items = append(r.Items, CheckItem{
			ID:     CheckIDRegistryEnvConflict,
			Name:   i18n.T("注册表环境变量冲突", "Registry Env Conflict"),
			Status: StatusWarn,
			Detail: i18n.Tf("检测到持久注册表环境变量（%s），可能覆盖本地配置文件并导致官方登录 401 或请求发往旧地址。", "Persistent registry environment variables detected (%s), which may override local config and cause 401 or stale routing.", strings.Join(entries, ", ")),
			Fix:    i18n.Tf("如需清理请逐条复制执行（删除后需重开终端生效）：%s", "To remove, run each command below (reopen your terminal afterward):%s", strings.Join(fixParts, "")),
		})
	}
	if r.OS.GOOS == "windows" && !audit.System32InPath {
		r.Items = append(r.Items, CheckItem{
			ID:     CheckIDSystem32Path,
			Name:   i18n.T("系统目录 PATH", "System32 in PATH"),
			Status: StatusWarn,
			Detail: i18n.T(
				`当前 PATH 环境变量中缺少 %SystemRoot%\System32，可能导致系统自带命令或子进程执行异常。`,
				`%SystemRoot%\System32 is missing from PATH, which may break built-in Windows commands or child processes.`,
			),
			Fix: i18n.T(
				`请在「系统环境变量 → Path」中补回 %SystemRoot%\System32 后重开终端。`,
				`Add %SystemRoot%\System32 back to System Environment Variables -> Path and reopen your terminal.`,
			),
		})
	}
	var unwritable []string
	if audit.AppHomeWritable != nil && !*audit.AppHomeWritable {
		p := opts.AppHome
		if p == "" {
			p = i18n.T("应用数据目录", "App data directory")
		}
		unwritable = append(unwritable, p)
	}
	if audit.TargetHomeWritable != nil && !*audit.TargetHomeWritable {
		p := opts.TargetHome
		if p == "" {
			p = i18n.T("配置目录", "Config directory")
		}
		unwritable = append(unwritable, p)
	}
	if len(unwritable) > 0 {
		joined := strings.Join(unwritable, i18n.T("、", ", "))
		r.Items = append(r.Items, CheckItem{
			ID:     CheckIDWritable,
			Name:   i18n.T("目录写入权限", "Directory Permissions"),
			Status: StatusFail,
			Detail: i18n.Tf("以下目录无写入权限：%s", "The following directories are not writable: %s", joined),
			Fix: i18n.Tf(
				"请检查目录写权限或安全软件（如 Windows 受控文件夹访问）是否阻止写入：%s",
				"Check write permissions or security software (such as Windows Controlled Folder Access) for: %s",
				joined,
			),
			Blocking: true,
		})
	}
}

func buildProxyCheckItem(cfg netutil.ProxyConfig) CheckItem {
	addr := cfg.HTTPSProxy
	if addr == "" {
		addr = cfg.HTTPProxy
	}
	name := i18n.T("网络代理", "Network Proxy")
	switch cfg.Mode {
	case netutil.ProxyModeEnv:
		if safe := redact.ScrubText(redact.StripURLCredentials(addr)); safe != "" {
			return CheckItem{ID: CheckIDProxy, Name: name, Status: StatusPass, Detail: i18n.Tf("已使用环境变量代理（%s）", "Using environment proxy (%s)", safe)}
		}
		return CheckItem{ID: CheckIDProxy, Name: name, Status: StatusPass, Detail: i18n.T("已使用环境变量代理", "Using environment proxy")}
	case netutil.ProxyModeWinINET:
		if addr == "" {
			addr = cfg.ProbeTarget
		}
		return CheckItem{ID: CheckIDProxy, Name: name, Status: StatusPass, Detail: i18n.Tf("已识别 Windows 系统代理（%s），端口连通正常", "Detected Windows system proxy (%s), port reachable", redact.ScrubText(redact.StripURLCredentials(addr)))}
	case netutil.ProxyModeWinINETDead:
		detail := strings.TrimSpace(redact.ScrubText(cfg.Warning))
		if detail == "" {
			detail = i18n.T("检测到 Windows 系统代理但端口无响应，已自动回退直连。", "Windows system proxy detected but port is unreachable; fell back to direct connection.")
		}
		return CheckItem{
			ID:     CheckIDProxy,
			Name:   name,
			Status: StatusWarn,
			Detail: detail,
			Fix: i18n.T(
				"请重新启动代理软件，或关闭 Windows 设置中的「使用代理服务器」开关；本工具已自动回退直连。",
				"Restart your proxy client or disable 'Use a proxy server' in Windows Settings; fell back to direct connection automatically.",
			),
		}
	default:
		if cfg.AutoConfigURL != "" {
			return CheckItem{ID: CheckIDProxy, Name: name, Status: StatusPass, Detail: i18n.Tf("未启用系统代理（检测到 PAC：%s；使用系统默认网络 / TUN）", "No system proxy (PAC detected: %s; using system network / TUN)", redact.ScrubText(redact.StripURLCredentials(cfg.AutoConfigURL)))}
		}
		return CheckItem{ID: CheckIDProxy, Name: name, Status: StatusPass, Detail: i18n.T("未启用系统代理（使用系统默认网络 / TUN）", "No system proxy (using system network / TUN)")}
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
	return lookToolMatching(ctx, name, extraDirs, versionArg, "", nil)
}

// LookToolForAppHome returns a LookTool function that prepends the managed Node
// runtime directory under appHome to the version-probe subprocess PATH when
// probing managed CLIs inside appHome, so #!/usr/bin/env node shims (e.g. codex
// on Linux/macOS) work before shell reload without affecting global CLIs.
func LookToolForAppHome(appHome string) func(ctx context.Context, name string, extraDirs []string, versionArg string) (string, string, bool) {
	trimmed := strings.TrimSpace(appHome)
	if trimmed == "" {
		return LookTool
	}
	return func(ctx context.Context, name string, extraDirs []string, versionArg string) (string, string, bool) {
		return lookToolMatching(ctx, name, extraDirs, versionArg, trimmed, nil)
	}
}

func managedNodeProbeEnv(appHome string) []string {
	nodeRoot := filepath.Join(appHome, "runtimes", "node")
	var dirs []string
	for _, candidate := range []string{filepath.Join(nodeRoot, "bin"), nodeRoot} {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			dirs = append(dirs, candidate)
		}
	}
	if len(dirs) == 0 {
		return nil
	}
	if cur := os.Getenv("PATH"); cur != "" {
		dirs = append(dirs, cur)
	}
	return []string{"PATH=" + strings.Join(dirs, string(os.PathListSeparator))}
}

// HasToolFast checks whether a runnable binary exists in extraDirs or PATH using
// filesystem stat only (zero subprocess execution, <1ms).
func HasToolFast(name string, extraDirs []string) bool {
	dirs := append([]string{}, extraDirs...)
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		if d := strings.TrimSpace(strings.Trim(strings.TrimSpace(entry), `"`)); d != "" {
			dirs = append(dirs, d)
		}
	}
	seen := map[string]bool{}
	for _, bin := range candidateBinaries(name, dirs) {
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
		return true
	}
	return false
}

// LookBestNode searches extraDirs and PATH for the best available Node.js binary,
// preferring the first binary meeting MinNodeMajor or otherwise the highest major version found.
func LookBestNode(ctx context.Context, extraDirs []string) (string, string, bool) {
	var bestPath, bestVer string
	bestMajor := -1
	path, ver, ok := lookToolMatching(ctx, "node", extraDirs, "-v", "", func(p, v string) bool {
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

func lookToolMatching(ctx context.Context, name string, extraDirs []string, versionArg string, appHome string, accept func(path, ver string) bool) (string, string, bool) {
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
		var extraEnv []string
		if appHome != "" && fsutil.IsSameOrDescendant(appHome, clean) {
			extraEnv = managedNodeProbeEnv(appHome)
		}
		qCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		ver, err := cmdutil.RunVersionProbe(qCtx, clean, args, extraEnv)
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

// IsWindowsAppsReparseStub reports whether path is a 0-byte WindowsApps
// AppExecLink reparse-point stub (e.g. Microsoft Store python/codex aliases).
func IsWindowsAppsReparseStub(path string) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return isWindowsAppsReparseStubForOS(runtime.GOOS, path, info)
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
