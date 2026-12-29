package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRepositoryStoreAddListRemove(t *testing.T) {
	ctx := context.Background()
	store := NewRepositoryStore(t.TempDir())
	a := filepath.Join(t.TempDir(), "beta")
	b := filepath.Join(t.TempDir(), "alpha")
	for _, d := range []string{a, b} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ra, err := store.Add(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if ra.Name != "beta" || ra.IsGit || ra.Missing || ra.ID == "" {
		t.Fatalf("added = %+v", ra)
	}
	if _, err := store.Add(ctx, b); err != nil {
		t.Fatal(err)
	}
	list, err := store.List(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "alpha" || list[1].Name != "beta" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if err := store.Remove(ra.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Remove(ra.ID); !errors.Is(err, ErrRepoNotFound) {
		t.Fatalf("remove twice = %v", err)
	}
	if _, err := os.Stat(a); err != nil {
		t.Fatal("remove deleted the folder")
	}
}

func TestRepositoryStoreValidationAndDuplicates(t *testing.T) {
	ctx := context.Background()
	store := NewRepositoryStore(t.TempDir())
	for _, p := range []string{"", "relative/path", filepath.Join(t.TempDir(), "nope")} {
		if _, err := store.Add(ctx, p); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("Add(%q) = %v", p, err)
		}
	}
	file := filepath.Join(t.TempDir(), "f.txt")
	_ = os.WriteFile(file, []byte("x"), 0o600)
	if _, err := store.Add(ctx, file); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("file accepted: %v", err)
	}
	dir := t.TempDir()
	first, err := store.Add(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	dup, err := store.Add(ctx, dir+string(filepath.Separator)+".")
	if !errors.Is(err, ErrDuplicate) || dup.ID != first.ID {
		t.Fatalf("duplicate = %+v, %v", dup, err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err == nil {
		if _, err := store.Add(ctx, link); !errors.Is(err, ErrDuplicate) {
			t.Fatalf("symlink duplicate = %v", err)
		}
	}
}

func TestRepositoryStorePersistenceMissingAndMode(t *testing.T) {
	ctx := context.Background()
	cfg := t.TempDir()
	dir := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRepositoryStore(cfg).Add(ctx, dir); err != nil {
		t.Fatal(err)
	}
	store := NewRepositoryStore(cfg)
	info, err := os.Stat(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", info.Mode().Perm())
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	list, err := store.List(ctx)
	if err != nil || len(list) != 1 || !list[0].Missing {
		t.Fatalf("list after delete = %+v, %v", list, err)
	}
}

func TestRepositoryStoreGitDetails(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	run("commit", "-q", "--allow-empty", "-m", "init")
	run("remote", "add", "origin", "https://github.com/example/repo.git")
	store := NewRepositoryStore(t.TempDir())
	repo, err := store.Add(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !repo.IsGit || repo.Branch != "main" || repo.Remote != "https://github.com/example/repo.git" {
		t.Fatalf("repo = %+v", repo)
	}
}
