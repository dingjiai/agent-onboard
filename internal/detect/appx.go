package detect

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// AppxMatchOptions specifies matching rules for read-only Windows AppModel package lookup.
type AppxMatchOptions struct {
	// ExactName matches PackageName case-insensitively (e.g. "Microsoft.WindowsTerminal"),
	// automatically excluding Preview or unrelated variants.
	ExactName string
	// NameContains matches when PackageName contains any of these substrings (case-insensitive)
	// and ExactName is empty.
	NameContains []string
	// ExcludeSubstrings rejects any PackageName containing one of these substrings (case-insensitive).
	ExcludeSubstrings []string
}

// AppxPackageInfo describes a detected Windows Store / MSIX package, explicitly
// separating the architecture package version from the optional _~_ bundle version.
type AppxPackageInfo struct {
	PackageFullName string
	PackageName     string
	ArchVersion     string
	BundleVersion   string
	InstallLocation string
}

func detectAppxFromAppModel(
	opts AppxMatchOptions,
	listSubkeys func() ([]string, error),
	readRoot func(string) string,
	statFn func(string) (os.FileInfo, error),
) (AppxPackageInfo, bool, error) {
	if listSubkeys == nil {
		return AppxPackageInfo{}, false, errors.New("appmodel subkey lister is nil")
	}
	subkeys, err := listSubkeys()
	if err != nil {
		return AppxPackageInfo{}, false, err
	}

	var (
		bestInfo       AppxPackageInfo
		foundArch      bool
		bundleByFamily = map[string]string{}
	)

	for _, rawSubkey := range subkeys {
		subkey := strings.TrimSpace(rawSubkey)
		if subkey == "" {
			continue
		}
		parts := strings.Split(subkey, "_")
		if len(parts) < 2 {
			continue
		}
		pkgName := strings.TrimSpace(parts[0])
		ver := strings.TrimSpace(parts[1])
		if !matchesAppxName(pkgName, subkey, opts) {
			continue
		}

		familyKey := strings.ToLower(pkgName)
		// Bundle metadata entries carry "_~_" (e.g. Microsoft.WindowsTerminal_2026.x_neutral_~_8wekyb3d8bbwe).
		// Record their version separately and NEVER treat them as the installed arch package.
		if strings.Contains(subkey, "_~_") {
			if isValidDotVersion(ver) {
				if prev, ok := bundleByFamily[familyKey]; !ok || compareDotVersion(ver, prev) > 0 {
					bundleByFamily[familyKey] = ver
				}
			}
			continue
		}

		if readRoot == nil || statFn == nil {
			continue
		}
		root := strings.TrimSpace(readRoot(subkey))
		if root == "" || !isAbsWindowsOrOSPath(root) {
			continue
		}
		info, statErr := statFn(root)
		if statErr != nil {
			if !errors.Is(statErr, os.ErrPermission) {
				continue
			}
		} else if info == nil || !info.IsDir() {
			continue
		}

		cand := AppxPackageInfo{
			PackageFullName: subkey,
			PackageName:     pkgName,
			ArchVersion:     ver,
			InstallLocation: root,
		}
		if !foundArch || compareDotVersion(cand.ArchVersion, bestInfo.ArchVersion) > 0 {
			bestInfo = cand
			foundArch = true
		}
	}

	if !foundArch {
		return AppxPackageInfo{}, false, nil
	}
	bestInfo.BundleVersion = bundleByFamily[strings.ToLower(bestInfo.PackageName)]
	return bestInfo, true, nil
}

func matchesAppxName(pkgName, fullSubkey string, opts AppxMatchOptions) bool {
	lowerPkg := strings.ToLower(strings.TrimSpace(pkgName))
	if lowerPkg == "" {
		return false
	}
	lowerFull := strings.ToLower(fullSubkey)
	if strings.Contains(lowerFull, "framework") {
		return false
	}
	for _, excl := range opts.ExcludeSubstrings {
		if e := strings.ToLower(strings.TrimSpace(excl)); e != "" && strings.Contains(lowerPkg, e) {
			return false
		}
	}
	if exact := strings.ToLower(strings.TrimSpace(opts.ExactName)); exact != "" {
		return lowerPkg == exact
	}
	if len(opts.NameContains) == 0 {
		return false
	}
	for _, needle := range opts.NameContains {
		if n := strings.ToLower(strings.TrimSpace(needle)); n != "" && strings.Contains(lowerPkg, n) {
			return true
		}
	}
	return false
}

func isAbsWindowsOrOSPath(p string) bool {
	if filepath.IsAbs(p) {
		return true
	}
	return len(p) >= 3 &&
		((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) &&
		p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func isValidDotVersion(v string) bool {
	if v == "" || v[0] < '0' || v[0] > '9' || !strings.Contains(v, ".") {
		return false
	}
	for _, seg := range strings.Split(v, ".") {
		if seg == "" {
			return false
		}
		if _, err := strconv.ParseUint(seg, 10, 64); err != nil {
			return false
		}
	}
	return true
}

func compareDotVersion(a, b string) int {
	parse := func(s string) []uint64 {
		if !isValidDotVersion(s) {
			return nil
		}
		segs := strings.Split(s, ".")
		out := make([]uint64, len(segs))
		for i, seg := range segs {
			out[i], _ = strconv.ParseUint(seg, 10, 64)
		}
		return out
	}
	va, vb := parse(a), parse(b)
	n := max(len(va), len(vb))
	for i := 0; i < n; i++ {
		var ai, bi uint64
		if i < len(va) {
			ai = va[i]
		}
		if i < len(vb) {
			bi = vb[i]
		}
		if ai != bi {
			if ai > bi {
				return 1
			}
			return -1
		}
	}
	return 0
}
