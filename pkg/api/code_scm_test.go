package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeWS(t *testing.T, ws, rel, data string) {
	t.Helper()
	p := filepath.Join(ws, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func changeMap(t *testing.T, f *codeSyncFixture) map[string]CodeGitChange {
	t.Helper()
	ch, err := f.target.changes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !ch.Repo || ch.Branch != "main" {
		t.Fatalf("changes header = %+v", ch)
	}
	m := map[string]CodeGitChange{}
	for _, c := range ch.Changes {
		m[c.Path] = c
	}
	return m
}

func TestCodeSCMChangesStageDiffCommit(t *testing.T) {
	f := newCodeSyncFixture(t)
	ctx := context.Background()
	writeWS(t, f.ws, "app.css", "body{color:pink}\n")
	writeWS(t, f.ws, "src/new file.js", "console.log(1)\n")

	m := changeMap(t, f)
	if m["app.css"].Worktree != "M" || m["src/new file.js"].Index != "?" {
		t.Fatalf("changes = %+v", m)
	}
	d, err := f.target.diff(ctx, "app.css", false)
	if err != nil || !strings.Contains(d, "-body{color:purple}") || !strings.Contains(d, "+body{color:pink}") {
		t.Fatalf("worktree diff = %q %v", d, err)
	}
	d, err = f.target.diff(ctx, "src/new file.js", false)
	if err != nil || !strings.Contains(d, "+console.log(1)") {
		t.Fatalf("untracked diff = %q %v", d, err)
	}

	if err := f.target.stage(ctx, []string{"app.css"}, false); err != nil {
		t.Fatal(err)
	}
	if c := changeMap(t, f)["app.css"]; c.Index != "M" || c.Worktree != " " {
		t.Fatalf("after stage = %+v", c)
	}
	if d, _ := f.target.diff(ctx, "app.css", true); !strings.Contains(d, "+body{color:pink}") {
		t.Fatalf("staged diff = %q", d)
	}
	// Committing only what is staged leaves the untracked file alone.
	if err := f.target.commit(ctx, "Pink", false, false); err != nil {
		t.Fatal(err)
	}
	m = changeMap(t, f)
	if _, ok := m["app.css"]; ok || m["src/new file.js"].Index != "?" {
		t.Fatalf("after commit = %+v", m)
	}
	log, err := f.target.log(ctx, 10)
	if err != nil || len(log) != 2 || log[0].Subject != "Pink" || log[1].Subject != "initial" {
		t.Fatalf("log = %+v %v", log, err)
	}
	show, err := f.target.show(ctx, log[0].SHA)
	if err != nil || !strings.Contains(show, "+body{color:pink}") {
		t.Fatalf("show = %q %v", show, err)
	}
	// Empty message is refused; nothing staged commits everything.
	var ge *codeGitError
	if err := f.target.commit(ctx, "  ", false, false); !errors.As(err, &ge) {
		t.Fatalf("empty message = %v", err)
	}
	if err := f.target.commit(ctx, "Add new file", false, false); err != nil {
		t.Fatal(err)
	}
	if len(changeMap(t, f)) != 0 {
		t.Fatal("tree not clean after smart commit")
	}
	if err := f.target.commit(ctx, "again", false, false); !errors.As(err, &ge) || !strings.Contains(ge.msg, "nothing to commit") {
		t.Fatalf("nothing to commit = %v", err)
	}
}

func TestCodeSCMUnstageDiscardAndEnvGuard(t *testing.T) {
	f := newCodeSyncFixture(t)
	ctx := context.Background()
	writeWS(t, f.ws, "app.css", "changed\n")
	writeWS(t, f.ws, "junk.txt", "x\n")
	if err := f.target.stage(ctx, nil, true); err != nil {
		t.Fatal(err)
	}
	if err := f.target.unstage(ctx, nil, true); err != nil {
		t.Fatal(err)
	}
	m := changeMap(t, f)
	if m["app.css"].Index != " " || m["junk.txt"].Index != "?" {
		t.Fatalf("after unstage all = %+v", m)
	}
	if err := f.target.discard(ctx, []string{"app.css", "junk.txt"}); err != nil {
		t.Fatal(err)
	}
	if len(changeMap(t, f)) != 0 {
		t.Fatal("discard left changes")
	}
	if b, _ := os.ReadFile(filepath.Join(f.ws, "app.css")); string(b) != "body{color:purple}\n" {
		t.Fatalf("app.css = %q", b)
	}
	writeWS(t, f.ws, ".env", "SECRET=1\n")
	var ge *codeGitError
	if err := f.target.commit(ctx, "oops", true, false); !errors.As(err, &ge) || !strings.Contains(ge.msg, ".env") {
		t.Fatalf(".env commit = %v", err)
	}
	// Path traversal is rejected before reaching the shell.
	if err := f.target.stage(ctx, []string{"../etc/passwd"}, false); err == nil {
		t.Fatal("traversal accepted")
	}
	if _, err := f.target.show(ctx, "HEAD; rm -rf /"); err == nil {
		t.Fatal("bad rev accepted")
	}
}

func TestCodeSCMBranches(t *testing.T) {
	f := newCodeSyncFixture(t)
	ctx := context.Background()
	if err := f.target.checkout(ctx, "feature/pink", true); err != nil {
		t.Fatal(err)
	}
	bs, err := f.target.branches(ctx)
	if err != nil || len(bs) != 2 {
		t.Fatalf("branches = %+v %v", bs, err)
	}
	for _, b := range bs {
		if b.Current != (b.Name == "feature/pink") {
			t.Fatalf("current flag wrong: %+v", bs)
		}
	}
	if err := f.target.checkout(ctx, "main", false); err != nil {
		t.Fatal(err)
	}
	var ge *codeGitError
	if err := f.target.checkout(ctx, "-x", true); !errors.As(err, &ge) {
		t.Fatalf("bad branch = %v", err)
	}
}

func TestCodeSCMNotARepo(t *testing.T) {
	f := newCodeSyncFixture(t)
	ctx := context.Background()
	if err := os.RemoveAll(filepath.Join(f.ws, ".git")); err != nil {
		t.Fatal(err)
	}
	ch, err := f.target.changes(ctx)
	if err != nil || ch.Repo {
		t.Fatalf("non-repo changes = %+v %v", ch, err)
	}
	if err := f.target.initRepo(ctx); err != nil {
		t.Fatal(err)
	}
	if m := changeMap(t, f); m["app.css"].Index != "?" {
		t.Fatalf("after init = %+v", m)
	}
	if err := f.target.commit(ctx, "first", true, false); err != nil {
		t.Fatal(err)
	}
	if err := f.target.unstage(ctx, nil, true); err != nil {
		t.Fatal(err)
	}
}
