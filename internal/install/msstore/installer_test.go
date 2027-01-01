package msstore

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/install"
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
	inst := &StoreAppInstaller{
		AppHome:            t.TempDir(),
		TargetOS:           "windows",
		TargetArch:         "amd64",
		DisplayCatalogBase: srv.URL,
		FE3Endpoint:        srv.URL + "/fe3",
		OpenAICDNBase:      srv.URL + "/openai-disabled",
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
		inst := &StoreAppInstaller{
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

	t.Run("WT Tier 1 failure cascades to Tier 2 winget", func(t *testing.T) {
		var sawWinget bool
		inst := NewWindowsTerminalInstaller(StoreAppInstaller{
			AppHome:            t.TempDir(),
			TargetOS:           "windows",
			TargetArch:         "amd64",
			DisplayCatalogBase: failSrv.URL,
			FE3Endpoint:        failSrv.URL + "/fe3",
			HTTPClient:         failSrv.Client(),
			LookPath:           func(name string) (string, error) { return `C:\mock\winget.exe`, nil },
			Runner: func(_ context.Context, name string, args []string, _ []string) (string, error) {
				if strings.Contains(name, "winget") && strings.Contains(strings.Join(args, " "), WTProductID) {
					sawWinget = true
					return "Successfully installed", nil
				}
				return "", errors.New("unexpected command")
			},
		})
		res, err := inst.Install(context.Background())
		if err != nil || res.Channel != ChannelWinget || !sawWinget {
			t.Fatalf("got res=%+v err=%v sawWinget=%v, want winget", res, err, sawWinget)
		}
	})

	t.Run("Codex fresh install succeeds via Tier 1 OpenAI CDN without winget", func(t *testing.T) {
		inst := &StoreAppInstaller{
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

	t.Run("Codex all CDN channels failing returns error without winget or Store popup", func(t *testing.T) {
		var wingetCalled bool
		inst := &StoreAppInstaller{
			AppHome:            t.TempDir(),
			TargetOS:           "windows",
			TargetArch:         "amd64",
			DisplayCatalogBase: failSrv.URL,
			FE3Endpoint:        failSrv.URL + "/fe3",
			OpenAICDNBase:      failSrv.URL + "/missing",
			HTTPClient:         failSrv.Client(),
			LookPath:           func(string) (string, error) { wingetCalled = true; return `C:\mock\winget.exe`, nil },
		}
		res, err := inst.Install(context.Background())
		if err == nil {
			t.Fatalf("expected error when all channels fail, got res=%+v", res)
		}
		if wingetCalled {
			t.Fatal("codex-app must never fall back to winget -s msstore")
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
	inst := &StoreAppInstaller{
		AppHome:            t.TempDir(),
		TargetOS:           "windows",
		TargetArch:         "arm64",
		DisplayCatalogBase: srv.URL,
		FE3Endpoint:        srv.URL + "/fe3",
		OpenAICDNBase:      srv.URL + "/openai-disabled",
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

func TestCodexAppResolveLatestVersionConcurrentAndManifestValidation(t *testing.T) {
	var fe3OK, oaiOK bool
	var oaiPayload string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/openai/windows-release.json":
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

	t.Run("FE3 503 falls back to OpenAI release feed packageVersion ignoring releaseVersion", func(t *testing.T) {
		fe3OK, oaiOK = false, true
		oaiPayload = `{"schemaVersion":1,"releaseVersion":"99.0.0","packageVersion":"26.1209.2433.0","storeProductId":"9PLM9XGG6VKS"}`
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
		oaiPayload = `{"schemaVersion":1,"packageVersion":"26.1209.2433.0"}`
		info, err := makeInst().ResolveLatestVersion(context.Background())
		if err != nil || info.Version != "26.1209.2433.0" || info.SourceChannel != ChannelOpenAICDN {
			t.Fatalf("got info=%+v err=%v, want 26.1209.2433.0 via openai-cdn", info, err)
		}
	})

	t.Run("Rejects invalid or traversal packageVersion in release feed", func(t *testing.T) {
		fe3OK, oaiOK = false, true
		for _, bad := range []string{
			`{"releaseVersion":"26.1209.2433.0"}`,
			`{"buildVersion":"26.1209.2433.0"}`,
			`{"packageVersion":"../26.1209.2433.0"}`,
			`{"packageVersion":"26.1209.2433.0-beta"}`,
			`{"packageVersion":"not-a-version"}`,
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
		case r.URL.Path == "/openai/windows-release.json":
			if !oaiManifestOK {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"schemaVersion":1,"packageVersion":"26.1209.2433.0","packages":[{"architecture":"x64","downloadUrl":"` + srv.URL + `/openai/releases/26.1209.2433.0/ChatGPT-x64.msix"}]}`))
		case r.URL.Path == "/openai/releases/26.1209.2433.0/ChatGPT-x64.msix":
			if r.Method != http.MethodHead {
				oaiVersionedHits++
			}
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
		})
		res, err := inst.Install(context.Background())
		if err == nil {
			t.Fatalf("expected error when OpenAI manifest fails and FE3 is stale, got res=%+v", res)
		}
		if fe3BinaryHits != 0 {
			t.Fatalf("stale FE3 binary must never be downloaded during upgrade, got %d hits", fe3BinaryHits)
		}
	})
}

func TestFetchOpenAIReleaseFeedArchAndURLValidation(t *testing.T) {
	var payload string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/openai/windows-release.json" {
			_, _ = w.Write([]byte(payload))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	makeInst := func(arch string) *StoreAppInstaller {
		return NewCodexAppInstaller(StoreAppInstaller{
			AppHome:       t.TempDir(),
			TargetOS:      "windows",
			TargetArch:    arch,
			OpenAICDNBase: srv.URL + "/openai",
			HTTPClient:    srv.Client(),
		})
	}

	t.Run("Matches x64/x86_64/arm64 and accepts https or loopback http", func(t *testing.T) {
		payload = `{"schemaVersion":1,"packageVersion":"26.1209.2770.0","packages":[` +
			`{"architecture":"x86_64","downloadUrl":"https://persistent.oaistatic.com/codex-app-prod/releases/26.1209.2770.0/ChatGPT-x64.msix"},` +
			`{"architecture":"arm64","downloadUrl":"` + srv.URL + `/openai/releases/26.1209.2770.0/ChatGPT-arm64.msix"}]}`
		x64Info, err := makeInst("amd64").FetchOpenAIUpdateManifest(context.Background())
		if err != nil || x64Info.Version != "26.1209.2770.0" || !strings.HasSuffix(x64Info.DownloadURL, "ChatGPT-x64.msix") {
			t.Fatalf("amd64 release feed = (%+v, %v)", x64Info, err)
		}
		armInfo, err := makeInst("arm64").FetchOpenAIUpdateManifest(context.Background())
		if err != nil || armInfo.Version != "26.1209.2770.0" || !strings.HasSuffix(armInfo.DownloadURL, "ChatGPT-arm64.msix") {
			t.Fatalf("arm64 release feed = (%+v, %v)", armInfo, err)
		}
	})

	t.Run("Rejects non-empty packages with missing matching arch or public plaintext http URL", func(t *testing.T) {
		payload = `{"schemaVersion":1,"packageVersion":"26.1209.2770.0","packages":[{"architecture":"x64","downloadUrl":"https://example.com/ChatGPT-x64.msix"}]}`
		if info, err := makeInst("arm64").FetchOpenAIUpdateManifest(context.Background()); err == nil {
			t.Fatalf("expected missing arm64 package error, got %+v", info)
		}
		payload = `{"schemaVersion":1,"packageVersion":"26.1209.2770.0","packages":[{"architecture":"x64","downloadUrl":"http://evil.example.com/ChatGPT-x64.msix"}]}`
		if info, err := makeInst("amd64").FetchOpenAIUpdateManifest(context.Background()); err == nil {
			t.Fatalf("expected plaintext http downloadUrl rejected, got %+v", info)
		}
	})

	t.Run("Empty packages leaves DownloadURL blank for default versioned URL fallback", func(t *testing.T) {
		payload = `{"schemaVersion":1,"packageVersion":"26.1209.2770.0"}`
		info, err := makeInst("amd64").FetchOpenAIUpdateManifest(context.Background())
		if err != nil || info.Version != "26.1209.2770.0" || info.DownloadURL != "" {
			t.Fatalf("empty packages = (%+v, %v)", info, err)
		}
	})
}

func TestCodexAppUpgradeNeverFallsBackToRootMSIXOrReinstallsSameVersion(t *testing.T) {
	var manifestBody string
	var versionedHits, rootHits, headHits int
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openai/windows-release.json":
			_, _ = w.Write([]byte(manifestBody))
		case "/openai/releases/26.1209.4107.0/ChatGPT-x64.msix":
			if r.Method == http.MethodHead {
				headHits++
			} else {
				versionedHits++
			}
			w.WriteHeader(http.StatusNotFound)
		case "/openai/releases/26.1209.2770.0/ChatGPT-x64.msix":
			if r.Method == http.MethodHead {
				headHits++
			} else {
				versionedHits++
			}
			_, _ = w.Write([]byte("SAME_VERSION_MSIX"))
		case "/openai/ChatGPT-x64.msix":
			if r.Method == http.MethodHead {
				headHits++
			} else {
				rootHits++
			}
			_, _ = w.Write([]byte("ROOT_OLD_MSIX"))
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()

	t.Run("Upgrade 404 on versioned URL must NEVER fall back to root MSIX", func(t *testing.T) {
		versionedHits, rootHits, headHits = 0, 0, 0
		manifestBody = `{"schemaVersion":1,"packageVersion":"26.1209.4107.0","packages":[{"architecture":"x64","downloadUrl":"` + srv.URL + `/openai/releases/26.1209.4107.0/ChatGPT-x64.msix"}]}`
		inst := NewCodexAppInstaller(StoreAppInstaller{
			AppHome:            t.TempDir(),
			TargetOS:           "windows",
			TargetArch:         "amd64",
			InstalledVersion:   "26.1209.2770.0",
			DisplayCatalogBase: srv.URL,
			FE3Endpoint:        srv.URL + "/fe3",
			OpenAICDNBase:      srv.URL + "/openai",
			HTTPClient:         srv.Client(),
			LookPath:           func(string) (string, error) { return "", errors.New("no winget") },
			Runner:             func(context.Context, string, []string, []string) (string, error) { return "", nil },
		})
		res, err := inst.Install(context.Background())
		if err == nil {
			t.Fatalf("expected error when versioned URL returns 404 and FE3 fails, got res=%+v", res)
		}
		if versionedHits != 1 || rootHits != 0 {
			t.Fatalf("hits: versioned=%d root=%d, want 1 and 0", versionedHits, rootHits)
		}
	})

	t.Run("Upgrade with equal release feed version must NOT reinstall", func(t *testing.T) {
		versionedHits, rootHits, headHits = 0, 0, 0
		manifestBody = `{"schemaVersion":1,"packageVersion":"26.1209.2770.0","packages":[{"architecture":"x64","downloadUrl":"` + srv.URL + `/openai/releases/26.1209.2770.0/ChatGPT-x64.msix"}]}`
		inst := NewCodexAppInstaller(StoreAppInstaller{
			AppHome:            t.TempDir(),
			TargetOS:           "windows",
			TargetArch:         "amd64",
			InstalledVersion:   "26.1209.2770.0",
			DisplayCatalogBase: srv.URL,
			FE3Endpoint:        srv.URL + "/fe3",
			OpenAICDNBase:      srv.URL + "/openai",
			HTTPClient:         srv.Client(),
			LookPath:           func(string) (string, error) { return "", errors.New("no winget") },
			Runner:             func(context.Context, string, []string, []string) (string, error) { return "", nil },
		})
		res, err := inst.Install(context.Background())
		if err == nil {
			t.Fatalf("expected error when release feed version is equal and FE3 fails, got res=%+v", res)
		}
		if versionedHits != 0 || rootHits != 0 || headHits != 0 {
			t.Fatalf("same-version upgrade must download/probe nothing, got versioned=%d root=%d head=%d", versionedHits, rootHits, headHits)
		}
	})

	t.Run("Fresh install retains root MSIX fallback when versioned URL returns 404", func(t *testing.T) {
		versionedHits, rootHits = 0, 0
		manifestBody = `{"schemaVersion":1,"packageVersion":"26.1209.4107.0","packages":[{"architecture":"x64","downloadUrl":"` + srv.URL + `/openai/releases/26.1209.4107.0/ChatGPT-x64.msix"}]}`
		inst := NewCodexAppInstaller(StoreAppInstaller{
			AppHome:            t.TempDir(),
			TargetOS:           "windows",
			TargetArch:         "amd64",
			InstalledVersion:   "",
			DisplayCatalogBase: srv.URL,
			FE3Endpoint:        srv.URL + "/fe3",
			OpenAICDNBase:      srv.URL + "/openai",
			HTTPClient:         srv.Client(),
			LookPath:           func(string) (string, error) { return "", errors.New("no winget") },
			Runner:             func(context.Context, string, []string, []string) (string, error) { return "", nil },
		})
		res, err := inst.Install(context.Background())
		if err != nil || res.Channel != ChannelOpenAICDN {
			t.Fatalf("expected fresh install root fallback via openai-cdn, got res=%+v err=%v", res, err)
		}
		if versionedHits != 1 || rootHits != 1 {
			t.Fatalf("hits: versioned=%d root=%d, want 1 and 1", versionedHits, rootHits)
		}
	})
}

func TestResolveLatestVersionDisplayCatalogFallbackOnFE3503(t *testing.T) {
	var catalogCalls int
	var catalogBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v7.0/products"):
			catalogCalls++
			_, _ = w.Write([]byte(catalogBody))
		case r.URL.Path == "/fe3":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	makeWT := func() *StoreAppInstaller {
		return NewWindowsTerminalInstaller(StoreAppInstaller{
			AppHome:            t.TempDir(),
			TargetOS:           "windows",
			TargetArch:         "amd64",
			DisplayCatalogBase: srv.URL,
			FE3Endpoint:        srv.URL + "/fe3",
			HTTPClient:         srv.Client(),
		})
	}

	t.Run("FE3 503 falls back to DisplayCatalog x64 over bundle and excludes Preview (plain + escaped JSON)", func(t *testing.T) {
		catalogCalls = 0
		catalogBody = `{"Products":[{"DisplaySkuAvailabilities":[{"Sku":{"Properties":{` +
			`"Packages":[{"PackageFullName":"Microsoft.WindowsTerminalPreview_1.25.0.0_x64__8wekyb3d8bbwe"},` +
			`{"PackageFullName":"Microsoft.WindowsTerminal_2026.215.100.0_neutral_~_8wekyb3d8bbwe"}],` +
			`"FulfillmentData":"{\"WuCategoryId\":\"aaaaaaaa-1111-2222-3333-bbbbbbbbbbbb\",\"PackageFullName\":\"Microsoft.WindowsTerminal_1.24.11911.0_x64__8wekyb3d8bbwe\"}"` +
			`}}}]}]}`
		info, err := makeWT().ResolveLatestVersion(context.Background())
		if err != nil {
			t.Fatalf("ResolveLatestVersion failed: %v", err)
		}
		if info.Version != "1.24.11911.0" || info.IsBundle || info.SourceChannel != ChannelMicrosoftCDN {
			t.Fatalf("unexpected DisplayCatalog fallback info: %+v", info)
		}
		if catalogCalls != 1 {
			t.Fatalf("expected 1 DisplayCatalog call (zero extra requests), got %d", catalogCalls)
		}
	})

	t.Run("FE3 503 falls back to neutral bundle when arch moniker is absent", func(t *testing.T) {
		catalogCalls = 0
		catalogBody = `{"Products":[{"DisplaySkuAvailabilities":[{"Sku":{"Properties":{` +
			`"FulfillmentData":"{\"WuCategoryId\":\"aaaaaaaa-1111-2222-3333-bbbbbbbbbbbb\",\"PackageFullName\":\"Microsoft.WindowsTerminal_2026.215.100.0_neutral_~_8wekyb3d8bbwe\"}"` +
			`}}}]}]}`
		info, err := makeWT().ResolveLatestVersion(context.Background())
		if err != nil {
			t.Fatalf("ResolveLatestVersion bundle fallback failed: %v", err)
		}
		if info.Version != "2026.215.100.0" || !info.IsBundle || info.SourceChannel != ChannelMicrosoftCDN {
			t.Fatalf("unexpected bundle fallback info: %+v", info)
		}
	})
}

func TestCodexAppElevationServiceStopAndNoTempErrorLog(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openai/windows-release.json":
			_, _ = w.Write([]byte(`{"schemaVersion":1,"packageVersion":"26.1209.4107.0","packages":[{"architecture":"x64","downloadUrl":"` + srv.URL + `/openai/releases/26.1209.4107.0/ChatGPT-x64.msix"}]}`))
		case "/openai/releases/26.1209.4107.0/ChatGPT-x64.msix":
			_, _ = w.Write([]byte("MOCK_CODEX_MSIX"))
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()

	t.Run("Unelevated codex-app uses ElevatedRunner with service stop/start, -ForceApplicationShutdown, and no temp error log", func(t *testing.T) {
		var elevatedCmd string
		var directCalled bool
		inst := NewCodexAppInstaller(StoreAppInstaller{
			AppHome:       t.TempDir(),
			TargetOS:      "windows",
			TargetArch:    "amd64",
			OpenAICDNBase: srv.URL + "/openai",
			HTTPClient:    srv.Client(),
			IsElevatedFn:  func() bool { return false },
			Runner: func(context.Context, string, []string, []string) (string, error) {
				directCalled = true
				return "", nil
			},
			ElevatedRunner: func(_ context.Context, _ string, args []string) (uint32, error) {
				elevatedCmd = strings.Join(args, " ")
				return 1, nil
			},
		})
		_, err := inst.Install(context.Background())
		if err == nil {
			t.Fatal("expected deployment error when elevated exit code is 1")
		}
		if directCalled {
			t.Fatal("unelevated codex-app must not call direct Runner")
		}
		for _, want := range []string{
			"Stop-Service -Name 'CodexSandboxService.OpenAI.Codex'",
			"Start-Service -Name 'CodexSandboxService.OpenAI.Codex'",
			"-ForceApplicationShutdown",
			"[Console]::Error.WriteLine",
		} {
			if !strings.Contains(elevatedCmd, want) {
				t.Fatalf("elevated command missing %q: %s", want, elevatedCmd)
			}
		}
		if strings.Contains(elevatedCmd, "Out-File") || strings.Contains(elevatedCmd, "appx-err-") {
			t.Fatalf("elevated command must not write user-owned temp log file: %s", elevatedCmd)
		}
		if !strings.Contains(err.Error(), "1") {
			t.Fatalf("expected exit code 1 in error, got %v", err)
		}
	})

	t.Run("Already-elevated codex-app uses direct Runner without second UAC", func(t *testing.T) {
		var directCmd string
		var elevatedCalled bool
		inst := NewCodexAppInstaller(StoreAppInstaller{
			AppHome:       t.TempDir(),
			TargetOS:      "windows",
			TargetArch:    "amd64",
			OpenAICDNBase: srv.URL + "/openai",
			HTTPClient:    srv.Client(),
			IsElevatedFn:  func() bool { return true },
			Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
				directCmd = strings.Join(args, " ")
				return "", nil
			},
			ElevatedRunner: func(context.Context, string, []string) (uint32, error) {
				elevatedCalled = true
				return 0, nil
			},
		})
		res, err := inst.Install(context.Background())
		if err != nil || res.Channel != ChannelOpenAICDN {
			t.Fatalf("expected direct install success, got res=%+v err=%v", res, err)
		}
		if elevatedCalled {
			t.Fatal("already-elevated process must not trigger ElevatedRunner")
		}
		if !strings.Contains(directCmd, "-ForceApplicationShutdown") || !strings.Contains(directCmd, "CodexSandboxService.OpenAI.Codex") {
			t.Fatalf("direct command missing expected flags/service stop: %s", directCmd)
		}
	})
}

func TestCodexAppShortCircuitCacheReuseAndCorruptSelfHeal(t *testing.T) {
	var oaiDownloads int
	var fe3Hits int
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/openai/windows-release.json":
			_, _ = w.Write([]byte(`{"schemaVersion":1,"packageVersion":"26.1209.4107.0","packages":[{"architecture":"x64","downloadUrl":"` + srv.URL + `/openai/releases/26.1209.4107.0/ChatGPT-x64.msix"}]}`))
		case r.URL.Path == "/openai/releases/26.1209.4107.0/ChatGPT-x64.msix":
			if r.Method != http.MethodHead {
				oaiDownloads++
			}
			_, _ = w.Write([]byte("MOCK_737MB_MSIX_PAYLOAD"))
		case strings.HasPrefix(r.URL.Path, "/v7.0/products") || strings.HasPrefix(r.URL.Path, "/fe3"):
			fe3Hits++
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Run("UAC cancel short-circuits with zero FE3/winget fallback, cleans unverified cache without FileDigest, and retries cleanly", func(t *testing.T) {
		oaiDownloads, fe3Hits = 0, 0
		appHome := t.TempDir()
		var wingetLookups int
		cachedPath := filepath.Join(appHome, "cache", "codex-app", "codex-app-26.1209.4107.0-x64.msix")

		// First attempt: user cancels UAC after OpenAI direct download completes (no FileDigest).
		inst1 := NewCodexAppInstaller(StoreAppInstaller{
			AppHome:            appHome,
			TargetOS:           "windows",
			TargetArch:         "amd64",
			InstalledVersion:   "26.1209.2770.0",
			DisplayCatalogBase: srv.URL,
			FE3Endpoint:        srv.URL + "/fe3",
			OpenAICDNBase:      srv.URL + "/openai",
			HTTPClient:         srv.Client(),
			IsElevatedFn:       func() bool { return false },
			LookPath: func(string) (string, error) {
				wingetLookups++
				return `C:\mock\winget.exe`, nil
			},
			ElevatedRunner: func(context.Context, string, []string) (uint32, error) {
				return 1223, install.ErrElevationCanceled
			},
		})
		_, err := inst1.Install(context.Background())
		if !errors.Is(err, install.ErrElevationCanceled) {
			t.Fatalf("expected ErrElevationCanceled, got %v", err)
		}
		if oaiDownloads != 1 || fe3Hits != 0 || wingetLookups != 0 {
			t.Fatalf("expected 1 OpenAI download, 0 FE3 hits, 0 winget lookups; got oai=%d fe3=%d winget=%d", oaiDownloads, fe3Hits, wingetLookups)
		}
		if _, sErr := os.Stat(cachedPath); !os.IsNotExist(sErr) {
			t.Fatalf("expected unverified OpenAI-direct MSIX cache removed on UAC cancel to avoid disk leak, stat err=%v", sErr)
		}

		// Second attempt: re-downloads cleanly and installs.
		inst2 := NewCodexAppInstaller(StoreAppInstaller{
			AppHome:            appHome,
			TargetOS:           "windows",
			TargetArch:         "amd64",
			InstalledVersion:   "26.1209.2770.0",
			DisplayCatalogBase: srv.URL,
			FE3Endpoint:        srv.URL + "/fe3",
			OpenAICDNBase:      srv.URL + "/openai",
			HTTPClient:         srv.Client(),
			IsElevatedFn:       func() bool { return false },
			ElevatedRunner: func(context.Context, string, []string) (uint32, error) {
				return 0, nil
			},
		})
		res, err := inst2.Install(context.Background())
		if err != nil || res.Channel != ChannelOpenAICDN {
			t.Fatalf("second Install failed: res=%+v err=%v", res, err)
		}
		if oaiDownloads != 2 {
			t.Fatalf("expected re-download when no server digest is present (total=2), got %d", oaiDownloads)
		}
		if _, sErr := os.Stat(cachedPath); !os.IsNotExist(sErr) {
			t.Fatalf("expected cache file removed after successful install, stat err=%v", sErr)
		}
	})

	t.Run("UAC cancel with FE3 FileDigest retains verified cache and reuses it on retry with 0 re-downloads", func(t *testing.T) {
		payload := []byte("VERIFIED_FE3_MSIX_PAYLOAD")
		sum := sha1.Sum(payload)
		validDigest := base64.StdEncoding.EncodeToString(sum[:])
		var dlHits int
		fe3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodHead {
				dlHits++
			}
			_, _ = w.Write(payload)
		}))
		defer fe3Srv.Close()

		appHome := t.TempDir()
		cacheDir := filepath.Join(appHome, "cache", "codex-app")
		cachedPath := filepath.Join(cacheDir, "codex-app-26.1209.4107.0-x64.msix")
		pkg := resolvedPackage{URL: fe3Srv.URL + "/codex.msix", FileDigest: validDigest}

		inst1 := NewCodexAppInstaller(StoreAppInstaller{
			AppHome:      appHome,
			TargetOS:     "windows",
			TargetArch:   "amd64",
			HTTPClient:   fe3Srv.Client(),
			IsElevatedFn: func() bool { return false },
			ElevatedRunner: func(context.Context, string, []string) (uint32, error) {
				return 1223, install.ErrElevationCanceled
			},
		})
		if err := inst1.downloadAndInstallMSIX(context.Background(), pkg, nil, cacheDir, "26.1209.4107.0"); !errors.Is(err, install.ErrElevationCanceled) {
			t.Fatalf("expected ErrElevationCanceled, got %v", err)
		}
		if dlHits != 1 {
			t.Fatalf("expected 1 download on first attempt, got %d", dlHits)
		}
		if fi, sErr := os.Stat(cachedPath); sErr != nil || fi.Size() != int64(len(payload)) {
			t.Fatalf("expected verified FE3 cache retained after UAC cancel, stat err=%v", sErr)
		}

		inst2 := NewCodexAppInstaller(StoreAppInstaller{
			AppHome:      appHome,
			TargetOS:     "windows",
			TargetArch:   "amd64",
			HTTPClient:   fe3Srv.Client(),
			IsElevatedFn: func() bool { return false },
			ElevatedRunner: func(context.Context, string, []string) (uint32, error) {
				return 0, nil
			},
		})
		if err := inst2.downloadAndInstallMSIX(context.Background(), pkg, nil, cacheDir, "26.1209.4107.0"); err != nil {
			t.Fatalf("retry with verified cache failed: %v", err)
		}
		if dlHits != 1 {
			t.Fatalf("expected retry to reuse verified FE3 cache with 0 extra downloads, got dlHits=%d", dlHits)
		}
		if _, sErr := os.Stat(cachedPath); !os.IsNotExist(sErr) {
			t.Fatalf("expected cache removed after successful retry, stat err=%v", sErr)
		}
	})

	t.Run("Unverified local cache without digest is never reused before deploy", func(t *testing.T) {
		oaiDownloads, fe3Hits = 0, 0
		appHome := t.TempDir()
		cacheDir := filepath.Join(appHome, "cache", "codex-app")
		if err := os.MkdirAll(cacheDir, 0o755); err != nil {
			t.Fatal(err)
		}
		cachedPath := filepath.Join(cacheDir, "codex-app-26.1209.4107.0-x64.msix")
		if err := os.WriteFile(cachedPath, []byte("CORRUPT_LOCAL_CACHE"), 0o644); err != nil {
			t.Fatal(err)
		}

		var deployCalls int
		inst := NewCodexAppInstaller(StoreAppInstaller{
			AppHome:            appHome,
			TargetOS:           "windows",
			TargetArch:         "amd64",
			InstalledVersion:   "26.1209.2770.0",
			DisplayCatalogBase: srv.URL,
			FE3Endpoint:        srv.URL + "/fe3",
			OpenAICDNBase:      srv.URL + "/openai",
			HTTPClient:         srv.Client(),
			IsElevatedFn:       func() bool { return true },
			Runner: func(context.Context, string, []string, []string) (string, error) {
				deployCalls++
				return "Add-AppxPackage : HRESULT 0x80073CF0, Package could not be opened.", errors.New("exit status 1")
			},
		})
		_, err := inst.Install(context.Background())
		if err == nil || !strings.Contains(err.Error(), "0x80073CF0") {
			t.Fatalf("expected persistent 0x80073CF0 error, got %v", err)
		}
		if deployCalls != 1 || oaiDownloads != 1 || fe3Hits != 0 {
			t.Fatalf("expected fresh download without reusing unverified cache (deploy=1 dl=1 fe3=0), got deploy=%d dl=%d fe3=%d", deployCalls, oaiDownloads, fe3Hits)
		}
		if _, sErr := os.Stat(cachedPath); !os.IsNotExist(sErr) {
			t.Fatalf("expected corrupt cache file deleted, stat err=%v", sErr)
		}
	})
}

func makeZipBytes(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		fw, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestDownloadAndInstallMSIXDetectsBundleManifestFromExtensionlessURL(t *testing.T) {
	bundleZip := makeZipBytes(t, map[string]string{
		"AppxMetadata/AppxBundleManifest.xml": "<Bundle/>",
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bundleZip)
	}))
	defer srv.Close()

	var capturedCmd string
	inst := NewWindowsTerminalInstaller(StoreAppInstaller{
		AppHome:      t.TempDir(),
		TargetOS:     "windows",
		TargetArch:   "amd64",
		HTTPClient:   srv.Client(),
		IsElevatedFn: func() bool { return true },
		Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			capturedCmd = strings.Join(args, " ")
			return "", nil
		},
	})
	// Extensionless FE3-like URL with IsBundle=false must still be corrected to .msixbundle by ZIP manifest inspection.
	err := inst.downloadAndInstallMSIX(context.Background(), resolvedPackage{
		URL:      srv.URL + "/filestreamingservice/files/abcdef123456",
		IsBundle: false,
	}, nil, filepath.Join(t.TempDir(), "cache"), "1.22.10352.0")
	if err != nil {
		t.Fatalf("downloadAndInstallMSIX: %v", err)
	}
	if !strings.Contains(strings.ToLower(capturedCmd), ".msixbundle'") {
		t.Fatalf("expected Add-AppxPackage to receive .msixbundle path, got cmd: %s", capturedCmd)
	}
}

func TestDownloadAndInstallMSIXFailsOnDependencyDownloadError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "main") {
			_, _ = w.Write([]byte("MOCK_MAIN_MSIX"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	deployCalled := false
	inst := NewWindowsTerminalInstaller(StoreAppInstaller{
		AppHome:      t.TempDir(),
		TargetOS:     "windows",
		TargetArch:   "amd64",
		HTTPClient:   srv.Client(),
		IsElevatedFn: func() bool { return true },
		Runner: func(context.Context, string, []string, []string) (string, error) {
			deployCalled = true
			return "", nil
		},
	})
	err := inst.downloadAndInstallMSIX(
		context.Background(),
		resolvedPackage{URL: srv.URL + "/main.msix"},
		[]resolvedPackage{{URL: srv.URL + "/dep-missing.appx", PackageName: "Microsoft.VCLibs.140.00_14.0.0.0_x64__8wekyb3d8bbwe", FileDigest: "abc123"}},
		filepath.Join(t.TempDir(), "cache"),
		"1.22.10352.0",
	)
	if err == nil {
		t.Fatalf("expected dependency download error to be returned, got nil")
	}
	if deployCalled {
		t.Fatalf("Add-AppxPackage must NOT run when dependency download fails")
	}
}

func TestInstallReturnsSkippedTrueWhenAllChannelsAreUpToDate(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/openai/windows-release.json":
			_, _ = w.Write([]byte(`{"schemaVersion":1,"packageVersion":"26.1209.2770.0"}`))
		case strings.HasPrefix(r.URL.Path, "/v7.0/products"):
			_, _ = w.Write([]byte(`{"Products":[{"DisplaySkuAvailabilities":[{"Sku":{"Properties":{"FulfillmentData":"{\"WuCategoryId\":\"12345678-aaaa-bbbb-cccc-1234567890ab\"}"}}}]}]}`))
		case r.URL.Path == "/fe3":
			bodyBytes, _ := io.ReadAll(r.Body)
			body := string(bodyBytes)
			if strings.Contains(body, "GetCookie") {
				_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetCookieResponse><GetCookieResult><EncryptedData>COOKIE</EncryptedData></GetCookieResult></GetCookieResponse></s:Body></s:Envelope>`))
				return
			}
			_, _ = w.Write([]byte(`<s:Envelope><s:Body><SyncUpdatesResponse><SyncUpdatesResult><NewUpdates>` +
				`<UpdateInfo><Xml>&lt;UpdateIdentity UpdateID="uid-codex" RevisionNumber="1"/&gt;&lt;AppxPackageMetadata PackageMoniker="OpenAI.Codex_26.1209.2770.0_x64__2p2nqsd0c76g0"/&gt;</Xml></UpdateInfo>` +
				`</NewUpdates></SyncUpdatesResult></SyncUpdatesResponse></s:Body></s:Envelope>`))
		case r.URL.Path == "/fe3/secured":
			_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetExtendedUpdateInfo2Response><GetExtendedUpdateInfo2Result><FileLocations>` +
				`<FileLocation><Url>` + srv.URL + `/codex.msix</Url></FileLocation>` +
				`</FileLocations></GetExtendedUpdateInfo2Result></GetExtendedUpdateInfo2Response></s:Body></s:Envelope>`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	inst := NewCodexAppInstaller(StoreAppInstaller{
		AppHome:            t.TempDir(),
		TargetOS:           "windows",
		TargetArch:         "amd64",
		InstalledVersion:   "26.1209.2770.0",
		DisplayCatalogBase: srv.URL,
		FE3Endpoint:        srv.URL + "/fe3",
		OpenAICDNBase:      srv.URL + "/openai",
		HTTPClient:         srv.Client(),
		Runner:             func(context.Context, string, []string, []string) (string, error) { return "", nil },
	})
	res, err := inst.Install(context.Background())
	if err != nil {
		t.Fatalf("expected nil error when all channels report up to date, got err=%v res=%+v", err, res)
	}
	if !res.Skipped {
		t.Fatalf("expected res.Skipped == true when all channels report up to date, got %+v", res)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCodexAppOpenAITransportErrorShortCircuitsToMicrosoftCDNAndReusesClient(t *testing.T) {
	t.Run("Transport timeout on OpenAI manifest short-circuits direct MSIX and cascades to Microsoft CDN", func(t *testing.T) {
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasPrefix(r.URL.Path, "/v7.0/products"):
				_, _ = w.Write([]byte(`{"Products":[{"DisplaySkuAvailabilities":[{"Sku":{"Properties":{"FulfillmentData":"{\"WuCategoryId\":\"12345678-aaaa-bbbb-cccc-1234567890ab\"}"}}}]}]}`))
			case r.URL.Path == "/fe3":
				bodyBytes, _ := io.ReadAll(r.Body)
				if strings.Contains(string(bodyBytes), "GetCookie") {
					_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetCookieResponse><GetCookieResult><EncryptedData>COOKIE</EncryptedData></GetCookieResult></GetCookieResponse></s:Body></s:Envelope>`))
					return
				}
				_, _ = w.Write([]byte(`<s:Envelope><s:Body><SyncUpdatesResponse><SyncUpdatesResult><NewUpdates>` +
					`<UpdateInfo><Xml>&lt;ExtendedProperties PackageMoniker="OpenAI.Codex_26.1209.2770.0_x64__2p2nqsd0c76g0" /&gt;&lt;UpdateIdentity UpdateID="uid-main" RevisionNumber="1" /&gt;</Xml></UpdateInfo>` +
					`</NewUpdates></SyncUpdatesResult></SyncUpdatesResponse></s:Body></s:Envelope>`))
			case r.URL.Path == "/fe3/secured":
				_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetExtendedUpdateInfo2Response><GetExtendedUpdateInfo2Result><FileLocations>` +
					`<FileLocation><Url>` + srv.URL + `/cdn/codex.msix</Url></FileLocation>` +
					`</FileLocations></GetExtendedUpdateInfo2Result></GetExtendedUpdateInfo2Response></s:Body></s:Envelope>`))
			case r.URL.Path == "/cdn/codex.msix":
				_, _ = w.Write([]byte("MS_CDN_MSIX_BYTES"))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		var manifestHits, rootMSIXHits int
		baseTransport := srv.Client().Transport
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/openai/windows-release.json" {
					manifestHits++
					return nil, context.DeadlineExceeded
				}
				if req.URL.Path == "/openai/ChatGPT-x64.msix" {
					rootMSIXHits++
					return nil, context.DeadlineExceeded
				}
				return baseTransport.RoundTrip(req)
			}),
		}

		inst := NewCodexAppInstaller(StoreAppInstaller{
			AppHome:            t.TempDir(),
			TargetOS:           "windows",
			TargetArch:         "amd64",
			DisplayCatalogBase: srv.URL,
			FE3Endpoint:        srv.URL + "/fe3",
			OpenAICDNBase:      srv.URL + "/openai",
			HTTPClient:         client,
			Runner:             func(context.Context, string, []string, []string) (string, error) { return "", nil },
		})

		res, err := inst.Install(context.Background())
		if err != nil {
			t.Fatalf("expected fallback to Microsoft CDN on OpenAI transport timeout, got err=%v", err)
		}
		if res.Channel != ChannelMicrosoftCDN {
			t.Fatalf("Channel = %q, want %q", res.Channel, ChannelMicrosoftCDN)
		}
		if manifestHits != 1 {
			t.Fatalf("manifestHits = %d, want 1", manifestHits)
		}
		if rootMSIXHits != 0 {
			t.Fatalf("rootMSIXHits = %d, want 0 (transport timeout must skip unreachable OpenAI MSIX)", rootMSIXHits)
		}
	})

	t.Run("withHTTPClient reuses single client when nil and preserves caller client when set", func(t *testing.T) {
		base := NewCodexAppInstaller(StoreAppInstaller{})
		scoped, closeFn := base.withHTTPClient(context.Background())
		defer closeFn()
		if scoped == base || scoped.HTTPClient == nil {
			t.Fatalf("expected cloned installer with non-nil HTTPClient")
		}
		if base.HTTPClient != nil {
			t.Fatalf("expected original installer HTTPClient to remain nil")
		}
		if scoped.httpClient() != scoped.httpClient() {
			t.Fatalf("expected repeated httpClient() calls on scoped installer to reuse the same *http.Client")
		}

		custom := &http.Client{}
		withCustom := NewCodexAppInstaller(StoreAppInstaller{HTTPClient: custom})
		same, closeNoop := withCustom.withHTTPClient(context.Background())
		closeNoop()
		if same != withCustom || same.httpClient() != custom {
			t.Fatalf("expected caller-provided HTTPClient preserved unchanged")
		}
	})
}

func TestElevatedAppxPinsPSModulePathAndEscapesSmartQuotes(t *testing.T) {
	mainPath := `C:\O’'Brien\$(Write-Output PWNED)\pkg.msix`
	depPath := `C:\‘‚‛\dep.appx`
	cmdStr := buildAddAppxCommand(mainPath, []string{depPath}, false)
	for _, want := range []string{
		`'C:\O’’''Brien\$(Write-Output PWNED)\pkg.msix'`,
		`'C:\‘‘‚‚‛‛\dep.appx'`,
	} {
		if !strings.Contains(cmdStr, want) {
			t.Fatalf("buildAddAppxCommand missing %q:\n%s", want, cmdStr)
		}
	}

	var gotScript string
	inst := NewCodexAppInstaller(StoreAppInstaller{
		ElevatedRunner: func(_ context.Context, _ string, args []string) (uint32, error) {
			gotScript = args[len(args)-1]
			return 0, nil
		},
	})
	if err := inst.runElevatedAppx(context.Background(), "powershell.exe", cmdStr); err != nil {
		t.Fatalf("runElevatedAppx: %v", err)
	}
	if !strings.HasPrefix(gotScript, `$env:PSModulePath = [IO.Path]::Combine([Environment]::GetFolderPath('Windows'),'System32\WindowsPowerShell\v1.0\Modules'); `) {
		t.Fatalf("runElevatedAppx missing PSModulePath pin:\n%s", gotScript)
	}
	if strings.Contains(gotScript, "Out-File") || strings.Contains(gotScript, "appx-err-") {
		t.Fatalf("runElevatedAppx must not emit Out-File temp log:\n%s", gotScript)
	}
	if !strings.Contains(gotScript, `O’’''Brien`) {
		t.Fatalf("runElevatedAppx must preserve doubled smart quotes in mainPath:\n%s", gotScript)
	}
	if !strings.Contains(gotScript, "[Console]::Error.WriteLine") || !strings.Contains(gotScript, "$ProgressPreference='SilentlyContinue'") {
		t.Fatalf("runElevatedAppx must suppress progress and emit error to stderr:\n%s", gotScript)
	}

	var gotDirectScript string
	directInst := NewCodexAppInstaller(StoreAppInstaller{
		Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			gotDirectScript = args[len(args)-1]
			return "HRESULT 0x80073CF3", errors.New("exit status 1")
		},
	})
	dErr := directInst.runDirectAppx(context.Background(), "powershell.exe", cmdStr)
	if dErr == nil || !strings.Contains(dErr.Error(), "0x80073CF3") {
		t.Fatalf("runDirectAppx error = %v, want detail containing 0x80073CF3", dErr)
	}
	if gotDirectScript != gotScript {
		t.Fatalf("runDirectAppx and runElevatedAppx must share wrapAppxScript:\ndirect=%s\nelevated=%s", gotDirectScript, gotScript)
	}
}

func TestFE3DigestHTTPSPreferenceXMLEscapeAndRedirects(t *testing.T) {
	payload := []byte("SIGNED_FE3_MSIX_PAYLOAD")
	sum := sha1.Sum(payload)
	validDigest := base64.StdEncoding.EncodeToString(sum[:])

	var dlHits int
	var gotSyncBody, gotInfoBody string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fe3":
			b, _ := io.ReadAll(r.Body)
			s := string(b)
			if strings.Contains(s, "GetCookie") {
				_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetCookieResponse><GetCookieResult><EncryptedData>A&lt;B&gt;&amp;C</EncryptedData></GetCookieResult></GetCookieResponse></s:Body></s:Envelope>`))
				return
			}
			gotSyncBody = s
		case "/fe3/secured":
			b, _ := io.ReadAll(r.Body)
			gotInfoBody = string(b)
			_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetExtendedUpdateInfo2Response><GetExtendedUpdateInfo2Result><FileLocations>
<FileLocation><Url>http://evil.example.com/plaintext.msix</Url><FileDigest>` + validDigest + `</FileDigest></FileLocation>
<FileLocation><Url>https://dl.delivery.mp.microsoft.com/preferred.msix</Url><FileDigest>` + validDigest + `</FileDigest></FileLocation>
<FileLocation><Url>` + srv.URL + `/cdn/local.msix</Url><FileDigest>` + validDigest + `</FileDigest></FileLocation>
</FileLocations></GetExtendedUpdateInfo2Result></GetExtendedUpdateInfo2Response></s:Body></s:Envelope>`))
		case "/cdn/local.msix":
			if r.Method != http.MethodHead {
				dlHits++
			}
			_, _ = w.Write(payload)
		case "/redir-ext":
			http.Redirect(w, r, "https://example.com/pkg.msix", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	inst := NewWindowsTerminalInstaller(StoreAppInstaller{
		AppHome:     t.TempDir(),
		TargetOS:    "windows",
		TargetArch:  "amd64",
		FE3Endpoint: srv.URL + "/fe3",
		HTTPClient:  srv.Client(),
		Runner:      func(context.Context, string, []string, []string) (string, error) { return "", nil },
	})

	// 1. FE3 prefers https:// over loopback http:// and rejects non-loopback http://.
	gotURL, gotDigest, err := inst.fetchFE3RevisionURL(context.Background(), fe3Revision{UpdateID: `u<1>&"2"`, RevisionNumber: `3<4>`})
	if err != nil || gotURL != "https://dl.delivery.mp.microsoft.com/preferred.msix" || gotDigest != validDigest {
		t.Fatalf("fetchFE3RevisionURL = (%q, %q, %v)", gotURL, gotDigest, err)
	}
	if !strings.Contains(gotInfoBody, "u&lt;1&gt;&amp;&#34;2&#34;") || !strings.Contains(gotInfoBody, "3&lt;4&gt;") {
		t.Fatalf("expected UpdateID/RevisionNumber XML-escaped, got:\n%s", gotInfoBody)
	}

	// 2. SOAP envelope & SyncUpdates escape `to` and `cookie`.
	env := fe3SOAPEnvelope("GetCookie", "id", `https://fe3.example.com/?a=1&b=<2>`, `<Body/>`)
	if !strings.Contains(env, `https://fe3.example.com/?a=1&amp;b=&lt;2&gt;`) {
		t.Fatalf("expected SOAP To escaped, got:\n%s", env)
	}
	_, _ = inst.fetchFE3UpdateRevisions(context.Background(), `tok<1>&2`, `cat-1`)
	if !strings.Contains(gotSyncBody, `tok&lt;1&gt;&amp;2`) {
		t.Fatalf("expected SyncUpdates cookie escaped, got:\n%s", gotSyncBody)
	}

	// 3. Valid FileDigest reuses cached MSIX with 0 downloads; mismatched cache is deleted & re-downloaded.
	cacheDir := filepath.Join(t.TempDir(), "cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cached := filepath.Join(cacheDir, "wt-1.22.10352.0-x64.msix")
	if err := os.WriteFile(cached, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := inst.downloadAndInstallMSIX(context.Background(), resolvedPackage{URL: srv.URL + "/cdn/local.msix", FileDigest: validDigest}, nil, cacheDir, "1.22.10352.0"); err != nil {
		t.Fatalf("verified cache reuse failed: %v", err)
	}
	if dlHits != 0 {
		t.Fatalf("expected 0 downloads on verified FileDigest cache hit, got %d", dlHits)
	}
	if err := os.WriteFile(cached, []byte("TAMPERED"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := inst.downloadAndInstallMSIX(context.Background(), resolvedPackage{URL: srv.URL + "/cdn/local.msix", FileDigest: validDigest}, nil, cacheDir, "1.22.10352.0"); err != nil {
		t.Fatalf("tampered cache recovery failed: %v", err)
	}
	if dlHits != 1 {
		t.Fatalf("expected 1 redownload after tampered cache, got %d", dlHits)
	}

	badDigest := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xAA}, sha1.Size))
	if err := inst.downloadAndInstallMSIX(context.Background(), resolvedPackage{URL: srv.URL + "/cdn/local.msix", FileDigest: badDigest}, nil, cacheDir, "1.22.10352.0"); err == nil {
		t.Fatal("expected FileDigest mismatch error")
	}

	// Verify a deploy-phase log line is emitted before invoking Add-AppxPackage.
	var events []string
	logInst := *inst
	logInst.LogInfo = func(msg string) { events = append(events, "info:"+msg) }
	logInst.Runner = func(context.Context, string, []string, []string) (string, error) {
		events = append(events, "deploy")
		return "", nil
	}
	if err := logInst.downloadAndInstallMSIX(context.Background(), resolvedPackage{URL: srv.URL + "/cdn/local.msix", FileDigest: validDigest}, nil, cacheDir, "1.22.10352.0"); err != nil {
		t.Fatalf("deploy log test install failed: %v", err)
	}
	deployInfoIdx, deployRunIdx := -1, -1
	for i, ev := range events {
		if strings.HasPrefix(ev, "info:") && (strings.Contains(ev, "正在部署") || strings.Contains(ev, "Deploying")) {
			deployInfoIdx = i
		}
		if ev == "deploy" && deployRunIdx < 0 {
			deployRunIdx = i
		}
	}
	if deployInfoIdx < 0 || deployRunIdx < 0 || deployInfoIdx >= deployRunIdx {
		t.Fatalf("expected deploy info log before Add-AppxPackage runner, events=%v", events)
	}

	// 4. Redirect guard blocks loopback -> external and public -> loopback.
	if _, err := wrapMSStoreHTTPClient(srv.Client(), srv.URL+"/redir-ext").Get(srv.URL + "/redir-ext"); err == nil {
		t.Fatal("expected loopback -> external redirect rejected")
	}
	pubClient := wrapMSStoreHTTPClient(http.DefaultClient, "https://persistent.oaistatic.com/windows-release.json")
	pubReq, _ := http.NewRequest(http.MethodGet, "https://persistent.oaistatic.com/windows-release.json", nil)
	loopReq, _ := http.NewRequest(http.MethodGet, "https://127.0.0.1/secret", nil)
	if err := pubClient.CheckRedirect(loopReq, []*http.Request{pubReq}); err == nil {
		t.Fatal("expected public -> loopback redirect rejected")
	}

	// 5. Scoped Microsoft DO HTTP fallback: allowed only on *.dl.delivery.mp.microsoft.com with FileDigest.
	var fe3Resp string
	fe3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "GetCookie") {
			_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetCookieResponse><GetCookieResult><EncryptedData>A&lt;B&gt;&amp;C</EncryptedData></GetCookieResult></GetCookieResponse></s:Body></s:Envelope>`))
			return
		}
		if r.URL.Path == "/fe3" {
			gotSyncBody = string(b)
			return
		}
		_, _ = w.Write([]byte(fe3Resp))
	}))
	defer fe3Srv.Close()
	fe3Inst := NewWindowsTerminalInstaller(StoreAppInstaller{
		AppHome:     t.TempDir(),
		TargetOS:    "windows",
		TargetArch:  "amd64",
		FE3Endpoint: fe3Srv.URL + "/fe3",
		HTTPClient:  fe3Srv.Client(),
	})

	// XML-escaped cookie round-trips without double-escaping.
	cookie, err := fe3Inst.fetchFE3Cookie(context.Background())
	if err != nil || cookie != "A<B>&C" {
		t.Fatalf("fetchFE3Cookie = (%q, %v), want %q", cookie, err, "A<B>&C")
	}
	_, _ = fe3Inst.fetchFE3UpdateRevisions(context.Background(), cookie, "cat-1")
	if !strings.Contains(gotSyncBody, `<EncryptedData>A&lt;B&gt;&amp;C</EncryptedData>`) {
		t.Fatalf("expected single-escaped cookie in SyncUpdates, got:\n%s", gotSyncBody)
	}

	fe3Resp = `<s:Envelope><s:Body><GetExtendedUpdateInfo2Response><GetExtendedUpdateInfo2Result><FileLocations>
<FileLocation><Url>http://tlu.dl.delivery.mp.microsoft.com/filestreamingservice/files/pkg.msix</Url><FileDigest>` + validDigest + `</FileDigest></FileLocation>
</FileLocations></GetExtendedUpdateInfo2Result></GetExtendedUpdateInfo2Response></s:Body></s:Envelope>`
	if u, d, err := fe3Inst.fetchFE3RevisionURL(context.Background(), fe3Revision{UpdateID: "u1", RevisionNumber: "1"}); err != nil || u != "http://tlu.dl.delivery.mp.microsoft.com/filestreamingservice/files/pkg.msix" || d != validDigest {
		t.Fatalf("expected Microsoft DO HTTP URL with FileDigest allowed, got (%q, %q, %v)", u, d, err)
	}
	fe3Resp = `<s:Envelope><s:Body><GetExtendedUpdateInfo2Response><GetExtendedUpdateInfo2Result><FileLocations>
<FileLocation><Url>http://tlu.dl.delivery.mp.microsoft.com/filestreamingservice/files/pkg.msix</Url></FileLocation>
</FileLocations></GetExtendedUpdateInfo2Result></GetExtendedUpdateInfo2Response></s:Body></s:Envelope>`
	if u, _, err := fe3Inst.fetchFE3RevisionURL(context.Background(), fe3Revision{UpdateID: "u1", RevisionNumber: "1"}); err != nil || u != "" {
		t.Fatalf("expected Microsoft DO HTTP URL without FileDigest rejected, got (%q, %v)", u, err)
	}
	fe3Resp = `<s:Envelope><s:Body><GetExtendedUpdateInfo2Response><GetExtendedUpdateInfo2Result><FileLocations>
<FileLocation><Url>http://evil.example.com/pkg.msix</Url><FileDigest>` + validDigest + `</FileDigest></FileLocation>
<FileLocation><Url>http://user@tlu.dl.delivery.mp.microsoft.com/pkg.msix</Url><FileDigest>` + validDigest + `</FileDigest></FileLocation>
<FileLocation><Url>http://tlu.dl.delivery.mp.microsoft.com:8080/pkg.msix</Url><FileDigest>` + validDigest + `</FileDigest></FileLocation>
</FileLocations></GetExtendedUpdateInfo2Result></GetExtendedUpdateInfo2Response></s:Body></s:Envelope>`
	if u, _, err := fe3Inst.fetchFE3RevisionURL(context.Background(), fe3Revision{UpdateID: "u1", RevisionNumber: "1"}); err != nil || u != "" {
		t.Fatalf("expected non-Microsoft/userinfo/non-80 HTTP URLs rejected, got (%q, %v)", u, err)
	}
	fe3Client := wrapMSStoreHTTPClient(http.DefaultClient, "http://tlu.dl.delivery.mp.microsoft.com/files/a")
	fe3StartReq, _ := http.NewRequest(http.MethodGet, "http://tlu.dl.delivery.mp.microsoft.com/files/a", nil)
	fe3NextOK, _ := http.NewRequest(http.MethodGet, "http://au.dl.delivery.mp.microsoft.com./files/b", nil)
	fe3NextBad, _ := http.NewRequest(http.MethodGet, "http://evil.example.com/files/b", nil)
	if err := fe3Client.CheckRedirect(fe3NextOK, []*http.Request{fe3StartReq}); err != nil {
		t.Fatalf("expected scoped DO HTTP redirect allowed, got %v", err)
	}
	if err := fe3Client.CheckRedirect(fe3NextBad, []*http.Request{fe3StartReq}); err == nil {
		t.Fatal("expected DO HTTP -> non-Microsoft HTTP redirect rejected")
	}
	if err := fe3Inst.downloadAndInstallMSIX(context.Background(), resolvedPackage{URL: "http://tlu.dl.delivery.mp.microsoft.com/files/pkg.msix"}, nil, t.TempDir(), "1.0.0.0"); err == nil {
		t.Fatal("expected downloadAndInstallMSIX to reject non-HTTPS DO URL without FileDigest")
	}

	// Public HTTPS FE3 endpoint must reject loopback http:// and https:// FileLocation URLs.
	pubFE3Inst := NewWindowsTerminalInstaller(StoreAppInstaller{
		AppHome:     t.TempDir(),
		TargetOS:    "windows",
		TargetArch:  "amd64",
		FE3Endpoint: DefaultFE3Endpoint,
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				body := `<s:Envelope><s:Body><GetExtendedUpdateInfo2Response><GetExtendedUpdateInfo2Result><FileLocations>
<FileLocation><Url>http://127.0.0.1:8080/evil.msix</Url><FileDigest>` + validDigest + `</FileDigest></FileLocation>
<FileLocation><Url>https://localhost:8443/evil.msix</Url><FileDigest>` + validDigest + `</FileDigest></FileLocation>
</FileLocations></GetExtendedUpdateInfo2Result></GetExtendedUpdateInfo2Response></s:Body></s:Envelope>`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(body)),
				}, nil
			}),
		},
	})
	if u, _, err := pubFE3Inst.fetchFE3RevisionURL(context.Background(), fe3Revision{UpdateID: "u1", RevisionNumber: "1"}); err != nil || u != "" {
		t.Fatalf("expected public FE3 endpoint to reject loopback FileLocation URLs, got (%q, %v)", u, err)
	}
}

type mockExitCodeErr struct{ code int }

func (e mockExitCodeErr) Error() string { return "exit status" }
func (e mockExitCodeErr) ExitCode() int { return e.code }

func TestCodexAppElevatedHResultAndMissingDepFallbackToFE3(t *testing.T) {
	// 1. wrapAppxScript preserves full 32-bit HRESULT, protects OutputEncoding,
	//    and contains zero double quotes or slow EventLog/Get-AppxLog queries.
	script := wrapAppxScript("Add-AppxPackage -Path 'a.msix'")
	for _, want := range []string{
		`0x[89a-fA-F][0-9a-fA-F]{7}`,
		`InnerException`,
		`try { [Console]::OutputEncoding`,
		`exit $hr`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("wrapAppxScript missing %q: %s", want, script)
		}
	}
	if strings.Contains(script, `"`) {
		t.Fatalf("wrapAppxScript must not contain double quotes: %s", script)
	}
	if strings.Contains(script, "Get-AppxLog") || strings.Contains(script, "Get-WinEvent") {
		t.Fatalf("wrapAppxScript must not call slow Get-AppxLog/Get-WinEvent: %s", script)
	}

	// 2. wrapAppxErr formats high-bit uint32 exit codes and signed ExitCode() errors as hex HRESULT,
	//    even alongside localized text lacking the hex code.
	if got := wrapAppxErr(nil, 0x80073cf3, "").Error(); !strings.Contains(got, "0x80073cf3") {
		t.Fatalf("wrapAppxErr(0x80073cf3) = %q, want hex HRESULT", got)
	}
	if got := wrapAppxErr(nil, 0x80240017, "").Error(); !strings.Contains(got, "0x80240017") {
		t.Fatalf("wrapAppxErr(0x80240017) = %q, want hex HRESULT", got)
	}
	signedHR := int(int32(-2147009293)) // 0x80073cf3 as signed int32
	if got := wrapAppxErr(mockExitCodeErr{code: signedHR}, 0, "").Error(); !strings.Contains(got, "0x80073cf3") {
		t.Fatalf("wrapAppxErr(signed ExitCode) = %q, want 0x80073cf3", got)
	}
	locErr := wrapAppxErr(mockExitCodeErr{code: signedHR}, 0, "部署失败：缺少框架依赖")
	if !strings.Contains(locErr.Error(), "0x80073cf3") || !strings.Contains(locErr.Error(), "缺少框架依赖") || !isAppxMissingDepErr(locErr) {
		t.Fatalf("wrapAppxErr lost HRESULT or missing-dep detection: %q", locErr.Error())
	}

	if runtime.GOOS == "windows" {
		// Real PS 5.1 check: inner COM HRESULT (0x80073cf3) must NOT be clobbered by 0x80131500 in message.
		innerThrow := `$in = New-Object System.Runtime.InteropServices.COMException('missing dep', -2147009293); throw (New-Object System.Exception('outer 0x80131500 [ActivityId] 11111111-2222-3333-4444-555555555555', $in))`
		cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", wrapAppxScript(innerThrow))
		out, err := cmd.CombinedOutput()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || uint32(ee.ExitCode()) != 0x80073cf3 {
			t.Fatalf("PS 5.1 wrapAppxScript exit = %#v (out=%q), want HRESULT 0x80073cf3", err, string(out))
		}
	}

	// 3. Bare OpenAI MSIX missing-dependency failure (0x80073cf3) must skip root OpenAI MSIX
	//    and fall back to Tier 2 FE3 with -DependencyPath.
	var rootHits, fe3Hits int
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/openai/windows-release.json":
			_, _ = w.Write([]byte(`{"schemaVersion":1,"packageVersion":"26.1215.2850.0","packages":[{"architecture":"x64","downloadUrl":"` + srv.URL + `/openai/releases/26.1215.2850.0/ChatGPT-x64.msix"}]}`))
		case r.URL.Path == "/openai/releases/26.1215.2850.0/ChatGPT-x64.msix":
			_, _ = w.Write([]byte("BARE_OPENAI_MSIX"))
		case r.URL.Path == "/openai/ChatGPT-x64.msix":
			rootHits++
			_, _ = w.Write([]byte("BARE_ROOT_MSIX"))
		case strings.HasPrefix(r.URL.Path, "/v7.0/products"):
			fe3Hits++
			_, _ = w.Write([]byte(`{"Products":[{"DisplaySkuAvailabilities":[{"Sku":{"Properties":{"FulfillmentData":"{\"WuCategoryId\":\"12345678-aaaa-bbbb-cccc-1234567890ab\"}"}}}]}]}`))
		case r.URL.Path == "/fe3":
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), "GetCookie") {
				_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetCookieResponse><GetCookieResult><EncryptedData>C</EncryptedData></GetCookieResult></GetCookieResponse></s:Body></s:Envelope>`))
				return
			}
			_, _ = w.Write([]byte(`<s:Envelope><s:Body><SyncUpdatesResponse><SyncUpdatesResult><NewUpdates>
<UpdateInfo><Xml>&lt;ExtendedProperties PackageMoniker="OpenAI.Codex_26.1215.2850.0_x64__2p2nqsd0c76g0" /&gt;&lt;UpdateIdentity UpdateID="uid-main" RevisionNumber="1" /&gt;</Xml></UpdateInfo>
<UpdateInfo><Xml>&lt;ExtendedProperties PackageMoniker="Microsoft.VCLibs.140.00.UWPDesktop_14.0.33728.0_x64__8wekyb3d8bbwe" /&gt;&lt;UpdateIdentity UpdateID="uid-dep" RevisionNumber="2" /&gt;</Xml></UpdateInfo>
</NewUpdates></SyncUpdatesResult></SyncUpdatesResponse></s:Body></s:Envelope>`))
		case r.URL.Path == "/fe3/secured":
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), "uid-main") {
				_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetExtendedUpdateInfo2Response><GetExtendedUpdateInfo2Result><FileLocations><FileLocation><Url>` + srv.URL + `/cdn/codex.msix</Url></FileLocation></FileLocations></GetExtendedUpdateInfo2Result></GetExtendedUpdateInfo2Response></s:Body></s:Envelope>`))
				return
			}
			_, _ = w.Write([]byte(`<s:Envelope><s:Body><GetExtendedUpdateInfo2Response><GetExtendedUpdateInfo2Result><FileLocations><FileLocation><Url>` + srv.URL + `/cdn/vclibs.appx</Url></FileLocation></FileLocations></GetExtendedUpdateInfo2Result></GetExtendedUpdateInfo2Response></s:Body></s:Envelope>`))
		case strings.HasPrefix(r.URL.Path, "/cdn/"):
			_, _ = w.Write([]byte("FE3_BINARY"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var sawDepOnSecondCall bool
	elevCalls := 0
	inst := NewCodexAppInstaller(StoreAppInstaller{
		AppHome:            t.TempDir(),
		TargetOS:           "windows",
		TargetArch:         "amd64",
		DisplayCatalogBase: srv.URL,
		FE3Endpoint:        srv.URL + "/fe3",
		OpenAICDNBase:      srv.URL + "/openai",
		HTTPClient:         srv.Client(),
		IsElevatedFn:       func() bool { return false },
		ElevatedRunner: func(_ context.Context, _ string, args []string) (uint32, error) {
			elevCalls++
			joined := strings.Join(args, " ")
			if elevCalls == 1 {
				if strings.Contains(joined, "-DependencyPath") {
					t.Errorf("first OpenAI CDN attempt should not have -DependencyPath: %s", joined)
				}
				return 0x80073cf3, nil
			}
			sawDepOnSecondCall = strings.Contains(joined, "-DependencyPath")
			return 0, nil
		},
	})
	res, err := inst.Install(context.Background())
	if err != nil || res.Channel != ChannelMicrosoftCDN {
		t.Fatalf("expected FE3 fallback success after 0x80073cf3, got res=%+v err=%v", res, err)
	}
	if rootHits != 0 {
		t.Fatalf("must not retry bare root OpenAI MSIX on 0x80073cf3, got rootHits=%d", rootHits)
	}
	if fe3Hits != 1 || !sawDepOnSecondCall {
		t.Fatalf("expected FE3 fallback with -DependencyPath, got fe3Hits=%d sawDep=%v", fe3Hits, sawDepOnSecondCall)
	}

	// 4. Non-dependency local deploy error (e.g. 0x80073d02 app in use) must still short-circuit without FE3.
	fe3Hits = 0
	instSC := NewCodexAppInstaller(StoreAppInstaller{
		AppHome:            t.TempDir(),
		TargetOS:           "windows",
		TargetArch:         "amd64",
		DisplayCatalogBase: srv.URL,
		FE3Endpoint:        srv.URL + "/fe3",
		OpenAICDNBase:      srv.URL + "/openai",
		HTTPClient:         srv.Client(),
		IsElevatedFn:       func() bool { return false },
		ElevatedRunner: func(context.Context, string, []string) (uint32, error) {
			return 0x80073d02, nil
		},
	})
	if _, err := instSC.Install(context.Background()); err == nil || !strings.Contains(err.Error(), "0x80073d02") {
		t.Fatalf("expected short-circuit error containing 0x80073d02, got %v", err)
	}
	if fe3Hits != 0 {
		t.Fatalf("non-dependency deploy error must short-circuit FE3, got fe3Hits=%d", fe3Hits)
	}
}

func TestDownloadAndInstallMSIXReusesReconciledBundleCacheAfterRetry(t *testing.T) {
	// Build a minimal valid ZIP containing AppxMetadata/AppxBundleManifest.xml so
	// reconcileMSIXPackageExt renames the downloaded .msix file to .msixbundle.
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f, err := zw.Create("AppxMetadata/AppxBundleManifest.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(`<Bundle xmlns="http://schemas.microsoft.com/appx/2013/bundle"/>`)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	bundleBytes := zipBuf.Bytes()
	sha1Sum := sha1.Sum(bundleBytes)
	digest := base64.StdEncoding.EncodeToString(sha1Sum[:])

	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			downloads.Add(1)
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(bundleBytes)))
		_, _ = w.Write(bundleBytes)
	}))
	defer srv.Close()

	appHome := t.TempDir()
	cacheDir := filepath.Join(appHome, "cache", "codex-app")
	var deployCalls int
	inst := NewCodexAppInstaller(StoreAppInstaller{
		AppHome:      appHome,
		TargetOS:     "windows",
		TargetArch:   "amd64",
		HTTPClient:   srv.Client(),
		IsElevatedFn: func() bool { return false },
		ElevatedRunner: func(_ context.Context, _ string, args []string) (uint32, error) {
			deployCalls++
			if deployCalls == 1 {
				// Simulate user cancelling UAC on first attempt.
				return 1223, errors.New("cancelled by user")
			}
			return 0, nil
		},
	})
	mainPkg := resolvedPackage{
		URL:        srv.URL + "/pkg.msix",
		FileDigest: digest,
		IsBundle:   false,
	}

	if err := inst.downloadAndInstallMSIX(context.Background(), mainPkg, nil, cacheDir, "26.1215.2850.0"); err == nil {
		t.Fatal("expected first attempt to fail on simulated UAC cancel")
	}
	if err := inst.downloadAndInstallMSIX(context.Background(), mainPkg, nil, cacheDir, "26.1215.2850.0"); err != nil {
		t.Fatalf("expected second attempt to succeed, got %v", err)
	}
	if downloads.Load() != 1 {
		t.Fatalf("expected reconciled .msixbundle cache to be reused on retry (downloads=1), got downloads=%d", downloads.Load())
	}
}

