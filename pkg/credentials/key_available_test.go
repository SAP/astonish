package credentials

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKeyAvailable(t *testing.T) {
	t.Setenv("ASTONISH_MASTER_KEY", "")
	dir := t.TempDir()
	if KeyAvailable(dir) {
		t.Fatal("no key file and no env key: want false")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("KeyAvailable created files: %v", entries)
	}
	if err := os.WriteFile(filepath.Join(dir, keyFileName), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !KeyAvailable(dir) {
		t.Fatal("key file present: want true")
	}
	t.Setenv("ASTONISH_MASTER_KEY", "00")
	if !KeyAvailable(t.TempDir()) {
		t.Fatal("env key set: want true")
	}
}
