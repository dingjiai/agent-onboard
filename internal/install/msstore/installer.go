package msstore

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/install"
)

const (
	// CodexProductID is the official Microsoft Store Product ID for OpenAI's
	// Windows desktop app with Codex coding workspace (OpenAI.Codex).
	CodexProductID = "9PLM9XGG6VKS"

	DefaultDisplayCatalogBase = "https://displaycatalog.mp.microsoft.com"
	DefaultFE3Endpoint        = "https://fe3.delivery.mp.microsoft.com/ClientWebService/client.asmx"
	DefaultOpenAICDNBase      = "https://persistent.oaistatic.com/codex-app-prod"
	DefaultStoreDeepLink      = "ms-windows-store://pdp/?productid=" + CodexProductID
)

// Channel identifies which tier of the cascading pipeline installed or opened Codex App.
type Channel string

const (
	ChannelCustomMirror Channel = "custom-mirror"
	ChannelMicrosoftCDN Channel = "microsoft-cdn"
	ChannelWinget       Channel = "winget"
	ChannelOpenAICDN    Channel = "openai-cdn"
	ChannelStoreLaunch  Channel = "store-launch"
)

// InstallResult describes the outcome of the cascading Codex App installer.
type InstallResult struct {
	Channel    Channel
	Detail     string
	StoreOpened bool
	Attempts   []string
}

// CodexAppInstaller implements the 4-tier cascading Windows installer for Codex App
// (with an optional custom mirror pre-tier) using strictly per-user non-admin APIs.
type CodexAppInstaller struct {
	AppHome            string
	ProductID          string
	TargetOS           string
	TargetArch         string
	CustomMSIXURL      string
	DisplayCatalogBase string
	FE3Endpoint        string
	OpenAICDNBase      string
	StoreDeepLink      string
	HTTPClient         *http.Client
	Runner             install.CommandRunner
	LookPath           func(string) (string, error)
	OpenStoreFn        func(uri string) error
	Progress           func(done, total int64)
	LogInfo            func(msg string)
	LogWarn            func(msg string)
}

func (c *CodexAppInstaller) info(msg string) {
	if c.LogInfo != nil {
		c.LogInfo(msg)
	}
}

func (c *CodexAppInstaller) warn(msg string) {
	if c.LogWarn != nil {
		c.LogWarn(msg)
	}
}

func (c *CodexAppInstaller) targetOS() string {
	if s := strings.TrimSpace(c.TargetOS); s != "" {
		return strings.ToLower(s)
	}
	return runtime.GOOS
}

func (c *CodexAppInstaller) targetArch() string {
	if s := strings.TrimSpace(c.TargetArch); s != "" {
		return strings.ToLower(s)
	}
	return runtime.GOARCH
}

func (c *CodexAppInstaller) productID() string {
	if s := strings.TrimSpace(c.ProductID); s != "" {
		return s
	}
	return CodexProductID
}

func (c *CodexAppInstaller) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

func (c *CodexAppInstaller) runner() install.CommandRunner {
	if c.Runner != nil {
		return c.Runner
	}
	return install.DefaultCommandRunner
}

func (c *CodexAppInstaller) lookPath() func(string) (string, error) {
	if c.LookPath != nil {
		return c.LookPath
	}
	return defaultLookPath
}

func (c *CodexAppInstaller) openStore() func(string) error {
	if c.OpenStoreFn != nil {
		return c.OpenStoreFn
	}
	return defaultOpenStoreURI
}

