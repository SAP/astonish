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
	if !strings.Contains(out.String(), "Employee · Researcher working 3m · 1 open · 1 waiting for you") {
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
