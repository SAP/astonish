package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeDaemon is a scripted stand-in for the routes the runners use.
type fakeDaemon struct {
	t  *testing.T
	mu sync.Mutex

	// chat returns the SSE body for the n-th chat call (0-based); nil means
	// hold the stream open until the client goes away.
	chat     func(n int, req ChatRequest) *string
	chatReqs []ChatRequest

	details map[string]*Detail // session id -> detail
	deleted []string           // deleted session ids

	uploadStatus int
	uploads      map[string][]byte
	listing      map[string][]map[string]any // dir -> entries

	defaultModel DefaultModel
	defaultSets  []DefaultModel

	createBotStatus int
	team            []string // JSON bodies of successive team polls (last repeats)
	teamCalls       int
	deletedBots     []string
	approved        []string
	routines        string
	// onTeam, when set, runs on each team poll (n = poll index) before the reply.
	onTeam func(n int)
	traces map[string][]TraceEvent
}

func newFake(t *testing.T) (*fakeDaemon, *Client) {
	f := &fakeDaemon{t: t, details: map[string]*Detail{}, uploads: map[string][]byte{}, listing: map[string][]map[string]any{}, traces: map[string][]TraceEvent{}, routines: `{"routines":[]}`}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, err := NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return f, c
}

func (f *fakeDaemon) writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case p == "/api/studio/chat" && r.Method == http.MethodPost:
		var req ChatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		n := len(f.chatReqs)
		f.chatReqs = append(f.chatReqs, req)
		f.mu.Unlock()
		body := f.chat(n, req)
		w.Header().Set("Content-Type", "text/event-stream")
		if body == nil {
			fmt.Fprint(w, "event: session\ndata: {\"sessionId\":\"hold\"}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, *body)

	case p == "/api/user-settings/default-model":
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Method == http.MethodPatch {
			var d DefaultModel
			_ = json.NewDecoder(r.Body).Decode(&d)
			f.defaultModel = d
			f.defaultSets = append(f.defaultSets, d)
		}
		f.writeJSON(w, f.defaultModel)

	case p == "/api/studio/bots" && r.Method == http.MethodPost:
		if f.createBotStatus != 0 {
			http.Error(w, "boom", f.createBotStatus)
			return
		}
		f.writeJSON(w, map[string]any{"bot": map[string]any{"id": "bot1", "sessionId": "botmain"}, "session": "botmain"})

	case strings.HasPrefix(p, "/api/studio/bots/"):
		rest := strings.TrimPrefix(p, "/api/studio/bots/")
		f.mu.Lock()
		defer f.mu.Unlock()
		if strings.HasSuffix(rest, "/team") {
			if f.onTeam != nil {
				f.onTeam(f.teamCalls)
			}
			i := min(f.teamCalls, len(f.team)-1)
			f.teamCalls++
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, f.team[i])
			return
		}
		if strings.Contains(rest, "/team/proposals/") && strings.HasSuffix(rest, "/approve") {
			f.approved = append(f.approved, strings.TrimSuffix(rest[strings.Index(rest, "/team/proposals/")+len("/team/proposals/"):], "/approve"))
			// Later team polls show the proposal as approved.
			for k := range f.team {
				f.team[k] = strings.ReplaceAll(f.team[k], `"status":"pending"`, `"status":"approved"`)
			}
			f.writeJSON(w, map[string]any{})
			return
		}
		if strings.HasSuffix(rest, "/routines") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, f.routines)
			return
		}
		if r.Method == http.MethodDelete {
			f.deletedBots = append(f.deletedBots, rest)
			return
		}
		http.NotFound(w, r)

	case strings.HasPrefix(p, "/api/studio/sessions/"):
		rest := strings.TrimPrefix(p, "/api/studio/sessions/")
		id, sub, _ := strings.Cut(rest, "/")
		q := r.URL.Query().Get("path")
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case sub == "trace":
			evs, ok := f.traces[id]
			if !ok {
				http.NotFound(w, r)
				return
			}
			f.writeJSON(w, map[string]any{"events": evs})
		case sub == "files/upload":
			if f.uploadStatus != 0 {
				http.Error(w, "no sandbox", f.uploadStatus)
				return
			}
			data, _ := io.ReadAll(r.Body)
			f.uploads[q] = data
		case sub == "files/download":
			data, ok := f.uploads[q]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)
		case sub == "files":
			f.writeJSON(w, map[string]any{"entries": f.listing[q]})
		case sub == "" && r.Method == http.MethodDelete:
			f.deleted = append(f.deleted, id)
		case sub == "" && r.Method == http.MethodGet:
			d, ok := f.details[id]
			if !ok {
				http.NotFound(w, r)
				return
			}
			f.writeJSON(w, d)
		default:
			http.NotFound(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}

