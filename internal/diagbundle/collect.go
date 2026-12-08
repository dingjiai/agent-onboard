package diagbundle

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/redact"
)

// lstatFn is a package-internal hook so unit tests can deterministically verify
// symlink and ModeIrregular reparse-point rejection across all platforms.
var lstatFn = os.Lstat

// checkAppHomeSafe verifies that appHome is a real directory and neither a
// symlink nor an NTFS junction / irregular reparse point (DU-P0-3).
func checkAppHomeSafe(appHome string, masker *redact.PathMasker, secrets []string) (safe bool, warning string) {
	info, err := lstatFn(appHome)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, ""
		}
		return false, fmt.Sprintf("读取应用数据目录元数据失败，已跳过：%s", scrubBundleText(err.Error(), masker, secrets))
	}
	if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return false, "检测到应用数据目录为符号链接或重解析点，出于安全考虑已跳过"
	}
	if !info.IsDir() {
		return false, "应用数据目录不是有效目录，已跳过"
	}
	if filepath.IsAbs(appHome) {
		if err := fsutil.CheckNoSymlinkAncestors(appHome, appHome); err != nil {
			return false, "检测到应用数据目录为符号链接或重解析点，出于安全考虑已跳过"
		}
	}
	return true, ""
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

func readAndScrubStateFile(appHome, statePath string, remainingBudget int, masker *redact.PathMasker, secrets []string) ([]byte, string, bool) {
	linfo, err := lstatFn(statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", false
		}
		return nil, fmt.Sprintf("读取 state.json 元数据失败，已跳过：%s", scrubBundleText(err.Error(), masker, secrets)), false
	}
	if linfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return nil, "检测到 state.json 为符号链接，出于安全考虑已跳过", false
	}
	if filepath.IsAbs(appHome) {
		if err := fsutil.CheckNoSymlinkAncestors(statePath, appHome); err != nil {
			return nil, "检测到 state.json 路径包含符号链接，出于安全考虑已跳过", false
		}
	}
	if !linfo.Mode().IsRegular() {
		return nil, "state.json 不是普通文件，已跳过", false
	}
	if linfo.Size() > maxStateBytes {
		return nil, "state.json 超过 256 KiB 上限，已跳过", false
	}

	f, err := os.Open(statePath)
	if err != nil {
		return nil, fmt.Sprintf("打开 state.json 失败，已跳过：%s", scrubBundleText(err.Error(), masker, secrets)), false
	}
	defer f.Close()

	finfo, err := f.Stat()
	if err != nil || !os.SameFile(linfo, finfo) {
		return nil, "state.json 在读取期间发生变化，出于安全考虑已跳过", false
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxStateBytes+1))
	if err != nil {
		return nil, fmt.Sprintf("读取 state.json 失败，已跳过：%s", scrubBundleText(err.Error(), masker, secrets)), false
	}
	if len(raw) > maxStateBytes {
		return nil, "state.json 超过 256 KiB 上限，已跳过", false
	}

	scrubbed, isJSON, err := redact.ScrubJSONWithTransform(raw, true, bundleStringTransform(masker), secrets...)
	warn := ""
	if err != nil || !isJSON {
		scrubbed = []byte(scrubBundleText(string(raw), masker, secrets))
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

func collectLogEntries(appHome, logsDir string, remainingBudget int, masker *redact.PathMasker, secrets, extraDeniedFiles, extraExcludedDirs []string) ([]bundleEntry, []string, []string) {
	var (
		out       []bundleEntry
		truncated []string
		warnings  []string
	)
	dirInfo, err := lstatFn(logsDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			warnings = append(warnings, fmt.Sprintf("读取日志目录失败，已跳过：%s", scrubBundleText(err.Error(), masker, secrets)))
		}
		return nil, nil, warnings
	}
	if dirInfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		warnings = append(warnings, "检测到日志目录为符号链接，出于安全考虑已跳过")
		return nil, nil, warnings
	}
	if filepath.IsAbs(appHome) {
		if err := fsutil.CheckNoSymlinkAncestors(logsDir, appHome); err != nil {
			warnings = append(warnings, "检测到日志目录路径包含符号链接，出于安全考虑已跳过")
			return nil, nil, warnings
		}
	}
	if !dirInfo.IsDir() {
		return nil, nil, nil
	}

	dirEntries, err := os.ReadDir(logsDir)
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("列出日志目录失败，已跳过：%s", scrubBundleText(err.Error(), masker, secrets)))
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
			warnings = append(warnings, fmt.Sprintf("读取日志 %s 元数据失败，已跳过：%s", name, scrubBundleText(err.Error(), masker, secrets)))
			continue
		}
		if linfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			warnings = append(warnings, fmt.Sprintf("检测到符号链接日志 %s，出于安全考虑已跳过", name))
			continue
		}
		if filepath.IsAbs(appHome) {
			if err := fsutil.CheckNoSymlinkAncestors(fullPath, appHome); err != nil {
				warnings = append(warnings, fmt.Sprintf("检测到符号链接日志 %s，出于安全考虑已跳过", name))
				continue
			}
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
			warnings = append(warnings, fmt.Sprintf("读取日志 %s 失败，已跳过：%s", cand.name, scrubBundleText(err.Error(), masker, secrets)))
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

func readAndScrubLogFile(fullPath string, linfo os.FileInfo, maxBytes int, masker *redact.PathMasker, secrets []string) ([]byte, bool, error) {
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
		outLine := redact.ScrubJSONLLine(trimmed, bundleStringTransform(masker), secrets...)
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
