package msstore

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCodexAppInstallerTier1MicrosoftCDNWithDependency(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v7.0/products"):
			if r.URL.Query().Get("market") != "US" {
				t.Errorf("expected market=US query to bypass regional block, got %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"Products":[{"DisplaySkuAvailabilities":[{"Sku":{"Properties":{"FulfillmentData":"{\"WuCategoryId\":\"12345678-aaaa-bbbb-cccc-1234567890ab\"}"}}}]}]}`))
		case r.URL.Path == "/fe3":
			bodyBytes, _ := io.ReadAll(r.Body)
			body := string(bodyBytes)
			if strings.Contains(body, "GetCookie") {
				_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetCookieResponse><GetCookieResult><EncryptedData>MOCK_COOKIE_TOKEN</EncryptedData></GetCookieResult></GetCookieResponse></s:Body></s:Envelope>`))
				return
			}
			if strings.Contains(body, "SyncUpdates") {
				_, _ = w.Write([]byte(`<s:Envelope><s:Body><SyncUpdatesResponse><SyncUpdatesResult><NewUpdates>
<UpdateInfo><Xml>&lt;ExtendedProperties PackageMoniker="OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0" /&gt;&lt;UpdateIdentity UpdateID="uid-codex-main" RevisionNumber="1" /&gt;</Xml></UpdateInfo>
<UpdateInfo><Xml>&lt;ExtendedProperties PackageMoniker="Microsoft.VCLibs.140.00.UWPDesktop_14.0.33728.0_x64__8wekyb3d8bbwe" /&gt;&lt;UpdateIdentity UpdateID="uid-vclibs-dep" RevisionNumber="2" /&gt;</Xml></UpdateInfo>
</NewUpdates></SyncUpdatesResult></SyncUpdatesResponse></s:Body></s:Envelope>`))
				return
			}
		case r.URL.Path == "/fe3/secured":
			_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetExtendedUpdateInfo2Response><GetExtendedUpdateInfo2Result><FileLocations>
