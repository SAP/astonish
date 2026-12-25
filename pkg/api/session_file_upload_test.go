package api

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

// The test store serializes revocation with the entire publication callback.
// Production stores must provide equivalent durable SQL authorization locking.
type guardedUploadStore struct {
	*sessionFilesHTTPStore
	mu      sync.Mutex
	revoked bool
	held    bool
}

func (s *guardedUploadStore) WithSessionFileCommit(ctx context.Context, b store.FileStorageBinding, commit func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revoked || s.binding == nil || *s.binding != b {
		return store.ErrSessionFileForbidden
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.held = true
	defer func() { s.held = false }()
	return commit()
}

type conditionalUploadFiles struct {
	store.SessionFiles
	ss        *guardedUploadStore
	digest    string
	revoke    bool
	published bool
}

func (s *conditionalUploadFiles) Write(ctx context.Context, b store.FileStorageBinding, p string, body io.Reader, size int64) (*store.SessionFileEntry, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != size {
		return nil, store.ErrSessionFileInvalid
	}
	if s.revoke {
		s.ss.mu.Lock()
		s.ss.revoked = true
		s.ss.mu.Unlock()
	}
	authority, ok := ctx.Value(sessionFileCommitKey{}).(sessionFileCommit)
	if !ok {
		return nil, store.ErrSessionFileUnsupported
	}
	expected, _ := ctx.Value(sessionFileExpectedKey{}).(string)
	err = authority.store.WithSessionFileCommit(ctx, b, func() error {
		if !s.ss.held {
			return errors.New("authorization released before publication")
		}
		if expected != s.digest || expected == "" && s.digest != "" {
			return store.ErrSessionFileConflict
		}
		s.published = true
		return nil
	})
	return &store.SessionFileEntry{Path: p}, err
}

func TestSessionUploadConditionalHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, digest, match string
		revoke              bool
		body                string
		size                int64
		want                int
	}{
		{"create", "", "", false, "new", 3, 200},
		{"existing-create-conflict", strings.Repeat("a", 64), "", false, "new", 3, 412},
		{"exact-overwrite", strings.Repeat("a", 64), `"` + strings.Repeat("a", 64) + `"`, false, "new", 3, 200},
		{"stale-cas", strings.Repeat("b", 64), `"` + strings.Repeat("a", 64) + `"`, false, "new", 3, 412},
		{"revoked-before-commit", "", "", true, "new", 3, 403},
		{"short-body", "", "", false, "n", 3, 400},
		{"wildcard", "", "*", false, "new", 3, 400},
		{"negative-size", "", "", false, "new", -1, 400},
		{"excess-size", "", "", false, "new", (64 << 20) + 1, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.NewString()
			b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "service", OrgID: "acme", ResourceScope: store.FileResourceUser, OwnerID: "owner", ResourceID: id, Generation: uuid.NewString()}
			ss := &guardedUploadStore{sessionFilesHTTPStore: &sessionFilesHTTPStore{memSessionStore: &memSessionStore{metas: map[string]*store.SessionMeta{id: {ID: id, UserID: "owner"}}}, binding: &b}}
			files := &conditionalUploadFiles{ss: ss, digest: tc.digest, revoke: tc.revoke}
			svc := &store.Services{PersonalSessions: ss, SessionFilesFactory: func(context.Context, *store.Services) (store.SessionFiles, error) { return files, nil }}
			r := httptest.NewRequest("POST", "/?path=result.txt", strings.NewReader(tc.body))
			r.ContentLength = tc.size
			r.Header.Set("If-Match", tc.match)
			r = mux.SetURLVars(sessionHTTPPrincipal(t, r, svc, "owner", "eng"), map[string]string{"id": id, "action": "upload"})
			w := httptest.NewRecorder()
			StudioSessionFilesHandler(w, r)
			if w.Code != tc.want {
				t.Fatalf("status %d want %d: %s", w.Code, tc.want, w.Body.String())
			}
			if files.published != (tc.want == 200) {
				t.Fatal("unexpected publication")
			}
		})
	}
}

func TestSharedSessionUploadRequiresTrustedBarrier(t *testing.T) {
	files := &SharedSessionFiles{}
	if _, err := files.Write(t.Context(), store.FileStorageBinding{}, "file", strings.NewReader("x"), -1); !errors.Is(err, store.ErrSessionFileInvalid) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := files.Write(ctx, store.FileStorageBinding{}, "file", strings.NewReader("x"), 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if validSessionFileDigest(strings.Repeat("z", 64)) || validSessionFileDigest("a") {
		t.Fatal("invalid digest accepted")
	}
	if !validSessionFileDigest(strings.Repeat("a", 64)) {
		t.Fatal("valid digest rejected")
	}

}