// Install runs the cascading pipeline:
//   0. Optional custom mirror MSIX URL (if configured via CustomMSIXURL / env)
//   1. Microsoft Store DisplayCatalog (market=US) + FE3 -> Microsoft CDN MSIX + Add-AppxPackage
//   2. Official winget msstore install
//   3. OpenAI static MSIX CDN (proxy-aware) + Add-AppxPackage
//   4. Launch Microsoft Store product page fallback
func (c *CodexAppInstaller) Install(ctx context.Context) (*InstallResult, error) {
	if c.targetOS() != "windows" {
		return nil, fmt.Errorf("Codex App 自动安装目前仅支持 Windows 10/11（当前系统：%s）", c.targetOS())
	}

	res := &InstallResult{}
	cacheDir := filepath.Join(c.AppHome, "cache", "codex-app")
	if strings.TrimSpace(c.AppHome) == "" {
		cacheDir = filepath.Join(os.TempDir(), "agent-onboard-codex-app")
	}

	// Pre-tier: Optional custom mirror URL
	if customURL := strings.TrimSpace(c.CustomMSIXURL); customURL != "" {
		c.info("正在从自定义镜像下载 Codex App 安装包...")
		if err := c.downloadAndInstallMSIX(ctx, customURL, nil, cacheDir); err == nil {
			res.Channel = ChannelCustomMirror
			res.Detail = "已通过自定义镜像安装 Codex App（免管理员）"
			return res, nil
		} else {
			res.Attempts = append(res.Attempts, "自定义镜像："+err.Error())
			c.warn("自定义镜像安装未成功，将自动切换下一级官方通道：" + err.Error())
		}
	}

	// Tier 1: Microsoft Store DisplayCatalog (market=US) + FE3 -> Microsoft China-accessible CDN
	c.info("第 1 级通道：正在解析微软官方 CDN 直链（绕过国区商店限制）...")
	if mainURL, depURLs, err := c.resolveMicrosoftCDNPackages(ctx); err == nil && mainURL != "" {
		c.info("已获取微软官方签名安装包直链，正在高速下载并安装（免管理员）...")
		if instErr := c.downloadAndInstallMSIX(ctx, mainURL, depURLs, cacheDir); instErr == nil {
			res.Channel = ChannelMicrosoftCDN
			res.Detail = "已通过微软官方 CDN 高速安装 Codex App（免管理员）"
			return res, nil
		} else {
			res.Attempts = append(res.Attempts, "微软 CDN 安装："+instErr.Error())
			c.warn("微软官方 CDN 安装未成功，正在自动切换第 2 级 winget 通道：" + instErr.Error())
		}
	} else if err != nil {
		res.Attempts = append(res.Attempts, "微软 CDN 解析："+err.Error())
		c.warn("微软官方 CDN 直链解析未命中，正在自动切换第 2 级 winget 通道：" + err.Error())
	}

	// Tier 2: Official winget msstore
	c.info("第 2 级通道：正在检查本机 winget 并尝试微软商店官方源安装...")
	if err := c.installViaWinget(ctx); err == nil {
		res.Channel = ChannelWinget
		res.Detail = "已通过官方 winget（msstore）完成安装"
		return res, nil
	} else {
		res.Attempts = append(res.Attempts, "winget："+err.Error())
		c.warn("winget 通道未成功，正在自动切换第 3 级 OpenAI 官方直链：" + err.Error())
	}

	// Tier 3: OpenAI official static MSIX CDN (works well when user has proxy)
	openaiURL := c.openAIMSIXURL()
	c.info("第 3 级通道：正在尝试 OpenAI 官方 MSIX 直链...")
	if err := c.downloadAndInstallMSIX(ctx, openaiURL, nil, cacheDir); err == nil {
		res.Channel = ChannelOpenAICDN
		res.Detail = "已通过 OpenAI 官方 MSIX 直链完成安装（免管理员）"
		return res, nil
	} else {
		res.Attempts = append(res.Attempts, "OpenAI 官方直链："+err.Error())
		c.warn("OpenAI 官方直链未连通，正在切换第 4 级微软商店页面兜底：" + err.Error())
	}

	// Tier 4: Launch Microsoft Store product page fallback
	deepLink := strings.TrimSpace(c.StoreDeepLink)
	if deepLink == "" {
		deepLink = "ms-windows-store://pdp/?productid=" + c.productID()
	}
	if err := c.openStore()(deepLink); err == nil {
		res.Channel = ChannelStoreLaunch
		res.StoreOpened = true
		res.Detail = "已为你打开 Microsoft Store 的 Codex App 页面，请在商店窗口中点击「获取」完成安装"
		return res, nil
	} else {
		res.Attempts = append(res.Attempts, "唤起微软商店："+err.Error())
	}

	return res, fmt.Errorf("所有自动安装通道均未成功（%s）", strings.Join(res.Attempts, "；"))
}