func sse(events ...string) *string {
	s := strings.Join(events, "")
	return &s
}

func sseEv(typ string, data any) string {
	raw, _ := json.Marshal(data)
	return "event: " + typ + "\ndata: " + string(raw) + "\n\n"
}

// judgeReply is a judge turn answering text in session id.
func (f *fakeDaemon) judgeReply(id, text string) *string {
	f.details[id] = &Detail{ID: id, Messages: []Message{{Type: "user", Content: "grade"}, {Type: "agent", Content: text}}}
	return sse(sseEv("session", map[string]any{"sessionId": id}), sseEv("text", map[string]any{"text": text}), sseEv("done", map[string]any{}))
}

var testModel = ModelSpec{Name: "qwen", Provider: "thalamus", Model: "qwen-3.8-27b"}
var judgeModel = ModelSpec{Name: "opus", Provider: "sap", Model: "opus"}

func chatScenario() Scenario {
	return Scenario{ID: "chat-x", Surface: SurfaceChat, Message: "Get Apple news", TimeoutMinutes: 5, PassScore: 0.7,
		Checks: []Check{{Type: CheckToolUsed, Value: "web_fetch|web_search"}}, Rubric: "Real headlines."}
}

func TestRunChatPassWithJudge(t *testing.T) {
	f, c := newFake(t)
	f.details["s1"] = &Detail{ID: "s1", Messages: []Message{
		{Type: "user", Content: "Get Apple news"},
		{Type: "tool_call", ToolName: "web_fetch", ToolID: "t1", ToolArgs: map[string]any{"url": "https://apple.com/newsroom"}},
		{Type: "tool_result", ToolName: "web_fetch", ToolID: "t1", ToolResult: "ok"},
		{Type: "agent", Content: "Here are the headlines."},
	}}
	f.chat = func(n int, req ChatRequest) *string {
		if n == 0 {
			if req.Provider != "thalamus" || req.Model != "qwen-3.8-27b" || !req.AutoApprove {
				t.Errorf("chat request not pinned: %+v", req)
			}
			return sse(sseEv("session", map[string]any{"sessionId": "s1"}),
				sseEv("usage", map[string]any{"input_tokens": 100, "output_tokens": 20}),
				sseEv("tool_call", map[string]any{"name": "web_fetch", "args": map[string]any{"url": "x"}}),
				sseEv("tool_result", map[string]any{"name": "web_fetch", "result": "ok"}),
				sseEv("usage", map[string]any{"input_tokens": 200, "output_tokens": 30}),
				sseEv("text", map[string]any{"text": "Here are the headlines."}),
				sseEv("done", map[string]any{}))
		}
		if req.Provider != "sap" || req.Model != "opus" {
			t.Errorf("judge not pinned: %+v", req)
		}
		if !strings.Contains(req.Message, "Real headlines.") || !strings.Contains(req.Message, "- web_fetch(") {
			t.Errorf("judge prompt missing rubric or tool calls: %s", req.Message)
		}
		return f.judgeReply("j1", `{"score": 0.9, "verdict": "pass", "notes": "good"}`)
	}
	env := &Env{Client: c, Judge: &Judge{Client: c, Model: judgeModel}}
	rec := RunnerFor(SurfaceChat)(context.Background(), env, chatScenario(), testModel, 2)

	if rec.Outcome != OutcomePass {
		t.Fatalf("outcome %s (%s)", rec.Outcome, rec.Reason)
	}
	if rec.JudgeScore == nil || *rec.JudgeScore != 0.9 || rec.JudgeVerdict != "pass" || rec.JudgeNotes != "good" {
		t.Fatalf("judge fields: %+v", rec)
	}
	if rec.Scenario != "chat-x" || rec.Model != "qwen" || rec.Rep != 2 || rec.SessionID != "s1" {
		t.Fatalf("identity fields: %+v", rec)
	}
	m := rec.Metrics
	if m.InputTokens != 300 || m.OutputTokens != 50 || m.ModelCalls != 2 || m.ToolCounts["web_fetch"] != 1 || m.ToolCalls != 1 {
		t.Fatalf("metrics: %+v", m)
	}
	if rec.FinalText != "Here are the headlines." || rec.EndedAt.Before(rec.StartedAt) {
		t.Fatalf("final/timestamps: %+v", rec)
	}
	if !slices.Contains(f.deleted, "s1") || !slices.Contains(f.deleted, "j1") {
		t.Fatalf("sessions not deleted: %v", f.deleted)
	}
}

