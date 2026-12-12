package api

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
)

type employeeArtifactCorrectionBinderKey struct{}

// WithEmployeeArtifactCorrectionBinder installs trusted composition for each
// correction dispatch, including turns on an already-constructed private worker.
func WithEmployeeArtifactCorrectionBinder(ctx context.Context, bind func(context.Context, store.BotArtifact) (context.Context, error)) context.Context {
	return context.WithValue(ctx, employeeArtifactCorrectionBinderKey{}, bind)
}

func bindEmployeeArtifactCorrection(ctx context.Context, a store.BotArtifact) (context.Context, error) {
	bind, _ := ctx.Value(employeeArtifactCorrectionBinderKey{}).(func(context.Context, store.BotArtifact) (context.Context, error))
	if bind == nil {
		return nil, store.ErrBotUnsupported
	}
	return bind(ctx, a)
}

// RecordEmployeeArtifactInspection is a trusted launcher hook, not a model tool.
// Complete means the exact supported bytes reached the Employee model input;
// text pages are accumulated separately and unsupported binary cannot attest inspection.
func RecordEmployeeArtifactInspection(ctx context.Context, a store.BotArtifact, complete bool) error {
	return recordEmployeeArtifactInspection(ctx, a, complete, -1, -1)
}

// RecordEmployeeArtifactInspectionRange records returned UTF-8 page byte ranges,
// never requested limits or bytes merely opened by storage.
func RecordEmployeeArtifactInspectionRange(ctx context.Context, a store.BotArtifact, offset, next int) error {
	if !botArtifactText(a) || offset < 0 || next < offset || int64(next) > a.SizeBytes {
		return store.ErrBotInvalid
	}
	return recordEmployeeArtifactInspection(ctx, a, false, offset, next)
}

type employeeInspectionCoverage struct {
	Artifact store.BotArtifact `json:"artifact"`
	Ranges   [][2]int          `json:"ranges"`
}

func recordEmployeeArtifactInspection(ctx context.Context, a store.BotArtifact, complete bool, offset, next int) error {
	s, ok := bot.EmployeeWorkerControlServiceFromContext(ctx).(*botEmployeeChatService)
	if !ok || s == nil {
		return store.ErrBotUnsupported
	}
	if _, worker := agent.BotPrivateWorkerExecution(ctx); worker {
		return store.ErrBotForbidden
	}
	if err := botWorkBoundary(ctx, s.req); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.resources == nil || s.resources.PublishedFiles == nil || a.ContentRef == nil || a.ContentRef.Validate() != nil || a.ContentRef.Scope.BotID != s.req.Bot.ID {
		return store.ErrBotForbidden
	}
	found := false
	for _, current := range s.resources.PublishedFiles() {
		if reflect.DeepEqual(current, a) {
			found = true
		}
	}
	if !found {
		return store.ErrBotForbidden
	}
	if offset >= 0 {
		if s.completion.reportBodies == nil {
			s.completion.reportBodies = map[string]string{}
		}
		key := "employee-inspection-ranges:" + a.ID.String()
		coverage := employeeInspectionCoverage{Artifact: a}
		if raw := s.completion.reportBodies[key]; raw != "" {
			if json.Unmarshal([]byte(raw), &coverage) != nil || !reflect.DeepEqual(coverage.Artifact, a) {
				return store.ErrBotForbidden
			}
		}
		coverage.Ranges = append(coverage.Ranges, [2]int{offset, next})
		sort.Slice(coverage.Ranges, func(i, j int) bool { return coverage.Ranges[i][0] < coverage.Ranges[j][0] })
		merged := make([][2]int, 0, len(coverage.Ranges))
		for _, r := range coverage.Ranges {
			if len(merged) == 0 || r[0] > merged[len(merged)-1][1] {
				merged = append(merged, r)
			} else if r[1] > merged[len(merged)-1][1] {
				merged[len(merged)-1][1] = r[1]
			}
		}
		coverage.Ranges = merged
		raw, _ := json.Marshal(coverage)
		s.completion.reportBodies[key] = string(raw)
		complete = len(merged) == 1 && merged[0][0] == 0 && int64(merged[0][1]) == a.SizeBytes
	}
	if !complete {
		return nil
	}
	if !botArtifactText(a) && !botArtifactRaster(a) {
		return store.ErrBotUnsupported
	}
	if s.completion.reportBodies == nil {
		s.completion.reportBodies = map[string]string{}
	}
	raw, _ := json.Marshal(a)
	s.completion.reportBodies["employee-inspection:"+a.ID.String()] = string(raw)
	return nil
}