func (c *CodexAppInstaller) openAIMSIXURL() string {
	base := strings.TrimRight(strings.TrimSpace(c.OpenAICDNBase), "/")
	if base == "" {
		base = DefaultOpenAICDNBase
	}
	file := "ChatGPT-x64.msix"
	if c.targetArch() == "arm64" {
		file = "ChatGPT-arm64.msix"
	}
	return base + "/" + file
}

func (c *CodexAppInstaller) installViaWinget(ctx context.Context) error {
	wingetBin, err := c.lookPath()("winget")
	if err != nil {
		return errors.New("当前系统未安装 winget")
	}
	args := []string{
		"install",
		"--id", c.productID(),
		"-s", "msstore",
		"--accept-package-agreements",
		"--accept-source-agreements",
		"--silent",
	}
	out, runErr := c.runner()(ctx, wingetBin, args, nil)
	if runErr != nil {
		trimmed := strings.TrimSpace(out)
		if trimmed != "" {
			return fmt.Errorf("%v (%s)", runErr, trimmed)
		}
		return runErr
	}
	return nil
}

func (c *CodexAppInstaller) downloadAndInstallMSIX(ctx context.Context, mainURL string, depURLs []string, cacheDir string) error {
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return fmt.Errorf("创建缓存目录失败：%w", err)
	}

	mainPath := filepath.Join(cacheDir, "codex-app.msix")
	defer os.Remove(mainPath)

	if err := c.downloadToFile(ctx, mainURL, mainPath, c.Progress); err != nil {
		return fmt.Errorf("下载 MSIX 失败：%w", err)
	}

	var depPaths []string
	for i, du := range depURLs {
		depPath := filepath.Join(cacheDir, fmt.Sprintf("dep-%d.appx", i))
		if err := c.downloadToFile(ctx, du, depPath, nil); err != nil {
			// Best-effort dependency download; proceed so already-installed VCLibs don't block.
			continue
		}
		depPaths = append(depPaths, depPath)
		defer os.Remove(depPath)
	}

	psScript := buildAddAppxCommand(mainPath, depPaths)
	psArgs := []string{"-NoProfile", "-NonInteractive", "-Command", psScript}
	out, err := c.runner()(ctx, "powershell.exe", psArgs, nil)
	if err != nil {
		trimmed := strings.TrimSpace(out)
		if trimmed != "" {
			return fmt.Errorf("Add-AppxPackage 失败：%v (%s)", err, trimmed)
		}
		return fmt.Errorf("Add-AppxPackage 失败：%w", err)
	}
	return nil
}

func (c *CodexAppInstaller) downloadToFile(ctx context.Context, targetURL, destPath string, progress func(done, total int64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	partPath := destPath + ".part"
	_ = os.Remove(partPath)
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	total := resp.ContentLength
	var written int64
	buf := make([]byte, 64*1024)
	for {
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := f.Write(buf[:n]); wErr != nil {
				_ = f.Close()
				_ = os.Remove(partPath)
				return wErr
			}
			written += int64(n)
			if progress != nil && total > 0 {
				progress(written, total)
			}
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				break
			}
			_ = f.Close()
			_ = os.Remove(partPath)
			return rErr
		}
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(partPath)
		return err
	}
	if written == 0 {
		_ = os.Remove(partPath)
		return errors.New("下载文件为空")
	}
	return os.Rename(partPath, destPath)
}

func buildAddAppxCommand(mainPath string, depPaths []string) string {
	quote := func(p string) string {
		return "'" + strings.ReplaceAll(p, "'", "''") + "'"
	}
	cmd := "$ErrorActionPreference='Stop'; Add-AppxPackage -Path " + quote(mainPath)
	if len(depPaths) > 0 {
		quoted := make([]string, 0, len(depPaths))
		for _, d := range depPaths {
			quoted = append(quoted, quote(d))
		}
		cmd += " -DependencyPath @(" + strings.Join(quoted, ",") + ")"
	}
	return cmd
}

