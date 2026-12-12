package diagbundle

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	maxLogFiles        = 5
	maxLogFileBytes    = 1 << 20
	maxStateBytes      = 256 << 10
	maxTotalBytes      = 8 << 20
	readmeReserveBytes = 16 << 10
)

type Options struct {
	AppHome           string
	CodexHome         string
	AgentHomes        []string
	ExtraDeniedFiles  []string
	ExtraExcludedDirs []string
	Version           string
	Report            any
	OutputPath        string
	Secrets           []string
	NowFn             func() time.Time
	DesktopDirFn      func() (string, error)
	UserHomeDirFn     func() (string, error)
	CwdFn             func() (string, error)
	TempDirFn         func() string
}

type Result struct {
	Path          string
	FilesIncluded []string
	TruncatedLogs []string
	Warnings      []string
	BytesWritten  int64
}

type bundleEntry struct {
	name string
	data []byte
}

var (
	replaceFileFn       = fsutil.ReplaceFile
	bundleSecretEnvVars = []string{"AGENT_ONBOARD_API_KEY", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"}
)

// Create builds a strictly allowlisted, redacted diagnostic zip archive.
func Create(opts Options) (Result, error) {
	now := time.Now()
	if opts.NowFn != nil {
		now = opts.NowFn()
	}
	masker := newBundlePathMasker(opts)
	secrets := collectBundleSecrets(opts.Secrets)
	transform := func(s string) string {
		if masker != nil {
			return masker.Mask(s)
		}
		return s
	}

	var entries []bundleEntry
	var truncatedLogs, warnings []string
	usedBytes := 0
	budget := maxTotalBytes - readmeReserveBytes

	if opts.Report != nil {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(opts.Report); err != nil {
			warnings = append(warnings, i18n.Tf("序列化 doctor.json 失败，已跳过：%s", "Failed to serialize doctor.json (skipped): %s", scrubText(err.Error(), masker, secrets)))
		} else if scrubbed, _, err := redact.ScrubJSONWithTransform(buf.Bytes(), true, transform, secrets...); err != nil {
			warnings = append(warnings, i18n.Tf("脱敏 doctor.json 失败，已跳过：%s", "Failed to redact doctor.json (skipped): %s", scrubText(err.Error(), masker, secrets)))
		} else if len(scrubbed) <= budget-usedBytes {
			entries = append(entries, bundleEntry{name: "doctor.json", data: scrubbed})
			usedBytes += len(scrubbed)
		}
	}

	if appHome := strings.TrimSpace(opts.AppHome); appHome != "" {
		cleanHome := filepath.Clean(appHome)
		if info, err := os.Stat(cleanHome); err == nil && info.IsDir() {
			if data, warn, ok := readAndScrubState(filepath.Join(cleanHome, "state.json"), budget-usedBytes, masker, transform, secrets); ok {
				entries = append(entries, bundleEntry{name: "state.json", data: data})
				usedBytes += len(data)
				if warn != "" {
					warnings = append(warnings, warn)
				}
			} else if warn != "" {
				warnings = append(warnings, warn)
			}
			logEntries, logTrunc, logWarns := collectLogs(filepath.Join(cleanHome, "logs"), budget-usedBytes, masker, transform, secrets, opts.ExtraDeniedFiles, opts.ExtraExcludedDirs)
			for _, e := range logEntries {
				entries = append(entries, e)
				usedBytes += len(e.data)
			}
			truncatedLogs = append(truncatedLogs, logTrunc...)
			warnings = append(warnings, logWarns...)
		}
	}

	included := make([]string, 0, len(entries)+1)
	included = append(included, "README.txt")
	for _, e := range entries {
		included = append(included, e.name)
	}
	readme := buildReadme(now, opts.Version, included, truncatedLogs)
	if rem := maxTotalBytes - usedBytes; len(readme) > rem {
		cut := max(rem, 0)
		for cut > 0 && !utf8.RuneStart(readme[cut]) {
			cut--
		}
		readme = readme[:cut]
	}

	allEntries := append([]bundleEntry{{name: "README.txt", data: readme}}, entries...)
	defaultName := fmt.Sprintf("agent-onboard-diag-%s.zip", now.Format("20060102-150405"))

	if explicit := strings.TrimSpace(opts.OutputPath); explicit != "" {
		targetPath := filepath.Clean(explicit)
		if fi, err := os.Stat(targetPath); err == nil && fi.IsDir() {
			targetPath = filepath.Join(targetPath, defaultName)
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o700); err != nil {
			return Result{}, fmt.Errorf(i18n.T("创建诊断包输出目录失败：%w", "failed to create diagnostic bundle output directory: %w"), err)
		}
		written, err := writeZipAtomic(targetPath, allEntries, now, opts.ExtraDeniedFiles, opts.ExtraExcludedDirs)
		if err != nil {
			return Result{}, fmt.Errorf(i18n.T("写入诊断包失败：%w", "failed to write diagnostic bundle: %w"), err)
		}
		return Result{Path: targetPath, FilesIncluded: included, TruncatedLogs: truncatedLogs, Warnings: warnings, BytesWritten: written}, nil
	}

	cands, candWarns := resolveOutputCandidates(opts, masker, secrets)
	warnings = append(warnings, candWarns...)
	var lastErr error
	for _, c := range cands {
		if c.mustPreExist {
			if fi, err := os.Stat(c.dir); err != nil || !fi.IsDir() {
				if err == nil {
					err = errors.New(i18n.T("目标路径不是目录", "target path is not a directory"))
				}
				warnings = append(warnings, i18n.Tf("无法写入%s（%s），已自动尝试其他输出目录", "Unable to write to %s (%s); trying another output directory", c.label, scrubText(err.Error(), masker, secrets)))
				lastErr = err
				continue
			}
		} else if err := os.MkdirAll(c.dir, 0o700); err != nil {
			warnings = append(warnings, i18n.Tf("无法写入%s（%s），已自动尝试其他输出目录", "Unable to write to %s (%s); trying another output directory", c.label, scrubText(err.Error(), masker, secrets)))
			lastErr = err
			continue
		}
		targetPath := filepath.Join(c.dir, defaultName)
		written, err := writeZipAtomic(targetPath, allEntries, now, opts.ExtraDeniedFiles, opts.ExtraExcludedDirs)
		if err == nil {
			return Result{Path: targetPath, FilesIncluded: included, TruncatedLogs: truncatedLogs, Warnings: warnings, BytesWritten: written}, nil
		}
		warnings = append(warnings, i18n.Tf("无法写入%s（%s），已自动尝试其他输出目录", "Unable to write to %s (%s); trying another output directory", c.label, scrubText(err.Error(), masker, secrets)))
		lastErr = err
	}
	return Result{}, fmt.Errorf(i18n.T("所有候选目录均无法写入诊断包：%w", "failed to write diagnostic bundle to any candidate directory: %w"), lastErr)
}

func readAndScrubState(statePath string, budget int, masker *redact.PathMasker, transform func(string) string, secrets []string) ([]byte, string, bool) {
	info, err := os.Lstat(statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", false
		}
		return nil, i18n.Tf("读取 state.json 失败，已跳过：%s", "Failed to read state.json (skipped): %s", scrubText(err.Error(), masker, secrets)), false
	}
	if !info.Mode().IsRegular() || info.Size() > maxStateBytes {
		return nil, i18n.T("state.json 不是普通文件或超出体积上限，已跳过", "state.json is not a regular file or exceeds the size limit (skipped)"), false
	}
	raw, err := os.ReadFile(statePath)
	if err != nil || len(raw) > maxStateBytes {
		return nil, i18n.T("读取 state.json 失败或超出体积上限，已跳过", "Failed to read state.json or it exceeds the size limit (skipped)"), false
	}
	scrubbed, isJSON, err := redact.ScrubJSONWithTransform(raw, true, transform, secrets...)
	warn := ""
	if err != nil || !isJSON {
		scrubbed = []byte(scrubText(string(raw), masker, secrets))
		warn = i18n.T("state.json 不是有效 JSON，已按纯文本脱敏后打包", "state.json is not valid JSON; packed after plain-text redaction")
	}
	if len(scrubbed) > budget || len(scrubbed) > maxStateBytes {
		return nil, i18n.T("state.json 超出诊断包容量上限，已跳过", "state.json exceeds the diagnostic bundle size budget (skipped)"), false
	}
	return scrubbed, warn, true
}

