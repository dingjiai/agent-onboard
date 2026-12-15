//go:build windows

package detect

import (
	"fmt"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	vsFFISignature    = 0xFEEF04BD
	maxPEVerInfoBytes = 4 << 20
)

func selectPEFixedFileVersion(ffi windows.VS_FIXEDFILEINFO) (ms, ls uint32, ok bool) {
	if ffi.Signature != vsFFISignature {
		return 0, 0, false
	}
	ms, ls = ffi.ProductVersionMS, ffi.ProductVersionLS
	if ms == 0 && ls == 0 {
		ms, ls = ffi.FileVersionMS, ffi.FileVersionLS
	}
	if ms == 0 && ls == 0 {
		return 0, 0, false
	}
	return ms, ls, true
}

// readPEFixedFileInfo reads the ProductVersion (or fallback FileVersion) MS/LS
// DWORDs from a Windows PE executable in <1ms without spawning any child process.
func readPEFixedFileInfo(exePath string) (ms, ls uint32, ok bool) {
	path := strings.TrimSpace(exePath)
	if path == "" {
		return 0, 0, false
	}

	var handle windows.Handle
	sz, err := windows.GetFileVersionInfoSize(path, &handle)
	if err != nil || sz == 0 || sz > maxPEVerInfoBytes {
		return 0, 0, false
	}

	// Allocate 8-byte aligned backing storage to satisfy Win32 VerQueryValueW alignment.
	words := (int(sz) + 7) / 8
	buf := make([]uint64, words)
	if err := windows.GetFileVersionInfo(path, 0, sz, unsafe.Pointer(&buf[0])); err != nil {
		return 0, 0, false
	}

	var valPtr *windows.VS_FIXEDFILEINFO
	var valLen uint32
	if err := windows.VerQueryValue(unsafe.Pointer(&buf[0]), `\`, unsafe.Pointer(&valPtr), &valLen); err != nil {
		return 0, 0, false
	}
	if valPtr == nil || valLen < uint32(unsafe.Sizeof(windows.VS_FIXEDFILEINFO{})) {
		return 0, 0, false
	}

	// Copy the fixed struct out of buf while buf is still live.
	ffi := *valPtr
	runtime.KeepAlive(buf)

	return selectPEFixedFileVersion(ffi)
}

// ReadPEProductVersion reads the 3-part Major.Minor.Patch product version from a
// Windows PE executable (such as node.exe or pwsh.exe) in <1ms without spawning any child process.
func ReadPEProductVersion(exePath string) (string, bool) {
	ms, ls, ok := readPEFixedFileInfo(exePath)
	if !ok {
		return "", false
	}
	major := uint16(ms >> 16)
	minor := uint16(ms & 0xFFFF)
	patch := uint16(ls >> 16)
	return fmt.Sprintf("%d.%d.%d", major, minor, patch), true
}

// ReadPEProductVersionQuad reads the full 4-part Major.Minor.Patch.Build product version
// from a Windows PE executable (such as git.exe, Codex.exe, or wt.exe) without spawning a child process.
func ReadPEProductVersionQuad(exePath string) (string, bool) {
	ms, ls, ok := readPEFixedFileInfo(exePath)
	if !ok {
		return "", false
	}
	major := uint16(ms >> 16)
	minor := uint16(ms & 0xFFFF)
	patch := uint16(ls >> 16)
	build := uint16(ls & 0xFFFF)
	return fmt.Sprintf("%d.%d.%d.%d", major, minor, patch, build), true
}
