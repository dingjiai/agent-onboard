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
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
)

const (
	CodexProductID            = "9PLM9XGG6VKS"
	DefaultDisplayCatalogBase = "https://displaycatalog.mp.microsoft.com"
	DefaultFE3Endpoint        = "https://fe3.delivery.mp.microsoft.com/ClientWebService/client.asmx"
	DefaultOpenAICDNBase      = "https://persistent.oaistatic.com/codex-app-prod"
	DefaultStoreDeepLink      = "ms-windows-store://pdp/?productid=" + CodexProductID
)

type Channel string

const (
	ChannelCustomMirror Channel = "custom-mirror"
	ChannelMicrosoftCDN Channel = "microsoft-cdn"
	ChannelWinget       Channel = "winget"
	ChannelOpenAICDN    Channel = "openai-cdn"
	ChannelStoreLaunch  Channel = "store-launch"
)

type InstallResult struct {
	Channel     Channel
	Detail      string
	StoreOpened bool
	Attempts    []string
}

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

// Install runs the 4-tier cascading per-user installer pipeline for Codex App.
func (c *CodexAppInstaller) Install(ctx context.Context) (*InstallResult, error) {
	if c.targetOS() != "windows" {
		return nil, fmt.Errorf(i18n.T("Codex App 自动安装目前仅支持 Windows 10/11（当前系统：%s）", "Automatic Codex App installation currently supports Windows 10/11 only (current OS: %s)"), c.targetOS())
	}

	res := &InstallResult{}
	cacheDir := filepath.Join(c.AppHome, "cache", "codex-app")
	if strings.TrimSpace(c.AppHome) == "" {
		cacheDir = filepath.Join(os.TempDir(), "agent-onboard-codex-app")
	}

	if customURL := strings.TrimSpace(c.CustomMSIXURL); customURL != "" {
		if err := validateCustomMSIXURL(customURL); err != nil {
			res.Attempts = append(res.Attempts, i18n.T("自定义镜像：", "Custom mirror: ")+err.Error())
			c.warn(i18n.T("自定义镜像地址未通过安全校验，将自动切换下一级官方通道：", "Custom mirror URL failed security validation; falling back to the next official channel: ") + err.Error())
		} else {
			c.info(i18n.T("正在从自定义镜像下载 Codex App 安装包...", "Downloading Codex App installer from custom mirror..."))
			if err := c.downloadAndInstallMSIX(ctx, customURL, nil, cacheDir); err == nil {
				res.Channel, res.Detail = ChannelCustomMirror, i18n.T("已通过自定义镜像安装 Codex App（免管理员）", "Installed Codex App via custom mirror (no admin required)")
				return res, nil
			} else {
				res.Attempts = append(res.Attempts, i18n.T("自定义镜像：", "Custom mirror: ")+err.Error())
				c.warn(i18n.T("自定义镜像安装未成功，将自动切换下一级官方通道：", "Custom mirror installation failed; falling back to the next official channel: ") + err.Error())
			}
		}
	}

	c.info(i18n.T("第 1 级通道：正在解析微软官方 CDN 直链（绕过国区商店限制）...", "Tier 1 channel: resolving direct Microsoft CDN package URL..."))
	if mainURL, depURLs, err := c.resolveMicrosoftCDNPackages(ctx); err == nil && mainURL != "" {
		c.info(i18n.T("已获取微软官方签名安装包直链，正在高速下载并安装（免管理员）...", "Resolved signed Microsoft CDN package URL; downloading and installing (no admin required)..."))
		if instErr := c.downloadAndInstallMSIX(ctx, mainURL, depURLs, cacheDir); instErr == nil {
			res.Channel, res.Detail = ChannelMicrosoftCDN, i18n.T("已通过微软官方 CDN 高速安装 Codex App（免管理员）", "Installed Codex App via Microsoft CDN (no admin required)")
			return res, nil
		} else {
			res.Attempts = append(res.Attempts, i18n.T("微软 CDN 安装：", "Microsoft CDN install: ")+instErr.Error())
			c.warn(i18n.T("微软官方 CDN 安装未成功，正在自动切换第 2 级 winget 通道：", "Microsoft CDN installation failed; falling back to Tier 2 winget channel: ") + instErr.Error())
		}
	} else if err != nil {
		res.Attempts = append(res.Attempts, i18n.T("微软 CDN 解析：", "Microsoft CDN resolution: ")+err.Error())
		c.warn(i18n.T("微软官方 CDN 直链解析未命中，正在自动切换第 2 级 winget 通道：", "Microsoft CDN direct URL resolution failed; falling back to Tier 2 winget channel: ") + err.Error())
	}

	c.info(i18n.T("第 2 级通道：正在检查本机 winget 并尝试微软商店官方源安装...", "Tier 2 channel: checking local winget and trying Microsoft Store source..."))
	if err := c.installViaWinget(ctx); err == nil {
		res.Channel, res.Detail = ChannelWinget, i18n.T("已通过官方 winget（msstore）完成安装", "Installed via official winget (msstore)")
		return res, nil
	} else {
		res.Attempts = append(res.Attempts, i18n.T("winget：", "winget: ")+err.Error())
		c.warn(i18n.T("winget 通道未成功，正在自动切换第 3 级 OpenAI 官方直链：", "winget channel failed; falling back to Tier 3 OpenAI direct MSIX URL: ") + err.Error())
	}

	c.info(i18n.T("第 3 级通道：正在尝试 OpenAI 官方 MSIX 直链...", "Tier 3 channel: trying OpenAI official MSIX direct URL..."))
	if err := c.downloadAndInstallMSIX(ctx, c.openAIMSIXURL(), nil, cacheDir); err == nil {
		res.Channel, res.Detail = ChannelOpenAICDN, i18n.T("已通过 OpenAI 官方 MSIX 直链完成安装（免管理员）", "Installed via OpenAI official MSIX direct URL (no admin required)")
		return res, nil
	} else {
		res.Attempts = append(res.Attempts, i18n.T("OpenAI 官方直链：", "OpenAI direct URL: ")+err.Error())
		c.warn(i18n.T("OpenAI 官方直链未连通，正在切换第 4 级微软商店页面兜底：", "OpenAI direct URL unreachable; falling back to Tier 4 Microsoft Store page: ") + err.Error())
	}

	deepLink := strings.TrimSpace(c.StoreDeepLink)
	if deepLink == "" {
		deepLink = "ms-windows-store://pdp/?productid=" + c.productID()
	}
	if err := c.openStore()(deepLink); err == nil {
		res.Channel, res.StoreOpened = ChannelStoreLaunch, true
		res.Detail = i18n.T("已为你打开 Microsoft Store 的 Codex App 页面，请在商店窗口中点击「获取」完成安装", "Opened the Codex App page in Microsoft Store; click 'Get' in the Store window to complete installation")
		return res, nil
	} else {
		res.Attempts = append(res.Attempts, i18n.T("唤起微软商店：", "Launch Microsoft Store: ")+err.Error())
	}

	return res, fmt.Errorf(i18n.T("所有自动安装通道均未成功（%s）", "All automatic installation channels failed (%s)"), strings.Join(res.Attempts, i18n.T("；", "; ")))
}

