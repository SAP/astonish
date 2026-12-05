package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"
)

// Actual Docker helpers and HTTP admission; no provider, user daemon, image
// mutation, pulling, or scripted transport failure. Only the LLM is controlled.
func TestEmployeeTitleHomePrerequisiteFailureDocker(t *testing.T) {
	if os.Getenv("ASTONISH_TEST_DOCKER") != "1" {
		t.Fatal("ASTONISH_TEST_DOCKER=1 required")
	}
	f := newExecutorDockerAcceptance(t)
	m := &startupConflictModel{t: t, entered: make(chan struct{}), release: make(chan struct{}), workerStarted: make(chan struct{})}
	defer m.once.Do(func() { close(m.release) })
	f.worker.config.ModelOptions.EstimateInput = browserAcceptanceEstimateInput
	f.worker.config.ResolveModel = func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
		return m, nil
	}
	factory, e := launcher.NewBotChatAgentFactory(launcher.BotChatFactoryConfig{LoadScope: f.worker.loadScope, Prepare: f.worker.prepareAuthorizedSchedules, ContextWindow: 32768, WrapModel: func(c context.Context, l model.LLM, b execution.RunBudget) (model.LLM, error) {
		return provider.NewBudgetLLM(l, b, botModelBudgetOptions(l, f.worker.config.ModelOptions))
	}})
	if e != nil {
		t.Fatal(e)
	}
	adapter, e := api.NewBotChatRuntimeAdapter(factory)
	if e != nil {
		t.Fatal(e)
	}
	f.worker.runtime = botMeteredRuntime{Runtime: adapter}
	org, e := f.db.ForOrg(f.org)
	if e != nil {
		t.Fatal(e)
	}
	principal := execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: f.owner, OrgSlug: f.org, TeamSlug: "team", Authenticated: true, Scopes: []string{"chat", "tool:execute"}}
	c, e := execution.WithPrincipal(f.ctx, principal)
	if e != nil {
		t.Fatal(e)
	}
	c, e = execution.WithAuthenticationEvidence(c, execution.AuthenticationEvidence{Method: principal.Authentication, ExpiresAt: time.Now().Add(time.Hour)})
	if e != nil {
		t.Fatal(e)
	}
	c = store.WithTenantContext(c, &store.TenantContext{UserID: f.owner, OrgSlug: f.org, TeamSlug: "team"})
	c = store.WithServices(c, &store.Services{Mode: store.ModePlatform, Platform: f.db, TenantRouter: f.db, PersonalBots: f.repo, Bots: org.ForTeam("team").Bots(), PersonalSessions: org.ForUser(f.owner).Sessions(), Sessions: org.ForTeam("team").Sessions(), BotInteractiveReady: true, BotTurnRegistry: f.worker.config.TurnRegistry, BotMandatePolicy: f.worker.config.MandatePolicy})
	router := mux.NewRouter()
	router.HandleFunc("/bots/{botID}/runs/{runID}", api.BotRunHandler).Methods("GET")
	router.HandleFunc("/bots/{botID}/activity", api.BotActivityHandler).Methods("GET")
	router.HandleFunc("/bots/{botID}/messages", api.BotMessageHandler).Methods("POST")
	router.HandleFunc("/bots", api.BotCreateHandler).Methods("POST")
	router.HandleFunc("/bots/{botID}/approvals/{approvalID}/approve-and-continue", api.BotApproveContinueHandler).Methods("POST")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { router.ServeHTTP(w, r.WithContext(c)) }))
	defer server.Close()
	post := func(path string, value any, status int) []byte {
		t.Helper()
		raw, _ := json.Marshal(value)
		r, e := server.Client().Post(server.URL+path, "application/json", strings.NewReader(string(raw)))
		if e != nil {
			t.Fatal(e)
		}
		defer r.Body.Close()
		out, _ := io.ReadAll(r.Body)
		if r.StatusCode != status {
			t.Fatalf("%s status=%d %s", path, r.StatusCode, out)
		}
		return out
	}
	var created struct {
		store.Bot
		InitialTurn *store.BotMessageReceipt `json:"initial_turn"`
	}
	if e = json.Unmarshal(post("/bots?scope=personal", map[string]any{"name": "Inspect a public page", "start_from_title": true, "idempotency_key": "startup-title"}, 201), &created); e != nil || created.InitialTurn == nil {
		t.Fatalf("create %v %+v", e, created)
	}

	if e = org.ForUser(f.owner).SetSessionPin(c, created.HomeSessionID.String(), "controlled", "model"); e != nil {
		t.Fatal(e)
	}
	if e = f.worker.Poll(f.ctx); e != nil {
		t.Fatal(e)
	}
	approvals, e := f.repo.ListApprovals(c, created.ID, store.BotPage{})
	if e != nil || len(approvals) != 1 {
		t.Fatalf("title question: %v %v", approvals, e)
	}
	a := approvals[0]
	// An unrelated leased assignment remains active throughout preparation failure.
	other, e := f.repo.RequestRun(c, store.BotRunRequest{BotID: f.bot.ID, Version: f.bot.Version, Trigger: store.TriggerManual, Instructions: "Unrelated active assignment", IdempotencyKey: "unaffected-active"})
	if e != nil {
		t.Fatal(e)
	}
	otherCtx := execution.WithBotRunIdentity(c, execution.BotRunIdentity{BotID: f.bot.ID, RunID: other.ID, Version: other.Version, ActorID: f.owner, OrgSlug: f.org, TeamSlug: "team"})
	if _, e = f.repo.ClaimRun(otherCtx, store.BotClaimRequest{BotID: f.bot.ID, RunID: other.ID, WorkerID: "unrelated-active-worker", Now: time.Now(), ExpiresAt: time.Now().Add(4 * time.Minute)}); e != nil {
		t.Fatal(e)
	}
	otherBefore, e := f.repo.GetRun(c, f.bot.ID, other.ID)
	if e != nil {
		t.Fatal(e)
	}
	const incompatibleTag = "ghcr.io/sap/astonish-sandbox-base:latest"
	incompatibleRaw, e := exec.CommandContext(c, "docker", "image", "inspect", incompatibleTag, "--format", "{{.Id}}").CombinedOutput()
	if e != nil {
		t.Fatalf("existing incompatible local image required: %s %v", incompatibleRaw, e)
	}
	incompatible := strings.TrimSpace(string(incompatibleRaw))
	t.Logf("immutable incompatible image=%s (local %s; never pulled or retagged)", incompatible, incompatibleTag)
	local, e := sandbox.NewLocalSessionStore(filepath.Join(f.root, "bad-registry"))
	if e != nil {
		t.Fatal(e)
	}
	bad, e := sandbox.NewBackend(sandbox.BackendFactoryConfig{Kind: sandbox.BackendKindDocker, Sessions: sandbox.NewSessionRegistryFromStore(local), Docker: sandbox.DockerRuntimeConfig{SandboxImage: incompatible, LayersDir: os.Getenv("ASTONISH_BOT_HOME_TEST_LAYERS"), UppersDir: filepath.Join(f.root, "bad-uppers"), OverlayMode: "fuse"}})
	if e != nil {
		t.Fatal(e)
	}
	home, e := bad.(sandbox.BotHomeBackend).EnsureBotHome(c, sandbox.BotHomeScope{OrgID: f.org, TeamID: "team", UserID: f.owner, BotID: created.ID.String()})
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if err := f.backend.(sandbox.BotHomeSessionCleanupBackend).ReconcileBotHomeSessions(cleanup, home, func(context.Context) error { return nil }); err != nil {
			t.Error(err)
		}
		if err := f.backend.(sandbox.BotHomeDeleteBackend).DeleteBotHome(cleanup, home); err != nil {
			t.Error(err)
		}
	}()
	f.worker.config.Sandbox = bad
	raw := post(fmt.Sprintf("/bots/%s/approvals/%s/approve-and-continue?scope=personal", created.ID, a.ID), map[string]any{"action_digest": a.ActionDigest, "response": store.BotInteractionResponse{QuestionID: a.Interaction.QuestionID, Answer: "Inspect https://example.com using the browser and report its title."}}, 202)
	t.Logf("HTTP approval accepted: %s", raw)
	get := func(path string, out any) []byte {
		t.Helper()
		response, err := server.Client().Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != 200 {
			t.Fatalf("GET %s: status=%d %s %v", path, response.StatusCode, raw, err)
		}
		if err = json.Unmarshal(raw, out); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	runPath := fmt.Sprintf("/bots/%s/runs/%s?scope=personal", created.ID, created.InitialTurn.Run.ID)
	var saved store.BotRun
	get(runPath, &saved)
	if saved.Status != store.RunQueued {
		t.Fatalf("approval was not queued: %+v", saved)
	}
	fence, toolCalls := saved.Lease.Fence, saved.Usage.ToolCalls
	for attempt := 1; attempt <= store.BotHomePrerequisiteMaxAttempts; attempt++ {
		pollErr := f.worker.Poll(f.ctx)
		get(runPath, &saved)
		t.Logf("actual incompatible Docker attempt=%d poll=%v HTTP status=%s state_sequence=%d failure=%+v", attempt, pollErr, saved.Status, saved.StateSequence, saved.Report.Failure)
		if saved.Status == store.RunFailed {
			break
		}
	}
	if saved.Status != store.RunFailed || saved.FinishedAt == nil || saved.Lease.Fence != fence || saved.Report.Failure == nil || saved.Report.Failure.Kind != store.BotReportFailureHomePrerequisite || !strings.Contains(saved.Report.Summary, "new request") {
		t.Fatalf("missing durable preclaim failure: %+v", saved)
	}
	if m.parent.Load() != 0 || m.worker.Load() != 0 || saved.Usage.ToolCalls != toolCalls {
		t.Fatal("provider/execution called after title question")
	}
	approvals, e = f.repo.ListApprovals(c, created.ID, store.BotPage{})
	if e != nil || len(approvals) != 1 || approvals[0].ID != a.ID || approvals[0].Status != store.ApprovalApproved {
		t.Fatalf("original approval consumed/replaced: %+v %v", approvals, e)
	}
	var activity struct {
		Activity []store.BotActivity `json:"activity"`
	}
	activityPath := fmt.Sprintf("/bots/%s/activity?scope=personal&limit=200", created.ID)
	get(activityPath, &activity)
	attempts := 0
	for _, event := range activity.Activity {
		if event.RunID != nil && *event.RunID == saved.ID && strings.Contains(string(event.Payload), "bot_home_prerequisite") {
			attempts++
		}
	}
	if attempts < 1 || attempts > store.BotHomePrerequisiteMaxAttempts || !strings.Contains(string(mustJSONDocker(activity)), "bot_home_prerequisite_failed") {
		t.Fatalf("failure absent from HTTP activity projection: %+v", activity)
	}
	sequence, eventCount := saved.StateSequence, len(activity.Activity)
	for i := 0; i < 3; i++ {
		pollErr := f.worker.Poll(f.ctx)
		t.Logf("terminal repeated poll=%d result=%v", i+1, pollErr)
		if pollErr != nil {
			t.Fatalf("terminal repeated poll=%d: %v", i+1, pollErr)
		}
	}
	get(runPath, &saved)
	get(activityPath, &activity)
	if saved.StateSequence != sequence || len(activity.Activity) != eventCount || m.parent.Load() != 0 || m.worker.Load() != 0 {
		t.Fatal("terminal assignment retried")
	}
	otherAfter, e := f.repo.GetRun(c, f.bot.ID, other.ID)
	if e != nil || string(mustJSONDocker(otherAfter)) != string(mustJSONDocker(otherBefore)) || otherAfter.Status != store.RunRunning {
		t.Fatalf("unrelated active assignment changed: %+v %v", otherAfter, e)
	}
	assertPhysicalHomeDetached(t, c, home.Ref)
	t.Logf("durable HTTP failure: attempts=%d finished=true approval=approved provider_after_question=0 repeated_polls=3 stable_sequence=%d unrelated_active=unchanged", attempts, sequence)
	// Repair is explicit composition of the isolated fixture only. The failed run
	// remains failed; a fresh HTTP message, not approval replay, admits new work.
	f.worker.config.Sandbox = f.backend
	current, e := f.repo.Get(c, created.ID)
	if e != nil {
		t.Fatal(e)
	}
	repaired, e := f.worker.provisionHome(c, f.repo, created.ID, current.Revision)
	if e != nil {
		t.Fatal(e)
	}
	if repaired.Home.StorageKey != home.Ref {
		t.Fatal("repair changed retained Home")
	}
	f.worker.config.ResolveModel = func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
		return &allModeModelOnlyScript{inner: mediateDaemonModel(&workerTestModel{})}, nil
	}
	var fresh store.BotMessageReceipt
	if err := json.Unmarshal(post(fmt.Sprintf("/bots/%s/messages?scope=personal", created.ID), map[string]any{"version": repaired.Version, "instructions": "Answer this new explicit request without tools.", "idempotency_key": "repaired-new-request"}, 202), &fresh); err != nil {
		t.Fatal(err)
	}
	if fresh.Run.ID == saved.ID {
		t.Fatal("replayed original failed assignment")
	}
	if err := f.worker.Poll(f.ctx); err != nil {
		t.Fatal(err)
	}
	newRun, e := f.repo.GetRun(c, created.ID, fresh.Run.ID)
	if e != nil || newRun.Status != store.RunSucceeded {
		t.Fatalf("fresh repaired request: %+v %v", newRun, e)
	}
	get(runPath, &saved)
	if saved.Status != store.RunFailed || saved.StateSequence != sequence {
		t.Fatal("repair revived failed assignment")
	}
	assertPhysicalHomeDetached(t, c, home.Ref)
	t.Logf("same retained Home repair: fresh HTTP request=%s succeeded; original=%s remains failed without replay", fresh.Run.ID, saved.ID)
}

func mustJSONDocker(v any) []byte { raw, _ := json.Marshal(v); return raw }