func collectLogs(logsDir string, budget int, masker *redact.PathMasker, transform func(string) string, secrets, extraDenied, extraDirs []string) ([]bundleEntry, []string, []string) {
	dirEntries, err := os.ReadDir(logsDir)
	if err != nil {
		return nil, nil, nil
	}
	type cand struct {
		name string
		path string
		info os.FileInfo
	}
	var cands []cand
	for _, de := range dirEntries {
		name := de.Name()
		if !strings.HasPrefix(name, "run-") || !strings.HasSuffix(name, ".jsonl") || isDeniedEntry(name, extraDenied, extraDirs) {
			continue
		}
		p := filepath.Join(logsDir, name)
		if info, err := os.Lstat(p); err == nil && info.Mode().IsRegular() {
			cands = append(cands, cand{name: name, path: p, info: info})
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if !cands[i].info.ModTime().Equal(cands[j].info.ModTime()) {
			return cands[i].info.ModTime().After(cands[j].info.ModTime())
		}
		return cands[i].name > cands[j].name
	})
	if len(cands) > maxLogFiles {
		cands = cands[:maxLogFiles]
	}

	var out []bundleEntry
	var truncated, warnings []string
	for _, c := range cands {
		if budget <= 0 {
			break
		}
		data, isTrunc, err := readAndScrubLog(c.path, c.info.Size(), min(maxLogFileBytes, budget), transform, secrets)
		if err != nil {
			warnings = append(warnings, i18n.Tf("读取日志 %s 失败，已跳过：%s", "Failed to read log %s (skipped): %s", c.name, scrubText(err.Error(), masker, secrets)))
			continue
		}
		entryName := path.Join("logs", c.name)
		out = append(out, bundleEntry{name: entryName, data: data})
		budget -= len(data)
		if isTrunc {
			truncated = append(truncated, entryName)
		}
	}
	return out, truncated, warnings
}

