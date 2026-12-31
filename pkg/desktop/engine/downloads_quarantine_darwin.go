//go:build darwin

package engine

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// quarantineXattr is the attribute macOS sets on a browser download.
const quarantineXattr = "com.apple.quarantine"

// markQuarantined sets com.apple.quarantine on a saved file, the equivalent
// of what a browser does for a download, so Gatekeeper checks agent-made
// files when they are first opened. The error carries no path.
func markQuarantined(path string) error {
	value := fmt.Sprintf("0081;%x;Astonish;", time.Now().Unix())
	return unix.Setxattr(path, quarantineXattr, []byte(value), 0)
}
