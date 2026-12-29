//go:build !windows

package engine

import (
	"os/exec"
	"syscall"
	"time"
)

// subprocessWaitDelay bounds how long a cancelled git/lsof call waits for
// grandchildren still holding its output pipes.
const subprocessWaitDelay = 3 * time.Second

// killGroupOnCancel runs cmd in its own process group and kills the whole
// group when its context is cancelled (git's ssh / remote helpers included).
func killGroupOnCancel(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// startInGroup makes cmd the leader of a new process group, so stopping a
// service reaches everything it started (make, its recipe, the server).
func startInGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// signalGroup sends a terminate (or, with force, kill) signal to the
// process group led by pid.
func signalGroup(pid int, force bool) {
	sig := syscall.SIGTERM
	if force {
		sig = syscall.SIGKILL
	}
	_ = syscall.Kill(-pid, sig)
}