<FileLocation><Url>` + srv.URL + `/cdn/codex.msix</Url></FileLocation>
<FileLocation><Url>` + srv.URL + `/cdn/codex.msix.blockmap</Url></FileLocation>
<FileLocation><Url>` + srv.URL + `/cdn/vclibs.appx</Url></FileLocation>
</FileLocations></GetExtendedUpdateInfo2Result></GetExtendedUpdateInfo2Response></s:Body></s:Envelope>`))
		case r.URL.Path == "/cdn/codex.msix":
			_, _ = w.Write([]byte("MOCK_MSIX_BINARY_DATA"))
		case r.URL.Path == "/cdn/vclibs.appx":
			_, _ = w.Write([]byte("MOCK_VCLIBS_DEP_DATA"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var ranCmd string
	var ranArgs []string
	inst := &CodexAppInstaller{
		AppHome:            t.TempDir(),
		TargetOS:           "windows",
		TargetArch:         "amd64",
		DisplayCatalogBase: srv.URL,
		FE3Endpoint:        srv.URL + "/fe3",
		HTTPClient:         srv.Client(),
		Runner: func(_ context.Context, name string, args []string, _ []string) (string, error) {
			ranCmd = name
			ranArgs = append([]string(nil), args...)
			return "", nil
		},
	}

	res, err := inst.Install(context.Background())
	if err != nil {
		t.Fatalf("Tier 1 Install failed: %v", err)
	}
	if res.Channel != ChannelMicrosoftCDN {
		t.Fatalf("Channel = %q, want %q", res.Channel, ChannelMicrosoftCDN)
	}
	if !strings.HasSuffix(strings.ToLower(ranCmd), "powershell.exe") || !strings.Contains(strings.Join(ranArgs, " "), "Add-AppxPackage") || !strings.Contains(strings.Join(ranArgs, " "), "-DependencyPath") {
		t.Fatalf("expected Add-AppxPackage with -DependencyPath, got %s %v", ranCmd, ranArgs)
	}
}

func TestCodexAppInstallerCascadeTiers234(t *testing.T) {
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/openai/ChatGPT-x64.msix" {
			_, _ = w.Write([]byte("MOCK_OPENAI_MSIX"))
			return
		}
		if r.URL.Path == "/custom/codex.msix" {
			_, _ = w.Write([]byte("MOCK_CUSTOM_MSIX"))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer failSrv.Close()

	t.Run("Pre-tier custom mirror URL succeeds immediately", func(t *testing.T) {
		inst := &CodexAppInstaller{
			AppHome:            t.TempDir(),
			TargetOS:           "windows",
			TargetArch:         "amd64",
			CustomMSIXURL:      failSrv.URL + "/custom/codex.msix",
			DisplayCatalogBase: failSrv.URL,
			FE3Endpoint:        failSrv.URL + "/fe3",
			HTTPClient:         failSrv.Client(),
			Runner:             func(context.Context, string, []string, []string) (string, error) { return "", nil },
		}
		res, err := inst.Install(context.Background())
		if err != nil || res.Channel != ChannelCustomMirror {
			t.Fatalf("got res=%+v err=%v, want custom-mirror", res, err)
		}
	})

	t.Run("Tier 1 failure cascades to Tier 2 winget", func(t *testing.T) {
		var sawWinget bool
		inst := &CodexAppInstaller{
			AppHome:            t.TempDir(),
			TargetOS:           "windows",
			TargetArch:         "amd64",
			DisplayCatalogBase: failSrv.URL,
			FE3Endpoint:        failSrv.URL + "/fe3",
			OpenAICDNBase:      failSrv.URL + "/openai-disabled",
			HTTPClient:         failSrv.Client(),
			LookPath:           func(name string) (string, error) { return `C:\mock\winget.exe`, nil },
			Runner: func(_ context.Context, name string, args []string, _ []string) (string, error) {
				if strings.Contains(name, "winget") && strings.Contains(strings.Join(args, " "), CodexProductID) {
					sawWinget = true
					return "Successfully installed", nil
				}
				return "", errors.New("unexpected command")
			},
		}
		res, err := inst.Install(context.Background())
		if err != nil || res.Channel != ChannelWinget || !sawWinget {
			t.Fatalf("got res=%+v err=%v sawWinget=%v, want winget", res, err, sawWinget)
		}
	})

	t.Run("Tier 1+2 failure cascades to Tier 3 OpenAI CDN", func(t *testing.T) {
		inst := &CodexAppInstaller{
			AppHome:            t.TempDir(),
			TargetOS:           "windows",
			TargetArch:         "amd64",
			DisplayCatalogBase: failSrv.URL,
			FE3Endpoint:        failSrv.URL + "/fe3",
			OpenAICDNBase:      failSrv.URL + "/openai",
			HTTPClient:         failSrv.Client(),
			LookPath:           func(string) (string, error) { return "", errors.New("no winget") },
			Runner:             func(context.Context, string, []string, []string) (string, error) { return "", nil },
		}
		res, err := inst.Install(context.Background())
		if err != nil || res.Channel != ChannelOpenAICDN {
			t.Fatalf("got res=%+v err=%v, want openai-cdn", res, err)
		}
	})

	t.Run("Tier 1+2+3 failure cascades to Tier 4 Microsoft Store deep link", func(t *testing.T) {
		var openedURI string
		inst := &CodexAppInstaller{
			AppHome:            t.TempDir(),
			TargetOS:           "windows",
			TargetArch:         "amd64",
			DisplayCatalogBase: failSrv.URL,
			FE3Endpoint:        failSrv.URL + "/fe3",
			OpenAICDNBase:      failSrv.URL + "/missing",
			HTTPClient:         failSrv.Client(),
			LookPath:           func(string) (string, error) { return "", errors.New("no winget") },
			OpenStoreFn: func(uri string) error {
				openedURI = uri
				return nil
			},
		}
		res, err := inst.Install(context.Background())
		if err != nil || res.Channel != ChannelStoreLaunch || !res.StoreOpened {
			t.Fatalf("got res=%+v err=%v, want store-launch", res, err)
		}
		if openedURI != DefaultStoreDeepLink {
			t.Fatalf("openedURI = %q, want %q", openedURI, DefaultStoreDeepLink)
		}
	})
}

func TestCodexAppInstallerFE3PerRevisionAndARM64(t *testing.T) {
	var seenARM64Proc bool
	var securedCalls int
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v7.0/products"):
			_, _ = w.Write([]byte(`{"Products":[{"DisplaySkuAvailabilities":[{"Sku":{"Properties":{"FulfillmentData":"{\"WuCategoryId\":\"12345678-aaaa-bbbb-cccc-1234567890ab\"}"}}}]}]}`))
		case r.URL.Path == "/fe3":
			b, _ := io.ReadAll(r.Body)
			body := string(b)
			if strings.Contains(body, "GetCookie") {
				_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetCookieResponse><GetCookieResult><EncryptedData>COOKIE</EncryptedData></GetCookieResult></GetCookieResponse></s:Body></s:Envelope>`))
				return
			}
			if strings.Contains(body, "SyncUpdates") {
				if strings.Contains(body, "ProcessorIdentifier=ARM64") {
					seenARM64Proc = true
				}
				_, _ = w.Write([]byte(`<s:Envelope><s:Body><SyncUpdatesResponse><SyncUpdatesResult><NewUpdates>
<UpdateInfo><Xml>&lt;ExtendedProperties PackageMoniker="OpenAI.Codex_26.1201.5006.0_arm64__2p2nqsd0c76g0" /&gt;&lt;UpdateIdentity UpdateID="uid-main" RevisionNumber="1" /&gt;</Xml></UpdateInfo>
<UpdateInfo><Xml>&lt;ExtendedProperties PackageMoniker="Microsoft.VCLibs.140.00.UWPDesktop_14.0.33728.0_arm64__8wekyb3d8bbwe" /&gt;&lt;UpdateIdentity UpdateID="uid-dep" RevisionNumber="2" /&gt;</Xml></UpdateInfo>
</NewUpdates></SyncUpdatesResult></SyncUpdatesResponse></s:Body></s:Envelope>`))
				return
			}
		case r.URL.Path == "/fe3/secured":
			securedCalls++
			b, _ := io.ReadAll(r.Body)
			body := string(b)
			if strings.Contains(body, "uid-main") {
				// Return TWO CDN mirrors for main package — second mirror must NOT become a dependency!
				_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetExtendedUpdateInfo2Response><GetExtendedUpdateInfo2Result><FileLocations>
<FileLocation><Url>` + srv.URL + `/cdn/codex-mirror1.msix</Url></FileLocation>
<FileLocation><Url>` + srv.URL + `/cdn/codex-mirror2.msix</Url></FileLocation>
</FileLocations></GetExtendedUpdateInfo2Result></GetExtendedUpdateInfo2Response></s:Body></s:Envelope>`))
				return
			}
			_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetExtendedUpdateInfo2Response><GetExtendedUpdateInfo2Result><FileLocations>
<FileLocation><Url>` + srv.URL + `/cdn/vclibs.appx</Url></FileLocation>
</FileLocations></GetExtendedUpdateInfo2Result></GetExtendedUpdateInfo2Response></s:Body></s:Envelope>`))
		case strings.HasPrefix(r.URL.Path, "/cdn/"):
			_, _ = w.Write([]byte("BINARY_PAYLOAD"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var psCmd string
	inst := &CodexAppInstaller{
		AppHome:            t.TempDir(),
		TargetOS:           "windows",
		TargetArch:         "arm64",
		DisplayCatalogBase: srv.URL,
		FE3Endpoint:        srv.URL + "/fe3",
		HTTPClient:         srv.Client(),
		Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			psCmd = strings.Join(args, " ")
			return "", nil
		},
	}
	res, err := inst.Install(context.Background())
	if err != nil || res.Channel != ChannelMicrosoftCDN {
		t.Fatalf("Install failed: res=%+v err=%v", res, err)
	}
	if !seenARM64Proc {
		t.Fatal("expected SyncUpdates to send ProcessorIdentifier=ARM64 on arm64")
	}
	if securedCalls != 2 {
		t.Fatalf("expected 2 separate per-revision GetExtendedUpdateInfo2 calls, got %d", securedCalls)
	}
	if strings.Contains(psCmd, "dep-1.appx") {
		t.Fatalf("main package second mirror must not spill into -DependencyPath: %s", psCmd)
	}
}

