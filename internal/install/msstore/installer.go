package msstore

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
)

const (
	CodexProductID            = "9PLM9XGG6VKS"
	WTProductID               = "9N0DX20HK701"
	DefaultDisplayCatalogBase = "https://displaycatalog.mp.microsoft.com"
	DefaultFE3Endpoint        = "https://fe3.delivery.mp.microsoft.com/ClientWebService/client.asmx"
	DefaultOpenAICDNBase      = "https://persistent.oaistatic.com/codex-app-prod"
	maxMSIXDownloadBytes      = int64(2 << 30)
)

type Channel string

const (
	ChannelCustomMirror Channel = "custom-mirror"
	ChannelMicrosoftCDN Channel = "microsoft-cdn"
	ChannelWinget       Channel = "winget"
	ChannelOpenAICDN    Channel = "openai-cdn"
	ChannelDirectBundle Channel = "direct-bundle"
)

type InstallResult struct {
	Channel  Channel
	Detail   string
	Skipped  bool
	Attempts []string
}

type resolvedPackage struct {
	URL         string
	PackageName string
	IsBundle    bool
	FileDigest  string
}

// RemoteVersionInfo holds the latest Store/FE3 or OpenAI CDN package version resolved without downloading.
type RemoteVersionInfo struct {
	Version        string
	IsBundle       bool
	PackageMoniker string
	DownloadURL    string
	SourceChannel  Channel
}

// StoreAppInstaller is the generic 4-tier per-user (zero-UAC) Microsoft Store / MSIX
// installer and version resolver supporting Codex App, Windows Terminal, and future apps.
type StoreAppInstaller struct {
	AppID                   string
	DisplayName             string
	AppHome                 string
	ProductID               string
	MainPackageKeywords     []string
	ExcludePackageKeywords  []string
	TargetOS                string
	TargetArch              string
	InstalledVersion        string
	CustomMSIXURL           string
	DisplayCatalogBase      string
	FE3Endpoint             string
	OpenAICDNBase           string
	DirectFallbackURL       string
	AllowBareBundleFallback bool
	HTTPClient              *http.Client
	Runner                  install.CommandRunner
	IsElevatedFn            func() bool
	ElevatedRunner          func(ctx context.Context, exePath string, args []string) (uint32, error)
	LookPath                func(string) (string, error)
	Progress                func(done, total int64)
	LogInfo                 func(msg string)
	LogWarn                 func(msg string)
}

// CodexAppInstaller is a zero-cost alias preserving compatibility with existing Batch 0/1 callers.
type CodexAppInstaller = StoreAppInstaller

// NewCodexAppInstaller returns a StoreAppInstaller pre-configured for OpenAI Codex App.
func NewCodexAppInstaller(base StoreAppInstaller) *StoreAppInstaller {
	inst := base
	if strings.TrimSpace(inst.AppID) == "" {
		inst.AppID = "codex-app"
	}
	if strings.TrimSpace(inst.DisplayName) == "" {
		inst.DisplayName = "Codex App"
	}
	if strings.TrimSpace(inst.ProductID) == "" {
		inst.ProductID = CodexProductID
	}
	if len(inst.MainPackageKeywords) == 0 {
		inst.MainPackageKeywords = []string{"openai", "codex", "chatgpt"}
	}
	if len(inst.ExcludePackageKeywords) == 0 {
		inst.ExcludePackageKeywords = []string{"runtime"}
	}
	return &inst
}

// NewWindowsTerminalInstaller returns a StoreAppInstaller pre-configured for Windows Terminal.
func NewWindowsTerminalInstaller(base StoreAppInstaller) *StoreAppInstaller {
	inst := base
	if strings.TrimSpace(inst.AppID) == "" {
		inst.AppID = "wt"
	}
	if strings.TrimSpace(inst.DisplayName) == "" {
		inst.DisplayName = "Windows Terminal"
	}
	if strings.TrimSpace(inst.ProductID) == "" {
		inst.ProductID = WTProductID
	}
	if len(inst.MainPackageKeywords) == 0 {
		inst.MainPackageKeywords = []string{"microsoft.windowsterminal"}
	}
	if len(inst.ExcludePackageKeywords) == 0 {
		inst.ExcludePackageKeywords = []string{"preview", "runtime"}
	}
	return &inst
}

func (c *StoreAppInstaller) info(msg string) {
	if c.LogInfo != nil {
		c.LogInfo(msg)
	}
}

func (c *StoreAppInstaller) warn(msg string) {
	if c.LogWarn != nil {
		c.LogWarn(msg)
	}
}

func (c *StoreAppInstaller) appID() string {
	if s := strings.ToLower(strings.TrimSpace(c.AppID)); s != "" {
		return s
	}
	if strings.EqualFold(c.productID(), WTProductID) {
		return "wt"
	}
	return "codex-app"
}

func (c *StoreAppInstaller) displayName() string {
	if s := strings.TrimSpace(c.DisplayName); s != "" {
		return s
	}
	if c.appID() == "wt" {
		return "Windows Terminal"
	}
	return "Codex App"
}

func (c *StoreAppInstaller) isCodexPreset() bool {
	return c.appID() == "codex-app" && strings.EqualFold(c.productID(), CodexProductID)
}

func (c *StoreAppInstaller) mainPackageKeywords() []string {
	if len(c.MainPackageKeywords) > 0 {
		return c.MainPackageKeywords
	}
	if c.appID() == "wt" {
		return []string{"microsoft.windowsterminal"}
	}
	return []string{"openai", "codex", "chatgpt"}
}

func (c *StoreAppInstaller) excludePackageKeywords() []string {
	if len(c.ExcludePackageKeywords) > 0 {
		return c.ExcludePackageKeywords
	}
	if c.appID() == "wt" {
		return []string{"preview", "runtime"}
	}
	return []string{"runtime"}
}

func (c *StoreAppInstaller) targetOS() string {
	if s := strings.TrimSpace(c.TargetOS); s != "" {
		return strings.ToLower(s)
	}
	return runtime.GOOS
}

func (c *StoreAppInstaller) targetArch() string {
	if s := strings.TrimSpace(c.TargetArch); s != "" {
		return strings.ToLower(s)
	}
	return runtime.GOARCH
}

func (c *StoreAppInstaller) productID() string {
	if s := strings.TrimSpace(c.ProductID); s != "" {
		return s
	}
	return CodexProductID
}

func (c *StoreAppInstaller) withHTTPClient(ctx context.Context) (*StoreAppInstaller, func()) {
	if c.HTTPClient != nil {
		return c, func() {}
	}
	cl := netutil.NewHTTPClient(5*time.Minute, netutil.ResolveProxy(ctx))
	cp := *c
	cp.HTTPClient = cl
	return &cp, cl.CloseIdleConnections
}

func (c *StoreAppInstaller) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return netutil.NewHTTPClient(5*time.Minute, netutil.ResolveProxy(context.Background()))
}

func (c *StoreAppInstaller) runner() install.CommandRunner {
	if c.Runner != nil {
		return c.Runner
	}
	return install.DefaultCommandRunner
}

func (c *StoreAppInstaller) lookPath() func(string) (string, error) {
	if c.LookPath != nil {
		return c.LookPath
	}
	return defaultLookPath
}

func (c *StoreAppInstaller) isElevated() bool {
	if c.IsElevatedFn != nil {
		return c.IsElevatedFn()
	}
	if c.ElevatedRunner == nil && c.Runner != nil {
		return false
	}
	return defaultIsElevated()
}

func (c *StoreAppInstaller) runElevatedPowerShell(ctx context.Context, psExe string, psArgs []string) (uint32, string, error) {
	if c.ElevatedRunner != nil {
		code, err := c.ElevatedRunner(ctx, psExe, psArgs)
		return code, "", err
	}
	if c.Runner != nil {
		out, err := c.Runner(ctx, psExe, psArgs, nil)
		if err != nil {
			return 1, out, err
		}
		return 0, out, nil
	}
	code, err := defaultRunElevatedWait(ctx, psExe, psArgs)
	return code, "", err
}

func compareSameMagnitude(a, b string) (int, bool) {
	va, okA := parseDotVersionParts(a)
	vb, okB := parseDotVersionParts(b)
	if !okA || !okB || (va[0] >= 2000) != (vb[0] >= 2000) {
		return 0, false
	}
	return compareIntSlices(va, vb), true
}

func isVersionNewer(current, candidate string) bool {
	cmp, ok := compareSameMagnitude(candidate, current)
	return ok && cmp > 0
}

func normalizeMSIXArch(arch string) string {
	switch strings.ToLower(strings.TrimSpace(arch)) {
	case "arm64", "aarch64":
		return "arm64"
	case "amd64", "x64", "x86_64":
		return "x64"
	default:
		return strings.ToLower(strings.TrimSpace(arch))
	}
}

type openAITransportError struct{ err error }

func (e *openAITransportError) Error() string { return e.err.Error() }
func (e *openAITransportError) Unwrap() error { return e.err }

