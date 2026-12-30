package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/adk/model"
	adksession "google.golang.org/adk/session"
	"google.golang.org/genai"

	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/pdfgen"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// reportPDFStub replaces the report browser and renderer for one test and
// records how the handler used them.
type reportPDFStub struct {
	browser      *browser.Manager
	timeout      time.Duration
	browserErr   error
	renderErr    error
	browsers     int
	cleanups     int
	rendered     string
	renderedWith pdfgen.BrowserProvider
	renderedTO   time.Duration
}

func installReportPDFStub(t *testing.T) *reportPDFStub {
	t.Helper()
	s := &reportPDFStub{browser: browser.NewManager(browser.DefaultConfig()), timeout: 42 * time.Second}
	oldBrowser, oldRender := reportPDFBrowserFn, renderArtifactMarkdownPDF
	reportPDFBrowserFn = func(*http.Request) (pdfgen.BrowserProvider, time.Duration, func(), error) {
		s.browsers++
		cleanup := func() { s.cleanups++ }
		if s.browserErr != nil {
			return nil, 0, cleanup, s.browserErr
		}
		return s.browser, s.timeout, cleanup, nil
	}
	renderArtifactMarkdownPDF = func(md []byte, bp pdfgen.BrowserProvider, timeout time.Duration) ([]byte, error) {
		s.rendered, s.renderedWith, s.renderedTO = string(md), bp, timeout
		if s.renderErr != nil {
			return nil, s.renderErr
		}
		return []byte("%PDF-fake"), nil
	}
	t.Cleanup(func() { reportPDFBrowserFn, renderArtifactMarkdownPDF = oldBrowser, oldRender })
	return s
}

func (s *reportPDFStub) reset() {
	s.browsers, s.cleanups, s.rendered, s.renderedWith, s.renderedTO = 0, 0, "", nil, 0
}

// sizedSessionFiles serves workspace files by name for the shared-storage path.
type sizedSessionFiles struct {
	store.SessionFiles
	files map[string][]byte
}

func (s *sizedSessionFiles) Open(_ context.Context, _ store.FileStorageBinding, p string, _ store.SessionFileRange) (*store.SessionFileStream, error) {
	data, ok := s.files[p]
	if !ok {
		return nil, store.ErrSessionFileNotFound
	}
	return &store.SessionFileStream{ReadCloser: io.NopCloser(bytes.NewReader(data))}, nil
}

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
// render in the caller's dedicated PDF browser (like slides PDF export), with
// that browser's render timeout.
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
	files := &sizedSessionFiles{files: map[string][]byte{
		"report.md": []byte("# workspace report"),
		"photo.png": {0x89, 'P', 'N', 'G'},
		"huge.md":   bytes.Repeat([]byte("a"), int(sandbox.MaxBotHomeArtifactBytes)+1),
	}}
	svc := &store.Services{PersonalSessions: ss, SessionFilesFactory: func(context.Context, *store.Services) (store.SessionFiles, error) { return files, nil }}
	stub := installReportPDFStub(t)

	for _, tc := range []struct {
		name, user, path, want string
		status                 int
	}{
		{"workspace markdown renders", "owner", "/workspace/report.md", "# workspace report", 200},
		{"transcript markdown outside workspace renders", "owner", "/root/report.md", "# outside", 200},
		{"missing file is 404", "owner", "/workspace/missing.md", "", 404},
		{"other user is 404", "other", "/workspace/report.md", "", 404},
		{"traversal rejected", "owner", "/workspace/../etc/passwd", "", 400},
		{"missing path is 400", "owner", "", "", 400},
		{"binary file is 415", "owner", "/workspace/photo.png", "", 415},
		{"oversize file is 413", "owner", "/workspace/huge.md", "", 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub.reset()
			r := httptest.NewRequest(http.MethodGet, "/?session="+id+"&path="+url.QueryEscape(tc.path), nil)
			r = sessionHTTPPrincipal(t, r, svc, tc.user, "eng")
			w := httptest.NewRecorder()
			StudioArtifactPDFHandler(w, r)
			if w.Code != tc.status {
				t.Fatalf("status=%d want %d body=%q", w.Code, tc.status, w.Body.String())
			}
			if tc.status != 200 {
				if stub.rendered != "" || stub.browsers != 0 {
					t.Fatalf("prepared browser (%d) or rendered %q on a rejected request", stub.browsers, stub.rendered)
				}
				return
			}
			if stub.browsers != 1 || stub.renderedWith != stub.browser || stub.renderedTO != stub.timeout {
				t.Fatalf("report PDF must render with the dedicated PDF browser and its timeout (browsers=%d timeout=%s)", stub.browsers, stub.renderedTO)
			}
			if stub.cleanups != 1 {
				t.Fatalf("browser cleanup ran %d times, want 1", stub.cleanups)
			}
			if stub.rendered != tc.want {
				t.Fatalf("rendered markdown=%q want %q", stub.rendered, tc.want)
			}
			if ct := w.Header().Get("Content-Type"); ct != "application/pdf" || w.Body.String() != "%PDF-fake" {
				t.Fatalf("content-type=%q body=%q", ct, w.Body.String())
			}
		})
	}
}

