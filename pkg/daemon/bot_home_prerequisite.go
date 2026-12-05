package daemon

import (
	"context"
	"errors"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

// The sandbox owns protocol classification. This structural typed capability
// avoids interpreting transport diagnostic strings as execution authority.
type botHomeDefinitiveError interface{ HomePrerequisiteDefinitive() bool }

func (w *BotWorker) recordHomePrerequisiteFailure(ctx context.Context, repo store.BotStore, run store.BotRun, cause error) error {
	if ctx.Err() != nil || errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) || errors.Is(cause, store.ErrBotForbidden) || errors.Is(cause, store.ErrBotConflict) {
		return cause
	}
	recorder, ok := repo.(store.BotHomePrerequisiteFailureStore)
	if !ok {
		return errors.Join(cause, store.ErrBotUnsupported)
	}
	p, ok := execution.PrincipalFromContext(ctx)
	if !ok {
		return errors.Join(cause, store.ErrBotForbidden)
	}
	ctx = execution.WithBotRunIdentity(ctx, execution.BotRunIdentity{BotID: run.BotID, RunID: run.ID, Version: run.Version, ActorID: p.Subject, OrgSlug: p.OrgSlug, TeamSlug: p.TeamSlug})
	definitive := errors.Is(cause, store.ErrBotInvalid)
	var protocol botHomeDefinitiveError
	if errors.As(cause, &protocol) {
		definitive = definitive || protocol.HomePrerequisiteDefinitive()
	}
	_, err := recorder.RecordHomePrerequisiteFailure(ctx, store.BotHomePrerequisiteFailure{BotID: run.BotID, RunID: run.ID, Version: run.Version, Fence: run.Lease.Fence, StateSequence: run.StateSequence, Definitive: definitive})
	return errors.Join(cause, err)
}
