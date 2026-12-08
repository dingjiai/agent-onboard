package detect

import (
	"os"
	"regexp"
	"strings"
)

// ZipPreviewInfo describes whether the executable appears to be running directly
// from an archiver's temporary ZIP-preview extraction directory.
type ZipPreviewInfo struct {
	Detected bool   `json:"detected"`
	Archiver string `json:"archiver,omitempty"`
	ExePath  string `json:"exe_path,omitempty"`
}

const windowsLocalTempAnchor = "/appdata/local/temp/"

var (
	// Windows 10 & Windows 11 native Explorer archive preview folders (.zip, .7z, .rar, .tar, .tar.gz, .tgz, .xz, etc.).
	reExplorerZipDir     = regexp.MustCompile(`^temp[0-9]+_.*\.(?:zip|7z|rar|tar|tgz|tbz2|txz|gz|bz2|xz)`)
	reExplorerGUIDDir    = regexp.MustCompile(`^\{?[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}\}?$`)
	reArchiveSegmentExt  = regexp.MustCompile(`\.(?:zip|7z|rar|tar|tgz|tbz2|txz|gz|bz2|xz)$`)
	reMSIXPackageTempDir = regexp.MustCompile(`/appdata/local/packages/[^/]+/(?:ac/temp|tempstate)/`)
	reSevenZipDir        = regexp.MustCompile(`^7z[oe]`)
	reBandizipDir        = regexp.MustCompile(`^bz([0-9a-f]{3,}(\.tmp)?|(tmp|temp|_tmp|-tmp).*)$`)
)

// DefaultTempRoots returns the current process's candidate temporary directory roots.
func DefaultTempRoots() []string {
	return []string{
		os.TempDir(),
		os.Getenv("TEMP"),
		os.Getenv("TMP"),
	}
}

// DetectZipPreviewLaunch checks whether exePath is located inside a known archiver
// temporary preview extraction directory (Windows Explorer on Win10/Win11, 7-Zip /
// NanaZip including MSIX Store AC\Temp, WinRAR, Bandizip, 360Zip, PeaZip). It is
// pure and cross-platform testable: callers pass candidate tempRoots (e.g.
// os.TempDir(), $TEMP, $TMP), and detection additionally anchors to
// \appdata\local\temp\ and \appdata\local\packages\<pfn>\ac\temp\ to handle
// Windows 8.3 short %TEMP% and Win11 packaged virtualized temp mismatches (DU-P1-5).
func DetectZipPreviewLaunch(exePath string, tempRoots ...string) ZipPreviewInfo {
	trimmed := strings.TrimSpace(exePath)
	if trimmed == "" {
		return ZipPreviewInfo{}
	}

	resolved := resolveLongPath(trimmed)
	displayPath := resolved
	if displayPath == "" {
		displayPath = trimmed
	}

	exeCandidates := uniqueNonEmpty(
		normalizeSlashLower(resolved),
		normalizeSlashLower(trimmed),
	)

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
		if _, dup := seenRoots[norm]; dup {
			return
		}
		seenRoots[norm] = struct{}{}
		rootPrefixes = append(rootPrefixes, norm)
	}
	for _, r := range tempRoots {
		if strings.TrimSpace(r) == "" {
			continue
		}
		addRoot(resolveLongPath(r))
		addRoot(r)
	}

	seenRel := map[string]struct{}{}
	var relCandidates []string
	addRel := func(rel string) {
		rel = strings.TrimLeft(rel, "/")
		if rel == "" {
			return
		}
		if _, dup := seenRel[rel]; dup {
			return
		}
		seenRel[rel] = struct{}{}
		relCandidates = append(relCandidates, rel)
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

	for _, rel := range relCandidates {
		if archiver := matchZipPreviewArchiver(rel); archiver != "" {
			return ZipPreviewInfo{
				Detected: true,
				Archiver: archiver,
				ExePath:  displayPath,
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
	// Only inspect directory segments; ignore the trailing executable filename.
	dirSegments := parts[:len(parts)-1]

	// Check the immediate folder under temp root first (includes Bandizip and
	// Win11 Explorer `<GUID>/<archive.zip|7z|rar>` preview directories).
	if archiver := matchArchiverSegment(dirSegments[0], true); archiver != "" {
		return archiver
	}
	if len(dirSegments) >= 2 && reExplorerGUIDDir.MatchString(dirSegments[0]) && reArchiveSegmentExt.MatchString(dirSegments[1]) {
		return "Windows Explorer"
	}
	for _, seg := range dirSegments[1:] {
		if archiver := matchArchiverSegment(seg, false); archiver != "" {
			return archiver
		}
	}
	return ""
}

func matchArchiverSegment(seg string, directUnderTemp bool) string {
	if seg == "" {
		return ""
	}
	switch {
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
	s := strings.TrimSpace(p)
	s = strings.Trim(s, `"'`)
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, `\`, "/")
	// Strip Windows extended-length device prefixes (`//?/UNC/...` -> `//...`, `//?/C:/...` -> `C:/...`).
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

func uniqueNonEmpty(vals ...string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, v := range vals {
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
