package launcher

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
	"github.com/google/uuid"
	"google.golang.org/adk/tool"
)

// botBrowserWaitTool is constructed only from the scoped first-party browser
// factory. Its receipt certifies a joined negative condition wait, not page facts,
// execution success, or arbitrary JavaScript/non-read timeout safety.
type botBrowserWaitTool struct{ botRunnableTool }

func (t *botBrowserWaitTool) Run(ctx tool.Context, args any) (map[string]any, error) {
	result, err := t.botRunnableTool.Run(ctx, args)
	protected := tools.IsJoinedProtectedBrowserWaitCondition(err)
	if ctx == nil || ctx.Err() != nil || (!tools.IsJoinedBrowserWaitTimeout(err) && !protected) {
		return result, err
	}
	identity, ok := execution.BotRunIdentityFromContext(ctx)
	actor, e := uuid.Parse(identity.ActorID)
	if !ok || e != nil {
		return result, err
	}
	if !protected {
		raw, e := json.Marshal(args)
		if e != nil {
			return result, err
		}
		action, e := (BotBrowserReadClassifier{Fallback: BotCatalogueClassifier{}}).DescribeAction(ctx, t.Name(), raw)
		if e != nil || action.Tool != "browser_wait_for" || action.Effect != execution.EffectRead || !action.ConstraintsVerified {
			return result, err
		}
	}
	// Only sealed condition provenance from safeBrowserFunc's received branch
	// reaches here; detached deadlines and startup failures remain errors.
	observation := store.BotEvidence{Kind: store.BotEvidenceObservation, Summary: "First-party browser condition wait joined and returned unavailable; no page result attested", Source: fmt.Sprintf("browser-wait://%s/%s", ctx.SessionID(), ctx.FunctionCallID()), ObservedAt: time.Now().UTC(), ActorID: actor}
	bot.RecordToolOutcome(ctx, ctx.FunctionCallID(), bot.ToolOutcome{Verified: true, Unchanged: []store.BotEvidence{observation}})
	return map[string]any{"error": err.Error()}, nil
}
