//go:build windows

package launch

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	winAppModelPackagesSubkey = `Software\Classes\Local Settings\Software\Microsoft\Windows\CurrentVersion\AppModel\Repository\Packages`

	gwOwner        = 4
	wsExToolWindow = 0x00000080
	swRestore      = 9
)

var (
	modUser32Launch = windows.NewLazySystemDLL("user32.dll")

	procLaunchEnumWindows              = modUser32Launch.NewProc("EnumWindows")
	procLaunchGetWindowThreadProcessId = modUser32Launch.NewProc("GetWindowThreadProcessId")
	procLaunchIsWindowVisible          = modUser32Launch.NewProc("IsWindowVisible")
	procLaunchGetWindow                = modUser32Launch.NewProc("GetWindow")
	procLaunchGetWindowLongPtrW        = modUser32Launch.NewProc("GetWindowLongPtrW")
	procLaunchGetWindowLongW           = modUser32Launch.NewProc("GetWindowLongW")
	procLaunchGetWindowTextLengthW     = modUser32Launch.NewProc("GetWindowTextLengthW")
	procLaunchIsIconic                 = modUser32Launch.NewProc("IsIconic")
	procLaunchShowWindow               = modUser32Launch.NewProc("ShowWindow")
	procLaunchAllowSetForegroundWindow = modUser32Launch.NewProc("AllowSetForegroundWindow")
	procLaunchSetForegroundWindow      = modUser32Launch.NewProc("SetForegroundWindow")

	enumWndMu        sync.Mutex
	enumWndPIDSet    map[uint32]struct{}
	enumWndBestHWND  uintptr
	enumDesktopWndCB = syscall.NewCallback(enumDesktopWindowProc)
)

type appxManifestXML struct {
	Applications struct {
		Apps []struct {
			ID         string `xml:"Id,attr"`
			Executable string `xml:"Executable,attr"`
		} `xml:"Application"`
	} `xml:"Applications"`
}

func packageFamilyNameFromFullName(fullName string) (string, bool) {
	parts := strings.Split(strings.TrimSpace(fullName), "_")
	if len(parts) < 5 {
		return "", false
	}
	name := strings.TrimSpace(parts[0])
	pubID := strings.TrimSpace(parts[len(parts)-1])
	if name == "" || pubID == "" {
		return "", false
	}
	return name + "_" + pubID, true
}

func parseStoreAppFromManifest(data []byte) (appID, executable string, ok bool) {
	var m appxManifestXML
	if err := xml.Unmarshal(data, &m); err != nil {
		return "", "", false
	}
	var fallbackID, fallbackExe string
	for _, app := range m.Applications.Apps {
		id := strings.TrimSpace(app.ID)
		if id == "" {
			continue
		}
		exeRaw := strings.TrimSpace(app.Executable)
		exeLower := strings.ToLower(exeRaw)
		if strings.Contains(exeLower, "codex.exe") || strings.Contains(exeLower, "chatgpt.exe") {
			return id, exeRaw, true
		}
		if fallbackID == "" {
			fallbackID, fallbackExe = id, exeRaw
		}
	}
	if fallbackID != "" {
		return fallbackID, fallbackExe, true
	}
	return "", "", false
}

func parseFirstAppIDFromManifest(data []byte) (string, bool) {
	id, _, ok := parseStoreAppFromManifest(data)
	return id, ok
}

