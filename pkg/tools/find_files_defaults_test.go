package tools

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindFilesDefaultsPatternAndPathAlias(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := FindFiles(nil, FindFilesArgs{Path: dir})
	if err != nil {
		t.Fatalf("no pattern must list the directory: %v", err)
	}
	if res.SearchIn != dir && res.SearchIn != filepath.Clean(dir) {
		resolved, _ := filepath.EvalSymlinks(dir)
		if res.SearchIn != resolved {
			t.Fatalf("path alias ignored: searched %q", res.SearchIn)
		}
	}
	if len(res.Files) != 1 || res.Files[0].RelativePath != "a.txt" {
		t.Fatalf("files = %+v", res.Files)
	}
}
