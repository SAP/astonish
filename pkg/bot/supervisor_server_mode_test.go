package bot

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

type serverModeStore struct{ executorSupervisorStore }

func (*serverModeStore) CommitRun(context.Context, store.BotRunCommit) error { return nil }

type serverModeHomes struct{ executorSupervisorHome }

func (serverModeHomes) SupportsBotRunExecutorBinding() bool           { return false }
func (serverModeHomes) BindRun(context.Context, HomeRunBinding) error { return nil }

type serverModeRuntime struct{ seen RunRequest }

func (r *serverModeRuntime) Start(_ context.Context, req RunRequest, _ EventSink) (RunResult, error) {
	r.seen = req
	return RunResult{Status: store.RunSucceeded}, nil
}
func (r *serverModeRuntime) Resume(ctx context.Context, req RunRequest, sink EventSink) (RunResult, error) {
	return r.Start(ctx, req, sink)
}
func (*serverModeRuntime) Cancel(context.Context, store.BotLease) error { return nil }

func TestSupervisorPropagatesPrivateServerMode(t *testing.T) {
	for _, mode := range []execution.ToolExecutionMode{execution.ToolExecutionClassified, execution.ToolExecutionTrusted} {
		t.Run(string(mode), func(t *testing.T) {
			owner, id, rid := uuid.New(), uuid.New(), uuid.New()
			p := execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodLocalOS, Surface: execution.SurfaceCode, Subject: owner.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true}
			ctx, err := execution.WithPrincipal(t.Context(), p)
			if err != nil {
				t.Fatal(err)
			}
			version := store.DefaultBotVersion()
			version.BotID = id
			version.Charter = "work"
			home := store.BotHomeBinding{ID: uuid.New(), BotID: id, Scope: store.BotScopePersonal, Revision: 1, Backend: "docker", StorageKey: "opaque"}
			repo := &serverModeStore{executorSupervisorStore: executorSupervisorStore{input: store.BotRunInput{Bot: store.Bot{ID: id, OwnerID: owner, Status: store.BotActive, Scope: home.Scope, Home: home, Version: 1, HomeSessionID: uuid.New()}, Version: version, Run: store.BotRun{ID: rid, BotID: id, Version: 1, SessionID: uuid.New(), Status: store.RunQueued, Trigger: store.TriggerManual, Intent: store.BotIntentRegular, ExecutionMode: execution.BotExecutionModeChatInteractive, CallerCeiling: &execution.BotCallerCeiling{Principal: p, ExpiresAt: time.Now().Add(time.Hour)}}, Instructions: "work"}}}
			budget, err := NewRunBudget(version.Budget, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			rt := &serverModeRuntime{}
			s := &Supervisor{inputs: repo, config: SupervisorConfig{Store: repo, Runtime: rt, Homes: serverModeHomes{executorSupervisorHome{home: home}}, WorkerID: "worker", LeaseDuration: time.Minute, Ready: func(context.Context, store.BotRunInput) (RunPreparation, error) {
				return RunPreparation{ToolExecutionMode: mode, Authorization: interactiveSupervisorAuth{}, Budget: budget}, nil
			}}}
			if _, err := s.Execute(ctx, id, rid); err != nil {
				t.Fatal(err)
			}
			if rt.seen.ToolExecutionMode != mode || rt.seen.Policy != nil || rt.seen.Authorization == nil {
				t.Fatal("registry mode or authorization lost")
			}
		})
	}
	var req RunRequest
	if err := json.Unmarshal([]byte(`{"ToolExecutionMode":"trusted"}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.ToolExecutionMode != execution.ToolExecutionClassified {
		t.Fatal("public JSON enabled trust")
	}
	field, ok := reflect.TypeOf(req).FieldByName("ToolExecutionMode")
	if !ok || field.Tag.Get("json") != "-" {
		t.Fatal("private mode lacks JSON exclusion")
	}
}
