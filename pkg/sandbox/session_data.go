package sandbox

import (
	"context"
	"errors"
	"strings"
)

// Session data folder: a per-session directory on the session's existing
// durable storage (Kubernetes: the uppers PVC SubPath folder; Docker: the
// session's -overlay volume) bind-mounted into the sandbox root. It bypasses
// the fuse-overlayfs root, so it accepts overlay whiteout names (.wh.*) and
// its content is never part of the persisted upper, snapshots or
// environments. It survives pause/resume and is deleted with the session.
const (
	// SessionDataPath is the folder as seen inside the session.
	SessionDataPath = "/astonish/session-data"
	// SessionDataEnv is exported in login shells pointing at SessionDataPath.
	SessionDataEnv = "ASTONISH_SESSION_DATA"
	// SessionDataProfile is the profile.d script exporting SessionDataEnv.
	SessionDataProfile = "/etc/profile.d/astonish-session-data.sh"
)

// ErrSessionDataUnsupported is returned by wrappers whose backend has no
// session data folder.
var ErrSessionDataUnsupported = errors.New("sandbox: backend does not support a session data folder")

// SessionDataBackend binds the session data folder into a running session.
// Implementations must be idempotent: it is re-run after every container or
// pod (re)start.
type SessionDataBackend interface {
	PrepareSessionData(ctx context.Context, sessionID string) error
}

// SupportsSessionData reports whether b implements SessionDataBackend.
func SupportsSessionData(b Backend) (SessionDataBackend, bool) {
	if b == nil {
		return nil, false
	}
	sd, ok := b.(SessionDataBackend)
	return sd, ok
}

// SessionDataBindScript returns an idempotent shell script, run in the outer
// container's mount namespace, that binds source onto
// <rootfs>/astonish/session-data and writes the profile.d export.
func SessionDataBindScript(source, rootfs string) string {
	rootfs = strings.TrimRight(rootfs, "/")
	dst := rootfs + SessionDataPath
	profile := rootfs + SessionDataProfile
	var b strings.Builder
	b.WriteString("set -e\n")
	b.WriteString("src=" + sessionDataQuote(source) + "\n")
	b.WriteString("dst=" + sessionDataQuote(dst) + "\n")
	b.WriteString("mkdir -p \"$src\" \"$dst\"\n")
	b.WriteString("grep -qs \" $dst \" /proc/mounts || mount --bind \"$src\" \"$dst\"\n")
	b.WriteString("mkdir -p " + sessionDataQuote(rootfs+"/etc/profile.d") + "\n")
	b.WriteString("printf 'export " + SessionDataEnv + "=" + SessionDataPath + "\\n' > " + sessionDataQuote(profile) + "\n")
	return b.String()
}

func sessionDataQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
