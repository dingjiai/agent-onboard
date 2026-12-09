package detect

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
)

// EnvOrigExe carries the original executable path when a zip-preview launcher
// copies itself to os.TempDir() before spawning a detached GUI worker.
const EnvOrigExe = "AGENT_ONBOARD_ORIG_EXE"

var (
	origExeMu       sync.RWMutex
	capturedOrigExe string
)

// CaptureOrigExeFromEnv snapshots AGENT_ONBOARD_ORIG_EXE into process memory and
// unsets it from the environment so unrelated child processes do not inherit it.
func CaptureOrigExeFromEnv() string {
	val := strings.TrimSpace(os.Getenv(EnvOrigExe))
	if val != "" {
		origExeMu.Lock()
		capturedOrigExe = val
		origExeMu.Unlock()
		_ = os.Unsetenv(EnvOrigExe)
	}
	return val
}

func currentOrigExe() string {
	origExeMu.RLock()
	val := capturedOrigExe
	origExeMu.RUnlock()
	if val != "" {
		return val
	}
	return strings.TrimSpace(os.Getenv(EnvOrigExe))
}

type ZipPreviewInfo struct {
	Detected bool   `json:"detected"`
	Archiver string `json:"archiver,omitempty"`
	ExePath  string `json:"exe_path,omitempty"`
}

const windowsLocalTempAnchor = "/appdata/local/temp/"

var (
	reExplorerZipDir     = regexp.MustCompile(`^temp[0-9]+_.*\.(?:zip|7z|rar|tar|tgz|tbz2|txz|gz|bz2|xz)`)
	reExplorerGUIDDir    = regexp.MustCompile(`^\{?[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}\}?$`)
	reArchiveSegmentExt  = regexp.MustCompile(`\.(?:zip|7z|rar|tar|tgz|tbz2|txz|gz|bz2|xz)$`)
	reMSIXPackageTempDir = regexp.MustCompile(`/appdata/local/packages/[^/]+/(?:ac/temp|tempstate)/`)
	reSevenZipDir        = regexp.MustCompile(`^7z[oe]`)
	reBandizipDir        = regexp.MustCompile(`^bz([0-9a-f]{3,}(\.tmp)?|(tmp|temp|_tmp|-tmp).*)$`)
)

func DefaultTempRoots() []string { return []string{os.TempDir(), os.Getenv("TEMP"), os.Getenv("TMP")} }

func DetectZipPreviewLaunch(exePath string, tempRoots ...string) ZipPreviewInfo {
	if info := detectZipPreviewPath(exePath, tempRoots...); info.Detected {
		return info
	}
	if origExe := currentOrigExe(); origExe != "" {
		if curExe, err := os.Executable(); err == nil && strings.TrimSpace(curExe) != "" && fsutil.SamePath(exePath, curExe) {
			if info := detectZipPreviewPath(origExe, tempRoots...); info.Detected {
				return info
			}
		}
	}
	return ZipPreviewInfo{}
}

func detectZipPreviewPath(exePath string, tempRoots ...string) ZipPreviewInfo {
	trimmed := strings.TrimSpace(exePath)
	if trimmed == "" {
		return ZipPreviewInfo{}
	}
	displayPath := trimmed
	if eval, err := filepath.EvalSymlinks(trimmed); err == nil && strings.TrimSpace(eval) != "" {
		displayPath = eval
	}

	normLower := func(p string) string {
		s := fsutil.NormalizePath(strings.Trim(strings.TrimSpace(p), `"'`))
		return strings.ToLower(strings.ReplaceAll(s, `\`, "/"))
	}

	var roots []string
	for _, r := range tempRoots {
		if strings.TrimSpace(r) == "" {
			continue
		}
		if eval, err := filepath.EvalSymlinks(r); err == nil {
			roots = append(roots, strings.TrimRight(normLower(eval), "/")+"/")
		}
		roots = append(roots, strings.TrimRight(normLower(r), "/")+"/")
	}

	for _, exeNorm := range []string{normLower(displayPath), normLower(trimmed)} {
		if exeNorm == "" {
			continue
		}
		var rels []string
		for _, prefix := range roots {
			if strings.HasPrefix(exeNorm, prefix) {
				rels = append(rels, strings.TrimLeft(strings.TrimPrefix(exeNorm, prefix), "/"))
			}
		}
		if idx := strings.Index(exeNorm, windowsLocalTempAnchor); idx >= 0 {
			rels = append(rels, strings.TrimLeft(exeNorm[idx+len(windowsLocalTempAnchor):], "/"))
		}
		if loc := reMSIXPackageTempDir.FindStringIndex(exeNorm); len(loc) == 2 {
			rels = append(rels, strings.TrimLeft(exeNorm[loc[1]:], "/"))
		}
		for _, rel := range rels {
			if archiver := matchZipPreviewArchiver(rel); archiver != "" {
				return ZipPreviewInfo{Detected: true, Archiver: archiver, ExePath: displayPath}
			}
		}
	}
	return ZipPreviewInfo{}
}

func matchZipPreviewArchiver(rel string) string {
	parts := strings.Split(rel, "/")
	if len(parts) < 2 {
		return ""
	}
	dirs := parts[:len(parts)-1]
	if a := matchArchiverSegment(dirs[0], true); a != "" {
		return a
	}
	if len(dirs) >= 2 && reExplorerGUIDDir.MatchString(dirs[0]) && reArchiveSegmentExt.MatchString(dirs[1]) {
		return "Windows Explorer"
	}
	for _, seg := range dirs[1:] {
		if a := matchArchiverSegment(seg, false); a != "" {
			return a
		}
	}
	return ""
}

func matchArchiverSegment(seg string, directUnderTemp bool) string {
	switch {
	case seg == "":
		return ""
	case reExplorerZipDir.MatchString(seg):
		return "Windows Explorer"
	case reSevenZipDir.MatchString(seg):
		return "7-Zip / NanaZip"
	case strings.HasPrefix(seg, "rar$"):
		return "WinRAR"
	case strings.HasPrefix(seg, "360zip$temp") || strings.HasPrefix(seg, "360ziptemp"):
		return "360Zip"
	case strings.HasPrefix(seg, "peazip-tmp"):
		return "PeaZip"
	case directUnderTemp && reBandizipDir.MatchString(seg):
		return "Bandizip"
	default:
		return ""
	}
}
