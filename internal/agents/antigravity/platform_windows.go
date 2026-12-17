//go:build windows

package antigravity

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	credTypeGeneric        = 1
	keyringTargetNameWin32 = "gemini:antigravity"
)

var (
	modAdvapi32  = windows.NewLazySystemDLL("advapi32.dll")
	procCredRead = modAdvapi32.NewProc("CredReadW")
	procCredFree = modAdvapi32.NewProc("CredFree")
)

type winCredential struct {
	Flags              uint32
	Type               uint32
	TargetName         *uint16
	Comment            *uint16
	LastWritten        windows.Filetime
	CredentialBlobSize uint32
	CredentialBlob     *byte
	Persist            uint32
	AttributeCount     uint32
	Attributes         uintptr
	TargetAlias        *uint16
	UserName           *uint16
}

func checkPlatformKeyring(configDir string) bool {
	if checkKeyringFn != nil {
		return checkKeyringFn(configDir)
	}
	if testing.Testing() {
		return hasNonEmptyOAuthTokenFile(configDir)
	}
	if procCredRead.Find() == nil && procCredFree.Find() == nil {
		if targetPtr, err := syscall.UTF16PtrFromString(keyringTargetNameWin32); err == nil {
			var cred *winCredential
			r1, _, _ := procCredRead.Call(
				uintptr(unsafe.Pointer(targetPtr)),
				uintptr(credTypeGeneric),
				0,
				uintptr(unsafe.Pointer(&cred)),
			)
			if r1 != 0 && cred != nil {
				hasBlob := cred.CredentialBlobSize > 0
				_, _, _ = procCredFree.Call(uintptr(unsafe.Pointer(cred)))
				if hasBlob {
					return true
				}
			}
		}
	}
	return hasNonEmptyOAuthTokenFile(configDir)
}

func defaultAdminSettingsPath() string {
	pd := strings.TrimSpace(os.Getenv("ProgramData"))
	if pd == "" {
		pd = `C:\ProgramData`
	}
	return filepath.Join(pd, "Antigravity", "admin_settings.json")
}
