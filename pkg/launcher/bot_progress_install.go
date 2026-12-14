package launcher

import (
	"context"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
)

// installProgressBridge composes dispatch drain with the controller's existing
// authoritative boundary. Do not also call dispatch.Boundary: the API installed
// that same check as the controller callback. The API invokes this once more
// after persisting a terminal response, when there is no next model call.
func (b *botFactoryBinding) installProgressBridge() {
	if b.progress == nil || b.workerOnly {
		b.progress = &botProgressBridge{}
	}
	if b.workerOnly {
		// Never mutate the shared Employee controller from a private factory.
		hook := agent.BotWorkerBoundaryFromContext(b.owner)
		local := agent.BotWorkerBoundary{}
		if hook != nil {
			local = *hook
		}
		local.WorkerOnly = true
		previous := local.Drain
		local.Drain = func(ctx context.Context) error { return b.progress.drain(b.bind(ctx), previous) }
		b.owner = agent.WithBotWorkerBoundary(b.owner, &local)
		return
	}
	// Drain only this parent bridge before deciding whether its semantic boundary
	// is parked. Private bridges remain worker-local and retain their receipts.
	if hook := agent.BotWorkerBoundaryFromContext(b.owner); hook != nil {
		previous := hook.Drain
		hook.Drain = func(ctx context.Context) error {
			bound := b.bind(ctx)
			// Join terminal private work before loading a revision for parent settlement.
			if previous != nil {
				if err := previous(bound); err != nil {
					return err
				}
			}
			return b.progress.drain(bound, nil)
		}
	}
	if controller := bot.ProgressControllerFromContext(b.owner); controller != nil {
		previous := controller.Boundary
		controller.Boundary = func(ctx context.Context) error {
			if previous == nil {
				return b.progress.boundary(b.bind(ctx))
			}
			return b.progress.drain(b.bind(ctx), previous)
		}
	}
}