func TestValidateCustomMSIXURLAndMonikerVersionCompare(t *testing.T) {
	if err := validateCustomMSIXURL("https://mirror.example.com/codex.msix"); err != nil {
		t.Fatalf("expected https URL accepted, got %v", err)
	}
	if err := validateCustomMSIXURL("http://127.0.0.1:8080/codex.msix"); err != nil {
		t.Fatalf("expected loopback http URL accepted, got %v", err)
	}
	if err := validateCustomMSIXURL("http://mirror.example.com/codex.msix"); err == nil {
		t.Fatal("expected public plaintext http CustomMSIXURL rejected")
	}
	if compareMonikerVersion("Microsoft.VCLibs.140.00_14.0.33728.0_x64__8wekyb3d8bbwe", "Microsoft.VCLibs.140.00_14.0.30704.0_x64__8wekyb3d8bbwe") <= 0 {
		t.Fatal("expected newer VCLibs version to compare greater")
	}
}

func TestWindowsTerminalInstallerFE3AndVersionAntiLoop(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v7.0/products"):
			if r.URL.Query().Get("bigIds") != WTProductID {
				t.Errorf("expected bigIds=%s, got %q", WTProductID, r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"Products":[{"DisplaySkuAvailabilities":[{"Sku":{"Properties":{"FulfillmentData":"{\"WuCategoryId\":\"aaaaaaaa-1111-2222-3333-bbbbbbbbbbbb\"}"}}}]}]}`))
		case r.URL.Path == "/fe3":
			bodyBytes, _ := io.ReadAll(r.Body)
			body := string(bodyBytes)
			if strings.Contains(body, "GetCookie") {
				_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetCookieResponse><GetCookieResult><EncryptedData>WT_COOKIE</EncryptedData></GetCookieResult></GetCookieResponse></s:Body></s:Envelope>`))
				return
			}
			if strings.Contains(body, "SyncUpdates") {
				// Include Preview (must be excluded), neutral bundle (2026.x), arch x64 (1.22.10731.0), and UI.Xaml dependency.
				_, _ = w.Write([]byte(`<s:Envelope><s:Body><SyncUpdatesResponse><SyncUpdatesResult><NewUpdates>
<UpdateInfo><Xml>&lt;ExtendedProperties PackageMoniker="Microsoft.WindowsTerminalPreview_1.24.0.0_x64__8wekyb3d8bbwe" /&gt;&lt;UpdateIdentity UpdateID="uid-wt-preview" RevisionNumber="1" /&gt;</Xml></UpdateInfo>
<UpdateInfo><Xml>&lt;ExtendedProperties PackageMoniker="Microsoft.WindowsTerminal_2026.215.100.0_neutral_~_8wekyb3d8bbwe" /&gt;&lt;UpdateIdentity UpdateID="uid-wt-bundle" RevisionNumber="1" /&gt;</Xml></UpdateInfo>
<UpdateInfo><Xml>&lt;ExtendedProperties PackageMoniker="Microsoft.WindowsTerminal_1.22.10731.0_x64__8wekyb3d8bbwe" /&gt;&lt;UpdateIdentity UpdateID="uid-wt-arch" RevisionNumber="1" /&gt;</Xml></UpdateInfo>
<UpdateInfo><Xml>&lt;ExtendedProperties PackageMoniker="Microsoft.UI.Xaml.2.8_8.2310.30001.0_x64__8wekyb3d8bbwe" /&gt;&lt;UpdateIdentity UpdateID="uid-xaml-dep" RevisionNumber="1" /&gt;</Xml></UpdateInfo>
</NewUpdates></SyncUpdatesResult></SyncUpdatesResponse></s:Body></s:Envelope>`))
				return
			}
		case r.URL.Path == "/fe3/secured":
			_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetExtendedUpdateInfo2Response><GetExtendedUpdateInfo2Result><FileLocations>