func (c *CodexAppInstaller) openAIMSIXURL() string {
	base := strings.TrimRight(strings.TrimSpace(c.OpenAICDNBase), "/")
	if base == "" {
		base = DefaultOpenAICDNBase
	}
	if c.targetArch() == "arm64" {
		return base + "/ChatGPT-arm64.msix"
	}
	return base + "/ChatGPT-x64.msix"
}

func (c *CodexAppInstaller) installViaWinget(ctx context.Context) error {
	wingetBin, err := c.lookPath()("winget")
	if err != nil {
		return errors.New(i18n.T("当前系统未安装 winget", "winget is not installed on this system"))
	}
	args := []string{"install", "--id", c.productID(), "-s", "msstore", "--accept-package-agreements", "--accept-source-agreements", "--silent"}
	out, runErr := c.runner()(ctx, wingetBin, args, nil)
	if runErr != nil {
		if trimmed := strings.TrimSpace(out); trimmed != "" {
			return fmt.Errorf("%v (%s)", runErr, trimmed)
		}
		return runErr
	}
	return nil
}

func (c *CodexAppInstaller) downloadAndInstallMSIX(ctx context.Context, mainURL string, depURLs []string, cacheDir string) error {
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return fmt.Errorf(i18n.T("创建缓存目录失败：%w", "failed to create cache directory: %w"), err)
	}
	mainPath := filepath.Join(cacheDir, "codex-app.msix")
	defer os.Remove(mainPath)
	defer os.Remove(mainPath + ".part")

	if err := download.FetchFile(ctx, download.Options{
		URL: mainURL, DestPath: mainPath, SkipSHA256: true, HTTPClient: c.httpClient(), Progress: c.Progress,
	}); err != nil {
		return fmt.Errorf(i18n.T("下载 MSIX 失败：%w", "failed to download MSIX: %w"), err)
	}

	var depPaths []string
	for i, du := range depURLs {
		depPath := filepath.Join(cacheDir, fmt.Sprintf("dep-%d.appx", i))
		defer os.Remove(depPath + ".part")
		if err := download.FetchFile(ctx, download.Options{
			URL: du, DestPath: depPath, SkipSHA256: true, HTTPClient: c.httpClient(),
		}); err != nil {
			continue
		}
		depPaths = append(depPaths, depPath)
		defer os.Remove(depPath)
	}

	psExe := cmdutil.ResolveSystemExe(nil, `WindowsPowerShell\v1.0\powershell.exe`)
	psArgs := []string{"-NoProfile", "-NonInteractive", "-Command", buildAddAppxCommand(mainPath, depPaths)}
	out, err := c.runner()(ctx, psExe, psArgs, nil)
	if err != nil {
		if trimmed := strings.TrimSpace(out); trimmed != "" {
			return fmt.Errorf(i18n.T("Add-AppxPackage 失败：%v (%s)", "Add-AppxPackage failed: %v (%s)"), err, trimmed)
		}
		return fmt.Errorf(i18n.T("Add-AppxPackage 失败：%w", "Add-AppxPackage failed: %w"), err)
	}
	return nil
}

