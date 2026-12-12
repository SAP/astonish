//go:build linux

package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRenameNoReplaceAndExchange(t *testing.T) {
	dir := t.TempDir()
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	fd := int(d.Fd())
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("stage", "new")
	if err := renameNoReplace(fd, "stage", fd, "target"); err != nil {
		t.Fatal(err)
	}
	write("stage", "other")
	if err := renameNoReplace(fd, "stage", fd, "target"); !errors.Is(err, unix.EEXIST) {
		t.Fatalf("replaced existing target: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "target")); string(b) != "new" {
		t.Fatalf("target changed: %q", b)
	}
	if err := renameExchange(fd, "stage", "target"); err != nil {
		t.Fatal(err)
	}
	a, _ := os.ReadFile(filepath.Join(dir, "target"))
	b, _ := os.ReadFile(filepath.Join(dir, "stage"))
	if string(a) != "other" || string(b) != "new" {
		t.Fatalf("exchange post-state target=%q stage=%q", a, b)
	}
}
