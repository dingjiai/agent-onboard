package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	managedNodeShimMarker       = "REM agent-onboard:managed-node"
	managedNodeShShimMarker     = "# agent-onboard:managed-node"
	utf8BOM                     = "\xef\xbb\xbf"
	npmLatestProbeTimeout       = 8 * time.Second
	npmVersionsProbeTimeout     = 12 * time.Second
	maxNpmLatestMetadataBytes   = 128 << 10
	maxNpmVersionsMetadataBytes = 8 << 20

	// DefaultNpmVersionsLimit is the default maximum number of recent stable npm versions returned.
	DefaultNpmVersionsLimit = 30
)

// NpmVersionInfo describes one installable release returned by FetchNpmVersions.
type NpmVersionInfo struct {
	Version  string `json:"version"`
	IsLatest bool   `json:"is_latest,omitempty"`
}

// ValidateNpmVersion trims whitespace, strips an optional leading v/V prefix,
// and validates that raw is a strict SemVer version (without +build metadata).
func ValidateNpmVersion(raw string) (string, error) {
	trimmed := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(raw), "v"), "V")
	sv, err := catalog.ParseSemVer(trimmed)
	if err != nil || sv.Build != "" {
		return "", fmt.Errorf(i18n.T("版本号格式无效：%q（请输入如 0.172.0 的标准版本号）", "invalid version format: %q (use a standard SemVer like 0.172.0)"), raw)
	}
	return sv.String(), nil
}

// NpmLatestMeta holds the remote version, optional engines.node constraint, and
// resolved registry returned by FetchLatestNpmMeta.
type NpmLatestMeta struct {
	Version    string
	NodeEngine string
	Registry   string
}

// FetchLatestNpmVersion queries /<pkgName>/latest (keeping literal "/" for scoped
// packages such as /@openai/codex/latest) across registries in priority order and
// returns the remote version string and the registry that succeeded.
func FetchLatestNpmVersion(ctx context.Context, client *http.Client, registries []string, pkgName string) (string, string, error) {
	meta, err := FetchLatestNpmMeta(ctx, client, registries, pkgName)
	if err != nil {
		return "", "", err
	}
	return meta.Version, meta.Registry, nil
}

func queryNpmRegistries(
	ctx context.Context,
	client *http.Client,
	registries []string,
	pkgName string,
	timeout time.Duration,
	tryOnce func(ctx context.Context, client *http.Client, reg, pkg string) (bool, error),
) (string, error) {
	pkg := strings.TrimLeft(strings.TrimSpace(pkgName), "/")
	if pkg == "" {
		return "", errors.New(i18n.T("npm 包名不能为空", "npm package name cannot be empty"))
	}
	useDefaultPool := len(registries) == 0
	var proxyCfg netutil.ProxyConfig
	if useDefaultPool || client == nil {
		proxyCfg = netutil.ResolveProxy(ctx)
	}
	if client == nil {
		client = netutil.NewHTTPClient(timeout, proxyCfg)
		defer client.CloseIdleConnections()
	}
	if useDefaultPool {
		registries = netutil.RankMirrors(ctx, client, DefaultNpmRegistries, catalog.NpmRegistryProbeURL, netutil.RankOptions{
			CacheKey: proxyCfg.CacheKey(),
		})
	}
	var errs []error
	for _, rawReg := range registries {
		reg := strings.TrimRight(strings.TrimSpace(rawReg), "/")
		if reg == "" {
			continue
		}
		ok, err := tryOnce(ctx, client, reg, pkg)
		if ok {
			return reg, nil
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", reg, err))
		}
		if ctx.Err() != nil {
			break
		}
	}
	if len(errs) == 0 {
		return "", fmt.Errorf(i18n.T("未配置可用的 npm 镜像源以查询 %s", "no npm registries configured to query %s"), pkg)
	}
	return "", errors.Join(errs...)
}

// FetchLatestNpmMeta queries /<pkgName>/latest across registries in priority order
// and returns the remote version, optional engines.node constraint, and winning registry.
func FetchLatestNpmMeta(ctx context.Context, client *http.Client, registries []string, pkgName string) (NpmLatestMeta, error) {
	var out NpmLatestMeta
	reg, err := queryNpmRegistries(ctx, client, registries, pkgName, npmLatestProbeTimeout, func(ctx context.Context, c *http.Client, reg, pkg string) (bool, error) {
		meta, err := fetchNpmLatestOnce(ctx, c, reg+"/"+pkg+"/latest")
		if err == nil && meta.Version != "" {
			out = meta
			return true, nil
		}
		return false, err
	})
	if err != nil {
		return NpmLatestMeta{}, fmt.Errorf(i18n.T("查询 %s 最新版本失败：%w", "failed to query latest version of %s: %w"), strings.TrimLeft(strings.TrimSpace(pkgName), "/"), err)
	}
	out.Registry = reg
	return out, nil
}

