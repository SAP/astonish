package gitutil

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func reintegrateFixture(t *testing.T) (string, *CodeWorkspaceManager, *WorkspaceRecord, string) {
	t.Helper()
	root, m, r := integrationFixture(t)
	return root, m, r, workspaceCurrentBranch(context.Background(), root)
}

func mustPrepare(t *testing.T, m *CodeWorkspaceManager, r *WorkspaceRecord) ReintegrationState {
	t.Helper()
	st, e := m.PrepareReintegration(context.Background(), r.Project, r.ID)
	if e != nil {
		t.Fatal(e)
	}
	return st
}

func commitAll(t *testing.T, dir, msg string) string {
	t.Helper()
	workspaceTestGit(t, dir, "add", "-A")
	workspaceTestGit(t, dir, "commit", "-m", msg)
	return workspaceTestGit(t, dir, "rev-parse", "HEAD")
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	return string(b)
}

func TestCreateUsesManagedBranch(t *testing.T) {
	root, _, r, branch := reintegrateFixture(t)
	if !strings.HasPrefix(r.WorkspaceBranch, WorkspaceBranchPrefix) || r.WorkspaceBranch != WorkspaceBranchPrefix+r.ID[:8] {
		t.Fatal("unexpected workspace branch", r.WorkspaceBranch)
	}
	if r.SourceBranch == "" || r.SourceBranch != branch {
		t.Fatal("source branch not recorded", r.SourceBranch, branch)
	}
	if workspaceCurrentBranch(context.Background(), r.Root) != r.WorkspaceBranch {
		t.Fatal("worktree not on managed branch")
	}
	if workspaceCurrentBranch(context.Background(), root) != branch {
		t.Fatal("original branch changed")
	}
}

func TestReintegrateCleanSquash(t *testing.T) {
	ctx := context.Background()
	root, m, r, branch := reintegrateFixture(t)
	workspaceTestWrite(t, r.Root, "feature.txt", []byte("feature\n"))
	workspaceTestGit(t, r.Root, "add", "feature.txt")
	workspaceTestGit(t, r.Root, "commit", "-m", "one")
	workspaceTestWrite(t, r.Root, "feature2.txt", []byte("uncommitted in workspace\n"))
	before := workspaceTestGit(t, root, "rev-parse", "HEAD")
	st := mustPrepare(t, m, r)
	if st.Phase != ReintegrateReady || len(st.TargetDirty) != 0 || st.SourceBranch != branch {
		t.Fatalf("prepare %+v", st)
	}
	done, e := m.FinishReintegration(ctx, r.Project, r.ID, ReintegrationFinishOptions{Message: "Add feature", ExpectedSourceTip: st.SourceTip})
	if e != nil {
		t.Fatal(e)
	}
	if done.Phase != ReintegrateDone || done.Subject != "Add feature" {
		t.Fatalf("finish %+v", done)
	}
	if n := workspaceTestGit(t, root, "rev-list", "--count", before+"..HEAD"); n != "1" {
		t.Fatal("expected exactly one squash commit, got", n)
	}
	if readFile(t, filepath.Join(root, "feature2.txt")) != "uncommitted in workspace\n" || readFile(t, filepath.Join(root, "feature.txt")) != "feature\n" {
		t.Fatal("squash missing workspace work")
	}
	if workspaceTestGit(t, r.Root, "rev-parse", "HEAD") != workspaceTestGit(t, root, "rev-parse", "HEAD") {
		t.Fatal("workspace not synced to source tip")
	}
	if workspaceTestGit(t, root, "status", "--porcelain") != "" {
		t.Fatal("original checkout left dirty")
	}
	// A second reintegration has nothing to do.
	if st = mustPrepare(t, m, r); st.Phase != ReintegrateNoChanges {
		t.Fatal("expected no changes", st)
	}
}

func TestReintegrateNoChanges(t *testing.T) {
	_, m, r, _ := reintegrateFixture(t)
	if st := mustPrepare(t, m, r); st.Phase != ReintegrateNoChanges {
		t.Fatal(st)
	}
}

