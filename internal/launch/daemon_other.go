//go:build !windows

package launch

import "os/exec"

func applyHiddenWindowAttr(_ *exec.Cmd) {}
