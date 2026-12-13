package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/daemon"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/store"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"
)

// Live regression (session 5902d51f): a mandate-bound interactive run outlived
// the 15-minute caller ceiling, asked the owner a question, and the run failed
// with "no Employee answer available" instead of waiting for the answer.
// Answering must renew the caller window from the answer, never from elapsed work.
func TestBotCallerCeilingRenewalHTTPAcceptance(t *testing.T) {
	if runIsolatedBotWorkflow(t) {
		return
	}
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		for _, progress := range []bool{false, true} {
			name := string(scope)
			if progress {
				name += "/progress"
			}
			t.Run(name, func(t *testing.T) { testBotCallerCeilingRenewalHTTP(t, scope, progress) })
		}
	}
}

func testBotCallerCeilingRenewalHTTP(t *testing.T, scope store.BotScope, progress bool) {
	f := newInteractiveHTTPFixture(t, "ask_user", map[string]any{"kind": "text", "prompt": "Which report?"}, []string{"chat", "tool:execute"}, scope)
	f.worker.Stop()
	if progress {
		// The live session ran the durable progress runtime.
		*f.policy = func(context.Context, store.BotMandateRef) (store.BotMandatePolicy, error) {
			return store.BotMandatePolicy{RuntimePolicy: execution.NewBotProgressRuntimePolicy()}, nil
		}
		if err := json.Unmarshal(f.request("POST", f.path+"/pause", fmt.Sprintf(`{"expected_revision":%d,"reason":"pause for reviewed progress policy"}`, f.b.Revision), 200), &f.b); err != nil {
			t.Fatal(err)
		}
		v, err := f.repo.GetVersion(f.ctx, f.b.ID, f.b.Version)
		if err != nil {
			t.Fatal(err)
		}
		v.Budget.RuntimePolicy = execution.NewBotProgressRuntimePolicy()
		body, _ := json.Marshal(store.BotConfigurationRequest{ExpectedRevision: f.b.Revision, ExpectedVersion: f.b.Version, Reviewed: true, Reason: "Isolated caller ceiling acceptance", Autonomy: v.Autonomy, Budget: v.Budget, Delivery: v.Delivery})
		if err := json.Unmarshal(f.request("PUT", f.path+"/configuration", string(body), 200), &f.b); err != nil {
			t.Fatal(err)
		}
		f.db.SetBotActivationReadiness(func(context.Context, store.Bot, store.BotVersion) error { return nil })
		if err := json.Unmarshal(f.request("POST", f.path+"/resume", fmt.Sprintf(`{"expected_revision":%d,"reason":"resume reviewed progress policy"}`, f.b.Revision), 200), &f.b); err != nil {
			t.Fatal(err)
		}
		*f.policy = nil
	}
	policy := func(_ context.Context, ref store.BotMandateRef) (store.BotMandatePolicy, error) {
		p := store.BotMandatePolicy{Scopes: []string{"chat", "tool:execute"}, Constraints: []execution.BotActionResourceConstraint{{Action: execution.CapabilityChat, Resources: []string{ref.BotID.String()}}, {Action: execution.CapabilityToolExecute, Resources: []string{"ask_user"}}}, Limits: execution.BotMandateLimits(config.DefaultBotMandateConfig()), TTL: time.Hour}
		if progress {
			p.RuntimePolicy = execution.NewBotProgressRuntimePolicy()
		}
		return p, nil
	}
	base, _ := execution.PrincipalFromContext(f.ctx)
	base.Authentication = execution.AuthMethodPlatformJWT
	f.model.principal = execution.Principal{Subject: base.Subject, Authentication: execution.AuthMethodBotMandate, Surface: execution.Surface("daemon")}
	// The first production call outlives the caller window, as the live run did.
	const window = 1500 * time.Millisecond
	var slowed atomic.Bool
	assessment := f.model.assessment
	f.model.assessment = func(req *model.LLMRequest) (*model.LLMResponse, bool) {
		if response, ok := assessment(req); ok {
			return response, ok
		}
		if !f.model.called && slowed.CompareAndSwap(false, true) {
			time.Sleep(window + 500*time.Millisecond)
		}
		return nil, false
	}
	cfg := f.workerConfig
	cfg.MandatePolicy = policy
	files := &composedHTTPFiles{disk: &synthesisHTTPFiles{root: f.pool.dir}, repo: f.repo, id: f.b.ID, scope: scope}
	cfg.Prepare = func(c context.Context, q bot.RunRequest, s *launcher.BotChatScope) (*launcher.BotChatSafeResources, error) {
		files.install(c, q, s)
		return &launcher.BotChatSafeResources{WorkspaceDir: "/isolated", ChatConfig: &config.AppConfig{}, Catalog: &launcher.ChatCatalogResources{Pool: f.pool}, PolicyRuntime: agent.BotPolicyRuntime{Mandate: q.Mandate, Guard: restartMandateGuard{q, f.repo}, Classifier: launcher.BotCatalogueClassifier{}}, VerifyIsolation: func(c context.Context) error { return c.Err() }, Cleanup: func() {}}, nil
	}
	worker, err := daemon.NewBotWorker(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Stop()
	org, err := f.db.ForOrg(base.OrgSlug)
	if err != nil {
		t.Fatal(err)
	}
	personal := org.ForUser(base.Subject)
	team := org.ForTeam(base.TeamSlug)
	svc := &store.Services{TenantRouter: f.db, Bots: team.Bots(), Sessions: team.Sessions(), PersonalBots: personal.Bots(), PersonalSessions: personal.Sessions(), BotMandatePolicy: policy, BotInteractiveReady: true}
	router := mux.NewRouter()
	root := "/api/studio/bots"
	router.HandleFunc(root+"/{botID}/messages", api.BotMessageHandler).Methods("POST")
	router.HandleFunc(root+"/{botID}/approvals/{approvalID}/approve-and-continue", api.BotApproveContinueHandler).Methods("POST")
	var caller atomic.Value // execution.Principal for the next request
	var evidenceTTL atomic.Int64
	caller.Store(base)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := caller.Load().(execution.Principal)
		ctx, e := execution.WithPrincipal(f.ctx, p)
		if e != nil {
			t.Fatal(e)
		}
		ctx, e = execution.WithAuthenticationEvidence(ctx, execution.AuthenticationEvidence{Method: p.Authentication, ExpiresAt: time.Now().Add(time.Duration(evidenceTTL.Load()))})
		if e != nil {
			t.Fatal(e)
		}
		router.ServeHTTP(w, r.WithContext(store.WithServices(ctx, svc)))
	}))
	defer server.Close()
	post := func(path string, body any, want int) []byte {
		t.Helper()
		raw, _ := json.Marshal(body)
		res, err := server.Client().Post(server.URL+path+"?scope="+string(scope), "application/json", strings.NewReader(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out, _ := io.ReadAll(res.Body)
		if res.StatusCode != want {
			t.Fatalf("POST %s: %d want %d: %s", path, res.StatusCode, want, out)
		}
		return out
	}
	poll := func(id store.RunID) *store.BotRun {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; {
			if err := worker.Poll(context.Background()); err != nil {
				t.Fatal(err)
			}
			run, err := f.repo.GetRun(f.ctx, f.b.ID, id)
			if err != nil {
				t.Fatal(err)
			}
			if (run.Status != store.RunQueued && run.Status != store.RunRunning) || time.Now().After(deadline) {
				return run
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	// (A) The caller window lapses while the mandate is valid; the question must survive.
	evidenceTTL.Store(int64(window))
	var receipt store.BotMessageReceipt
	if err := json.Unmarshal(post(f.path+"/messages", map[string]any{"version": f.b.Version, "instructions": "Use the requested tool", "idempotency_key": "ceiling"}, http.StatusAccepted), &receipt); err != nil {
		t.Fatal(err)
	}
	if admitted, err := f.repo.GetRun(f.ctx, f.b.ID, receipt.Run.ID); err != nil || admitted.MandateRef == nil || admitted.CallerCeiling == nil {
		t.Fatalf("fixture did not admit a mandate-bound interactive run: %+v %v", admitted, err)
	}
	run := poll(receipt.Run.ID)
	if !slowed.Load() {
		t.Fatal("fixture never outlived the caller window")
	}
	if run.CallerCeiling == nil || time.Now().Before(run.CallerCeiling.ExpiresAt) {
		t.Fatalf("caller ceiling did not lapse during work: %+v", run.CallerCeiling)
	}
	if run.Status != store.RunWaitingApproval {
		t.Fatalf("question after caller-window expiry did not wait for the owner: status=%s report=%+v", run.Status, run.Report)
	}
	approvals, err := f.repo.ListApprovals(f.ctx, f.b.ID, store.BotPage{})
	if err != nil || len(approvals) != 1 || approvals[0].Status != store.ApprovalPending || approvals[0].Interaction == nil {
		t.Fatalf("question approval not pending: %+v %v", approvals, err)
	}
	a := approvals[0]
	answer := map[string]any{"action_digest": a.ActionDigest, "response": map[string]any{"question_id": a.Interaction.QuestionID, "answer": "Quarterly report"}}
	// (C) A different authenticated subject cannot answer or renew.
	other := base
	other.Subject = "11111111-1111-4111-8111-111111111111"
	caller.Store(other)
	evidenceTTL.Store(int64(store.DefaultBotRuntime))
	post(f.path+"/approvals/"+a.ID.String()+"/approve-and-continue", answer, http.StatusForbidden)
	unchanged, err := f.repo.GetRun(f.ctx, f.b.ID, run.ID)
	if err != nil || unchanged.CallerCeiling == nil || !unchanged.CallerCeiling.ExpiresAt.Equal(run.CallerCeiling.ExpiresAt) || unchanged.Status != store.RunWaitingApproval {
		t.Fatalf("rejected answer changed the run: %+v %v", unchanged, err)
	}
	// (B) The authenticated owner's answer renews the window from the answer.
	caller.Store(base)
	answeredAt := time.Now()
	post(f.path+"/approvals/"+a.ID.String()+"/approve-and-continue", answer, http.StatusAccepted)
	renewed, err := f.repo.GetRun(f.ctx, f.b.ID, run.ID)
	if err != nil || renewed.CallerCeiling == nil || renewed.CallerCeiling.ExpiresAt.Before(answeredAt.Add(store.DefaultBotRuntime-time.Second)) {
		t.Fatalf("owner answer did not renew the caller window: %+v %v", renewed.CallerCeiling, err)
	}
	if renewed.CallerCeiling.ExpiresAt.After(time.Now().Add(store.DefaultBotRuntime + time.Second)) {
		t.Fatal("renewal exceeded the fresh request evidence")
	}
	final := poll(run.ID)
	if final.Status != store.RunSucceeded && final.Status != store.RunPartial && final.Status != store.RunWaitingApproval {
		t.Fatalf("answered run did not continue: status=%s report=%+v", final.Status, final.Report)
	}
}
