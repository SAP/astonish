package daemon

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/google/uuid"
	"google.golang.org/adk/model"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
)

type botEmployeeRecoveryKey struct{}

// reconcileEmployeePresentations traverses exact owner/org/team terminal sources
// before publication. It never adopts model work: only the ORIGINAL persisted
// authority expiry lets the repository abandon an unfinished presentation.
func (w *BotWorker) reconcileEmployeePresentations(ctx context.Context, repo store.BotStore, id store.BotID) error {
	if w.config.MandatePolicy == nil {
		return nil
	}
	principal, ok := execution.PrincipalFromContext(ctx)
	if !ok || principal.Validate() != nil {
		return store.ErrBotForbidden
	}
	page := store.BotPage{Limit: 200}
	var failures []error
	for {
		runs, err := repo.ListRuns(ctx, id, page)
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		for _, run := range runs {
			ref := run.MandateRef
			if ref == nil || !run.Status.Terminal() || !run.UsesHomeHistory() || ref.OwnerID != principal.Subject || ref.OrgSlug != principal.OrgSlug || ref.TeamSlug != principal.TeamSlug {
				continue
			}
			if err := w.completeEmployeeSchedule(context.WithValue(ctx, botEmployeeRecoveryKey{}, true), repo, id, run.ID); err != nil && !errors.Is(err, store.ErrBotConflict) && !errors.Is(err, store.ErrBotBusy) {
				failures = append(failures, err)
			}
		}
		if len(runs) < page.Limit {
			return errors.Join(failures...)
		}
		page.After = runs[len(runs)-1].ID.String()
	}
}

// completeEmployeeSchedule settles deferred schedules and authors missing failure
// feedback only after source commit and lease release, without execution authority.
func (w *BotWorker) completeEmployeeSchedule(ctx context.Context, repo store.BotStore, id store.BotID, runID store.RunID) error {
	if w.config.MandatePolicy == nil {
		return nil
	} // legacy composition
	run, err := repo.GetRun(ctx, id, runID)
	if err != nil {
		return err
	}
	if run.Status == store.RunFailed && run.FinishedAt != nil && run.Report.Failure != nil && run.Report.Failure.Kind == store.BotReportFailureHomePrerequisite {
		// Preclaim failure is already durable operational feedback, not an
		// Employee outcome requiring model narration or schedule coordination.
		return nil
	}
	if run.MandateRef == nil || !run.Status.Terminal() || !run.UsesHomeHistory() {
		return nil
	}
	rt, err := w.AuthorizedOperations(repo)
	if err != nil {
		return err
	}
	coordinator, ok := rt.(interface {
		CoordinateEmployeeSchedules(context.Context, store.BotMandateRef, uuid.UUID) ([]store.BotOperation, error)
	})
	if !ok {
		return store.ErrBotUnsupported
	}
	recovering, _ := ctx.Value(botEmployeeRecoveryKey{}).(bool)
	ops, applyErr := coordinator.CoordinateEmployeeSchedules(ctx, *run.MandateRef, runID)
	// Current scheduler readback may conflict after a historically applied job
	// advances or is edited. Recovery must still let source-bound preparation
	// observe ORIGINAL authority expiry; it never claims or generates below and
	// retains the coordinator error rather than relaxing application verification.
	if len(ops) == 0 && !(recovering && errors.Is(applyErr, store.ErrBotConflict)) {
		// No deferred schedule is not a reason to leave a committed failure
		// silent. Keep already useful, source-bound Employee speech intact.
		if run.Status != store.RunFailed && run.Status != store.RunPartial ||
			run.Report.EmployeeMessage != nil && (run.Report.EmployeeMessage.Origin == store.BotEmployeeMessageAgent || run.Report.EmployeeMessage.Origin == store.BotEmployeeMessageAssessed || run.Report.EmployeeMessage.Origin == store.BotEmployeeMessageModel) && run.Report.ValidateEmployeeMessageIntegrity(run.Status) == nil {
			if errors.Is(applyErr, store.ErrBotForbidden) {
				return nil
			}
			return applyErr
		}
		if errors.Is(applyErr, store.ErrBotForbidden) {
			applyErr = nil // Presentation independently checks original authority.
		}
	}
	preparer, ok := repo.(store.BotEmployeePresentationPreparer)
	if !ok {
		return store.ErrBotUnsupported
	}
	presentations, ok := repo.(store.BotEmployeePresentationStore)
	if !ok {
		return store.ErrBotUnsupported
	}
	claim := store.BotEmployeePresentationRequest{BotID: id, RunID: runID, ClaimToken: "employee-final:" + runID.String()}
	p, err := preparer.PrepareEmployeePresentation(ctx, claim)
	if err != nil {
		return errors.Join(applyErr, err)
	}
	if recovering {
		// Preparation rechecks the stored authority clock and preserves turns,
		// reservations and settlement. Never claim or generate on a scan: pending
		// or claimed zero-turn work may still belong to a live final caller.
		return applyErr
	}
	if p.State == store.BotEmployeePresentationCompleted || p.State == store.BotEmployeePresentationUnavailable || len(p.Turns) != 0 {
		return applyErr
	}
	p, err = presentations.ClaimEmployeePresentation(ctx, store.BotEmployeePresentationClaim{BotEmployeePresentationRequest: claim, ExpectedReportSequence: p.ReportSequence, ExpectedReportDigest: p.ReportDigest})
	if err != nil {
		return errors.Join(applyErr, err)
	}
	if p.State != store.BotEmployeePresentationClaimed {
		return applyErr // authority may expire between preparation and claim
	}
	// The private envelope owns the complete, canonically ordered evidence list.
	// Coordinator results may be unordered and include only schedules.
	ops = make([]store.BotOperation, 0, len(p.Operations))
	for _, identity := range p.Operations {
		op, readErr := rt.ReadAuthorizedOperation(ctx, *run.MandateRef, identity.OperationID)
		if readErr != nil {
			return errors.Join(applyErr, readErr)
		}
		ops = append(ops, *op)
	}
	b, err := repo.Get(ctx, id)
	if err != nil {
		return err
	}
	factory, err := launcher.NewBotEmployeePresentationFactory(launcher.BotEmployeePresentationFactoryConfig{LoadScope: w.loadScope, ResolvePinned: func(c context.Context, _ *launcher.BotChatScope, name, modelName string) (model.LLM, error) {
		principal, ok := execution.PrincipalFromContext(c)
		if !ok {
			return nil, store.ErrBotForbidden
		}
		return w.config.ResolveModel(c, principal, b.Scope, name, modelName)
	}, WrapModel: func(c context.Context, llm model.LLM, budget execution.RunBudget) (model.LLM, error) {
		return provider.NewAccountingLLM(llm, budget, botModelBudgetOptions(llm, w.config.ModelOptions))
	}})
	if err != nil {
		return err
	}
	dispatch := "employee-final-dispatch:" + runID.String()
	text, err := factory(ctx, launcher.BotEmployeePresentationRequest{Bot: *b, Source: *run, Claim: claim, Store: presentations, DispatchToken: dispatch, Operations: ops})
	completion := store.BotEmployeePresentationCompletion{BotEmployeePresentationRequest: claim, DispatchToken: dispatch, Text: text}
	if err != nil {
		// Claim and dispatch identities are deterministic, not exclusive caller
		// ownership. A failed factory/reservation may have lost to a live final;
		// never convert that winner to unavailable. Original authority expiry
		// provides eventual abandonment without replay or a new execution grant.
		// Exception: the reserved presentation turn already settled and produced
		// a rejected answer. It cannot complete later, so record it now and let
		// the canonical fallback speak instead of leaving the owner silent.
		if current, readErr := presentations.ReadEmployeePresentation(ctx, claim); readErr == nil && current != nil && current.State == store.BotEmployeePresentationClaimed && len(current.Turns) != 0 && botPresentationTurnsSettled(current) {
			completion.Text, completion.UnavailableReason = "", store.BotEmployeeReasonFormat
			_, completeErr := presentations.CompleteEmployeePresentation(ctx, completion)
			return errors.Join(applyErr, completeErr)
		}
		return errors.Join(applyErr, err)
	}
	_, completeErr := presentations.CompleteEmployeePresentation(ctx, completion)
	return errors.Join(applyErr, err, completeErr)
}

