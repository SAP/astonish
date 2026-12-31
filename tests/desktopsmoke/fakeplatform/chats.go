package main

// Fake Studio chats for the desktop chat smoke (P4c): a list, histories, and
// turns run by a runner that is detached from the request, like the real
// platform. The SSE stream of a turn is only a viewer: a client that goes
// away does not stop the turn, and /stream replays it.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

type sseEvent struct {
	name string
	data map[string]any
}

type runner struct {
	events []sseEvent
	done   bool
	cancel chan struct{}
	once   sync.Once
}

type chat struct {
	id        string
	title     string
	createdAt time.Time
	updatedAt time.Time
	messages  []map[string]any
	run       *runner
	// artifacts are the files the chat's turns wrote (session detail), and
	// files their contents by path (the artifacts routes, P5b).
	artifacts []map[string]any
	files     map[string]string
	// team the chat belongs to (P5b team switcher).
	team string
}

// defaultTeam is the token's team; fakeTeams are the teams the user is in.
const defaultTeam = "default"

var fakeTeams = []map[string]string{{"slug": "default", "name": "Default"}, {"slug": "research", "name": "Research"}}

// teamOf is the request's team: X-Astonish-Team, else the token's team.
func teamOf(r *http.Request) string {
	if t := r.Header.Get("X-Astonish-Team"); t != "" {
		return t
	}
	return defaultTeam
}

// isMemberTeam reports whether the fake user belongs to team.
func isMemberTeam(team string) bool {
	for _, t := range fakeTeams {
		if t["slug"] == team {
			return true
		}
	}
	return false
}

type chatStore struct {
	mu    sync.Mutex
	cond  *sync.Cond
	seq   int
	chats map[string]*chat
	order []string
	// onNet records the network denial of a "net" turn (models.go).
	onNet func(session string)
}

func newChatStore() *chatStore {
	cs := &chatStore{chats: map[string]*chat{}}
	cs.cond = sync.NewCond(&cs.mu)
	now := time.Now().UTC()
	cs.add(&chat{id: "s1", title: "Hello", team: defaultTeam, createdAt: now, updatedAt: now, messages: []map[string]any{
		{"type": "user", "content": "hello"},
		{"type": "agent", "content": "hi there"},
	}})
	cs.add(&chat{id: "s2", title: "World", team: defaultTeam, createdAt: now, updatedAt: now})
	cs.add(&chat{id: "t1", title: "Team chat", team: "research", createdAt: now, updatedAt: now})
	return cs
}

// add registers c. Callers hold mu (or own cs exclusively).
func (cs *chatStore) add(c *chat) {
	cs.chats[c.id] = c
	cs.order = append(cs.order, c.id)
}

func (cs *chatStore) list(team string) []map[string]any {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	out := make([]map[string]any, 0, len(cs.order))
	for _, id := range cs.order {
		c := cs.chats[id]
		if c.team != team {
			continue
		}
		out = append(out, map[string]any{
			"id": c.id, "title": c.title, "messageCount": len(c.messages),
			"createdAt": c.createdAt.Format(time.RFC3339), "updatedAt": c.updatedAt.Format(time.RFC3339),
		})
	}
	return out
}

func running(c *chat) bool { return c.run != nil && !c.run.done }

func (cs *chatStore) emit(r *runner, name string, data map[string]any) {
	cs.mu.Lock()
	r.events = append(r.events, sseEvent{name, data})
	cs.mu.Unlock()
	cs.cond.Broadcast()
}