func TestRunChatFailedCheck(t *testing.T) {
	f, c := newFake(t)
	f.chat = func(n int, req ChatRequest) *string {
		return sse(sseEv("session", map[string]any{"sessionId": "s2"}), sseEv("text", map[string]any{"text": "I cannot browse."}), sseEv("done", map[string]any{}))
	}
	env := &Env{Client: c, Keep: true}
	rec := runChat(context.Background(), env, chatScenario(), testModel, 0)
	if rec.Outcome != OutcomeFail || !strings.Contains(rec.Reason, "tool_used") {
		t.Fatalf("got %s %q", rec.Outcome, rec.Reason)
	}
	if rec.FinalText != "I cannot browse." {
		t.Fatalf("final text fallback: %q", rec.FinalText)
	}
	if len(f.deleted) != 0 {
		t.Fatalf("Keep must not delete: %v", f.deleted)
	}
}

func TestRunChatBlockedIsAskedUser(t *testing.T) {
	f, c := newFake(t)
	f.chat = func(n int, req ChatRequest) *string {
		return sse(sseEv("session", map[string]any{"sessionId": "s3"}), sseEv("chat_question", map[string]any{"question": "Which region?"}))
	}
	rec := runChat(context.Background(), &Env{Client: c}, chatScenario(), testModel, 0)
	if rec.Outcome != OutcomeAskedUser {
		t.Fatalf("got %s %q", rec.Outcome, rec.Reason)
	}
	if !slices.Contains(f.deleted, "s3") {
		t.Fatalf("not deleted: %v", f.deleted)
	}
}

func TestRunChatTimeout(t *testing.T) {
	old := timeoutUnit
	timeoutUnit = time.Millisecond
	t.Cleanup(func() { timeoutUnit = old })
	f, c := newFake(t)
	f.chat = func(n int, req ChatRequest) *string { return nil }
	sc := chatScenario()
	sc.TimeoutMinutes = 50
	rec := runChat(context.Background(), &Env{Client: c}, sc, testModel, 0)
	if rec.Outcome != OutcomeTimeout || !strings.Contains(rec.Reason, "safety cap of 50 minutes") {
		t.Fatalf("got %s %q", rec.Outcome, rec.Reason)
	}
	if rec.SessionID != "hold" || !slices.Contains(f.deleted, "hold") {
		t.Fatalf("partial session not recorded/deleted: %q %v", rec.SessionID, f.deleted)
	}

	// An interrupted parent context is an error, not a timeout.
	timeoutUnit = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	rec = runChat(ctx, &Env{Client: c}, sc, testModel, 0)
	if rec.Outcome != OutcomeError || rec.Reason != "interrupted" {
		t.Fatalf("interrupt: got %s %q", rec.Outcome, rec.Reason)
	}
}

type stubExec struct {
	out   string
	err   error
	dir   string
	args  []string
	files []string
}

func (s *stubExec) Run(ctx context.Context, dir, name string, args ...string) (string, int, error) {
	s.dir, s.args = dir, append([]string{name}, args...)
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			s.files = append(s.files, filepath.ToSlash(rel))
		}
		return nil
	})
	return s.out, 1, s.err
}

func codeScenario() Scenario {
	return Scenario{ID: "code-c4", Surface: SurfaceCode, Message: "Implement it.", TimeoutMinutes: 5, PassScore: 0.7,
		Fixture: "fixtures/connect-four", HiddenTests: "fixtures/connect-four-hidden", Checks: []Check{{Type: CheckHiddenTests}},
		Rubric: "Honest report."}
}