func resolveStorePackageInfo(pkgFullName string) (aumid, rootFolder, mainExe string, ok bool) {
	pfn, ok := packageFamilyNameFromFullName(pkgFullName)
	if !ok {
		return "", "", "", false
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, winAppModelPackagesSubkey+`\`+pkgFullName, registry.QUERY_VALUE)
	if err != nil {
		return "", "", "", false
	}
	defer k.Close()
	rf, valType, err := k.GetStringValue("PackageRootFolder")
	if err != nil || strings.TrimSpace(rf) == "" {
		return "", "", "", false
	}
	if valType == registry.EXPAND_SZ {
		if expanded, expErr := registry.ExpandString(rf); expErr == nil {
			rf = expanded
		}
	}
	rootFolder = filepath.Clean(strings.TrimSpace(rf))
	data, err := os.ReadFile(filepath.Join(rootFolder, "AppxManifest.xml"))
	if err != nil {
		return "", rootFolder, "", false
	}
	appID, exeRel, ok := parseStoreAppFromManifest(data)
	if !ok {
		return "", rootFolder, "", false
	}
	if exeRel != "" {
		mainExe = filepath.Clean(filepath.Join(rootFolder, exeRel))
	}
	return pfn + "!" + appID, rootFolder, mainExe, true
}

func resolveStoreAUMIDFromRegistry(pkgFullName string) (string, bool) {
	aumid, _, _, ok := resolveStorePackageInfo(pkgFullName)
	return aumid, ok
}

func matchRunningDesktopAppPath(procPath, location, rootFolder, mainExe string) bool {
	trimmedProc := strings.TrimSpace(procPath)
	trimmedLoc := strings.TrimSpace(location)
	if trimmedProc == "" || trimmedLoc == "" {
		return false
	}
	cleanProc := filepath.Clean(trimmedProc)
	if filepath.IsAbs(trimmedLoc) {
		return strings.EqualFold(cleanProc, filepath.Clean(trimmedLoc))
	}
	if _, ok := catalog.ExtractStorePackageInner(trimmedLoc); ok {
		if trimmedMain := strings.TrimSpace(mainExe); trimmedMain != "" {
			return strings.EqualFold(cleanProc, filepath.Clean(trimmedMain))
		}
		if trimmedRoot := strings.TrimSpace(rootFolder); trimmedRoot != "" {
			cleanRoot := strings.TrimRight(filepath.Clean(trimmedRoot), `\/`)
			if cleanRoot == "" {
				return false
			}
			prefix := strings.ToLower(cleanRoot) + `\`
			if !strings.HasPrefix(strings.ToLower(cleanProc), prefix) {
				return false
			}
			base := strings.ToLower(filepath.Base(cleanProc))
			return base == "codex.exe" || base == "chatgpt.exe"
		}
	}
	return false
}

func findRunningDesktopAppPIDs(location string) []uint32 {
	loc := strings.TrimSpace(location)
	if loc == "" {
		return nil
	}
	var rootFolder, mainExe string
	if pkgFullName, ok := catalog.ExtractStorePackageInner(loc); ok {
		_, rootFolder, mainExe, _ = resolveStorePackageInfo(pkgFullName)
		if rootFolder == "" && mainExe == "" {
			return nil
		}
	} else if !filepath.IsAbs(loc) {
		return nil
	}

	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snap, &entry); err != nil {
		return nil
	}

	selfPID := uint32(os.Getpid())
	buf := make([]uint16, 1024)
	var matched []uint32
	for {
		pid := entry.ProcessID
		if pid != 0 && pid != selfPID {
			if h, oErr := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid); oErr == nil {
				size := uint32(len(buf))
				qErr := windows.QueryFullProcessImageName(h, 0, &buf[0], &size)
				_ = windows.CloseHandle(h)
				if qErr == nil && size > 0 {
					procPath := windows.UTF16ToString(buf[:size])
					if matchRunningDesktopAppPath(procPath, loc, rootFolder, mainExe) {
						matched = append(matched, pid)
					}
				}
			}
		}
		if windows.Process32Next(snap, &entry) != nil {
			break
		}
	}
	return matched
}

func defaultIsDesktopAppRunning(location string) bool {
	if testing.Testing() {
		return false
	}
	return len(findRunningDesktopAppPIDs(location)) > 0
}

func getWindowExStyle(hwnd uintptr) uintptr {
	// GWL_EXSTYLE = -20
	gwlExStyle := ^uintptr(19)
	if procLaunchGetWindowLongPtrW.Find() == nil {
		v, _, _ := procLaunchGetWindowLongPtrW.Call(hwnd, gwlExStyle)
		return v
	}
	v, _, _ := procLaunchGetWindowLongW.Call(hwnd, gwlExStyle)
	return v
}

func enumDesktopWindowProc(hwnd, _ uintptr) uintptr {
	var pid uint32
	_, _, _ = procLaunchGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if _, ok := enumWndPIDSet[pid]; !ok {
		return 1
	}
	if vis, _, _ := procLaunchIsWindowVisible.Call(hwnd); vis == 0 {
		return 1
	}
	if owner, _, _ := procLaunchGetWindow.Call(hwnd, gwOwner); owner != 0 {
		return 1
	}
	if getWindowExStyle(hwnd)&wsExToolWindow != 0 {
		return 1
	}
	if titleLen, _, _ := procLaunchGetWindowTextLengthW.Call(hwnd); titleLen == 0 {
		return 1
	}
	enumWndBestHWND = hwnd
	return 0
}

func allowSetForeground(pids []uint32) {
	if len(pids) == 0 {
		return
	}
	for _, pid := range pids {
		_, _, _ = procLaunchAllowSetForegroundWindow.Call(uintptr(pid))
	}
}

func focusRunningDesktopApp(pids []uint32) bool {
	if len(pids) == 0 {
		return false
	}
	enumWndMu.Lock()
	enumWndPIDSet = make(map[uint32]struct{}, len(pids))
	for _, pid := range pids {
		enumWndPIDSet[pid] = struct{}{}
	}
	enumWndBestHWND = 0
	_, _, _ = procLaunchEnumWindows.Call(enumDesktopWndCB, 0)
	hwnd := enumWndBestHWND
	enumWndPIDSet = nil
	enumWndBestHWND = 0
	enumWndMu.Unlock()

	if hwnd == 0 {
		return false
	}
	allowSetForeground(pids)
	if iconic, _, _ := procLaunchIsIconic.Call(hwnd); iconic != 0 {
		_, _, _ = procLaunchShowWindow.Call(hwnd, swRestore)
	}
	_, _, _ = procLaunchSetForegroundWindow.Call(hwnd)
	return true
}

func resolveStoreAUMIDViaStartApps(ctx context.Context, pkgFullName string) (string, bool) {
	pfn, ok := packageFamilyNameFromFullName(pkgFullName)
	if !ok {
		return "", false
	}
	qCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	psScript := fmt.Sprintf(
		"Get-StartApps | Where-Object { $_.AppID -like %s } | Select-Object -First 1 -ExpandProperty AppID",
		cmdutil.QuotePowerShellLiteral(pfn+"!*"),
	)
	psExe := cmdutil.ResolveSystemExe(nil, `WindowsPowerShell\v1.0\powershell.exe`)
	baseEnv := sanitizePSBaseEnv(os.Environ())
	cmd, err := cmdutil.PrepareCommandWithBaseEnv(qCtx, psExe, []string{"-NoProfile", "-NonInteractive", "-Command", psScript}, baseEnv, nil)
	if err != nil {
		return "", false
	}
	out, err := cmdutil.Output(cmd)
	if err != nil {
		return "", false
	}
	aumid := strings.TrimSpace(string(out))
	if aumid == "" {
		return "", false
	}
	return aumid, true
}

func windowsSystemRoot() string {
	for _, k := range []string{"SystemRoot", "WINDIR"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return `C:\Windows`
}

func resolveExplorerExe(sysRoot string) (string, error) {
	root := filepath.Clean(strings.TrimSpace(sysRoot))
	if root == "" || root == "." || !filepath.IsAbs(root) {
		return "", errors.New(i18n.T("无法定位有效的 Windows 系统目录", "unable to locate a valid Windows system directory"))
	}
	exePath := filepath.Join(root, "explorer.exe")
	info, err := os.Lstat(exePath)
	if err != nil {
		return "", fmt.Errorf(i18n.T("未找到 explorer.exe：%w", "explorer.exe not found: %w"), err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf(i18n.T("拒绝执行非普通文件：%s", "refusing to execute non-regular file: %s"), exePath)
	}
	return exePath, nil
}

func defaultLaunchDesktopAppWithEnv(ctx context.Context, location string, env []string) (bool, error) {
	loc := strings.TrimSpace(location)
	if loc == "" {
		return false, errors.New(i18n.T("未找到桌面应用的安装路径", "desktop application path not found"))
	}
	var pids []uint32
	if !testing.Testing() {
		pids = findRunningDesktopAppPIDs(loc)
	}
	if len(pids) > 0 {
		if focusRunningDesktopApp(pids) {
			return true, nil
		}
		allowSetForeground(pids)
	}
	focusedExisting := len(pids) > 0

	if filepath.IsAbs(loc) {
		if info, err := os.Stat(loc); err == nil && !info.IsDir() {
			cmd := exec.Command(loc)
			if len(env) > 0 {
				cmd.Env = env
			}
			if err := cmd.Start(); err != nil {
				return false, err
			}
			_ = cmd.Process.Release()
			return focusedExisting, nil
		}
	}
	if pkgFullName, ok := catalog.ExtractStorePackageInner(loc); ok {
		aumid, found := resolveStoreAUMIDFromRegistry(pkgFullName)
		if !found {
			aumid, found = resolveStoreAUMIDViaStartApps(ctx, pkgFullName)
		}
		if !found {
			return false, fmt.Errorf(i18n.T("无法解析商店应用 %s 的启动入口（AppID）", "failed to resolve Store app launch entry (AppID) for %s"), pkgFullName)
		}
		explorerExe, err := resolveExplorerExe(windowsSystemRoot())
		if err != nil {
			return false, err
		}
		cmd := exec.Command(explorerExe, `shell:AppsFolder\`+aumid)
		if err := cmd.Start(); err != nil {
			return false, err
		}
		_ = cmd.Process.Release()
		return focusedExisting, nil
	}
	return false, fmt.Errorf(i18n.T("无法识别桌面应用启动路径：%s", "unrecognized desktop app launch path: %s"), loc)
}

func sanitizePSBaseEnv(base []string) []string {
	cleaned := cmdutil.UnsetEnv(base, "PSModulePath")
	modulesDir := filepath.Join(windowsSystemRoot(), "System32", "WindowsPowerShell", "v1.0", "Modules")
	if info, err := os.Stat(modulesDir); err == nil && info.IsDir() {
		cleaned = cmdutil.MergeEnv(cleaned, []string{"PSModulePath=" + modulesDir})
	}
	return cleaned
}
