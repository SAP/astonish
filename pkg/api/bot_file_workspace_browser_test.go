package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/store"
	"github.com/go-rod/rod"
	browserlauncher "github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

// Controlled retained filesystem, production HTTP handlers and built Studio. No
// DOM mocking, worker polling, model invocation, daemon restart or live data.
type browserWorkspaceFiles struct {
	store.BotFiles
	root  string
	lists atomic.Int64
}

func (f *browserWorkspaceFiles) Stat(ctx context.Context, _ store.BotID, p string) (*store.BotFileEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if filepath.Base(p) != p {
		return nil, store.ErrBotForbidden
	}
	st, err := os.Stat(filepath.Join(f.root, p))
	if err != nil {
		return nil, err
	}
	return &store.BotFileEntry{Path: p, Kind: store.BotFileRegular, SizeBytes: st.Size(), Freshness: fmt.Sprint(st.ModTime().UnixNano())}, nil
}
func (f *browserWorkspaceFiles) List(ctx context.Context, id store.BotID, p, c string, n int) (*store.BotFilePage, error) {
	f.lists.Add(1)
	if p != "" || c != "" {
		return nil, store.ErrBotNotFound
	}
	out := &store.BotFilePage{Entries: []store.BotFileEntry{}}
	for _, name := range []string{"MEMORY.md", "report.md", "large.bin", "page.html", ".notes.md", ".env", ".stage-incomplete"} {
		e, err := f.Stat(ctx, id, name)
		if err != nil {
			return nil, err
		}
		out.Entries = append(out.Entries, *e)
	}
	return out, nil
}

type browserSectionReader struct {
	io.Reader
	io.Closer
}

func (f *browserWorkspaceFiles) Open(ctx context.Context, id store.BotID, p string, r store.BotFileRange) (*store.BotFileStream, error) {
	e, err := f.Stat(ctx, id, p)
	if err != nil {
		return nil, err
	}
	h, err := os.Open(filepath.Join(f.root, p))
	if err != nil {
		return nil, err
	}
	length := e.SizeBytes - r.Offset
	if r.Length > 0 {
		length = r.Length
	}
	return &store.BotFileStream{Entry: *e, ReadCloser: browserSectionReader{io.NewSectionReader(h, r.Offset, length), h}}, nil
}

// The public publication receipt is controlled in this browser tier; worker and
// transaction provenance are proved by separate production publication tests.
type browserPublicationRepo struct {
	store.BotStore
	publication store.BotFilePublication
}

