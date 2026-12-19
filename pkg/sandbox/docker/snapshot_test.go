package docker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/google/uuid"
)

func TestSnapshotExcludeArgs(t *testing.T) {
	args := captureTarArgs("c1", sandbox.DefaultSnapshotExcludes)
	joined := strings.Join(args, " ")
	for _, want := range []string{"--exclude=./tmp", "--exclude=./root/.bash_history", "--exclude=./var/lib/apt/lists", "--exclude=./etc/profile.d/zz-astonish-secrets.sh"} {
		if !strings.Contains(joined, want) {
			t.Errorf("tar argv missing %q: %s", want, joined)
		}
	}
	if args[len(args)-1] != "." || args[len(args)-2] != "-" {
		t.Errorf("tar argv tail = %v", args[len(args)-3:])
	}
	if got := strings.Join(captureTarArgs("c1", nil), " "); strings.Contains(got, "--exclude") {
		t.Errorf("nil excludes must not add args: %s", got)
	}
	if err := sandbox.ValidateSnapshotExcludes(sandbox.DefaultSnapshotExcludes); err != nil {
		t.Fatalf("defaults invalid: %v", err)
	}
	for _, bad := range []string{"", "/tmp", "../etc", "a/../../b", "-rf", "tmp;rm", "a b", "x'y"} {
		if err := sandbox.ValidateSnapshotExcludes([]string{bad}); err == nil {
			t.Errorf("exclude %q accepted", bad)
		}
	}
	if !snapshotExcluded("./tmp/x", []string{"tmp"}) || snapshotExcluded("./tmpx", []string{"tmp"}) {
		t.Error("snapshotExcluded prefix logic wrong")
	}
	got := parseSnapshotScan("./opt/conf\n./tmp/leak\n./root/.bash_history\n", sandbox.DefaultSnapshotExcludes)
	if len(got) != 1 || got[0] != "/opt/conf" {
		t.Errorf("parseSnapshotScan = %v", got)
	}
	if !strings.Contains(snapshotSizeScript([]string{"tmp"}), "'./tmp'") {
		t.Error("size script does not subtract excludes")
	}
}

func TestSnapshotSecretErrorHasNoValue(t *testing.T) {
	const secret = "sk-live-xyz123456"
	pats := snapshotPatterns([]string{secret, "{\n  \"clientsecret\": \"abcdefghijklmnop\",\n  \"a\": 1\n}", "abc"})
	if len(pats) != 2 || pats[0] != secret || pats[1] != `"clientsecret": "abcdefghijklmnop",` {
		t.Fatalf("patterns = %q", pats)
	}
	err := error(&sandbox.SnapshotSecretError{Paths: []string{"/opt/conf"}})
	if strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "/opt/conf") {
		t.Fatalf("error = %q", err)
	}
	var se *sandbox.SnapshotSecretError
	if !errors.As(err, &se) {
		t.Fatal("errors.As failed")
	}
	if strings.Contains(snapshotScanScript, secret) {
		t.Fatal("scan script must not embed values")
	}
}

// TestSnapshotLiveDocker snapshots a real session. Opt-in with
// ASTONISH_DOCKER_LIVE=1; skips without Docker, the sandbox image or @base.
func TestSnapshotLiveDocker(t *testing.T) {
	if os.Getenv("ASTONISH_DOCKER_LIVE") != "1" {
		t.Skip("set ASTONISH_DOCKER_LIVE=1 for the real Docker snapshot test")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("real Docker required")
	}
	if _, err := dockerCLI("version", "--format", "{{.Server.Version}}"); err != nil {
		t.Skip("Docker daemon unavailable")
	}
	image := os.Getenv("ASTONISH_SANDBOX_IMAGE")
	if image == "" {
		image = "ghcr.io/sap/astonish-sandbox-base:latest"
	}
	if _, err := dockerCLI("image", "inspect", "--format", "{{.Id}}", image); err != nil {
		t.Skipf("sandbox image %s not present locally", image)
	}
	layers := os.Getenv("ASTONISH_BOT_HOME_TEST_LAYERS")
	if layers == "" {
		home, _ := os.UserHomeDir()
		layers = filepath.Join(home, "Library", "Application Support", "astonish", "sandbox", "layers")
	}
	if _, err := os.Stat(filepath.Join(layers, sandbox.BaseTemplateID, "rootfs")); err != nil {
		t.Skipf("no @base layer under %s", layers)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", wd) // Docker Desktop cannot bind macOS private temp dirs
	root := t.TempDir()
	st, err := sandbox.NewLocalSessionStore(filepath.Join(root, "registry"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := New(Config{SandboxImage: image, Sessions: sandbox.NewSessionRegistryFromStore(st), LayersDir: layers, UppersDir: filepath.Join(root, "uppers"), OverlayMode: OverlayModeFuse})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	var made []string
	t.Cleanup(func() {
		c, stop := context.WithTimeout(context.Background(), 2*time.Minute)
		defer stop()
		_ = db.DestroySession(c, id)
		for _, l := range made {
			_ = os.RemoveAll(db.layerDir(l))
		}
	})
	if _, err := db.CreateSession(ctx, sandbox.SessionSpec{SessionID: id, Type: sandbox.SessionTypeChat, TemplateID: sandbox.BaseTemplateID, LayerChain: []string{sandbox.BaseTemplateID}}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := db.WaitForSessionReady(ctx, id); err != nil {
		t.Fatalf("ready: %v", err)
	}
	run := func(cmd string) {
		t.Helper()
		res, err := db.Exec(ctx, id, sandbox.ExecSpec{Command: []string{"/bin/sh", "-c", cmd}})
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("exec %q: %+v %v", cmd, res, err)
		}
	}
	run("mkdir -p /opt && echo keep > /opt/keep.txt && echo drop > /tmp/drop.txt && echo 'ls' > /root/.bash_history")

	opts := sandbox.SnapshotOptions{Exclude: sandbox.DefaultSnapshotExcludes}
	size, err := db.SnapshotSize(ctx, id, opts)
	if err != nil || size <= 0 {
		t.Fatalf("SnapshotSize = %d, %v", size, err)
	}
	t.Logf("snapshot size %d bytes", size)

	art, err := db.SnapshotSession(ctx, id, opts)
	if err != nil {
		t.Fatalf("SnapshotSession: %v", err)
	}
	made = append(made, art.LayerID)
	rootfs := db.layerRootfs(art.LayerID)
	if b, err := os.ReadFile(filepath.Join(rootfs, "opt", "keep.txt")); err != nil || strings.TrimSpace(string(b)) != "keep" {
		t.Fatalf("layer missing opt/keep.txt: %q %v", b, err)
	}
	for _, gone := range []string{"tmp/drop.txt", "root/.bash_history"} {
		if _, err := os.Lstat(filepath.Join(rootfs, gone)); err == nil {
			t.Errorf("layer must not contain %s", gone)
		}
	}

	const secret = "sk-live-xyz123456"
	run("echo 'token: " + secret + "' > /opt/conf && echo '" + secret + "' > /tmp/also")
	opts.Forbidden = []string{secret}
	_, err = db.SnapshotSession(ctx, id, opts)
	var se *sandbox.SnapshotSecretError
	if !errors.As(err, &se) {
		t.Fatalf("want SnapshotSecretError, got %v", err)
	}
	if len(se.Paths) != 1 || se.Paths[0] != "/opt/conf" {
		t.Fatalf("paths = %v", se.Paths)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatal("error leaks the value")
	}
}
