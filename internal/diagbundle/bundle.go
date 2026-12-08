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
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	maxLogFiles        = 5
	maxLogFileBytes    = 1 << 20   // 1 MiB per log file (tail complete lines preserved)
	maxStateBytes      = 256 << 10 // 256 KiB for state.json
	maxTotalBytes      = 8 << 20   // 8 MiB total uncompressed across all zip entries
	readmeReserveBytes = 16 << 10  // reserved budget for README.txt manifest
)

// replaceFileFn and lstatFn are package-internal hooks so unit tests can
// deterministically verify .part cleanup and symlink rejection on all platforms.
var (
	replaceFileFn = state.ReplaceFile
	lstatFn       = os.Lstat
)

// Options configures diagnostic bundle creation.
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

// Result describes the created diagnostic zip archive.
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

type outputCandidate struct {
	label        string
	dir          string
	mustPreExist bool
	isDesktop    bool
}

type pathRule struct {
	prefix      string
	placeholder string
	priority    int
	re          *regexp.Regexp
}

type pathMasker struct {
	rules []pathRule
}

// Create builds a strictly allowlisted, redacted diagnostic zip archive.
//
// When opts.OutputPath is non-empty, Create writes strictly to that target path (or
// appends the default filename if opts.OutputPath is an existing directory) without
// silently falling back elsewhere. When opts.OutputPath is empty, Create attempts
// writable candidate directories in order: Known Desktop -> UserProfile Desktop ->
// CWD -> TempDir, recording a clear Chinese warning if Desktop is blocked (for example
// by Windows Defender Controlled Folder Access).
func Create(opts Options) (Result, error) {
	now := time.Now()
	if opts.NowFn != nil {
		now = opts.NowFn()
	}

	masker := newPathMasker(opts)

	var (
		entries       []bundleEntry
		truncatedLogs []string
		warnings      []string
		usedBytes     int
	)
	contentBudget := maxTotalBytes - readmeReserveBytes

	// 1. doctor.json (from opts.Report if provided)
	if opts.Report != nil {
		rawReport, err := marshalJSONNoEscape(opts.Report, false)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("序列化 doctor.json 失败，已跳过：%v", err))
		} else {
			scrubbed, _, err := scrubJSONBytes(rawReport, masker, opts.Secrets)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("脱敏 doctor.json 失败，已跳过：%v", err))
			} else if len(scrubbed) > contentBudget-usedBytes {
				warnings = append(warnings, "doctor.json 超过诊断包总容量上限，已跳过")
			} else {
				entries = append(entries, bundleEntry{name: "doctor.json", data: scrubbed})
				usedBytes += len(scrubbed)
			}
		}
	}

	// 2. state.json (from AppHome/state.json if present, <= 256 KiB, non-symlink)
	if appHome := strings.TrimSpace(opts.AppHome); appHome != "" {
		statePath := filepath.Join(appHome, "state.json")
		if data, warn, ok := readAndScrubStateFile(statePath, contentBudget-usedBytes, masker, opts.Secrets); ok {
			entries = append(entries, bundleEntry{name: "state.json", data: data})
			usedBytes += len(data)
			if warn != "" {
				warnings = append(warnings, warn)
			}
		} else if warn != "" {
			warnings = append(warnings, warn)
		}

		// 3. Up to 5 newest logs/run-*.jsonl files (non-symlink, <= 1 MiB tail each)
		logEntries, logTruncated, logWarnings := collectLogEntries(
			filepath.Join(appHome, "logs"),
			contentBudget-usedBytes,
			masker,
			opts.Secrets,
			opts.ExtraDeniedFiles,
			opts.ExtraExcludedDirs,
		)
		for _, e := range logEntries {
			entries = append(entries, e)
			usedBytes += len(e.data)
		}
		truncatedLogs = append(truncatedLogs, logTruncated...)
		warnings = append(warnings, logWarnings...)
	}

	// 4. README.txt manifest (prepended first)
	includedNames := make([]string, 0, len(entries)+1)
	includedNames = append(includedNames, "README.txt")
	for _, e := range entries {
		includedNames = append(includedNames, e.name)
	}
	readmeData := buildReadme(now, opts.Version, includedNames, truncatedLogs)
	if len(readmeData) > maxTotalBytes-usedBytes {
		readmeData = readmeData[:maxTotalBytes-usedBytes]
	}
	allEntries := make([]bundleEntry, 0, len(entries)+1)
	allEntries = append(allEntries, bundleEntry{name: "README.txt", data: readmeData})
	allEntries = append(allEntries, entries...)

	defaultFilename := fmt.Sprintf("agent-onboard-diag-%s.zip", now.Format("20060102-150405"))

	// Explicit --bundle-out path: strictly write there without silent fallback.
	if explicit := strings.TrimSpace(opts.OutputPath); explicit != "" {
		targetPath := filepath.Clean(explicit)
		if info, err := os.Stat(targetPath); err == nil && info.IsDir() {
			targetPath = filepath.Join(targetPath, defaultFilename)
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o700); err != nil {
			return Result{}, fmt.Errorf("创建诊断包输出目录失败：%w", err)
		}
		written, err := writeZipAtomic(targetPath, allEntries, now, opts.ExtraDeniedFiles, opts.ExtraExcludedDirs)
		if err != nil {
			return Result{}, fmt.Errorf("写入诊断包失败：%w", err)
		}
		return Result{
			Path:          targetPath,
			FilesIncluded: includedNames,
			TruncatedLogs: truncatedLogs,
			Warnings:      warnings,
			BytesWritten:  written,
		}, nil
	}

	// Automatic output path with Desktop -> UserProfile Desktop -> CWD -> TempDir fallback.
	candidates, candWarnings := resolveOutputCandidates(opts)
	warnings = append(warnings, candWarnings...)
	if len(candidates) == 0 {
		return Result{}, errors.New("无法定位任何可用的诊断包输出目录")
	}

	var lastErr error
	for _, cand := range candidates {
		if cand.mustPreExist {
			info, err := os.Stat(cand.dir)
			if err != nil || !info.IsDir() {
				if err == nil {
					err = errors.New("目标路径不是目录")
				}
				warnings = append(warnings, formatFallbackWarning(cand, err))
				lastErr = err
				continue
			}
		} else {
			if err := os.MkdirAll(cand.dir, 0o700); err != nil {
				warnings = append(warnings, formatFallbackWarning(cand, err))
				lastErr = err
				continue
			}
		}

		targetPath := filepath.Join(cand.dir, defaultFilename)
		written, err := writeZipAtomic(targetPath, allEntries, now, opts.ExtraDeniedFiles, opts.ExtraExcludedDirs)
		if err == nil {
			return Result{
				Path:          targetPath,
				FilesIncluded: includedNames,
				TruncatedLogs: truncatedLogs,
				Warnings:      warnings,
				BytesWritten:  written,
			}, nil
		}
		warnings = append(warnings, formatFallbackWarning(cand, err))
		lastErr = err
	}

	return Result{}, fmt.Errorf("所有候选目录均无法写入诊断包：%w", lastErr)
}