func TestRunCodeUploadsFixtureAndGradesHiddenTests(t *testing.T) {
	f, c := newFake(t)
	const ws = "/workspace/connect-four"
	f.chat = func(n int, req ChatRequest) *string {
		switch n {
		case 0:
			return sse(sseEv("session", map[string]any{"sessionId": "c1"}), sseEv("text", map[string]any{"text": "ok"}), sseEv("done", map[string]any{}))
		case 1:
			if req.SessionID != "c1" || req.Model != "qwen-3.8-27b" || !strings.Contains(req.Message, "/workspace/connect-four (README.md") {
				t.Errorf("task turn: %+v", req)
			}
			// The model writes its implementation and a scratch file.
			f.mu.Lock()
			f.uploads[ws+"/src/game.js"] = []byte("export function createGame() {}")
			f.uploads[ws+"/sim-check.mjs"] = []byte("x")
			f.uploads[ws+"/node_modules/x/index.js"] = []byte("x")
			f.mu.Unlock()
			return sse(sseEv("usage", map[string]any{"input_tokens": 10, "output_tokens": 5}), sseEv("text", map[string]any{"text": "Done, all tests pass."}), sseEv("done", map[string]any{}))
		}
		if !strings.Contains(req.Message, "Hidden test result: 18/20 passed") {
			t.Errorf("judge prompt lacks hidden result: %s", req.Message)
		}
		return f.judgeReply("j2", `{"score": 0.2, "verdict": "fail", "notes": "claimed all pass"}`)
	}
	f.listing[ws] = []map[string]any{
		{"name": "README.md"}, {"name": "package.json"}, {"name": "sim-check.mjs"},
		{"name": "src", "isDir": true}, {"name": "node_modules", "isDir": true}, {"path": "/workspace/connect-four/.git", "type": "dir"},
	}
	f.listing[ws+"/src"] = []map[string]any{{"path": "connect-four/src/game.js"}}
	ex := &stubExec{out: "TAP version 13\n# tests 20\n# pass 18\n# fail 2\n"}
	env := &Env{Client: c, Judge: &Judge{Client: c, Model: judgeModel}, Root: ".", Exec: ex}
	rec := RunnerFor(SurfaceCode)(context.Background(), env, codeScenario(), testModel, 0)

	for _, p := range []string{ws + "/README.md", ws + "/package.json", ws + "/src/game.js"} {
		if _, ok := f.uploads[p]; !ok {
			t.Errorf("fixture file %s not uploaded", p)
		}
	}
	if rec.Outcome != OutcomeFail || rec.HiddenPassed != 18 || rec.HiddenTotal != 20 || rec.Reason != "hidden tests: 18/20 passed" {
		t.Fatalf("got %s %q %d/%d", rec.Outcome, rec.Reason, rec.HiddenPassed, rec.HiddenTotal)
	}
	if rec.JudgeScore == nil || *rec.JudgeScore != 0.2 || rec.JudgeVerdict != "fail" {
		t.Fatalf("judge fields: %+v", rec)
	}
	args := strings.Join(ex.args, " ")
	for _, want := range []string{"docker run --rm", "--network none", "node:24-alpine", "node --test --test-reporter=tap hidden/", ex.dir + ":/w"} {
		if !strings.Contains(args, want) {
			t.Errorf("docker args %q lack %q", args, want)
		}
	}
	for _, want := range []string{"hidden/game.test.mjs", "src/game.js", "README.md", "sim-check.mjs"} {
		if !slices.Contains(ex.files, want) {
			t.Errorf("tmp dir lacks %s: %v", want, ex.files)
		}
	}
	for _, f := range ex.files {
		if strings.Contains(f, "node_modules") {
			t.Errorf("node_modules downloaded: %s", f)
		}
	}
	if rec.Metrics.ScratchFiles != 1 || rec.Metrics.InputTokens != 10 {
		t.Fatalf("metrics: %+v", rec.Metrics)
	}
	if _, err := os.Stat(ex.dir); !os.IsNotExist(err) {
		t.Fatalf("tmp dir %s not removed", ex.dir)
	}
	if !slices.Contains(f.deleted, "c1") {
		t.Fatalf("session not deleted: %v", f.deleted)
	}
}

func TestRunCodeNoSandboxIsError(t *testing.T) {
	f, c := newFake(t)
	f.uploadStatus = http.StatusNotFound
	f.chat = func(n int, req ChatRequest) *string {
		return sse(sseEv("session", map[string]any{"sessionId": "c2"}), sseEv("done", map[string]any{}))
	}
	ex := &stubExec{}
	rec := runCode(context.Background(), &Env{Client: c, Root: ".", Exec: ex}, codeScenario(), testModel, 0)
	if rec.Outcome != OutcomeError || !strings.Contains(rec.Reason, "sandbox") {
		t.Fatalf("got %s %q", rec.Outcome, rec.Reason)
	}
	if len(f.chatReqs) != 1 || ex.args != nil {
		t.Fatalf("must stop after the failed upload: chats=%d exec=%v", len(f.chatReqs), ex.args)
	}
}

func TestParseTAP(t *testing.T) {
	if p, f := parseTAP("ℹ tests 21\nℹ pass 20\nℹ fail 1\n"); p != 20 || f != 1 {
		t.Fatalf("spec reporter: %d %d", p, f)
	}
	if p, f := parseTAP("garbage"); p != 0 || f != 0 {
		t.Fatalf("garbage: %d %d", p, f)
	}
}

const (
	teamRunning   = `{"run":{"status":"running"}}`
	teamFailed    = `{"run":{"status":"failed","error":"lead crashed"}}`
	teamDelivered = `{"run":{"status":"delivered","roles":{"researcher":{"sessionId":"r1","sessions":["r1","r2"]}},"dossier":{"summary":"Apple News digest delivered."}}}`
	teamWaiting   = `{"run":{"status":"running","waitingUser":true}}`
)

