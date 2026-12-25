package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"google.golang.org/adk/model"
	adksession "google.golang.org/adk/session"
	"google.golang.org/genai"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// sharedTranscriptStore is a shared-storage session whose transcript recorded
// a write_file call outside the mounted workspace.
type sharedTranscriptStore struct {
	*sessionFilesHTTPStore
	owner  string
	events []*adksession.Event
}

func (s *sharedTranscriptStore) ReadTranscriptEvents(_ context.Context, _, userID, _ string) ([]*adksession.Event, error) {
	if userID != s.owner {
		return nil, store.ErrSessionFileNotFound
	}
	return s.events, nil
}

// Regression: a shared-storage Chat session that wrote /root/hello.txt returned
// 400 from the artifact viewer because every absolute path outside /workspace
// was handed to the file service as an invalid relative path.
func TestSharedSessionArtifactOutsideWorkspaceUsesTranscript(t *testing.T) {
	id := uuid.NewString()
	b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "service", OrgID: "acme", ResourceScope: store.FileResourceUser, OwnerID: "owner", ResourceID: id, Generation: uuid.NewString()}
	events := []*adksession.Event{{LLMResponse: model.LLMResponse{Content: &genai.Content{Parts: []*genai.Part{
		{FunctionCall: &genai.FunctionCall{ID: "w", Name: "write_file", Args: map[string]any{"path": "/root/hello.txt", "content": "hello"}}},
		{FunctionResponse: &genai.FunctionResponse{ID: "w", Name: "write_file", Response: map[string]any{"path": "/root/hello.txt"}}},
	}}}}}
	ss := &sharedTranscriptStore{
		sessionFilesHTTPStore: &sessionFilesHTTPStore{memSessionStore: &memSessionStore{metas: map[string]*store.SessionMeta{id: {ID: id, UserID: "owner"}}}, binding: &b},
		owner:                 "owner",
		events:                events,
	}
	files := &sessionHTTPFiles{content: []byte("from file service")}
	svc := &store.Services{PersonalSessions: ss, SessionFilesFactory: func(context.Context, *store.Services) (store.SessionFiles, error) { return files, nil }}

	for _, tc := range []struct {
		name     string
		handler  http.HandlerFunc
		user     string
		path     string
		status   int
		body     string
		services int
	}{
		{"content outside workspace", StudioArtifactContentHandler, "owner", "/root/hello.txt", 200, "hello", 0},
		{"download outside workspace", StudioArtifactDownloadHandler, "owner", "/root/hello.txt", 200, "hello", 0},
		{"unknown outside workspace is 404 not 400", StudioArtifactContentHandler, "owner", "/root/missing.txt", 404, "", 0},
		{"other user cannot read transcript", StudioArtifactContentHandler, "other", "/root/hello.txt", 404, "", 0},
		{"traversal rejected", StudioArtifactContentHandler, "owner", "/root/../etc/passwd", 400, "", 0},
		{"workspace still served by file service", StudioArtifactContentHandler, "owner", "/workspace/result.txt", 200, "from file service", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files.calls = 0
			r := httptest.NewRequest(http.MethodGet, "/?session="+id+"&path="+url.QueryEscape(tc.path), nil)
			r = sessionHTTPPrincipal(t, r, svc, tc.user, "eng")
			w := httptest.NewRecorder()
			tc.handler(w, r)
			if w.Code != tc.status {
				t.Fatalf("status=%d want %d body=%q", w.Code, tc.status, w.Body.String())
			}
			if tc.status == 200 {
				body, _ := io.ReadAll(w.Result().Body)
				if !bytes.Equal(body, []byte(tc.body)) {
					t.Fatalf("body=%q want %q", body, tc.body)
				}
			}
			if files.calls != tc.services {
				t.Fatalf("file service calls=%d want %d", files.calls, tc.services)
			}
		})
	}
}

func TestSharedSessionRelativePath(t *testing.T) {
	for in, want := range map[string]struct {
		rel string
		ok  bool
	}{
		"/workspace/a/b.txt": {"a/b.txt", true},
		"report.md":          {"report.md", true},
		"/root/hello.txt":    {"", false},
		"/workspacex/a.txt":  {"", false},
		"/tmp/x":             {"", false},
	} {
		rel, ok := sharedSessionRelativePath(in)
		if rel != want.rel || ok != want.ok {
			t.Fatalf("%q: got (%q,%v) want (%q,%v)", in, rel, ok, want.rel, want.ok)
		}
	}
}