func readAndScrubLog(fullPath string, size int64, maxBytes int, transform func(string) string, secrets []string) ([]byte, bool, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	truncated := size > int64(maxBytes)
	var raw []byte
	if truncated {
		offset := max(size-int64(maxBytes)-1, 0)
		buf := make([]byte, size-offset)
		n, rErr := f.ReadAt(buf, offset)
		if rErr != nil && !errors.Is(rErr, io.EOF) {
			return nil, false, rErr
		}
		buf = buf[:n]
		if offset > 0 {
			if idx := bytes.IndexByte(buf, '\n'); idx >= 0 {
				buf = buf[idx+1:]
			} else {
				buf = nil
			}
		}
		raw = buf
	} else if raw, err = io.ReadAll(io.LimitReader(f, int64(maxBytes)+1)); err != nil {
		return nil, false, err
	}

	var lines [][]byte
	total := 0
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			outLine := append(redact.ScrubJSONLLine(trimmed, transform, secrets...), '\n')
			lines = append(lines, outLine)
			total += len(outLine)
		}
	}
	for total > maxBytes && len(lines) > 0 {
		total -= len(lines[0])
		lines = lines[1:]
		truncated = true
	}
	return bytes.Join(lines, nil), truncated, nil
}

func isDeniedEntry(entryName string, extraDenied, extraDirs []string) bool {
	norm := strings.ReplaceAll(strings.TrimSpace(entryName), "\\", "/")
	if norm == "" || strings.HasPrefix(norm, "/") {
		return true
	}
	excluded := map[string]struct{}{"..": {}, "backup-agent-onboard": {}, "backups": {}, "profiles": {}}
	for _, d := range extraDirs {
		if clean := strings.ToLower(strings.TrimSpace(d)); clean != "" {
			excluded[clean] = struct{}{}
		}
	}
	for _, seg := range strings.Split(norm, "/") {
		if _, bad := excluded[strings.ToLower(seg)]; bad {
			return true
		}
	}
	base := strings.ToLower(path.Base(norm))
	switch base {
	case "auth.json", "config.toml", "settings.json", "settings.local.json", ".claude.json", ".credentials.json",
		".env", "oauth_creds.json", "google_accounts.json":
		return true
	}
	for _, f := range extraDenied {
		if clean := strings.ToLower(strings.TrimSpace(path.Base(strings.ReplaceAll(f, "\\", "/")))); clean != "" && base == clean {
			return true
		}
	}
	return strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key")
}