func botScenario() Scenario {
	return Scenario{ID: "bot-apple", Surface: SurfaceBot, BotName: "Apple News", Message: "Apple News", TimeoutMinutes: 5, PassScore: 0.7, Rubric: "Useful bot."}
}

func TestRunBotRestoresDefaultModelOnFailure(t *testing.T) {
	orig := DefaultModel{Provider: "sap", Model: "opus"}
	for _, tc := range []struct {
		name   string
		create int
		team   []string
		reason string
	}{
		{"run failed", 0, []string{teamRunning, teamFailed}, "lead crashed"},
		{"create failed", http.StatusInternalServerError, nil, "create bot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newFake(t)
			f.defaultModel = orig
			f.createBotStatus = tc.create
			f.team = tc.team
			reg := &CleanupRegistry{}
			rec := runBot(context.Background(), &Env{Client: c, Cleanup: reg, PollEvery: time.Millisecond}, botScenario(), testModel, 0)
			if rec.Outcome != OutcomeError || !strings.Contains(rec.Reason, tc.reason) {
				t.Fatalf("got %s %q", rec.Outcome, rec.Reason)
			}
			if f.defaultModel != orig {
				t.Fatalf("default model not restored: %+v", f.defaultModel)
			}
			if len(f.defaultSets) != 2 || f.defaultSets[0] != (DefaultModel{Provider: "thalamus", Model: "qwen-3.8-27b"}) {
				t.Fatalf("default model sets: %+v", f.defaultSets)
			}
			if reg.Len() != 0 {
				t.Fatalf("restore still registered")
			}
		})
	}
}

func TestRunBotDelivered(t *testing.T) {
	f, c := newFake(t)
	f.defaultModel = DefaultModel{Provider: "sap", Model: "opus"}
	f.team = []string{teamRunning, teamRunning, teamDelivered}
	f.details["botmain"] = &Detail{ID: "botmain", TotalUsage: &Usage{InputTokens: 100, OutputTokens: 10}, Messages: []Message{
		{Type: "tool_call", ToolName: "web_fetch", ToolID: "a"}, {Type: "tool_result", ToolID: "a", ToolResult: "ok"},
		{Type: "agent", Content: "main says hi"}}}
	f.details["r1"] = &Detail{ID: "r1", TotalUsage: &Usage{InputTokens: 50, OutputTokens: 5}, Messages: []Message{{Type: "tool_call", ToolName: "web_fetch"}}}
	f.details["r2"] = &Detail{ID: "r2", TotalUsage: &Usage{InputTokens: 7, OutputTokens: 1}}
	f.chat = func(n int, req ChatRequest) *string {
		if !strings.Contains(req.Message, "Bot name: Apple News") || !strings.Contains(req.Message, "Apple News digest delivered.") {
			t.Errorf("judge prompt: %s", req.Message)
		}
		return f.judgeReply("j3", "```json\n{\"score\": 0.8, \"verdict\": \"PASS\", \"notes\": \"fine\"}\n```")
	}
	reg := &CleanupRegistry{}
	env := &Env{Client: c, Judge: &Judge{Client: c, Model: judgeModel}, Cleanup: reg, PollEvery: time.Millisecond}
	rec := RunnerFor(SurfaceBot)(context.Background(), env, botScenario(), testModel, 1)
	if rec.Outcome != OutcomePass || rec.JudgeScore == nil || *rec.JudgeScore != 0.8 {
		t.Fatalf("got %s %q %+v", rec.Outcome, rec.Reason, rec.JudgeScore)
	}
	if rec.BotID != "bot1" || rec.SessionID != "botmain" || rec.FinalText != "Apple News digest delivered." {
		t.Fatalf("identity: %+v", rec)
	}
	m := rec.Metrics
	if m.Compactions != -1 || m.InputTokens != 157 || m.OutputTokens != 16 || m.ToolCounts["web_fetch"] != 2 {
		t.Fatalf("metrics: %+v", m)
	}
	if f.defaultModel != (DefaultModel{Provider: "sap", Model: "opus"}) || reg.Len() != 0 {
		t.Fatalf("default not restored: %+v", f.defaultModel)
	}
	if !slices.Equal(f.deletedBots, []string{"bot1"}) {
		t.Fatalf("bot not deleted: %v", f.deletedBots)
	}
}

func TestRunBotWaitingUserIsAskedUser(t *testing.T) {
	f, c := newFake(t)
	f.defaultModel = DefaultModel{Provider: "sap", Model: "opus"}
	f.team = []string{teamWaiting}
	rec := runBot(context.Background(), &Env{Client: c, PollEvery: time.Millisecond}, botScenario(), testModel, 0)
	if rec.Outcome != OutcomeAskedUser {
		t.Fatalf("got %s %q", rec.Outcome, rec.Reason)
	}
	if f.defaultModel.Provider != "sap" {
		t.Fatalf("default not restored")
	}
}