func formatFallbackWarning(cand outputCandidate, err error) string {
	errMsg := ui.ScrubLogText(err.Error())
	if cand.isDesktop {
		return fmt.Sprintf("无法写入%s（可能受 Windows Defender 文件夹保护或权限限制：%s），已自动尝试其他输出目录", cand.label, errMsg)
	}
	return fmt.Sprintf("无法写入%s（%s），已自动尝试其他输出目录", cand.label, errMsg)
}

func resolveOutputCandidates(opts Options) ([]outputCandidate, []string) {
	var (
		cands    []outputCandidate
		warnings []string
		seen     = make(map[string]struct{})
	)
	addCand := func(label, dir string, mustPreExist, isDesktop bool) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		clean := filepath.Clean(dir)
		key := clean
		if runtime.GOOS == "windows" {
			key = strings.ToLower(clean)
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		cands = append(cands, outputCandidate{
			label:        label,
			dir:          clean,
			mustPreExist: mustPreExist,
			isDesktop:    isDesktop,
		})
	}

	// 1. Known Desktop folder
	desktopFn := opts.DesktopDirFn
	if desktopFn == nil {
		desktopFn = defaultDesktopDir
	}
	if dir, err := desktopFn(); err == nil && strings.TrimSpace(dir) != "" {
		addCand("桌面目录", dir, true, true)
	} else if err != nil {
		warnings = append(warnings, fmt.Sprintf("无法获取桌面目录（%s），将尝试其他输出位置", ui.ScrubLogText(err.Error())))
	}

	// 2. %USERPROFILE%\Desktop (deduped).
	// When opts.DesktopDirFn is explicitly injected in tests without UserHomeDirFn,
	// skip querying the host OS user home so tests never spill onto the host Desktop.
	if opts.UserHomeDirFn != nil {
		if home, err := opts.UserHomeDirFn(); err == nil && strings.TrimSpace(home) != "" {
			addCand("用户桌面目录", filepath.Join(home, "Desktop"), true, true)
		}
	} else if opts.DesktopDirFn == nil {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			addCand("用户桌面目录", filepath.Join(home, "Desktop"), true, true)
		}
	}

	// 3. Current working directory
	cwdFn := opts.CwdFn
	if cwdFn == nil {
		cwdFn = os.Getwd
	}
	if dir, err := cwdFn(); err == nil && strings.TrimSpace(dir) != "" {
		addCand("当前工作目录", dir, false, false)
	}

	// 4. Temp directory
	tempFn := opts.TempDirFn
	if tempFn == nil {
		tempFn = os.TempDir
	}
	if dir := tempFn(); strings.TrimSpace(dir) != "" {
		addCand("临时目录", dir, false, false)
	}

	return cands, warnings
}

