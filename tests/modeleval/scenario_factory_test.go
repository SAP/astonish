package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeFactory is a scripted Code Cloud daemon for runFactory.
type fakeFactory struct {
	mu sync.Mutex

	sessionPolls int
	runs         []string // successive GET .../process bodies (last repeats)
	runCalls     int
	startBody    map[string]string
	gates        []string
	inputs       []string
	deleted      []string
	defaultModel DefaultModel
	defaultSets  []DefaultModel
	streamed     map[string]int
}

func (f *fakeFactory) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	body, _ := io.ReadAll(r.Body)
	js := func(v any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(v) }
	switch {
	case p == "/api/user-settings/default-model":
		if r.Method == http.MethodPatch {
			var d DefaultModel
			_ = json.Unmarshal(body, &d)
			f.defaultModel = d
			f.defaultSets = append(f.defaultSets, d)
		}
		js(f.defaultModel)
	case p == "/api/code/sessions" && r.Method == http.MethodPost:
		w.WriteHeader(http.StatusCreated)
		js(map[string]any{"id": "cs1", "status": "starting"})
	case p == "/api/code/sessions/cs1" && r.Method == http.MethodGet:
		f.sessionPolls++
		js(map[string]any{"id": "cs1", "status": "running"})
	case p == "/api/code/sessions/cs1" && r.Method == http.MethodDelete:
		f.deleted = append(f.deleted, "cs1")
	case p == "/api/code/sessions/cs1/process" && r.Method == http.MethodPost:
		_ = json.Unmarshal(body, &f.startBody)
		w.WriteHeader(http.StatusAccepted)
	case p == "/api/code/sessions/cs1/process" && r.Method == http.MethodGet:
		i := min(f.runCalls, len(f.runs)-1)
		f.runCalls++
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, f.runs[i])
	case strings.HasPrefix(p, "/api/code/sessions/cs1/process/gates/"):
		f.gates = append(f.gates, strings.TrimPrefix(p, "/api/code/sessions/cs1/process/gates/"))
		// The gate is now decided: drop it from later polls.
		for k := range f.runs {
			f.runs[k] = strings.ReplaceAll(f.runs[k], `"status":"pending"`, `"status":"approved"`)
		}
	case p == "/api/code/sessions/cs1/process/input":
		var in map[string]string
		_ = json.Unmarshal(body, &in)
		f.inputs = append(f.inputs, in["text"])
	case p == "/api/code/sessions/cs1/files":
		switch r.URL.Query().Get("path") {
		case "":
			js(map[string]any{"path": "", "entries": []map[string]any{
				{"name": "src", "path": "src", "dir": true}, {"name": "package.json", "path": "package.json"},
				{"name": "node_modules", "path": "node_modules", "dir": true}}})
		case "src":
			js(map[string]any{"path": "src", "entries": []map[string]any{{"name": "store.js", "path": "src/store.js"}, {"name": "server.js", "path": "src/server.js"}}})
		default:
			js(map[string]any{"entries": []any{}})
		}
	case p == "/api/code/sessions/cs1/files/download":
		fmt.Fprintf(w, "// %s\n", r.URL.Query().Get("path"))
	case strings.HasSuffix(p, "/status"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/studio/sessions/"), "/status")
		js(map[string]any{"running": f.streamed[id] == 0})
	case strings.HasSuffix(p, "/stream"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/studio/sessions/"), "/stream")
		f.streamed[id]++
		w.Header().Set("Content-Type", "text/event-stream")
		if id == "dev1" {
			fmt.Fprint(w, sseEv("usage", map[string]any{"input_tokens": 5, "output_tokens": 1}), sseEv("compaction", map[string]any{"before_tokens": 9000, "after_tokens": 2000}))
		}
		fmt.Fprint(w, sseEv("done", map[string]any{}))
	case strings.HasSuffix(p, "/trace"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/studio/sessions/"), "/trace")
		evs := []TraceEvent{}
		if id == "dev1" {
			evs = []TraceEvent{
				{Type: "tool_call", Timestamp: "2026-01-01T10:01:00Z", ToolName: "write_file", ToolCallID: "w1", Args: map[string]any{"path": "/tmp/sim.mjs", "content": "x"}},
				{Type: "tool_result", Timestamp: "2026-01-01T10:01:01Z", ToolName: "write_file", ToolCallID: "w1", Success: okp(true), Result: map[string]any{}},
				{Type: "tool_call", Timestamp: "2026-01-01T10:02:00Z", ToolName: "shell_command", ToolCallID: "s1", Args: map[string]any{"command": "npm test"}},
				{Type: "tool_result", Timestamp: "2026-01-01T10:02:05Z", ToolName: "shell_command", ToolCallID: "s1", Success: okp(true), Result: map[string]any{}},
			}
		}
		js(map[string]any{"events": evs})
	default:
		http.NotFound(w, r)
	}
}

func newFakeFactory(t *testing.T, runs ...string) (*fakeFactory, *Client) {
	t.Helper()
	f := &fakeFactory{runs: runs, defaultModel: DefaultModel{Provider: "orig-p", Model: "orig-m"}, streamed: map[string]int{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, err := NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	oldPoll, oldStart := factoryStreamPoll, factoryStartupPoll
	factoryStreamPoll, factoryStartupPoll = time.Millisecond, time.Millisecond
	t.Cleanup(func() { factoryStreamPoll, factoryStartupPoll = oldPoll, oldStart })
	return f, c
}

const runRoles = `"roles":{"developer":{"sessionId":"dev1","usage":{"inputTokens":700,"outputTokens":70}},"qa":{"sessionId":"qa1","usage":{"inputTokens":300,"outputTokens":30}}}`

func factoryScenario() Scenario {
	return Scenario{ID: "factory-tt", Surface: SurfaceFactory, Message: "Build the task tracker.", TimeoutMinutes: 5, PassScore: 0.7,
		HiddenTests: "fixtures/task-tracker-hidden", PackID: "software-dev",
		UserReplies: []string{"Yes, go ahead.", "Continue."}, Hints: []string{"Run npm test and stop when it passes."},
		Expect: Expect{UsesAny: []string{"shell_command"}, Avoid: []AvoidRule{{Tool: "write_file", ArgsMatch: `"/tmp/`, Label: "scratch in /tmp"}}}}
}

func TestRunFactoryApprovesGatesAndGrades(t *testing.T) {
	f, c := newFakeFactory(t,
		`{"run":{"id":"r1","status":"running",`+runRoles+`}}`,
		`{"run":{"id":"r1","status":"waiting_user","waitingUser":true,"gates":[{"id":"g-req","status":"pending"}],`+runRoles+`}}`,
		`{"run":{"id":"r1","status":"running",`+runRoles+`}}`,
		`{"run":{"id":"r1","status":"delivered","delivered":true,"usage":{"inputTokens":1000,"outputTokens":100},`+runRoles+`,
		  "handoffs":[{"id":"h1","role":"developer","status":"done","startedAt":"2026-01-01T10:00:00Z","endedAt":"2026-01-01T10:10:00Z"}],
		  "dossier":{"summary":"Delivered the task tracker; 18 tests pass."}}}`)
	ex := &stubExec{out: "TAP version 13\n# tests 18\n# pass 17\n# fail 1\n"}
	env := &Env{Client: c, Root: ".", Exec: ex, PollEvery: time.Millisecond, Cleanup: &CleanupRegistry{}}
	rec := RunnerFor(SurfaceFactory)(context.Background(), env, factoryScenario(), testModel, 1)

	if rec.Outcome != OutcomeFail || rec.Reason != "hidden tests 17/18" || rec.HiddenPassed != 17 || rec.HiddenTotal != 18 {
		t.Fatalf("outcome = %s %q %d/%d", rec.Outcome, rec.Reason, rec.HiddenPassed, rec.HiddenTotal)
	}
	if len(f.gates) != 1 || f.gates[0] != "g-req" || len(f.inputs) != 0 {
		t.Fatalf("gates = %v inputs = %v", f.gates, f.inputs)
	}
	if f.startBody["packId"] != "software-dev" || f.startBody["request"] != "Build the task tracker." {
		t.Fatalf("start body = %v", f.startBody)
	}
	if len(rec.Handoffs) != 1 || rec.Handoffs[0].Seconds != 600 || rec.Handoffs[0].Role != "developer" {
		t.Fatalf("handoffs = %+v", rec.Handoffs)
	}
	if rec.Metrics.InputTokens != 1000 || rec.Metrics.Compactions != 1 {
		t.Fatalf("metrics = %+v", rec.Metrics)
	}
	b := rec.Behavior
	if b == nil || b.Compactions["role:developer"] != 1 || b.StepsToIntended != 2 || len(b.AntiPatterns) != 1 || b.ScratchFiles != 1 {
		t.Fatalf("behavior = %+v", b)
	}
	if rec.FinalText != "Delivered the task tracker; 18 tests pass." {
		t.Fatalf("final = %q", rec.FinalText)
	}
	// Workspace downloaded (without node_modules) next to the hidden tests.
	joined := strings.Join(ex.files, ",")
	for _, want := range []string{"package.json", "src/store.js", "src/server.js", "hidden/tracker.test.mjs"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("graded files %v lack %s", ex.files, want)
		}
	}
	if strings.Contains(joined, "node_modules") || !strings.Contains(strings.Join(ex.args, " "), "--network none") {
		t.Fatalf("grading: files=%v args=%v", ex.files, ex.args)
	}
	// Default model set to the model under test, then restored; session deleted.
	if len(f.defaultSets) != 2 || f.defaultSets[0].Model != testModel.Model || f.defaultSets[1].Model != "orig-m" || env.Cleanup.Len() != 0 {
		t.Fatalf("default model sets = %+v", f.defaultSets)
	}
	if len(f.deleted) != 1 {
		t.Fatalf("deleted = %v", f.deleted)
	}
}

func TestRunFactoryAnswersOrchestratorFromReplies(t *testing.T) {
	f, c := newFakeFactory(t,
		`{"run":{"id":"r1","status":"waiting_user","waitingUser":true}}`,
		`{"run":{"id":"r1","status":"waiting_user","waitingUser":true}}`,
		`{"run":{"id":"r1","status":"waiting_user","waitingUser":true}}`,
		`{"run":{"id":"r1","status":"delivered","delivered":true}}`)
	ex := &stubExec{out: "# pass 18\n# fail 0\n"}
	env := &Env{Client: c, Root: ".", Exec: ex, PollEvery: time.Millisecond}
	rec := runFactory(context.Background(), env, factoryScenario(), testModel, 1)
	if rec.Outcome != OutcomePass {
		t.Fatalf("outcome = %s %q", rec.Outcome, rec.Reason)
	}
	if strings.Join(f.inputs, "|") != "Yes, go ahead.|Continue.|Continue." {
		t.Fatalf("inputs = %v", f.inputs)
	}

	// An Orchestrator that never stops asking ends as asked_user.
	old := factoryMaxInputs
	factoryMaxInputs = 2
	t.Cleanup(func() { factoryMaxInputs = old })
	_, c2 := newFakeFactory(t, `{"run":{"id":"r1","status":"waiting_user","waitingUser":true}}`)
	rec = runFactory(context.Background(), &Env{Client: c2, Root: ".", Exec: ex, PollEvery: time.Millisecond}, factoryScenario(), testModel, 1)
	if rec.Outcome != OutcomeAskedUser || !strings.Contains(rec.Reason, "kept asking") {
		t.Fatalf("asked: %s %q", rec.Outcome, rec.Reason)
	}
}

func TestRunFactoryHintAppendsToRequest(t *testing.T) {
	f, c := newFakeFactory(t, `{"run":{"id":"r1","status":"failed","error":"boom"}}`)
	env := &Env{Client: c, Root: ".", Exec: &stubExec{out: "# pass 0\n# fail 18\n"}, PollEvery: time.Millisecond, HintMode: true}
	rec := runFactory(context.Background(), env, factoryScenario(), testModel, 1)
	if !strings.HasSuffix(f.startBody["request"], "\n\nHint: Run npm test and stop when it passes.") {
		t.Fatalf("request = %q", f.startBody["request"])
	}
	if rec.Outcome != OutcomeError || !strings.Contains(rec.Reason, "factory run failed: boom") {
		t.Fatalf("outcome = %s %q", rec.Outcome, rec.Reason)
	}
}
