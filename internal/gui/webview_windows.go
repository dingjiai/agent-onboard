//go:build windows

package gui

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/wailsapp/go-webview2/pkg/edge"
	"github.com/wailsapp/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

const (
	nativeLogicalWidth  = 1020
	nativeLogicalHeight = 710
	auditLogicalWidth   = 1020
	auditLogicalHeight  = 720
	nativeWindowClass   = "AgentOnboardWebView2Window"
	nativeWindowTitle   = "agent-onboard"

	winModeCompact  = 0
	winModeAudit    = 1
	winModeAuditMax = 2

	wsOverlapped  = 0x00000000
	wsCaption     = 0x00C00000
	wsSysMenu     = 0x00080000
	wsMinimizeBox = 0x00020000
	wsStyleFixed  = wsOverlapped | wsCaption | wsSysMenu | wsMinimizeBox

	csHRedraw = 0x0002
	csVRedraw = 0x0001

	wmDestroy       = 0x0002
	wmMove          = 0x0003
	wmSize          = 0x0005
	wmClose         = 0x0010
	wmQuit          = 0x0012
	wmNCCalcSize    = 0x0083
	wmNCLBtnDown    = 0x00A1
	wmMoving        = 0x0216
	wmDPIChanged    = 0x02E0
	wmAppPickFolder = 0x8001
	wmAppWindowMode = 0x8002

	monitorDefaultToNearest = 2

	pmRemove = 0x0001

	htCaption = 2

	swShow     = 5
	swMinimize = 6
	swRestore  = 9

	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010
	swpFrameChg   = 0x0020

	spiGetWorkArea    = 0x0030
	smCXIcon          = 11
	smCXSmIcon        = 49
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79

	wmSetIcon      = 0x0080
	iconSmall      = 0
	iconBig        = 1
	lrDefaultColor = 0x00000000

	idcArrow       = 32512
	idiApplication = 32512

	dwmwaWindowCornerPreference = 33
	dwmwcpRound                 = 2
)

var (
	modUser32   = windows.NewLazySystemDLL("user32.dll")
	modKernel32 = windows.NewLazySystemDLL("kernel32.dll")
	modDwmapi   = windows.NewLazySystemDLL("dwmapi.dll")
	modOle32    = windows.NewLazySystemDLL("ole32.dll")

	procCoInitializeEx = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize = modOle32.NewProc("CoUninitialize")

	procSetProcessDpiAwarenessContext = modUser32.NewProc("SetProcessDpiAwarenessContext")
	procGetDpiForSystem               = modUser32.NewProc("GetDpiForSystem")
	procGetDpiForWindow               = modUser32.NewProc("GetDpiForWindow")
	procRegisterClassExW              = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW               = modUser32.NewProc("CreateWindowExW")
	procDefWindowProcW                = modUser32.NewProc("DefWindowProcW")
	procShowWindow                    = modUser32.NewProc("ShowWindow")
	procUpdateWindow                  = modUser32.NewProc("UpdateWindow")
	procFindWindowW                   = modUser32.NewProc("FindWindowW")
	procSetForegroundWindow           = modUser32.NewProc("SetForegroundWindow")
	procDestroyWindow                 = modUser32.NewProc("DestroyWindow")
	procPostQuitMessage               = modUser32.NewProc("PostQuitMessage")
	procGetMessageW                   = modUser32.NewProc("GetMessageW")
	procPeekMessageW                  = modUser32.NewProc("PeekMessageW")
	procTranslateMessage              = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW              = modUser32.NewProc("DispatchMessageW")
	procPostMessageW                  = modUser32.NewProc("PostMessageW")
	procSendMessageW                  = modUser32.NewProc("SendMessageW")
	procReleaseCapture                = modUser32.NewProc("ReleaseCapture")
	procSetWindowPos                  = modUser32.NewProc("SetWindowPos")
	procGetWindowRect                 = modUser32.NewProc("GetWindowRect")
	procIsIconic                      = modUser32.NewProc("IsIconic")
	procSystemParametersInfoW         = modUser32.NewProc("SystemParametersInfoW")
	procGetSystemMetrics              = modUser32.NewProc("GetSystemMetrics")
	procMonitorFromWindow             = modUser32.NewProc("MonitorFromWindow")
	procGetMonitorInfoW               = modUser32.NewProc("GetMonitorInfoW")
	procLoadCursorW                   = modUser32.NewProc("LoadCursorW")
	procLoadIconW                     = modUser32.NewProc("LoadIconW")
	procCreateIconFromResourceEx      = modUser32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon                   = modUser32.NewProc("DestroyIcon")

	procGetModuleHandleW = modKernel32.NewProc("GetModuleHandleW")

	procDwmSetWindowAttribute        = modDwmapi.NewProc("DwmSetWindowAttribute")
	procDwmExtendFrameIntoClientArea = modDwmapi.NewProc("DwmExtendFrameIntoClientArea")
)

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type winMonitorInfo struct {
	CbSize    uint32
	RcMonitor winRect
	RcWork    winRect
	DwFlags   uint32
}