// The refactor moved the unbound-session lookup into readUnboundArtifactMarkdown
// and switched every session to the dedicated PDF browser. A trusted local
// (unbound) report must still render through the handler, and renderer and
// provisioning failures must not leak backend details to the client.
func TestUnboundArtifactPDFUsesDedicatedBrowserAndHidesErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.md")
	if err := os.WriteFile(path, []byte("# local report"), 0o600); err != nil {
		t.Fatal(err)
	}
	stub := installReportPDFStub(t)
	get := func() *httptest.ResponseRecorder {
		stub.reset()
		w := httptest.NewRecorder()
		StudioArtifactPDFHandler(w, httptest.NewRequest(http.MethodGet, "/?path="+url.QueryEscape(path), nil))
		return w
	}

	w := get()
	if w.Code != 200 || stub.rendered != "# local report" || stub.renderedWith != stub.browser || stub.cleanups != 1 {
		t.Fatalf("unbound render: status=%d rendered=%q cleanups=%d", w.Code, stub.rendered, stub.cleanups)
	}
	if got := w.Header().Get("Content-Disposition"); !strings.Contains(got, `"report.pdf"`) {
		t.Fatalf("Content-Disposition=%q, want report.pdf", got)
	}

	const secret = "sandbox registry: tenant store not resolved"
	stub.browserErr = errors.New(secret)
	if w = get(); w.Code != 500 || strings.Contains(w.Body.String(), secret) || stub.cleanups != 1 {
		t.Fatalf("browser failure: status=%d body=%q cleanups=%d", w.Code, w.Body.String(), stub.cleanups)
	}
	stub.browserErr, stub.renderErr = nil, errors.New(secret)
	if w = get(); w.Code != 500 || strings.Contains(w.Body.String(), secret) || stub.cleanups != 1 {
		t.Fatalf("render failure: status=%d body=%q cleanups=%d", w.Code, w.Body.String(), stub.cleanups)
	}
}

// Report PDFs follow the slides export contract: with the sandbox enabled they
// render in the caller's dedicated PDF sandbox with the 90s cold-start render
// budget and never fall back to the host or the chat session's own container.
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
	bp, timeout, done, err := reportPDFBrowser(r)
	if err != nil || bp != sandboxed {
		t.Fatalf("browser=%v err=%v, want dedicated sandbox browser", bp, err)
	}
	if timeout != reportPDFColdRenderTimeout || timeout < 90*time.Second {
		t.Fatalf("sandbox render timeout=%s, want the 90s cold-start budget", timeout)
	}
	if gotUser != "owner" || !strings.HasPrefix(gotSession, "slides-pdf-owner") {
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
	if bp, _, _, err := reportPDFBrowser(r); err == nil || bp != nil {
		t.Fatalf("host fallback allowed with sandbox required: %v", bp)
	}

	// Sandbox disabled: host headless Chrome, default timeout, no provisioning.
	sandboxBrowserRequiredFn = func() (bool, string) { return false, "" }
	newSlidesPDFSandboxBrowserFn = func(context.Context, *http.Request, string, string) (*browser.Manager, func(), error) {
		t.Fatal("sandbox provisioned with sandbox disabled")
		return nil, nil, nil
	}
	if bp, timeout, _, err := reportPDFBrowser(r); err != nil || bp != GetLocalPDFBrowserManager() || timeout != 0 {
		t.Fatalf("sandbox disabled: browser=%v timeout=%s err=%v, want local PDF manager with default timeout", bp, timeout, err)
	}
}
