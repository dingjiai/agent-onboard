//go:build windows

package netutil

import (
	"errors"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const internetSettingsRegPath = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`

// readWinINETSettings performs a strictly read-only query of the current user's
// Windows Internet Settings proxy configuration.
func readWinINETSettings() (WinINETSettings, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, internetSettingsRegPath, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return WinINETSettings{}, nil
		}
		return WinINETSettings{}, err
	}
	defer k.Close()

	var s WinINETSettings

	if v, _, err := k.GetIntegerValue("ProxyEnable"); err == nil {
		s.Enabled = v != 0
	} else if !errors.Is(err, registry.ErrNotExist) && !errors.Is(err, registry.ErrUnexpectedType) {
		return WinINETSettings{}, err
	}

	if v, _, err := k.GetStringValue("ProxyServer"); err == nil {
		s.Server = strings.TrimSpace(v)
	} else if !errors.Is(err, registry.ErrNotExist) && !errors.Is(err, registry.ErrUnexpectedType) {
		return WinINETSettings{}, err
	}

	if v, _, err := k.GetStringValue("ProxyOverride"); err == nil {
		s.Override = strings.TrimSpace(v)
	} else if !errors.Is(err, registry.ErrNotExist) && !errors.Is(err, registry.ErrUnexpectedType) {
		return WinINETSettings{}, err
	}

	if v, _, err := k.GetStringValue("AutoConfigURL"); err == nil {
		s.AutoConfigURL = strings.TrimSpace(v)
	} else if !errors.Is(err, registry.ErrNotExist) && !errors.Is(err, registry.ErrUnexpectedType) {
		return WinINETSettings{}, err
	}

	return s, nil
}