func (r browserPublicationRepo) ReadFilePublication(ctx context.Context, b store.BotID, run store.RunID, seq int64) (*store.BotFilePublication, error) {
	if _, err := r.BotStore.Get(ctx, b); err != nil {
		return nil, err
	}
	if b != r.publication.BotID || run != r.publication.RunID || seq != r.publication.ReportSequence {
		return nil, store.ErrBotNotFound
	}
	p := r.publication
	return &p, nil
}
func TestBotFileWorkspaceBrowserAcceptance(t *testing.T) {
	_ = os.Remove("/tmp/astonish-bot-file-workspace-browser-evidence.json")
	if os.Getenv("ASTONISH_MEMORY_BROWSER_ACCEPTANCE") != "1" {
		t.Skip("set ASTONISH_MEMORY_BROWSER_ACCEPTANCE=1 after building Studio")
	}
	bin := os.Getenv("ASTONISH_BOT_BROWSER_PATH")
	if bin == "" {
		bin = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
		if _, err := os.Stat(bin); err != nil {
			t.Fatal("installed browser executable required", err)
		}
	}
	var pkg struct{ Version string }
	raw, err := os.ReadFile("../../web/package.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &pkg); err != nil {
		t.Fatal(err)
	}
	dist, err := filepath.Abs(filepath.Join("../../web/dist", pkg.Version))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(dist, "index.html")); err != nil {
		t.Fatal("build Studio first", err)
	}
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			f := newInteractiveHTTPFixture(t, "", nil, []string{"chat", "tool:execute"}, scope)
			files := &browserWorkspaceFiles{root: t.TempDir()}
			large := bytes.Repeat([]byte{0, 255, 19, 42}, (17<<20)/4)
			for name, data := range map[string][]byte{".notes.md": []byte("# Hidden notes"), ".env": []byte("SECRET=never-public"), ".stage-incomplete": []byte("partial"), "MEMORY.md": []byte("# Compact memory\nSee report.md."), "report.md": []byte("# Retained report\nSource on disk."), "page.html": []byte("<script>window.executedFile=true</script>"), "large.bin": large} {
				if err := os.WriteFile(filepath.Join(files.root, name), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var pngBytes bytes.Buffer
			if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 1440, 900))); err != nil {
				t.Fatal(err)
			}
			run, err := f.repo.RequestRun(f.ctx, store.BotRunRequest{BotID: f.b.ID, Version: f.b.Version, Trigger: store.TriggerManual, Instructions: "Retained browser files", IdempotencyKey: "files"})
			if err != nil {
				t.Fatal(err)
			}
			workerCtx := execution.WithBotRunIdentity(f.ctx, execution.BotRunIdentity{BotID: f.b.ID, RunID: run.ID, Version: f.b.Version, ActorID: f.b.OwnerID.String(), OrgSlug: "interactive", TeamSlug: "team"})
			lease, err := f.repo.ClaimRun(workerCtx, store.BotClaimRequest{BotID: f.b.ID, RunID: run.ID, WorkerID: "browser-files", ExpiresAt: time.Now().Add(5 * time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			org, err := f.db.ForOrg("interactive")
			if err != nil {
				t.Fatal(err)
			}
			manager := &launcher.BotHomeManager{Backend: synthesisHTTPBackend{files: &synthesisHTTPFiles{root: f.dataDir}}, Bots: f.repo, Scope: scope}
			manager.AuthorizeFileCommit = func(c context.Context, h store.BotHomeBinding, commit func() error) error {
				return f.repo.(store.BotFileCommitStore).WithBotFileCommit(c, h, lease, commit)
			}
			var records []store.BotArtifactRecord
			for name, data := range map[string][]byte{"capture.png": pngBytes.Bytes(), "page.html": []byte("<script>window.executedFile=true</script>"), "icon.svg": []byte(`<svg onload="window.executedFile=true"></svg>`), "large.bin": large} {
				ref, err := manager.PutContent(workerCtx, f.b.ID, store.BotContentArtifact, int64(len(data)), bytes.NewReader(data), 1, nil)
				if err != nil {
					t.Fatal(err)
				}
				media := "application/octet-stream"
				if name == "capture.png" {
					media = "image/png"
				}
				if name == "page.html" {
					media = "text/html"
				}
				if name == "icon.svg" {
					media = "image/svg+xml"
				}
				record, err := f.repo.(store.BotArtifactStore).CommitArtifact(workerCtx, store.BotArtifactCommit{Lease: lease, Producer: "browser-fixture", CallID: name, Artifact: store.BotArtifact{ID: uuid.New(), HomeID: f.b.Home.ID, ContentRef: ref, SHA256: ref.SHA256, SizeBytes: ref.SizeBytes, Title: name, RelativePath: name, MediaType: media}})
				if err != nil {
					t.Fatal(err)
				}
				records = append(records, *record)
			}
			// Worker availability is not Home delivery. Bind the accepted source to
			// these same immutable records, then let production publication append Home.
			workStore := f.repo.(store.BotWorkStore)
			work, err := workStore.LoadWork(workerCtx, lease)
			if err != nil {
				t.Fatal(err)
			}
			next := work.Clone()
			next.Phase = store.BotWorkFinished
			next.AgentWork.Disposition = store.AgentWorkAnswered
			next.Candidate = &store.BotWorkCandidate{Revision: 1, EventID: uuid.NewString(), Text: "Retained browser files checked and ready."}
			for _, record := range records {
				next.Candidate.Artifacts = append(next.Candidate.Artifacts, record.BotArtifact)
			}
			next.Candidate.Digest = next.Candidate.ContentDigest()
			sources := []string{"assignment", "charter"}
			for _, goal := range next.Contract.Goals {
				sources = append(sources, "goal:"+goal.ID.String())
			}
			for _, attachment := range next.Contract.Attachments {
				sources = append(sources, attachment.SourceID)
			}
			next.Criteria = []store.BotWorkCriterion{{ID: "files", SourceIDs: sources, Text: "Deliver the checked retained browser artifacts"}}
			next.Review = &store.BotWorkReview{CandidateDigest: next.Candidate.Digest, Criteria: []store.BotCriterionAssessment{{CriterionID: "files", Verdict: store.BotCriterionSatisfied, Method: store.BotAssessmentModel, EvidenceRefs: []string{"candidate:" + next.Candidate.Digest}, Explanation: "Controlled fixture supplied exact immutable image, HTML, SVG and binary bytes."}}}
			work, err = workStore.SaveWork(workerCtx, store.BotWorkUpdate{Lease: lease, ExpectedRevision: work.Revision, State: *next})
			if err != nil {
				t.Fatal(err)
			}
			report := store.BotReport{Summary: next.Candidate.Text, Work: store.BuildBotWorkProjection(work), Artifacts: next.Candidate.Artifacts}
			message, err := store.NewBotEmployeeAgentMessage(store.RunSucceeded, report, work)
			if err != nil {
				t.Fatal(err)
			}
			report.EmployeeMessage = &message
			if err = f.repo.CommitRun(workerCtx, store.BotRunCommit{Lease: lease, Status: store.RunSucceeded, Report: report}); err != nil {
				t.Fatal(err)
			}
			publication, err := f.repo.(store.BotPublicationStore).PublishReport(f.ctx, store.BotPublicationRequest{BotID: f.b.ID, RunID: run.ID})
			if err != nil {
				t.Fatal(err)
			}
			envelope, err := publication.FilePublication()
			if err != nil || envelope == nil || len(envelope.Artifacts) != len(records) {
				t.Fatalf("accepted file publication missing: %+v %v", envelope, err)
			}
			for i, artifact := range envelope.Artifacts {
				if artifact.ID != records[i].ID || artifact.SHA256 != records[i].SHA256 || artifact.SizeBytes != records[i].SizeBytes {
					t.Fatal("accepted publication changed immutable artifact identity")
				}
			}
			var capture store.BotArtifactRecord
			for _, r := range records {
				if r.Title == "capture.png" {
					capture = r
				}
			}
			server := generationHealthBrowserServer(t, f, dist, func(routes *mux.Router, svc *store.Services) {
				svc.BotFilesFactory = func(context.Context, *store.Services, store.BotScope) (store.BotFiles, error) {
					return &browserRegistryFiles{BotFiles: files, manager: manager}, nil
				}
				root := "/api/studio/bots/{botID}"
				routes.HandleFunc(root+"/artifacts", api.BotArtifactsHandler).Methods("GET")
				routes.HandleFunc(root+"/sessions/{sessionID}/events", api.BotEventsHandler).Methods("GET")
				for _, base := range []string{root + "/files", root + "/artifacts/{artifactID}", root + "/runs/{runID}/reports/{reportSequence}/artifacts/{artifactID}"} {
					routes.HandleFunc(base+"/stat", api.BotFileStatHandler).Methods("GET")
					routes.HandleFunc(base+"/preview", api.BotFilePreviewHandler).Methods("GET")
					routes.HandleFunc(base+"/download-ticket", api.BotFileDownloadTicketHandler).Methods("POST")
					routes.HandleFunc(base+"/download", api.BotFileDownloadHandler).Methods("GET", "HEAD")
				}
			})
			// Registry identity rejects cross-scope and forged IDs before any bytes open.
			_ = org
			launch := browserlauncher.New().Bin(bin).UserDataDir(t.TempDir()).Headless(false).Leakless(false)
			control, err := launch.Launch()
			if err != nil {
				t.Fatal(err)
			}
			defer launch.Cleanup()
			browser := rod.New().ControlURL(control).MustConnect()
			defer browser.Close()
			downloads := t.TempDir()
			if err := (proto.BrowserSetDownloadBehavior{Behavior: proto.BrowserSetDownloadBehaviorBehaviorAllow, DownloadPath: downloads}).Call(browser); err != nil {
				t.Fatal(err)
			}
			page := browser.MustPage(server.URL + "/#/chat/bots/" + string(scope) + "/" + f.b.ID.String()).Timeout(40 * time.Second)
			page = page.WithPanic(func(v any) {
				text, _ := page.CancelTimeout().Eval(`()=>document.body.innerText`)
				t.Fatalf("browser: %v\n%v", v, text)
			})
			page.MustElement(`[aria-label="Bot workspace"]`).MustVisible()
			selector := `[data-artifact-id="` + capture.ID.String() + `"]`
			page.MustElement(selector + " img").MustVisible()
			page.MustWait(`() => {const i=document.querySelector('` + selector + ` img');return i?.naturalWidth===1440&&i.naturalHeight===900}`)
			if files.lists.Load() != 0 {
				t.Fatal("closed title eagerly listed mutable files")
			}
			open := func() {
				page.MustElement(`[aria-label="Interactive files"]`).MustClick()
				page.MustElement(`aside[aria-label="Files"]`).MustVisible()
				page.MustElement(`aside [title="capture.png"]`).MustVisible()
			}
			download := func(surface string, name string, want []byte) {
				page.MustElement(surface).MustElementR("button", "^Download$").MustClick()
				deadline := time.Now().Add(15 * time.Second)
				var data []byte
				for time.Now().Before(deadline) {
					data, err = os.ReadFile(filepath.Join(downloads, name))
					if err == nil && bytes.Equal(data, want) {
						break
					}
					time.Sleep(50 * time.Millisecond)
				}
				if !bytes.Equal(data, want) {
					t.Fatalf("native %s download mismatch %v", name, err)
				}
				if err = os.Remove(filepath.Join(downloads, name)); err != nil {
					t.Fatal(err)
				}
			}
			download(selector, "capture.png", pngBytes.Bytes())
			open()
			page.MustElement(`aside [title="capture.png"]`).MustClick()
			page.MustElement("aside " + selector + " img").MustVisible()
			download("aside "+selector, "capture.png", pngBytes.Bytes())
			page.MustElementR("button", "^Back to files$").MustClick()
			for _, name := range []string{"page.html", "icon.svg"} {
				page.MustElement(`aside [title="` + name + `"]`).MustClick()
				page.MustElement("aside pre").MustVisible()
				if page.MustEval(`() => window.executedFile===true`).Bool() {
					t.Fatal("active HTML/SVG executed")
				}
				page.MustElementR("button", "^Back to files$").MustClick()
			}
			page.MustElement(`aside [title="large.bin"]`).MustClick()
			download("aside [data-artifact-id]", "large.bin", large)
			page.MustElement(`[aria-label="Close files"]`).MustClick()
			page.MustReload()
			page.MustElement(selector + " img").MustVisible()
			if len(page.MustElements(selector)) != 1 {
				t.Fatal("duplicate restored ready artifact")
			}
			for _, width := range []int{390, 1280} {
				for _, theme := range []string{"light", "dark"} {
					page.MustSetViewport(width, 844, 1, false)
					page.MustEval(`theme => localStorage.setItem('astonish-theme',theme)`, theme)
					page.MustReload()
					page.MustElement(`[aria-label="Interactive files"]`).MustVisible()
					open()
					if !page.MustEval(`() => {const r=document.querySelector('aside').getBoundingClientRect();return r.left>=0&&r.right<=innerWidth&&r.top>=0&&r.bottom<=innerHeight}`).Bool() {
						t.Fatal("files pane outside viewport")
					}
					if page.MustEval(`() => /Details|Database-backed Configuration|Show hidden|Execution setup/.test(document.querySelector('aside').innerText)`).Bool() {
						t.Fatal("files-only pane leaked Details")
					}
					page.MustElement(`[aria-label="Close files"]`).MustClick()
				}
			}
			for _, url := range []string{
				"/api/studio/bots/" + f.b.ID.String() + "/artifacts?scope=" + map[store.BotScope]string{store.BotScopePersonal: "team", store.BotScopeTeam: "personal"}[scope],
				"/api/studio/bots/" + f.b.ID.String() + "/artifacts/" + uuid.NewString() + "/download?scope=" + string(scope),
			} {
				if page.MustEval(`async url=>(await fetch(url)).status`, url).Int() == 200 {
					t.Fatal("cross-scope/forged artifact exposed")
				}
			}
			// Existing working-file API security remains available but not in the flat library.
			for _, path := range []string{".env", ".stage-incomplete"} {
				code := page.MustEval(`async p => (await fetch('/api/studio/bots/`+f.b.ID.String()+`/files/preview?scope=`+string(scope)+`&path='+encodeURIComponent(p))).status`, path).Int()
				if code == 200 {
					t.Fatal("protected file exposed", path)
				}
			}
			if f.model.productions != 0 || f.pool.calls != 0 {
				t.Fatal("file reads ran the Bot")
			}
			t.Logf("scope=%s built headed Studio floating title, production registry events, inert HTML/SVG, native image and 17MiB download sha256=%x, reload, no model", scope, sha256.Sum256(pngBytes.Bytes()))
		})
	}
	if t.Failed() {
		return // A failed scope must never leave a successful live receipt.
	}
	source, err := os.ReadFile("bot_file_workspace_browser_test.go")
	if err != nil {
		t.Fatal(err)
	}
	evidence, _ := json.Marshal(map[string]any{"test": "TestBotFileWorkspaceBrowserAcceptance", "at": time.Now().UTC(), "source_sha256": fmt.Sprintf("%x", sha256.Sum256(source)), "headed": true, "passed": true, "scopes": []string{"personal", "team"}, "native_download": true, "reload": true})
	// Publish the stable acceptance receipt atomically without following a preexisting symlink.
	receipt, err := os.CreateTemp("/tmp", "astonish-bot-file-workspace-browser-evidence.json-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(receipt.Name()) })
	if _, err = receipt.Write(evidence); err != nil {
		_ = receipt.Close()
		t.Fatal(err)
	}
	if err = receipt.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(receipt.Name(), "/tmp/astonish-bot-file-workspace-browser-evidence.json"); err != nil {
		t.Fatal(err)
	}
}

type browserRegistryFiles struct {
	store.BotFiles
	manager *launcher.BotHomeManager
}

func (f *browserRegistryFiles) OpenContent(ctx context.Context, ref store.BotContentRef, r store.BotFileRange) (*store.BotFileStream, error) {
	s, e := f.manager.OpenContent(ctx, ref, r)
	if e == nil {
		s.Entry = store.BotFileEntry{Kind: store.BotFileRegular, SHA256: ref.SHA256, SizeBytes: ref.SizeBytes}
	}
	return s, e
}