func TestReintegrateWorkspaceConflictResolveContinue(t *testing.T) {
	ctx := context.Background()
	root, m, r, _ := reintegrateFixture(t)
	workspaceTestWrite(t, r.Root, "file.txt", []byte("workspace\n"))
	commitAll(t, r.Root, "ws")
	workspaceTestWrite(t, root, "file.txt", []byte("source\n"))
	commitAll(t, root, "src")
	st := mustPrepare(t, m, r)
	if st.Phase != ReintegrateWorkspaceConflicts || len(st.Conflicts) != 1 || st.Conflicts[0] != "file.txt" {
		t.Fatalf("expected conflict %+v", st)
	}
	if readFile(t, filepath.Join(root, "file.txt")) != "source\n" {
		t.Fatal("original touched during workspace conflict")
	}
	// The agent resolves the conflict in the workspace and stages it.
	workspaceTestWrite(t, r.Root, "file.txt", []byte("source\nworkspace\n"))
	workspaceTestGit(t, r.Root, "add", "file.txt")
	st = mustPrepare(t, m, r)
	if st.Phase != ReintegrateReady {
		t.Fatalf("expected ready %+v", st)
	}
	done, e := m.FinishReintegration(ctx, r.Project, r.ID, ReintegrationFinishOptions{Message: "resolved", ExpectedSourceTip: st.SourceTip})
	if e != nil || done.Phase != ReintegrateDone {
		t.Fatal(e, done)
	}
	if readFile(t, filepath.Join(root, "file.txt")) != "source\nworkspace\n" {
		t.Fatal("resolution not reintegrated")
	}
}

func TestReintegrateMarkersRemainBlocks(t *testing.T) {
	root, m, r, _ := reintegrateFixture(t)
	workspaceTestWrite(t, r.Root, "file.txt", []byte("workspace\n"))
	commitAll(t, r.Root, "ws")
	workspaceTestWrite(t, root, "file.txt", []byte("source\n"))
	commitAll(t, root, "src")
	if st := mustPrepare(t, m, r); st.Phase != ReintegrateWorkspaceConflicts {
		t.Fatal(st)
	}
	// Staged, but markers remain: must not conclude the merge.
	workspaceTestGit(t, r.Root, "add", "file.txt")
	st := mustPrepare(t, m, r)
	if st.Phase != ReintegrateWorkspaceConflicts || len(st.Conflicts) != 1 {
		t.Fatalf("markers accepted %+v", st)
	}
}

func TestReintegrateSourceMoved(t *testing.T) {
	ctx := context.Background()
	root, m, r, _ := reintegrateFixture(t)
	workspaceTestWrite(t, r.Root, "feature.txt", []byte("f\n"))
	st := mustPrepare(t, m, r)
	workspaceTestWrite(t, root, "late.txt", []byte("late\n"))
	commitAll(t, root, "late")
	if _, e := m.FinishReintegration(ctx, r.Project, r.ID, ReintegrationFinishOptions{Message: "x", ExpectedSourceTip: st.SourceTip}); !errors.Is(e, ErrReintegrateSourceMoved) {
		t.Fatal(e)
	}
	st = mustPrepare(t, m, r)
	if st.Phase != ReintegrateReady {
		t.Fatal(st)
	}
	if _, e := m.FinishReintegration(ctx, r.Project, r.ID, ReintegrationFinishOptions{Message: "x", ExpectedSourceTip: st.SourceTip}); e != nil {
		t.Fatal(e)
	}
}

func TestReintegrateNeedsStash(t *testing.T) {
	ctx := context.Background()
	root, m, r, _ := reintegrateFixture(t)
	workspaceTestWrite(t, r.Root, "feature.txt", []byte("f\n"))
	workspaceTestWrite(t, root, "file.txt", []byte("user edit\n"))
	head := workspaceTestGit(t, root, "rev-parse", "HEAD")
	st := mustPrepare(t, m, r)
	if len(st.TargetDirty) != 1 || st.TargetDirty[0] != "file.txt" {
		t.Fatal(st)
	}
	if _, e := m.FinishReintegration(ctx, r.Project, r.ID, ReintegrationFinishOptions{Message: "x", ExpectedSourceTip: st.SourceTip}); !errors.Is(e, ErrReintegrateNeedsStash) {
		t.Fatal(e)
	}
	if workspaceTestGit(t, root, "rev-parse", "HEAD") != head || readFile(t, filepath.Join(root, "file.txt")) != "user edit\n" {
		t.Fatal("original changed without permission")
	}
	if workspaceTestGit(t, root, "stash", "list") != "" {
		t.Fatal("stashed without permission")
	}
}

func TestReintegrateStashPopClean(t *testing.T) {
	ctx := context.Background()
	root, m, r, _ := reintegrateFixture(t)
	workspaceTestWrite(t, r.Root, "feature.txt", []byte("f\n"))
	workspaceTestWrite(t, root, "file.txt", []byte("user edit\n"))
	workspaceTestWrite(t, root, "untracked.txt", []byte("mine\n"))
	st := mustPrepare(t, m, r)
	done, e := m.FinishReintegration(ctx, r.Project, r.ID, ReintegrationFinishOptions{Message: "feature", AllowStash: true, ExpectedSourceTip: st.SourceTip})
	if e != nil || done.Phase != ReintegrateDone || done.StashRef != "" {
		t.Fatal(e, done)
	}
	if readFile(t, filepath.Join(root, "file.txt")) != "user edit\n" || readFile(t, filepath.Join(root, "untracked.txt")) != "mine\n" {
		t.Fatal("uncommitted work lost")
	}
	if workspaceTestGit(t, root, "stash", "list") != "" {
		t.Fatal("stash retained")
	}
	if pending, _ := m.HasPendingReintegration(r.Project, r.ID); pending {
		t.Fatal("journal retained")
	}
	if workspaceTestGit(t, root, "show", "--name-only", "--format=", "HEAD") != "feature.txt" {
		t.Fatal("commit contains user's uncommitted work")
	}
}

