package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/store"
	"github.com/go-rod/rod"
	browserlauncher "github.com/go-rod/rod/lib/launcher"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

// Observes production output without replacing any bytes. Only the separate
// terminal-state frame is withheld: final must carry its own terminal authority.
type finalBrowserWriter struct {
	http.ResponseWriter
	journal *finalBrowserJournal
}
type finalBrowserJournal struct {
	sync.Mutex
	finals, separateTerminal int
	wire                     string
}

func (w finalBrowserWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w finalBrowserWriter) Write(p []byte) (int, error) {
	s := string(p)
	w.journal.Lock()
	defer w.journal.Unlock()
	w.journal.wire += s
	if strings.Contains(s, "event: bot_final_outcome_v1\n") {
		w.journal.finals++
	}
	if strings.Contains(s, "event: bot_run_state\n") && strings.Contains(s, `"status":"succeeded"`) {
		w.journal.separateTerminal++
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

// Real scoped SQLite commit + production history/SSE + built SPA in installed
// headed Chrome. No provider, React injection, browser fetch mock or daemon restart.
func TestBotFinalOutcomeBrowserAcceptance(t *testing.T) {
	if os.Getenv("ASTONISH_BOT_FINAL_BROWSER_ACCEPTANCE") != "1" {
		t.Skip("run scripts/verify-bot-final-outcome.sh")
	}
	bin := os.Getenv("ASTONISH_BOT_BROWSER_PATH")
	if st, e := os.Stat(bin); bin == "" || e != nil || st.IsDir() || st.Mode()&0111 == 0 {
		t.Fatal("explicit installed ASTONISH_BOT_BROWSER_PATH required")
	}
	var pkg struct{ Version string }
	raw, e := os.ReadFile("../../web/package.json")
	if e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(raw, &pkg); e != nil {
		t.Fatal(e)
	}
	dist, e := filepath.Abs(filepath.Join("../../web/dist", pkg.Version))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Join(dist, "index.html")); e != nil {
		t.Fatal("build Studio first", e)
	}
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			f := newInteractiveHTTPFixture(t, "", nil, []string{"chat", "tool:execute"}, scope)
			f.worker.Stop()
			var receipt store.BotMessageReceipt
			if e := json.Unmarshal(f.request("POST", f.path+"/messages", fmt.Sprintf(`{"version":%d,"instructions":"Save and deliver a checked result","idempotency_key":"atomic-final"}`, f.b.Version), 202), &receipt); e != nil {
				t.Fatal(e)
			}
			run := receipt.Run
			worker := execution.WithBotRunIdentity(f.ctx, execution.BotRunIdentity{BotID: f.b.ID, RunID: run.ID, Version: f.b.Version, ActorID: f.b.OwnerID.String(), OrgSlug: "interactive", TeamSlug: "team"})
			lease, e := f.repo.ClaimRun(worker, store.BotClaimRequest{BotID: f.b.ID, RunID: run.ID, WorkerID: "atomic-browser", ExpiresAt: time.Now().Add(5 * time.Minute)})
			if e != nil {
				t.Fatal(e)
			}
			manager := &launcher.BotHomeManager{Backend: synthesisHTTPBackend{files: &synthesisHTTPFiles{root: f.dataDir}}, Bots: f.repo, Scope: scope}
			manager.AuthorizeFileCommit = func(c context.Context, h store.BotHomeBinding, commit func() error) error {
				return f.repo.(store.BotFileCommitStore).WithBotFileCommit(c, h, lease, commit)
			}
			body := []byte("The checked saved result.\n")
			ref, e := manager.PutContent(worker, f.b.ID, store.BotContentArtifact, int64(len(body)), bytes.NewReader(body), 1, nil)
			if e != nil {
				t.Fatal(e)
			}
			record, e := f.repo.(store.BotArtifactStore).CommitArtifact(worker, store.BotArtifactCommit{Lease: lease, Producer: "atomic-browser", CallID: "save", Artifact: store.BotArtifact{ID: uuid.New(), HomeID: f.b.Home.ID, ContentRef: ref, SHA256: ref.SHA256, SizeBytes: ref.SizeBytes, Title: "checked.txt", RelativePath: "checked.txt", MediaType: "text/plain"}})
			if e != nil {
				t.Fatal(e)
			}
			journal := &finalBrowserJournal{}
			disconnect := make(chan context.CancelFunc, 8)
			server := generationHealthBrowserServer(t, f, dist, func(routes *mux.Router, svc *store.Services) {
				svc.BotFilesFactory = func(context.Context, *store.Services, store.BotScope) (store.BotFiles, error) {
					return &browserRegistryFiles{manager: manager}, nil
				}
				root := "/api/studio/bots/{botID}"
				routes.HandleFunc(root+"/snapshot", api.BotSnapshotHandler).Methods("GET")
				routes.HandleFunc(root+"/artifacts", api.BotArtifactsHandler).Methods("GET")
				for _, base := range []string{root + "/files", root + "/artifacts/{artifactID}"} {
					routes.HandleFunc(base+"/stat", api.BotFileStatHandler).Methods("GET")
					routes.HandleFunc(base+"/preview", api.BotFilePreviewHandler).Methods("GET")
					routes.HandleFunc(base+"/download", api.BotFileDownloadHandler).Methods("GET")
				}
				routes.HandleFunc("/api/studio/bots/{botID}/sessions/{sessionID}/events", func(w http.ResponseWriter, r *http.Request) {
					c, cancel := context.WithCancel(r.Context())
					defer cancel()
					select {
					case disconnect <- cancel:
					default:
					}
					api.BotEventsHandler(finalBrowserWriter{w, journal}, r.WithContext(c))
				}).Methods("GET")
			})
			l := browserlauncher.New().Bin(bin).UserDataDir(t.TempDir()).Headless(false).Leakless(false)
			control, e := l.Launch()
			if e != nil {
				t.Fatal(e)
			}
			defer l.Cleanup()
			defer l.Kill()
			browser := rod.New().ControlURL(control).MustConnect()
			defer browser.Close()
			page := browser.MustPage(server.URL + "/#/chat/bots/" + string(scope) + "/" + f.b.ID.String()).Timeout(30 * time.Second)
			page = page.WithPanic(func(v any) {
				text, _ := page.CancelTimeout().Eval(`()=>document.body.innerText`)
				journal.Lock()
				wire := journal.wire
				journal.Unlock()
				t.Fatalf("atomic browser: %v\n%v\nSSE: %s", v, text, wire)
			})
			page.MustElement(`[data-artifact-id="` + record.ID.String() + `"]`).MustVisible()
			page.MustWait(`()=>document.body.innerText.includes('The checked saved result.')`)
			page.MustWait(`()=>document.body.innerText.includes('Working')`)
			page.MustEval(`()=>{window.atomicViolations=[];new MutationObserver(()=>{const s=document.body.innerText;if(s.includes('ATOMIC CHECKED FINAL')&&s.includes('Working'))window.atomicViolations.push(s)}).observe(document.body,{childList:true,subtree:true,characterData:true})}`)
			work, e := f.repo.(store.BotWorkStore).LoadWork(worker, lease)
			if e != nil {
				t.Fatal(e)
			}
			next := work.Clone()
			next.Phase = store.BotWorkFinished
			next.AgentWork.Disposition = store.AgentWorkAnswered
			next.Candidate = &store.BotWorkCandidate{Revision: 1, EventID: uuid.NewString(), Text: "ATOMIC CHECKED FINAL", Artifacts: []store.BotArtifact{record.BotArtifact}, Bodies: map[string]string{record.RelativePath: string(body)}}
			next.Candidate.Digest = next.Candidate.ContentDigest()
			sources := []string{"assignment", "charter"}
			for _, g := range next.Contract.Goals {
				sources = append(sources, "goal:"+g.ID.String())
			}
			for _, a := range next.Contract.Attachments {
				sources = append(sources, a.SourceID)
			}
			next.Criteria = []store.BotWorkCriterion{{ID: "complete", SourceIDs: sources, Text: "Check complete saved result"}}
			next.Review = &store.BotWorkReview{CandidateDigest: next.Candidate.Digest, Criteria: []store.BotCriterionAssessment{{CriterionID: "complete", Verdict: store.BotCriterionSatisfied, Method: store.BotAssessmentModel, EvidenceRefs: []string{"candidate:" + next.Candidate.Digest}, Explanation: "Controlled publication fixture checked saved bytes"}}}
			work, e = f.repo.(store.BotWorkStore).SaveWork(worker, store.BotWorkUpdate{Lease: lease, ExpectedRevision: work.Revision, State: *next})
			if e != nil {
				t.Fatal(e)
			}
			report := store.BotReport{Summary: next.Candidate.Text, Work: store.BuildBotWorkProjection(work), Artifacts: next.Candidate.Artifacts}
			message, e := store.NewBotEmployeeAgentMessage(store.RunSucceeded, report, work)
			if e != nil {
				t.Fatal(e)
			}
			report.EmployeeMessage = &message
			if e = f.repo.CommitRun(worker, store.BotRunCommit{Lease: lease, Status: store.RunSucceeded, Report: report}); e != nil {
				t.Fatal(e)
			}
			page.MustWait(`()=>document.body.innerText.includes('ATOMIC CHECKED FINAL')&&!document.body.innerText.includes('Working')`)
			if page.MustEval(`()=>window.atomicViolations.length`).Int() != 0 {
				t.Fatal("final appeared before terminal in same DOM commit")
			}
			if n := page.MustEval(`()=>[...document.querySelectorAll('p')].filter(p=>p.textContent==='ATOMIC CHECKED FINAL').length`).Int(); n != 1 {
				t.Fatal("final duplicate", n)
			}
			journal.Lock()
			finals := journal.finals
			journal.Unlock()
			if finals != 1 {
				t.Fatal("production canonical final count", finals)
			}
			// Reconnect resumes the persisted cursor; reload reconstructs identical final.
			select {
			case cancel := <-disconnect:
				cancel()
			case <-time.After(time.Second):
				t.Fatal("no live SSE")
			}
			for _, width := range []int{390, 1280} {
				for _, theme := range []string{"light", "dark"} {
					page.MustSetViewport(width, 844, 1, false)
					page.MustEval(`theme=>localStorage.setItem('astonish-theme',theme)`, theme)
					page.MustReload()
					page.MustWait(`()=>document.body.innerText.includes('ATOMIC CHECKED FINAL')&&!document.body.innerText.includes('Working')`)
					if page.MustEval(`()=>[...document.querySelectorAll('p')].filter(p=>p.textContent==='ATOMIC CHECKED FINAL').length`).Int() != 1 {
						t.Fatal("reload duplicated final")
					}
				}
			}
			other := map[store.BotScope]string{store.BotScopePersonal: "team", store.BotScopeTeam: "personal"}[scope]
			if page.MustEval(`async path=>(await fetch(path)).status`, "/api/studio/bots/"+f.b.ID.String()+"/sessions/"+f.b.HomeSessionID.String()+"/history?scope="+other).Int() == 200 {
				t.Fatal("cross scope final exposed")
			}
			if f.pool.calls != 0 || f.model.productions != 0 {
				t.Fatal("publication/reload executed provider")
			}
			t.Log("early artifact remained Working; committed final alone ended matching run; reconnect/reload mobile desktop light dark stable")
		})
	}
}