func (s *botEmployeeChatService) latestInspectedArtifactLocked() *store.BotArtifact {
	if s.resources == nil || s.resources.PublishedFiles == nil {
		return nil
	}
	files := s.resources.PublishedFiles()
	for i := len(files) - 1; i >= 0; i-- {
		a := files[i]
		if s.completion.reportBodies["employee-inspection:"+a.ID.String()] != "" {
			return &a
		}
	}
	return nil
}

// EmployeeInspectedArtifactForCorrection is available only to the active private
// worker to bind its sink revision to a previously inspected immutable receipt.
func EmployeeInspectedArtifactForCorrection(ctx context.Context) (*store.BotArtifact, error) {
	s, ok := bot.EmployeeWorkerControlServiceFromContext(ctx).(*botEmployeeChatService)
	if !ok || s == nil {
		return nil, store.ErrBotUnsupported
	}
	if _, worker := agent.BotPrivateWorkerExecution(ctx); !worker {
		return nil, store.ErrBotForbidden
	}
	if err := botWorkBoundary(ctx, s.req); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, w := range s.workers {
		if w.control == nil && w.pending != "" && w.correctionArtifact != nil {
			a := *w.correctionArtifact
			return &a, nil
		}
		if w.control != nil && w.control.correctionArtifact != nil && s.ledger.Workers[id].Lifecycle == store.BotWorkerRunning {
			a := *w.control.correctionArtifact
			return &a, nil
		}
	}
	return nil, store.ErrBotNotFound
}

// RecordEmployeeArtifactCorrection accepts only the registry's trusted new immutable
// revision receipt. The sink calls it after commit; model-selected paths cannot bind it.
func RecordEmployeeArtifactCorrection(ctx context.Context, record *store.BotArtifactRecord) error {
	s, ok := bot.EmployeeWorkerControlServiceFromContext(ctx).(*botEmployeeChatService)
	if !ok || s == nil {
		return store.ErrBotUnsupported
	}
	if _, worker := agent.BotPrivateWorkerExecution(ctx); !worker {
		return store.ErrBotForbidden
	}
	if err := botWorkBoundary(ctx, s.req); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if record == nil || record.Validate() != nil || record.BotID != s.req.Bot.ID || record.RunID != s.req.Run.ID || record.HomeSessionID != s.req.Bot.HomeSessionID || record.SupersedesID == nil || s.resources == nil || s.resources.PublishedFiles == nil {
		return store.ErrBotForbidden
	}
	registered := false
	for _, a := range s.resources.PublishedFiles() {
		if reflect.DeepEqual(a, record.BotArtifact) {
			registered = true
		}
	}
	if !registered {
		return store.ErrBotForbidden
	}
	for id, w := range s.workers {
		prior, call := w.correctionArtifact, w.correctionCall
		active := w.control == nil && w.pending != ""
		if w.control != nil {
			prior, call = w.control.correctionArtifact, w.control.correctionCall
			active = s.ledger.Workers[id].Lifecycle == store.BotWorkerRunning
		}
		if !active || prior == nil {
			continue
		}
		if *record.SupersedesID != prior.ID || record.ID == prior.ID || record.HomeID != prior.HomeID {
			return store.ErrBotForbidden
		}
		// A follow-up binds permitted supersession, not an obligation to create bytes.
		// Require replacement inspection only after the trusted sink saved a revision.
		if s.completion.reportBodies == nil {
			s.completion.reportBodies = map[string]string{}
		}
		s.completion.reportBodies["employee-correction:"+call] = prior.ID.String() + ":" + prior.SHA256
		raw, _ := json.Marshal(record.BotArtifact)
		s.completion.reportBodies["employee-correction-result:"+call] = string(raw)
		return nil
	}
	return store.ErrBotNotFound
}

// Stopping reserve is inside the existing allowance, never a second budget.
func employeeCorrectionBudget(ctx context.Context, req bot.RunRequest) error {
	if req.Budget == nil {
		return store.ErrBotForbidden
	}
	if err := req.Budget.Check(ctx); err != nil {
		return err
	}
	if meter, ok := req.Budget.(interface {
		Deadline() time.Time
		Usage() store.BotUsage
		TokenLimit() *int64
	}); ok {
		deadline := meter.Deadline()
		if !deadline.IsZero() && time.Until(deadline) <= 10*time.Second {
			return fmt.Errorf("%w: preserve completion reserve", bot.ErrBudgetExceeded)
		}
		if limit := meter.TokenLimit(); limit != nil {
			usage := meter.Usage()
			reserve := int64(8192)
			if req.Work != nil && len(req.Work.Criteria) > 0 {
				reserve *= 2
			}
			if *limit-usage.InputTokens-usage.OutputTokens <= reserve {
				return fmt.Errorf("%w: preserve completion/review reserve", bot.ErrBudgetExceeded)
			}
		}
	}
	return nil
}

