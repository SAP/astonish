package gitutil

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestCodeWorkspaceRegistryExclusiveBindings(t *testing.T) {
	ctx := context.Background()
	dir, m := workspaceTestRepo(t)
	first, e := m.Create(ctx, WorkspaceCreateOptions{SourceDir: dir})
	if e != nil {
		t.Fatal(e)
	}
	second, e := m.Create(ctx, WorkspaceCreateOptions{SourceDir: dir})
	if e != nil {
		t.Fatal(e)
	}
	binding := SessionBinding{SessionID: "shared", UserID: "user", AppName: "code"}
	if e = m.BindSession(ctx, first.Project, first.ID, binding); e != nil {
		t.Fatal(e)
	}
	if e = m.BindSession(ctx, first.Project, second.ID, binding); e == nil {
		t.Fatal("duplicate workspace binding accepted")
	}
	if e = m.transaction(ctx, first.Project, func(reg *workspaceRegistry) error {
		second.Sessions = []SessionBinding{binding}
		reg.Records[second.ID] = *second
		return nil
	}, true); e != nil {
		t.Fatal(e)
	}
	if _, _, e = m.FindSession(ctx, first.Project, binding.SessionID); e == nil || errors.Is(e, os.ErrNotExist) {
		t.Fatalf("duplicate lookup did not fail explicitly: %v", e)
	}
}