func buildAddAppxCommand(mainPath string, depPaths []string) string {
	quote := func(p string) string { return "'" + strings.ReplaceAll(p, "'", "''") + "'" }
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

func (c *CodexAppInstaller) resolveMicrosoftCDNPackages(ctx context.Context) (string, []string, error) {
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
		return "", nil, errors.New(i18n.T("FE3 未返回匹配当前系统架构的安装包", "FE3 returned no package matching the current system architecture"))
	}

	// Resolve each revision individually so multiple CDN mirrors for one revision
	// can never spill over into -DependencyPath or corrupt main/dep ordering.
	mainURL, err := c.fetchFE3RevisionURL(ctx, revisions[0])
	if err != nil || mainURL == "" {
		if err != nil {
			return "", nil, err
		}
		return "", nil, errors.New(i18n.T("FE3 未返回主包有效下载直链", "FE3 returned no valid direct download URL for the main package"))
	}
	var depURLs []string
	for _, dep := range revisions[1:] {
		if du, dErr := c.fetchFE3RevisionURL(ctx, dep); dErr == nil && du != "" {
			depURLs = append(depURLs, du)
		}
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
		return "", fmt.Errorf(i18n.T("DisplayCatalog 返回 HTTP %d", "DisplayCatalog returned HTTP %d"), resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if catID := extractWuCategoryID(body); catID != "" {
		return catID, nil
	}
	return "", errors.New(i18n.T("DisplayCatalog 响应中未找到 WuCategoryId", "WuCategoryId not found in DisplayCatalog response"))
}

var wuCategoryRegex = regexp.MustCompile(`"WuCategoryId"\s*:\s*"([0-9a-fA-F-]+)"`)

func extractWuCategoryID(raw []byte) string {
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
	if base := strings.TrimRight(strings.TrimSpace(c.FE3Endpoint), "/"); base != "" {
		return base
	}
	return DefaultFE3Endpoint
}

func (c *CodexAppInstaller) postSOAP(ctx context.Context, endpoint, body string) ([]byte, error) {
	soapCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(soapCtx, http.MethodPost, endpoint, bytes.NewBufferString(body))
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
</s:Envelope>`, action, msgID, to, now.Format(time.RFC3339), now.Add(5*time.Minute).Format(time.RFC3339), bodyXML)
}

var encryptedDataRegex = regexp.MustCompile(`<EncryptedData>([^<]+)</EncryptedData>`)

func (c *CodexAppInstaller) fetchFE3Cookie(ctx context.Context) (string, error) {
	body := `<GetCookie xmlns="http://www.microsoft.com/SoftwareDistribution/Server/ClientWebService"/>`
	raw, err := c.postSOAP(ctx, c.fe3Base(), fe3SOAPEnvelope("GetCookie", "11111111-2222-3333-4444-555555555555", c.fe3Base(), body))
	if err != nil {
		return "", err
	}
	m := encryptedDataRegex.FindSubmatch(raw)
	if len(m) != 2 {
		return "", errors.New(i18n.T("FE3 GetCookie 未返回 EncryptedData", "FE3 GetCookie did not return EncryptedData"))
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
    </SyncUpdates>`, expires, cookie, wuCategoryID, procID)

	raw, err := c.postSOAP(ctx, c.fe3Base(), fe3SOAPEnvelope("SyncUpdates", "22222222-3333-4444-5555-666666666666", c.fe3Base(), body))
	if err != nil {
		return nil, err
	}

	var mainRev *fe3Revision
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
		if !strings.Contains(lower, "_"+wantArch+"_") && !strings.Contains(lower, "_neutral_") {
			continue
		}
		rev := fe3Revision{UpdateID: uidM[1], RevisionNumber: revM[1], PackageName: monM[1]}
		if strings.Contains(lower, "openai") || strings.Contains(lower, "codex") || strings.Contains(lower, "chatgpt") {
			if mainRev == nil || (strings.Contains(lower, "_"+wantArch+"_") && compareMonikerVersion(rev.PackageName, mainRev.PackageName) >= 0) {
				copyRev := rev
				mainRev = &copyRev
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

func validateCustomMSIXURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return errors.New(i18n.T("自定义 MSIX 地址格式无效", "Invalid custom MSIX URL format"))
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "https" {
		return nil
	}
	if scheme == "http" {
		host := strings.ToLower(u.Hostname())
		if host == "localhost" {
			return nil
		}
		if addr, err := netip.ParseAddr(host); err == nil && addr.IsLoopback() {
			return nil
		}
	}
	return errors.New(i18n.T("出于安全要求，自定义 MSIX 地址必须使用 HTTPS（本地回环地址除外）", "For security reasons, custom MSIX URLs must use HTTPS (except loopback addresses)"))
}

func monikerFamilyKey(moniker string) string {
	parts := strings.Split(moniker, "_")
	if len(parts) >= 3 {
		return strings.ToLower(parts[0] + "_" + parts[2])
	}
	return strings.ToLower(parts[0])
}

func compareMonikerVersion(a, b string) int {
	parse := func(m string) []int {
		parts := strings.Split(m, "_")
		if len(parts) < 2 {
			return nil
		}
		segs := strings.Split(parts[1], ".")
		out := make([]int, len(segs))
		for i, s := range segs {
			out[i], _ = strconv.Atoi(s)
		}
		return out
	}
	va, vb := parse(a), parse(b)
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

type fileLocationResp struct {
	URL string `xml:"Url"`
}

func (c *CodexAppInstaller) fetchFE3RevisionURL(ctx context.Context, rev fe3Revision) (string, error) {
	endpoint := c.fe3Base() + "/secured"
	body := fmt.Sprintf(`<GetExtendedUpdateInfo2 xmlns="http://www.microsoft.com/SoftwareDistribution/Server/ClientWebService">
      <updateIDs><UpdateIdentity><UpdateID>%s</UpdateID><RevisionNumber>%s</RevisionNumber></UpdateIdentity></updateIDs>
      <infoTypes><XmlUpdateFragmentType>FileUrl</XmlUpdateFragmentType></infoTypes>
      <deviceAttributes>E:BranchReadinessLevel=CBB&amp;FlightRing=Retail&amp;OSVersion=10.0.22631.1</deviceAttributes>
    </GetExtendedUpdateInfo2>`, rev.UpdateID, rev.RevisionNumber)

	raw, err := c.postSOAP(ctx, endpoint, fe3SOAPEnvelope("GetExtendedUpdateInfo2", "33333333-4444-5555-6666-777777777777", endpoint, body))
	if err != nil {
		return "", err
	}

	var fallback string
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
		if u == "" || (!strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://")) || strings.Contains(lower, ".blockmap") {
			continue
		}
		if strings.Contains(lower, ".msix") || strings.Contains(lower, ".appx") {
			return u, nil
		}
		if fallback == "" {
			fallback = u
		}
	}
	return fallback, nil
}
