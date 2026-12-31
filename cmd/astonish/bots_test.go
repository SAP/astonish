package astonish

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/client"
)

func TestBotsListAndSend(t *testing.T) {
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/studio/bots":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "b1", "name": "Scout", "sessionId": "s1", "status": "active", "scope": "personal"},
			})
		case "/api/studio/bots/b1/team":
			_ = json.NewEncoder(w).Encode(map[string]any{"run": map[string]any{
				"status":   "running",
				"pack":     map[string]any{"roles": []map[string]any{{"id": "researcher", "name": "Researcher"}}},
				"handoffs": []map[string]any{{"id": "H1", "role": "researcher", "status": "running", "elapsedSeconds": 185}},
				"items":    []map[string]any{{"id": "TK1", "status": "active", "owner": "researcher", "title": "Scan"}, {"id": "Q1", "status": "blocked"}},
			}})
		case "/api/studio/chat":
			_ = json.NewDecoder(r.Body).Decode(&sent)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: text\ndata: {\"text\":\"On it.\"}\n\nevent: done\ndata: {}\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := client.NewWithConfig(srv.URL)

	var out bytes.Buffer
	if err := botsList(c, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Lead · Researcher working 3m · 1 open · 1 waiting for you") {
		t.Fatalf("list output: %s", out.String())
	}

	b, err := c.FindBot("scout")
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := botsSend(c, &out, b, "hello"); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != "On it." {
		t.Fatalf("send output: %q", out.String())
	}
	if sent["appName"] != client.BotAppName || sent["sessionId"] != "s1" || sent["message"] != "hello" {
		t.Fatalf("chat request: %v", sent)
	}
}

// TestBotsScopeHint: a sign-in without the bots scope gets the platform's
// 403 insufficient_scope; the commands print the re-login hint instead.
func TestBotsScopeHint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="bots"`)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"error":"insufficient_scope","scope":"bots"}`)
	}))
	defer srv.Close()
	c := client.NewWithConfig(srv.URL)
	want := "your sign-in does not include Bots; run 'astonish login' again"
	var out bytes.Buffer
	if err := botsScopeHint(botsList(c, &out)); err == nil || err.Error() != want {
		t.Fatalf("list: %v", err)
	}
	if err := botsScopeHint(botsTeam(c, &out, "scout")); err == nil || err.Error() != want {
		t.Fatalf("team: %v", err)
	}
	b := &client.Bot{ID: "b1", Name: "Scout", SessionID: "s1"}
	if err := botsScopeHint(botsSend(c, &out, b, "hi")); err == nil || err.Error() != want {
		t.Fatalf("send: %v", err)
	}
	if err := botsScopeHint(botsChatLoop(c, strings.NewReader("hi\n"), &out, b)); err == nil || err.Error() != want {
		t.Fatalf("chat loop: %v", err)
	}
	// Other errors are unchanged.
	if err := botsScopeHint(fmt.Errorf("server error (500): boom")); err == nil || err.Error() != "server error (500): boom" {
		t.Fatalf("other error: %v", err)
	}
	// An insufficient_scope refusal for another scope (chat) is not a Bots
	// hint, nor is one that names no scope.
	for _, body := range []string{`{"error":"insufficient_scope","scope":"chat"}`, `{"error":"insufficient_scope"}`} {
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, body)
		}))
		err := botsScopeHint(botsList(client.NewWithConfig(other.URL), &out))
		other.Close()
		if err == nil || err.Error() == want || !strings.Contains(err.Error(), "insufficient_scope") {
			t.Fatalf("%s: %v", body, err)
		}
	}
}