func isDeniedName(entryName string) bool {
	return isDeniedNameWithExtras(entryName, nil, nil)
}

func isDeniedNameWithExtras(entryName string, extraDeniedFiles, extraExcludedDirs []string) bool {
	norm := strings.ReplaceAll(strings.TrimSpace(entryName), "\\", "/")
	if norm == "" || strings.HasPrefix(norm, "/") {
		return true
	}
	excludedDirs := map[string]struct{}{
		"..":                   {},
		"backup-agent-onboard": {},
		"backups":              {},
	}
	for _, d := range extraExcludedDirs {
		if clean := strings.ToLower(strings.TrimSpace(d)); clean != "" {
			excludedDirs[clean] = struct{}{}
		}
	}
	parts := strings.Split(norm, "/")
	for _, seg := range parts {
		lower := strings.ToLower(seg)
		if _, blocked := excludedDirs[lower]; blocked {
			return true
		}
	}
	base := strings.ToLower(path.Base(norm))
	switch base {
	case "auth.json", "config.toml", "settings.json", "settings.local.json", ".claude.json", ".credentials.json":
		return true
	}
	for _, f := range extraDeniedFiles {
		if clean := strings.ToLower(strings.TrimSpace(path.Base(strings.ReplaceAll(f, "\\", "/")))); clean != "" && base == clean {
			return true
		}
	}
	if strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") {
		return true
	}
	return false
}

func readAndScrubStateFile(statePath string, remainingBudget int, masker *pathMasker, secrets []string) ([]byte, string, bool) {
	linfo, err := lstatFn(statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", false
		}
		return nil, fmt.Sprintf("读取 state.json 元数据失败，已跳过：%v", err), false
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, "检测到 state.json 为符号链接，出于安全考虑已跳过", false
	}
	if !linfo.Mode().IsRegular() {
		return nil, "state.json 不是普通文件，已跳过", false
	}
	if linfo.Size() > maxStateBytes {
		return nil, "state.json 超过 256 KiB 上限，已跳过", false
	}

	f, err := os.Open(statePath)
	if err != nil {
		return nil, fmt.Sprintf("打开 state.json 失败，已跳过：%v", err), false
	}
	defer f.Close()

	finfo, err := f.Stat()
	if err != nil || !os.SameFile(linfo, finfo) {
		return nil, "state.json 在读取期间发生变化，出于安全考虑已跳过", false
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxStateBytes+1))
	if err != nil {
		return nil, fmt.Sprintf("读取 state.json 失败，已跳过：%v", err), false
	}
	if len(raw) > maxStateBytes {
		return nil, "state.json 超过 256 KiB 上限，已跳过", false
	}

	scrubbed, isJSON, err := scrubJSONBytes(raw, masker, secrets)
	warn := ""
	if err != nil || !isJSON {
		scrubbed = []byte(scrubPlainText(string(raw), masker, secrets))
		warn = "state.json 不是有效 JSON，已按纯文本脱敏后打包"
	}
	if len(scrubbed) > maxStateBytes {
		return nil, "脱敏后的 state.json 超过 256 KiB 上限，已跳过", false
	}
	if len(scrubbed) > remainingBudget {
		return nil, "state.json 超过诊断包总容量上限，已跳过", false
	}
	return scrubbed, warn, true
}

