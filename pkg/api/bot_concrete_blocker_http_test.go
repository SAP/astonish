package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/SAP/astonish/pkg/api"
	"github.com/gorilla/mux"
	"io"
	"iter"
	"net/http"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/daemon"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
)

type concreteBlockerHTTPModel struct {
	calls  int
	reason store.BotEmployeeFailureReason
}

func (*concreteBlockerHTTPModel) Name() string { return "interactive-http" }
func (m *concreteBlockerHTTPModel) GenerateContent(context.Context, *model.LLMRequest, bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		m.calls++
		yield(nil, fmt.Errorf("SECRET wrapper: %w", &execution.OperationalBlocker{Reason: string(m.reason), Cause: errors.New("SECRET raw provider")}))
	}
}

// Production worker and scoped HTTP/SQLite: model failure is thrown only after
// trusted preparation has saved and registered bytes in this run's Home.
func TestBotConcreteBlockerWorkerHTTP(t *testing.T) {
	for _, reason := range []store.BotEmployeeFailureReason{store.BotEmployeeReasonMediaEstimator, store.BotEmployeeReasonToolUnavailable} {
		t.Run(string(reason), func(t *testing.T) {
			f := newInteractiveHTTPFixture(t, "", nil, []string{"chat", "tool:execute"}, store.BotScopePersonal)
			f.worker.Stop()
			mdl := &concreteBlockerHTTPModel{reason: reason}
			cfg := f.workerConfig
			cfg.ResolveModel = func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
				return mdl, nil
			}
			cfg.ModelOptions.EstimateInput = func(context.Context, *model.LLMRequest) (int64, error) { return 100, nil }
			prepare := cfg.Prepare
			var record *store.BotArtifactRecord
			cfg.Prepare = func(ctx context.Context, q bot.RunRequest, scope *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
				resources, err := prepare(ctx, q, scope)
				if err != nil {
					return resources, err
				}
				manager := &launcher.BotHomeManager{Backend: synthesisHTTPBackend{files: &synthesisHTTPFiles{root: f.dataDir}}, Bots: f.repo, Scope: f.scope}
				manager.AuthorizeFileCommit = func(c context.Context, h store.BotHomeBinding, commit func() error) error {
					return f.repo.(store.BotFileCommitStore).WithBotFileCommit(c, h, q.Run.Lease, commit)
				}
				body := []byte("saved before provider failure\n")
				ref, err := manager.PutContent(ctx, q.Bot.ID, store.BotContentArtifact, int64(len(body)), bytes.NewReader(body), 1, nil)
				if err != nil {
					return resources, err
				}
				record, err = f.repo.(store.BotArtifactStore).CommitArtifact(ctx, store.BotArtifactCommit{Lease: q.Run.Lease, Producer: "blocker-http", CallID: "save", Artifact: store.BotArtifact{ID: uuid.New(), HomeID: q.Bot.Home.ID, ContentRef: ref, SHA256: ref.SHA256, SizeBytes: ref.SizeBytes, Title: "saved.txt", RelativePath: "saved.txt", MediaType: "text/plain"}})
				return resources, err
			}
			worker, err := daemon.NewBotWorker(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer worker.Stop()
			var receipt store.BotMessageReceipt
			if err = json.Unmarshal(f.request("POST", f.path+"/messages", fmt.Sprintf(`{"version":%d,"instructions":"Stock Market News: inspect the saved screenshot","idempotency_key":"concrete-blocker"}`, f.b.Version), 202), &receipt); err != nil {
				t.Fatal(err)
			}
			if err = worker.Poll(f.ctx); err != nil {
				t.Fatal(err)
			}
			run, err := f.repo.GetRun(f.ctx, f.b.ID, receipt.Run.ID)
			if err != nil || run.Status != store.RunFailed || record == nil || mdl.calls != 1 {
				t.Fatalf("failure/calls/saved artifact: run=%+v err=%v calls=%d artifact=%+v", run, err, mdl.calls, record)
			}
			home := f.path + "/sessions/" + f.b.HomeSessionID.String() + "/stream"
			for range 2 {
				history := string(f.request("GET", home, "", 200))
				if canonicalHTTPReportCount(t, history, "bot-report:"+run.ID.String()) != 1 || strings.Contains(history, "SECRET") || strings.Contains(history, "couldn't complete") {
					t.Fatal("lossy or duplicate blocker", history)
				}
				if !strings.Contains(history, map[store.BotEmployeeFailureReason]string{store.BotEmployeeReasonMediaEstimator: "media token estimator", store.BotEmployeeReasonToolUnavailable: "required tool"}[reason]) {
					t.Fatal("concrete reason absent", history)
				}
			}
			final, err := f.repo.(interface {
				ReadBotFinalOutcome(context.Context, store.BotID, store.RunID, int64) (*store.BotFinalOutcome, error)
			}).ReadBotFinalOutcome(f.ctx, f.b.ID, run.ID, run.StateSequence)
			if err != nil || final.RunState.Status != store.RunFailed || final.FinalText != run.Report.EmployeeMessage.Text {
				t.Fatal("atomic final mismatch", final, err)
			}
			if mdl.calls != 1 {
				t.Fatal("restore allocated narration")
			}
			manager := &launcher.BotHomeManager{Backend: synthesisHTTPBackend{files: &synthesisHTTPFiles{root: f.dataDir}}, Bots: f.repo, Scope: f.scope}
			filesServer := generationHealthBrowserServer(t, f, "", func(routes *mux.Router, svc *store.Services) {
				svc.BotFilesFactory = func(context.Context, *store.Services, store.BotScope) (store.BotFiles, error) {
					return &browserRegistryFiles{manager: manager}, nil
				}
				routes.HandleFunc("/api/studio/bots/{botID}/artifacts/{artifactID}/download", api.BotFileDownloadHandler).Methods("GET")
			})
			res, err := http.Get(filesServer.URL + f.path + "/artifacts/" + record.ID.String() + "/download?scope=" + string(f.scope))
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || res.StatusCode != 200 || string(body) != "saved before provider failure\n" {
				t.Fatalf("saved artifact download: %d %q %v", res.StatusCode, body, err)
			}
			t.Logf("reason=%s failed canonical final exactly once; provider calls=1; artifact durably saved before error", reason)
		})
	}
}