func TestDownloadAndInstallMSIXRemovesPartOnUnverifiedFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1024")
		_, _ = w.Write([]byte("partial-prefix-bytes"))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
	}))
	defer srv.Close()

	appHome := t.TempDir()
	cacheDir := filepath.Join(appHome, "cache", "codex-app")
	inst := NewCodexAppInstaller(StoreAppInstaller{
		AppHome:    appHome,
		TargetOS:   "windows",
		TargetArch: "amd64",
		HTTPClient: srv.Client(),
	})
	mainPkg := resolvedPackage{
		URL:        srv.URL + "/ChatGPT-x64.msix",
		FileDigest: "", // Unverified mutable URL without FE3 FileDigest
	}
	if err := inst.downloadAndInstallMSIX(context.Background(), mainPkg, nil, cacheDir, ""); err == nil {
		t.Fatal("expected download error on truncated response")
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("ReadDir(%s): %v", cacheDir, err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".part") {
			t.Fatalf("unverified MSIX failure must not leave stale .part file behind: %s", e.Name())
		}
	}
}

func TestNewStoreAppInstallerFromSpecAndDefaultFallbacks(t *testing.T) {
	wtSpec, ok := catalog.GetComponent(catalog.ComponentWT)
	if !ok {
		t.Fatal("missing ComponentWT in catalog")
	}
	instWT := NewStoreAppInstallerFromSpec(wtSpec, StoreAppInstaller{})
	if instWT.appID() != catalog.ComponentWT || instWT.productID() != WTProductID ||
		!slices.Equal(instWT.mainPackageKeywords(), wtSpec.MainPackageKeywords) ||
		!slices.Equal(instWT.excludePackageKeywords(), wtSpec.ExcludePackageKeywords) {
		t.Fatalf("unexpected WT installer defaults: id=%q prod=%q main=%v excl=%v", instWT.appID(), instWT.productID(), instWT.mainPackageKeywords(), instWT.excludePackageKeywords())
	}
	// Mutating installer keywords must not mutate catalog.
	instWT.ExcludePackageKeywords[0] = "mutated"
	if fresh, _ := catalog.GetComponent(catalog.ComponentWT); fresh.ExcludePackageKeywords[0] == "mutated" {
		t.Fatal("catalog ExcludePackageKeywords was mutated via installer slice")
	}

	// Zero-value installer defaults to Codex App; ProductID=WTProductID or AppID=wt resolves WT.
	zero := &StoreAppInstaller{}
	if zero.appID() != catalog.ComponentCodexApp || zero.productID() != CodexProductID || zero.displayName() != "Codex App" {
		t.Fatalf("zero installer = (id=%q prod=%q name=%q)", zero.appID(), zero.productID(), zero.displayName())
	}
	byProd := &StoreAppInstaller{ProductID: WTProductID}
	if byProd.appID() != catalog.ComponentWT || byProd.displayName() != "Windows Terminal" {
		t.Fatalf("WT by ProductID = (id=%q name=%q)", byProd.appID(), byProd.displayName())
	}
	byID := &StoreAppInstaller{AppID: "wt"}
	if byID.productID() != WTProductID || !slices.Contains(byID.excludePackageKeywords(), "preview") {
		t.Fatalf("WT by AppID = (prod=%q excl=%v)", byID.productID(), byID.excludePackageKeywords())
	}

	// Custom unknown AppID keeps non-empty displayName fallback and default "runtime" exclusion.
	custom := &StoreAppInstaller{AppID: "custom-app", ProductID: "9CUSTOM123", MainPackageKeywords: []string{"acme.app"}}
	if custom.displayName() != "custom-app" || !slices.Equal(custom.excludePackageKeywords(), []string{"runtime"}) {
		t.Fatalf("custom installer fallback = (name=%q excl=%v)", custom.displayName(), custom.excludePackageKeywords())
	}
}