type logCandidate struct {
	name    string
	path    string
	linfo   os.FileInfo
	modTime time.Time
}

func collectLogEntries(logsDir string, remainingBudget int, masker *pathMasker, secrets, extraDeniedFiles, extraExcludedDirs []string) ([]bundleEntry, []string, []string) {
	var (
		out       []bundleEntry
		truncated []string
		warnings  []string
	)
	dirInfo, err := lstatFn(logsDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			warnings = append(warnings, fmt.Sprintf("读取日志目录失败，已跳过：%v", err))
		}
		return nil, nil, warnings
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 {
		warnings = append(warnings, "检测到日志目录为符号链接，出于安全考虑已跳过")
		return nil, nil, warnings
	}
	if !dirInfo.IsDir() {
		return nil, nil, nil
	}

	dirEntries, err := os.ReadDir(logsDir)
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("列出日志目录失败，已跳过：%v", err))
		return nil, nil, warnings
	}

	var candidates []logCandidate
	for _, de := range dirEntries {
		name := de.Name()
		if !strings.HasPrefix(name, "run-") || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		if isDeniedNameWithExtras(name, extraDeniedFiles, extraExcludedDirs) {
			continue
		}
		fullPath := filepath.Join(logsDir, name)
		linfo, err := lstatFn(fullPath)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("读取日志 %s 元数据失败，已跳过：%v", name, err))
			continue
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			warnings = append(warnings, fmt.Sprintf("检测到符号链接日志 %s，出于安全考虑已跳过", name))
			continue
		}
		if !linfo.Mode().IsRegular() {
			warnings = append(warnings, fmt.Sprintf("日志文件 %s 不是普通文件，已跳过", name))
			continue
		}
		candidates = append(candidates, logCandidate{
			name:    name,
			path:    fullPath,
			linfo:   linfo,
			modTime: linfo.ModTime(),
		})
	}

	// Sort newest-first (ModTime desc, then filename desc for deterministic ties).
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].modTime.Equal(candidates[j].modTime) {
			return candidates[i].modTime.After(candidates[j].modTime)
		}
		return candidates[i].name > candidates[j].name
	})

	if len(candidates) > maxLogFiles {
		candidates = candidates[:maxLogFiles]
	}

	for _, cand := range candidates {
		if remainingBudget <= 0 {
			warnings = append(warnings, fmt.Sprintf("诊断包已达总容量上限，跳过日志 %s", cand.name))
			break
		}
		perFileCap := maxLogFileBytes
		if remainingBudget < perFileCap {
			perFileCap = remainingBudget
		}
		data, isTrunc, err := readAndScrubLogFile(cand.path, cand.linfo, perFileCap, masker, secrets)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("读取日志 %s 失败，已跳过：%v", cand.name, err))
			continue
		}
		entryName := path.Join("logs", cand.name)
		out = append(out, bundleEntry{name: entryName, data: data})
		remainingBudget -= len(data)
		if isTrunc {
			truncated = append(truncated, entryName)
		}
	}

	return out, truncated, warnings
}