// resolveMicrosoftCDNPackages queries Microsoft's DisplayCatalog (with market=US
// to bypass CN regional Store blocks) and FE3 delivery service to resolve official
// signed MSIX download URLs hosted on Microsoft's China-accessible CDN.
func (c *CodexAppInstaller) resolveMicrosoftCDNPackages(ctx context.Context) (mainURL string, depURLs []string, err error) {
	wuCategoryID, err := c.fetchWuCategoryID(ctx)
	if err != nil {
		return "", nil, err
	}
	cookie, err := c.fetchFE3Cookie(ctx)
	if err != nil {
		return "", nil, err
	}
	revisions, err := c.fetchFE3UpdateRevisions(ctx, cookie, wuCategoryID)
	if err != nil {
		return "", nil, err
	}
	if len(revisions) == 0 {
		return "", nil, errors.New("FE3 未返回匹配当前系统架构的安装包")
	}

	urls, err := c.fetchFE3DownloadURLs(ctx, cookie, revisions)
	if err != nil {
		return "", nil, err
	}
	if len(urls) == 0 {
		return "", nil, errors.New("FE3 未返回有效下载直链")
	}

	// First revision is our chosen main MSIX package; remaining revisions are framework dependencies.
	mainURL = urls[0]
	if len(urls) > 1 {
		depURLs = urls[1:]
	}
	return mainURL, depURLs, nil
}

func (c *CodexAppInstaller) fetchWuCategoryID(ctx context.Context) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(c.DisplayCatalogBase), "/")
	if base == "" {
		base = DefaultDisplayCatalogBase
	}
	u := fmt.Sprintf("%s/v7.0/products?bigIds=%s&market=US&languages=en-us&MS-CV=DGU1mcuYo0WMMp+F.1", base, c.productID())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("DisplayCatalog 返回 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if catID := extractWuCategoryID(body); catID != "" {
		return catID, nil
	}
	return "", errors.New("DisplayCatalog 响应中未找到 WuCategoryId")
}

var wuCategoryRegex = regexp.MustCompile(`"WuCategoryId"\s*:\s*"([0-9a-fA-F-]+)"`)

func extractWuCategoryID(raw []byte) string {
	// DisplayCatalog nests FulfillmentData as a JSON-encoded string inside JSON; unescape first.
	unescaped := strings.ReplaceAll(string(raw), `\"`, `"`)
	if m := wuCategoryRegex.FindStringSubmatch(unescaped); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	var generic map[string]any
	if json.Unmarshal(raw, &generic) == nil {
		if m := wuCategoryRegex.FindStringSubmatch(string(raw)); len(m) == 2 {
			return strings.TrimSpace(m[1])
		}
	}
	return ""
}

func (c *CodexAppInstaller) fe3Base() string {
	base := strings.TrimRight(strings.TrimSpace(c.FE3Endpoint), "/")
	if base == "" {
		base = DefaultFE3Endpoint
	}
	return base
}

