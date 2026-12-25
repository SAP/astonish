package sandbox

// ManagedOverlayCommand drops the legacy outer chroot wrapper from a command
// launched by the protected run supervisor. The supervisor already executes
// inside the composed overlay; running the wrapper there finds no nested
// /sandbox/rootfs and falls back to an interactive "bash -l" that discards the
// requested command and blocks on stdin (browser launch, CDP tunnel, recording).
func ManagedOverlayCommand(command []string) []string {
	if len(command) > 0 && command[0] == "/usr/local/bin/astonish-shell" {
		command = command[1:]
		if len(command) == 0 {
			return []string{"/bin/bash", "-l"}
		}
		if command[0] == "sh" || command[0] == "bash" {
			command = append([]string{"/bin/" + command[0]}, command[1:]...)
		}
	}
	return command
}

// RetainedBotHomeCommand applies cwd after entering the composed overlay.
// Callers must establish a retained binding and readiness first. Unlike the
// legacy image wrapper this command fails closed if the Bot's /workspace (its
// retained file storage) is not mounted. Positional arguments preserve
// command/cwd bytes without shell interpolation.
func RetainedBotHomeCommand(command []string, workDir string) []string {
	if workDir == "" {
		workDir = DefaultSessionWorkspaceMount
	}
	if len(command) > 0 && command[0] == "/usr/local/bin/astonish-shell" {
		command = command[1:]
	}
	if len(command) == 0 {
		command = []string{"/bin/bash", "-l"}
	}
	const script = `set -eu
mountpoint -q /sandbox/rootfs
mountpoint -q /sandbox/rootfs/workspace
exec chroot /sandbox/rootfs /bin/sh -c 'cd "$1" && shift && exec "$@"' home-exec "$@"`
	return append([]string{"/bin/sh", "-c", script, "home-exec", workDir}, command...)
}
