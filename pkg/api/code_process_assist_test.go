package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/adk/model"

	"github.com/SAP/astonish/pkg/process"
)

const assistGoodReply = `Here it is:
{"summary":"Add a security review after QA.","changes":[
 {"op":"add_role","role":{"id":"security","name":"Security Reviewer","instructions":"Review for security."}},
 {"op":"add_kind","kind":{"id":"SEC","label":"Security review","prefix":"SEC","owner":"security","review":true,"produces":"security.md"}},
 {"op":"add_rule","rule":{"type":"requires","kind":"SEC","needs":["REV"]}},
 {"op":"set_gate","gate":{"kind":"SEC","riskAtLeast":"high","blocks":["BUG"]}}
]}`

func decodeAssist(t *testing.T, body []byte) CodeAssistResponse {
	t.Helper()
	var out CodeAssistResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %v: %s", err, body)
	}
	return out
}

func withAssistModel(t *testing.T, llm model.LLM) {
	t.Helper()
	saved := codeAssistModel
	codeAssistModel = func() model.LLM { return llm }
	t.Cleanup(func() { codeAssistModel = saved })
}

func TestCodeLibraryAssistProposesAValidatedChange(t *testing.T) {
	env, _, _ := newCodeLibraryEnv(t)
	d := forkSoftwareDev(t, env, "copy")
	llm := NewMockLLM(TextTurn(assistGoodReply))
	withAssistModel(t, llm)
	rec := env.do(t, http.MethodPost, "/api/code/processes/_assist", map[string]any{"pack": d.Pack, "request": "Add a security review after QA, approved when the risk is high"})
	if rec.Code != http.StatusOK {
		t.Fatalf("assist = %d %s", rec.Code, rec.Body.String())
	}
	out := decodeAssist(t, rec.Body.Bytes())
	if !out.OK || out.Pack == nil || out.Pack.Kind("SEC") == nil || len(out.Changes) != 4 || out.Summary == "" {
		t.Fatalf("proposal %+v", out)
	}
	if out.Pack.ID != "copy" || out.Pack.Version != d.Pack.Version || out.Pack.Library == nil {
		t.Fatalf("identity changed: %s %s", out.Pack.ID, out.Pack.Version)
	}
	prompt := llm.Calls[0].Contents[0].Parts[0].Text
	if !strings.Contains(prompt, "id: copy") || !strings.Contains(prompt, "approved when the risk is high") {
		t.Fatal("prompt lacks the pack or the request")
	}
	// Nothing was saved.
	cur := decodeLibraryDetail(t, env.do(t, http.MethodGet, "/api/code/processes/copy", nil))
	if cur.Pack.Kind("SEC") != nil || cur.View.Digest != d.View.Digest {
		t.Fatal("assist saved the pack")
	}
}

func TestCodeLibraryAssistRetriesOnceThenReportsTheError(t *testing.T) {
	env, _, _ := newCodeLibraryEnv(t)
	d := forkSoftwareDev(t, env, "copy")
	bad := `{"summary":"x","changes":[{"op":"add_rule","rule":{"type":"requires","kind":"CODE","needs":["NOPE"]}}]}`
	llm := NewMockLLM(TextTurn(bad), TextTurn(assistGoodReply))
	withAssistModel(t, llm)
	out := decodeAssist(t, env.do(t, http.MethodPost, "/api/code/processes/_assist", map[string]any{"pack": d.Pack, "request": "add security"}).Body.Bytes())
	if !out.OK || len(llm.Calls) != 2 {
		t.Fatalf("retry: %+v calls %d", out, len(llm.Calls))
	}
	if fix := llm.Calls[1].Contents[2].Parts[0].Text; !strings.Contains(fix, "unknown kind") {
		t.Fatalf("retry message %q", fix)
	}
	withAssistModel(t, NewMockLLM(TextTurn(bad), TextTurn("not json")))
	out = decodeAssist(t, env.do(t, http.MethodPost, "/api/code/processes/_assist", map[string]any{"pack": d.Pack, "request": "add security"}).Body.Bytes())
	if out.OK || !strings.Contains(out.Error, "not a proposal") {
		t.Fatalf("failure %+v", out)
	}
	withAssistModel(t, NewMockLLM(TextTurn(`{"summary":"Processes cannot send email.","changes":[]}`), TextTurn(`{"summary":"Processes cannot send email.","changes":[]}`)))
	out = decodeAssist(t, env.do(t, http.MethodPost, "/api/code/processes/_assist", map[string]any{"pack": d.Pack, "request": "email me"}).Body.Bytes())
	if out.OK || out.Error != "Processes cannot send email." {
		t.Fatalf("refusal %+v", out)
	}
}

func TestCodeLibraryAssistRequestChecks(t *testing.T) {
	env, _, _ := newCodeLibraryEnv(t)
	d := forkSoftwareDev(t, env, "copy")
	withAssistModel(t, nil)
	if rec := env.do(t, http.MethodPost, "/api/code/processes/_assist", map[string]any{"pack": d.Pack, "request": "x"}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no model = %d", rec.Code)
	}
	if rec := env.do(t, http.MethodPost, "/api/code/processes/_assist", map[string]any{"pack": d.Pack, "request": " "}); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty request = %d", rec.Code)
	}
	if rec := env.do(t, http.MethodPost, "/api/code/processes/_assist", map[string]any{"request": "x"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("no pack = %d", rec.Code)
	}
	scripted := map[string]any{"pack": d.Pack, "request": "x", "scripted": map[string]any{"summary": "s", "changes": []process.ChangeOp{{Op: "remove_gate", ID: "REQ"}}}}
	t.Setenv("ASTONISH_CODE_TEST_ROUTES", "")
	if rec := env.do(t, http.MethodPost, "/api/code/processes/_assist", scripted); rec.Code != http.StatusBadRequest {
		t.Fatalf("scripted without test routes = %d", rec.Code)
	}
	t.Setenv("ASTONISH_CODE_TEST_ROUTES", "1")
	if out := decodeAssist(t, env.do(t, http.MethodPost, "/api/code/processes/_assist", scripted).Body.Bytes()); !out.OK || len(out.Pack.Gates) != 1 {
		t.Fatalf("scripted %+v", out)
	}
}