type winPoint struct {
	X int32
	Y int32
}

type winMsg struct {
	Hwnd     uintptr
	Message  uint32
	WParam   uintptr
	LParam   uintptr
	Time     uint32
	Pt       winPoint
	LPrivate uint32
}

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type dwmMargins struct {
	Left   int32
	Right  int32
	Top    int32
	Bottom int32
}

type win32WindowState struct {
	hwnd            uintptr
	chromium        *edge.Chromium
	canClose        func() bool
	pickMu          sync.Mutex
	pendingPick     *folderPickReq
	modeMu          sync.RWMutex
	mode            int
	hasSavedCompact bool
	savedCompactX   int
	savedCompactY   int
}

func (st *win32WindowState) allowClose() bool {
	if st == nil || st.canClose == nil {
		return true
	}
	return st.canClose()
}

func (st *win32WindowState) cancelPendingPick() {
	if st == nil {
		return
	}
	st.pickMu.Lock()
	req := st.pendingPick
	st.pendingPick = nil
	st.pickMu.Unlock()
	if req != nil {
		select {
		case req.ch <- folderPickResult{cancelled: true}:
		default:
		}
	}
}

var (
	win32StateMu   sync.RWMutex
	win32States    = map[uintptr]*win32WindowState{}
	wndClassOnce   sync.Once
	wndClassRegErr error
	wndProcPtr     = syscall.NewCallback(nativeWndProc)
)

type win32NativeWindow struct {
	hwnd atomic.Uintptr
}

func (w *win32NativeWindow) HWND() uintptr {
	return w.hwnd.Load()
}

func (w *win32NativeWindow) Close() {
	if h := w.hwnd.Load(); h != 0 {
		_, _, _ = procPostMessageW.Call(h, wmClose, 0, 0)
	}
}

func (w *win32NativeWindow) Pos() (int, int, bool) {
	h := w.hwnd.Load()
	if h == 0 {
		return 0, 0, false
	}
	win32StateMu.RLock()
	st := win32States[h]
	win32StateMu.RUnlock()
	if st != nil {
		st.modeMu.RLock()
		expanded, saved, sx, sy := st.mode != winModeCompact, st.hasSavedCompact, st.savedCompactX, st.savedCompactY
		st.modeMu.RUnlock()
		if expanded && saved {
			return sx, sy, true
		}
	}
	if iconic, _, _ := procIsIconic.Call(h); iconic != 0 {
		return 0, 0, false
	}
	var rc winRect
	if ok, _, _ := procGetWindowRect.Call(h, uintptr(unsafe.Pointer(&rc))); ok == 0 {
		return 0, 0, false
	}
	return int(rc.Left), int(rc.Top), true
}