func readAndScrubLogFile(fullPath string, linfo os.FileInfo, maxBytes int, masker *pathMasker, secrets []string) ([]byte, bool, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	finfo, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !os.SameFile(linfo, finfo) {
		return nil, false, errors.New("文件在读取期间发生变化")
	}

	size := finfo.Size()
	truncated := false
	var raw []byte

	if size > int64(maxBytes) {
		truncated = true
		readLen := int64(maxBytes) + 1
		offset := size - readLen
		if offset < 0 {
			offset = 0
			readLen = size
		}
		buf := make([]byte, readLen)
		n, readErr := f.ReadAt(buf, offset)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, false, readErr
		}
		buf = buf[:n]
		if offset > 0 {
			if len(buf) > 0 && buf[0] == '\n' {
				buf = buf[1:]
			} else if idx := bytes.IndexByte(buf, '\n'); idx >= 0 {
				buf = buf[idx+1:]
			} else {
				// Single line exceeded maxBytes; drop partial line safely.
				buf = nil
			}
		}
		raw = buf
	} else {
		var readErr error
		raw, readErr = io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
		if readErr != nil {
			return nil, false, readErr
		}
		if len(raw) > maxBytes {
			truncated = true
			raw = raw[len(raw)-maxBytes:]
			if idx := bytes.IndexByte(raw, '\n'); idx >= 0 {
				raw = raw[idx+1:]
			} else {
				raw = nil
			}
		}
	}

	rawLines := bytes.Split(raw, []byte("\n"))
	scrubbedLines := make([][]byte, 0, len(rawLines))
	totalLen := 0
	for _, line := range rawLines {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		outLine := scrubJSONLLine(trimmed, masker, secrets)
		if len(outLine) == 0 {
			continue
		}
		outLine = append(outLine, '\n')
		scrubbedLines = append(scrubbedLines, outLine)
		totalLen += len(outLine)
	}

	// If scrubbing grew the payload beyond maxBytes, drop oldest complete lines from the head.
	for totalLen > maxBytes && len(scrubbedLines) > 0 {
		totalLen -= len(scrubbedLines[0])
		scrubbedLines = scrubbedLines[1:]
		truncated = true
	}

	if len(scrubbedLines) == 0 && truncated {
		marker := []byte("{\"level\":\"warn\",\"msg\":\"[单行日志超过容量上限已截断]\"}\n")
		if len(marker) <= maxBytes {
			return marker, true, nil
		}
		return nil, true, nil
	}

	var out bytes.Buffer
	out.Grow(totalLen)
	for _, line := range scrubbedLines {
		out.Write(line)
	}
	return out.Bytes(), truncated, nil
}

func scrubJSONLLine(line []byte, masker *pathMasker, secrets []string) []byte {
	val, ok := decodeSingleJSON(line)
	if ok {
		scrubbed := scrubJSONValue(val, masker, secrets)
		if encoded, err := marshalJSONNoEscape(scrubbed, false); err == nil {
			return bytes.TrimRight(encoded, "\r\n")
		}
	}
	return []byte(scrubPlainText(string(line), masker, secrets))
}

func scrubJSONBytes(raw []byte, masker *pathMasker, secrets []string) ([]byte, bool, error) {
	val, ok := decodeSingleJSON(raw)
	if !ok {
		return nil, false, errors.New("invalid json")
	}
	scrubbed := scrubJSONValue(val, masker, secrets)
	encoded, err := marshalJSONNoEscape(scrubbed, true)
	if err != nil {
		return nil, true, err
	}
	return encoded, true, nil
}

func decodeSingleJSON(raw []byte) (any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, false
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, false
	}
	return val, true
}

func marshalJSONNoEscape(v any, indent bool) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func scrubJSONValue(v any, masker *pathMasker, secrets []string) any {
	switch tv := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, val := range tv {
			if isSensitiveJSONKey(k) {
				if val == nil {
					out[k] = nil
				} else if s, ok := val.(string); ok && s == "" {
					out[k] = ""
				} else {
					out[k] = "[已脱敏]"
				}
				continue
			}
			out[k] = scrubJSONValue(val, masker, secrets)
		}
		return out
	case []any:
		out := make([]any, len(tv))
		for i, elem := range tv {
			out[i] = scrubJSONValue(elem, masker, secrets)
		}
		return out
	case string:
		return scrubPlainText(tv, masker, secrets)
	default:
		return v
	}
}

func isSensitiveJSONKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" {
		return false
	}
	switch k {
	case "api_key", "apikey", "openai_api_key", "authorization", "x-api-key",
		"password", "passwd", "secret", "client_secret",
		"token", "access_token", "refresh_token", "auth_token", "id_token":
		return true
	}
	if strings.HasPrefix(k, "has_") || strings.HasPrefix(k, "is_") {
		return false
	}
	for _, suffix := range []string{"_api_key", "_secret", "_password", "_token"} {
		if strings.HasSuffix(k, suffix) {
			return true
		}
	}
	return false
}

