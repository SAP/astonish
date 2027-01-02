package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/desktop/sessionhost"
	adkmodel "google.golang.org/adk/model"
	adksession "google.golang.org/adk/session"
	"google.golang.org/genai"
)

// TestDesktopHistorySpansCompaction: after compaction the restored history
// shows every turn in order (each plan where it was announced), not only the
// compacted window with all plans stacked on top, and hides the synthetic
// summary.
func TestDesktopHistorySpansCompaction(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx := context.Background()
	store := desktopTestStore(t)
	dir := desktopSessionsTestRepo(t)
	uid := codeUserIDForDir(dir)
	resp, err := store.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: uid})
	if err != nil {
		t.Fatal(err)
	}
	id := resp.Session.ID()
	sess := resp.Session
	n := 0
	add := func(role, text string) *adksession.Event {
		n++
		ev := &adksession.Event{ID: "ev-" + strings.Repeat("x", n), Author: role, Timestamp: time.Now()}
		ev.LLMResponse.Content = genai.NewContentFromText(text, genai.Role(role))
		if role == "user" {
			ev.Content = ev.LLMResponse.Content
		}
		if err := store.AppendEvent(ctx, sess, ev); err != nil {
			t.Fatal(err)
		}
		return ev
	}
	plan := func(goal string) {
		n++
		call := &adksession.Event{ID: "ev-" + strings.Repeat("x", n), Author: "model", Timestamp: time.Now()}
		call.LLMResponse.Content = &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "call-" + goal, Name: "announce_plan", Args: map[string]any{
			"goal": goal, "steps": []any{map[string]any{"name": "s1", "description": "step"}},
		}}}}}
		if err := store.AppendEvent(ctx, sess, call); err != nil {
			t.Fatal(err)
		}
		n++
		res := &adksession.Event{ID: "ev-" + strings.Repeat("x", n), Author: "model", Timestamp: time.Now()}
		res.LLMResponse.Content = &genai.Content{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "call-" + goal, Name: "announce_plan", Response: map[string]any{"status": "announced"}}}}}
		if err := store.AppendEvent(ctx, sess, res); err != nil {
			t.Fatal(err)
		}
	}
	add("user", "first request")
	plan("Plan A")
	add("model", "did A")
	add("user", "second request")
	plan("Plan B")
	add("model", "did B")
	tail := add("user", "latest question")

	// Compact: the active session keeps a summary plus the retained tail.
	summary := &adksession.Event{ID: "summary-1", Author: "user", Timestamp: time.Now()}
	summary.LLMResponse.Content = genai.NewContentFromText("[Context Summary — 9 earlier messages compacted]\n\nwork so far", "user")
	if _, err := store.ArchiveAndReplaceEvents(codeAppName, uid, id, []*adksession.Event{summary, tail}); err != nil {
		t.Fatal(err)
	}
	if chain := store.AncestorChain(store.LatestDescendant(id)); len(chain) < 2 {
		t.Fatalf("no compaction chain: %v", chain)
	}

	raw, err := NewDesktopSessionStore().History(ctx, dir, id)
	if err != nil {
		t.Fatal(err)
	}
	var msgs []map[string]any
	if err := json.Unmarshal(raw, &msgs); err != nil {
		t.Fatal(err)
	}
	var seq []string
	for _, m := range msgs {
		switch m["type"] {
		case "plan":
			seq = append(seq, "plan:"+m["goal"].(string))
		case "user", "agent":
			c, _ := m["content"].(string)
			if strings.Contains(c, "Context Summary") {
				t.Fatalf("summary shown: %q", c)
			}
			seq = append(seq, c)
		}
	}
	got := strings.Join(seq, " | ")
	want := "first request | plan:Plan A | did A | second request | plan:Plan B | did B | latest question"
	if got != want {
		t.Fatalf("history =\n  %s\nwant\n  %s", got, want)
	}
}

func TestDesktopAttachmentsDecode(t *testing.T) {
	got, err := desktopAttachments([]sessionhost.Attachment{{MimeType: "image/png", Data: "aGVsbG8="}})
	if err != nil || len(got) != 1 || string(got[0].Data) != "hello" || got[0].Filename != "image-1" || got[0].MimeType != "image/png" {
		t.Fatalf("decoded = %+v %v", got, err)
	}
	if _, err := desktopAttachments([]sessionhost.Attachment{{MimeType: "image/png", Data: "%%%"}}); err == nil {
		t.Fatal("invalid base64 accepted")
	}
}

// The TUI's ANSI approval box (an awaiting_approval text event) is hidden in
// the app's restored transcript, as the TUI's own resume hides it.
func TestDesktopHistoryHidesApprovalPromptBox(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx := context.Background()
	store := desktopTestStore(t)
	dir := desktopSessionsTestRepo(t)
	uid := codeUserIDForDir(dir)
	resp, err := store.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: uid})
	if err != nil {
		t.Fatal(err)
	}
	box := "\x1b[38;5;63m╭──────╮\x1b[m\n│ 🛠  shell_command │\n╰──────╯"
	evs := []*adksession.Event{
		{ID: "u1", Author: "user", LLMResponse: adkmodel.LLMResponse{Content: genai.NewContentFromText("run it", "user")}},
		{ID: "box", Author: "astonish_code", LLMResponse: adkmodel.LLMResponse{Content: genai.NewContentFromText(box, "model")},
			Actions: adksession.EventActions{StateDelta: map[string]any{"awaiting_approval": true, "approval_tool": "shell_command"}}},
		{ID: "a1", Author: "model", LLMResponse: adkmodel.LLMResponse{Content: genai.NewContentFromText("done", "model")}},
	}
	for _, ev := range evs {
		ev.Timestamp = time.Now()
		if err := store.AppendEvent(ctx, resp.Session, ev); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := NewDesktopSessionStore().History(ctx, dir, resp.Session.ID())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "shell_command │") || strings.Contains(string(raw), `\u001b[`) {
		t.Fatalf("approval box shown: %s", raw)
	}
	if !strings.Contains(string(raw), "run it") || !strings.Contains(string(raw), "done") {
		t.Fatalf("turn text lost: %s", raw)
	}
}

