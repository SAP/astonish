package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// CLI install errors.
var (
	ErrTargetIsFile = errors.New("target_is_file")
	// ErrTargetIsForeignLink: the target is a symlink to another binary
	// (e.g. Homebrew's); replacing it needs explicit confirmation.
	ErrTargetIsForeignLink = errors.New("target_is_foreign_link")
	// ErrTargetIsDirectory: a directory named astonish exists; never replaced.
	ErrTargetIsDirectory = errors.New("target_is_directory")
	// ErrBundleNotInstalled: the app runs from a translocated, disk-image or
	// temporary location, so a link would break later.
	ErrBundleNotInstalled = errors.New("bundle_not_installed")
	// errTargetChanged: the target appeared between the check and the link.
	errTargetChanged   = errors.New("the install target changed; try again")
	ErrCancelled       = errors.New("cancelled")
	ErrUnsupportedOS   = errors.New("unsupported_os")
	errNoBundledBinary = errors.New("cannot resolve the bundled astonish binary")
)

const defaultCLIDir = "/usr/local/bin"

// CLIStatus reports whether the `astonish` command is available in terminals
// and whether it points at the binary bundled with the desktop app.
type CLIStatus struct {
	OnPath        bool   `json:"onPath"`
	PathBinary    string `json:"pathBinary"`
	PathVersion   string `json:"pathVersion"`
	IsBundledLink bool   `json:"isBundledLink"`
	BundledBinary string `json:"bundledBinary"`
	TargetPath    string `json:"targetPath"`
	TargetExists  bool   `json:"targetExists"`
	TargetIsLink  bool   `json:"targetIsLink"`
	// TargetIsDir reports a directory at the target path.
	TargetIsDir bool `json:"targetIsDir"`
	// TargetBroken reports a symlink at the target whose destination is gone.
	TargetBroken bool `json:"targetBroken"`
	// BundleTransient reports that the app runs from a location that will
	// not persist (App Translocation, a mounted disk image, a temp dir).
	BundleTransient bool `json:"bundleTransient"`
}

// InstallOptions controls InstallCLI.
type InstallOptions struct {
	// Replace allows replacing an existing target that is not our link (a
	// regular file or a foreign symlink). The UI sets it only after the user
	// explicitly confirmed.
	Replace bool `json:"replace"`
}

// Elevator runs a shell command with administrator rights.
type Elevator interface {
	Run(ctx context.Context, shell string) error
}

// cliEnv holds the inputs that tests override.
type cliEnv struct {
	bundled   string // resolved path of the running (bundled) binary
	targetDir string
	goos      string
	elevator  Elevator
	// allowTransient disables the transient-bundle guard (tests run the
	// binary from a temp dir).
	allowTransient bool
	// searchPath returns the environment whose PATH is used to look up `astonish` in. An app opened
	// from Finder inherits launchd's minimal PATH (/usr/bin:/bin:/usr/sbin:
	// /sbin), which misses Homebrew and ~/go/bin, so the default uses the
	// user's login-shell environment (what their terminal sees). nil = the
	// engine's own environment (tests).
	searchPath func(ctx context.Context) []string
}