func canRunNativeWebView() bool {
	ver, err := webviewloader.GetAvailableCoreWebView2BrowserVersionString("")
	return err == nil && strings.TrimSpace(ver) != ""
}

func enablePerMonitorV2DPI() {
	if procSetProcessDpiAwarenessContext.Find() == nil {
		// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = (DPI_AWARENESS_CONTEXT)-4
		_, _, _ = procSetProcessDpiAwarenessContext.Call(^uintptr(3))
	}
}

func scaleLogical(px int, dpi uint32) int {
	if dpi == 0 {
		dpi = 96
	}
	return (px*int(dpi) + 48) / 96
}

func systemDPI() uint32 {
	if procGetDpiForSystem.Find() == nil {
		if d, _, _ := procGetDpiForSystem.Call(); d > 0 {
			return uint32(d)
		}
	}
	return 96
}

func windowDPI(hwnd uintptr) uint32 {
	if hwnd != 0 && procGetDpiForWindow.Find() == nil {
		if d, _, _ := procGetDpiForWindow.Call(hwnd); d > 0 {
			return uint32(d)
		}
	}
	return systemDPI()
}

func parseSavedWindowPos(raw string) (int, int, bool) {
	parts := strings.Split(strings.TrimSpace(raw), ",")
	if len(parts) != 2 {
		return 0, 0, false
	}
	x, errX := strconv.Atoi(strings.TrimSpace(parts[0]))
	y, errY := strconv.Atoi(strings.TrimSpace(parts[1]))
	if errX != nil || errY != nil {
		return 0, 0, false
	}
	return x, y, true
}

func isPosOnVisibleVirtualScreen(x, y, w, h int) bool {
	vx, _, _ := procGetSystemMetrics.Call(smXVirtualScreen)
	vy, _, _ := procGetSystemMetrics.Call(smYVirtualScreen)
	vw, _, _ := procGetSystemMetrics.Call(smCXVirtualScreen)
	vh, _, _ := procGetSystemMetrics.Call(smCYVirtualScreen)
	left := int(int32(vx))
	top := int(int32(vy))
	width := int(int32(vw))
	height := int(int32(vh))
	if width <= 0 || height <= 0 {
		return false
	}
	right := left + width
	bottom := top + height
	// Require the title bar area to be comfortably reachable inside the virtual desktop.
	return x+w/2 >= left && x+w/2 <= right && y >= top-16 && y+40 <= bottom
}

func initialWindowOrigin(w, h int) (int, int) {
	if raw := strings.TrimSpace(os.Getenv(envGUIPos)); raw != "" {
		_ = os.Unsetenv(envGUIPos)
		if x, y, ok := parseSavedWindowPos(raw); ok && isPosOnVisibleVirtualScreen(x, y, w, h) {
			return x, y
		}
	}
	var work winRect
	if ok, _, _ := procSystemParametersInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&work)), 0); ok != 0 {
		workW := int(work.Right - work.Left)
		workH := int(work.Bottom - work.Top)
		x := int(work.Left) + (workW-w)/2
		y := int(work.Top) + (workH-h)/2
		return x, y
	}
	return 120, 80
}

func monitorWorkArea(hwnd uintptr) (winRect, bool) {
	if hwnd != 0 && procMonitorFromWindow.Find() == nil && procGetMonitorInfoW.Find() == nil {
		if hMon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultToNearest); hMon != 0 {
			mi := winMonitorInfo{CbSize: uint32(unsafe.Sizeof(winMonitorInfo{}))}
			if ok, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi))); ok != 0 && mi.RcWork.Right > mi.RcWork.Left && mi.RcWork.Bottom > mi.RcWork.Top {
				return mi.RcWork, true
			}
		}
	}
	var work winRect
	if ok, _, _ := procSystemParametersInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&work)), 0); ok != 0 && work.Right > work.Left && work.Bottom > work.Top {
		return work, true
	}
	return winRect{}, false
}