// A fresh Employee decision after full exact inspection supplies adequacy, not
// external effect certification. Existing explicit/historical assessments remain.
func employeeInspectedResultReview(ctx context.Context, resources *BotChatResources, old, draft *store.BotWorkState, completion ChatCompletion, report store.BotReport) bool {
	if resources == nil || resources.PublishedFiles == nil || old == nil || old.Candidate != nil || old.Review != nil || old.EmployeeReviewAttempts != 0 || old.Repairs != 0 || old.EmployeeReviewPending || old.EmployeeRepairPending || len(old.Criteria) != 0 || len(draft.Criteria) != 0 || draft.Candidate == nil || draft.Phase != store.BotWorkFinished || draft.AgentWork == nil || draft.AgentWork.Disposition != store.AgentWorkAnswered || len(draft.Unresolved) != 0 || len(draft.Candidate.Artifacts) == 0 || len(draft.Candidate.RuntimeBlockers) != 0 || store.BotWorkHasPendingControlCandidate(draft) || strings.TrimSpace(completion.FinalEventID) == "" || completion.Err != nil || len(report.Unverified) != 0 || len(report.NeedsApproval) != 0 || report.Failure != nil || report.EffectState != store.BotReportEffectsConfirmed && report.EffectState != store.BotReportEffectsReadOnly {
		return false
	}
	s, ok := bot.EmployeeWorkerControlServiceFromContext(ctx).(*botEmployeeChatService)
	if !ok || s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finalizationErrorLocked() != nil {
		return false
	}
	refs := []string{"candidate:" + draft.Candidate.Digest}
	// Superseded bytes remain downloadable in the registry, but the final
	// candidate must assess the corrected immutable revision, not the old defect.
	artifacts := make([]store.BotArtifact, 0, len(draft.Candidate.Artifacts))
	for _, a := range draft.Candidate.Artifacts {
		superseded := false
		for key, value := range s.completion.reportBodies {
			if !strings.HasPrefix(key, "employee-correction:") || value != a.ID.String()+":"+a.SHA256 {
				continue
			}
			call := strings.TrimPrefix(key, "employee-correction:")
			var revision store.BotArtifact
			raw := s.completion.reportBodies["employee-correction-result:"+call]
			if raw != "" && json.Unmarshal([]byte(raw), &revision) == nil && revision.ID != a.ID && s.completion.reportBodies["employee-inspection:"+revision.ID.String()] == raw {
				for _, candidate := range draft.Candidate.Artifacts {
					if reflect.DeepEqual(candidate, revision) {
						superseded = true
					}
				}
			}
		}
		if !superseded {
			artifacts = append(artifacts, a)
		}
	}
	if len(artifacts) == 0 {
		return false
	}
	for _, a := range artifacts {
		var inspected store.BotArtifact
		raw := s.completion.reportBodies["employee-inspection:"+a.ID.String()]
		if raw == "" || json.Unmarshal([]byte(raw), &inspected) != nil || !reflect.DeepEqual(a, inspected) {
			return false
		}
		draft.Candidate.Bodies["employee-inspection:"+a.ID.String()] = raw
		refs = append(refs, "artifact:"+a.ID.String()+":"+a.SHA256)
	}
	for key, value := range s.completion.reportBodies {
		if strings.HasPrefix(key, "employee-correction:") {
			call := strings.TrimPrefix(key, "employee-correction:")
			var revision store.BotArtifact
			raw := s.completion.reportBodies["employee-correction-result:"+call]
			if raw == "" || json.Unmarshal([]byte(raw), &revision) != nil || s.completion.reportBodies["employee-inspection:"+revision.ID.String()] != raw {
				return false
			}
			present := false
			for _, a := range draft.Candidate.Artifacts {
				if reflect.DeepEqual(a, revision) {
					present = true
				}
			}
			if !present {
				return false
			}
			draft.Candidate.Bodies[key] = value
			draft.Candidate.Bodies["employee-correction-result:"+call] = raw
		}
	}
	draft.Candidate.Artifacts = artifacts
	draft.Candidate.Digest = draft.Candidate.ContentDigest()
	refs[0] = "candidate:" + draft.Candidate.Digest
	draft.Criteria = botEmployeeReviewCriteria(draft)
	draft.Review = &store.BotWorkReview{CandidateDigest: draft.Candidate.Digest, Criteria: []store.BotCriterionAssessment{{CriterionID: "employee-assignment", Verdict: store.BotCriterionSatisfied, Method: store.BotAssessmentModel, EvidenceRefs: refs, Explanation: "Employee's normal final decision consumed exact immutable supported artifact bytes after joined worker completion. This adequacy decision does not independently certify effects."}}}
	return true
}
