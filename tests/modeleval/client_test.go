package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientRefusesNonLoopback(t *testing.T) {
	for _, base := range []string{"http://10.0.0.5:9393", "https://astonish.example.com", "http://192.168.1.2:9494"} {
		if _, err := NewClient(base); err != errNonLoopback {
			t.Fatalf("%s: err = %v, want errNonLoopback", base, err)
		}
	}
	for _, base := range []string{"http://localhost:9393", "http://127.0.0.1:9393/", "http://[::1]:9393"} {
		if _, err := NewClient(base); err != nil {
			t.Fatalf("%s: %v", base, err)
		}
	}
}

// sseServer streams the given raw SSE body for POST /api/studio/chat.
func sseServer(t *testing.T, body string, gotReq *ChatRequest) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/studio/chat" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if gotReq != nil {
			_ = json.NewDecoder(r.Body).Decode(gotReq)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, body)
	}))
}

func TestSSEParsesMultilineAndDone(t *testing.T) {
	body := ": keepalive\n\n" +
		"event: session\ndata: {\"sessionId\":\"s1\",\"isNew\":true}\n\n" +
		"event: text\ndata: {\"text\":\n" + "data: \"hel\\nlo\"}\n\n" +
		"event: tool_call\ndata: {\"name\":\"read_file\",\"args\":{\"path\":\"a.go\"}}\n\n" +
		"event: usage\ndata: {\"input_tokens\":100,\"output_tokens\":20}\n\n" +
		"event: compaction\ndata: {\"before_tokens\":9000,\"after_tokens\":3000}\n\n" +
		"event: done\ndata: {\"done\":true}\n\n" +
		"event: text\ndata: {\"text\":\"after done\"}\n\n"
	var req ChatRequest
	srv := sseServer(t, body, &req)
	defer srv.Close()
	c, err := NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	res, err := c.Chat(context.Background(), ChatRequest{Message: "hi", Provider: "thalamus", Model: "qwen", AutoApprove: true}, func(e Event) { seen = append(seen, e.Type) })
	if err != nil {
		t.Fatal(err)
	}
	if req.Provider != "thalamus" || req.Model != "qwen" || !req.AutoApprove {
		t.Fatalf("request not pinned: %+v", req)
	}
	if res.SessionID != "s1" || !res.Done || res.Blocked {
		t.Fatalf("result = %+v", res)
	}
	if strings.Join(seen, ",") != "session,text,tool_call,usage,compaction,done" {
		t.Fatalf("events = %v", seen)
	}
	if got := res.Events[1].Data["text"]; got != "hel\nlo" {
		t.Fatalf("multiline text = %q", got)
	}
}

