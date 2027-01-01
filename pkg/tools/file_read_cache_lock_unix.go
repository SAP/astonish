//go:build unix

package tools

import (
	"log/slog"
	"os"
	"syscall"
)

// lockCacheFile takes an exclusive advisory lock that serializes read cache
// saves across the node processes of parallel tool calls. On failure it logs
// and returns a no-op unlock: saving without the lock is the old behavior.
func lockCacheFile(path string) func() {
	// O_NOFOLLOW: the lock lives at a fixed /tmp path; never follow a
	// planted symlink.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600) // #nosec G304 -- fixed cache lock path
	if err != nil {
		slog.Warn("file_read_cache: cannot open lock file", "error", err)
		return func() {}
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		slog.Warn("file_read_cache: cannot lock cache file", "error", err)
		_ = f.Close()
		return func() {}
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
}
