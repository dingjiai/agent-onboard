//go:build windows

package main

import (
	"os/exec"
	"time"
)

func configureTimeoutCmd(cmd *exec.Cmd) {
	cmd.WaitDelay = 3 * time.Second
}
