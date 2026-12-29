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
