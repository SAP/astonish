package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"google.golang.org/adk/model"
	adksession "google.golang.org/adk/session"
	"google.golang.org/genai"

	"github.com/SAP/astonish/pkg/pdfgen"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// Regression: "Download as PDF" on a report in a shared-storage Chat session
// returned 503 "Shared session PDF rendering requires an authorized render
// adapter" while the content and download endpoints served the same markdown.
// The PDF endpoint must read the markdown from the same authorized sources
// (shared workspace, or history transcript outside it) and render it.
func TestSharedSessionArtifactPDFRendersMarkdown(t *testing.T) {
	id := uuid.NewString()
	b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "service", OrgID: "acme", ResourceScope: store.FileResourceUser, OwnerID: "owner", ResourceID: id, Generation: uuid.NewString()}
	events := []*adksession.Event{{LLMResponse: model.LLMResponse{Content: &genai.Content{Parts: []*genai.Part{
		{FunctionCall: &genai.FunctionCall{ID: "w", Name: "write_file", Args: map[string]any{"path": "/root/report.md", "content": "# outside"}}},
		{FunctionResponse: &genai.FunctionResponse{ID: "w", Name: "write_file", Response: map[string]any{"path": "/root/report.md"}}},
	}}}}}
	ss := &sharedTranscriptStore{
		sessionFilesHTTPStore: &sessionFilesHTTPStore{memSessionStore: &memSessionStore{metas: map[string]*store.SessionMeta{id: {ID: id, UserID: "owner"}}}, binding: &b},
		owner:                 "owner",
		events:                events,
	}
	files := &sessionHTTPFiles{content: []byte("# workspace report")}
	svc := &store.Services{PersonalSessions: ss, SessionFilesFactory: func(context.Context, *store.Services) (store.SessionFiles, error) { return files, nil }}

	var rendered string
	orig := renderArtifactMarkdownPDF
	renderArtifactMarkdownPDF = func(md []byte, _ pdfgen.BrowserProvider) ([]byte, error) {
		rendered = string(md)
		return []byte("%PDF-fake"), nil
	}
	t.Cleanup(func() { renderArtifactMarkdownPDF = orig })

	for _, tc := range []struct {
		name, user, path, want string
		status                 int
	}{
		{"workspace markdown renders", "owner", "/workspace/result.txt", "# workspace report", 200},
		{"transcript markdown outside workspace renders", "owner", "/root/report.md", "# outside", 200},
		{"missing file is 404", "owner", "/workspace/missing.md", "", 404},
		{"other user is 404", "other", "/workspace/result.txt", "", 404},
		{"traversal rejected", "owner", "/workspace/../etc/passwd", "", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rendered = ""
			r := httptest.NewRequest(http.MethodGet, "/?session="+id+"&path="+url.QueryEscape(tc.path), nil)
			r = sessionHTTPPrincipal(t, r, svc, tc.user, "eng")
			w := httptest.NewRecorder()
			StudioArtifactPDFHandler(w, r)
			if w.Code != tc.status {
				t.Fatalf("status=%d want %d body=%q", w.Code, tc.status, w.Body.String())
			}
			if tc.status != 200 {
				if rendered != "" {
					t.Fatalf("rendered %q on denied request", rendered)
				}
				return
			}
			if rendered != tc.want {
				t.Fatalf("rendered markdown=%q want %q", rendered, tc.want)
			}
			if ct := w.Header().Get("Content-Type"); ct != "application/pdf" || w.Body.String() != "%PDF-fake" {
				t.Fatalf("content-type=%q body=%q", ct, w.Body.String())
			}
		})
	}
}
