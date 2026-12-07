package install

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/dingjiai/agent-onboard/internal/state"
)

// CleanUninstall removes only managed tools and user PATH entries recorded in st.
func CleanUninstall(ctx context.Context, appHome string, st *state.State, pathStore PathStore) error {
	if st == nil {
		return nil
	}
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}

	if len(st.AddedPathEntries) > 0 {
		if err := RemoveUserPathEntries(pathStore, st.AddedPathEntries); err != nil {
			return fmt.Errorf("清理用户级 PATH 失败：%w", err)
		}
		st.AddedPathEntries = nil
	}

	if st.ManagedCodex || st.ManagedNpmDir != "" {
		codexInst := &CodexCLIInstaller{AppHome: appHome, State: st}
		if err := codexInst.Uninstall(ctx); err != nil {
			return err
		}
	}

	if st.ManagedNodeDir != "" {
		nodeInst := &NodeInstaller{AppHome: appHome, State: st}
		if err := nodeInst.Uninstall(ctx); err != nil {
			return err
		}
	}

	_ = os.RemoveAll(filepath.Join(appHome, "cache"))
	_ = os.RemoveAll(filepath.Join(appHome, "logs"))
	_ = os.Remove(filepath.Join(appHome, "state.json"))
	_ = os.Remove(appHome) // removes appHome if now empty
	return nil
}