<FileLocation><Url>` + srv.URL + `/cdn/wt.msix</Url></FileLocation>
</FileLocations></GetExtendedUpdateInfo2Result></GetExtendedUpdateInfo2Response></s:Body></s:Envelope>`))
		case r.URL.Path == "/cdn/wt.msix":
			_, _ = w.Write([]byte("MOCK_WT_MSIX"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	inst := NewWindowsTerminalInstaller(StoreAppInstaller{
		AppHome:            t.TempDir(),
		TargetOS:           "windows",
		TargetArch:         "amd64",
		DisplayCatalogBase: srv.URL,
		FE3Endpoint:        srv.URL + "/fe3",
		HTTPClient:         srv.Client(),
		Runner:             func(context.Context, string, []string, []string) (string, error) { return "", nil },
	})

	// 1. ResolveLatestVersion must prefer arch-specific 1.22.10731.0 over neutral bundle 2026.x and ignore Preview.
	rem, err := inst.ResolveLatestVersion(context.Background())
	if err != nil {
		t.Fatalf("ResolveLatestVersion failed: %v", err)
	}
	if rem.Version != "1.22.10731.0" || rem.IsBundle {
		t.Fatalf("unexpected RemoteVersionInfo: %+v", rem)
	}

	// 2. EvaluateStoreUpdate same-dimension & anti-loop cross-magnitude guards.
	if ver, avail := EvaluateStoreUpdate("1.22.10352.0", "2026.215.100.0", rem); !avail || ver != "1.22.10731.0" {
		t.Fatalf("expected arch update available, got ver=%q avail=%v", ver, avail)
	}
	if _, avail := EvaluateStoreUpdate("1.22.10731.0", "", rem); avail {
		t.Fatal("equal arch versions must not report update available")
	}
	bundleOnlyRem := RemoteVersionInfo{Version: "2026.215.100.0", IsBundle: true}
	if _, avail := EvaluateStoreUpdate("1.22.10352.0", "", bundleOnlyRem); avail {
		t.Fatal("cross-magnitude date-based bundle 2026.x vs app 1.22.x must NOT trigger update loop")
	}
	if _, avail := EvaluateStoreUpdate("1.22.10352.0", "2026.215.100.0", bundleOnlyRem); avail {
		t.Fatal("matching bundle versions must not report update available")
	}
	if ver, avail := EvaluateStoreUpdate("1.22.10352.0", "2026.100.1.0", bundleOnlyRem); !avail || ver != "2026.215.100.0" {
		t.Fatalf("expected newer bundle version to report update when local bundle present, got ver=%q avail=%v", ver, avail)
	}

	// 3. Tier 1 install succeeds with Microsoft CDN.
	res, err := inst.Install(context.Background())
	if err != nil || res.Channel != ChannelMicrosoftCDN {
		t.Fatalf("WT Install got res=%+v err=%v, want microsoft-cdn", res, err)
	}
}

func TestWindowsTerminalSkipsBareBundleWhenNotAllowed(t *testing.T) {
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/wt.msixbundle" {
			t.Errorf("bare bundle fallback must not be fetched when AllowBareBundleFallback is false")
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer failSrv.Close()

	var storeURI string
	inst := NewWindowsTerminalInstaller(StoreAppInstaller{
		AppHome:                 t.TempDir(),
		TargetOS:                "windows",
		TargetArch:              "amd64",
		DisplayCatalogBase:      failSrv.URL,
		FE3Endpoint:             failSrv.URL + "/fe3",
		DirectFallbackURL:       failSrv.URL + "/wt.msixbundle",
		AllowBareBundleFallback: false,
		HTTPClient:              failSrv.Client(),
		LookPath:                func(string) (string, error) { return "", errors.New("no winget") },
		OpenStoreFn:             func(uri string) error { storeURI = uri; return nil },
	})

	res, err := inst.Install(context.Background())
	if err != nil || !res.StoreOpened || storeURI != "ms-windows-store://pdp/?productid="+WTProductID {
		t.Fatalf("expected cascade straight to Store deep link, got res=%+v uri=%q err=%v", res, storeURI, err)
	}
}

func TestCodexAppResolveLatestVersionConcurrentAndManifestValidation(t *testing.T) {
	var fe3OK, oaiOK bool
	var oaiPayload string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/openai/windows-store-update.json":
			if !oaiOK {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(oaiPayload))
		case strings.HasPrefix(r.URL.Path, "/v7.0/products"):
			if !fe3OK {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"Products":[{"DisplaySkuAvailabilities":[{"Sku":{"Properties":{"FulfillmentData":"{\"WuCategoryId\":\"12345678-aaaa-bbbb-cccc-1234567890ab\"}"}}}]}]}`))
		case r.URL.Path == "/fe3":
			if !fe3OK {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			b, _ := io.ReadAll(r.Body)
			body := string(b)
			if strings.Contains(body, "GetCookie") {
				_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetCookieResponse><GetCookieResult><EncryptedData>C</EncryptedData></GetCookieResult></GetCookieResponse></s:Body></s:Envelope>`))
				return
			}
			_, _ = w.Write([]byte(`<s:Envelope><s:Body><SyncUpdatesResponse><SyncUpdatesResult><NewUpdates>
<UpdateInfo><Xml>&lt;ExtendedProperties PackageMoniker="OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0" /&gt;&lt;UpdateIdentity UpdateID="uid-codex-main" RevisionNumber="1" /&gt;</Xml></UpdateInfo>
</NewUpdates></SyncUpdatesResult></SyncUpdatesResponse></s:Body></s:Envelope>`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	makeInst := func() *StoreAppInstaller {
		return NewCodexAppInstaller(StoreAppInstaller{
			AppHome:            t.TempDir(),
			TargetOS:           "windows",
			TargetArch:         "amd64",
			DisplayCatalogBase: srv.URL,
			FE3Endpoint:        srv.URL + "/fe3",
			OpenAICDNBase:      srv.URL + "/openai",
			HTTPClient:         srv.Client(),
		})
	}

	t.Run("FE3 503 falls back to OpenAI manifest buildVersion ignoring releaseVersion", func(t *testing.T) {
		fe3OK, oaiOK = false, true
		oaiPayload = `{"schemaVersion":1,"releaseVersion":"99.0.0","buildVersion":"26.1209.2433.0","storeProductId":"9PLM9XGG6VKS"}`
		info, err := makeInst().ResolveLatestVersion(context.Background())
		if err != nil || info.Version != "26.1209.2433.0" || info.SourceChannel != ChannelOpenAICDN {
			t.Fatalf("got info=%+v err=%v, want 26.1209.2433.0 via openai-cdn", info, err)
		}
	})

	t.Run("OpenAI 503 falls back to FE3", func(t *testing.T) {
		fe3OK, oaiOK = true, false
		info, err := makeInst().ResolveLatestVersion(context.Background())
		if err != nil || info.Version != "26.1201.5006.0" || info.SourceChannel != ChannelMicrosoftCDN {
			t.Fatalf("got info=%+v err=%v, want 26.1201.5006.0 via microsoft-cdn", info, err)
		}
	})

	t.Run("Both reachable picks strictly newer version", func(t *testing.T) {
		fe3OK, oaiOK = true, true
		oaiPayload = `{"schemaVersion":1,"buildVersion":"26.1209.2433.0"}`
		info, err := makeInst().ResolveLatestVersion(context.Background())
		if err != nil || info.Version != "26.1209.2433.0" || info.SourceChannel != ChannelOpenAICDN {
			t.Fatalf("got info=%+v err=%v, want 26.1209.2433.0 via openai-cdn", info, err)
		}
	})

	t.Run("Rejects invalid or traversal buildVersion in manifest", func(t *testing.T) {
		fe3OK, oaiOK = false, true
		for _, bad := range []string{
			`{"releaseVersion":"26.1209.2433.0"}`,
			`{"buildVersion":"../26.1209.2433.0"}`,
			`{"buildVersion":"26.1209.2433.0-beta"}`,
			`{"buildVersion":"not-a-version"}`,
		} {
			oaiPayload = bad
			if info, err := makeInst().FetchOpenAIUpdateManifest(context.Background()); err == nil {
				t.Fatalf("expected invalid manifest %s rejected, got %+v", bad, info)
			}
		}
	})
}

func TestCodexAppUpgradePrioritizesNewerOpenAICDNAndGuardsFE3ReinstallLoop(t *testing.T) {
	var fe3BinaryHits int
	var oaiVersionedHits int
	var oaiManifestOK bool
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/openai/windows-store-update.json":
			if !oaiManifestOK {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"schemaVersion":1,"buildVersion":"26.1209.2433.0"}`))
		case r.URL.Path == "/openai/releases/26.1209.2433.0/ChatGPT-x64.msix":
			oaiVersionedHits++
			_, _ = w.Write([]byte("OPENAI_NEWER_MSIX"))
		case strings.HasPrefix(r.URL.Path, "/v7.0/products"):
			_, _ = w.Write([]byte(`{"Products":[{"DisplaySkuAvailabilities":[{"Sku":{"Properties":{"FulfillmentData":"{\"WuCategoryId\":\"12345678-aaaa-bbbb-cccc-1234567890ab\"}"}}}]}]}`))
		case r.URL.Path == "/fe3":
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), "GetCookie") {
				_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetCookieResponse><GetCookieResult><EncryptedData>C</EncryptedData></GetCookieResult></GetCookieResponse></s:Body></s:Envelope>`))
				return
			}
			_, _ = w.Write([]byte(`<s:Envelope><s:Body><SyncUpdatesResponse><SyncUpdatesResult><NewUpdates>
<UpdateInfo><Xml>&lt;ExtendedProperties PackageMoniker="OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0" /&gt;&lt;UpdateIdentity UpdateID="uid-main" RevisionNumber="1" /&gt;</Xml></UpdateInfo>
</NewUpdates></SyncUpdatesResult></SyncUpdatesResponse></s:Body></s:Envelope>`))
		case r.URL.Path == "/fe3/secured":
			_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetExtendedUpdateInfo2Response><GetExtendedUpdateInfo2Result><FileLocations>
<FileLocation><Url>` + srv.URL + `/cdn/old-codex.msix</Url></FileLocation>
</FileLocations></GetExtendedUpdateInfo2Result></GetExtendedUpdateInfo2Response></s:Body></s:Envelope>`))
		case r.URL.Path == "/cdn/old-codex.msix":
			fe3BinaryHits++
			_, _ = w.Write([]byte("OLD_FE3_MSIX"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Run("Upgrade routes to newer OpenAI versioned MSIX without touching stale FE3 binary", func(t *testing.T) {
		fe3BinaryHits, oaiVersionedHits, oaiManifestOK = 0, 0, true
		inst := NewCodexAppInstaller(StoreAppInstaller{
			AppHome:            t.TempDir(),
			TargetOS:           "windows",
			TargetArch:         "amd64",
			InstalledVersion:   "26.1201.5006.0",
			DisplayCatalogBase: srv.URL,
			FE3Endpoint:        srv.URL + "/fe3",
			OpenAICDNBase:      srv.URL + "/openai",
			HTTPClient:         srv.Client(),
			Runner:             func(context.Context, string, []string, []string) (string, error) { return "", nil },
		})
		res, err := inst.Install(context.Background())
		if err != nil || res.Channel != ChannelOpenAICDN {
			t.Fatalf("got res=%+v err=%v, want openai-cdn", res, err)
		}
		if oaiVersionedHits != 1 || fe3BinaryHits != 0 {
			t.Fatalf("hits: oaiVersioned=%d fe3Binary=%d, want 1 and 0", oaiVersionedHits, fe3BinaryHits)
		}
	})

	t.Run("Upgrade skips stale FE3 package when FE3 version is not newer than installed", func(t *testing.T) {
		fe3BinaryHits, oaiVersionedHits, oaiManifestOK = 0, 0, false
		var openedStore bool
		inst := NewCodexAppInstaller(StoreAppInstaller{
			AppHome:            t.TempDir(),
			TargetOS:           "windows",
			TargetArch:         "amd64",
			InstalledVersion:   "26.1201.5006.0",
			DisplayCatalogBase: srv.URL,
			FE3Endpoint:        srv.URL + "/fe3",
			OpenAICDNBase:      srv.URL + "/openai",
			HTTPClient:         srv.Client(),
			LookPath:           func(string) (string, error) { return "", errors.New("no winget") },
			Runner:             func(context.Context, string, []string, []string) (string, error) { return "", nil },
			OpenStoreFn:        func(string) error { openedStore = true; return nil },
		})
		res, err := inst.Install(context.Background())
		if err != nil || !openedStore || res.Channel != ChannelStoreLaunch {
			t.Fatalf("expected stale FE3 skipped and cascaded to store-launch, got res=%+v err=%v", res, err)
		}
		if fe3BinaryHits != 0 {
			t.Fatalf("stale FE3 binary must never be downloaded during upgrade, got %d hits", fe3BinaryHits)
		}
	})
}
