package launcher

import (
	"context"
	"encoding/json"
	"github.com/SAP/astonish/pkg/execution"
	"testing"
)

func TestBrowserReadPredicateTextLength(t *testing.T) {
	for _, tc := range []struct {
		name, expression string
		read             bool
	}{
		{"exact live expression", `Array.from(document.querySelectorAll('main a')).some(a => a.innerText.trim().length > 30)`, true},
		{"local identifier and grouping", `Array.from(document.querySelectorAll("main a")).some(link_1 => (link_1.innerText.trim().length >= 31))`, true},
		{"combined observations", `document.readyState === 'complete' && Array.from(document.querySelectorAll('main a')).some(a => a.innerText.trim().length > 30)`, true},
		{"assignment", `Array.from(document.querySelectorAll('main a')).some(a => a.innerText = 'changed')`, false},
		{"increment", `Array.from(document.querySelectorAll('main a')).some(a => a.innerText.trim().length++)`, false},
		{"method argument", `Array.from(document.querySelectorAll('main a')).some(a => a.innerText.trim(fetch('/effect')).length > 30)`, false},
		{"literal method argument", `Array.from(document.querySelectorAll('main a')).some(a => a.innerText.trim('x').length > 30)`, false},
		{"different method", `Array.from(document.querySelectorAll('main a')).some(a => a.innerText.replace('x').length > 30)`, false},
		{"method without call", `Array.from(document.querySelectorAll('main a')).some(a => a.innerText.trim.length > 30)`, false},
		{"computed access", `Array.from(document.querySelectorAll('main a')).some(a => a['innerText'].trim().length > 30)`, false},
		{"constructor escape", `Array.from(document.querySelectorAll('main a')).some(a => a.innerText.trim().constructor.constructor('fetch(1)')())`, false},
		{"length traversal", `Array.from(document.querySelectorAll('main a')).some(a => a.innerText.trim().length.toString())`, false},
		{"foreign identifier", `Array.from(document.querySelectorAll('main a')).some(a => b.innerText.trim().length > 30)`, false},
		{"global call", `Array.from(document.querySelectorAll('main a')).some(a => a.innerText.trim().length > 30 && fetch('/effect'))`, false},
		{"statement body", `Array.from(document.querySelectorAll('main a')).some(a => { return a.innerText.trim().length > 30 })`, false},
		{"trailing call", `Array.from(document.querySelectorAll('main a')).some(a => a.innerText.trim().length > 30); fetch('/effect')`, false},
		{"mapping callback", `Array.from(document.querySelectorAll('main a'), a => fetch('/effect')).some(a => a.innerText.trim().length > 30)`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := browserReadPredicate(tc.expression); got != tc.read {
				t.Fatalf("browserReadPredicate(%q) = %v, want %v", tc.expression, got, tc.read)
			}
		})
	}
}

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
		{"browser_wait_for", `{"expression":"Array.from(document.querySelectorAll('main a')).some(a => a.innerText.trim().length > 30)","timeout":30000,"selector":"","state":"","text":"","textGone":"","url":""}`, true},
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
