//go:build windows

package engine

import (
	"os/exec"
	"time"
)

const subprocessWaitDelay = 3 * time.Second

// killGroupOnCancel keeps the default (kill the process) on Windows.
func killGroupOnCancel(*exec.Cmd) {}