func TestDownloadAndInstallMSIXUsesParallelRangeDownload(t *testing.T) {
	// 9 MiB payload (> default 8 MiB parallel threshold) to exercise Concurrency: 6 Range chunks.
	const payloadSize = 9 << 20
	payload := make([]byte, payloadSize)
	for i := range payload {
		payload[i] = byte((i*31 + 7) & 0xff)
	}
	sha1Sum := sha1.Sum(payload)
	digest := base64.StdEncoding.EncodeToString(sha1Sum[:])

	var headHits, rangeHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			headHits.Add(1)
		}
		if strings.HasPrefix(r.Header.Get("Range"), "bytes=") {
			rangeHits.Add(1)
		}
		http.ServeContent(w, r, "codex.msix", time.Unix(1700000000, 0), bytes.NewReader(payload))
	}))
	defer srv.Close()

	appHome := t.TempDir()
	cacheDir := filepath.Join(appHome, "cache", "codex-app")
	var deployed bool
	inst := NewCodexAppInstaller(StoreAppInstaller{
		AppHome:      appHome,
		TargetOS:     "windows",
		TargetArch:   "amd64",
		HTTPClient:   srv.Client(),
		IsElevatedFn: func() bool { return true },
		Runner: func(context.Context, string, []string, []string) (string, error) {
			deployed = true
			return "", nil
		},
	})
	mainPkg := resolvedPackage{
		URL:        srv.URL + "/codex.msix",
		FileDigest: digest,
	}
	if err := inst.downloadAndInstallMSIX(context.Background(), mainPkg, nil, cacheDir, "26.1218.14179.0"); err != nil {
		t.Fatalf("parallel MSIX download failed: %v", err)
	}
	if !deployed {
		t.Fatal("expected deploy runner to be invoked")
	}
	if headHits.Load() < 1 || rangeHits.Load() < 2 {
		t.Fatalf("expected parallel Range download (head>=1, range>=2), got head=%d range=%d", headHits.Load(), rangeHits.Load())
	}
}

