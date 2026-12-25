package agentteam

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/process"
)

// Interrupting a working agent.
//
// The Orchestrator's process_interrupt stores a stop request on the running
// handoff (a compare-and-set write, from any process). The driver that holds
// the run's lease polls the run next to every role turn (Team.watchRole) and
// stops the turn when its attempt has a stop request; the turn's end applies
// the request (process.Run.ApplyInterrupt) instead of failing the handoff.
// No channel between processes is needed.

// Interrupt records the Orchestrator's request to redirect or stop a running
// handoff. A refusal (board or interrupt_limit) is returned as the
// *process.RuleError; rule refusals are recorded on the run.
func Interrupt(ctx context.Context, s RunStore, mainID, handoff, mode, reason string) (*process.RuleError, error) {
	var refusal *process.RuleError
	_, err := Update(ctx, s, mainID, func(run *process.Run) (bool, error) {
		refusal = nil
		if !run.Status.Open() {
			return false, ErrNoOpenRun
		}
		err := run.RequestInterrupt(strings.TrimSpace(handoff), process.InterruptMode(strings.TrimSpace(mode)), reason, time.Now())
		var rerr *process.RuleError
		if errors.As(err, &rerr) {
			refusal = rerr
			return rerr.Rule != "board", nil // rule refusals are recorded
		}
		if err != nil {
			return false, err
		}
		return true, nil
	})
	return refusal, err
}
