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

// ReadPEProductVersion reads the 3-part Major.Minor.Patch product version from a
// Windows PE executable (such as pwsh.exe) in <1ms without spawning any child process.
func ReadPEProductVersion(exePath string) (string, bool) {
	path := strings.TrimSpace(exePath)
	if path == "" {
		return "", false
	}
	if procGetFileVersionInfoSizeW.Find() != nil ||
		procGetFileVersionInfoW.Find() != nil ||
		procVerQueryValueW.Find() != nil {
		return "", false
	}

	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", false
	}

	var handle uint32
	sz, _, _ := procGetFileVersionInfoSizeW.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(unsafe.Pointer(&handle)),
	)
	if sz == 0 || sz > maxPEVerInfoBytes {
		return "", false
	}

	// Allocate 8-byte aligned backing storage to satisfy Win32 VerQueryValueW alignment.
	words := (int(sz) + 7) / 8
	buf := make([]uint64, words)
	ok, _, _ := procGetFileVersionInfoW.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		0,
		sz,
		uintptr(unsafe.Pointer(&buf[0])),
	)
	if ok == 0 {
		return "", false
	}

	subBlock, err := windows.UTF16PtrFromString(`\`)
	if err != nil {
		return "", false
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
		return "", false
	}

	// Copy the fixed struct out of buf while buf is still live.
	ffi := *valPtr
	runtime.KeepAlive(buf)

	if ffi.Signature != vsFFISignature {
		return "", false
	}

	ms, ls := ffi.ProductVersionMS, ffi.ProductVersionLS
	if ms == 0 && ls == 0 {
		ms, ls = ffi.FileVersionMS, ffi.FileVersionLS
	}
	if ms == 0 && ls == 0 {
		return "", false
	}
	major := uint16(ms >> 16)
	minor := uint16(ms & 0xFFFF)
	patch := uint16(ls >> 16)
	return fmt.Sprintf("%d.%d.%d", major, minor, patch), true
}
