package engine

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/selfupdate"
)

// updateRetryBaseDelay controls retry backoff for manifest.json fetches;
// synchronized into selfupdate.ManifestRetryBaseDelay for test overrides.
var (
	updateRetryBaseDelay = time.Second
	updateRetryMu        sync.Mutex
)

func (e *Engine) buildSelfUpdateConfig(opts UpdateOptions, client *http.Client) selfupdate.Config {
	return selfupdate.Config{
		CurrentVersion:      e.Version,
		ExplicitManifestURL: opts.ManifestURL,
		UpdateBaseURL:       e.UpdateBaseURL,
		UpdateManifestURL:   e.UpdateManifestURL,
		UpdateBases:         e.UpdateBases,
		AllowLoopbackHTTP:   e.AllowLoopbackHTTP,
		HTTPClient:          client,
		AppHome:             e.AppHome,
		ExePathFunc:         e.exePathFunc(),
		OnNewVersion: func(cur, rem string) {
			e.UI.Info(fmt.Sprintf("发现新版本：%s（当前：%s）", rem, cur))
		},
	}
}

func withSyncedManifestRetryDelay[T any](fn func() (T, error)) (T, error) {
	updateRetryMu.Lock()
	customDelay := updateRetryBaseDelay
	orig := selfupdate.ManifestRetryBaseDelay
	if customDelay != time.Second {
		selfupdate.ManifestRetryBaseDelay = customDelay
		defer func() {
			selfupdate.ManifestRetryBaseDelay = orig
			updateRetryMu.Unlock()
		}()
	} else {
		updateRetryMu.Unlock()
	}
	return fn()
}

// RunUpdate delegates self-update checking and binary replacement to internal/selfupdate.
// When opts.CheckOnly is true, it executes unlocked and strictly read-only (acquiring
// zero instance locks, deleting zero .old binaries, and imposing zero zip-preview blocks
// per ENG-P1-7 & A-NEW-1). Full updates run under withInstanceLock with strict SemVer 2.0.0,
// HTTPS/loopback per-hop redirect validation, pre-download 64-hex SHA-256 gate, and Authenticode verification.
func (e *Engine) RunUpdate(ctx context.Context, opts UpdateOptions) error {
	if opts.CheckOnly {
		if err := e.ensureDefaults(); err != nil {
			return err
		}
		proxyCfg := e.resolveProxy(ctx)
		e.emitProxyNoticeOnce(proxyCfg)
		client := e.httpClientFor(0, proxyCfg)
		cfg := e.buildSelfUpdateConfig(opts, client)

		res, err := withSyncedManifestRetryDelay(func() (*selfupdate.CheckResult, error) {
			return selfupdate.Check(ctx, cfg)
		})
		if err != nil {
			return err
		}
		if !res.UpdateAvailable {
			e.UI.OK("当前已是最新版本：" + e.Version)
			return nil
		}
		e.UI.Info(fmt.Sprintf("发现新版本：%s（当前：%s）", res.RemoteVersion, e.Version))
		return nil
	}

	return e.withInstanceLock(func() error {
		proxyCfg := e.resolveProxy(ctx)
		e.emitProxyNoticeOnce(proxyCfg)
		client := e.httpClientFor(0, proxyCfg)
		cfg := e.buildSelfUpdateConfig(opts, client)

		res, err := withSyncedManifestRetryDelay(func() (*selfupdate.ApplyResult, error) {
			return selfupdate.Apply(ctx, cfg)
		})
		if err != nil {
			return err
		}
		if !res.Applied {
			e.UI.OK("当前已是最新版本：" + e.Version)
			return nil
		}

		// ENG-P1-7: If an installed copy already exists under <AppHome>/bin/agent-onboard[.exe]
		// and differs from the updated running binary, synchronize it best-effort without touching PATH.
		e.syncInstalledSelfBinaryBestEffort(res.TargetPath)

		e.UI.OK("更新完成！下次运行将使用新版本 " + res.RemoteVersion + "。")
		return nil
	})
}

func (e *Engine) syncInstalledSelfBinaryBestEffort(updatedExePath string) {
	appHome := strings.TrimSpace(e.AppHome)
	srcPath := strings.TrimSpace(updatedExePath)
	if appHome == "" || srcPath == "" {
		return
	}
	binDir := filepath.Join(appHome, "bin")
	installedExe := filepath.Join(binDir, install.SelfBinaryName(e.resolvedTargetOS(nil)))
	exists, err := fsutil.EnsureStrictDescendant(appHome, installedExe)
	if err != nil || !exists || fsutil.SamePath(srcPath, installedExe) {
		return
	}
	info, err := os.Stat(installedExe)
	if err != nil || !info.Mode().IsRegular() {
		return
	}

	src, err := os.Open(srcPath)
	if err != nil {
		return
	}
	defer src.Close()

	tmpFile, err := os.CreateTemp(binDir, filepath.Base(installedExe)+".tmp.*")
	if err != nil {
		return
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = fsutil.RemoveAllWithRetry(tmpPath)
		}
	}()
	if _, err := io.Copy(tmpFile, src); err != nil {
		_ = tmpFile.Close()
		return
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return
	}
	if err := tmpFile.Close(); err != nil {
		return
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(tmpPath, 0o755)
	}
	if err := fsutil.ReplaceFile(tmpPath, installedExe); err == nil {
		cleanup = false
	}
}
