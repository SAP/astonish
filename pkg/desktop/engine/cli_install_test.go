package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type recordingElevator struct {
	calls []string
	err   error
}

func (r *recordingElevator) Run(ctx context.Context, shell string) error {
	r.calls = append(r.calls, shell)
	if r.err != nil {
		return r.err
	}
	return shellElevator{}.Run(ctx, shell)
}

func fakeBundled(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "astonish")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'Version: 9.9.9-test'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	resolved, _ := filepath.EvalSymlinks(bin)
	return resolved
}

func testEnv(t *testing.T, elev Elevator) cliEnv {
	t.Helper()
	t.Setenv("PATH", t.TempDir()) // no astonish on PATH
	return cliEnv{bundled: fakeBundled(t), targetDir: filepath.Join(t.TempDir(), "bin"), goos: "darwin", elevator: elev, allowTransient: true}
}

func TestInstallCLIFreshAndIdempotent(t *testing.T) {
	ctx := context.Background()
	env := testEnv(t, nil)
	st := env.status(ctx)
	if st.OnPath || st.TargetExists || st.IsBundledLink {
		t.Fatalf("initial status = %+v", st)
	}
	st, err := env.install(ctx, InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !st.TargetExists || !st.TargetIsLink || !st.IsBundledLink {
		t.Fatalf("after install = %+v", st)
	}
	if got, _ := os.Readlink(st.TargetPath); got != env.bundled {
		t.Fatalf("link -> %q, want %q", got, env.bundled)
	}
	if _, err := env.install(ctx, InstallOptions{}); err != nil {
		t.Fatalf("second install: %v", err)
	}
}

func TestInstallCLIRefusesRegularFileWithoutReplace(t *testing.T) {
	ctx := context.Background()
	env := testEnv(t, nil)
	if err := os.MkdirAll(env.targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(env.targetDir, "astonish")
	if err := os.WriteFile(target, []byte("other"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := env.install(ctx, InstallOptions{}); !errors.Is(err, ErrTargetIsFile) {
		t.Fatalf("err = %v", err)
	}
	if data, _ := os.ReadFile(target); string(data) != "other" {
		t.Fatal("regular file was modified without replace")
	}
	st, err := env.install(ctx, InstallOptions{Replace: true})
	if err != nil {
		t.Fatal(err)
	}
	if !st.TargetIsLink || !st.IsBundledLink {
		t.Fatalf("after replace = %+v", st)
	}
}

func TestInstallCLIForeignLinkNeedsConfirmation(t *testing.T) {
	ctx := context.Background()
	env := testEnv(t, nil)
	_ = os.MkdirAll(env.targetDir, 0o755)
	other := filepath.Join(t.TempDir(), "brew-astonish")
	if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(env.targetDir, "astonish")
	if err := os.Symlink(other, target); err != nil {
		t.Fatal(err)
	}
	if _, err := env.install(ctx, InstallOptions{}); !errors.Is(err, ErrTargetIsForeignLink) {
		t.Fatalf("err = %v", err)
	}
	if got, _ := os.Readlink(target); got != other {
		t.Fatalf("foreign link changed without confirmation: %q", got)
	}
	st, err := env.install(ctx, InstallOptions{Replace: true})
	if err != nil || !st.IsBundledLink {
		t.Fatalf("st=%+v err=%v", st, err)
	}
}

func TestInstallCLIDanglingLinkIsReportedAndNeedsConfirmation(t *testing.T) {
	ctx := context.Background()
	env := testEnv(t, nil)
	_ = os.MkdirAll(env.targetDir, 0o755)
	if err := os.Symlink("/nonexistent/astonish", filepath.Join(env.targetDir, "astonish")); err != nil {
		t.Fatal(err)
	}
	st := env.status(ctx)
	if !st.TargetBroken || st.IsBundledLink {
		t.Fatalf("status = %+v", st)
	}
	if _, err := env.install(ctx, InstallOptions{}); !errors.Is(err, ErrTargetIsForeignLink) {
		t.Fatalf("err = %v", err)
	}
	if st, err := env.install(ctx, InstallOptions{Replace: true}); err != nil || !st.IsBundledLink || st.TargetBroken {
		t.Fatalf("st=%+v err=%v", st, err)
	}
}

func TestInstallCLINeverReplacesDirectory(t *testing.T) {
	ctx := context.Background()
	env := testEnv(t, nil)
	if err := os.MkdirAll(filepath.Join(env.targetDir, "astonish"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !env.status(ctx).TargetIsDir {
		t.Fatal("directory not reported")
	}
	for _, replace := range []bool{false, true} {
		if _, err := env.install(ctx, InstallOptions{Replace: replace}); !errors.Is(err, ErrTargetIsDirectory) {
			t.Fatalf("replace=%v err = %v", replace, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(env.targetDir, "astonish", "astonish")); err == nil {
		t.Fatal("created a link inside the directory")
	}
}

func TestInstallCLIRefusesTransientBundle(t *testing.T) {
	for _, p := range []string{
		"/private/var/folders/xy/T/AppTranslocation/1234-ABCD/d/Astonish.app/Contents/MacOS/astonish",
		"/Volumes/Astonish/Astonish.app/Contents/MacOS/astonish",
		"/var/folders/xy/T/tmp.123/astonish",
		"/tmp/astonish",
	} {
		if !isTransientBundlePath(p) {
			t.Fatalf("%s not transient", p)
		}
	}
	for _, p := range []string{"/Applications/Astonish.app/Contents/MacOS/astonish", "/Users/me/Applications/Astonish.app/Contents/MacOS/astonish"} {
		if isTransientBundlePath(p) {
			t.Fatalf("%s reported transient", p)
		}
	}
	env := testEnv(t, nil)
	env.allowTransient = false
	env.bundled = "/Volumes/Astonish/Astonish.app/Contents/MacOS/astonish"
	st, err := env.install(context.Background(), InstallOptions{Replace: true})
	if !errors.Is(err, ErrBundleNotInstalled) || !st.BundleTransient {
		t.Fatalf("st=%+v err=%v", st, err)
	}
	if _, err := os.Lstat(st.TargetPath); err == nil {
		t.Fatal("link created for a transient bundle")
	}
}

func TestElevatedLinkCommandGuardsTarget(t *testing.T) {
	cmd := elevatedLinkCommand("/usr/local/bin", "/Applications/A.app/astonish", "/usr/local/bin/astonish", false)
	if !strings.Contains(cmd, "[ ! -e '/usr/local/bin/astonish' ] && [ ! -L '/usr/local/bin/astonish' ]") {
		t.Fatalf("no absent-target guard: %s", cmd)
	}
	cmd = elevatedLinkCommand("/usr/local/bin", "/Applications/A.app/astonish", "/usr/local/bin/astonish", true)
	if !strings.Contains(cmd, "[ ! -d '/usr/local/bin/astonish' ]") {
		t.Fatalf("no directory guard: %s", cmd)
	}
	// The guard really blocks: a file that appears before the elevated step stays.
	dir := t.TempDir()
	target := filepath.Join(dir, "astonish")
	_ = os.WriteFile(target, []byte("late"), 0o755)
	if err := (shellElevator{}).Run(context.Background(), elevatedLinkCommand(dir, "/bin/sh", target, false)); err == nil {
		t.Fatal("guarded command replaced a file that appeared late")
	}
	if data, _ := os.ReadFile(target); string(data) != "late" {
		t.Fatal("late file modified")
	}
}

func TestInstallCLIUsesElevatorForUnwritableDir(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("permission test needs a non-root unix user")
	}
	ctx := context.Background()
	elev := &recordingElevator{}
	env := testEnv(t, elev)
	if err := os.MkdirAll(env.targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(env.targetDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(env.targetDir, 0o755) })

	elev.err = ErrCancelled
	if _, err := env.install(ctx, InstallOptions{}); !errors.Is(err, ErrCancelled) {
		t.Fatalf("cancel err = %v", err)
	}
	if len(elev.calls) != 1 || !strings.Contains(elev.calls[0], "ln -sfn '"+env.bundled+"'") {
		t.Fatalf("elevator calls = %v", elev.calls)
	}
	_ = os.Chmod(env.targetDir, 0o755) // the "admin" can write; the elevator runs as us
	elev.err = nil
	if _, err := env.install(ctx, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestInstallCLIUnsupportedOS(t *testing.T) {
	env := testEnv(t, nil)
	env.goos = "linux"
	if _, err := env.install(context.Background(), InstallOptions{}); !errors.Is(err, ErrUnsupportedOS) {
		t.Fatalf("err = %v", err)
	}
}

func TestCLIStatusDetectsPathBinary(t *testing.T) {
	ctx := context.Background()
	env := testEnv(t, nil)
	pathDir := t.TempDir()
	other := filepath.Join(pathDir, "astonish")
	if err := os.WriteFile(other, []byte("#!/bin/sh\nprintf '\\033[1mVersion:\\033[0m 1.2.3\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", pathDir)
	st := env.status(ctx)
	if !st.OnPath || st.IsBundledLink || st.PathVersion != "1.2.3" {
		t.Fatalf("status = %+v", st)
	}
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(env.bundled, other); err != nil {
		t.Fatal(err)
	}
	st = env.status(ctx)
	if !st.OnPath || !st.IsBundledLink || st.PathVersion != "9.9.9-test" {
		t.Fatalf("bundled on PATH status = %+v", st)
	}
}

// An app opened from Finder has launchd's minimal PATH; the status must find
// the CLI the user's terminal finds (Homebrew, ~/go/bin) through the
// login-shell environment.
func TestCLIStatusUsesLoginShellPath(t *testing.T) {
	ctx := context.Background()
	env := testEnv(t, nil)
	brewDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(brewDir, "astonish"), []byte("#!/bin/sh\necho 'Version: 3.9.7'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "/usr/bin:/bin:/usr/sbin:/sbin") // launchd's PATH: no astonish
	env.searchPath = func(context.Context) []string { return []string{"PATH=/usr/bin:" + brewDir} }
	st := env.status(ctx)
	if !st.OnPath || st.PathBinary != filepath.Join(brewDir, "astonish") || st.PathVersion != "3.9.7" || st.IsBundledLink {
		t.Fatalf("status = %+v", st)
	}
}

func TestShellAndAppleScriptQuoting(t *testing.T) {
	if got := shellQuote("/Apps/It's here"); got != `'/Apps/It'\''s here'` {
		t.Fatalf("shellQuote = %s", got)
	}
	if got := appleScriptString(`a "b" \c`); got != `"a \"b\" \\c"` {
		t.Fatalf("appleScriptString = %s", got)
	}
}
