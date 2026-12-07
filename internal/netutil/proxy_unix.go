//go:build !windows

package netutil

func readWinINETSettings() (WinINETSettings, error) {
	return WinINETSettings{}, nil
}
