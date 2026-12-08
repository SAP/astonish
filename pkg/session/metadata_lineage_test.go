package session

import (
	"context"
	"testing"
	"time"

	adksession "google.golang.org/adk/session"
)

func TestDelegationMetadataProjectionLifecycle(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := store.Create(ctx, &adksession.CreateRequest{AppName: "astonish_code", UserID: "owner", SessionID: "root"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := store.Create(ctx, &adksession.CreateRequest{AppName: "astonish_code", UserID: "owner", SessionID: "delegate", State: map[string]any{StateKeyParentID: "root", "astonish_delegation_handoff": "attempt-one"}})
	if err != nil {
		t.Fatal(err)
	}
	parentMeta, _ := store.GetSessionMeta(root.Session.ID())
	childMeta, _ := store.GetSessionMeta(child.Session.ID())
	if !parentMeta.DelegationIdentityKnown || !childMeta.DelegationIdentityKnown || childMeta.DelegationIdentityHash == "" || MetadataCompactionEdge(*parentMeta, *childMeta) {
		t.Fatalf("bad create projection: %+v %+v", parentMeta, childMeta)
	}
	event := &adksession.Event{Timestamp: time.Now()}
	event.Actions.StateDelta = map[string]any{"astonish_delegation_handoff": "attempt-two"}
	if err = store.AppendEvent(ctx, child.Session, event); err != nil {
		t.Fatal(err)
	}
	afterAppend, _ := store.GetSessionMeta(child.Session.ID())
	if afterAppend.DelegationIdentityHash == childMeta.DelegationIdentityHash {
		t.Fatal("append did not update identity")
	}
	compacted := &adksession.Event{Timestamp: time.Now()}
	archiveID, err := store.ArchiveAndReplaceEvents("astonish_code", "owner", child.Session.ID(), []*adksession.Event{compacted})
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := NewFileStore(store.BaseDir())
	if err != nil {
		t.Fatal(err)
	}
	archive, _ := reopened.GetSessionMeta(archiveID)
	tip, _ := reopened.GetSessionMeta(child.Session.ID())
	if !MetadataCompactionEdge(*archive, *tip) || archive.DelegationIdentityHash != afterAppend.DelegationIdentityHash {
		t.Fatalf("archive projection lost: %+v %+v", archive, tip)
	}
	if _, err = reopened.TruncateEvents("astonish_code", "owner", child.Session.ID(), 0); err != nil {
		t.Fatal(err)
	}
	truncated, _ := reopened.GetSessionMeta(child.Session.ID())
	if !truncated.DelegationIdentityKnown || truncated.DelegationIdentityHash != "" {
		t.Fatalf("truncate retained removed provenance: %+v", truncated)
	}
	loaded, err := reopened.Get(ctx, &adksession.GetRequest{AppName: "astonish_code", UserID: "owner", SessionID: child.Session.ID()})
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.AppendEvent(ctx, loaded.Session, &adksession.Event{Timestamp: time.Now()}); err != nil {
		t.Fatal(err)
	}
	appended, _ := reopened.GetSessionMeta(child.Session.ID())
	if appended.DelegationIdentityHash != "" {
		t.Fatal("append restored truncated provenance")
	}
}

func TestDelegationMetadataLegacyBackfillOnExplicitLoad(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	created, err := store.Create(ctx, &adksession.CreateRequest{AppName: "astonish_code", UserID: "owner", SessionID: "legacy"})
	if err != nil {
		t.Fatal(err)
	}
	event := &adksession.Event{Timestamp: time.Now()}
	event.Actions.StateDelta = map[string]any{"batch_id": "batch", "task_id": "task", "child_session_id": "legacy", "attempt": 1}
	if err = store.AppendEvent(ctx, created.Session, event); err != nil {
		t.Fatal(err)
	}
	projected, _ := store.GetSessionMeta("legacy")
	if err = store.UpdateSessionMeta("legacy", func(m *SessionMeta) { m.DelegationIdentityKnown = false; m.DelegationIdentityHash = "" }); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewFileStore(store.BaseDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = reopened.Get(ctx, &adksession.GetRequest{AppName: "astonish_code", UserID: "owner", SessionID: "legacy"}); err != nil {
		t.Fatal(err)
	}
	meta, _ := reopened.GetSessionMeta("legacy")
	if !meta.DelegationIdentityKnown || meta.DelegationIdentityHash != projected.DelegationIdentityHash {
		t.Fatalf("legacy backfill not durable: %+v", meta)
	}
}

func TestMetadataCompactionEdgeFailsClosed(t *testing.T) {
	parent := SessionMeta{ID: "parent", AppName: "code", UserID: "owner", DelegationIdentityKnown: true}
	child := parent
	child.ID = "child"
	child.ParentID = parent.ID
	if !MetadataCompactionEdge(parent, child) {
		t.Fatal("known empty identity should match")
	}
	for _, change := range []func(*SessionMeta){func(m *SessionMeta) { m.DelegationIdentityKnown = false }, func(m *SessionMeta) { m.UserID = "foreign" }, func(m *SessionMeta) { m.AppName = "foreign" }, func(m *SessionMeta) { m.ParentID = "foreign" }, func(m *SessionMeta) { m.DelegationIdentityHash = "delegate" }} {
		modified := child
		change(&modified)
		if MetadataCompactionEdge(parent, modified) {
			t.Fatalf("unsafe edge accepted: %+v", modified)
		}
	}
}
