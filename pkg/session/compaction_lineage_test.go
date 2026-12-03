package session

import (
	adksession "google.golang.org/adk/session"
	"testing"
)

func TestFileStoreCompactionSeparatesDelegation(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	create := func(id, parent string) adksession.Session {
		resp, err := s.Create(ctx, &adksession.CreateRequest{AppName: "code", UserID: "owner", SessionID: id, State: map[string]any{StateKeyParentID: parent}})
		if err != nil {
			t.Fatal(err)
		}
		return resp.Session
	}
	root := create("main", "")
	delegate := create("delegate", root.ID())
	ev := &adksession.Event{ID: "proof", Author: "system", Actions: adksession.EventActions{StateDelta: map[string]any{"batch_id": "batch", "task_id": "task", "child_session_id": delegate.ID(), "attempt": 1}}}
	if err := s.AppendEvent(ctx, delegate, ev); err != nil {
		t.Fatal(err)
	}
	archive, err := s.ArchiveAndReplaceEvents("code", "owner", delegate.ID(), []*adksession.Event{{ID: "summary", Author: "system"}})
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := NewFileStore(s.BaseDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.LatestDescendant(root.ID()); got != root.ID() {
		t.Fatalf("main resumed delegate: %s", got)
	}
	if got := reopened.LatestDescendant(archive); got != delegate.ID() {
		t.Fatalf("delegate did not resume its compaction tip: %s", got)
	}
	chain := reopened.AncestorChain(delegate.ID())
	if len(chain) != 2 || chain[0] != archive || chain[1] != delegate.ID() {
		t.Fatalf("delegation crossed compaction boundary: %v", chain)
	}
}
