package launcher

import (
	"context"
	"os"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/tools"
	"github.com/google/uuid"
)

func TestBotProtectedBrowserWaitHeadedReceipt(t *testing.T) {
	if os.Getenv("ASTONISH_PROTECTED_WAIT_ACCEPTANCE") != "1" {
		t.Skip("requires installed headed Chrome")
	}
	cfg := browser.DefaultConfig()
	cfg.UserDataDir = t.TempDir()
	mgr := browser.NewManager(cfg)
	defer mgr.Cleanup()
	pg, err := mgr.CurrentPage()
	if err != nil {
		t.Fatal(err)
	}
	if err = pg.Navigate("about:blank"); err != nil {
		t.Fatal(err)
	}
	if _, err = pg.Eval(`() => { document.body.innerHTML = '<main>Ready</main>'; window.waitMutation = 0; }`); err != nil {
		t.Fatal(err)
	}
	available, err := tools.GetBrowserToolsForSandbox(mgr)
	if err != nil {
		t.Fatal(err)
	}
	var wait botRunnableTool
	for _, candidate := range available {
		if candidate.Name() == "browser_wait_for" {
			wait = &botBrowserWaitTool{candidate.(botRunnableTool)}
		}
	}
	if wait == nil {
		t.Fatal("missing wait tool")
	}
	for _, expression := range []string{
		`[...document.querySelectorAll('main')].some(e => e.getBoundingClientRect().width > 0 && e.textContent.includes('Missing'))`,
		`(window.waitMutation = 1, false)`,
	} {
		base := execution.WithBotRunIdentity(context.Background(), execution.BotRunIdentity{ActorID: uuid.NewString()})
		base, _ = bot.WithToolOutcomes(base)
		tc := browserWaitReceiptContext{botFactoryToolContext{base: base}}
		result, err := wait.Run(tc, map[string]any{"expression": expression, "timeout": 100})
		outcome, ok := bot.TakeToolOutcome(base, tc.FunctionCallID())
		if err != nil || result["error"] == nil || result["success"] == true || !ok || !outcome.Verified || len(outcome.Unchanged) != 1 || !bot.ValidObservation(outcome.Unchanged[0]) || len(outcome.Changed) != 0 || len(outcome.Artifacts) != 0 {
			t.Fatalf("negative protected wait poisoned or fabricated result=%v error=%v outcome=%+v", result, err, outcome)
		}
		state, err := pg.Eval(`() => window.waitMutation`)
		if err != nil || state.Value.Int() != 0 {
			t.Fatalf("effect occurred: %v %v", state, err)
		}
		t.Logf("protected wait joined, unavailable and unchanged: %v", result)
	}
}
