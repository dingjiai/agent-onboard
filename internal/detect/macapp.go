package detect

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/dingjiai/agent-onboard/internal/catalog"
)

// EnvMacOSAppsDir overrides the system Applications scan directory (default "/Applications")
// for isolated tests and zero-trace macOS stress-test suites.
const EnvMacOSAppsDir = "AGENT_ONBOARD_MACOS_APPS_DIR"

// MacAppMatchOptions specifies matching rules for read-only macOS .app bundle lookup
// (mirroring AppxMatchOptions for Windows AppModel packages).
type MacAppMatchOptions struct {
	AppNames []string // Allowlisted top-level .app names (e.g. ["Codex.app", "ChatGPT.app"]).
	BundleID string   // Required exact CFBundleIdentifier (e.g. "com.openai.codex").
}

// MacAppMatchOptionsFromSpec builds MacAppMatchOptions from a catalog.ComponentSpec.
func MacAppMatchOptionsFromSpec(spec catalog.ComponentSpec) MacAppMatchOptions {
	if spec.MacApp == nil {
		return MacAppMatchOptions{}
	}
	return MacAppMatchOptions{
		AppNames: append([]string(nil), spec.MacApp.AppNames...),
		BundleID: strings.TrimSpace(spec.MacApp.BundleID),
	}
}

// AllowsAppName reports whether baseName is in opts.AppNames (case-insensitive).
func (opts MacAppMatchOptions) AllowsAppName(baseName string) bool {
	trimmed := strings.TrimSpace(baseName)
	for _, cand := range opts.AppNames {
		if strings.EqualFold(trimmed, strings.TrimSpace(cand)) {
			return true
		}
	}
	return false
}

// MatchesBundleID reports whether bundleID exactly matches opts.BundleID (case-insensitive).
func (opts MacAppMatchOptions) MatchesBundleID(bundleID string) bool {
	norm := strings.ToLower(strings.TrimSpace(bundleID))
	want := strings.ToLower(strings.TrimSpace(opts.BundleID))
	return norm != "" && want != "" && norm == want
}

// MacAppBundleInfo describes a read-only probed macOS .app bundle.
type MacAppBundleInfo struct {
	Path         string
	BundleID     string
	Version      string
	BuildVersion string
	Executable   string
	DisplayName  string
}

var (
	macAppHookMu    sync.RWMutex
	macAppProbeHook func(userHome string, opts MacAppMatchOptions) (MacAppBundleInfo, bool)
)

// SetMacAppProbeHookForTest installs a test seam for macOS .app probing and returns a restore func.
func SetMacAppProbeHookForTest(fn func(userHome string, opts MacAppMatchOptions) (MacAppBundleInfo, bool)) func() {
	macAppHookMu.Lock()
	prev := macAppProbeHook
	macAppProbeHook = fn
	macAppHookMu.Unlock()
	return func() {
		macAppHookMu.Lock()
		macAppProbeHook = prev
		macAppHookMu.Unlock()
	}
}

// MacAppSearchDirs returns the ordered, deduplicated directories searched for macOS .app bundles:
// user-scoped ~/Applications first, then the system Applications directory (or EnvMacOSAppsDir).
func MacAppSearchDirs(userHome, systemAppsOverride string) []string {
	var dirs []string
	add := func(raw string) {
		p := strings.TrimSpace(raw)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		for _, prev := range dirs {
			if prev == clean {
				return
			}
		}
		dirs = append(dirs, clean)
	}
	home := strings.TrimSpace(userHome)
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = strings.TrimSpace(h)
		}
	}
	if home != "" {
		add(filepath.Join(home, "Applications"))
	}
	sysDir := strings.TrimSpace(systemAppsOverride)
	if sysDir == "" {
		if envDir, ok := os.LookupEnv(EnvMacOSAppsDir); ok {
			sysDir = strings.TrimSpace(envDir)
		} else {
			sysDir = "/Applications"
		}
	}
	add(sysDir)
	return dirs
}

// ProbeMacApp performs managed-first read-only detection of a macOS .app bundle matching opts.
// It scans ~/Applications then /Applications (or AGENT_ONBOARD_MACOS_APPS_DIR) for opts.AppNames,
// accepting ONLY bundles matching opts.MatchesBundleID.
func ProbeMacApp(userHome string, opts MacAppMatchOptions) (MacAppBundleInfo, bool) {
	macAppHookMu.RLock()
	hook := macAppProbeHook
	macAppHookMu.RUnlock()
	if hook != nil {
		return hook(userHome, opts)
	}
	return ProbeMacAppInDirs(MacAppSearchDirs(userHome, ""), opts)
}

// ProbeMacAppInDirs scans dirs for .app bundles matching opts.
func ProbeMacAppInDirs(dirs []string, opts MacAppMatchOptions) (MacAppBundleInfo, bool) {
	for _, dir := range dirs {
		for _, name := range opts.AppNames {
			cand := filepath.Join(dir, name)
			info, ok := ReadMacAppBundle(cand)
			if !ok {
				continue
			}
			if !opts.MatchesBundleID(info.BundleID) {
				continue
			}
			return info, true
		}
	}
	return MacAppBundleInfo{}, false
}