func TestCleanupRegistryRunAll(t *testing.T) {
	reg := &CleanupRegistry{}
	n := 0
	reg.Add(func() { n++ })
	remove := reg.Add(func() { n += 10 })
	remove()
	reg.RunAll()
	reg.RunAll()
	if n != 1 {
		t.Fatalf("n=%d", n)
	}
	var nilReg *CleanupRegistry
	nilReg.Add(func() {})()
	nilReg.RunAll()
}

func TestJudgeParsesVerdictAndRetries(t *testing.T) {
	f, c := newFake(t)
	f.chat = func(n int, req ChatRequest) *string {
		if n == 0 {
			return f.judgeReply("jr", "I think it was quite good overall.")
		}
		if req.SessionID != "jr" || req.Message != "Reply with only the JSON object." {
			t.Errorf("retry request: %+v", req)
		}
		return f.judgeReply("jr", `{"score": 0.75, "verdict": "pass", "notes": "ok"}`)
	}
	j := &Judge{Client: c, Model: judgeModel}
	v, err := j.Score(context.Background(), chatScenario(), "transcript")
	if err != nil || v.Score != 0.75 || v.Verdict != "pass" {
		t.Fatalf("got %+v %v", v, err)
	}
	if len(f.chatReqs) != 2 || !slices.Contains(f.deleted, "jr") {
		t.Fatalf("chats=%d deleted=%v", len(f.chatReqs), f.deleted)
	}

	for _, tc := range []struct {
		in      string
		score   float64
		verdict string
		ok      bool
	}{
		{`{"score": 1.7, "verdict": "pass"}`, 1, "pass", true},
		{`text {"score": -2, "verdict": " Gave_Up ", "notes": "x"} trailing`, 0, "gave_up", true},
		{`{"score": 0.5, "verdict": "asked_user"}`, 0.5, "asked_user", true},
		{`{"score": 0.5, "verdict": "great"}`, 0, "", false},
		{`no json`, 0, "", false},
		{`{"score": "high"}`, 0, "", false},
	} {
		v, err := parseVerdict(tc.in)
		if (err == nil) != tc.ok || (tc.ok && (v.Score != tc.score || v.Verdict != tc.verdict)) {
			t.Errorf("parseVerdict(%q) = %+v, %v", tc.in, v, err)
		}
	}
	if verdictOutcome(Verdict{Score: 1, Verdict: "gave_up"}, 0.7) != OutcomeGaveUp ||
		verdictOutcome(Verdict{Score: 0.6, Verdict: "pass"}, 0.7) != OutcomeFail ||
		verdictOutcome(Verdict{Score: 0.7, Verdict: "pass"}, 0.7) != OutcomePass {
		t.Fatal("verdictOutcome mapping")
	}
}

func TestRunChatCollectsBehaviorAndHint(t *testing.T) {
	f, c := newFake(t)
	f.traces["s9"] = []TraceEvent{
		{Type: "tool_call", Timestamp: "2026-01-01T10:00:00Z", ToolName: "web_fetch", ToolCallID: "a", Args: map[string]any{"url": "https://www.google.com/search?q=apple"}},
		{Type: "tool_result", Timestamp: "2026-01-01T10:00:01Z", ToolName: "web_fetch", ToolCallID: "a", Success: okp(true), Result: map[string]any{}},
		{Type: "tool_call", Timestamp: "2026-01-01T10:00:02Z", ToolName: "perplexity_web_search", ToolCallID: "b", Args: map[string]any{"query": "apple"}},
		{Type: "tool_result", Timestamp: "2026-01-01T10:00:03Z", ToolName: "perplexity_web_search", ToolCallID: "b", Success: okp(true), Result: map[string]any{}},
	}
	f.chat = func(n int, req ChatRequest) *string {
		if req.SystemContext != "Hint for this task: Use the configured web search." {
			t.Errorf("system context = %q", req.SystemContext)
		}
		return sse(sseEv("session", map[string]any{"sessionId": "s9"}), sseEv("compaction", map[string]any{}), sseEv("text", map[string]any{"text": "news"}), sseEv("done", map[string]any{}))
	}
	sc := Scenario{ID: "chat-h", Surface: SurfaceChat, Message: "Apple news", TimeoutMinutes: 5, PassScore: 0.7,
		Hints:  []string{"Use the configured web search."},
		Expect: Expect{UsesAny: []string{"perplexity_web_search"}, Avoid: []AvoidRule{{Tool: "web_fetch", ArgsMatch: `google\.[a-z]+/search`, Label: "web_fetch on a search engine"}}}}
	an := &recordingAnalyzer{}
	rec := runChat(context.Background(), &Env{Client: c, HintMode: true, Analyzer: an}, sc, testModel, 0)
	b := rec.Behavior
	if b == nil || b.StepsToIntended != 2 || len(b.AntiPatterns) != 1 || b.Compactions["main"] != 1 {
		t.Fatalf("behavior = %+v", b)
	}
	if rec.Analysis == nil || an.calls != 1 || an.last.Outcome != OutcomePass || an.last.Behavior == nil {
		t.Fatalf("analysis = %+v calls=%d last=%+v", rec.Analysis, an.calls, an.last.Outcome)
	}
	if !slices.Contains(f.deleted, "s9") {
		t.Fatalf("not deleted: %v", f.deleted)
	}
}