func computeExpandedWindowRect(curRect, workRect winRect, dpi uint32, maxZoom bool) (x, y, w, h int) {
	workW, workH := int(workRect.Right-workRect.Left), int(workRect.Bottom-workRect.Top)
	if workW <= 0 || workH <= 0 {
		return int(curRect.Left), int(curRect.Top), scaleLogical(auditLogicalWidth, dpi), scaleLogical(auditLogicalHeight, dpi)
	}
	if maxZoom {
		w, h = workW*96/100, workH*96/100
	} else {
		w = min(scaleLogical(auditLogicalWidth, dpi), workW*94/100)
		h = min(scaleLogical(auditLogicalHeight, dpi), workH*94/100)
	}
	w, h = max(1, min(w, workW)), max(1, min(h, workH))
	x = int(curRect.Left) + int(curRect.Right-curRect.Left)/2 - w/2
	y = int(curRect.Top) + int(curRect.Bottom-curRect.Top)/2 - h/2
	x = min(max(x, int(workRect.Left)), int(workRect.Right)-w)
	y = min(max(y, int(workRect.Top)), int(workRect.Bottom)-h)
	return x, y, w, h
}

func applyWindowMode(hwnd uintptr, st *win32WindowState, targetMode int) {
	if st == nil || hwnd == 0 || targetMode < winModeCompact || targetMode > winModeAuditMax {
		return
	}
	st.modeMu.RLock()
	curMode, hasSaved, savedX, savedY := st.mode, st.hasSavedCompact, st.savedCompactX, st.savedCompactY
	st.modeMu.RUnlock()

	if targetMode == winModeCompact {
		if curMode == winModeCompact {
			return
		}
		dpi := windowDPI(hwnd)
		w, h := scaleLogical(nativeLogicalWidth, dpi), scaleLogical(nativeLogicalHeight, dpi)
		x, y := initialWindowOrigin(w, h)
		if hasSaved && isPosOnVisibleVirtualScreen(savedX, savedY, w, h) {
			x, y = savedX, savedY
		}
		st.modeMu.Lock()
		st.mode, st.hasSavedCompact = winModeCompact, false
		st.modeMu.Unlock()
		_, _, _ = procSetWindowPos.Call(hwnd, 0, uintptr(x), uintptr(y), uintptr(w), uintptr(h), swpNoZOrder|swpFrameChg)
		if newDPI := windowDPI(hwnd); newDPI != dpi {
			w, h = scaleLogical(nativeLogicalWidth, newDPI), scaleLogical(nativeLogicalHeight, newDPI)
			_, _, _ = procSetWindowPos.Call(hwnd, 0, uintptr(x), uintptr(y), uintptr(w), uintptr(h), swpNoZOrder|swpFrameChg)
		}
	} else {
		var curRect winRect
		hasRect := false
		if ok, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&curRect))); ok != 0 {
			hasRect = true
		}
		st.modeMu.Lock()
		if curMode == winModeCompact && hasRect {
			st.savedCompactX, st.savedCompactY, st.hasSavedCompact = int(curRect.Left), int(curRect.Top), true
		}
		st.mode = targetMode
		st.modeMu.Unlock()
		workRect, _ := monitorWorkArea(hwnd)
		x, y, w, h := computeExpandedWindowRect(curRect, workRect, windowDPI(hwnd), targetMode == winModeAuditMax)
		_, _, _ = procSetWindowPos.Call(hwnd, 0, uintptr(x), uintptr(y), uintptr(w), uintptr(h), swpNoZOrder|swpFrameChg)
	}
	if st.chromium != nil {
		st.chromium.Resize()
		_ = st.chromium.NotifyParentWindowPositionChanged()
	}
}

