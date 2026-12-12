//go:build windows

package gui

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modShell32                      = windows.NewLazySystemDLL("shell32.dll")
	procCoCreateInstance            = modOle32.NewProc("CoCreateInstance")
	procCoTaskMemFree               = modOle32.NewProc("CoTaskMemFree")
	procSHCreateItemFromParsingName = modShell32.NewProc("SHCreateItemFromParsingName")

	clsidFileOpenDialog = windows.GUID{
		Data1: 0xDC1C5A9C,
		Data2: 0xE88A,
		Data3: 0x4DDE,
		Data4: [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7},
	}
	iidIFileOpenDialog = windows.GUID{
		Data1: 0xD57C7288,
		Data2: 0xD4AD,
		Data3: 0x4768,
		Data4: [8]byte{0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60},
	}
	iidIShellItem = windows.GUID{
		Data1: 0x43826D1E,
		Data2: 0xE718,
		Data3: 0x42EE,
		Data4: [8]byte{0xBC, 0x55, 0xA1, 0xE2, 0x61, 0xC3, 0x7B, 0xFE},
	}
)

const (
	coinitDisableOLE1DDE = 0x4
	clsctxInprocServer   = 0x1

	fosPickFolders     = 0x00000020
	fosForceFileSystem = 0x00000040
	fosPathMustExist   = 0x00000800

	sigdnFileSysPath      = 0x80058000
	hresultErrorCancelled = 0x800704C7

	wsPopup        = 0x80000000
	wsExTopMost    = 0x00000008
	wsExToolWindow = 0x00000080
)

type comObject struct {
	vtbl *[32]uintptr
}

func (o *comObject) release() {
	if o != nil {
		_, _, _ = syscall.SyscallN(o.vtbl[2], uintptr(unsafe.Pointer(o)))
	}
}

func hrFailed(hr uintptr) bool {
	return int32(hr) < 0
}

type folderPickResult struct {
	dir       string
	cancelled bool
	err       error
}

type folderPickReq struct {
	initialDir string
	title      string
	ch         chan folderPickResult
}

// showFolderDialogOnCurrentSTA runs IFileOpenDialog synchronously on the caller's
// already-initialized STA thread (no CoInitializeEx/CoUninitialize inside).
func showFolderDialogOnCurrentSTA(ownerHWND uintptr, initialDir, title string) folderPickResult {
	var dlg *comObject
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidFileOpenDialog)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIFileOpenDialog)),
		uintptr(unsafe.Pointer(&dlg)),
	)
	if hrFailed(hr) || dlg == nil {
		return folderPickResult{err: fmt.Errorf("CoCreateInstance(FileOpenDialog) failed: 0x%08x", uint32(hr))}
	}
	defer dlg.release()

	// GetOptions (vtable[10]) -> SetOptions (vtable[9])
	var opts uint32
	hr, _, _ = syscall.SyscallN(dlg.vtbl[10], uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(&opts)))
	if !hrFailed(hr) {
		opts |= fosPickFolders | fosForceFileSystem | fosPathMustExist
		_, _, _ = syscall.SyscallN(dlg.vtbl[9], uintptr(unsafe.Pointer(dlg)), uintptr(opts))
	}

	// SetTitle (vtable[17])
	if t := strings.TrimSpace(title); t != "" {
		if tPtr, err := windows.UTF16PtrFromString(t); err == nil {
			_, _, _ = syscall.SyscallN(dlg.vtbl[17], uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(tPtr)))
			runtime.KeepAlive(tPtr)
		}
	}

	// Best-effort initial folder via SHCreateItemFromParsingName + SetFolder (vtable[12])
	if dir := strings.TrimSpace(initialDir); dir != "" {
		if info, statErr := os.Stat(dir); statErr == nil && info.IsDir() {
			if pPtr, err := windows.UTF16PtrFromString(dir); err == nil {
				var folderItem *comObject
				hrItem, _, _ := procSHCreateItemFromParsingName.Call(
					uintptr(unsafe.Pointer(pPtr)),
					0,
					uintptr(unsafe.Pointer(&iidIShellItem)),
					uintptr(unsafe.Pointer(&folderItem)),
				)
				runtime.KeepAlive(pPtr)
				if !hrFailed(hrItem) && folderItem != nil {
					_, _, _ = syscall.SyscallN(dlg.vtbl[12], uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(folderItem)))
					folderItem.release()
				}
			}
		}
	}

	// IModalWindow::Show (vtable[3])
	hr, _, _ = syscall.SyscallN(dlg.vtbl[3], uintptr(unsafe.Pointer(dlg)), ownerHWND)
	if uint32(hr) == hresultErrorCancelled {
		return folderPickResult{cancelled: true}
	}
	if hrFailed(hr) {
		return folderPickResult{err: fmt.Errorf("IFileOpenDialog.Show failed: 0x%08x", uint32(hr))}
	}

	// IFileDialog::GetResult (vtable[20])
	var item *comObject
	hr, _, _ = syscall.SyscallN(dlg.vtbl[20], uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(&item)))
	if hrFailed(hr) || item == nil {
		return folderPickResult{err: fmt.Errorf("IFileOpenDialog.GetResult failed: 0x%08x", uint32(hr))}
	}
	defer item.release()

	// IShellItem::GetDisplayName (vtable[5])
	var pszPath *uint16
	hr, _, _ = syscall.SyscallN(item.vtbl[5], uintptr(unsafe.Pointer(item)), sigdnFileSysPath, uintptr(unsafe.Pointer(&pszPath)))
	if hrFailed(hr) || pszPath == nil {
		return folderPickResult{err: fmt.Errorf("IShellItem.GetDisplayName failed: 0x%08x", uint32(hr))}
	}
	defer func() { _, _, _ = procCoTaskMemFree.Call(uintptr(unsafe.Pointer(pszPath))) }()

	return folderPickResult{dir: windows.UTF16PtrToString(pszPath)}
}