func TestApprovalBoxFilterDropsTerminalBox(t *testing.T) {
	skip := newApprovalBoxFilter()
	box := map[string]any{"text": "\x1b[38;5;63m╭──╮\x1b[m"}
	if skip("text", box) {
		t.Fatal("ANSI text without an approval was dropped")
	}
	if skip("approval", map[string]any{"tool": "shell_command"}) {
		t.Fatal("approval event dropped")
	}
	if !skip("text", box) {
		t.Fatal("approval box text forwarded")
	}
	if skip("text", map[string]any{"text": "normal answer"}) {
		t.Fatal("prose dropped")
	}
	if skip("auto_approved", nil) || !skip("text", box) {
		t.Fatal("auto-approved box not dropped")
	}
}

// A folder approval the app's history serves (the path a reopened session
// takes): the prompt event comes back as an approval message with its
// options and paths, and its prose is not shown.
func TestDesktopHistoryKeepsApprovalRequest(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx := context.Background()
	store := desktopTestStore(t)
	dir := desktopSessionsTestRepo(t)
	uid := codeUserIDForDir(dir)
	resp, err := store.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: uid})
	if err != nil {
		t.Fatal(err)
	}
	options := []string{"Allow once", "Always allow this folder", "Always allow any folder for this session", "Deny"}
	evs := []*adksession.Event{
		{ID: "u1", Author: "user", LLMResponse: adkmodel.LLMResponse{Content: genai.NewContentFromText("read the handoff", "user")}},
		{ID: "c1", Author: "chat", LLMResponse: adkmodel.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "t1", Name: "read_file", Args: map[string]any{"path": "/x/a.md"}}}}}}},
		{ID: "p1", Author: "astonish_code", LLMResponse: adkmodel.LLMResponse{Content: genai.NewContentFromText("`read_file` wants to access files outside the project directory:\n  • /x/a.md\n", "model")},
			Actions: adksession.EventActions{StateDelta: map[string]any{"awaiting_approval": true, "approval_tool": "read_file", "approval_kind": "folder", "approval_options": options, "approval_paths": []string{"/x/a.md"}}}},
	}
	for _, ev := range evs {
		ev.Timestamp = time.Now()
		if err := store.AppendEvent(ctx, resp.Session, ev); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := NewDesktopSessionStore().History(ctx, dir, resp.Session.ID())
	if err != nil {
		t.Fatal(err)
	}
	var msgs []map[string]any
	if err := json.Unmarshal(raw, &msgs); err != nil {
		t.Fatal(err)
	}
	last := msgs[len(msgs)-1]
	if last["type"] != "approval" || last["toolName"] != "read_file" || last["approvalKind"] != "folder" {
		t.Fatalf("last message = %v (all %s)", last, raw)
	}
	if opts, _ := last["approvalOptions"].([]any); len(opts) != 4 {
		t.Fatalf("options = %v", last["approvalOptions"])
	}
	for _, m := range msgs {
		if m["type"] == "agent" && strings.Contains(fmt.Sprint(m["content"]), "wants to access files") {
			t.Fatalf("prompt prose shown as agent text: %s", raw)
		}
	}
}

// The engine's store reads a session a child process keeps writing: History
// must show the events appended after the engine first read it, not the
// copy cached then (a finished session went back to an old approval card).
func TestDesktopHistoryReadsEventsWrittenByAnotherProcess(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ctx := context.Background()
	writer := desktopTestStore(t) // the session child's own store
	dir := desktopSessionsTestRepo(t)
	uid := codeUserIDForDir(dir)
	resp, err := writer.Create(ctx, &adksession.CreateRequest{AppName: codeAppName, UserID: uid})
	if err != nil {
		t.Fatal(err)
	}
	add := func(id, role, text string) {
		t.Helper()
		ev := &adksession.Event{ID: id, Author: role, Timestamp: time.Now(), LLMResponse: adkmodel.LLMResponse{Content: genai.NewContentFromText(text, genai.Role(role))}}
		if err := writer.AppendEvent(ctx, resp.Session, ev); err != nil {
			t.Fatal(err)
		}
	}
	add("u1", "user", "first question")
	add("a1", "model", "first answer")
	engine := NewDesktopSessionStore()
	if raw, err := engine.History(ctx, dir, resp.Session.ID()); err != nil || !strings.Contains(string(raw), "first answer") {
		t.Fatalf("first history = %s %v", raw, err)
	}
	add("u2", "user", "second question")
	add("a2", "model", "the pull request is open")
	raw, err := engine.History(ctx, dir, resp.Session.ID())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "the pull request is open") {
		t.Fatalf("history is stale: %s", raw)
	}
}
