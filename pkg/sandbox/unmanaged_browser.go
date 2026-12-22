package sandbox

import "strings"

// Unmanaged sessions (Code Cloud) have no run supervisor. Their browser
// service is the fixed launch script run detached in the session's overlay;
// the processes outlive the exec that started them and are found again by
// name, so status, stop and restart work across turns and viewers. Shared by
// the Docker and Kubernetes backends.

const unmanagedBrowserProcs = `browser_pids() {
  for p in /proc/[0-9]*/cmdline; do
    [ -f "$p" ] || continue
    case "$(cat "${p%/cmdline}/comm" 2>/dev/null)" in
      Xkasmvnc) echo "${p%/cmdline}" | cut -d/ -f3 ;;
      chromium|chrome) tr '\0' ' ' < "$p" 2>/dev/null | grep -q remote-debugging-port && echo "${p%/cmdline}" | cut -d/ -f3 ;;
      socat) tr '\0' ' ' < "$p" 2>/dev/null | grep -q 'TCP-LISTEN:9222' && echo "${p%/cmdline}" | cut -d/ -f3 ;;
    esac
  done
}
`

// UnmanagedBrowserReadyMarker is printed by the launch script once the
// browser services are up.
const UnmanagedBrowserReadyMarker = "DONE: browser ready"

// UnmanagedBrowserStartScript launches the browser services detached: the
// script returns once they are up instead of parking on "sleep infinity".
func UnmanagedBrowserStartScript(vp Viewport) string {
	return strings.Replace(BackendBrowserLaunchScript(vp.W, vp.H), "exec sleep infinity\n", "exit 0\n", 1)
}

// UnmanagedBrowserStopScript kills the browser services (TERM, then KILL).
const UnmanagedBrowserStopScript = unmanagedBrowserProcs + `for p in $(browser_pids); do kill "$p" 2>/dev/null; done; sleep 1; for p in $(browser_pids); do kill -9 "$p" 2>/dev/null; done; true`

// UnmanagedBrowserCountScript prints how many browser service processes
// run; two or more means the service is running.
const UnmanagedBrowserCountScript = unmanagedBrowserProcs + `browser_pids | wc -l`
