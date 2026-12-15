package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

// DefaultWorkspaceFolderName is the dedicated novice coding workspace folder created on Desktop
// (or under the user's home directory when no Desktop directory exists).
const DefaultWorkspaceFolderName = "AI-Workspace"

// ResolveDefaultWorkspaceDir resolves Desktop/AI-Workspace (following redirected desktops such as
// Windows OneDrive Desktop or XDG_DESKTOP_DIR), falling back to Home/AI-Workspace when no Desktop
// directory exists on disk.
func ResolveDefaultWorkspaceDir(desktopFn, userHomeFn func() (string, error)) (string, error) {
	if desktopFn != nil {
		if d, err := desktopFn(); err == nil && strings.TrimSpace(d) != "" {
			return filepath.Join(filepath.Clean(strings.TrimSpace(d)), DefaultWorkspaceFolderName), nil
		}
	}
	if desktopFn == nil && userHomeFn == nil {
		if desktop, err := DefaultDesktopDir(); err == nil {
			if desktop = strings.TrimSpace(desktop); desktop != "" {
				if info, statErr := os.Stat(desktop); statErr == nil && info.IsDir() {
					return filepath.Join(filepath.Clean(desktop), DefaultWorkspaceFolderName), nil
				}
			}
		}
	}
	homeFn := userHomeFn
	if homeFn == nil {
		homeFn = os.UserHomeDir
	}
	home, err := homeFn()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", errors.New(i18n.T("无法解析当前用户主目录", "failed to resolve user home directory"))
	}
	cleanHome := filepath.Clean(strings.TrimSpace(home))
	desktop := filepath.Join(cleanHome, "Desktop")
	if info, statErr := os.Stat(desktop); statErr == nil && info.IsDir() {
		return filepath.Join(desktop, DefaultWorkspaceFolderName), nil
	}
	return filepath.Join(cleanHome, DefaultWorkspaceFolderName), nil
}

// ResolveEffectiveWorkspaceDir returns customDir when non-empty and still present on disk as a
// directory; otherwise it falls back to ResolveDefaultWorkspaceDir.
func ResolveEffectiveWorkspaceDir(customDir string, desktopFn, userHomeFn func() (string, error)) (string, bool, error) {
	if custom := strings.TrimSpace(customDir); custom != "" {
		if info, statErr := os.Stat(custom); statErr == nil && info.IsDir() {
			return filepath.Clean(custom), true, nil
		}
	}
	defDir, err := ResolveDefaultWorkspaceDir(desktopFn, userHomeFn)
	return defDir, false, err
}

// resolveXDGDesktopDir resolves a Unix XDG desktop directory from XDG_DESKTOP_DIR or
// ${XDG_CONFIG_HOME:-$HOME/.config}/user-dirs.dirs, stripping matching quotes and expanding
// leading $HOME / ${HOME} / ~ tokens, before falling back to $HOME/Desktop.
func resolveXDGDesktopDir(home, xdgEnv, xdgConfigHome string) string {
	cleanHome := strings.TrimSpace(home)
	if cleanHome != "" {
		cleanHome = filepath.Clean(cleanHome)
	}
	if expanded := expandXDGDirValue(xdgEnv, cleanHome); expanded != "" {
		return expanded
	}
	cfgBase := strings.TrimSpace(xdgConfigHome)
	if cfgBase == "" && cleanHome != "" {
		cfgBase = filepath.Join(cleanHome, ".config")
	}
	if cfgBase != "" {
		if raw, err := os.ReadFile(filepath.Join(filepath.Clean(cfgBase), "user-dirs.dirs")); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				if val, ok := strings.CutPrefix(line, "XDG_DESKTOP_DIR="); ok {
					if expanded := expandXDGDirValue(val, cleanHome); expanded != "" {
						return expanded
					}
				}
			}
		}
	}
	if cleanHome != "" {
		return filepath.Join(cleanHome, "Desktop")
	}
	return ""
}

func expandXDGDirValue(raw, home string) string {
	v := strings.TrimSpace(raw)
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		v = strings.TrimSpace(v[1 : len(v)-1])
	}
	if v == "" {
		return ""
	}
	for _, prefix := range []string{"${HOME}", "$HOME", "~"} {
		if v == prefix {
			if home == "" {
				return ""
			}
			return filepath.Clean(home)
		}
		if rest, ok := strings.CutPrefix(v, prefix+"/"); ok {
			if home == "" {
				return ""
			}
			return filepath.Join(home, filepath.FromSlash(rest))
		}
		if rest, ok := strings.CutPrefix(v, prefix+`\`); ok {
			if home == "" {
				return ""
			}
			return filepath.Join(home, filepath.FromSlash(rest))
		}
	}
	return filepath.Clean(v)
}
