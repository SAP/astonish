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

// signalGroup kills the process pid. Windows has no process groups here, so
// only make itself is killed: a server its recipe started keeps running
// (stopping a whole process tree on Windows is not supported yet).
func signalGroup(pid int, _ bool) {
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}