func createIconFromICO(icoData []byte, targetSize int) uintptr {
	frame, ok := selectICOFrame(icoData, targetSize)
	if !ok || len(frame) == 0 {
		return 0
	}
	hIcon, _, _ := procCreateIconFromResourceEx.Call(
		uintptr(unsafe.Pointer(&frame[0])),
		uintptr(len(frame)),
		1,
		0x00030000,
		uintptr(targetSize),
		uintptr(targetSize),
		lrDefaultColor,
	)
	runtime.KeepAlive(frame)
	return hIcon
}

func registerNativeWindowClass(hInstance uintptr) error {
	wndClassOnce.Do(func() {
		className, err := windows.UTF16PtrFromString(nativeWindowClass)
		if err != nil {
			wndClassRegErr = err
			return
		}
		hCursor, _, _ := procLoadCursorW.Call(0, idcArrow)
		hIcon, _, _ := procLoadIconW.Call(hInstance, 1)
		hIconSm := hIcon
		if hIcon == 0 {
			bigSz, _, _ := procGetSystemMetrics.Call(smCXIcon)
			if bigSz == 0 {
				bigSz = 32
			}
			smSz, _, _ := procGetSystemMetrics.Call(smCXSmIcon)
			if smSz == 0 {
				smSz = 16
			}
			hIcon = createIconFromICO(appIconICO, int(bigSz))
			hIconSm = createIconFromICO(appIconICO, int(smSz))
			if hIcon == 0 {
				hIcon, _, _ = procLoadIconW.Call(0, idiApplication)
			}
			if hIconSm == 0 {
				hIconSm = hIcon
			}
		}
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			Style:         csHRedraw | csVRedraw,
			LpfnWndProc:   wndProcPtr,
			HInstance:     hInstance,
			HIcon:         hIcon,
			HIconSm:       hIconSm,
			HCursor:       hCursor,
			LpszClassName: className,
		}
		atom, _, callErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		runtime.KeepAlive(className)
		runtime.KeepAlive(&wc)
		if atom == 0 {
			wndClassRegErr = fmt.Errorf("RegisterClassExW failed: %w", callErr)
		}
	})
	return wndClassRegErr
}

func applyWin11FrameEffects(hwnd uintptr) {
	if procDwmSetWindowAttribute.Find() == nil {
		pref := uint32(dwmwcpRound)
		_, _, _ = procDwmSetWindowAttribute.Call(
			hwnd,
			dwmwaWindowCornerPreference,
			uintptr(unsafe.Pointer(&pref)),
			unsafe.Sizeof(pref),
		)
		runtime.KeepAlive(&pref)
	}
	if procDwmExtendFrameIntoClientArea.Find() == nil {
		m := dwmMargins{Left: 0, Right: 0, Top: 1, Bottom: 0}
		_, _, _ = procDwmExtendFrameIntoClientArea.Call(hwnd, uintptr(unsafe.Pointer(&m)))
		runtime.KeepAlive(&m)
	}
}

func nativeWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	win32StateMu.RLock()
	st := win32States[hwnd]
	win32StateMu.RUnlock()

	switch msg {
	case wmNCCalcSize:
		if wParam != 0 {
			return 0
		}
	case wmSize:
		if st != nil && st.chromium != nil {
			st.chromium.Resize()
		}
		return 0
	case wmMove, wmMoving:
		if st != nil && st.chromium != nil {
			_ = st.chromium.NotifyParentWindowPositionChanged()
		}
	case wmDPIChanged:
		if lParam != 0 {
			suggested := (*winRect)(*(*unsafe.Pointer)(unsafe.Pointer(&lParam)))
			_, _, _ = procSetWindowPos.Call(
				hwnd,
				0,
				uintptr(suggested.Left),
				uintptr(suggested.Top),
				uintptr(suggested.Right-suggested.Left),
				uintptr(suggested.Bottom-suggested.Top),
				swpNoZOrder|swpNoActivate,
			)
			if st != nil && st.chromium != nil {
				st.chromium.Resize()
			}
			return 0
		}
	case wmAppPickFolder:
		if st != nil {
			// Pop before Show to prevent modal-loop reentrancy racing with WM_DESTROY cleanup.
			st.pickMu.Lock()
			req := st.pendingPick
			st.pendingPick = nil
			st.pickMu.Unlock()
			if req != nil {
				res := showFolderDialogOnCurrentSTA(hwnd, req.initialDir, req.title)
				select {
				case req.ch <- res:
				default:
				}
			}
		}
		return 0
	case wmAppWindowMode:
		applyWindowMode(hwnd, st, int(wParam))
		return 0
	case wmClose:
		if st != nil && !st.allowClose() {
			if st.chromium != nil {
				st.chromium.Eval("window.__aoNotifyCloseBlocked && window.__aoNotifyCloseBlocked()")
			}
			return 0
		}
		_, _, _ = procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func runNativeWebView(opts nativeWindowOpts) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// WebView2 requires STA COM on the UI thread before environment/controller creation.
	const coinitApartmentThreaded = 0x2
	hr, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded)
	if hr == 0 || hr == 1 { // S_OK or S_FALSE
		defer func() { _, _, _ = procCoUninitialize.Call() }()
	}

	enablePerMonitorV2DPI()
	sweepStaleGUIProfiles(os.TempDir(), 24*60*60*1e9)

	hInstance, _, _ := procGetModuleHandleW.Call(0)
	if err := registerNativeWindowClass(hInstance); err != nil {
		return err
	}

	dpi := systemDPI()
	width := scaleLogical(nativeLogicalWidth, dpi)
	height := scaleLogical(nativeLogicalHeight, dpi)
	x, y := initialWindowOrigin(width, height)

	className, err := windows.UTF16PtrFromString(nativeWindowClass)
	if err != nil {
		return err
	}
	titlePtr, err := windows.UTF16PtrFromString(nativeWindowTitle)
	if err != nil {
		return err
	}

	hwnd, _, createErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsStyleFixed,
		uintptr(x),
		uintptr(y),
		uintptr(width),
		uintptr(height),
		0,
		0,
		hInstance,
		0,
	)
	runtime.KeepAlive(className)
	runtime.KeepAlive(titlePtr)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowExW failed: %w", createErr)
	}

	// Adjust size if the target monitor has a different DPI than the primary system DPI.
	winDPI := windowDPI(hwnd)
	if winDPI != dpi {
		width = scaleLogical(nativeLogicalWidth, winDPI)
		height = scaleLogical(nativeLogicalHeight, winDPI)
	}
	_, _, _ = procSetWindowPos.Call(hwnd, 0, uintptr(x), uintptr(y), uintptr(width), uintptr(height), swpNoZOrder|swpFrameChg)
	if hBig := createIconFromICO(appIconICO, scaleLogical(32, winDPI)); hBig != 0 {
		_, _, _ = procSendMessageW.Call(hwnd, wmSetIcon, iconBig, hBig)
		defer func() { _, _, _ = procDestroyIcon.Call(hBig) }()
	}
	if hSm := createIconFromICO(appIconICO, scaleLogical(16, winDPI)); hSm != 0 {
		_, _, _ = procSendMessageW.Call(hwnd, wmSetIcon, iconSmall, hSm)
		defer func() { _, _, _ = procDestroyIcon.Call(hSm) }()
	}
	applyWin11FrameEffects(hwnd)

	chromium := edge.NewChromium()
	chromium.DataPath = filepath.Join(os.TempDir(), "agent-onboard-wv2")
	chromium.Debug = os.Getenv("AGENT_ONBOARD_DEVTOOLS") == "1"
	chromium.SetErrorCallback(func(err error) {
		if err != nil && opts.OnError != nil {
			opts.OnError(err)
		}
	})

	allowedOrigin := ""
	if u, parseErr := url.Parse(opts.URL); parseErr == nil && u.Scheme != "" && u.Host != "" {
		allowedOrigin = strings.ToLower(u.Scheme + "://" + u.Host)
	}
	st := &win32WindowState{hwnd: hwnd, chromium: chromium, canClose: opts.CanClose}
	chromium.MessageCallback = func(message string, _ *edge.ICoreWebView2, args *edge.ICoreWebView2WebMessageReceivedEventArgs) {
		if allowedOrigin == "" || args == nil {
			return
		}
		src, srcErr := args.GetSource()
		if srcErr != nil {
			return
		}
		su, parseErr := url.Parse(src)
		if parseErr != nil || strings.ToLower(su.Scheme+"://"+su.Host) != allowedOrigin {
			return
		}
		switch strings.TrimSpace(message) {
		case "drag":
			_, _, _ = procReleaseCapture.Call()
			_, _, _ = procPostMessageW.Call(hwnd, wmNCLBtnDown, htCaption, 0)
		case "minimize":
			_, _, _ = procShowWindow.Call(hwnd, swMinimize)
		case "close":
			if !st.allowClose() {
				chromium.Eval("window.__aoNotifyCloseBlocked && window.__aoNotifyCloseBlocked()")
				return
			}
			_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
		case "open_github":
			_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", "https://github.com/dingjiai/agent-onboard").Start()
		case "window_compact":
			_, _, _ = procPostMessageW.Call(hwnd, wmAppWindowMode, winModeCompact, 0)
		case "window_audit":
			_, _, _ = procPostMessageW.Call(hwnd, wmAppWindowMode, winModeAudit, 0)
		case "window_audit_max":
			_, _, _ = procPostMessageW.Call(hwnd, wmAppWindowMode, winModeAuditMax, 0)
		}
	}

	win32StateMu.Lock()
	win32States[hwnd] = st
	win32StateMu.Unlock()

	winHandle := &win32NativeWindow{}
	winHandle.hwnd.Store(hwnd)

	embedSucceeded := false
	defer func() {
		chromium.ShuttingDown()
		if ctrl := chromium.GetController(); ctrl != nil {
			_ = ctrl.PutIsVisible(false)
			ctrl.Release()
		}
		winHandle.hwnd.Store(0)
		win32StateMu.Lock()
		delete(win32States, hwnd)
		win32StateMu.Unlock()
		st.cancelPendingPick()
		if opts.OnDestroyed != nil {
			opts.OnDestroyed()
		}
		if embedSucceeded && opts.OnClosed != nil {
			opts.OnClosed()
		}
	}()

	if !chromium.Embed(hwnd) {
		_, _, _ = procDestroyWindow.Call(hwnd)
		// Drain any WM_QUIT posted by WM_DESTROY so the thread message queue stays clean.
		var qMsg winMsg
		_, _, _ = procPeekMessageW.Call(uintptr(unsafe.Pointer(&qMsg)), 0, wmQuit, wmQuit, pmRemove)
		return errors.New(i18n.T("WebView2 Embed 初始化失败", "WebView2 Embed initialization failed"))
	}
	embedSucceeded = true

	if settings, sErr := chromium.GetSettings(); sErr == nil && settings != nil {
		_ = settings.PutIsStatusBarEnabled(false)
		_ = settings.PutIsZoomControlEnabled(false)
		if os.Getenv("AGENT_ONBOARD_DEVTOOLS") != "1" {
			_ = settings.PutAreDevToolsEnabled(false)
		}
	}
	chromium.SetBackgroundColour(245, 248, 252, 255)

	_, _, _ = procShowWindow.Call(hwnd, swShow)
	_, _, _ = procUpdateWindow.Call(hwnd)
	_, _, _ = procSetForegroundWindow.Call(hwnd)

	chromium.Resize()
	_ = chromium.Show()
	chromium.Focus()
	chromium.Navigate(opts.URL)

	if opts.OnReady != nil {
		opts.OnReady(winHandle)
	}

	var m winMsg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	return nil
}

