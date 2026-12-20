package docker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeRuntime(t *testing.T, body string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "args.log")
	script := filepath.Join(dir, "docker")
	content := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> '" + log + "'\n" + body + "\n"
	if err := os.WriteFile(script, []byte(content), 0o700); err != nil { // #nosec G306 -- test executable
		t.Fatal(err)
	}
	return script, log
}

func TestPrepareSessionDataExecsBindScript(t *testing.T) {
	script, log := fakeRuntime(t, "exit 0")
	db := &DockerBackend{cfg: Config{ContainerRuntimePath: script}}
	if err := db.PrepareSessionData(context.Background(), "abc"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(log) // #nosec G304 -- test temp file
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		"exec\n" + containerName("abc") + "\nsh\n-c\n",
		"src='/var/astonish/overlay/session-data'",
		"dst='/sandbox/rootfs/astonish/session-data'",
		"mount --bind",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("args missing %q:\n%s", want, got)
		}
	}

	failing, _ := fakeRuntime(t, "echo boom >&2; exit 3")
	db = &DockerBackend{cfg: Config{ContainerRuntimePath: failing}}
	err = db.PrepareSessionData(context.Background(), "abc")
	if err == nil || !strings.Contains(err.Error(), "sandbox/docker: prepare session data") {
		t.Fatalf("want wrapped error, got %v", err)
	}
}
