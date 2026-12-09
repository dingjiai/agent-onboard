package detect

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ZipPreviewInfo describes whether the executable is running inside an archiver's temp preview dir.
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

// DefaultTempRoots returns the current process's candidate temporary directory roots.
func DefaultTempRoots() []string {
	return []string{os.TempDir(), os.Getenv("TEMP"), os.Getenv("TMP")}
}

// DetectZipPreviewLaunch checks whether exePath is inside a known archiver preview directory
// (Windows Explorer Win10/11, 7-Zip/NanaZip, WinRAR, Bandizip, 360Zip, PeaZip).
func DetectZipPreviewLaunch(exePath string, tempRoots ...string) ZipPreviewInfo {
	trimmed := strings.TrimSpace(exePath)
	if trimmed == "" {
		return ZipPreviewInfo{}
	}
	displayPath := trimmed
	if eval, err := filepath.EvalSymlinks(trimmed); err == nil && strings.TrimSpace(eval) != "" {
		displayPath = eval
	}

	var exeCandidates []string
	for _, c := range []string{normalizeSlashLower(displayPath), normalizeSlashLower(trimmed)} {
		if c != "" && (len(exeCandidates) == 0 || exeCandidates[0] != c) {
			exeCandidates = append(exeCandidates, c)
		}
	}

	var rootPrefixes []string
	seenRoots := map[string]struct{}{}
	addRoot := func(r string) {
		norm := normalizeSlashLower(r)
		if norm == "" {
			return
		}
		if !strings.HasSuffix(norm, "/") {
			norm += "/"
		}
		if _, dup := seenRoots[norm]; !dup {
			seenRoots[norm] = struct{}{}
			rootPrefixes = append(rootPrefixes, norm)
		}
	}
	for _, r := range tempRoots {
		if strings.TrimSpace(r) == "" {
			continue
		}
		if eval, err := filepath.EvalSymlinks(r); err == nil {
			addRoot(eval)
		}
		addRoot(r)
	}

	var rels []string
	seenRel := map[string]struct{}{}
	addRel := func(rel string) {
		if rel = strings.TrimLeft(rel, "/"); rel != "" {
			if _, dup := seenRel[rel]; !dup {
				seenRel[rel] = struct{}{}
				rels = append(rels, rel)
			}
		}
	}
	for _, exeNorm := range exeCandidates {
		for _, prefix := range rootPrefixes {
			if strings.HasPrefix(exeNorm, prefix) {
				addRel(strings.TrimPrefix(exeNorm, prefix))
			}
		}
		if idx := strings.Index(exeNorm, windowsLocalTempAnchor); idx >= 0 {
			addRel(exeNorm[idx+len(windowsLocalTempAnchor):])
		}
		if loc := reMSIXPackageTempDir.FindStringIndex(exeNorm); len(loc) == 2 {
			addRel(exeNorm[loc[1]:])
		}
	}

	for _, rel := range rels {
		if archiver := matchZipPreviewArchiver(rel); archiver != "" {
			return ZipPreviewInfo{Detected: true, Archiver: archiver, ExePath: displayPath}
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

func normalizeSlashLower(p string) string {
	s := strings.TrimSpace(strings.Trim(strings.TrimSpace(p), `"'`))
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, `\`, "/")
	if strings.HasPrefix(strings.ToLower(s), "//?/unc/") {
		s = "//" + s[len("//?/unc/"):]
	} else if strings.HasPrefix(s, "//?/") && len(s) > 6 && s[5] == ':' {
		s = s[4:]
	}
	prefix := ""
	if strings.HasPrefix(s, "//") {
		prefix = "//"
		s = strings.TrimLeft(s, "/")
	}
	for strings.Contains(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	s = prefix + s
	if len(s) > 1 {
		s = strings.TrimRight(s, "/")
	}
	return strings.ToLower(s)
}