// start begins a turn on chat id (” creates a chat) and returns its runner.
func (cs *chatStore) start(id, team, message string, tools bool) (*runner, string, bool) {
	cs.mu.Lock()
	isNew := id == ""
	var c *chat
	if isNew {
		cs.seq++
		title := message
		if len(title) > 40 {
			title = title[:40]
		}
		now := time.Now().UTC()
		c = &chat{id: fmt.Sprintf("c%d", cs.seq), title: title, team: team, createdAt: now, updatedAt: now}
		cs.add(c)
	} else if c = cs.chats[id]; c == nil || c.team != team {
		cs.mu.Unlock()
		return nil, "", false
	}
	if running(c) {
		c.run.once.Do(func() { close(c.run.cancel) })
	}
	c.messages = append(c.messages, map[string]any{"type": "user", "content": message})
	c.updatedAt = time.Now().UTC()
	r := &runner{cancel: make(chan struct{})}
	c.run = r
	cs.mu.Unlock()
	go cs.runTurn(c, r, message, isNew, tools)
	return r, c.id, true
}

func (cs *chatStore) runTurn(c *chat, r *runner, message string, isNew, tools bool) {
	cs.emit(r, "session", map[string]any{"sessionId": c.id, "isNew": isNew})
	var reply string
	text := func(s string) {
		reply += s
		cs.emit(r, "text", map[string]any{"text": s})
	}
	if message == "net" {
		// A turn whose sandbox was blocked from reaching a host (P5b).
		if cs.onNet != nil {
			cs.onNet(c.id)
		}
		cs.emit(r, "network_denial_hint", map[string]any{"denials": []map[string]any{netDenial()}, "sandbox_name": "sb1"})
		text("blocked example.com")
	} else if message == "report" {
		// A report turn (P5b): the agent writes a Markdown file and marks it
		// as the report, like the real chat runner.
		const path = "/tmp/report.md"
		cs.emit(r, "tool_call", map[string]any{"name": "write_file", "args": map[string]any{"path": path}})
		cs.emit(r, "tool_result", map[string]any{"name": "write_file", "result": map[string]any{"ok": true}})
		cs.mu.Lock()
		if c.files == nil {
			c.files = map[string]string{}
		}
		c.files[path] = "# Smoke report\nok\n"
		c.artifacts = []map[string]any{{"path": path, "fileName": "report.md", "fileType": "Markdown", "toolName": "write_file", "isReport": true, "reportTitle": "Smoke report"}}
		cs.mu.Unlock()
		cs.emit(r, "artifact", map[string]any{"path": path, "tool_name": "write_file"})
		cs.emit(r, "report_marker", map[string]any{"path": path, "title": "Smoke report"})
		text("Here is the report.\n```astonish-report\npath: " + path + "\ntitle: Smoke report\n```")
	} else if message == "tool" {
		// Like the platform's agent: an OAuth caller's tool call needs
		// chat:tools or tool:execute (AuthorizeAgentToolUse).
		cs.emit(r, "tool_call", map[string]any{"name": "write_file", "args": map[string]any{"path": "/tmp/report.md"}})
		result := map[string]any{"status": "ok", "path": "/tmp/report.md"}
		if !tools {
			result = map[string]any{"status": "authorization_denied", "error": `principal lacks required scope "tool:execute"`}
		}
		cs.emit(r, "tool_result", map[string]any{"name": "write_file", "result": result})
		if tools {
			text("wrote /tmp/report.md")
		} else {
			text("could not write the file")
		}
	} else if message == "wait" {
		text("waiting")
		select {
		case <-r.cancel:
			text(" [stopped]")
		case <-time.After(15 * time.Second):
		}
	} else {
		text("pong: ")
		select {
		case <-r.cancel:
			text(" [stopped]")
		case <-time.After(200 * time.Millisecond):
			text(message)
		}
	}
	cs.mu.Lock()
	c.messages = append(c.messages, map[string]any{"type": "agent", "content": reply})
	c.updatedAt = time.Now().UTC()
	r.events = append(r.events, sseEvent{"done", map[string]any{"done": true}})
	r.done = true
	cs.mu.Unlock()
	cs.cond.Broadcast()
}

// stop cancels the running turn of id; false when id is unknown.
func (cs *chatStore) stop(id string) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	c := cs.chats[id]
	if c == nil {
		return false
	}
	if running(c) {
		c.run.once.Do(func() { close(c.run.cancel) })
	}
	return true
}

