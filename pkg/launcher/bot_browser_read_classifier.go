package launcher

import (
	"context"
	"encoding/json"
	"net/url"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/tools"
)

// BotBrowserReadClassifier recognizes only observations from the run-local
// browser catalogue. Mutating browser actions and arbitrary JavaScript retain
// the ordinary exact-action approval boundary.
type BotBrowserReadClassifier struct{ Fallback agent.BotActionClassifier }

func (c BotBrowserReadClassifier) DescribeAction(ctx context.Context, name string, args json.RawMessage) (execution.ActionDescriptor, error) {
	action, err := c.Fallback.DescribeAction(ctx, name, args)
	if err != nil {
		return action, err
	}
	switch name {
	case "browser_navigate":
		var a struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(args, &a) != nil {
			return action, nil
		}
		u, err := url.Parse(a.URL)
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return action, nil
		}
		if browser.DefaultNavigationGuard().Check(a.URL) != nil {
			return action, nil
		}
	case "browser_wait_for":
		var wait tools.BrowserWaitForArgs
		if json.Unmarshal(args, &wait) != nil || (wait.Expression != "" && !browserReadPredicate(wait.Expression)) {
			return action, nil
		}
	case "browser_take_screenshot", "browser_snapshot", "browser_console_messages", "browser_network_requests", "browser_pause", "browser_recording_status":
	default:
		return action, nil
	}
	action.Effect, action.ConstraintsVerified = execution.EffectRead, true
	return action, nil
}
