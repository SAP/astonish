//go:build windows

package engine

import (
	"os"
	"os/exec"
	"time"
)

const subprocessWaitDelay = 3 * time.Second

// killGroupOnCancel keeps the default (kill the process) on Windows.
func killGroupOnCancel(*exec.Cmd) {}

func startInGroup(*exec.Cmd) {}

func signalGroup(pid int, _ bool) {
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}