func TestReintegrateStashPopConflictComplete(t *testing.T) {
	ctx := context.Background()
	root, m, r, _ := reintegrateFixture(t)
	workspaceTestWrite(t, r.Root, "file.txt", []byte("workspace\n"))
	workspaceTestWrite(t, root, "file.txt", []byte("user edit\n"))
	st := mustPrepare(t, m, r)
	pop, e := m.FinishReintegration(ctx, r.Project, r.ID, ReintegrationFinishOptions{Message: "ws", AllowStash: true, ExpectedSourceTip: st.SourceTip})
	if e != nil || pop.Phase != ReintegratePopConflicts || len(pop.Conflicts) != 1 || pop.StashRef == "" {
		t.Fatal(e, pop)
	}
	if pending, _ := m.HasPendingReintegration(r.Project, r.ID); !pending {
		t.Fatal("journal missing")
	}
	// Prepare resumes the pending pop instead of starting over.
	if again := mustPrepare(t, m, r); again.Phase != ReintegratePopConflicts {
		t.Fatal(again)
	}
	// Unresolved markers keep the stash.
	if still, e := m.CompleteStashPop(ctx, r.Project, r.ID); e != nil || still.Phase != ReintegratePopConflicts {
		t.Fatal(e, still)
	}
	if workspaceTestGit(t, root, "stash", "list") == "" {
		t.Fatal("stash dropped with markers")
	}
	workspaceTestWrite(t, root, "file.txt", []byte("workspace\nuser edit\n"))
	done, e := m.CompleteStashPop(ctx, r.Project, r.ID)
	if e != nil || done.Phase != ReintegrateDone {
		t.Fatal(e, done)
	}
	if workspaceTestGit(t, root, "stash", "list") != "" {
		t.Fatal("stash retained")
	}
	if pending, _ := m.HasPendingReintegration(r.Project, r.ID); pending {
		t.Fatal("journal retained")
	}
	if workspaceTestGit(t, root, "diff", "--cached", "--name-only") != "" {
		t.Fatal("user edit left staged")
	}
	if strings.TrimSpace(workspaceTestGit(t, root, "status", "--porcelain")) != "M file.txt" {
		t.Fatal("user edit not uncommitted", workspaceTestGit(t, root, "status", "--porcelain"))
	}
}

func TestReintegrateWrongBranch(t *testing.T) {
	root, m, r, _ := reintegrateFixture(t)
	workspaceTestWrite(t, r.Root, "feature.txt", []byte("f\n"))
	workspaceTestGit(t, root, "switch", "-c", "other")
	if _, e := m.PrepareReintegration(context.Background(), r.Project, r.ID); !errors.Is(e, ErrReintegrateWrongBranch) {
		t.Fatal(e)
	}
}

func TestReintegrateLegacyDetachedGetsBranch(t *testing.T) {
	ctx := context.Background()
	root, m, r, branch := reintegrateFixture(t)
	// Simulate a legacy record: detached checkout, no recorded branches.
	workspaceTestGit(t, r.Root, "switch", "--detach")
	workspaceTestGit(t, root, "branch", "-D", r.WorkspaceBranch)
	if e := m.transaction(ctx, r.Project, func(reg *workspaceRegistry) error {
		legacy := reg.Records[r.ID]
		legacy.SourceBranch, legacy.WorkspaceBranch = "", ""
		reg.Records[r.ID] = legacy
		return nil
	}, true); e != nil {
		t.Fatal(e)
	}
	workspaceTestWrite(t, r.Root, "feature.txt", []byte("f\n"))
	st := mustPrepare(t, m, r)
	if st.Phase != ReintegrateReady || st.SourceBranch != branch || !strings.HasPrefix(st.WorkspaceBranch, WorkspaceBranchPrefix) {
		t.Fatal(st)
	}
	got, e := m.Get(ctx, r.Project, r.ID)
	if e != nil || got.WorkspaceBranch != st.WorkspaceBranch || got.SourceBranch != branch {
		t.Fatal(e, got)
	}
}