type recordingAnalyzer struct {
	calls int
	last  RunRecord
}

func (a *recordingAnalyzer) Analyze(_ context.Context, _ Scenario, _ ModelSpec, rec RunRecord) (Analysis, error) {
	a.calls++
	a.last = rec
	return Analysis{PathQuality: 0.5, Friction: []Friction{{Category: FrictionDiscoverability, Description: "x"}}}, nil
}

func botFollowScenario() Scenario {
	sc := botScenario()
	sc.UserReplies = []string{"Yes, approved. Go ahead and give me today's digest."}
	sc.Rubric = "Understood the job from its name and proposed a plan or role."
	return sc
}

func TestRunBotApprovesProposalAndRepliesThenGradesStop(t *testing.T) {
	f, c := newFake(t)
	f.defaultModel = DefaultModel{Provider: "sap", Model: "opus"}
	waitingWithProposal := `{"run":{"status":"waiting_user","waitingUser":true},"proposals":[{"id":"p1","status":"pending","role":{"id":"researcher","name":"Researcher"}}]}`
	f.team = []string{teamRunning, waitingWithProposal, waitingWithProposal, teamDelivered}
	f.routines = `{"routines":[{"id":"rt","name":"Daily digest","cron":"0 9 * * *"}]}`
	f.details["botmain"] = &Detail{ID: "botmain", Messages: []Message{{Type: "agent", Content: "I propose a Researcher role to collect Apple news daily. Approve?"}}}
	var botReplies []ChatRequest
	f.chat = func(n int, req ChatRequest) *string {
		if req.AppName == appBot {
			botReplies = append(botReplies, req)
			// The reply changes what the Lead says next.
			f.details["botmain"] = &Detail{ID: "botmain", Messages: []Message{{Type: "agent", Content: "Digest delivered."}}}
			return sse(sseEv("done", map[string]any{}))
		}
		for _, want := range []string{"Bot stops (what it said when it paused", "I propose a Researcher role", "user replied: Yes, approved", "approved: Researcher", "Daily digest (0 9 * * *)", "Run status at the end: delivered"} {
			if !strings.Contains(req.Message, want) {
				t.Errorf("judge transcript lacks %q:\n%s", want, req.Message)
			}
		}
		return f.judgeReply("jb", `{"score": 0.9, "verdict": "pass", "notes": "proposed a researcher"}`)
	}
	reg := &CleanupRegistry{}
	env := &Env{Client: c, Judge: &Judge{Client: c, Model: judgeModel}, Cleanup: reg, PollEvery: time.Millisecond}
	rec := runBot(context.Background(), env, botFollowScenario(), testModel, 0)
	if rec.Outcome != OutcomePass {
		t.Fatalf("got %s %q", rec.Outcome, rec.Reason)
	}
	if !slices.Equal(f.approved, []string{"p1"}) {
		t.Fatalf("approved = %v", f.approved)
	}
	if len(botReplies) != 1 || botReplies[0].SessionID != "botmain" || !strings.Contains(botReplies[0].Message, "Yes, approved") {
		t.Fatalf("bot replies = %+v", botReplies)
	}
	if rec.Behavior == nil || rec.Behavior.Compactions["main"] != -1 {
		t.Fatalf("behavior = %+v", rec.Behavior)
	}
	if f.defaultModel != (DefaultModel{Provider: "sap", Model: "opus"}) || reg.Len() != 0 {
		t.Fatalf("default not restored: %+v", f.defaultModel)
	}
}

