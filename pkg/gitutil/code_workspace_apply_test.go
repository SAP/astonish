package gitutil

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func integrationFixture(t *testing.T) (string, *CodeWorkspaceManager, *WorkspaceRecord) {
	t.Helper()
	root, m := workspaceTestRepo(t)
	r, e := m.Create(context.Background(), WorkspaceCreateOptions{SourceDir: root})
	if e != nil {
		t.Fatal(e)
	}
	return root, m, r
}

// legacyApplyJournal seeds a pre-reintegration apply journal so recovery of
// legacy on-disk state stays covered after forward apply was removed.
func legacyApplyJournal(t *testing.T, root, id string, desired map[string]WorkspaceFileState) workspaceApplyJournal {
	t.Helper()
	s, e := inspectWorkspace(context.Background(), root)
	if e != nil {
		t.Fatal(e)
	}
	j := workspaceApplyJournal{Version: 1, WorkspaceID: id, TargetRoot: root, TargetHEAD: s.HEAD, TargetIndexDigest: s.IndexDigest}
	for path, want := range desired {
		cur, e := workspaceReadFile(root, path)
		if e != nil {
			t.Fatal(e)
		}
		j.Changes = append(j.Changes, WorkspaceChange{Path: path, Target: cur, Desired: want})
	}
	return j
}

func regular(data string) WorkspaceFileState {
	return WorkspaceFileState{Exists: true, Mode: 0100644, Data: []byte(data)}
}

func TestCodeWorkspaceApplyRecoveryJournal(t *testing.T) {
	root, m, r := integrationFixture(t)
	path := filepath.Join(m.root, r.Project.ID, "apply-journal.json")
	j := legacyApplyJournal(t, root, r.ID, map[string]WorkspaceFileState{"file.txt": regular("new\n")})
	if e := workspaceWriteJournal(path, j); e != nil {
		t.Fatal(e)
	}
	if e := workspaceInstallFile(root, "file.txt", j.Changes[0].Desired); e != nil {
		t.Fatal(e)
	}
	if e := m.RecoverApply(context.Background(), r.Project); e != nil {
		t.Fatal(e)
	}
	got, _ := os.ReadFile(filepath.Join(root, "file.txt"))
	if string(got) != "base\n" {
		t.Fatalf("preimage %q", got)
	}
	if _, e := os.Stat(path); !os.IsNotExist(e) {
		t.Fatal("journal retained", e)
	}
	// Independent external edits are never overwritten by recovery.
	if e := workspaceWriteJournal(path, j); e != nil {
		t.Fatal(e)
	}
	workspaceTestWrite(t, root, "file.txt", []byte("external"))
	if e := m.RecoverApply(context.Background(), r.Project); !errors.Is(e, ErrWorkspaceRecoveryRequired) {
		t.Fatal(e)
	}
	got, _ = os.ReadFile(filepath.Join(root, "file.txt"))
	if string(got) != "external" {
		t.Fatal("external edit lost")
	}
}

func TestCodeWorkspaceApplyRecoveryPreparedFiles(t *testing.T) {
	root, m, r := integrationFixture(t)
	dir := filepath.Join(root, "newdir")
	tmp := filepath.Join(dir, ".astonish-apply-test")
	j := legacyApplyJournal(t, root, r.ID, map[string]WorkspaceFileState{"newdir/file": regular("x")})
	j.CreatedDirs = []string{dir}
	j.Prepared = map[string]string{"newdir/file": tmp}
	path := filepath.Join(m.root, r.Project.ID, "apply-journal.json")
	if e := workspaceWriteJournal(path, j); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(dir, 0755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(tmp, []byte("prepared"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := m.RecoverApply(context.Background(), r.Project); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(dir); !os.IsNotExist(e) {
		t.Fatal("prepared data remains", e)
	}
}

func TestCodeWorkspaceApplyRecoveryBeforePreparation(t *testing.T) {
	root, m, r := integrationFixture(t)
	dir := filepath.Join(root, "newdir")
	nested := filepath.Join(dir, "nested")
	j := legacyApplyJournal(t, root, r.ID, map[string]WorkspaceFileState{"newdir/nested/file": regular("x")})
	j.CreatedDirs = []string{dir, nested}
	j.Prepared = map[string]string{"newdir/nested/file": filepath.Join(nested, ".astonish-apply-test")}
	path := filepath.Join(m.root, r.Project.ID, "apply-journal.json")
	for _, partiallyPrepared := range []bool{false, true} {
		if e := workspaceWriteJournal(path, j); e != nil {
			t.Fatal(e)
		}
		if partiallyPrepared {
			if e := os.Mkdir(dir, 0755); e != nil {
				t.Fatal(e)
			}
		}
		if e := m.RecoverApply(context.Background(), r.Project); e != nil {
			t.Fatal("recovery before complete directory preparation", e)
		}
		if _, e := os.Stat(dir); !os.IsNotExist(e) {
			t.Fatal("partial preparation remains", e)
		}
	}
}