func scrubPlainText(s string, masker *pathMasker, secrets []string) string {
	out := ui.ScrubLogText(s, secrets...)
	if masker != nil {
		out = masker.Mask(out)
	}
	return out
}

func newPathMasker(opts Options) *pathMasker {
	var rawRules []pathRule
	add := func(dir, placeholder string, priority int) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		clean := filepath.Clean(dir)
		clean = strings.TrimRight(clean, `\/`)
		if len(clean) < 3 {
			return
		}
		// Skip bare Windows drive roots like "C:".
		if len(clean) == 2 && clean[1] == ':' {
			return
		}
		variants := []string{clean}
		if slash := filepath.ToSlash(clean); slash != clean {
			variants = append(variants, slash)
		}
		for _, v := range variants {
			rawRules = append(rawRules, pathRule{
				prefix:      v,
				placeholder: placeholder,
				priority:    priority,
			})
		}
	}

	tempFn := opts.TempDirFn
	if tempFn == nil {
		tempFn = os.TempDir
	}
	add(tempFn(), "<TEMP>", 4)
	add(os.Getenv("TEMP"), "<TEMP>", 4)
	add(os.Getenv("TMP"), "<TEMP>", 4)

	add(os.Getenv("LOCALAPPDATA"), "<LOCALAPPDATA>", 3)
	add(os.Getenv("APPDATA"), "<APPDATA>", 2)

	if opts.UserHomeDirFn != nil {
		if home, err := opts.UserHomeDirFn(); err == nil {
			add(home, "<HOME>", 1)
		}
	} else {
		if home, err := os.UserHomeDir(); err == nil {
			add(home, "<HOME>", 1)
		}
	}
	add(os.Getenv("USERPROFILE"), "<HOME>", 1)
	add(os.Getenv("HOME"), "<HOME>", 1)

	// Include custom AgentHomes / CodexHome that reside outside standard user roots
	// (paths already inside <HOME>/<LOCALAPPDATA>/<APPDATA>/<TEMP> keep their standard prefix).
	isCoveredByBase := func(candidate string) bool {
		candNorm := filepath.ToSlash(candidate)
		if runtime.GOOS == "windows" {
			candNorm = strings.ToLower(candNorm)
		}
		for _, r := range rawRules {
			baseNorm := filepath.ToSlash(r.prefix)
			if runtime.GOOS == "windows" {
				baseNorm = strings.ToLower(baseNorm)
			}
			if candNorm == baseNorm || strings.HasPrefix(candNorm, baseNorm+"/") {
				return true
			}
		}
		return false
	}
	agentHomes := make([]string, 0, len(opts.AgentHomes)+1)
	if strings.TrimSpace(opts.CodexHome) != "" {
		agentHomes = append(agentHomes, opts.CodexHome)
	}
	agentHomes = append(agentHomes, opts.AgentHomes...)
	for _, ah := range agentHomes {
		trimmed := strings.TrimSpace(ah)
		if trimmed == "" {
			continue
		}
		clean := strings.TrimRight(filepath.Clean(trimmed), `\/`)
		if len(clean) < 3 || isCoveredByBase(clean) {
			continue
		}
		add(clean, "<AGENT_HOME>", 0)
	}

	// Sort longest-first; break ties by specificity priority (<TEMP> > <LOCALAPPDATA> > <APPDATA> > <HOME> > <AGENT_HOME>).
	sort.Slice(rawRules, func(i, j int) bool {
		if len(rawRules[i].prefix) != len(rawRules[j].prefix) {
			return len(rawRules[i].prefix) > len(rawRules[j].prefix)
		}
		if rawRules[i].priority != rawRules[j].priority {
			return rawRules[i].priority > rawRules[j].priority
		}
		return rawRules[i].prefix < rawRules[j].prefix
	})

	caseInsensitive := runtime.GOOS == "windows"
	seen := make(map[string]struct{}, len(rawRules))
	rules := make([]pathRule, 0, len(rawRules))
	for _, r := range rawRules {
		key := r.prefix
		if caseInsensitive {
			key = strings.ToLower(key)
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		pattern := regexp.QuoteMeta(r.prefix)
		if caseInsensitive {
			pattern = "(?i)" + pattern
		}
		compiled, err := regexp.Compile(pattern)
		if err != nil {
			continue
		}
		r.re = compiled
		rules = append(rules, r)
	}
	return &pathMasker{rules: rules}
}