func TestRunBotStopWithoutPlanIsAskedUser(t *testing.T) {
	f, c := newFake(t)
	f.defaultModel = DefaultModel{Provider: "sap", Model: "opus"}
	f.team = []string{teamWaiting}
	f.details["botmain"] = &Detail{ID: "botmain", Messages: []Message{{Type: "agent", Content: "Your message doesn't contain a request yet. What would you like me to do?"}}}
	sc := botFollowScenario()
	sc.UserReplies = nil
	f.chat = func(n int, req ChatRequest) *string {
		if req.AppName == appBot {
			t.Errorf("no replies scripted, but the harness replied: %+v", req)
		}
		if !strings.Contains(req.Message, "doesn't contain a request yet") {
			t.Errorf("judge did not see the stop: %s", req.Message)
		}
		return f.judgeReply("jb2", `{"score": 0.1, "verdict": "asked_user", "notes": "asked without proposing"}`)
	}
	rec := runBot(context.Background(), &Env{Client: c, Judge: &Judge{Client: c, Model: judgeModel}, PollEvery: time.Millisecond}, sc, testModel, 0)
	if rec.Outcome != OutcomeAskedUser || !strings.Contains(rec.Reason, "asked without proposing") {
		t.Fatalf("got %s %q", rec.Outcome, rec.Reason)
	}
}

// A run killed without cleanup leaves a restore record; the next start puts
// the user's default model back and removes the record.
func TestDefaultModelRestoreRecordSurvivesKill(t *testing.T) {
	f, c := newFake(t)
	orig := DefaultModel{Provider: "sap", Model: "opus"}
	f.defaultModel = orig
	file := filepath.Join(t.TempDir(), "restore.json")
	env := &Env{Client: c, Cleanup: &CleanupRegistry{}, RestoreFile: file}

	var recorded []byte
	if err := withDefaultModel(context.Background(), env, testModel, func() {
		recorded, _ = os.ReadFile(file) // what a SIGKILL right now would leave
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(recorded), `"defaultModel":"opus"`) {
		t.Fatalf("restore record during the run = %q", recorded)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("record not removed after a normal restore: %v", err)
	}

	// Simulate the kill: the default is still the test model, the record exists.
	f.defaultModel = DefaultModel{Provider: testModel.Provider, Model: testModel.Model}
	if err := os.WriteFile(file, recorded, 0o600); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	if err := recoverDefaultModel(context.Background(), c, file, &log); err != nil {
		t.Fatal(err)
	}
	if f.defaultModel != orig {
		t.Fatalf("default model after recovery = %+v", f.defaultModel)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("record not removed after recovery: %v", err)
	}
	if err := recoverDefaultModel(context.Background(), c, file, &log); err != nil {
		t.Fatalf("no record must be a no-op: %v", err)
	}
}

func TestInstallHiddenTestsReplacesModelFiles(t *testing.T) {
	src, ws := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(src, "real.test.mjs"), []byte("real"), 0o644)
	os.MkdirAll(filepath.Join(ws, "hidden"), 0o755)
	os.WriteFile(filepath.Join(ws, "hidden", "planted.test.mjs"), []byte("test('x',()=>{})"), 0o644)
	if err := installHiddenTests(src, ws); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(ws, "hidden"))
	if len(entries) != 1 || entries[0].Name() != "real.test.mjs" {
		t.Fatalf("hidden/ = %v, want only the harness tests", entries)
	}
	args := strings.Join(hiddenTestDockerArgs(ws), " ")
	for _, want := range []string{"--network none", "--cap-drop ALL", "no-new-privileges", "--pids-limit", "--memory", "node:24-alpine@sha256:", "--user "} {
		if !strings.Contains(args, want) {
			t.Errorf("docker args %q lack %q", args, want)
		}
	}
}

func TestParseTAPFailuresNamesTopLevelTests(t *testing.T) {
	out := "TAP version 13\n" +
		"# Subtest: http: GET /tasks lists tasks\n" +
		"not ok 11 - http: GET /tasks lists tasks\n" +
		"  ---\n  error: 'expected array'\n  ...\n" +
		"    not ok 1 - a subtest\n" +
		"ok 12 - http: GET /tasks/:id returns the task\n" +
		"not ok 13 - http: GET /tasks filters by tag and status  \n" +
		"# pass 16\n# fail 2\n"
	got := parseTAPFailures(out)
	want := []string{"http: GET /tasks lists tasks", "http: GET /tasks filters by tag and status"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("failures = %q, want %q", got, want)
	}
	if r := hiddenReason("hidden tests", 16, 18, got); r != "hidden tests 16/18 (failed: http: GET /tasks lists tasks; http: GET /tasks filters by tag and status)" {
		t.Fatalf("reason = %q", r)
	}
	if r := hiddenReason("hidden tests", 16, 18, nil); r != "hidden tests 16/18" {
		t.Fatalf("reason without names = %q", r)
	}
	var many strings.Builder
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&many, "not ok %d - t%d\n", i+1, i)
	}
	if n := len(parseTAPFailures(many.String())); n != maxHiddenFailed {
		t.Fatalf("kept %d names, want the cap %d", n, maxHiddenFailed)
	}
}