func guiMutexName(appHome string) string {
	h := strings.TrimSpace(appHome)
	if h == "" {
		if resolved, err := state.AppHome(); err == nil {
			h = strings.TrimSpace(resolved)
		}
	}
	key := "default"
	if h != "" {
		abs, err := filepath.Abs(h)
		if err != nil {
			abs = filepath.Clean(h)
		}
		key = strings.ToLower(filepath.Clean(abs))
	}
	sum := sha256.Sum256([]byte(key))
	return `Local\agent-onboard-gui-` + hex.EncodeToString(sum[:8])
}

func acquireGUIInstanceLock(appHome string) (release func(), alreadyRunning bool, err error) {
	namePtr, err := windows.UTF16PtrFromString(guiMutexName(appHome))
	if err != nil {
		return nil, false, err
	}
	h, createErr := windows.CreateMutex(nil, false, namePtr)
	runtime.KeepAlive(namePtr)
	if errors.Is(createErr, windows.ERROR_ALREADY_EXISTS) {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return nil, true, nil
	}
	if createErr != nil {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return nil, false, createErr
	}
	return sync.OnceFunc(func() {
		_ = windows.CloseHandle(h)
	}), false, nil
}

func guiReopenEventName(appHome string) string {
	return guiMutexName(appHome) + "-reopen"
}