type outputCandidate struct {
	label        string
	dir          string
	mustPreExist bool
}

func resolveOutputCandidates(opts Options, masker *redact.PathMasker, secrets []string) ([]outputCandidate, []string) {
	var cands []outputCandidate
	var warnings []string
	seen := map[string]struct{}{}
	add := func(label, dir string, mustPreExist bool) {
		if dir = strings.TrimSpace(dir); dir == "" {
			return
		}
		clean := filepath.Clean(dir)
		key := clean
		if runtime.GOOS == "windows" {
			key = strings.ToLower(clean)
		}
		if _, dup := seen[key]; !dup {
			seen[key] = struct{}{}
			cands = append(cands, outputCandidate{label: label, dir: clean, mustPreExist: mustPreExist})
		}
	}
	desktopFn := opts.DesktopDirFn
	if desktopFn == nil {
		desktopFn = DefaultDesktopDir
	}
	if dir, err := desktopFn(); err == nil && strings.TrimSpace(dir) != "" {
		add(i18n.T("桌面目录", "Desktop directory"), dir, true)
	} else if err != nil {
		warnings = append(warnings, i18n.Tf("无法获取桌面目录（%s），将尝试其他输出位置", "Unable to locate Desktop directory (%s); trying another output location", scrubText(err.Error(), masker, secrets)))
	}
	homeFn := opts.UserHomeDirFn
	if homeFn == nil && opts.DesktopDirFn == nil {
		homeFn = os.UserHomeDir
	}
	if homeFn != nil {
		if h, err := homeFn(); err == nil && strings.TrimSpace(h) != "" {
			add(i18n.T("用户桌面目录", "user Desktop directory"), filepath.Join(h, "Desktop"), true)
		}
	}
	cwdFn := opts.CwdFn
	if cwdFn == nil {
		cwdFn = os.Getwd
	}
	if dir, err := cwdFn(); err == nil {
		add(i18n.T("当前工作目录", "current working directory"), dir, false)
	}
	tempFn := opts.TempDirFn
	if tempFn == nil {
		tempFn = os.TempDir
	}
	add(i18n.T("临时目录", "temp directory"), tempFn(), false)
	return cands, warnings
}

func writeZipAtomic(targetPath string, entries []bundleEntry, modTime time.Time, extraDenied, extraDirs []string) (int64, error) {
	f, err := os.CreateTemp(filepath.Dir(targetPath), filepath.Base(targetPath)+".*.part")
	if err != nil {
		return 0, err
	}
	partPath := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = fsutil.RemoveAllWithRetry(partPath)
		}
	}()

	zw := zip.NewWriter(f)
	for _, e := range entries {
		if isDeniedEntry(e.name, extraDenied, extraDirs) {
			_ = zw.Close()
			_ = f.Close()
			return 0, fmt.Errorf(i18n.T("拒绝将敏感文件写入诊断包：%s", "refused to write sensitive file into diagnostic bundle: %s"), e.name)
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: e.name, Method: zip.Deflate, Modified: modTime.UTC()})
		if err != nil {
			_ = zw.Close()
			_ = f.Close()
			return 0, err
		}
		if _, err := w.Write(e.data); err != nil {
			_ = zw.Close()
			_ = f.Close()
			return 0, err
		}
	}
	if err := zw.Close(); err != nil {
		_ = f.Close()
		return 0, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return 0, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return 0, err
	}
	size := info.Size()
	if err := f.Close(); err != nil {
		return 0, err
	}
	if err := replaceFileFn(partPath, targetPath); err != nil {
		return 0, err
	}
	cleanup = false
	return size, nil
}

