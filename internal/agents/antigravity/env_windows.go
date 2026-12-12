//go:build windows

package antigravity

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

type winEnvStore interface {
	Get(name string) (string, bool, error)
	Set(name, value string) error
	Delete(name string) error
	SetProcessEnv(name, value string)
	UnsetProcessEnv(name string)
	Broadcast()
}

type envBaselineEntry struct {
	Existed bool   `json:"existed"`
	Value   string `json:"value,omitempty"`
}

type envBaseline struct {
	APIKey  envBaselineEntry `json:"gemini_api_key"`
	BaseURL envBaselineEntry `json:"google_gemini_base_url"`
}

var (
	winEnvStoreOverride winEnvStore
	modUser32           = windows.NewLazySystemDLL("user32.dll")
	procSendMsgTimeout  = modUser32.NewProc("SendMessageTimeoutW")
)

type windowsRegistryEnvStore struct{}

func (windowsRegistryEnvStore) Get(name string) (string, bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	defer k.Close()
	val, _, err := k.GetStringValue(name)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	return val, true, nil
}

func (windowsRegistryEnvStore) Set(name, value string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(name, value)
}

func (windowsRegistryEnvStore) Delete(name string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(name); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}

func (windowsRegistryEnvStore) SetProcessEnv(name, value string) { _ = os.Setenv(name, value) }
func (windowsRegistryEnvStore) UnsetProcessEnv(name string)      { _ = os.Unsetenv(name) }

func (windowsRegistryEnvStore) Broadcast() {
	if procSendMsgTimeout.Find() != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		envPtr, err := syscall.UTF16PtrFromString("Environment")
		if err != nil {
			return
		}
		var result uintptr
		_, _, _ = procSendMsgTimeout.Call(
			0xffff, // HWND_BROADCAST
			0x001A, // WM_SETTINGCHANGE
			0,
			uintptr(unsafe.Pointer(envPtr)),
			0x0002, // SMTO_ABORTIFHUNG
			250,
			uintptr(unsafe.Pointer(&result)),
		)
		runtime.KeepAlive(envPtr)
		runtime.KeepAlive(&result)
	}()
	select {
	case <-done:
	case <-time.After(1500 * time.Millisecond):
	}
}

func activeWinEnvStore() winEnvStore {
	if winEnvStoreOverride != nil {
		return winEnvStoreOverride
	}
	return windowsRegistryEnvStore{}
}

func projectPlatformEnv(configDir, backupDir, envPath string, isRestore bool) error {
	if projectPlatformEnvHook != nil {
		return projectPlatformEnvHook(configDir, backupDir, envPath, isRestore)
	}
	return projectWindowsEnv(backupDir, envPath, isRestore, activeWinEnvStore())
}

func projectWindowsEnv(backupDir, envPath string, isRestore bool, store winEnvStore) error {
	apiKey, baseURL, exists, err := readManagedEnvFile(envPath)
	if err != nil {
		return err
	}
	baselinePath := filepath.Join(backupDir, baselineFileName)

	if exists && strings.TrimSpace(apiKey) != "" {
		// Capture pre-takeover HKCU\Environment baseline once before first write.
		if _, statErr := os.Stat(baselinePath); errors.Is(statErr, os.ErrNotExist) {
			origKey, hadKey, gErr := store.Get(envKeyAPIKey)
			if gErr != nil {
				return gErr
			}
			origURL, hadURL, gErr := store.Get(envKeyBaseURL)
			if gErr != nil {
				return gErr
			}
			raw, mErr := json.MarshalIndent(envBaseline{
				APIKey:  envBaselineEntry{Existed: hadKey, Value: origKey},
				BaseURL: envBaselineEntry{Existed: hadURL, Value: origURL},
			}, "", "  ")
			if mErr != nil {
				return mErr
			}
			if wErr := fsutil.AtomicWriteFile(baselinePath, append(raw, '\n'), 0o600); wErr != nil {
				return wErr
			}
		}

		if err := store.Set(envKeyAPIKey, apiKey); err != nil {
			return err
		}
		store.SetProcessEnv(envKeyAPIKey, apiKey)

		trimmedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
		if trimmedBase == "" || strings.EqualFold(trimmedBase, DefaultBaseURL) {
			if err := store.Delete(envKeyBaseURL); err != nil {
				return err
			}
			store.UnsetProcessEnv(envKeyBaseURL)
		} else {
			if err := store.Set(envKeyBaseURL, baseURL); err != nil {
				return err
			}
			store.SetProcessEnv(envKeyBaseURL, baseURL)
		}
		store.Broadcast()
		return nil
	}

	// .agent-onboard.env is absent: restore pre-takeover baseline (or delete if not originally present).
	rawBase, rErr := os.ReadFile(baselinePath)
	if rErr != nil && !errors.Is(rErr, os.ErrNotExist) {
		return rErr
	}
	if rErr == nil {
		var base envBaseline
		if uErr := json.Unmarshal(rawBase, &base); uErr == nil {
			if err := restoreWinEnvVar(store, envKeyAPIKey, base.APIKey); err != nil {
				return err
			}
			if err := restoreWinEnvVar(store, envKeyBaseURL, base.BaseURL); err != nil {
				return err
			}
			if isRestore {
				_ = fsutil.RemoveAllWithRetry(baselinePath)
			}
			store.Broadcast()
			return nil
		}
	}
	// No baseline file existed: never delete unmanaged user variables.
	return nil
}

func restoreWinEnvVar(store winEnvStore, name string, orig envBaselineEntry) error {
	if orig.Existed {
		if err := store.Set(name, orig.Value); err != nil {
			return err
		}
		store.SetProcessEnv(name, orig.Value)
		return nil
	}
	if err := store.Delete(name); err != nil {
		return err
	}
	store.UnsetProcessEnv(name)
	return nil
}