// pickWorkspaceFolder opens the modern Win32 IFileOpenDialog in folder-picker mode.
// When ownerHWND != 0 (native WebView2 mode), it marshals execution onto the UI thread
// owning ownerHWND via PostMessageW to avoid cross-thread modal deadlocks.
// When ownerHWND == 0 (browser fallback mode), it uses an off-screen topmost tool window
// on a dedicated STA thread so the dialog reliably appears in the foreground.
func pickWorkspaceFolder(ownerHWND uintptr, initialDir, title string) (string, bool, error) {
	if ownerHWND != 0 {
		win32StateMu.RLock()
		st := win32States[ownerHWND]
		win32StateMu.RUnlock()
		if st == nil {
			return "", true, nil
		}
		req := &folderPickReq{
			initialDir: initialDir,
			title:      title,
			ch:         make(chan folderPickResult, 1),
		}
		st.pickMu.Lock()
		prev := st.pendingPick
		st.pendingPick = req
		st.pickMu.Unlock()
		if prev != nil {
			select {
			case prev.ch <- folderPickResult{cancelled: true}:
			default:
			}
		}
		posted, _, _ := procPostMessageW.Call(ownerHWND, wmAppPickFolder, 0, 0)
		if posted == 0 {
			st.pickMu.Lock()
			if st.pendingPick == req {
				st.pendingPick = nil
			}
			st.pickMu.Unlock()
			return "", true, nil
		}
		res := <-req.ch
		return res.dir, res.cancelled, res.err
	}

	ch := make(chan folderPickResult, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		const coinitApartmentThreaded = 0x2
		hr, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
		if hr == 0 || hr == 1 { // S_OK or S_FALSE
			defer func() { _, _, _ = procCoUninitialize.Call() }()
		} else if hrFailed(hr) {
			ch <- folderPickResult{err: fmt.Errorf("CoInitializeEx failed: 0x%08x", uint32(hr))}
			return
		}

		var tmpOwner uintptr
		if staticCls, err := windows.UTF16PtrFromString("STATIC"); err == nil {
			offX := int32(-32000)
			offY := int32(-32000)
			tmpOwner, _, _ = procCreateWindowExW.Call(
				wsExTopMost|wsExToolWindow,
				uintptr(unsafe.Pointer(staticCls)),
				0,
				wsPopup,
				uintptr(offX),
				uintptr(offY),
				1,
				1,
				0,
				0,
				0,
				0,
			)
			runtime.KeepAlive(staticCls)
		}
		if tmpOwner != 0 {
			defer func() { _, _, _ = procDestroyWindow.Call(tmpOwner) }()
			_, _, _ = procShowWindow.Call(tmpOwner, swShow)
			_, _, _ = procSetForegroundWindow.Call(tmpOwner)
		}

		ch <- showFolderDialogOnCurrentSTA(tmpOwner, initialDir, title)
	}()

	res := <-ch
	return res.dir, res.cancelled, res.err
}