func defaultCLIEnv() (cliEnv, error) {
	exe, err := os.Executable()
	if err != nil {
		return cliEnv{}, errNoBundledBinary
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	dir := strings.TrimSpace(os.Getenv("ASTONISH_DESKTOP_CLI_DIR"))
	if dir == "" {
		dir = defaultCLIDir
	}
	var elev Elevator = osascriptElevator{}
	if os.Getenv("ASTONISH_DESKTOP_FAKE_ELEVATOR") == "1" {
		elev = shellElevator{}
	}
	return cliEnv{
		bundled: exe, targetDir: dir, goos: runtime.GOOS, elevator: elev,
		allowTransient: os.Getenv("ASTONISH_DESKTOP_ALLOW_TRANSIENT_BUNDLE") == "1",
		searchPath:     LoginEnv,
	}, nil
}

func resolveLink(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func (e cliEnv) status(ctx context.Context) CLIStatus {
	s := CLIStatus{BundledBinary: e.bundled, TargetPath: filepath.Join(e.targetDir, "astonish")}
	s.BundleTransient = !e.allowTransient && isTransientBundlePath(e.bundled)
	if info, err := os.Lstat(s.TargetPath); err == nil {
		s.TargetExists = true
		s.TargetIsLink = info.Mode()&os.ModeSymlink != 0
		s.TargetIsDir = info.IsDir()
		if s.TargetIsLink {
			if _, err := os.Stat(s.TargetPath); err != nil {
				s.TargetBroken = true
			} else if resolveLink(s.TargetPath) == e.bundled {
				s.IsBundledLink = true
			}
		}
	}
	if p, ok := lookPathIn(e.searchEnv(ctx), "astonish"); ok {
		s.OnPath = true
		s.PathBinary = p
		if resolveLink(p) == e.bundled {
			s.IsBundledLink = true
		}
		s.PathVersion = binaryVersion(ctx, p)
	}
	return s
}

// searchEnv is the environment whose PATH is searched for `astonish`.
func (e cliEnv) searchEnv(ctx context.Context) []string {
	if e.searchPath == nil {
		return os.Environ()
	}
	return e.searchPath(ctx)
}

// binaryVersion returns the "Version:" value printed by `<bin> --version`.
func binaryVersion(ctx context.Context, bin string) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.Env = append(os.Environ(), "NO_COLOR=1")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = stripANSI(strings.TrimSpace(line))
		if v, ok := strings.CutPrefix(line, "Version:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] < '@' || s[j] > '~') {
				j++
			}
			i = j
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// install links <targetDir>/astonish to the bundled binary.
func (e cliEnv) install(ctx context.Context, opts InstallOptions) (CLIStatus, error) {
	st := e.status(ctx)
	if e.goos != "darwin" {
		return st, ErrUnsupportedOS
	}
	if e.bundled == "" {
		return st, errNoBundledBinary
	}
	if st.BundleTransient {
		return st, ErrBundleNotInstalled
	}
	if st.TargetIsLink && !st.TargetBroken && resolveLink(st.TargetPath) == e.bundled {
		return st, nil
	}
	if st.TargetIsDir {
		return st, ErrTargetIsDirectory
	}
	if st.TargetExists && !opts.Replace {
		// Any existing target that is not our link needs confirmation,
		// including foreign or dangling symlinks (e.g. Homebrew's).
		if st.TargetIsLink {
			return st, ErrTargetIsForeignLink
		}
		return st, ErrTargetIsFile
	}
	if dirWritable(e.targetDir) {
		if err := linkDirect(e.bundled, st.TargetPath, opts.Replace); err != nil {
			if errors.Is(err, os.ErrExist) {
				return e.status(ctx), errTargetChanged
			}
			return st, err
		}
	} else {
		cmd := elevatedLinkCommand(e.targetDir, e.bundled, st.TargetPath, opts.Replace)
		if e.elevator == nil {
			return st, errors.New("administrator rights are required")
		}
		if err := e.elevator.Run(ctx, cmd); err != nil {
			return st, err
		}
	}
	return e.status(ctx), nil
}

func dirWritable(dir string) bool {
	info, err := os.Stat(dir)
	if err != nil {
		// Missing: writable if the parent is.
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		return dirWritable(parent)
	}
	if !info.IsDir() {
		return false
	}
	f, err := os.CreateTemp(dir, ".astonish-write-test-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// isTransientBundlePath reports bundle locations that do not survive a
// reboot, eject or cleanup: macOS App Translocation, mounted disk images and
// temporary directories.
func isTransientBundlePath(p string) bool {
	if p == "" {
		return false
	}
	if strings.Contains(p, "/AppTranslocation/") || strings.HasPrefix(p, "/Volumes/") {
		return true
	}
	for _, tmp := range []string{"/private/var/folders/", "/var/folders/", "/tmp/", "/private/tmp/"} {
		if strings.HasPrefix(p, tmp) {
			return true
		}
	}
	return false
}

// elevatedLinkCommand builds the shell command run with administrator rights.
// It re-checks the target inside the same shell (TOCTOU guard): without
// replace the target must still be absent; a directory is never replaced.
func elevatedLinkCommand(dir, bundled, target string, replace bool) string {
	t := shellQuote(target)
	guard := fmt.Sprintf("{ [ ! -d %s ] || [ -L %s ]; }", t, t)
	if !replace {
		guard = fmt.Sprintf("[ ! -e %s ] && [ ! -L %s ]", t, t)
	}
	return fmt.Sprintf("mkdir -p %s && %s && ln -sfn %s %s", shellQuote(dir), guard, shellQuote(bundled), t)
}

// linkDirect creates target -> bundled. Without replace it uses a plain
// symlink(2), which fails if anything appeared at target in the meantime.
func linkDirect(bundled, target string, replace bool) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if !replace {
		return os.Symlink(bundled, target)
	}
	if info, err := os.Lstat(target); err == nil && info.IsDir() {
		return ErrTargetIsDirectory
	}
	tmp := target + ".astonish-tmp"
	_ = os.Remove(tmp)
	if err := os.Symlink(bundled, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// shellQuote wraps s in single quotes for /bin/sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// osascriptElevator shows the standard macOS administrator prompt.
type osascriptElevator struct{}

func (osascriptElevator) Run(ctx context.Context, shell string) error {
	script := fmt.Sprintf("do shell script %s with administrator privileges", appleScriptString(shell))
	out, err := exec.CommandContext(ctx, "osascript", "-e", script).CombinedOutput()
	if err != nil {
		if strings.Contains(string(out), "User canceled") || strings.Contains(string(out), "-128") {
			return ErrCancelled
		}
		return fmt.Errorf("install failed: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// appleScriptString quotes s as an AppleScript string literal.
func appleScriptString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

// shellElevator runs the command without a prompt. Tests only
// (ASTONISH_DESKTOP_FAKE_ELEVATOR=1).
type shellElevator struct{}

func (shellElevator) Run(ctx context.Context, shell string) error {
	out, err := exec.CommandContext(ctx, "sh", "-c", shell).CombinedOutput()
	if err != nil {
		return fmt.Errorf("install failed: %s", strings.TrimSpace(string(out)))
	}
	return nil
}
