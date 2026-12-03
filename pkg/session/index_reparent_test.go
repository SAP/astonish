package session

import (
	"reflect"
	"testing"
)

func TestIndexReparentExact(t *testing.T) {
	for _, mode := range []string{"success", "changed-user", "changed-app", "changed-fleet", "changed-title", "changed-provenance", "changed-edge", "changed-owner", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			idx := NewSessionIndex(t.TempDir() + "/index.json")
			owner := SessionMeta{ID: "owner", AppName: "astonish_code", UserID: "user"}
			child := SessionMeta{ID: "delegate", AppName: "astonish", UserID: "user", ParentID: "old-parent", Title: "retained", MessageCount: 12}
			foreign := SessionMeta{ID: "foreign", AppName: "other", UserID: "other", ParentID: child.ID}
			for _, meta := range []SessionMeta{owner, child, foreign} {
				if err := idx.Add(meta); err != nil {
					t.Fatal(err)
				}
			}
			expected := []SessionMeta{child}
			switch mode {
			case "changed-user":
				if err := idx.Update(child.ID, func(m *SessionMeta) { m.UserID = "other" }); err != nil {
					t.Fatal(err)
				}
			case "changed-app", "changed-fleet", "changed-title":
				if err := idx.Update(child.ID, func(m *SessionMeta) {
					switch mode {
					case "changed-app":
						m.AppName = "foreign"
					case "changed-fleet":
						m.FleetKey = "foreign-fleet"
					case "changed-title":
						m.Title = "other delegate"
					}
				}); err != nil {
					t.Fatal(err)
				}
			case "changed-provenance":
				if err := idx.Update(child.ID, func(m *SessionMeta) { m.RollbackParentID = "unrelated" }); err != nil {
					t.Fatal(err)
				}
			case "changed-edge":
				if err := idx.Update(child.ID, func(m *SessionMeta) { m.ParentID = "other" }); err != nil {
					t.Fatal(err)
				}
			case "changed-owner":
				owner.UserID = "other"
			case "duplicate":
				expected = append(expected, child)
			}
			before, err := idx.Load()
			if err != nil {
				t.Fatal(err)
			}
			err = idx.ReparentExact(expected, owner)
			after, readErr := idx.Load()
			if readErr != nil {
				t.Fatal(readErr)
			}
			if mode != "success" {
				if err == nil {
					t.Fatal("mismatched identity accepted")
				}
				if !reflect.DeepEqual(before, after) {
					t.Fatal("rejection changed metadata")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := child
			want.ParentID = owner.ID
			want.RollbackParentID = child.ParentID
			if !reflect.DeepEqual(after.Sessions[child.ID], want) || !reflect.DeepEqual(after.Sessions[foreign.ID], foreign) {
				t.Fatal("reparent changed more than validated edge")
			}
			if err := idx.ReparentExact(expected, owner); err != nil {
				t.Fatalf("retry: %v", err)
			}
			reopened := NewSessionIndex(idx.path)
			meta, err := reopened.Get(child.ID)
			if err != nil || !reflect.DeepEqual(*meta, want) {
				t.Fatalf("reopen: %+v %v", meta, err)
			}
		})
	}
}
