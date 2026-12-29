//go:build !windows

package engine

import "syscall"

func syscallMkfifo(path string) error { return syscall.Mkfifo(path, 0o600) }