// remove deletes id (stopping its turn); false when id is unknown.
func (cs *chatStore) remove(id string) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	c := cs.chats[id]
	if c == nil {
		return false
	}
	if running(c) {
		c.run.once.Do(func() { close(c.run.cancel) })
	}
	delete(cs.chats, id)
	for i, o := range cs.order {
		if o == id {
			cs.order = append(cs.order[:i], cs.order[i+1:]...)
			break
		}
	}
	return true
}

// follow writes r's events as SSE (replaying what already happened) until
// the turn is done or the client goes away.
func (cs *chatStore) follow(w http.ResponseWriter, r *http.Request, run *runner) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	_ = rc.Flush()
	// Wake the waiter below when the client leaves.
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-r.Context().Done():
			cs.cond.Broadcast()
		case <-stopWatch:
		}
	}()
	sent := 0
	for {
		cs.mu.Lock()
		for sent >= len(run.events) && !run.done && r.Context().Err() == nil {
			cs.cond.Wait()
		}
		batch := append([]sseEvent(nil), run.events[sent:]...)
		done := run.done && sent+len(batch) >= len(run.events)
		cs.mu.Unlock()
		if r.Context().Err() != nil {
			return
		}
		for _, ev := range batch {
			data, _ := json.Marshal(ev.data)
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.name, data); err != nil {
				return
			}
			_ = rc.Flush()
		}
		sent += len(batch)
		if done {
			return
		}
	}
}

// registerChatRoutes adds the Studio chat routes; studio wraps each with the
// bearer check and request recording.
func registerChatRoutes(mux *http.ServeMux, cs *chatStore, studio func(http.HandlerFunc) http.HandlerFunc) {
	notFound := func(w http.ResponseWriter) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not found"})
	}
	mux.HandleFunc("GET /api/studio/sessions", studio(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, cs.list(teamOf(r)))
	}))
	mux.HandleFunc("GET /api/studio/sessions/{id}", studio(func(w http.ResponseWriter, r *http.Request) {
		cs.mu.Lock()
		c := cs.chats[r.PathValue("id")]
		if c != nil && c.team != teamOf(r) {
			c = nil
		}
		var body map[string]any
		if c != nil {
			body = map[string]any{"id": c.id, "title": c.title, "messages": append([]map[string]any{}, c.messages...)}
			if len(c.artifacts) > 0 {
				body["artifacts"] = append([]map[string]any{}, c.artifacts...)
			}
		}
		cs.mu.Unlock()
		if c == nil {
			notFound(w)
			return
		}
		writeJSON(w, http.StatusOK, body)
	}))
	mux.HandleFunc("DELETE /api/studio/sessions/{id}", studio(func(w http.ResponseWriter, r *http.Request) {
		if !cs.remove(r.PathValue("id")) {
			notFound(w)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{})
	}))
	mux.HandleFunc("GET /api/studio/sessions/{id}/status", studio(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		cs.mu.Lock()
		c := cs.chats[id]
		run := c != nil && running(c)
		cs.mu.Unlock()
		if c == nil {
			notFound(w)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"sessionId": id, "running": run})
	}))
	mux.HandleFunc("POST /api/studio/sessions/{id}/stop", studio(func(w http.ResponseWriter, r *http.Request) {
		if !cs.stop(r.PathValue("id")) {
			notFound(w)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"stopped": true})
	}))
	mux.HandleFunc("GET /api/studio/sessions/{id}/stream", studio(func(w http.ResponseWriter, r *http.Request) {
		cs.mu.Lock()
		c := cs.chats[r.PathValue("id")]
		var run *runner
		if c != nil && running(c) {
			run = c.run
		}
		cs.mu.Unlock()
		if run == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no active runner for session"})
			return
		}
		cs.follow(w, r, run)
	}))
}

// handleChatTurn serves a non-empty POST /api/studio/chat.
func (cs *chatStore) handleChatTurn(w http.ResponseWriter, r *http.Request, sessionID, message string, tools bool) {
	run, _, ok := cs.start(sessionID, teamOf(r), message, tools)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}
	cs.follow(w, r, run)
}