func startGUIBrowserReopenWatcher(appHome string, onReopen func()) (func(), error) {
	namePtr, err := windows.UTF16PtrFromString(guiReopenEventName(appHome))
	if err != nil {
		return nil, err
	}
	// Auto-reset, initially non-signaled event scoped to the current user session (Local\).
	reopenEv, createErr := windows.CreateEvent(nil, 0, 0, namePtr)
	runtime.KeepAlive(namePtr)
	if createErr != nil && !errors.Is(createErr, windows.ERROR_ALREADY_EXISTS) {
		if reopenEv != 0 {
			_ = windows.CloseHandle(reopenEv)
		}
		return nil, createErr
	}
	if errors.Is(createErr, windows.ERROR_ALREADY_EXISTS) {
		_ = windows.ResetEvent(reopenEv)
	}
	// Manual-reset anonymous stop event; placed at index 0 so shutdown takes priority.
	stopEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(reopenEv)
		return nil, err
	}

	done := make(chan struct{})
	handles := []windows.Handle{stopEv, reopenEv}
	go func() {
		defer close(done)
		for {
			ev, waitErr := windows.WaitForMultipleObjects(handles, false, windows.INFINITE)
			if waitErr != nil {
				return
			}
			switch ev {
			case windows.WAIT_OBJECT_0:
				return
			case windows.WAIT_OBJECT_0 + 1:
				if onReopen != nil {
					onReopen()
				}
			default:
				return
			}
		}
	}()

	return sync.OnceFunc(func() {
		_ = windows.SetEvent(stopEv)
		<-done
		_ = windows.CloseHandle(reopenEv)
		_ = windows.CloseHandle(stopEv)
	}), nil
}

func signalExistingGUIBrowserReopen(appHome string) bool {
	namePtr, err := windows.UTF16PtrFromString(guiReopenEventName(appHome))
	if err != nil {
		return false
	}
	h, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, namePtr)
	runtime.KeepAlive(namePtr)
	if err != nil || h == 0 {
		return false
	}
	defer func() { _ = windows.CloseHandle(h) }()
	return windows.SetEvent(h) == nil
}

func activateExistingGUIWindow() bool {
	classPtr, err := windows.UTF16PtrFromString(nativeWindowClass)
	if err != nil {
		return false
	}
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(classPtr)), 0)
	runtime.KeepAlive(classPtr)
	if hwnd == 0 {
		return false
	}
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		_, _, _ = procShowWindow.Call(hwnd, swRestore)
	} else {
		_, _, _ = procShowWindow.Call(hwnd, swShow)
	}
	_, _, _ = procSetForegroundWindow.Call(hwnd)
	return true
}
