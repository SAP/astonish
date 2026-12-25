package session

import (
	"context"
	"errors"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	adksession "google.golang.org/adk/session"
	"sync"
	"testing"
)

func TestLocalSessionFileStorageImmutable(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	req := &adksession.CreateRequest{AppName: "chat", UserID: "local_user", SessionID: id}
	created, err := s.Create(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "files", OrgID: "local", ResourceScope: store.FileResourceUser, OwnerID: "local_user", ResourceID: id, Generation: uuid.NewString()}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.BindSessionFiles(ctx, id, b); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if err := s.UpdateSessionMeta(id, func(m *SessionMeta) { m.FileStorage.Generation = uuid.NewString() }); !errors.Is(err, store.ErrSessionFileForbidden) {
		t.Fatal(err)
	}
	if err := s.UpdateSessionMeta(id, func(m *SessionMeta) { m.FileStorage = nil }); !errors.Is(err, store.ErrSessionFileForbidden) {
		t.Fatal(err)
	}
	if err := s.AppendEvent(ctx, created.Session, &adksession.Event{Actions: adksession.EventActions{StateDelta: map[string]any{store.FileStorageMetadataKey: b}}}); !errors.Is(err, store.ErrSessionFileForbidden) {
		t.Fatal(err)
	}
	req.SessionID = uuid.NewString()
	req.State = map[string]any{store.FileStorageMetadataKey: b}
	if _, err := s.Create(ctx, req); !errors.Is(err, store.ErrSessionFileForbidden) {
		t.Fatal(err)
	}
	if err := s.AppendEvent(ctx, created.Session, &adksession.Event{ID: "original"}); err != nil {
		t.Fatal(err)
	}
	archiveID, err := s.ArchiveAndReplaceEvents("chat", "local_user", id, []*adksession.Event{{ID: "summary"}})
	if err != nil {
		t.Fatal(err)
	}
	archive, err := s.GetSessionMeta(archiveID)
	if err != nil || !equalFileStorage(archive.FileStorage, &b) {
		t.Fatal(archive, err)
	}
	active, err := s.GetSessionMeta(id)
	if err != nil || !MetadataCompactionEdge(*archive, *active) {
		t.Fatal("lineage lost", err)
	}
	restored, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := restored.GetSessionFileBinding(ctx, id)
	if err != nil || *got != b {
		t.Fatal(got, err)
	}
	got.Generation = uuid.NewString()
	got, err = s.GetSessionFileBinding(ctx, id)
	if err != nil || *got != b {
		t.Fatal(got, err)
	}
}
