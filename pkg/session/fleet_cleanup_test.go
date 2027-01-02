package session

import (
	"os"
	"path/filepath"
	"testing"
)

// TestNewFileStoreRemovesFleetSessions: a sessions directory left by a
// release with Fleet loses its Fleet sessions, their sub-agent descendants,
// transcripts and thread mappings on open; normal sessions stay, and the
// cleanup runs once.
func TestNewFileStoreRemovesFleetSessions(t *testing.T) {
	dir := t.TempDir()
	index := `{"version":1,"sessions":{
		"fleet-1":{"id":"fleet-1","appName":"app","userId":"u","fleetKey":"software-dev","fleetName":"Software Dev"},
		"fleet-1-dev":{"id":"fleet-1-dev","appName":"app","userId":"u","parentId":"fleet-1"},
		"fleet-1-dev-sub":{"id":"fleet-1-dev-sub","appName":"app","userId":"u","parentId":"fleet-1-dev"},
		"chat-1":{"id":"chat-1","appName":"app","userId":"u"},
		"chat-1-sub":{"id":"chat-1-sub","appName":"app","userId":"u","parentId":"chat-1"}}}`
	if err := os.WriteFile(filepath.Join(dir, "index.json"), []byte(index), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "thread_index.json"), []byte(`{"threads":{"m1":"fleet-1","m2":"chat-1"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	tdir := filepath.Join(dir, "app", "u")
	if err := os.MkdirAll(tdir, 0o755); err != nil {
		t.Fatal(err)
	}
	ids := []string{"fleet-1", "fleet-1-dev", "fleet-1-dev-sub", "chat-1", "chat-1-sub"}
	for _, id := range ids {
		if err := os.WriteFile(filepath.Join(tdir, id+".jsonl"), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	fs, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	data, err := fs.Index().Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		_, inIndex := data.Sessions[id]
		_, statErr := os.Stat(filepath.Join(tdir, id+".jsonl"))
		keep := id == "chat-1" || id == "chat-1-sub"
		if inIndex != keep || (statErr == nil) != keep {
			t.Fatalf("session %s: in index=%v, transcript present=%v, want kept=%v", id, inIndex, statErr == nil, keep)
		}
	}
	if _, ok := fs.ThreadIndex().Lookup("m1"); ok {
		t.Fatal("thread mapping to a Fleet session left")
	}
	if key, ok := fs.ThreadIndex().Lookup("m2"); !ok || key != "chat-1" {
		t.Fatal("thread mapping to a normal session removed")
	}

	// Runs once: a later session that happens to carry the old field survives.
	if err := os.WriteFile(filepath.Join(dir, "index.json"),
		[]byte(`{"version":1,"sessions":{"late":{"id":"late","appName":"app","userId":"u","fleetKey":"x"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	fs, err = NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if meta, _ := fs.GetSessionMeta("late"); meta == nil {
		t.Fatal("cleanup ran twice")
	}
}

// TestNewFileStoreFreshDirIsNoop: opening an empty directory records nothing.
func TestNewFileStoreFreshDirIsNoop(t *testing.T) {
	dir := t.TempDir()
	if _, err := NewFileStore(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, fleetCleanupMarker)); !os.IsNotExist(err) {
		t.Fatal("marker written for a directory without an index")
	}
}