func TestSSEBlockedOnApproval(t *testing.T) {
	body := "event: session\ndata: {\"sessionId\":\"s2\"}\n\n" +
		"event: approval\ndata: {\"tool\":\"shell_command\"}\n\n" +
		"event: done\ndata: {\"done\":true}\n\n"
	srv := sseServer(t, body, nil)
	defer srv.Close()
	c, _ := NewClient(srv.URL)
	res, err := c.Chat(context.Background(), ChatRequest{Message: "x"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Blocked || !res.Done {
		t.Fatalf("result = %+v", res)
	}
}

func TestClientTraceAndProcessRoutes(t *testing.T) {
	type hit struct{ method, path, query, body string }
	var hits []hit
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		hits = append(hits, hit{r.Method, r.URL.Path, r.URL.RawQuery, string(raw)})
		switch {
		case r.URL.Path == "/api/studio/sessions/s1/trace":
			fmt.Fprint(w, `{"session_id":"s1","events":[{"type":"tool_call","timestamp":"2026-01-01T10:00:00Z","tool_name":"read_file","tool_call_id":"c1","args":{"path":"a"}},{"type":"tool_result","timestamp":"2026-01-01T10:00:01Z","tool_name":"read_file","tool_call_id":"c1","success":true,"result":{"unchanged":true}}]}`)
		case r.URL.Path == "/api/studio/sessions/s1/status":
			fmt.Fprint(w, `{"running":true}`)
		case r.URL.Path == "/api/code/sessions" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"session":{"id":"cs1","status":"starting"}}`)
		case r.URL.Path == "/api/code/sessions/cs1/process" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusAccepted)
		case r.URL.Path == "/api/code/sessions/cs1/process" && r.Method == http.MethodGet:
			fmt.Fprint(w, `{"run":{"id":"r1","status":"waiting_user","waitingUser":true,"gates":[{"id":"g1","status":"pending"},{"id":"g0","status":"approved"}],"roles":{"developer":{"sessionId":"rs1","sessions":{"w":"rs2"},"usage":{"inputTokens":10,"outputTokens":2}}},"handoffs":[{"id":"h1","role":"developer","status":"done","startedAt":"2026-01-01T10:00:00Z","endedAt":"2026-01-01T10:05:00Z","report":{"summary":"x"}}]}}`)
		case strings.HasPrefix(r.URL.Path, "/api/code/sessions/cs1/process/"):
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/api/code/sessions/cs1/files":
			fmt.Fprint(w, `{"entries":[{"name":"src","type":"dir"},{"name":"package.json"}]}`)
		case r.URL.Path == "/api/studio/bots/b1/team/proposals/p1/approve":
			fmt.Fprint(w, `{}`)
		case r.URL.Path == "/api/studio/bots/b1/routines":
			fmt.Fprint(w, `{"routines":[{"id":"rt1","name":"Weekly digest","cron":"0 9 * * 1"}]}`)
		case r.URL.Path == "/api/studio/chat":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: done\ndata: {\"done\":true}\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, _ := NewClient(srv.URL)
	ctx := context.Background()

	evs, err := c.Trace(ctx, "s1")
	if err != nil || len(evs) != 2 || evs[1].ToolCallID != "c1" || evs[1].Success == nil || !*evs[1].Success {
		t.Fatalf("trace = %+v %v", evs, err)
	}
	if !strings.Contains(hits[0].query, "recursive=true") {
		t.Fatalf("trace query = %q", hits[0].query)
	}
	if run, err := c.SessionRunning(ctx, "s1"); err != nil || !run {
		t.Fatalf("running = %v %v", run, err)
	}
	cs, err := c.CreateCodeSession(ctx, "t")
	if err != nil || cs.ID != "cs1" {
		t.Fatalf("create = %+v %v", cs, err)
	}
	if err := c.StartProcess(ctx, "cs1", "build it", "software-dev"); err != nil {
		t.Fatal(err)
	}
	pv, err := c.GetProcess(ctx, "cs1")
	if err != nil || pv.Run == nil {
		t.Fatalf("process = %+v %v", pv, err)
	}
	if ids := pv.Run.PendingGateIDs(); len(ids) != 1 || ids[0] != "g1" {
		t.Fatalf("pending gates = %v", ids)
	}
	dev := pv.Run.Roles["developer"]
	if dev.SessionID != "rs1" || len(dev.Sessions) != 1 || dev.Sessions[0] != "rs2" || dev.Usage.InputTokens != 10 {
		t.Fatalf("role = %+v", dev)
	}
	if h := pv.Run.Handoffs[0]; h.StartedAt == nil || h.EndedAt.Sub(*h.StartedAt).Minutes() != 5 {
		t.Fatalf("handoff = %+v", h)
	}
	if err := c.DecideGate(ctx, "cs1", "g1", "approve"); err != nil {
		t.Fatal(err)
	}
	if err := c.ProcessInput(ctx, "cs1", "yes"); err != nil {
		t.Fatal(err)
	}
	files, err := c.CodeFiles(ctx, "cs1", "")
	if err != nil || len(files) != 2 || !files[0].IsDir {
		t.Fatalf("files = %+v %v", files, err)
	}
	if err := c.ApproveProposal(ctx, "b1", "p1"); err != nil {
		t.Fatal(err)
	}
	rts, err := c.BotRoutines(ctx, "b1")
	if err != nil || len(rts) != 1 || rts[0].Cron != "0 9 * * 1" {
		t.Fatalf("routines = %+v %v", rts, err)
	}
	if _, err := c.BotReply(ctx, "bs1", "go ahead"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Chat(ctx, ChatRequest{Message: "m", SystemContext: "Hint for this task: x"}, nil); err != nil {
		t.Fatal(err)
	}

	find := func(method, path string) hit {
		for _, h := range hits {
			if h.method == method && h.path == path {
				return h
			}
		}
		t.Fatalf("no %s %s in %+v", method, path, hits)
		return hit{}
	}
	if b := find(http.MethodPost, "/api/code/sessions/cs1/process").body; !strings.Contains(b, `"request":"build it"`) || !strings.Contains(b, `"packId":"software-dev"`) {
		t.Fatalf("start body = %s", b)
	}
	if b := find(http.MethodPost, "/api/code/sessions/cs1/process/gates/g1").body; !strings.Contains(b, `"decision":"approve"`) {
		t.Fatalf("gate body = %s", b)
	}
	if b := find(http.MethodPost, "/api/code/sessions/cs1/process/input").body; !strings.Contains(b, `"text":"yes"`) {
		t.Fatalf("input body = %s", b)
	}
	find(http.MethodPost, "/api/studio/bots/b1/team/proposals/p1/approve")
	var chats []string
	for _, h := range hits {
		if h.path == "/api/studio/chat" {
			chats = append(chats, h.body)
		}
	}
	if len(chats) != 2 || !strings.Contains(chats[0], `"appName":"astonish_bot"`) || !strings.Contains(chats[0], `"sessionId":"bs1"`) {
		t.Fatalf("bot reply body = %v", chats)
	}
	if !strings.Contains(chats[1], `"systemContext":"Hint for this task: x"`) {
		t.Fatalf("system context body = %s", chats[1])
	}
}

func TestClientDefaultModelRoundTrip(t *testing.T) {
	cur := DefaultModel{Provider: "sap_ai_core_sci", Model: "opus"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/user-settings/default-model" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPatch {
			_ = json.NewDecoder(r.Body).Decode(&cur)
		}
		_ = json.NewEncoder(w).Encode(cur)
	}))
	defer srv.Close()
	c, _ := NewClient(srv.URL)
	ctx := context.Background()
	got, err := c.GetDefaultModel(ctx)
	if err != nil || got != cur {
		t.Fatalf("get = %+v %v", got, err)
	}
	if err := c.SetDefaultModel(ctx, "thalamus", "qwen-3.8-27b"); err != nil {
		t.Fatal(err)
	}
	got, _ = c.GetDefaultModel(ctx)
	if got.Provider != "thalamus" || got.Model != "qwen-3.8-27b" {
		t.Fatalf("after set = %+v", got)
	}
}