func extractNpmNodeEngine(rawEngines json.RawMessage) string {
	if len(rawEngines) == 0 {
		return ""
	}
	var engMap map[string]any
	if json.Unmarshal(rawEngines, &engMap) == nil {
		if s, ok := engMap["node"].(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func isNpmDeprecated(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var msg string
	return json.Unmarshal(raw, &msg) == nil && strings.TrimSpace(msg) != ""
}

// FetchNpmVersions queries abbreviated npm packument metadata for pkgName across registries
// in priority order and returns up to limit recent non-deprecated stable versions sorted descending.
func FetchNpmVersions(ctx context.Context, client *http.Client, registries []string, pkgName string, limit int) ([]NpmVersionInfo, string, error) {
	if limit <= 0 {
		limit = DefaultNpmVersionsLimit
	}
	var out []NpmVersionInfo
	reg, err := queryNpmRegistries(ctx, client, registries, pkgName, npmVersionsProbeTimeout, func(ctx context.Context, c *http.Client, reg, pkg string) (bool, error) {
		versions, err := fetchNpmVersionsOnce(ctx, c, reg+"/"+pkg, limit)
		if err == nil && len(versions) > 0 {
			out = versions
			return true, nil
		}
		return false, err
	})
	if err != nil {
		return nil, "", fmt.Errorf(i18n.T("查询 %s 历史版本列表失败：%w", "failed to query version history of %s: %w"), strings.TrimLeft(strings.TrimSpace(pkgName), "/"), err)
	}
	return out, reg, nil
}

func fetchNpmVersionsOnce(ctx context.Context, client *http.Client, endpoint string, limit int) ([]NpmVersionInfo, error) {
	reqCtx, cancel := context.WithTimeout(ctx, npmVersionsProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.npm.install-v1+json, application/json;q=0.9")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxNpmVersionsMetadataBytes+1))
	if err != nil || len(body) > maxNpmVersionsMetadataBytes {
		return nil, errors.New(i18n.T("读取 npm 历史版本列表失败或超出大小上限", "failed to read npm version history or response exceeded size limit"))
	}
	var raw struct {
		DistTags map[string]string `json:"dist-tags"`
		Versions map[string]struct {
			Version    string          `json:"version"`
			Deprecated json.RawMessage `json:"deprecated"`
		} `json:"versions"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf(i18n.T("解析 npm 历史版本列表失败：%w", "failed to parse npm version history: %w"), err)
	}
	latestVer := ""
	if lv, ok := raw.DistTags["latest"]; ok {
		if sv, sErr := catalog.ParseSemVer(strings.TrimPrefix(strings.TrimSpace(lv), "v")); sErr == nil && sv.Build == "" {
			latestVer = sv.String()
		}
	}
	type parsedItem struct {
		sv   catalog.SemVer
		info NpmVersionInfo
	}
	items := make([]parsedItem, 0, len(raw.Versions))
	for k, v := range raw.Versions {
		if isNpmDeprecated(v.Deprecated) {
			continue
		}
		verRaw := strings.TrimSpace(v.Version)
		if verRaw == "" {
			verRaw = strings.TrimSpace(k)
		}
		sv, sErr := catalog.ParseSemVer(verRaw)
		if sErr != nil || !sv.IsStable() || sv.Build != "" {
			continue
		}
		verStr := sv.String()
		items = append(items, parsedItem{
			sv: sv,
			info: NpmVersionInfo{
				Version:  verStr,
				IsLatest: latestVer != "" && verStr == latestVer,
			},
		})
	}
	slices.SortFunc(items, func(a, b parsedItem) int {
		return b.sv.Compare(a.sv)
	})
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	out := make([]NpmVersionInfo, len(items))
	for i, it := range items {
		out[i] = it.info
	}
	if len(out) == 0 {
		return nil, errors.New(i18n.T("npm 软件源未返回可用的正式版本", "npm registry returned no stable versions"))
	}
	return out, nil
}

func fetchNpmLatestOnce(ctx context.Context, client *http.Client, endpoint string) (NpmLatestMeta, error) {
	reqCtx, cancel := context.WithTimeout(ctx, npmLatestProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return NpmLatestMeta{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return NpmLatestMeta{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return NpmLatestMeta{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxNpmLatestMetadataBytes+1))
	if err != nil || len(body) > maxNpmLatestMetadataBytes {
		return NpmLatestMeta{}, errors.New(i18n.T("读取 npm 版本元数据失败或超出大小上限", "failed to read npm version metadata or response exceeded size limit"))
	}
	var raw struct {
		Version string          `json:"version"`
		Engines json.RawMessage `json:"engines"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return NpmLatestMeta{}, fmt.Errorf(i18n.T("解析 npm 版本元数据失败：%w", "failed to parse npm version metadata: %w"), err)
	}
	ver := strings.TrimSpace(raw.Version)
	if ver == "" {
		return NpmLatestMeta{}, errors.New(i18n.T("npm 元数据缺少 version 字段", "npm metadata is missing the version field"))
	}
	return NpmLatestMeta{
		Version:    ver,
		NodeEngine: extractNpmNodeEngine(raw.Engines),
	}, nil
}

// NpmPackageInstaller installs an npm-based agent CLI into an isolated user-level prefix.
type NpmPackageInstaller struct {
	AppHome        string
	InstallDir     string
	PackageName    string
	BinaryName     string
	DisplayNameStr string
	AgentID        string
	State          *state.State
	NpmRegistry    string
	NpmRegistries  []string
	HTTPClient     *http.Client
	ProxyConfig    *netutil.ProxyConfig
	PathStore      PathStore
	Runner         CommandRunner
	LookPath       func(file string) (string, error)
	LogInfo        func(string)
}

func (n *NpmPackageInstaller) DisplayName() string {
	for _, s := range []string{n.DisplayNameStr, n.PackageName} {
		if t := strings.TrimSpace(s); t != "" {
			return t
		}
	}
	return "npm CLI"
}

func ManagedInstallDir(appHome, managedSubdir string) string {
	if sub := strings.TrimSpace(managedSubdir); sub != "" {
		return filepath.Join(filepath.Clean(appHome), filepath.FromSlash(sub))
	}
	return filepath.Join(filepath.Clean(appHome), "agents", "default", "npm")
}

func (n *NpmPackageInstaller) resolvedInstallDir() string {
	if dir := strings.TrimSpace(n.InstallDir); dir != "" {
		return filepath.Clean(dir)
	}
	id := strings.ToLower(strings.TrimSpace(n.AgentID))
	if id == "" {
		id = "default"
	}
	return ManagedInstallDir(n.AppHome, "agents/"+id+"/npm")
}

func (n *NpmPackageInstaller) resolvedRegistries() []string {
	if explicit := strings.TrimSpace(n.NpmRegistry); explicit != "" {
		return []string{explicit}
	}
	src := DefaultNpmRegistries
	if len(n.NpmRegistries) > 0 {
		src = n.NpmRegistries
	}
	var out []string
	for _, r := range src {
		if clean := strings.TrimSpace(r); clean != "" {
			out = append(out, clean)
		}
	}
	if len(out) == 0 {
		return []string{DefaultNpmRegistry}
	}
	return out
}

func (n *NpmPackageInstaller) managedNodeDir() string {
	if n.State != nil {
		if rt := n.State.Runtimes["node"]; rt != nil {
			return strings.TrimSpace(rt.InstallDir)
		}
	}
	return ""
}

func ensureEmptyFile(path string) error {
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() == 0 {
		return nil
	}
	return os.WriteFile(path, nil, 0o600)
}

var (
	npmProgressPollInterval = 3 * time.Second
	npmIdleLogInterval      = 15 * time.Second
	npmStallTimeout         = 90 * time.Second
)

func (n *NpmPackageInstaller) Install(ctx context.Context) error {
	return n.installPackage(ctx, "")
}

// InstallVersion incrementally installs or upgrades the npm package to targetVersion
// (e.g. "0.175.0") inside the isolated managed prefix, removing temporary npm-cache on exit
// and refreshing Windows .cmd shims without touching Node.js, Git, or user config files.
func (n *NpmPackageInstaller) InstallVersion(ctx context.Context, targetVersion string) error {
	return n.installPackage(ctx, strings.TrimSpace(targetVersion))
}

func (n *NpmPackageInstaller) installPackage(ctx context.Context, targetVersion string) error {
	pkgName, binName := strings.TrimSpace(n.PackageName), strings.TrimSpace(n.BinaryName)
	if pkgName == "" || binName == "" {
		return errors.New(i18n.T("npm 安装参数不完整：PackageName 和 BinaryName 均不能为空", "incomplete npm install parameters: PackageName and BinaryName are required"))
	}
	pkgSpec := pkgName
	if targetVersion != "" {
		pkgSpec = pkgName + "@" + targetVersion
	}
	label, appHome, installDir := n.DisplayName(), strings.TrimSpace(n.AppHome), n.resolvedInstallDir()
	stageDir := installDir + ".staging"
	if appHome != "" {
		if _, err := fsutil.EnsureStrictDescendant(appHome, installDir); err != nil {
			return fmt.Errorf(i18n.T("校验 %s 安装目录安全边界失败：%w", "failed to verify %s install directory safety boundary: %w"), label, err)
		}
		if _, err := fsutil.EnsureStrictDescendant(appHome, stageDir); err != nil {
			return fmt.Errorf(i18n.T("校验 %s 暂存目录安全边界失败：%w", "failed to verify %s staging directory safety boundary: %w"), label, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(installDir), 0o755); err != nil {
		return fmt.Errorf(i18n.T("创建 %s 安装目录失败：%w", "failed to create %s install directory: %w"), label, err)
	}
	removeStage := func() {
		if appHome != "" {
			_ = fsutil.RemoveStrictDescendant(appHome, stageDir)
		} else {
			_ = fsutil.RemoveAllWithRetry(stageDir)
		}
	}
	defer removeStage()

	cacheDir := filepath.Join(n.AppHome, "cache")
	npmCacheDir := filepath.Join(cacheDir, "npm-cache")
	if err := os.MkdirAll(npmCacheDir, 0o755); err != nil {
		return fmt.Errorf(i18n.T("创建 npm 隔离缓存目录失败：%w", "failed to create isolated npm cache directory: %w"), err)
	}
	defer func() { _ = fsutil.RemoveStrictDescendant(appHome, npmCacheDir) }()
	emptyNpmrc := filepath.Join(cacheDir, "empty.npmrc")
	emptyGlobalNpmrc := filepath.Join(cacheDir, "empty-global.npmrc")
	if err := ensureEmptyFile(emptyNpmrc); err != nil {
		return fmt.Errorf(i18n.T("创建隔离 npmrc 文件失败：%w", "failed to create isolated npmrc file: %w"), err)
	}
	if err := ensureEmptyFile(emptyGlobalNpmrc); err != nil {
		return fmt.Errorf(i18n.T("创建隔离全局 npmrc 文件失败：%w", "failed to create isolated global npmrc file: %w"), err)
	}

	cmdBin, prefixArgs, err := n.findNpmCommand()
	if err != nil {
		return err
	}

	proxyCfg := netutil.ProxyConfig{}
	if n.ProxyConfig != nil {
		proxyCfg = *n.ProxyConfig
	} else {
		proxyCfg = netutil.ResolveProxy(ctx)
	}
	extraEnv := []string{
		"CI=1", "FORCE_COLOR=0", "npm_config_yes=true", "npm_config_update_notifier=false",
		"npm_config_fetch_timeout=60000", "npm_config_fetch_retries=1",
		"npm_config_fetch_retry_mintimeout=2000", "npm_config_fetch_retry_maxtimeout=5000",
		"npm_config_userconfig=" + emptyNpmrc, "npm_config_globalconfig=" + emptyGlobalNpmrc, "npm_config_cache=" + npmCacheDir,
	}
	if _, ok := os.LookupEnv("NODE_USE_SYSTEM_CA"); !ok {
		extraEnv = append(extraEnv, "NODE_USE_SYSTEM_CA=1")
	}
	extraEnv = append(extraEnv, proxyCfg.ChildProxyEnv()...)

	registries := n.resolvedRegistries()
	if strings.TrimSpace(n.NpmRegistry) == "" && len(n.NpmRegistries) == 0 && len(registries) > 1 && (n.Runner == nil || n.HTTPClient != nil) {
		rankClient := n.HTTPClient
		if rankClient == nil {
			rankClient = netutil.NewHTTPClient(0, proxyCfg)
			defer rankClient.CloseIdleConnections()
		}
		registries = netutil.RankMirrors(ctx, rankClient, registries, catalog.NpmRegistryProbeURL, netutil.RankOptions{
			CacheKey: proxyCfg.CacheKey(),
		})
	}
	agentID, managedNode := strings.TrimSpace(n.AgentID), n.managedNodeDir()
	binDir := installDir
	stageBinDir := stageDir
	if runtime.GOOS != "windows" {
		binDir = filepath.Join(installDir, "bin")
		stageBinDir = filepath.Join(stageDir, "bin")
	}

	var summaries []string
	var rawErrs []error
	installed := false
	for i, registry := range registries {
		removeStage()
		if err := os.MkdirAll(stageDir, 0o755); err != nil {
			return fmt.Errorf(i18n.T("创建 %s 暂存目录失败：%w", "failed to create %s staging directory: %w"), label, err)
		}
		if i > 0 {
			tmpCache := filepath.Join(npmCacheDir, "_cacache", "tmp")
			if appHome != "" {
				_ = fsutil.RemoveStrictDescendant(appHome, tmpCache)
			} else {
				_ = fsutil.RemoveAllWithRetry(tmpCache)
			}
			if err := os.MkdirAll(npmCacheDir, 0o755); err != nil {
				return fmt.Errorf(i18n.T("创建 npm 隔离缓存目录失败：%w", "failed to create isolated npm cache directory: %w"), err)
			}
		}
		if n.LogInfo != nil {
			n.LogInfo(i18n.Tf("正在尝试 npm 源 (%d/%d)：%s", "Trying npm registry (%d/%d): %s", i+1, len(registries), registry))
		}
		// Allow up to 10 minutes per registry so large native-binary packages (e.g. ~170 MB @openai/codex)
		// can complete on slow connections; stalled registries with zero cache/staging growth are cut short
		// by npmStallTimeout so failover proceeds promptly.
		installCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		args := append(append([]string{}, prefixArgs...),
			"install", "-g", pkgSpec, "--registry="+registry, "--prefix", stageDir, "--include=optional", "--no-audit", "--no-fund")
		stopHB := make(chan struct{})
		var stalled atomic.Bool
		var hbWG sync.WaitGroup
		pollInterval := npmProgressPollInterval
		idleLogInterval := npmIdleLogInterval
		stallTimeout := npmStallTimeout
		if pollInterval > 0 && (n.LogInfo != nil || stallTimeout > 0) {
			started := time.Now()
			prevCacheBytes := dirSizeBytes(npmCacheDir)
			prevStageBytes := dirSizeBytes(stageDir)
			lastProgressBytes := prevCacheBytes + prevStageBytes
			lastProgressAt := started
			lastLogAt := started
			prevTickAt := started
			hbWG.Add(1)
			go func() {
				defer hbWG.Done()
				t := time.NewTicker(pollInterval)
				defer t.Stop()
				for {
					select {
					case <-stopHB:
						return
					case <-installCtx.Done():
						return
					case now := <-t.C:
						cacheBytes := dirSizeBytes(npmCacheDir)
						stageBytes := dirSizeBytes(stageDir)
						progressBytes := cacheBytes + stageBytes
						if progressBytes != lastProgressBytes {
							lastProgressBytes = progressBytes
							lastProgressAt = now
						}
						if n.LogInfo != nil {
							elapsed := int(now.Sub(started).Seconds())
							cacheMB := float64(cacheBytes) / (1024 * 1024)
							stageMB := float64(stageBytes) / (1024 * 1024)
							cacheGrowing := cacheBytes > prevCacheBytes && cacheBytes >= 100*1024
							stageGrowing := stageBytes > prevStageBytes && stageBytes >= 100*1024
							switch {
							case cacheGrowing:
								dt := now.Sub(prevTickAt).Seconds()
								rate := ""
								if dt > 0 {
									rate = formatTransferRate(float64(cacheBytes-prevCacheBytes) / dt)
								}
								if stageGrowing {
									n.LogInfo(i18n.Tf("正在下载并解压 %s... %.1f MB%s，已解压 %.1f MB（已用 %ds）", "Downloading & extracting %s... %.1f MB%s, unpacked %.1f MB (elapsed %ds)",
										pkgSpec, cacheMB, rate, stageMB, elapsed))
								} else {
									n.LogInfo(i18n.Tf("正在下载 %s... %.1f MB%s（已用 %ds）", "Downloading %s... %.1f MB%s (elapsed %ds)",
										pkgSpec, cacheMB, rate, elapsed))
								}
								lastLogAt = now
							case stageGrowing:
								n.LogInfo(i18n.Tf("正在解压安装 %s... 已下载 %.1f MB，已解压 %.1f MB（已用 %ds）", "Extracting %s... downloaded %.1f MB, unpacked %.1f MB (elapsed %ds)",
									pkgSpec, cacheMB, stageMB, elapsed))
								lastLogAt = now
							case idleLogInterval <= 0 || now.Sub(lastLogAt) >= idleLogInterval:
								if cacheBytes > 0 {
									n.LogInfo(i18n.Tf("正在安装 %s... 已下载 %.1f MB（已用 %ds）", "Installing %s... downloaded %.1f MB (elapsed %ds)",
										pkgSpec, cacheMB, elapsed))
								} else {
									n.LogInfo(i18n.Tf("正在安装 %s... 已用 %ds", "Installing %s... elapsed %ds",
										pkgSpec, elapsed))
								}
								lastLogAt = now
							}
						}
						prevCacheBytes = cacheBytes
						prevStageBytes = stageBytes
						prevTickAt = now
						if stallTimeout > 0 && now.Sub(lastProgressAt) >= stallTimeout {
							stalled.Store(true)
							if n.LogInfo != nil {
								n.LogInfo(i18n.Tf("npm 源 %s 已连续 %ds 无下载/解压进展，中止本次尝试并切换下一个源...", "npm registry %s made no download/extract progress for %ds; aborting to try next...",
									registry, int(now.Sub(lastProgressAt).Seconds())))
							}
							cancel()
							return
						}
					}
				}
			}()
		}
		var out string
		var runErr error
		if n.Runner != nil {
			out, runErr = n.Runner(installCtx, cmdBin, args, extraEnv)
		} else {
			out, runErr = runNpmInstallCommand(installCtx, stageDir, cmdBin, args, extraEnv)
		}
		close(stopHB)
		hbWG.Wait()
		cancel()
		if runErr != nil {
			if stalled.Load() && ctx.Err() == nil {
				runErr = fmt.Errorf(i18n.T("npm 源连续 %ds 无进展（已自动超时切源）: %w", "npm registry stalled with no progress for %ds: %w"), int(stallTimeout.Seconds()), runErr)
			}
			tail := trimTail(redact.ScrubLogText(out), 300)
			if tail != "" {
				summaries = append(summaries, fmt.Sprintf("[%d] %s: %v (%s)", i+1, registry, runErr, tail))
				rawErrs = append(rawErrs, fmt.Errorf("%s: %w: %s", registry, runErr, tail))
			} else {
				summaries = append(summaries, fmt.Sprintf("[%d] %s: %v", i+1, registry, runErr))
				rawErrs = append(rawErrs, fmt.Errorf("%s: %w", registry, runErr))
			}
			if ctx.Err() != nil {
				break
			}
			if n.LogInfo != nil && i+1 < len(registries) {
				n.LogInfo(i18n.Tf("npm 源 %s 失败，切换下一个源...", "npm registry %s failed; trying next...", registry))
			}
			continue
		}

		if runtime.GOOS == "windows" {
			if err := n.fixWindowsShims(appHome, stageDir, binName, managedNode); err != nil {
				return &ui.UserError{
					Title: i18n.Tf("加固 %s 启动脚本失败", "Failed to harden %s launcher script", label),
					Cause: err.Error(),
					Fix:   []string{i18n.T("请检查安全软件是否锁定了目录：", "Check whether security software locked directory: ") + stageDir},
					Err:   err,
				}
			}
		}

		installedBin := n.resolveInstalledBinary(stageBinDir)
		verCtx, verCancel := context.WithTimeout(ctx, 15*time.Second)
		var verOut string
		var verErr error
		if n.Runner != nil {
			verOut, verErr = n.Runner(verCtx, installedBin, []string{"--version"}, nil)
		} else {
			var probeEnv []string
			if managedNodeBin := NodeBinDir(managedNode, runtime.GOOS); managedNodeBin != "" {
				if cur := os.Getenv("PATH"); cur != "" {
					probeEnv = []string{"PATH=" + managedNodeBin + string(os.PathListSeparator) + cur}
				} else {
					probeEnv = []string{"PATH=" + managedNodeBin}
				}
			}
			verOut, verErr = cmdutil.RunVersionProbe(verCtx, installedBin, []string{"--version"}, probeEnv)
		}
		verCancel()
		if verErr == nil {
			installed = true
			break
		}
		// If a mirror succeeded npm install (exit 0) but produced a broken install
		// (e.g. missing platform optional binary), wipe staging and fail over to the next mirror.
		if i+1 < len(registries) && ctx.Err() == nil {
			tail := trimTail(redact.ScrubLogText(verOut), 300)
			if tail != "" {
				summaries = append(summaries, fmt.Sprintf("[%d] %s (verify): %v (%s)", i+1, registry, verErr, tail))
				rawErrs = append(rawErrs, fmt.Errorf("%s (verify): %w: %s", registry, verErr, tail))
			} else {
				summaries = append(summaries, fmt.Sprintf("[%d] %s (verify): %v", i+1, registry, verErr))
				rawErrs = append(rawErrs, fmt.Errorf("%s (verify): %w", registry, verErr))
			}
			if appHome != "" {
				_ = fsutil.RemoveStrictDescendant(appHome, npmCacheDir)
			}
			continue
		}
		return &ui.UserError{
			Title: i18n.Tf("%s 安装后验证失败", "%s post-install verification failed", label),
			Cause: i18n.Tf("执行 %s --version 失败：%v（%s）", "Failed to run %s --version: %v (%s)", installedBin, verErr, strings.TrimSpace(redact.ScrubLogText(verOut))),
			Fix:   []string{i18n.Tf("请尝试重新打开一个终端窗口后输入 %s --version 检查。", "Try opening a new terminal window and running %s --version to verify.", binName)},
			Err:   verErr,
		}
	}
	if !installed {
		return &ui.UserError{
			Title: i18n.Tf("安装 %s 失败", "Failed to install %s", label),
			Cause: i18n.Tf("尝试 %d 个 npm 镜像源安装 %s 均未成功。", "Tried %d npm registries to install %s without success.", len(summaries), pkgName),
			Fix: []string{
				i18n.T("检查网络是否能访问 npm 镜像：", "Check whether your network can reach the npm registries: ") + strings.Join(registries, " / "),
				i18n.T("如曾配置过异常代理，尝试关闭系统代理后重新运行。", "If an invalid proxy was configured, try disabling the system proxy and running again."),
				i18n.T("若输出提示权限/杀毒拦截，可临时放行用户目录：", "If output indicates permission or antivirus blocking, temporarily allow the user directory: ") + installDir,
			},
			Err: fmt.Errorf("%s (%w)", strings.Join(summaries, "; "), errors.Join(rawErrs...)),
		}
	}

	if err := replaceDirectoryAtomically(stageDir, installDir, fsutil.RenameDirWithRetry); err != nil {
		low := strings.ToLower(err.Error())
		if runtime.GOOS == "windows" && (errors.Is(err, os.ErrPermission) || strings.Contains(low, "access is denied") || strings.Contains(low, "being used by another process")) {
			return &ui.UserError{
				Title: i18n.Tf("更新 %s 失败：文件正被占用", "Failed to update %s: files are in use", label),
				Cause: i18n.Tf("替换 %s 时被系统拒绝访问（%v），通常是因为有终端正在运行 %s。", "Access denied while replacing %s (%v), usually because another terminal is running %s.", installDir, err, label),
				Fix:   []string{i18n.Tf("请先关闭正在运行 %s 的终端窗口，然后重试。", "Close any terminal running %s, then try again.", label)},
				Err:   err,
			}
		}
		return fmt.Errorf(i18n.T("部署 %s 目录失败：%w", "failed to deploy %s directory: %w"), label, err)
	}

	if n.State != nil && agentID != "" {
		tg := n.State.EnsureTarget(agentID)
		tg.InstallKind, tg.ManagedInstall, tg.InstallDir = state.InstallKindNpm, true, installDir
	}

	pathStore := n.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}
	added, err := PromoteUserPathEntries(pathStore, []string{binDir})
	if err != nil {
		if n.State != nil && appHome != "" {
			_ = state.Save(appHome, n.State)
		}
		return &ui.UserError{
			Title: i18n.Tf("将 %s 加入用户 PATH 失败", "Failed to add %s to user PATH", label),
			Cause: err.Error(),
			Fix:   []string{i18n.T("请手动将目录加入当前用户 PATH：", "Please manually add this directory to your user PATH: ") + binDir},
			Err:   err,
		}
	}
	if n.State != nil {
		if agentID != "" {
			tg := n.State.EnsureTarget(agentID)
			tg.InstalledAt = time.Now().UTC()
			for _, p := range added {
				n.State.AddTargetPathEntry(agentID, p)
			}
			n.State.AddTargetPathEntry(agentID, binDir)
		}
		if appHome != "" {
			if err := state.Save(appHome, n.State); err != nil {
				return StateSaveAfterInstallErr(label, err)
			}
		}
	}
	return nil
}

// RebindAllManagedNpmShims scans <appHome>/agents/*/npm, removes any leftover *.ps1 shims,
// and re-pins every *.cmd shim to managedNodeDir via PinNpmCmdToManagedNode.
func RebindAllManagedNpmShims(appHome, managedNodeDir string) error {
	appHome = strings.TrimSpace(appHome)
	managedNodeDir = strings.TrimSpace(managedNodeDir)
	if appHome == "" || managedNodeDir == "" {
		return nil
	}
	agentsRoot := filepath.Join(filepath.Clean(appHome), "agents")
	entries, err := os.ReadDir(agentsRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var errs []error
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		npmDir := filepath.Join(agentsRoot, entry.Name(), "npm")
		files, rErr := os.ReadDir(npmDir)
		if rErr != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			name := f.Name()
			low := strings.ToLower(name)
			full := filepath.Join(npmDir, name)
			switch {
			case strings.HasSuffix(low, ".ps1"):
				_ = fsutil.RemoveStrictDescendant(appHome, full)
			case strings.HasSuffix(low, ".cmd"):
				if pErr := PinNpmCmdToManagedNode(full, managedNodeDir); pErr != nil {
					errs = append(errs, pErr)
				}
			case !strings.Contains(name, "."):
				if pErr := PinNpmShToManagedNode(full, managedNodeDir); pErr != nil {
					errs = append(errs, pErr)
				}
			}
		}
	}
	return errors.Join(errs...)
}

func (n *NpmPackageInstaller) fixWindowsShims(appHome, installDir, binName, managedNode string) error {
	ps1Shim := filepath.Join(installDir, binName+".ps1")
	if appHome != "" {
		_ = fsutil.RemoveStrictDescendant(appHome, ps1Shim)
	} else {
		_ = fsutil.RemoveAllWithRetry(ps1Shim)
	}
	if managedNode != "" {
		if err := PinNpmCmdToManagedNode(filepath.Join(installDir, binName+".cmd"), managedNode); err != nil {
			return err
		}
		return PinNpmShToManagedNode(filepath.Join(installDir, binName), managedNode)
	}
	return nil
}

func (n *NpmPackageInstaller) ReconcileManagedInstall(targetOS, detectedBinaryPath string, usingManagedNode bool) (string, bool, error) {
	installDir := n.resolvedInstallDir()
	if strings.TrimSpace(installDir) == "" || !fsutil.IsSameOrDescendant(installDir, detectedBinaryPath) {
		return "", false, nil
	}
	goos := strings.TrimSpace(targetOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	binDir := installDir
	if !strings.EqualFold(goos, "windows") {
		binDir = filepath.Join(installDir, "bin")
	} else if binName := strings.TrimSpace(n.BinaryName); binName != "" {
		managedNode := n.managedNodeDir()
		if managedNode == "" && usingManagedNode && strings.TrimSpace(n.AppHome) != "" {
			managedNode = RuntimeDir(n.AppHome, catalog.ComponentNode)
		}
		if err := n.fixWindowsShims(strings.TrimSpace(n.AppHome), installDir, binName, managedNode); err != nil {
			return "", false, &ui.UserError{
				Title: i18n.Tf("加固 %s 启动脚本失败", "Failed to harden %s launcher script", n.DisplayName()),
				Cause: err.Error(),
				Fix:   []string{i18n.T("请检查安全软件是否锁定了目录：", "Check whether security software locked directory: ") + installDir},
				Err:   err,
			}
		}
	}

	pathStore := n.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}
	added, err := PromoteUserPathEntries(pathStore, []string{binDir})
	if err != nil {
		return "", false, err
	}
	if n.State != nil {
		if agentID := strings.TrimSpace(n.AgentID); agentID != "" {
			tg := n.State.EnsureTarget(agentID)
			tg.InstallKind, tg.ManagedInstall, tg.InstallDir = state.InstallKindNpm, true, installDir
			for _, p := range added {
				n.State.AddTargetPathEntry(agentID, p)
			}
			n.State.AddTargetPathEntry(agentID, binDir)
		}
	}
	return binDir, true, nil
}

// PinNpmCmdToManagedNode idempotently rewrites an npm-generated *.cmd shim on Windows
// into a clean deterministic launcher that prefers managed <nodeDir>\node.exe before PATH.
func PinNpmCmdToManagedNode(cmdPath, managedNodeDir string) error {
	cmdPath, managedNodeDir = strings.TrimSpace(cmdPath), strings.TrimSpace(managedNodeDir)
	if cmdPath == "" || managedNodeDir == "" {
		return nil
	}
	raw, err := os.ReadFile(cmdPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	content := strings.TrimPrefix(string(raw), utf8BOM)
	lower := strings.ToLower(content)
	if !strings.Contains(lower, `set "_prog=node"`) && !strings.Contains(content, managedNodeShimMarker) {
		return nil
	}
	launchTail := extractNpmLaunchTail(content)
	if launchTail == "" {
		return nil
	}

	nodeRef := resolveBatchNodeRef(cmdPath, managedNodeDir)
	managedLine := fmt.Sprintf(`IF EXIST "%s" SET "_prog=%s"`, nodeRef, nodeRef)
	patched := buildNpmCmdShim(managedLine, launchTail)
	if patched == string(raw) {
		return nil
	}
	return fsutil.AtomicWriteFile(cmdPath, []byte(patched), 0o755)
}

// PinNpmShToManagedNode idempotently rewrites an npm-generated extensionless POSIX sh shim
// on Windows (used by Git Bash / MSYS2 / Cygwin) to prefer managed <nodeDir>/node.exe.
// Non-sh files and binaries are strictly untouched.
func PinNpmShToManagedNode(shPath, managedNodeDir string) error {
	shPath, managedNodeDir = strings.TrimSpace(shPath), strings.TrimSpace(managedNodeDir)
	if shPath == "" || managedNodeDir == "" {
		return nil
	}
	raw, err := os.ReadFile(shPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(raw) == 0 || strings.ContainsRune(string(raw), '\x00') {
		return nil
	}
	content := strings.TrimPrefix(string(raw), utf8BOM)
	if !strings.HasPrefix(content, "#!/bin/sh") {
		return nil
	}
	if !strings.Contains(content, "basedir=") || (!strings.Contains(content, "node_modules/") && !strings.Contains(content, managedNodeShShimMarker)) {
		return nil
	}
	launchTail := extractNpmShLaunchTail(content)
	if launchTail == "" {
		return nil
	}

	nodeExe := filepath.ToSlash(filepath.Join(filepath.Clean(managedNodeDir), "node.exe"))
	quotedNode := "'" + strings.ReplaceAll(nodeExe, "'", `'\''`) + "'"
	patched := strings.Join([]string{
		"#!/bin/sh",
		managedNodeShShimMarker,
		`basedir=$(dirname "$(echo "$0" | sed -e 's,\\,/,g')")`,
		`_managed_node=` + quotedNode,
		"",
		"case `uname` in",
		"    *CYGWIN*|*MINGW*|*MSYS*)",
		"        if command -v cygpath > /dev/null 2>&1; then",
		"            basedir=`cygpath -w \"$basedir\"`",
		"            _managed_node=`cygpath -u \"$_managed_node\"`",
		"        fi",
		"    ;;",
		"esac",
		"",
		`if [ -x "$basedir/node" ]; then`,
		`  exec "$basedir/node"  ` + launchTail,
		`elif [ -x "$_managed_node" ]; then`,
		`  exec "$_managed_node"  ` + launchTail,
		"else",
		`  exec node  ` + launchTail,
		"fi",
		"",
	}, "\n")
	if patched == string(raw) {
		return nil
	}
	return fsutil.AtomicWriteFile(shPath, []byte(patched), 0o755)
}

func extractNpmShLaunchTail(content string) string {
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "exec ") {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "exec "))
		for _, prefix := range []string{`"$basedir/node"`, `"$_managed_node"`, `node`} {
			if strings.HasPrefix(rest, prefix) {
				after := rest[len(prefix):]
				if after == "" || after[0] == ' ' || after[0] == '\t' {
					if tail := strings.TrimSpace(after); tail != "" && strings.Contains(tail, "node_modules/") {
						return tail
					}
				}
			}
		}
	}
	return ""
}

func buildNpmCmdShim(managedNodeLine, launchTail string) string {
	lines := []string{
		"@ECHO off",
		"SETLOCAL DISABLEDELAYEDEXPANSION",
		`SET "dp0=%~dp0"`,
	}
	if managedNodeLine != "" {
		lines = append(lines, managedNodeShimMarker, `SET "_prog=node"`, managedNodeLine)
	} else {
		lines = append(lines, `SET "_prog=node"`)
	}
	lines = append(lines, `IF EXIST "%dp0%\node.exe" SET "_prog=%dp0%\node.exe"`)
	lines = append(lines, `"%_prog%"  `+launchTail, "")
	return strings.Join(lines, "\r\n")
}

func extractNpmLaunchTail(content string) string {
	const progToken = `"%_prog%"`
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		low := strings.ToLower(line)
		trimmed := strings.TrimLeft(strings.TrimSpace(low), "@")
		if !strings.HasPrefix(trimmed, "endlocal") && !strings.HasPrefix(trimmed, progToken) {
			continue
		}
		if idx := strings.Index(low, progToken); idx >= 0 {
			if tail := strings.TrimSpace(line[idx+len(progToken):]); tail != "" {
				return tail
			}
		}
	}
	return ""
}

func resolveBatchNodeRef(cmdPath, managedNodeDir string) string {
	trimmed := strings.TrimSpace(managedNodeDir)
	nodeExe := filepath.Join(filepath.Clean(trimmed), "node.exe")
	if strings.Contains(trimmed, `\`) {
		nodeExe = strings.TrimRight(trimmed, `\`) + `\node.exe`
	}
	escape := func(s string) string { return strings.ReplaceAll(s, "%", "%%") }
	isASCII := func(s string) bool {
		for i := 0; i < len(s); i++ {
			if s[i] >= 0x80 {
				return false
			}
		}
		return true
	}
	if rel, err := filepath.Rel(filepath.Dir(cmdPath), nodeExe); err == nil && rel != "" && isASCII(rel) && !filepath.IsAbs(rel) && strings.Count(rel, "..") <= 3 {
		return "%dp0%" + escape(strings.ReplaceAll(rel, "/", `\`))
	}
	if !isASCII(nodeExe) {
		if shortExe, ok := tryWindowsShortPath(nodeExe); ok && shortExe != "" && isASCII(shortExe) {
			return escape(shortExe)
		}
		if shortDir, ok := tryWindowsShortPath(managedNodeDir); ok && shortDir != "" && isASCII(shortDir) {
			return escape(strings.TrimRight(shortDir, `\`) + `\node.exe`)
		}
	}
	return escape(nodeExe)
}

func (n *NpmPackageInstaller) findNpmCommand() (string, []string, error) {
	lookPath := n.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	managedNode := RuntimeDir(n.AppHome, "node")
	if fromState := n.managedNodeDir(); fromState != "" {
		managedNode = fromState
	}
	if managedNode != "" {
		for _, pair := range [][2]string{
			{filepath.Join(managedNode, "node.exe"), filepath.Join(managedNode, "node_modules", "npm", "bin", "npm-cli.js")},
			{filepath.Join(managedNode, "bin", "node"), filepath.Join(managedNode, "lib", "node_modules", "npm", "bin", "npm-cli.js")},
		} {
			if fileExists(pair[0]) && fileExists(pair[1]) {
				return pair[0], []string{pair[1]}, nil
			}
		}
		for _, p := range []string{filepath.Join(managedNode, "npm.cmd"), filepath.Join(managedNode, "npm.exe"), filepath.Join(managedNode, "npm"), filepath.Join(managedNode, "bin", "npm")} {
			if fileExists(p) {
				return p, nil, nil
			}
		}
	}
	if nodePath, err := lookPath("node"); err == nil && nodePath != "" {
		sysDir := filepath.Dir(nodePath)
		for _, cliJS := range []string{
			filepath.Join(sysDir, "node_modules", "npm", "bin", "npm-cli.js"),
			filepath.Join(filepath.Dir(sysDir), "lib", "node_modules", "npm", "bin", "npm-cli.js"),
		} {
			if fileExists(cliJS) {
				return nodePath, []string{cliJS}, nil
			}
		}
	}
	if p, err := lookPath("npm"); err == nil && p != "" {
		return p, nil, nil
	}
	return "", nil, &ui.UserError{
		Title: i18n.T("未找到可用的 npm 命令", "No usable npm command found"),
		Cause: i18n.T("在托管 Node 目录和系统 PATH 中均未检测到 npm。", "npm was not found in the managed Node directory or system PATH."),
		Fix:   []string{i18n.T("请先重新运行 agent-onboard install 安装 Node.js 环境。", "Please re-run `agent-onboard install` to install Node.js first.")},
	}
}

func (n *NpmPackageInstaller) resolveInstalledBinary(binDir string) string {
	binName := strings.TrimSpace(n.BinaryName)
	if runtime.GOOS == "windows" {
		for _, name := range []string{binName + ".exe", binName + ".cmd", binName} {
			if p := filepath.Join(binDir, name); fileExists(p) {
				return p
			}
		}
		return filepath.Join(binDir, binName+".cmd")
	}
	return filepath.Join(binDir, binName)
}

func sanitizeNpmBaseEnv(base []string) []string {
	return cmdutil.UnsetEnv(cmdutil.ScrubEnvPrefixExcept(base, "npm_config_", "npm_config_cafile", "npm_config_ca"), "NODE_OPTIONS", "NODE_ENV", "NODE_USE_ENV_PROXY")
}

func runNpmInstallCommand(ctx context.Context, workDir, name string, args, extraEnv []string) (string, error) {
	cmd, err := cmdutil.PrepareCommandWithBaseEnv(ctx, name, args, sanitizeNpmBaseEnv(os.Environ()), extraEnv)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(workDir) != "" {
		cmd.Dir = workDir
	}
	out, err := cmdutil.CombinedOutput(cmd)
	return string(out), err
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func formatTransferRate(bps float64) string {
	if bps < 1024 {
		return ""
	}
	if bps >= 1024*1024 {
		return fmt.Sprintf(" (%.1f MB/s)", bps/(1024*1024))
	}
	return fmt.Sprintf(" (%.0f KB/s)", bps/1024)
}

func dirSizeBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		total += fileLiveSize(p, d)
		return nil
	})
	return total
}

func trimTail(s string, maxLen int) string {
	t := strings.TrimSpace(s)
	if maxLen <= 0 || len(t) <= maxLen {
		if maxLen <= 0 {
			return ""
		}
		return t
	}
	idx := len(t) - maxLen
	for idx < len(t) && !utf8.RuneStart(t[idx]) {
		idx++
	}
	return "..." + t[idx:]
}