func isOpenAITransportError(err error) bool {
	var te *openAITransportError
	return errors.As(err, &te)
}

// FetchOpenAIUpdateManifest queries OpenAI's authoritative Codex App release feed
// (<OpenAICDNBase>/windows-release.json) and returns the validated packageVersion
// and architecture-matched downloadUrl.
func (c *StoreAppInstaller) FetchOpenAIUpdateManifest(ctx context.Context) (RemoteVersionInfo, error) {
	c, closeClient := c.withHTTPClient(ctx)
	defer closeClient()
	base := strings.TrimRight(strings.TrimSpace(c.OpenAICDNBase), "/")
	if base == "" {
		base = DefaultOpenAICDNBase
	}
	u := base + "/windows-release.json"
	if err := validateCustomMSIXURL(u); err != nil {
		return RemoteVersionInfo{}, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return RemoteVersionInfo{}, err
	}
	resp, err := wrapMSStoreHTTPClient(c.httpClient(), u).Do(req)
	if err != nil {
		return RemoteVersionInfo{}, &openAITransportError{err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return RemoteVersionInfo{}, fmt.Errorf(i18n.T("OpenAI 发布清单返回 HTTP %d", "OpenAI release feed returned HTTP %d"), resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return RemoteVersionInfo{}, &openAITransportError{err: err}
	}
	var payload struct {
		PackageVersion string `json:"packageVersion"`
		Packages       []struct {
			Architecture string `json:"architecture"`
			DownloadURL  string `json:"downloadUrl"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return RemoteVersionInfo{}, fmt.Errorf(i18n.T("解析 OpenAI 发布清单失败：%w", "failed to parse OpenAI release feed: %w"), err)
	}
	ver := strings.TrimSpace(payload.PackageVersion)
	if _, ok := parseDotVersionParts(ver); !ok {
		return RemoteVersionInfo{}, fmt.Errorf(i18n.T("OpenAI 发布清单中的 packageVersion 非法：%q", "invalid packageVersion in OpenAI release feed: %q"), payload.PackageVersion)
	}

	var downloadURL string
	if len(payload.Packages) > 0 {
		wantArch := normalizeMSIXArch(c.targetArch())
		if wantArch != "arm64" {
			wantArch = "x64"
		}
		var matched bool
		for _, pkg := range payload.Packages {
			if normalizeMSIXArch(pkg.Architecture) != wantArch {
				continue
			}
			matched = true
			dl := strings.TrimSpace(pkg.DownloadURL)
			if dl == "" {
				return RemoteVersionInfo{}, fmt.Errorf(i18n.T("OpenAI 发布清单缺少 %s 架构的下载地址", "OpenAI release feed is missing downloadUrl for %s"), wantArch)
			}
			if err := validateCustomMSIXURL(dl); err != nil {
				return RemoteVersionInfo{}, fmt.Errorf(i18n.T("OpenAI 发布清单中的下载地址未通过安全校验：%w", "OpenAI release feed downloadUrl failed security validation: %w"), err)
			}
			if !isLoopbackMSStoreURL(base) && isLoopbackMSStoreURL(dl) {
				return RemoteVersionInfo{}, errors.New(i18n.T("拒绝远端发布清单指向本机回环地址", "refusing remote release feed pointing to loopback URL"))
			}
			downloadURL = dl
			break
		}
		if !matched {
			return RemoteVersionInfo{}, fmt.Errorf(i18n.T("OpenAI 发布清单未包含当前架构（%s）的安装包", "OpenAI release feed does not include a package for %s"), wantArch)
		}
	}

	return RemoteVersionInfo{
		Version:       ver,
		IsBundle:      false,
		DownloadURL:   downloadURL,
		SourceChannel: ChannelOpenAICDN,
	}, nil
}

func (c *StoreAppInstaller) resolveFE3LatestVersion(ctx context.Context) (RemoteVersionInfo, error) {
	catalogBody, err := c.fetchDisplayCatalog(ctx)
	if err != nil {
		return RemoteVersionInfo{}, err
	}
	fallbackFromCatalog := func(fe3Err error) (RemoteVersionInfo, error) {
		if info, ok := c.extractDisplayCatalogVersion(catalogBody); ok {
			return info, nil
		}
		return RemoteVersionInfo{}, fe3Err
	}
	wuCategoryID := extractWuCategoryID(catalogBody)
	if wuCategoryID == "" {
		return fallbackFromCatalog(errors.New(i18n.T("DisplayCatalog 响应中未找到 WuCategoryId", "WuCategoryId not found in DisplayCatalog response")))
	}
	cookie, err := c.fetchFE3Cookie(ctx)
	if err != nil {
		return fallbackFromCatalog(err)
	}
	revisions, err := c.fetchFE3UpdateRevisions(ctx, cookie, wuCategoryID)
	if err != nil {
		return fallbackFromCatalog(err)
	}
	if len(revisions) == 0 {
		return fallbackFromCatalog(errors.New(i18n.T("FE3 未返回匹配当前系统架构的安装包", "FE3 returned no package matching the current system architecture")))
	}
	mainRev := revisions[0]
	ver := extractMonikerVersion(mainRev.PackageName)
	if ver == "" {
		return fallbackFromCatalog(fmt.Errorf(i18n.T("无法从包名解析版本号：%s", "unable to parse version from package moniker: %s"), mainRev.PackageName))
	}
	return RemoteVersionInfo{
		Version:        ver,
		IsBundle:       mainRev.IsBundle,
		PackageMoniker: mainRev.PackageName,
		SourceChannel:  ChannelMicrosoftCDN,
	}, nil
}

// ResolveLatestVersion queries Store/FE3 (and concurrently OpenAI's update manifest for Codex App)
// read-only (no binary download) and returns the highest matching package version for this app.
func (c *StoreAppInstaller) ResolveLatestVersion(ctx context.Context) (RemoteVersionInfo, error) {
	c, closeClient := c.withHTTPClient(ctx)
	defer closeClient()
	if !c.isCodexPreset() {
		return c.resolveFE3LatestVersion(ctx)
	}
	type probeOut struct {
		info RemoteVersionInfo
		err  error
	}
	fe3Ch := make(chan probeOut, 1)
	oaiCh := make(chan probeOut, 1)
	go func() {
		fe3Ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		info, err := c.resolveFE3LatestVersion(fe3Ctx)
		fe3Ch <- probeOut{info: info, err: err}
	}()
	go func() {
		oaiCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		info, err := c.FetchOpenAIUpdateManifest(oaiCtx)
		oaiCh <- probeOut{info: info, err: err}
	}()
	fe3Res := <-fe3Ch
	oaiRes := <-oaiCh
	switch {
	case fe3Res.err == nil && oaiRes.err == nil:
		if isVersionNewer(fe3Res.info.Version, oaiRes.info.Version) {
			return oaiRes.info, nil
		}
		return fe3Res.info, nil
	case oaiRes.err == nil:
		return oaiRes.info, nil
	case fe3Res.err == nil:
		return fe3Res.info, nil
	default:
		return RemoteVersionInfo{}, errors.Join(fe3Res.err, oaiRes.err)
	}
}

// EvaluateStoreUpdate compares a local Appx installation (archVersion + optional bundleVersion)
// against a remote FE3 RemoteVersionInfo on the same dimension, refusing cross-magnitude
// mismatches (such as date-based bundle 2026.x vs app-based 1.x) to prevent infinite update loops.
func EvaluateStoreUpdate(localArchVer, localBundleVer string, remote RemoteVersionInfo) (latestVer string, updateAvail bool) {
	remVer := strings.TrimSpace(remote.Version)
	if remVer == "" {
		return "", false
	}

	localVer := strings.TrimSpace(localArchVer)
	if remote.IsBundle && strings.TrimSpace(localBundleVer) != "" {
		localVer = strings.TrimSpace(localBundleVer)
	}
	if localVer == "" {
		return remVer, false
	}

	// Guard against comparing date-based bundle versions (e.g. 2026.x) against app versions (e.g. 1.x).
	cmp, ok := compareSameMagnitude(remVer, localVer)
	if !ok {
		return "", false
	}
	return remVer, cmp > 0
}

type localDeployError struct{ err error }

func (e *localDeployError) Error() string { return e.err.Error() }
func (e *localDeployError) Unwrap() error { return e.err }

func isShortCircuitDeployError(err error) bool {
	var deployErr *localDeployError
	return err != nil && (errors.Is(err, install.ErrElevationCanceled) || errors.As(err, &deployErr))
}

func isAppxMissingDepErr(err error) bool {
	return errContainsAny(err,
		"0x80073cf3",
		"0x80073cfd",
		"error_install_resolve_dependency_failed",
		"error_install_prerequisite_failed",
	)
}

func errContainsAny(err error, tokens ...string) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	for _, tok := range tokens {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

// Install runs the cascading MSIX installer pipeline for this Microsoft Store app.
func (c *StoreAppInstaller) Install(ctx context.Context) (*InstallResult, error) {
	c, closeClient := c.withHTTPClient(ctx)
	defer closeClient()
	label := c.displayName()
	if c.targetOS() != "windows" {
		return nil, fmt.Errorf(i18n.T("%s 自动安装目前仅支持 Windows 10/11（当前系统：%s）", "Automatic %s installation currently supports Windows 10/11 only (current OS: %s)"), label, c.targetOS())
	}

	res := &InstallResult{}
	hadFailure := false
	hadSkipped := false
	skippedDetail := ""
	cacheDir := filepath.Join(c.AppHome, "cache", c.appID())
	if strings.TrimSpace(c.AppHome) == "" {
		cacheDir = filepath.Join(os.TempDir(), "agent-onboard-"+c.appID())
	}

	if customURL := strings.TrimSpace(c.CustomMSIXURL); customURL != "" {
		if err := validateCustomMSIXURL(customURL); err != nil {
			hadFailure = true
			res.Attempts = append(res.Attempts, i18n.T("自定义镜像：", "Custom mirror: ")+err.Error())
			c.warn(i18n.T("自定义镜像地址未通过安全校验，将自动切换下一级官方通道：", "Custom mirror URL failed security validation; falling back to the next official channel: ") + err.Error())
		} else {
			c.info(i18n.Tf("正在从自定义镜像下载 %s 安装包...", "Downloading %s installer from custom mirror...", label))
			if err := c.downloadAndInstallMSIX(ctx, resolvedPackage{URL: customURL}, nil, cacheDir, ""); err == nil {
				res.Channel = ChannelCustomMirror
				if c.isCodexPreset() {
					res.Detail = i18n.Tf("已通过自定义镜像安装 %s", "Installed %s via custom mirror", label)
				} else {
					res.Detail = i18n.Tf("已通过自定义镜像安装 %s（免管理员）", "Installed %s via custom mirror (no admin required)", label)
				}
				return res, nil
			} else {
				if isShortCircuitDeployError(err) {
					return res, err
				}
				hadFailure = true
				res.Attempts = append(res.Attempts, i18n.T("自定义镜像：", "Custom mirror: ")+err.Error())
				c.warn(i18n.T("自定义镜像安装未成功，将自动切换下一级官方通道：", "Custom mirror installation failed; falling back to the next official channel: ") + err.Error())
			}
		}
	}

	installedVer := strings.TrimSpace(c.InstalledVersion)
	isUpgrade := installedVer != ""
	isCodex := c.isCodexPreset()

	if isCodex {
		done, skipped, skipMsg, failed, err := c.tryOpenAICDN(ctx, res, cacheDir, label, installedVer, isUpgrade)
		if done || err != nil {
			return res, err
		}
		if skipped {
			hadSkipped = true
			if skippedDetail == "" {
				skippedDetail = skipMsg
			}
		}
		if failed {
			hadFailure = true
		}
	}

	c.info(i18n.T("正在解析微软官方 CDN 直链（绕过国区商店限制）...", "Resolving direct Microsoft CDN package URL..."))
	if mainPkg, depPkgs, mainVer, err := c.resolveMicrosoftCDNPackages(ctx); err == nil && mainPkg.URL != "" {
		if isUpgrade && mainVer != "" && !isVersionNewer(installedVer, mainVer) {
			msg := i18n.Tf("微软 CDN 当前版本（%s）未高于本机已装版本（%s），已跳过重复安装", "Microsoft CDN version (%s) is not newer than installed version (%s); skipped reinstall", mainVer, installedVer)
			res.Attempts = append(res.Attempts, i18n.T("微软 CDN：", "Microsoft CDN: ")+msg)
			c.warn(msg)
			hadSkipped = true
			if skippedDetail == "" {
				skippedDetail = msg
			}
		} else {
			c.info(i18n.T("已获取微软官方签名安装包直链，正在下载并安装...", "Resolved signed Microsoft CDN package URL; downloading and installing..."))
			if instErr := c.downloadAndInstallMSIX(ctx, mainPkg, depPkgs, cacheDir, mainVer); instErr == nil {
				res.Channel = ChannelMicrosoftCDN
				if isCodex {
					res.Detail = i18n.Tf("已通过微软官方 CDN 安装 %s", "Installed %s via Microsoft CDN", label)
				} else {
					res.Detail = i18n.Tf("已通过微软官方 CDN 高速安装 %s（免管理员）", "Installed %s via Microsoft CDN (no admin required)", label)
				}
				return res, nil
			} else {
				if isShortCircuitDeployError(instErr) {
					return res, instErr
				}
				hadFailure = true
				res.Attempts = append(res.Attempts, i18n.T("微软 CDN 安装：", "Microsoft CDN install: ")+instErr.Error())
				if !isCodex {
					c.warn(i18n.T("微软官方 CDN 安装未成功，正在自动切换第 2 级 winget 通道：", "Microsoft CDN installation failed; falling back to Tier 2 winget channel: ") + instErr.Error())
				}
			}
		}
	} else {
		hadFailure = true
		if err != nil {
			res.Attempts = append(res.Attempts, i18n.T("微软 CDN 解析：", "Microsoft CDN resolution: ")+err.Error())
			if !isCodex {
				c.warn(i18n.T("微软官方 CDN 直链解析未命中，正在自动切换第 2 级 winget 通道：", "Microsoft CDN direct URL resolution failed; falling back to Tier 2 winget channel: ") + err.Error())
			}
		}
	}

	if !isCodex && !(hadSkipped && !hadFailure) {
		c.info(i18n.T("第 2 级通道：正在检查本机 winget 并尝试微软商店官方源安装...", "Tier 2 channel: checking local winget and trying Microsoft Store source..."))
		if err := c.installViaWinget(ctx); err == nil {
			res.Channel, res.Detail = ChannelWinget, i18n.T("已通过官方 winget（msstore）完成安装", "Installed via official winget (msstore)")
			return res, nil
		} else {
			hadFailure = true
			res.Attempts = append(res.Attempts, i18n.T("winget：", "winget: ")+err.Error())
			c.warn(i18n.T("winget 通道未成功，正在自动切换下一级官方通道：", "winget channel failed; falling back to next official channel: ") + err.Error())
		}

		if directURL, directCh, ok := c.resolveDirectFallback(); ok {
			c.info(i18n.Tf("第 3 级通道：正在尝试 %s 官方直链安装包...", "Tier 3 channel: trying %s official direct MSIX URL...", label))
			if err := c.downloadAndInstallMSIX(ctx, resolvedPackage{URL: directURL}, nil, cacheDir, ""); err == nil {
				res.Channel, res.Detail = directCh, i18n.Tf("已通过官方 MSIX 直链完成 %s 安装（免管理员）", "Installed %s via official MSIX direct URL (no admin required)", label)
				return res, nil
			} else {
				if isShortCircuitDeployError(err) {
					return res, err
				}
				hadFailure = true
				res.Attempts = append(res.Attempts, i18n.T("官方直链：", "Official direct URL: ")+err.Error())
			}
		}
	}

	if !hadFailure && hadSkipped {
		res.Skipped = true
		res.Detail = skippedDetail
		if res.Detail == "" {
			res.Detail = i18n.T("已是最新版本，已跳过重复安装", "Already up to date; skipped reinstall")
		}
		return res, nil
	}

	return res, fmt.Errorf(i18n.T("所有自动安装通道均未成功（%s）", "All automatic installation channels failed (%s)"), strings.Join(res.Attempts, i18n.T("；", "; ")))
}

func (c *StoreAppInstaller) tryOpenAICDN(ctx context.Context, res *InstallResult, cacheDir, label, installedVer string, isUpgrade bool) (done, skipped bool, skipMsg string, failed bool, err error) {
	c.info(i18n.Tf("第 1 级通道：正在从 OpenAI 官方直链获取 %s 发布信息...", "Tier 1 channel: fetching %s release info from OpenAI official CDN...", label))
	info, fetchErr := c.FetchOpenAIUpdateManifest(ctx)
	if fetchErr != nil {
		if isUpgrade || isOpenAITransportError(fetchErr) {
			res.Attempts = append(res.Attempts, i18n.T("OpenAI CDN 清单：", "OpenAI CDN manifest: ")+fetchErr.Error())
			c.warn(i18n.T("OpenAI 发布清单获取未成功，将自动回退微软官方 CDN 通道：", "Failed to fetch OpenAI release manifest; falling back to Microsoft CDN channel: ") + fetchErr.Error())
			return false, false, "", true, nil
		}
		info = RemoteVersionInfo{}
	} else if isUpgrade && !isVersionNewer(installedVer, info.Version) {
		msg := i18n.Tf("OpenAI CDN 当前版本（%s）未高于本机已装版本（%s），已跳过重复安装", "OpenAI CDN version (%s) is not newer than installed version (%s); skipped reinstall", info.Version, installedVer)
		res.Attempts = append(res.Attempts, i18n.T("OpenAI CDN：", "OpenAI CDN: ")+msg)
		c.warn(msg)
		return false, true, msg, false, nil
	}

	if fetchErr == nil {
		c.info(i18n.Tf("正在从 OpenAI 官方直链下载并安装 %s（%s）...", "Downloading and installing %s (%s) via OpenAI official CDN...", label, info.Version))
	}
	if instErr := c.installViaOpenAICDN(ctx, info.Version, info.DownloadURL, cacheDir, isUpgrade); instErr == nil {
		res.Channel = ChannelOpenAICDN
		if isUpgrade {
			res.Detail = i18n.Tf("已通过 OpenAI 官方直链将 %s 升级至 %s", "Upgraded %s to %s via OpenAI official CDN", label, info.Version)
		} else if info.Version != "" {
			res.Detail = i18n.Tf("已通过 OpenAI 官方直链安装 %s（%s）", "Installed %s (%s) via OpenAI official CDN", label, info.Version)
		} else {
			res.Detail = i18n.Tf("已通过 OpenAI 官方直链安装 %s", "Installed %s via OpenAI official CDN", label)
		}
		return true, false, "", false, nil
	} else {
		if isShortCircuitDeployError(instErr) && !isAppxMissingDepErr(instErr) {
			return false, false, "", true, instErr
		}
		res.Attempts = append(res.Attempts, i18n.T("OpenAI CDN：", "OpenAI CDN: ")+instErr.Error())
		c.warn(i18n.T("OpenAI 官方直链未成功，将自动回退微软官方 CDN 通道：", "OpenAI official CDN failed; falling back to Microsoft CDN channel: ") + instErr.Error())
		return false, false, "", true, nil
	}
}

func (c *StoreAppInstaller) resolveDirectFallback() (string, Channel, bool) {
	if direct := strings.TrimSpace(c.DirectFallbackURL); direct != "" && c.AllowBareBundleFallback {
		return direct, ChannelDirectBundle, true
	}
	return "", "", false
}

func (c *StoreAppInstaller) openAIMSIXFileName() string {
	if c.targetArch() == "arm64" {
		return "ChatGPT-arm64.msix"
	}
	return "ChatGPT-x64.msix"
}

func (c *StoreAppInstaller) openAIMSIXURL() string {
	base := strings.TrimRight(strings.TrimSpace(c.OpenAICDNBase), "/")
	if base == "" {
		base = DefaultOpenAICDNBase
	}
	return base + "/" + c.openAIMSIXFileName()
}

func (c *StoreAppInstaller) openAIVersionedMSIXURL(buildVer string) string {
	ver := strings.TrimSpace(buildVer)
	if _, ok := parseDotVersionParts(ver); !ok {
		return ""
	}
	base := strings.TrimRight(strings.TrimSpace(c.OpenAICDNBase), "/")
	if base == "" {
		base = DefaultOpenAICDNBase
	}
	return base + "/releases/" + ver + "/" + c.openAIMSIXFileName()
}

func (c *StoreAppInstaller) installViaOpenAICDN(ctx context.Context, buildVer, downloadURL, cacheDir string, isUpgrade bool) error {
	targetURL := strings.TrimSpace(downloadURL)
	if targetURL == "" {
		targetURL = c.openAIVersionedMSIXURL(buildVer)
	}
	if targetURL != "" {
		err := c.downloadAndInstallMSIX(ctx, resolvedPackage{URL: targetURL}, nil, cacheDir, buildVer)
		if err == nil || isUpgrade || isShortCircuitDeployError(err) {
			return err
		}
	}
	if isUpgrade {
		return errors.New(i18n.T("OpenAI 发布清单未提供当前架构的有效版本化直链，已中止升级以避免重装旧版", "OpenAI release feed provided no valid versioned URL for this architecture; aborted upgrade to avoid reinstalling an older package"))
	}
	return c.downloadAndInstallMSIX(ctx, resolvedPackage{URL: c.openAIMSIXURL()}, nil, cacheDir, "")
}

func (c *StoreAppInstaller) installViaWinget(ctx context.Context) error {
	wingetBin, err := c.lookPath()("winget")
	if err != nil {
		return errors.New(i18n.T("当前系统未安装 winget", "winget is not installed on this system"))
	}
	args := []string{"install", "--id", c.productID(), "-s", "msstore", "--accept-package-agreements", "--accept-source-agreements", "--silent"}
	out, runErr := c.runner()(ctx, wingetBin, args, nil)
	if runErr != nil {
		if trimmed := strings.TrimSpace(out); trimmed != "" {
			return fmt.Errorf("%w (%s)", runErr, trimmed)
		}
		return runErr
	}
	return nil
}

func cleanupStaleVersionedCache(cacheDir, appID, keepFile string) {
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return
	}
	prefix := appID + "-"
	keepPart := keepFile + ".part"
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || name == keepFile || name == keepPart {
			continue
		}
		_ = os.Remove(filepath.Join(cacheDir, name))
	}
}

func findExistingVersionedCache(cacheDir, stem, preferredExt string) (string, bool) {
	candidates := []string{preferredExt, ".msixbundle", ".appxbundle", ".msix", ".appx"}
	seen := make(map[string]struct{}, len(candidates))
	for _, candExt := range candidates {
		low := strings.ToLower(strings.TrimSpace(candExt))
		if low == "" {
			continue
		}
		if _, dup := seen[low]; dup {
			continue
		}
		seen[low] = struct{}{}
		name := stem + candExt
		full := filepath.Join(cacheDir, name)
		fi, err := os.Stat(full)
		if err != nil || fi.IsDir() || fi.Size() <= 0 {
			continue
		}
		if _, partErr := os.Stat(full + ".part"); !os.IsNotExist(partErr) {
			continue
		}
		return name, true
	}
	return "", false
}

func initialMSIXExt(rawURL string, isBundle bool, fallback string) string {
	low := strings.ToLower(rawURL)
	switch {
	case strings.Contains(low, ".msixbundle"):
		return ".msixbundle"
	case strings.Contains(low, ".appxbundle"):
		return ".appxbundle"
	case isBundle:
		return ".msixbundle"
	case strings.Contains(low, ".msix"):
		return ".msix"
	case strings.Contains(low, ".appx"):
		return ".appx"
	default:
		return fallback
	}
}

func detectMSIXPackageExt(path, currentExt string) string {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return currentExt
	}
	defer zr.Close()
	hasBundleManifest := false
	hasAppManifest := false
	for _, f := range zr.File {
		name := strings.ToLower(strings.ReplaceAll(strings.TrimLeft(f.Name, `/\`), `\`, "/"))
		switch name {
		case "appxmetadata/appxbundlemanifest.xml":
			hasBundleManifest = true
		case "appxmanifest.xml":
			hasAppManifest = true
		}
	}
	if hasBundleManifest {
		if strings.EqualFold(currentExt, ".appxbundle") || strings.EqualFold(currentExt, ".msixbundle") {
			return currentExt
		}
		return ".msixbundle"
	}
	if hasAppManifest && (strings.EqualFold(currentExt, ".msixbundle") || strings.EqualFold(currentExt, ".appxbundle")) {
		return ".msix"
	}
	return currentExt
}

func reconcileMSIXPackageExt(pkgPath, currentExt string) (string, error) {
	detected := detectMSIXPackageExt(pkgPath, currentExt)
	if strings.EqualFold(detected, currentExt) {
		return pkgPath, nil
	}
	newPath := strings.TrimSuffix(pkgPath, filepath.Ext(pkgPath)) + detected
	if err := fsutil.ReplaceFile(pkgPath, newPath); err != nil {
		return pkgPath, err
	}
	return newPath, nil
}

func safeDependencyFileName(idx int, dep resolvedPackage, ext string) string {
	var b strings.Builder
	for i := 0; i < len(dep.PackageName) && b.Len() < 64; i++ {
		ch := dep.PackageName[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '.' || ch == '-' || ch == '_' {
			b.WriteByte(ch)
		} else {
			b.WriteByte('_')
		}
	}
	safeName := strings.Trim(b.String(), "._-")
	hashInput := strings.TrimSpace(dep.FileDigest)
	if hashInput == "" {
		hashInput = dep.URL
	}
	sum := sha256.Sum256([]byte(hashInput))
	shortHash := hex.EncodeToString(sum[:4])
	if safeName == "" {
		return fmt.Sprintf("dep-%d-%s%s", idx+1, shortHash, ext)
	}
	return fmt.Sprintf("dep-%s-%s%s", safeName, shortHash, ext)
}

func (c *StoreAppInstaller) downloadAndInstallMSIX(ctx context.Context, mainPkg resolvedPackage, depPkgs []resolvedPackage, cacheDir string, pkgVersion string) error {
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return fmt.Errorf(i18n.T("创建缓存目录失败：%w", "failed to create cache directory: %w"), err)
	}
	ext := initialMSIXExt(mainPkg.URL, mainPkg.IsBundle, ".msix")
	normArch := normalizeMSIXArch(c.targetArch())
	safeVer := strings.TrimSpace(pkgVersion)
	_, hasVersion := parseDotVersionParts(safeVer)
	var fileName string
	if hasVersion {
		stem := fmt.Sprintf("%s-%s-%s", c.appID(), safeVer, normArch)
		fileName = stem + ext
		// Preserve an already-reconciled package extension (e.g. .msix -> .msixbundle)
		// across UAC-cancel retries before sweeping older cached versions.
		if strings.TrimSpace(mainPkg.FileDigest) != "" {
			if existingName, ok := findExistingVersionedCache(cacheDir, stem, ext); ok {
				fileName = existingName
			}
		}
	} else {
		sum := sha256.Sum256([]byte(mainPkg.URL))
		fileName = fmt.Sprintf("%s-url-%s-%s%s", c.appID(), hex.EncodeToString(sum[:4]), normArch, ext)
	}
	cleanupStaleVersionedCache(cacheDir, c.appID(), fileName)
	mainPath := filepath.Join(cacheDir, fileName)

	var depPaths []string
	retriedCorrupt := false
	for {
		usedCache := false
		// Reuse cached MSIX only when verified against the server-supplied FE3 FileDigest.
		if hasVersion && strings.TrimSpace(mainPkg.FileDigest) != "" {
			if fi, sErr := os.Stat(mainPath); sErr == nil && !fi.IsDir() && fi.Size() > 0 {
				if _, partErr := os.Stat(mainPath + ".part"); os.IsNotExist(partErr) {
					if verifyFE3FileDigest(mainPath, mainPkg.FileDigest) == nil {
						usedCache = true
						c.info(i18n.Tf("检测到本地已缓存 %s 安装包（%s），跳过下载直接安装...", "Found cached %s installer (%s); skipping download...", c.displayName(), fileName))
					} else {
						_ = os.Remove(mainPath)
					}
				}
			}
		}
		if !usedCache {
			if isAllowedFE3HTTPURL(mainPkg.URL) && strings.TrimSpace(mainPkg.FileDigest) == "" {
				return errors.New(i18n.T("非 HTTPS 的微软 CDN 安装包缺少 FileDigest，已拒绝下载", "refusing non-HTTPS Microsoft CDN package without FileDigest"))
			}
			if err := download.FetchFile(ctx, download.Options{
				URL:        mainPkg.URL,
				DestPath:   mainPath,
				SkipSHA256: true,
				MaxBytes:   maxMSIXDownloadBytes,
				HTTPClient: wrapMSStoreHTTPClient(c.httpClient(), mainPkg.URL),
				Progress:   c.Progress,
			}); err != nil {
				if !hasVersion || strings.TrimSpace(mainPkg.FileDigest) == "" {
					_ = os.Remove(mainPath + ".part")
				}
				return fmt.Errorf(i18n.T("下载 MSIX 失败：%w", "failed to download MSIX: %w"), err)
			}
			if strings.TrimSpace(mainPkg.FileDigest) != "" {
				if err := verifyFE3FileDigest(mainPath, mainPkg.FileDigest); err != nil {
					_ = os.Remove(mainPath)
					return err
				}
			}
		}
		if corrected, rErr := reconcileMSIXPackageExt(mainPath, filepath.Ext(mainPath)); rErr == nil {
			mainPath = corrected
		}

		if len(depPaths) == 0 && len(depPkgs) > 0 {
			for i, dep := range depPkgs {
				if isAllowedFE3HTTPURL(dep.URL) && strings.TrimSpace(dep.FileDigest) == "" {
					return errors.New(i18n.T("非 HTTPS 的微软 CDN 依赖包缺少 FileDigest，已拒绝下载", "refusing non-HTTPS Microsoft CDN dependency without FileDigest"))
				}
				depExt := initialMSIXExt(dep.URL, dep.IsBundle, ".appx")
				depPath := filepath.Join(cacheDir, safeDependencyFileName(i, dep, depExt))
				if err := download.FetchFile(ctx, download.Options{
					URL:        dep.URL,
					DestPath:   depPath,
					SkipSHA256: true,
					MaxBytes:   maxMSIXDownloadBytes,
					HTTPClient: wrapMSStoreHTTPClient(c.httpClient(), dep.URL),
				}); err != nil {
					depLabel := strings.TrimSpace(dep.PackageName)
					if depLabel == "" {
						depLabel = fmt.Sprintf("#%d", i+1)
					}
					return fmt.Errorf(i18n.T("下载依赖包 %s 失败：%w", "failed to download dependency package %s: %w"), depLabel, err)
				}
				if strings.TrimSpace(dep.FileDigest) != "" {
					if err := verifyFE3FileDigest(depPath, dep.FileDigest); err != nil {
						_ = os.Remove(depPath)
						return err
					}
				}
				if corrected, rErr := reconcileMSIXPackageExt(depPath, filepath.Ext(depPath)); rErr == nil {
					depPath = corrected
				}
				depPaths = append(depPaths, depPath)
			}
		}

		c.info(i18n.Tf("正在部署 %s 安装包（%s）...", "Deploying %s package (%s)...", c.displayName(), filepath.Base(mainPath)))
		deployErr := c.deployAppxPackage(ctx, mainPath, depPaths)
		if deployErr == nil {
			for _, p := range append([]string{mainPath}, depPaths...) {
				_ = os.Remove(p)
				_ = os.Remove(p + ".part")
			}
			return nil
		}

		if errContainsAny(deployErr, "0x80073cf0", "0x80070570") {
			_ = os.Remove(mainPath)
			_ = os.Remove(mainPath + ".part")
			if usedCache && !retriedCorrupt {
				retriedCorrupt = true
				c.warn(i18n.T("本地缓存安装包损坏，已自动清理并重新下载一次...", "Cached installer package is corrupted; removed and re-downloading once..."))
				continue
			}
		}
		// Never leave unverified/unreusable multi-hundred-MB packages on disk when retry cannot reuse them.
		if !hasVersion || strings.TrimSpace(mainPkg.FileDigest) == "" {
			_ = os.Remove(mainPath)
			_ = os.Remove(mainPath + ".part")
		}
		for _, depPath := range depPaths {
			_ = os.Remove(depPath)
			_ = os.Remove(depPath + ".part")
		}
		return deployErr
	}
}

func (c *StoreAppInstaller) deployAppxPackage(ctx context.Context, mainPath string, depPaths []string) error {
	psExe := cmdutil.ResolveSystemExe(nil, `WindowsPowerShell\v1.0\powershell.exe`)
	innerCmd := buildAddAppxCommand(mainPath, depPaths, c.isCodexPreset())

	if c.isCodexPreset() && !c.isElevated() {
		return c.runElevatedAppx(ctx, psExe, innerCmd)
	}
	err := c.runDirectAppx(ctx, psExe, innerCmd)
	if err != nil && !c.isElevated() && errContainsAny(err, "0x80073d28", "error_packaged_service_requires_admin_privileges") {
		c.warn(i18n.T("当前安装包需要管理员权限部署，正在请求 Windows 管理员授权重试...", "Administrator elevation is required to deploy this package; requesting UAC elevation to retry..."))
		return c.runElevatedAppx(ctx, psExe, innerCmd)
	}
	return err
}

func formatAppxExitCode(code uint32) string {
	if code >= 0x80000000 {
		return fmt.Sprintf("HRESULT 0x%08x", code)
	}
	return i18n.Tf("退出码 %d", "exit code %d", code)
}

func wrapAppxErr(err error, code uint32, detail string) error {
	detail = strings.TrimSpace(detail)
	if code == 0 && err != nil {
		var ec interface{ ExitCode() int }
		if errors.As(err, &ec) {
			if c := ec.ExitCode(); c != 0 {
				code = uint32(c)
			}
		}
	}
	if err != nil {
		if detail != "" {
			return &localDeployError{err: fmt.Errorf(i18n.T("Add-AppxPackage 失败：%w (%s)", "Add-AppxPackage failed: %w (%s)"), err, detail)}
		}
		if code >= 0x80000000 {
			return &localDeployError{err: fmt.Errorf(i18n.T("Add-AppxPackage 失败（%s）：%w", "Add-AppxPackage failed (%s): %w"), formatAppxExitCode(code), err)}
		}
		return &localDeployError{err: fmt.Errorf(i18n.T("Add-AppxPackage 失败：%w", "Add-AppxPackage failed: %w"), err)}
	}
	if detail != "" {
		return &localDeployError{err: fmt.Errorf(i18n.T("Add-AppxPackage 失败（%s）：%s", "Add-AppxPackage failed (%s): %s"), formatAppxExitCode(code), detail)}
	}
	return &localDeployError{err: fmt.Errorf(i18n.T("Add-AppxPackage 失败（%s）", "Add-AppxPackage failed (%s)"), formatAppxExitCode(code))}
}

func wrapAppxScript(innerCmd string) string {
	return cmdutil.PSModulePathPin + "$ProgressPreference='SilentlyContinue'; try { " + innerCmd + " } catch { $msg = ($_ | Out-String).Trim(); [Console]::Error.WriteLine($msg); $hr = if ($_.Exception) { $_.Exception.HResult } else { 0 }; if ($msg -match '\\b0x[89a-fA-F][0-9a-fA-F]{7}\\b') { $hr = [Convert]::ToInt32($Matches[0], 16) }; if ($hr -eq 0) { $hr = 1 }; exit $hr }"
}

func (c *StoreAppInstaller) runDirectAppx(ctx context.Context, psExe, innerCmd string) error {
	out, err := c.runner()(ctx, psExe, []string{"-NoProfile", "-NonInteractive", "-Command", wrapAppxScript(innerCmd)}, nil)
	if err != nil {
		return wrapAppxErr(err, 0, out)
	}
	return nil
}

func (c *StoreAppInstaller) runElevatedAppx(ctx context.Context, psExe, innerCmd string) error {
	// Never pass a pre-created user-owned temp log path to elevated Out-File -Force (OTS UAC junction clobber).
	code, out, runErr := c.runElevatedPowerShell(ctx, psExe, []string{"-NoProfile", "-NonInteractive", "-Command", wrapAppxScript(innerCmd)})
	if errors.Is(runErr, install.ErrElevationCanceled) {
		return &localDeployError{err: install.ErrElevationCanceled}
	}
	if runErr != nil || code != 0 {
		return wrapAppxErr(runErr, code, out)
	}
	return nil
}

func verifyFE3FileDigest(path, b64Digest string) error {
	// Per [MS-WUSP], FileLocation.FileDigest is a base64-encoded SHA-1 digest.
	want, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64Digest))
	if err != nil || len(want) != sha1.Size {
		return errors.New(i18n.T("FE3 FileDigest 格式无效", "invalid FE3 FileDigest format"))
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha1.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if !bytes.Equal(h.Sum(nil), want) {
		return errors.New(i18n.T("下载的 MSIX 包 FileDigest (SHA-1) 校验失败", "downloaded MSIX package failed FileDigest (SHA-1) verification"))
	}
	return nil
}

func buildAddAppxCommand(mainPath string, depPaths []string, stopCodexService bool) string {
	addCmd := "Add-AppxPackage -Path " + cmdutil.QuotePowerShellLiteral(mainPath) + " -ForceApplicationShutdown"
	if len(depPaths) > 0 {
		quoted := make([]string, 0, len(depPaths))
		for _, d := range depPaths {
			quoted = append(quoted, cmdutil.QuotePowerShellLiteral(d))
		}
		addCmd += " -DependencyPath @(" + strings.Join(quoted, ",") + ")"
	}
	addCmd += " -ErrorAction Stop"
	if stopCodexService {
		return "$ErrorActionPreference='Stop'; Stop-Service -Name 'CodexSandboxService.OpenAI.Codex' -Force -ErrorAction SilentlyContinue; try { " + addCmd + " } finally { Start-Service -Name 'CodexSandboxService.OpenAI.Codex' -ErrorAction SilentlyContinue }"
	}
	return "$ErrorActionPreference='Stop'; " + addCmd
}

func (c *StoreAppInstaller) resolveMicrosoftCDNPackages(ctx context.Context) (resolvedPackage, []resolvedPackage, string, error) {
	catalogBody, err := c.fetchDisplayCatalog(ctx)
	if err != nil {
		return resolvedPackage{}, nil, "", err
	}
	wuCategoryID := extractWuCategoryID(catalogBody)
	if wuCategoryID == "" {
		return resolvedPackage{}, nil, "", errors.New(i18n.T("DisplayCatalog 响应中未找到 WuCategoryId", "WuCategoryId not found in DisplayCatalog response"))
	}
	cookie, err := c.fetchFE3Cookie(ctx)
	if err != nil {
		return resolvedPackage{}, nil, "", err
	}
	revisions, err := c.fetchFE3UpdateRevisions(ctx, cookie, wuCategoryID)
	if err != nil {
		return resolvedPackage{}, nil, "", err
	}
	if len(revisions) == 0 {
		return resolvedPackage{}, nil, "", errors.New(i18n.T("FE3 未返回匹配当前系统架构的安装包", "FE3 returned no package matching the current system architecture"))
	}

	mainVer := extractMonikerVersion(revisions[0].PackageName)
	// Resolve each revision individually so multiple CDN mirrors for one revision
	// can never spill over into -DependencyPath or corrupt main/dep ordering.
	mainURL, mainDigest, err := c.fetchFE3RevisionURL(ctx, revisions[0])
	if err != nil || mainURL == "" {
		if err != nil {
			return resolvedPackage{}, nil, mainVer, err
		}
		return resolvedPackage{}, nil, mainVer, errors.New(i18n.T("FE3 未返回主包有效下载直链", "FE3 returned no valid direct download URL for the main package"))
	}
	mainPkg := resolvedPackage{
		URL:         mainURL,
		PackageName: revisions[0].PackageName,
		IsBundle:    revisions[0].IsBundle,
		FileDigest:  mainDigest,
	}
	var depPkgs []resolvedPackage
	for _, dep := range revisions[1:] {
		du, digest, dErr := c.fetchFE3RevisionURL(ctx, dep)
		if dErr != nil {
			return resolvedPackage{}, nil, mainVer, fmt.Errorf(i18n.T("解析依赖包 %s 下载直链失败：%w", "failed to resolve download URL for dependency %s: %w"), dep.PackageName, dErr)
		}
		if du == "" {
			return resolvedPackage{}, nil, mainVer, fmt.Errorf(i18n.T("FE3 未返回依赖包 %s 的有效下载直链", "FE3 returned no valid download URL for dependency %s"), dep.PackageName)
		}
		depPkgs = append(depPkgs, resolvedPackage{
			URL:         du,
			PackageName: dep.PackageName,
			IsBundle:    dep.IsBundle,
			FileDigest:  digest,
		})
	}
	return mainPkg, depPkgs, mainVer, nil
}

func (c *StoreAppInstaller) fetchDisplayCatalog(ctx context.Context) ([]byte, error) {
	base := strings.TrimRight(strings.TrimSpace(c.DisplayCatalogBase), "/")
	if base == "" {
		base = DefaultDisplayCatalogBase
	}
	u := fmt.Sprintf("%s/v7.0/products?bigIds=%s&market=US&languages=en-us&MS-CV=DGU1mcuYo0WMMp+F.1", base, c.productID())
	if err := validateCustomMSIXURL(u); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := wrapMSStoreHTTPClient(c.httpClient(), u).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf(i18n.T("DisplayCatalog 返回 HTTP %d", "DisplayCatalog returned HTTP %d"), resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
}

var (
	wuCategoryRegex     = regexp.MustCompile(`"WuCategoryId"\s*:\s*"([0-9a-fA-F-]+)"`)
	catalogMonikerRegex = regexp.MustCompile(`[A-Za-z0-9.-]+_[0-9]+(?:\.[0-9]+)+_[A-Za-z0-9]+_(?:~_|_)[A-Za-z0-9]+`)
)

func (c *StoreAppInstaller) extractDisplayCatalogVersion(raw []byte) (RemoteVersionInfo, bool) {
	wantArch := "x64"
	if c.targetArch() == "arm64" {
		wantArch = "arm64"
	}
	unescaped := strings.ReplaceAll(string(raw), `\"`, `"`)
	var bestArch, bestBundle string
	for _, moniker := range catalogMonikerRegex.FindAllString(unescaped, -1) {
		lower := strings.ToLower(moniker)
		if !c.matchesMainPackage(lower) || extractMonikerVersion(moniker) == "" {
			continue
		}
		isArchMatch := strings.Contains(lower, "_"+wantArch+"_") && !strings.Contains(lower, "_~_")
		isBundleMatch := strings.Contains(lower, "_neutral_") || strings.Contains(lower, "_~_")
		if !isArchMatch && !isBundleMatch {
			continue
		}
		if isArchMatch {
			if bestArch == "" || compareMonikerVersion(moniker, bestArch) >= 0 {
				bestArch = moniker
			}
		} else if bestBundle == "" || compareMonikerVersion(moniker, bestBundle) >= 0 {
			bestBundle = moniker
		}
	}
	chosen, isBundle := bestArch, false
	if chosen == "" {
		chosen, isBundle = bestBundle, true
	}
	if chosen == "" {
		return RemoteVersionInfo{}, false
	}
	return RemoteVersionInfo{
		Version:        extractMonikerVersion(chosen),
		IsBundle:       isBundle,
		PackageMoniker: chosen,
		SourceChannel:  ChannelMicrosoftCDN,
	}, true
}

func extractWuCategoryID(raw []byte) string {
	unescaped := strings.ReplaceAll(string(raw), `\"`, `"`)
	if m := wuCategoryRegex.FindStringSubmatch(unescaped); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func (c *StoreAppInstaller) fe3Base() string {
	if base := strings.TrimRight(strings.TrimSpace(c.FE3Endpoint), "/"); base != "" {
		return base
	}
	return DefaultFE3Endpoint
}

func (c *StoreAppInstaller) postSOAP(ctx context.Context, endpoint, body string) ([]byte, error) {
	if err := validateCustomMSIXURL(endpoint); err != nil {
		return nil, err
	}
	soapCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(soapCtx, http.MethodPost, endpoint, bytes.NewBufferString(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/soap+xml; charset=utf-8")
	resp, err := wrapMSStoreHTTPClient(c.httpClient(), endpoint).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf(i18n.T("FE3 返回 HTTP %d", "FE3 returned HTTP %d"), resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}

func fe3SOAPEnvelope(action, msgID, to, bodyXML string) string {
	now := time.Now().UTC()
	return fmt.Sprintf(`<s:Envelope xmlns:a="http://www.w3.org/2005/08/addressing" xmlns:s="http://www.w3.org/2003/05/soap-envelope">
  <s:Header>
    <a:Action s:mustUnderstand="1">http://www.microsoft.com/SoftwareDistribution/Server/ClientWebService/%s</a:Action>
    <a:MessageID>urn:uuid:%s</a:MessageID>
    <a:To s:mustUnderstand="1">%s</a:To>
    <o:Security s:mustUnderstand="1" xmlns:o="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd">
      <u:Timestamp u:Id="_0" xmlns:u="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd">
        <u:Created>%s</u:Created>
        <u:Expires>%s</u:Expires>
      </u:Timestamp>
      <wuws:WindowsUpdateTicketsToken wsu:id="ClientMSA" xmlns:wsu="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd" xmlns:wuws="http://schemas.microsoft.com/msus/2014/10/WindowsUpdateAuthorization">
        <TicketType Name="MSA" Version="1.0" Policy="MBI_SSL"><user/></TicketType>
      </wuws:WindowsUpdateTicketsToken>
    </o:Security>
  </s:Header>
  <s:Body>%s</s:Body>
</s:Envelope>`, action, msgID, html.EscapeString(to), now.Format(time.RFC3339), now.Add(5*time.Minute).Format(time.RFC3339), bodyXML)
}

var encryptedDataRegex = regexp.MustCompile(`<EncryptedData>([^<]+)</EncryptedData>`)

func (c *StoreAppInstaller) fetchFE3Cookie(ctx context.Context) (string, error) {
	body := `<GetCookie xmlns="http://www.microsoft.com/SoftwareDistribution/Server/ClientWebService"/>`
	raw, err := c.postSOAP(ctx, c.fe3Base(), fe3SOAPEnvelope("GetCookie", "11111111-2222-3333-4444-555555555555", c.fe3Base(), body))
	if err != nil {
		return "", err
	}
	m := encryptedDataRegex.FindSubmatch(raw)
	if len(m) != 2 {
		return "", errors.New(i18n.T("FE3 GetCookie 未返回 EncryptedData", "FE3 GetCookie did not return EncryptedData"))
	}
	return html.UnescapeString(string(m[1])), nil
}

type fe3Revision struct {
	UpdateID       string
	RevisionNumber string
	PackageName    string
	IsDependency   bool
	IsBundle       bool
}

var (
	xmlUpdateInfoRegex = regexp.MustCompile(`(?s)<UpdateInfo>(.*?)</UpdateInfo>`)
	xmlInnerXmlRegex   = regexp.MustCompile(`(?s)<Xml>(.*?)</Xml>`)
	xmlUpdateIDAttr    = regexp.MustCompile(`UpdateID="([^"]+)"`)
	xmlRevNumAttr      = regexp.MustCompile(`RevisionNumber="([^"]+)"`)
	xmlPackageMoniker  = regexp.MustCompile(`PackageMoniker="([^"]+)"`)
)

func (c *StoreAppInstaller) matchesMainPackage(lowerMoniker string) bool {
	pkgName, _, _ := strings.Cut(lowerMoniker, "_")
	for _, excl := range c.excludePackageKeywords() {
		if e := strings.ToLower(strings.TrimSpace(excl)); e != "" && strings.Contains(pkgName, e) {
			return false
		}
	}
	for _, kw := range c.mainPackageKeywords() {
		if k := strings.ToLower(strings.TrimSpace(kw)); k != "" && strings.Contains(pkgName, k) {
			return true
		}
	}
	return false
}

func (c *StoreAppInstaller) fetchFE3UpdateRevisions(ctx context.Context, cookie, wuCategoryID string) ([]fe3Revision, error) {
	expires := time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339)
	procID, wantArch := "Intel64", "x64"
	if c.targetArch() == "arm64" {
		procID, wantArch = "ARM64", "arm64"
	}
	body := fmt.Sprintf(`<SyncUpdates xmlns="http://www.microsoft.com/SoftwareDistribution/Server/ClientWebService">
      <cookie><Expiration>%s</Expiration><EncryptedData>%s</EncryptedData></cookie>
      <parameters>
        <ExpressQuery>false</ExpressQuery>
        <InstalledNonLeafUpdateIDs><int>1</int><int>2</int><int>3</int><int>11</int><int>19</int><int>2359974</int><int>5169044</int><int>8788830</int></InstalledNonLeafUpdateIDs>
        <OtherCachedUpdateIDs/><SkipSoftwareSync>false</SkipSoftwareSync><NeedTwoGroupOutOfScopeUpdates>true</NeedTwoGroupOutOfScopeUpdates>
        <FilterAppCategoryIds><CategoryIdentifier><Id>%s</Id></CategoryIdentifier></FilterAppCategoryIds>
        <TreatAppCategoryIdsAsInstalled>true</TreatAppCategoryIdsAsInstalled><AlsoPerformRegularSync>false</AlsoPerformRegularSync><ComputerSpec/>
        <ExtendedUpdateInfoParameters><XmlUpdateFragmentTypes><XmlUpdateFragmentType>Extended</XmlUpdateFragmentType></XmlUpdateFragmentTypes><Locales><string>en-US</string></Locales></ExtendedUpdateInfoParameters>
        <ClientPreferredLanguages><string>en-US</string></ClientPreferredLanguages>
        <ProductsParameters><SyncCurrentVersionOnly>false</SyncCurrentVersionOnly><DeviceAttributes>E:BranchReadinessLevel=CBB&amp;DchuNvidiaGrfxExists=1&amp;ProcessorIdentifier=%s&amp;CurrentBranch=rs_prerelease&amp;DataVer_RS5=1942&amp;FlightRing=Retail&amp;AttrDataVer=57&amp;InstallLanguage=en-US&amp;DchuAmdGrfxExists=1&amp;OSUILocale=en-US&amp;InstallationType=Client&amp;FlightingBranchName=&amp;OSSkuId=48&amp;GStatus=2&amp;DiceTpmVersion=2&amp;App=WU_STORE&amp;CurrentBuild=22631&amp;OSVersion=10.0.22631.1</DeviceAttributes><CallerAttributes>E:Interactive=1&amp;IsSeeker=1&amp;Acquisition=1&amp;SheddingAware=1&amp;</CallerAttributes><Products/></ProductsParameters>
      </parameters>
    </SyncUpdates>`, expires, html.EscapeString(cookie), html.EscapeString(wuCategoryID), procID)

	raw, err := c.postSOAP(ctx, c.fe3Base(), fe3SOAPEnvelope("SyncUpdates", "22222222-3333-4444-5555-666666666666", c.fe3Base(), body))
	if err != nil {
		return nil, err
	}

	var bestArchRev *fe3Revision
	var bestBundleRev *fe3Revision
	bestDeps := map[string]fe3Revision{}
	var depOrder []string
	for _, match := range xmlUpdateInfoRegex.FindAllSubmatch(raw, -1) {
		inner := xmlInnerXmlRegex.FindSubmatch(match[1])
		if len(inner) != 2 {
			continue
		}
		decoded := html.UnescapeString(string(inner[1]))
		uidM, revM, monM := xmlUpdateIDAttr.FindStringSubmatch(decoded), xmlRevNumAttr.FindStringSubmatch(decoded), xmlPackageMoniker.FindStringSubmatch(decoded)
		if len(uidM) != 2 || len(revM) != 2 || len(monM) != 2 {
			continue
		}
		lower := strings.ToLower(monM[1])
		isArchMatch := strings.Contains(lower, "_"+wantArch+"_") && !strings.Contains(lower, "_~_")
		isBundleMatch := strings.Contains(lower, "_neutral_") || strings.Contains(lower, "_~_")
		if !isArchMatch && !isBundleMatch {
			continue
		}
		rev := fe3Revision{
			UpdateID:       uidM[1],
			RevisionNumber: revM[1],
			PackageName:    monM[1],
			IsBundle:       isBundleMatch && !isArchMatch,
		}
		if c.matchesMainPackage(lower) {
			if isArchMatch {
				if bestArchRev == nil || compareMonikerVersion(rev.PackageName, bestArchRev.PackageName) >= 0 {
					copyRev := rev
					bestArchRev = &copyRev
				}
			} else if bestBundleRev == nil || compareMonikerVersion(rev.PackageName, bestBundleRev.PackageName) >= 0 {
				copyRev := rev
				bestBundleRev = &copyRev
			}
		} else if strings.Contains(lower, "vclibs") || strings.Contains(lower, "windowsappruntime") || strings.Contains(lower, "ui.xaml") || strings.Contains(lower, "net.native") {
			rev.IsDependency = true
			familyKey := monikerFamilyKey(rev.PackageName)
			if prev, exists := bestDeps[familyKey]; !exists {
				depOrder = append(depOrder, familyKey)
				bestDeps[familyKey] = rev
			} else if compareMonikerVersion(rev.PackageName, prev.PackageName) > 0 {
				bestDeps[familyKey] = rev
			}
		}
	}

	// Prefer arch-specific revision over neutral bundle revision so version comparisons
	// stay on the same dimension as local AppModel ArchVersion.
	mainRev := bestArchRev
	if mainRev == nil {
		mainRev = bestBundleRev
	}
	if mainRev == nil {
		return nil, nil
	}
	out := make([]fe3Revision, 0, 1+len(depOrder))
	out = append(out, *mainRev)
	for _, k := range depOrder {
		out = append(out, bestDeps[k])
	}
	return out, nil
}

func isLoopbackMSStoreURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if h == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(h)
	return err == nil && addr.Unmap().IsLoopback()
}

func validateCustomMSIXURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return errors.New(i18n.T("自定义 MSIX 地址格式无效", "Invalid custom MSIX URL format"))
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "https" {
		return nil
	}
	if scheme == "http" && isLoopbackMSStoreURL(raw) {
		return nil
	}
	return errors.New(i18n.T("出于安全要求，自定义 MSIX 地址必须使用 HTTPS（本地回环地址除外）", "For security reasons, custom MSIX URLs must use HTTPS (except loopback addresses)"))
}

func isAllowedFE3HTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "http") || u.User != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if port := u.Port(); port != "" && port != "80" {
		return false
	}
	const suffix = ".dl.delivery.mp.microsoft.com"
	return len(host) > len(suffix) && strings.HasSuffix(host, suffix)
}

func wrapMSStoreHTTPClient(base *http.Client, initialURL string) *http.Client {
	c := http.Client{}
	if base != nil {
		c = *base
	}
	u, err := url.Parse(strings.TrimSpace(initialURL))
	startLoopback := isLoopbackMSStoreURL(initialURL)
	startLoopbackHTTP := err == nil && strings.EqualFold(u.Scheme, "http") && startLoopback
	startFE3HTTP := isAllowedFE3HTTPURL(initialURL)
	prevRedirect := c.CheckRedirect
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		target := req.URL.String()
		if strings.EqualFold(req.URL.Scheme, "http") {
			allowLoopHop := startLoopbackHTTP && isLoopbackMSStoreURL(target)
			allowFE3Hop := startFE3HTTP && isAllowedFE3HTTPURL(target)
			if !allowLoopHop && !allowFE3Hop {
				return errors.New(i18n.T("拒绝非 HTTPS 或降级重定向地址", "refusing non-HTTPS or downgrade redirect URL"))
			}
		}
		if !strings.EqualFold(req.URL.Scheme, "http") && !strings.EqualFold(req.URL.Scheme, "https") {
			return errors.New(i18n.T("拒绝不支持的重定向协议", "refusing unsupported redirect scheme"))
		}
		targetLoopback := isLoopbackMSStoreURL(target)
		if !startLoopback && targetLoopback {
			return errors.New(i18n.T("拒绝公网地址重定向到本机回环地址", "refusing redirect from public URL to loopback host"))
		}
		if startLoopback && !targetLoopback {
			return errors.New(i18n.T("拒绝本机回环地址重定向到外部域名", "refusing redirect from loopback URL to external host"))
		}
		if prevRedirect != nil {
			return prevRedirect(req, via)
		}
		return nil
	}
	return &c
}

