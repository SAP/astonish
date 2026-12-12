package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestEmployeeLegacyCorrectionRequiresActiveDispatch(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	a := store.BotArtifact{ID: uuid.New(), SHA256: strings.Repeat("a", 64), MediaType: "image/png"}
	w := &botEmployeeWorker{id: "legacy", correctionArtifact: &a, correctionCall: "correction"}
	s := &botEmployeeChatService{req: req, workers: map[string]*botEmployeeWorker{w.id: w}}
	ctx = execution.WithBotRunIdentity(ctx, req.Policy.Identity())
	ctx = agent.WithBotPrivateWorkerExecution(bot.WithEmployeeWorkerControlService(ctx, s))
	if _, err := EmployeeInspectedArtifactForCorrection(ctx); !errors.Is(err, store.ErrBotNotFound) {
		t.Fatal("settled legacy dispatch exposed correction binding", err)
	}
	w.pending = "active-dispatch"
	got, err := EmployeeInspectedArtifactForCorrection(ctx)
	if err != nil || got == nil || got.ID != a.ID || got.SHA256 != a.SHA256 {
		t.Fatal("active legacy dispatch lost exact correction receipt", got, err)
	}
}

func TestEmployeeArtifactInspectionReceiptFinalization(t *testing.T) {
	for _, mode := range []string{"fresh", "corrected", "stale-digest", "unconsumed-correction", "missing-revision-inspection", "explicit", "historical", "unknown-effects"} {
		t.Run(mode, func(t *testing.T) {
			ctx, req, _ := botChatTestRequest(t)
			a := store.BotArtifact{ID: uuid.New(), SHA256: strings.Repeat("a", 64), MediaType: "text/plain"}
			revision := a
			revision.ID = uuid.New()
			revision.SHA256 = strings.Repeat("b", 64)
			resources := &BotChatResources{PublishedFiles: func() []store.BotArtifact { return []store.BotArtifact{a, revision} }}
			s := &botEmployeeChatService{req: req, resources: resources}
			s.completion.reportBodies = map[string]string{}
			raw, _ := json.Marshal(a)
			s.completion.reportBodies["employee-inspection:"+a.ID.String()] = string(raw)
			old := store.NewBotAgentWorkState(store.BotWorkContract{BotID: req.Bot.ID, RunID: req.Run.ID, Version: 1, Instructions: req.Instructions})
			draft := old.Clone()
			draft.Phase = store.BotWorkFinished
			draft.AgentWork.Disposition = store.AgentWorkAnswered
			draft.Candidate = &store.BotWorkCandidate{Revision: 1, EventID: "final", Text: "Useful result", Bodies: map[string]string{}, Artifacts: []store.BotArtifact{a}}
			report := store.BotReport{EffectState: store.BotReportEffectsConfirmed}
			switch mode {
			case "corrected", "missing-revision-inspection":
				delete(s.completion.reportBodies, "employee-inspection:"+a.ID.String())
				s.completion.reportBodies["employee-correction:fix"] = a.ID.String() + ":" + a.SHA256
				rr, _ := json.Marshal(revision)
				s.completion.reportBodies["employee-correction-result:fix"] = string(rr)
				if mode == "corrected" {
					s.completion.reportBodies["employee-inspection:"+revision.ID.String()] = string(rr)
				}
				draft.Candidate.Artifacts = append(draft.Candidate.Artifacts, revision)
			case "stale-digest":
				draft.Candidate.Artifacts[0].SHA256 = strings.Repeat("c", 64)
			case "unconsumed-correction":
				s.completion.reportBodies["employee-correction:fix"] = a.ID.String() + ":" + a.SHA256
			case "explicit":
				old.Criteria = []store.BotWorkCriterion{{ID: "explicit"}}
			case "historical":
				old.EmployeeReviewAttempts = 1
			case "unknown-effects":
				report.EffectState = store.BotReportEffectsUncertain
			}
			ctx = bot.WithEmployeeWorkerControlService(ctx, s)
			if mode == "unconsumed-correction" || mode == "missing-revision-inspection" {
				if s.finalizationErrorLocked() == nil {
					t.Fatal("unconsumed correction crossed completion barrier")
				}
			}
			accepted := employeeInspectedResultReview(ctx, resources, old, draft, ChatCompletion{FinalEventID: "final"}, report)
			want := mode == "fresh" || mode == "corrected"
			if accepted != want {
				t.Fatalf("accepted=%v want=%v", accepted, want)
			}
			if mode == "corrected" && (len(draft.Candidate.Artifacts) != 1 || draft.Candidate.Artifacts[0].ID != revision.ID) {
				t.Fatal("superseded defect retained in final candidate")
			}
			if want && (draft.Review == nil || draft.Review.CandidateDigest != draft.Candidate.ContentDigest()) {
				t.Fatal("inspection did not bind exact final candidate")
			}
		})
	}
}

type employeeInspectionReserveBudget struct {
	botChatTestBudget
	deadline time.Time
	limit    int64
	usage    store.BotUsage
}

func (b *employeeInspectionReserveBudget) Deadline() time.Time   { return b.deadline }
func (b *employeeInspectionReserveBudget) Usage() store.BotUsage { return b.usage }
func (b *employeeInspectionReserveBudget) TokenLimit() *int64    { return &b.limit }
func TestEmployeeArtifactInspectionCorrectionReserve(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	for _, mode := range []string{"available", "deadline", "tokens", "required-review", "nil"} {
		t.Run(mode, func(t *testing.T) {
			budget := &employeeInspectionReserveBudget{deadline: time.Now().Add(time.Minute), limit: 24000}
			q := req
			q.Budget = budget
			switch mode {
			case "deadline":
				budget.deadline = time.Now().Add(time.Second)
			case "tokens":
				budget.limit = 8192
			case "required-review":
				budget.limit = 16000
				q.Work = &store.BotWorkState{Criteria: []store.BotWorkCriterion{{ID: "required"}}}
			case "nil":
				q.Budget = nil
			}
			err := employeeCorrectionBudget(ctx, q)
			if mode == "available" && err != nil {
				t.Fatal(err)
			}
			if mode != "available" && err == nil {
				t.Fatal("correction consumed completion/review reserve")
			}
		})
	}
	sentinel := errors.New("binder sentinel")
	_, err := bindEmployeeArtifactCorrection(context.Background(), store.BotArtifact{})
	if !errors.Is(err, store.ErrBotUnsupported) {
		t.Fatal("missing trusted binder did not fail closed")
	}
	ctx = WithEmployeeArtifactCorrectionBinder(ctx, func(context.Context, store.BotArtifact) (context.Context, error) { return nil, sentinel })
	_, err = bindEmployeeArtifactCorrection(ctx, store.BotArtifact{})
	if !errors.Is(err, sentinel) {
		t.Fatal("binder error lost")
	}
}