func TestFE3SyncUpdatesIncludesWin10Win11AndArchDetectoidIDs(t *testing.T) {
	wantCommon := []int{
		1, 2, 3, 11, 19, 5169044, 8788830, 23110993, 23110994, 54341900,
		59830006, 59830007, 59830008, 60484010, 62450018, 62450019, 62450020,
		98959022, 98959023, 98959024, 98959025, 98959026,
		129905029, 130040030, 130040031, 130040032, 130040033,
		138372035, 138372036, 139536037, 158941041, 158941042, 158941043, 158941044,
	}
	if _, _, _, err := fe3ArchDetectoid("386"); err == nil {
		t.Fatal("expected unsupported arch 386 to return error")
	}

	parseIDs := func(xmlBody string) map[int]int {
		_, after, ok := strings.Cut(xmlBody, "<InstalledNonLeafUpdateIDs>")
		if !ok {
			return nil
		}
		inner, _, ok := strings.Cut(after, "</InstalledNonLeafUpdateIDs>")
		if !ok {
			return nil
		}
		var wrap struct {
			IDs []int `xml:"int"`
		}
		if err := xml.Unmarshal([]byte("<r>"+inner+"</r>"), &wrap); err != nil {
			t.Fatalf("parse InstalledNonLeafUpdateIDs XML: %v", err)
		}
		counts := make(map[int]int, len(wrap.IDs))
		for _, id := range wrap.IDs {
			counts[id]++
		}
		return counts
	}

	for _, tc := range []struct {
		name, arch, wantProc, moniker, depMoniker string
		wantID, forbidID                          int
		isWT                                      bool
	}{
		{"codex-amd64", "amd64", "ProcessorIdentifier=Intel64", "OpenAI.Codex_26.1218.14179.0_x64__2p2nqsd0c76g0", "", 2359974, 133399034, false},
		{"codex-x86_64", "x86_64", "ProcessorIdentifier=Intel64", "OpenAI.Codex_26.1218.14179.0_x64__2p2nqsd0c76g0", "", 2359974, 133399034, false},
		{"codex-arm64", "arm64", "ProcessorIdentifier=ARM64", "OpenAI.Codex_26.1218.14179.0_arm64__2p2nqsd0c76g0", "", 133399034, 2359974, false},
		{"codex-aarch64", "aarch64", "ProcessorIdentifier=ARM64", "OpenAI.Codex_26.1218.14179.0_arm64__2p2nqsd0c76g0", "", 133399034, 2359974, false},
		{"wt-x64", "amd64", "ProcessorIdentifier=Intel64", "Microsoft.WindowsTerminal_3001.25.3551.0_neutral_~_8wekyb3d8bbwe", "Microsoft.VCLibs.140.00.UWPDesktop_14.0.33728.0_x64__8wekyb3d8bbwe", 2359974, 133399034, true},
		{"wt-arm64", "arm64", "ProcessorIdentifier=ARM64", "Microsoft.WindowsTerminal_3001.25.3551.0_neutral_~_8wekyb3d8bbwe", "Microsoft.VCLibs.140.00.UWPDesktop_14.0.33728.0_arm64__8wekyb3d8bbwe", 133399034, 2359974, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var syncBody string
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v7.0/products":
					_, _ = w.Write([]byte(`{"Products":[{"DisplaySkuAvailabilities":[{"Sku":{"Properties":{"FulfillmentData":"{\"WuCategoryId\":\"fdf7dba1-a7bc-4592-ad8e-04aa3b974675\"}"}}}]}]}`))
				case "/fe3":
					b, _ := io.ReadAll(r.Body)
					s := string(b)
					if strings.Contains(s, "GetCookie") {
						_, _ = w.Write([]byte(`<EncryptedData>MOCK_COOKIE</EncryptedData>`))
						return
					}
					syncBody = s
					resp := `<SyncUpdatesResponse><UpdateInfo><Xml>&lt;UpdateIdentity UpdateID="uid-main" RevisionNumber="1" /&gt;&lt;ExtendedProperties PackageMoniker="` + tc.moniker + `" /&gt;</Xml></UpdateInfo>`
					if tc.depMoniker != "" {
						resp += `<UpdateInfo><Xml>&lt;UpdateIdentity UpdateID="uid-dep" RevisionNumber="1" /&gt;&lt;ExtendedProperties PackageMoniker="` + tc.depMoniker + `" /&gt;</Xml></UpdateInfo>`
					}
					_, _ = w.Write([]byte(resp + `</SyncUpdatesResponse>`))
				case "/fe3/secured":
					b, _ := io.ReadAll(r.Body)
					pkg := "main.msix"
					if strings.Contains(string(b), "uid-dep") {
						pkg = "dep.appx"
					}
					_, _ = w.Write([]byte(`<GetExtendedUpdateInfo2Response><FileLocations><FileLocation><Url>` + srv.URL + `/` + pkg + `</Url><FileDigest>AAAA</FileDigest></FileLocation></FileLocations></GetExtendedUpdateInfo2Response>`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			base := StoreAppInstaller{
				TargetOS: "windows", TargetArch: tc.arch, DisplayCatalogBase: srv.URL, FE3Endpoint: srv.URL + "/fe3", HTTPClient: srv.Client(),
			}
			inst := NewCodexAppInstaller(base)
			if tc.isWT {
				inst = NewWindowsTerminalInstaller(base)
			}
			mainPkg, deps, _, err := inst.resolveMicrosoftCDNPackages(context.Background())
			if err != nil || mainPkg.PackageName != tc.moniker || !strings.HasSuffix(mainPkg.URL, "/main.msix") {
				t.Fatalf("resolveMicrosoftCDNPackages(%s) = (%+v, deps=%d, err=%v)", tc.name, mainPkg, len(deps), err)
			}
			if tc.depMoniker != "" && (len(deps) != 1 || deps[0].PackageName != tc.depMoniker || !strings.HasSuffix(deps[0].URL, "/dep.appx")) {
				t.Fatalf("unexpected WT deps: %+v", deps)
			}
			gotIDs := parseIDs(syncBody)
			if len(gotIDs) != len(wantCommon)+1 {
				t.Fatalf("InstalledNonLeafUpdateIDs unique count = %d, want %d", len(gotIDs), len(wantCommon)+1)
			}
			for _, id := range append(wantCommon, tc.wantID) {
				if gotIDs[id] != 1 {
					t.Fatalf("Detectoid ID %d count = %d, want 1", id, gotIDs[id])
				}
			}
			if gotIDs[tc.forbidID] != 0 || !strings.Contains(syncBody, tc.wantProc) {
				t.Fatalf("SyncUpdates arch mismatch: want %s without %d", tc.wantProc, tc.forbidID)
			}
		})
	}
}