func (c *CodexAppInstaller) postSOAP(ctx context.Context, endpoint, body string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewBufferString(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/soap+xml; charset=utf-8")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("FE3 返回 HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}

var encryptedDataRegex = regexp.MustCompile(`<EncryptedData>([^<]+)</EncryptedData>`)

func (c *CodexAppInstaller) fetchFE3Cookie(ctx context.Context) (string, error) {
	now := time.Now().UTC()
	created := now.Format(time.RFC3339)
	expires := now.Add(5 * time.Minute).Format(time.RFC3339)
	envelope := fmt.Sprintf(`<s:Envelope xmlns:a="http://www.w3.org/2005/08/addressing" xmlns:s="http://www.w3.org/2003/05/soap-envelope">
  <s:Header>
    <a:Action s:mustUnderstand="1">http://www.microsoft.com/SoftwareDistribution/Server/ClientWebService/GetCookie</a:Action>
    <a:MessageID>urn:uuid:11111111-2222-3333-4444-555555555555</a:MessageID>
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
  <s:Body><GetCookie xmlns="http://www.microsoft.com/SoftwareDistribution/Server/ClientWebService"/></s:Body>
</s:Envelope>`, c.fe3Base(), created, expires)

	raw, err := c.postSOAP(ctx, c.fe3Base(), envelope)
	if err != nil {
		return "", err
	}
	m := encryptedDataRegex.FindSubmatch(raw)
	if len(m) != 2 {
		return "", errors.New("FE3 GetCookie 未返回 EncryptedData")
	}
	return string(m[1]), nil
}

type fe3Revision struct {
	UpdateID       string
	RevisionNumber string
	PackageName    string
	IsDependency   bool
}

var (
	xmlUpdateInfoRegex = regexp.MustCompile(`(?s)<UpdateInfo>(.*?)</UpdateInfo>`)
	xmlInnerXmlRegex   = regexp.MustCompile(`(?s)<Xml>(.*?)</Xml>`)
	xmlUpdateIDAttr    = regexp.MustCompile(`UpdateID="([^"]+)"`)
	xmlRevNumAttr      = regexp.MustCompile(`RevisionNumber="([^"]+)"`)
	xmlPackageMoniker  = regexp.MustCompile(`PackageMoniker="([^"]+)"`)
)

func (c *CodexAppInstaller) fetchFE3UpdateRevisions(ctx context.Context, cookie, wuCategoryID string) ([]fe3Revision, error) {
	now := time.Now().UTC()
	created := now.Format(time.RFC3339)
	expires := now.Add(5 * time.Minute).Format(time.RFC3339)
	envelope := fmt.Sprintf(`<s:Envelope xmlns:a="http://www.w3.org/2005/08/addressing" xmlns:s="http://www.w3.org/2003/05/soap-envelope">
  <s:Header>
    <a:Action s:mustUnderstand="1">http://www.microsoft.com/SoftwareDistribution/Server/ClientWebService/SyncUpdates</a:Action>
    <a:MessageID>urn:uuid:22222222-3333-4444-5555-666666666666</a:MessageID>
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
  <s:Body>
    <SyncUpdates xmlns="http://www.microsoft.com/SoftwareDistribution/Server/ClientWebService">
      <cookie><Expiration>%s</Expiration><EncryptedData>%s</EncryptedData></cookie>
      <parameters>
        <ExpressQuery>false</ExpressQuery>
        <InstalledNonLeafUpdateIDs><int>1</int><int>2</int><int>3</int><int>11</int><int>19</int><int>2359974</int><int>5169044</int><int>8788830</int></InstalledNonLeafUpdateIDs>
        <OtherCachedUpdateIDs/>
        <SkipSoftwareSync>false</SkipSoftwareSync>
        <NeedTwoGroupOutOfScopeUpdates>true</NeedTwoGroupOutOfScopeUpdates>
        <FilterAppCategoryIds><CategoryIdentifier><Id>%s</Id></CategoryIdentifier></FilterAppCategoryIds>
        <TreatAppCategoryIdsAsInstalled>true</TreatAppCategoryIdsAsInstalled>
        <AlsoPerformRegularSync>false</AlsoPerformRegularSync>
        <ComputerSpec/>
        <ExtendedUpdateInfoParameters><XmlUpdateFragmentTypes><XmlUpdateFragmentType>Extended</XmlUpdateFragmentType></XmlUpdateFragmentTypes><Locales><string>en-US</string></Locales></ExtendedUpdateInfoParameters>
        <ClientPreferredLanguages><string>en-US</string></ClientPreferredLanguages>
        <ProductsParameters><SyncCurrentVersionOnly>false</SyncCurrentVersionOnly><DeviceAttributes>E:BranchReadinessLevel=CBB&amp;DchuNvidiaGrfxExists=1&amp;ProcessorIdentifier=Intel64&amp;CurrentBranch=rs_prerelease&amp;DataVer_RS5=1942&amp;FlightRing=Retail&amp;AttrDataVer=57&amp;InstallLanguage=en-US&amp;DchuAmdGrfxExists=1&amp;OSUILocale=en-US&amp;InstallationType=Client&amp;FlightingBranchName=&amp;OSSkuId=48&amp;GStatus=2&amp;DiceTpmVersion=2&amp;App=WU_STORE&amp;CurrentBuild=22631&amp;OSVersion=10.0.22631.1</DeviceAttributes><CallerAttributes>E:Interactive=1&amp;IsSeeker=1&amp;Acquisition=1&amp;SheddingAware=1&amp;</CallerAttributes><Products/></ProductsParameters>
      </parameters>
    </SyncUpdates>
  </s:Body>
</s:Envelope>`, c.fe3Base(), created, expires, expires, cookie, wuCategoryID)

	raw, err := c.postSOAP(ctx, c.fe3Base(), envelope)
	if err != nil {
		return nil, err
	}

	wantArchToken := "x64"
	if c.targetArch() == "arm64" {
		wantArchToken = "arm64"
	}

	var mainRev *fe3Revision
	var deps []fe3Revision

	for _, match := range xmlUpdateInfoRegex.FindAllSubmatch(raw, -1) {
		innerMatch := xmlInnerXmlRegex.FindSubmatch(match[1])
		if len(innerMatch) != 2 {
			continue
		}
		decoded := html.UnescapeString(string(innerMatch[1]))
		uidM := xmlUpdateIDAttr.FindStringSubmatch(decoded)
		revM := xmlRevNumAttr.FindStringSubmatch(decoded)
		monM := xmlPackageMoniker.FindStringSubmatch(decoded)
		if len(uidM) != 2 || len(revM) != 2 || len(monM) != 2 {
			continue
		}
		moniker := monM[1]
		lower := strings.ToLower(moniker)
		if !strings.Contains(lower, "_"+wantArchToken+"_") && !strings.Contains(lower, "_neutral_") {
			continue
		}
		rev := fe3Revision{
			UpdateID:       uidM[1],
			RevisionNumber: revM[1],
			PackageName:    moniker,
		}
		if strings.Contains(lower, "openai") || strings.Contains(lower, "codex") || strings.Contains(lower, "chatgpt") {
			if mainRev == nil || strings.Contains(lower, "_"+wantArchToken+"_") {
				copyRev := rev
				mainRev = &copyRev
			}
		} else if strings.Contains(lower, "vclibs") || strings.Contains(lower, "windowsappruntime") || strings.Contains(lower, "ui.xaml") {
			rev.IsDependency = true
			deps = append(deps, rev)
		}
	}

	if mainRev == nil {
		return nil, nil
	}
	return append([]fe3Revision{*mainRev}, deps...), nil
}

type fileLocationResp struct {
	URL string `xml:"Url"`
}

var fileLocationURLRegex = regexp.MustCompile(`<FileLocation>.*?<Url>([^<]+)</Url>.*?</FileLocation>`)

func (c *CodexAppInstaller) fetchFE3DownloadURLs(ctx context.Context, cookie string, revisions []fe3Revision) ([]string, error) {
	now := time.Now().UTC()
	created := now.Format(time.RFC3339)
	expires := now.Add(5 * time.Minute).Format(time.RFC3339)

	var revXML strings.Builder
	for _, r := range revisions {
		fmt.Fprintf(&revXML, `<UpdateIdentity><UpdateID>%s</UpdateID><RevisionNumber>%s</RevisionNumber></UpdateIdentity>`, r.UpdateID, r.RevisionNumber)
	}

	endpoint := c.fe3Base() + "/secured"
	envelope := fmt.Sprintf(`<s:Envelope xmlns:a="http://www.w3.org/2005/08/addressing" xmlns:s="http://www.w3.org/2003/05/soap-envelope">
  <s:Header>
    <a:Action s:mustUnderstand="1">http://www.microsoft.com/SoftwareDistribution/Server/ClientWebService/GetExtendedUpdateInfo2</a:Action>
    <a:MessageID>urn:uuid:33333333-4444-5555-6666-777777777777</a:MessageID>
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
  <s:Body>
    <GetExtendedUpdateInfo2 xmlns="http://www.microsoft.com/SoftwareDistribution/Server/ClientWebService">
      <updateIDs>%s</updateIDs>
      <infoTypes><XmlUpdateFragmentType>FileUrl</XmlUpdateFragmentType></infoTypes>
      <deviceAttributes>E:BranchReadinessLevel=CBB&amp;FlightRing=Retail&amp;OSVersion=10.0.22631.1</deviceAttributes>
    </GetExtendedUpdateInfo2>
  </s:Body>
</s:Envelope>`, endpoint, created, expires, revXML.String())
	_ = cookie

	raw, err := c.postSOAP(ctx, endpoint, envelope)
	if err != nil {
		return nil, err
	}

	// Parse <FileLocation><Url>...</Url></FileLocation> elements cleanly.
	var urls []string
	seen := map[string]struct{}{}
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
		if u == "" || (!strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://")) {
			continue
		}
		// Skip tiny blockmap files; select actual package binaries.
		if strings.Contains(strings.ToLower(u), ".blockmap") {
			continue
		}
		if _, dup := seen[u]; dup {
			continue
		}
		seen[u] = struct{}{}
		urls = append(urls, u)
	}
	_ = fileLocationURLRegex
	return urls, nil
}