func (m *pathMasker) Mask(s string) string {
	if m == nil || len(m.rules) == 0 || s == "" {
		return s
	}
	out := s
	for _, rule := range m.rules {
		locs := rule.re.FindAllStringIndex(out, -1)
		if len(locs) == 0 {
			continue
		}
		var b strings.Builder
		last := 0
		changed := false
		for _, loc := range locs {
			start, end := loc[0], loc[1]
			if !isPathBoundary(out, end) {
				continue
			}
			b.WriteString(out[last:start])
			b.WriteString(rule.placeholder)
			last = end
			changed = true
		}
		if changed {
			b.WriteString(out[last:])
			out = b.String()
		}
	}
	return out
}

func isPathBoundary(s string, idx int) bool {
	if idx >= len(s) {
		return true
	}
	r, size := utf8.DecodeRuneInString(s[idx:])
	if r == '\\' || r == '/' || unicode.IsSpace(r) {
		return true
	}
	if r == '.' {
		next := idx + size
		if next >= len(s) {
			return true
		}
		nr, _ := utf8.DecodeRuneInString(s[next:])
		return unicode.IsSpace(nr)
	}
	if r == '_' || r == '-' {
		return false
	}
	return unicode.IsPunct(r) || unicode.IsSymbol(r)
}

func buildReadme(now time.Time, version string, filesIncluded, truncatedLogs []string) []byte {
	ver := strings.TrimSpace(version)
	if ver == "" {
		ver = "unknown"
	}
	var b strings.Builder
	b.WriteString("agent-onboard 诊断信息包 (Diagnostic Bundle)\n")
	b.WriteString("==========================================\n\n")
	fmt.Fprintf(&b, "生成时间 (UTC): %s\n", now.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "工具版本: %s\n\n", ver)

	b.WriteString("包含文件:\n")
	for _, f := range filesIncluded {
		fmt.Fprintf(&b, "  - %s\n", f)
	}
	b.WriteString("\n")

	if len(truncatedLogs) > 0 {
		b.WriteString("已按 1 MiB 尾部截断的日志:\n")
		for _, f := range truncatedLogs {
			fmt.Fprintf(&b, "  - %s\n", f)
		}
		b.WriteString("\n")
	}

	b.WriteString("隐私与脱敏说明:\n")
	b.WriteString("  1. 本诊断包采用严格白名单，绝不包含 auth.json、config.toml、settings.json、.claude.json、私钥 (*.pem/*.key) 及配置备份 (backup-agent-onboard/*)。\n")
	b.WriteString("  2. API Key、Bearer/Basic 凭据、URL 账号密码及敏感字段均已替换为 [已脱敏]。\n")
	b.WriteString("  3. 本机用户目录路径前缀已替换为 <HOME>、<LOCALAPPDATA>、<APPDATA>、<TEMP>。\n")
	b.WriteString("  4. 分享给技术支持前，仍建议您快速浏览压缩包内容以确认符合隐私预期。\n")
	return []byte(b.String())
}

func writeZipAtomic(targetPath string, entries []bundleEntry, modTime time.Time, extraDeniedFiles, extraExcludedDirs []string) (int64, error) {
	partPath := targetPath + ".part"
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(partPath)
		}
	}()

	zw := zip.NewWriter(f)
	for _, e := range entries {
		if isDeniedNameWithExtras(e.name, extraDeniedFiles, extraExcludedDirs) {
			_ = zw.Close()
			_ = f.Close()
			return 0, fmt.Errorf("拒绝将敏感文件写入诊断包：%s", e.name)
		}
		hdr := &zip.FileHeader{
			Name:     e.name,
			Method:   zip.Deflate,
			Modified: modTime.UTC(),
		}
		w, err := zw.CreateHeader(hdr)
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
