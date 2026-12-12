package tools

import (
	"context"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/google/uuid"
)

type guardCallContext struct {
	toolContextStub
	callID string
}

func (c *guardCallContext) FunctionCallID() string { return c.callID }

func guardRejectionContext(t *testing.T) *guardCallContext {
	t.Helper()
	identity := execution.BotRunIdentity{BotID: uuid.New(), RunID: uuid.New(), Version: 1, ActorID: uuid.NewString(), OrgSlug: "org", TeamSlug: "team"}
	ctx, _ := bot.WithToolOutcomes(execution.WithBotRunIdentity(context.Background(), identity))
	return &guardCallContext{toolContextStub: toolContextStub{Context: ctx, sessionID: "s"}, callID: "call-1"}
}

// A guard-refused navigation never reached the browser, so the Bot progress
// ledger must receive an exact nonexecution receipt instead of an unsettled
// (uncertain) dispatch that stops the whole run.
func TestBrowserGuardRejectionRecordsNonexecution(t *testing.T) {
	guard := browser.DefaultNavigationGuard()
	mgr := browser.NewManager(browser.DefaultConfig())

	ctx := guardRejectionContext(t)
	if _, err := BrowserNavigate(mgr, guard)(ctx, BrowserNavigateArgs{URL: "file:///usr/share/fonts/"}); err == nil {
		t.Fatal("file URL was not blocked")
	}
	outcome, ok := bot.TakeToolOutcome(ctx, "call-1")
	if !ok || !outcome.NonexecutionFor(ctx, "call-1", "browser_navigate", map[string]any{"url": "file:///usr/share/fonts/"}) {
		t.Fatalf("navigate rejection not attested as nonexecution: ok=%v outcome=%+v", ok, outcome)
	}

	tabs := guardRejectionContext(t)
	if _, err := BrowserTabs(mgr, guard)(tabs, BrowserTabsArgs{Action: "new", URL: "file:///etc/passwd"}); err == nil {
		t.Fatal("file URL tab was not blocked")
	}
	outcome, ok = bot.TakeToolOutcome(tabs, "call-1")
	if !ok || !outcome.NonexecutionFor(tabs, "call-1", "browser_tabs", map[string]any{"action": "new", "url": "file:///etc/passwd"}) {
		t.Fatalf("tabs rejection not attested as nonexecution: ok=%v outcome=%+v", ok, outcome)
	}
}

// Without a Bot ledger (ordinary Chat) the rejection records nothing.
func TestBrowserGuardRejectionNoLedgerIsInert(t *testing.T) {
	ctx := &guardCallContext{toolContextStub: toolContextStub{Context: context.Background()}, callID: "call-1"}
	if _, err := BrowserNavigate(browser.NewManager(browser.DefaultConfig()), browser.DefaultNavigationGuard())(ctx, BrowserNavigateArgs{URL: "file:///x"}); err == nil {
		t.Fatal("file URL was not blocked")
	}
	if _, ok := bot.TakeToolOutcome(ctx, "call-1"); ok {
		t.Fatal("ordinary chat recorded a bot outcome")
	}
}