func monikerFamilyKey(moniker string) string {
	parts := strings.Split(moniker, "_")
	if len(parts) >= 3 {
		return strings.ToLower(parts[0] + "_" + parts[2])
	}
	return strings.ToLower(parts[0])
}

func extractMonikerVersion(moniker string) string {
	parts := strings.Split(strings.TrimSpace(moniker), "_")
	if len(parts) < 2 {
		return ""
	}
	ver := strings.TrimSpace(parts[1])
	if _, ok := parseDotVersionParts(ver); !ok {
		return ""
	}
	return ver
}

func parseDotVersionParts(ver string) ([]int, bool) {
	s := strings.TrimSpace(ver)
	segs := strings.Split(s, ".")
	if len(segs) < 2 {
		return nil, false
	}
	out := make([]int, len(segs))
	for i, seg := range segs {
		if seg == "" {
			return nil, false
		}
		for j := 0; j < len(seg); j++ {
			if seg[j] < '0' || seg[j] > '9' {
				return nil, false
			}
		}
		n, err := strconv.Atoi(seg)
		if err != nil || n < 0 {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}

func compareIntSlices(va, vb []int) int {
	n := max(len(va), len(vb))
	for i := 0; i < n; i++ {
		var ai, bi int
		if i < len(va) {
			ai = va[i]
		}
		if i < len(vb) {
			bi = vb[i]
		}
		if ai != bi {
			if ai > bi {
				return 1
			}
			return -1
		}
	}
	return 0
}

func compareMonikerVersion(a, b string) int {
	va, _ := parseDotVersionParts(extractMonikerVersion(a))
	vb, _ := parseDotVersionParts(extractMonikerVersion(b))
	return compareIntSlices(va, vb)
}

type fileLocationResp struct {
	URL        string `xml:"Url"`
	FileDigest string `xml:"FileDigest"`
}

func (c *StoreAppInstaller) fetchFE3RevisionURL(ctx context.Context, rev fe3Revision) (string, string, error) {
	endpoint := c.fe3Base() + "/secured"
	body := fmt.Sprintf(`<GetExtendedUpdateInfo2 xmlns="http://www.microsoft.com/SoftwareDistribution/Server/ClientWebService">
      <updateIDs><UpdateIdentity><UpdateID>%s</UpdateID><RevisionNumber>%s</RevisionNumber></UpdateIdentity></updateIDs>
      <infoTypes><XmlUpdateFragmentType>FileUrl</XmlUpdateFragmentType></infoTypes>
      <deviceAttributes>E:BranchReadinessLevel=CBB&amp;FlightRing=Retail&amp;OSVersion=10.0.22631.1</deviceAttributes>
    </GetExtendedUpdateInfo2>`, html.EscapeString(rev.UpdateID), html.EscapeString(rev.RevisionNumber))

	raw, err := c.postSOAP(ctx, endpoint, fe3SOAPEnvelope("GetExtendedUpdateInfo2", "33333333-4444-5555-6666-777777777777", endpoint, body))
	if err != nil {
		return "", "", err
	}

	var bestURL, bestDigest string
	bestRank := 0
	fe3Loopback := isLoopbackMSStoreURL(c.fe3Base())
	dec := xml.NewDecoder(bytes.NewReader(raw))
	for {
		tok, tErr := dec.Token()
		if tErr != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "FileLocation" {
			continue
		}
		var loc fileLocationResp
		if dec.DecodeElement(&loc, &se) != nil {
			continue
		}
		u := strings.TrimSpace(html.UnescapeString(loc.URL))
		lower := strings.ToLower(u)
		digest := strings.TrimSpace(loc.FileDigest)
		targetLoopback := isLoopbackMSStoreURL(u)
		if !fe3Loopback && targetLoopback {
			continue
		}
		isHTTPS := strings.HasPrefix(lower, "https://")
		isAllowedHTTP := (strings.HasPrefix(lower, "http://") && fe3Loopback && targetLoopback) || (isAllowedFE3HTTPURL(u) && digest != "")
		if u == "" || strings.Contains(lower, ".blockmap") || (!isHTTPS && !isAllowedHTTP) || (isHTTPS && validateCustomMSIXURL(u) != nil) {
			continue
		}
		isPkg := strings.Contains(lower, ".msix") || strings.Contains(lower, ".appx")
		if isHTTPS && isPkg {
			return u, digest, nil
		}
		rank := 1
		if isPkg {
			rank = 3
		} else if isHTTPS {
			rank = 2
		}
		if rank > bestRank {
			bestRank, bestURL, bestDigest = rank, u, digest
		}
	}
	return bestURL, bestDigest, nil
}
