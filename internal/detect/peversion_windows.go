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

var (
	versionDLL                  = windows.NewLazySystemDLL("version.dll")
	procGetFileVersionInfoSizeW = versionDLL.NewProc("GetFileVersionInfoSizeW")
	procGetFileVersionInfoW     = versionDLL.NewProc("GetFileVersionInfoW")
	procVerQueryValueW          = versionDLL.NewProc("VerQueryValueW")
)

// vsFixedFileInfo mirrors the Win32 VS_FIXEDFILEINFO structure.
type vsFixedFileInfo struct {
	Signature        uint32
	StrucVersion     uint32
	FileVersionMS    uint32
	FileVersionLS    uint32
	ProductVersionMS uint32
	ProductVersionLS uint32
	FileFlagsMask    uint32
	FileFlags        uint32
	FileOS           uint32
	FileType         uint32
	FileSubtype      uint32
	FileDateMS       uint32
	FileDateLS       uint32
}

// readPEFixedFileInfo reads the ProductVersion (or fallback FileVersion) MS/LS
// DWORDs from a Windows PE executable in <1ms without spawning any child process.
func readPEFixedFileInfo(exePath string) (ms, ls uint32, ok bool) {
	path := strings.TrimSpace(exePath)
	if path == "" {
		return 0, 0, false
	}
	if procGetFileVersionInfoSizeW.Find() != nil ||
		procGetFileVersionInfoW.Find() != nil ||
		procVerQueryValueW.Find() != nil {
		return 0, 0, false
	}

	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, false
	}

	var handle uint32
	sz, _, _ := procGetFileVersionInfoSizeW.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(unsafe.Pointer(&handle)),
	)
	if sz == 0 || sz > maxPEVerInfoBytes {
		return 0, 0, false
	}

	// Allocate 8-byte aligned backing storage to satisfy Win32 VerQueryValueW alignment.
	words := (int(sz) + 7) / 8
	buf := make([]uint64, words)
	gotInfo, _, _ := procGetFileVersionInfoW.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		0,
		sz,
		uintptr(unsafe.Pointer(&buf[0])),
	)
	if gotInfo == 0 {
		return 0, 0, false
	}

	subBlock, err := windows.UTF16PtrFromString(`\`)
	if err != nil {
		return 0, 0, false
	}
	var valPtr *vsFixedFileInfo
	var valLen uint32
	qOK, _, _ := procVerQueryValueW.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(subBlock)),
		uintptr(unsafe.Pointer(&valPtr)),
		uintptr(unsafe.Pointer(&valLen)),
	)
	if qOK == 0 || valPtr == nil || valLen < uint32(unsafe.Sizeof(vsFixedFileInfo{})) {
		return 0, 0, false
	}

	// Copy the fixed struct out of buf while buf is still live.
	ffi := *valPtr
	runtime.KeepAlive(buf)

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