// HasMacAppFast performs a fast read-only check for an installed macOS .app bundle matching opts.
func HasMacAppFast(userHome string, opts MacAppMatchOptions) bool {
	_, ok := ProbeMacApp(userHome, opts)
	return ok
}

// ReadMacAppBundle inspects a single .app bundle on disk without following top-level symlinks.
func ReadMacAppBundle(appPath string) (MacAppBundleInfo, bool) {
	clean := filepath.Clean(strings.TrimSpace(appPath))
	if clean == "" || clean == "." {
		return MacAppBundleInfo{}, false
	}
	st, err := os.Lstat(clean)
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return MacAppBundleInfo{}, false
	}
	plistPath := filepath.Join(clean, "Contents", "Info.plist")
	raw, err := os.ReadFile(plistPath)
	if err != nil || len(raw) == 0 {
		return MacAppBundleInfo{}, false
	}
	if bytes.HasPrefix(raw, []byte("bplist00")) {
		converted, cErr := convertBinaryPlistToXML(plistPath)
		if cErr != nil || len(converted) == 0 {
			return MacAppBundleInfo{}, false
		}
		raw = converted
	}
	info, err := ParseMacInfoPlist(raw)
	if err != nil || strings.TrimSpace(info.BundleID) == "" {
		return MacAppBundleInfo{}, false
	}
	exe := strings.TrimSpace(info.Executable)
	if exe == "" || strings.ContainsAny(exe, `/\`) || exe == "." || exe == ".." {
		return MacAppBundleInfo{}, false
	}
	exePath := filepath.Join(clean, "Contents", "MacOS", exe)
	exeInfo, err := os.Lstat(exePath)
	if err != nil || exeInfo.IsDir() || exeInfo.Mode()&os.ModeSymlink != 0 {
		return MacAppBundleInfo{}, false
	}
	info.Path = clean
	return info, true
}

// ParseMacInfoPlist extracts top-level string metadata from an XML macOS Info.plist.
func ParseMacInfoPlist(data []byte) (MacAppBundleInfo, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	foundDict := false
	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return MacAppBundleInfo{}, err
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "dict" {
			foundDict = true
			break
		}
	}
	if !foundDict {
		return MacAppBundleInfo{}, errors.New("Info.plist missing top-level <dict>")
	}

	var info MacAppBundleInfo
	var curKey string
	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return MacAppBundleInfo{}, err
		}
		switch t := tok.(type) {
		case xml.EndElement:
			if t.Name.Local == "dict" {
				return info, nil
			}
		case xml.StartElement:
			switch t.Name.Local {
			case "key":
				var k string
				if err := dec.DecodeElement(&k, &t); err != nil {
					return MacAppBundleInfo{}, err
				}
				curKey = strings.TrimSpace(k)
			case "string":
				var v string
				if err := dec.DecodeElement(&v, &t); err != nil {
					return MacAppBundleInfo{}, err
				}
				v = strings.TrimSpace(v)
				switch curKey {
				case "CFBundleIdentifier":
					info.BundleID = v
				case "CFBundleShortVersionString":
					info.Version = v
				case "CFBundleVersion":
					info.BuildVersion = v
				case "CFBundleExecutable":
					info.Executable = v
				case "CFBundleDisplayName":
					info.DisplayName = v
				case "CFBundleName":
					if info.DisplayName == "" {
						info.DisplayName = v
					}
				}
				curKey = ""
			default:
				if err := dec.Skip(); err != nil {
					return MacAppBundleInfo{}, err
				}
				curKey = ""
			}
		}
	}
	return info, nil
}

// ParseMacProductVersion parses a macOS product version string such as "15.2.1" or "13.0"
// into its major version integer.
func ParseMacProductVersion(raw string) int {
	parts, ok := parseDotNumericParts(raw)
	if !ok || len(parts) == 0 {
		return 0
	}
	return parts[0]
}

// CompareDotVersion compares two dot-separated numeric version strings (e.g. "13.2.1" vs "13.10"
// or CFBundleVersion "43690.1" vs "43690.2"). Returns (-1/0/1, true) on success.
func CompareDotVersion(a, b string) (int, bool) {
	pa, okA := parseDotNumericParts(a)
	pb, okB := parseDotNumericParts(b)
	if !okA || !okB {
		return 0, false
	}
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		va, vb := 0, 0
		if i < len(pa) {
			va = pa[i]
		}
		if i < len(pb) {
			vb = pb[i]
		}
		if va < vb {
			return -1, true
		}
		if va > vb {
			return 1, true
		}
	}
	return 0, true
}

func parseDotNumericParts(raw string) ([]int, bool) {
	trimmed := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(raw), "v"), "V")
	if trimmed == "" {
		return nil, false
	}
	segs := strings.Split(trimmed, ".")
	out := make([]int, 0, len(segs))
	for _, seg := range segs {
		s := strings.TrimSpace(seg)
		if s == "" {
			return nil, false
		}
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return nil, false
		}
		out = append(out, n)
	}
	return out, len(out) > 0
}
