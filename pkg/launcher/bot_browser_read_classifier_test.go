package launcher

import (
	"context"
	"encoding/json"
	"github.com/SAP/astonish/pkg/execution"
	"testing"
)

func TestBotBrowserReadClassifier(t *testing.T) {
	c := BotBrowserReadClassifier{Fallback: BotCatalogueClassifier{}}
	for _, tc := range []struct {
		name, args string
		read       bool
	}{
		{"browser_navigate", `{"url":"https://example.com"}`, true},
		{"browser_take_screenshot", `{"fullPage":true,"format":"png"}`, true},
		{"browser_wait_for", `{"text":"absent"}`, true},
		{"browser_wait_for", `{"expression":"document.querySelector('main') && Array.from(document.querySelectorAll('main img')).some(i=>i.complete && i.naturalWidth>0) && !document.querySelector('[role=\"dialog\"]')"}`, true},
		{"browser_wait_for", `{"expression":"document.readyState==='complete' && Array.from(document.images).filter(i=>i.complete && i.naturalWidth>100).length>3"}`, true},
		{"browser_wait_for", `{"expression":"document.body.innerHTML = ''"}`, false},
		{"browser_wait_for", `{"expression":"Array.from(document.images).some(i=>fetch('/effect'))"}`, false},
		{"browser_wait_for", `{"expression":"Array.from(document.images).some(i=>{throw new Error('bad')})"}`, false},
		{"browser_wait_for", `{"expression":"Array.from(document.images).some(i=>i.naturalWidth++)"}`, false},
		{"browser_wait_for", `{"expression":"document.readyState==='complete'; fetch('/effect')"}`, false},
		{"browser_wait_for", `{"expression":"Array.from(document.images).some(i=>i.constructor.constructor('fetch(1)')())"}`, false},
		{"browser_wait_for", `{"expression":123}`, false},
		{"browser_snapshot", `{}`, true},
		{"browser_navigate", `{"url":"http://127.0.0.1"}`, false},
		{"browser_navigate", `{"url":"file:///etc/passwd"}`, false},
		{"browser_navigate", `{"url":"https://user:secret@example.com"}`, false},
		{"browser_click", `{"ref":"ref1"}`, false},
		{"browser_evaluate", `{"expression":"fetch('/delete')"}`, false},
		{"mcp:custom/browser_take_screenshot", `{}`, false},
		{"shell_command", `{"command":"rm -rf /workspace"}`, false},
	} {
		t.Run(tc.name+tc.args, func(t *testing.T) {
			got, err := c.DescribeAction(context.Background(), tc.name, json.RawMessage(tc.args))
			if err != nil {
				t.Fatal(err)
			}
			if got.Tool != tc.name || string(got.Arguments) != tc.args {
				t.Fatal("changed executable or arguments")
			}
			if (got.Effect == execution.EffectRead && got.ConstraintsVerified) != tc.read {
				t.Fatalf("unexpected classification: %+v", got)
			}
		})
	}
}
