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

	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/pdfgen"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// Regression: "Download as PDF" on a report in a shared-storage Chat session
// returned 503 "Shared session PDF rendering requires an authorized render
// adapter" while the content and download endpoints served the same markdown.
// The PDF endpoint must read the markdown from the same authorized sources
// (shared workspace, or history transcript outside it) and render it.
//
// Regression 2: the PDF browser then resolved the chat session's own
// container, which fails after a daemon restart ("tenant store not resolved")
// and, once scoped, never becomes browser-ready because managed chat compute
// refuses browser launches outside an admitted chat run. Report PDFs must
// render in the caller's dedicated PDF browser (like slides PDF export).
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
	var browsers int
	fakeBrowser := browser.NewManager(browser.DefaultConfig())
	var renderedWith pdfgen.BrowserProvider
	oldBrowser := reportPDFBrowserFn
	reportPDFBrowserFn = func(*http.Request) (pdfgen.BrowserProvider, func(), error) {
		browsers++
		return fakeBrowser, nil, nil
	}
	t.Cleanup(func() { reportPDFBrowserFn = oldBrowser })
	orig := renderArtifactMarkdownPDF
	renderArtifactMarkdownPDF = func(md []byte, bp pdfgen.BrowserProvider) ([]byte, error) {
		rendered = string(md)
		renderedWith = bp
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
			renderedWith = nil
			browsers = 0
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
				if browsers != 0 {
					t.Fatalf("prepared a PDF browser on a denied request")
				}
				return
			}
			if browsers != 1 || renderedWith != fakeBrowser {
				t.Fatalf("report PDF must render with the dedicated PDF browser (browsers=%d)", browsers)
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

// Report PDFs follow the slides export contract: with the sandbox enabled they
// render in the caller's dedicated PDF sandbox and never fall back to the host
// or to the chat session's own container.
func TestReportPDFBrowserUsesDedicatedPDFSandbox(t *testing.T) {
	oldReq := sandboxBrowserRequiredFn
	oldNew := newSlidesPDFSandboxBrowserFn
	t.Cleanup(func() { sandboxBrowserRequiredFn, newSlidesPDFSandboxBrowserFn = oldReq, oldNew })

	sandboxBrowserRequiredFn = func() (bool, string) { return true, "docker" }
	sandboxed := browser.NewManager(browser.DefaultConfig())
	sandboxed.SandboxEnabled = true
	var gotSession, gotUser string
	cleaned := false
	newSlidesPDFSandboxBrowserFn = func(_ context.Context, _ *http.Request, sessionID, userID string) (*browser.Manager, func(), error) {
		gotSession, gotUser = sessionID, userID
		return sandboxed, func() { cleaned = true }, nil
	}
	r := sessionHTTPPrincipal(t, httptest.NewRequest(http.MethodGet, "/", nil), &store.Services{}, "owner", "eng")
	bp, done, err := reportPDFBrowser(r)
	if err != nil || bp != sandboxed {
		t.Fatalf("browser=%v err=%v, want dedicated sandbox browser", bp, err)
	}
	if gotUser != "owner" || gotSession == "" || gotSession[:len("slides-pdf-owner")] != "slides-pdf-owner" {
		t.Fatalf("sandbox session=%q user=%q, want caller's dedicated PDF sandbox", gotSession, gotUser)
	}
	done()
	if !cleaned {
		t.Fatal("sandbox browser cleanup not run")
	}

	// A host-only manager must be rejected, not used.
	newSlidesPDFSandboxBrowserFn = func(context.Context, *http.Request, string, string) (*browser.Manager, func(), error) {
		return browser.NewManager(browser.DefaultConfig()), nil, nil
	}
	if bp, _, err := reportPDFBrowser(r); err == nil || bp != nil {
		t.Fatalf("host fallback allowed with sandbox required: %v", bp)
	}

	// Sandbox disabled: host headless Chrome, no sandbox provisioning.
	sandboxBrowserRequiredFn = func() (bool, string) { return false, "" }
	newSlidesPDFSandboxBrowserFn = func(context.Context, *http.Request, string, string) (*browser.Manager, func(), error) {
		t.Fatal("sandbox provisioned with sandbox disabled")
		return nil, nil, nil
	}
	if bp, _, err := reportPDFBrowser(r); err != nil || bp != GetLocalPDFBrowserManager() {
		t.Fatalf("sandbox disabled: browser=%v err=%v, want local PDF manager", bp, err)
	}
}