// botPresentationTurnsSettled reports that no reserved model turn is in flight.
func botPresentationTurnsSettled(p *store.BotEmployeePresentation) bool {
	for _, turn := range p.Turns {
		if turn.State != store.BotEmployeeModelTurnSettled {
			return false
		}
	}
	return true
}

// ReconcileBotPublications must run after committed outcomes and on subsequent
// owner-authenticated polls. It scans committed intents, not mutable run status,
// so a waiting outcome and its resumed final outcome both survive a restart.
// Replaying deferred entries revalidates once due; uncertain sends are never retried.
func ReconcileBotPublications(ctx context.Context, repo store.BotStore, id store.BotID, notifier bot.Notifier, indexers ...func(context.Context, *store.BotPublication) error) error {
	publications, ok := repo.(store.BotPublicationStore)
	if !ok {
		return store.ErrBotUnsupported
	}
	list := repo.ListActivity
	if reader, ok := repo.(interface {
		ListBotPublicationActivity(context.Context, store.BotID, int64, int) ([]store.BotActivity, error)
	}); ok {
		list = reader.ListBotPublicationActivity
	}
	publisher := &bot.Publisher{Store: publications, Notifier: notifier}
	var failures []error
	var after int64
	for {
		activities, err := list(ctx, id, after, 200)
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		for _, activity := range activities {
			after = activity.Sequence
			if activity.Kind != store.BotActivityReport || activity.RunID == nil {
				continue
			}
			var intent struct {
				Intent store.BotOutboxKind `json:"intent"`
			}
			if err := json.Unmarshal(activity.Payload, &intent); err != nil {
				failures = append(failures, err)
				continue
			}
			if intent.Intent != store.BotOutboxPublish {
				continue
			}
			// A queued continuation can fail Home preparation after its question
			// intent was committed. That operational outcome is already visible in
			// durable run activity; it must not re-enter Employee publication.
			run, readErr := repo.GetRun(ctx, id, *activity.RunID)
			if readErr != nil {
				failures = append(failures, readErr)
				continue
			}
			if run.Status == store.RunFailed && run.FinishedAt != nil && run.Report.Failure != nil && run.Report.Failure.Kind == store.BotReportFailureHomePrerequisite {
				continue
			}
			publication, err := publisher.PublishOutcome(ctx, id, *activity.RunID, activity.Sequence)
			if err != nil {
				failures = append(failures, err)
			}
			// A notification error can coexist with a committed Home publication.
			// Index failures leave the same receipt available for metadata-only retry.
			if publication != nil && !publication.Suppressed {
				for _, index := range indexers {
					if err := index(ctx, publication); err != nil {
						failures = append(failures, err)
					}
				}
			}
		}
		if len(activities) < 200 {
			return errors.Join(failures...)
		}
	}
}
