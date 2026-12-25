package tools

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGrepSearchPathAlias(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hay\nneedle-alias-xyz\nhay\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := GrepSearch(nil, GrepSearchArgs{Pattern: "needle-alias-xyz", Path: dir})
	if err != nil {
		t.Fatalf("GrepSearch: %v", err)
	}
	wantDir, _ := filepath.Abs(dir)
	if result.SearchIn != wantDir {
		t.Fatalf("SearchIn = %q, want %q", result.SearchIn, wantDir)
	}
	if result.Total == 0 {
		t.Fatalf("expected a match, got none: %+v", result)
	}
}