func collectBundleSecrets(explicit []string) []string {
	out := make([]string, 0, len(explicit)+len(bundleSecretEnvVars))
	for _, s := range explicit {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	for _, envKey := range bundleSecretEnvVars {
		if v := strings.TrimSpace(os.Getenv(envKey)); len(v) >= 6 {
			out = append(out, v)
		}
	}
	return out
}

func scrubText(s string, masker *redact.PathMasker, secrets []string) string {
	out := ui.ScrubLogText(s, secrets...)
	if masker != nil {
		return masker.Mask(out)
	}
	return out
}

func newBundlePathMasker(opts Options) *redact.PathMasker {
	tempDir := os.TempDir()
	if opts.TempDirFn != nil {
		tempDir = opts.TempDirFn()
	}
	userHome := ""
	if opts.UserHomeDirFn != nil {
		userHome, _ = opts.UserHomeDirFn()
	} else {
		userHome, _ = os.UserHomeDir()
	}
	agentHomes := append([]string{}, opts.AgentHomes...)
	if strings.TrimSpace(opts.CodexHome) != "" {
		agentHomes = append(agentHomes, opts.CodexHome)
	}
	var extraRules []redact.PathRule
	addShort := func(rawPath, placeholder string) {
		if alias := shortPathAlias(rawPath); alias != "" {
			extraRules = append(extraRules, redact.PathRule{Path: alias, Placeholder: placeholder})
		}
	}
	addShort(userHome, redact.PlaceholderHome)
	addShort(opts.AppHome, redact.PlaceholderAppHome)
	addShort(tempDir, redact.PlaceholderTemp)
	return redact.NewPathMasker(redact.PathMaskerOptions{
		UserHome:      userHome,
		AppHome:       opts.AppHome,
		TempDir:       tempDir,
		LocalAppData:  os.Getenv("LOCALAPPDATA"),
		AppData:       os.Getenv("APPDATA"),
		AgentHomes:    agentHomes,
		ExtraRules:    extraRules,
		CaseSensitive: runtime.GOOS != "windows",
	})
}

func buildReadme(now time.Time, version string, filesIncluded, truncatedLogs []string) []byte {
	ver := strings.TrimSpace(version)
	if ver == "" {
		ver = "unknown"
	}
	var b strings.Builder
	b.WriteString(i18n.T(
		"agent-onboard 诊断信息包\n========================\n\n",
		"agent-onboard Diagnostic Bundle\n===============================\n\n",
	))
	b.WriteString(i18n.Tf(
		"生成时间 (UTC): %s\n工具版本: %s\n\n包含文件:\n",
		"Generated (UTC): %s\nTool Version: %s\n\nIncluded Files:\n",
		now.UTC().Format(time.RFC3339), ver,
	))
	for _, f := range filesIncluded {
		fmt.Fprintf(&b, "  - %s\n", f)
	}
	if len(truncatedLogs) > 0 {
		b.WriteString(i18n.T("\n已按 1 MiB 尾部截断的日志:\n", "\nLogs truncated to last 1 MiB:\n"))
		for _, f := range truncatedLogs {
			fmt.Fprintf(&b, "  - %s\n", f)
		}
	}
	b.WriteString(i18n.T(
		"\n隐私说明: 本压缩包采用白名单采集，绝不包含配置文件与私钥，所有已识别密钥与本机主目录前缀均已脱敏。\n",
		"\nPrivacy Note: This archive uses strict allowlist collection, excludes config files and private keys, and redacts detected secrets and local home path prefixes.\n",
	))
	return []byte(b.String())
}
