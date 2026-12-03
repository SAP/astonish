package gitutil

import (
	"context"
	"errors"
	"os"
	"reflect"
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

func TestCodeWorkspaceRetireSessionBindings(t *testing.T) {
	ctx := context.Background()
	dir, m := workspaceTestRepo(t)
	r, err := m.Create(ctx, WorkspaceCreateOptions{SourceDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	owner := SessionBinding{SessionID: "owner", AppName: "code", UserID: "u", StorageDir: "preserved"}
	child := SessionBinding{SessionID: "child", AppName: "code", UserID: "u"}
	for _, b := range []SessionBinding{owner, child} {
		if err := m.BindSession(ctx, r.Project, r.ID, b); err != nil {
			t.Fatal(err)
		}
	}
	before, err := m.Get(ctx, r.Project, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []SessionBinding{{SessionID: owner.SessionID, AppName: "foreign", UserID: owner.UserID}, {SessionID: owner.SessionID, AppName: owner.AppName, UserID: "foreign"}} {
		if err := m.RetireSessionBindings(ctx, r.Project, r.ID, bad, []SessionBinding{child}); !errors.Is(err, ErrWorkspaceOwnership) {
			t.Fatalf("foreign survivor: %v", err)
		}
	}
	if err := m.RetireSessionBindings(ctx, r.Project, r.ID, owner, []SessionBinding{owner}); !errors.Is(err, ErrWorkspaceOwnership) {
		t.Fatalf("retired survivor: %v", err)
	}
	foreignChild := child
	foreignChild.UserID = "foreign"
	if err := m.RetireSessionBindings(ctx, r.Project, r.ID, owner, []SessionBinding{foreignChild}); err != nil {
		t.Fatal(err)
	}
	unchanged, err := m.Get(ctx, r.Project, r.ID)
	if err != nil || !reflect.DeepEqual(before, unchanged) {
		t.Fatalf("foreign removal mutated record: %+v %v", unchanged, err)
	}
	for i := 0; i < 2; i++ {
		if err := m.RetireSessionBindings(ctx, r.Project, r.ID, owner, []SessionBinding{child}); err != nil {
			t.Fatal(err)
		}
	}
	saved, err := m.Get(ctx, r.Project, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := *before
	want.Sessions = []SessionBinding{owner}
	if !reflect.DeepEqual(*saved, want) {
		t.Fatalf("non-binding fields or survivor changed: %+v want %+v", saved, want)
	}
	if _, err := os.Stat(r.Root); err != nil {
		t.Fatalf("checkout removed: %v", err)
	}
}
