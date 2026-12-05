package tui

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

func TestBotApprovalFriendlyDescription(t *testing.T) {
	tests := []struct {
		name, tool, args string
		want             []string
		absent           []string
	}{
		{"skill", "skill_lookup", `{"name":"docker"}`, []string{"Load skill docker", "Name: docker"}, []string{`"tool"`, `"arguments"`}},
		{"resize", "browser_resize", `{"width":1280,"height":720}`, []string{"Resize browser to 1280 × 720", "Width: 1280", "Height: 720"}, []string{`"width"`}},
		{"generic", "send_email", `{"subject":"Hello","to":"reader@example.com","options":{"dry_run":true}}`, []string{"Run send email", "Subject: Hello", "To: reader@example.com", "Options · Dry run: true"}, []string{`"subject"`}},
		{"malformed", "skill_lookup", `{broken SECRET_HIDDEN`, []string{"Load skill", "Saved action parameters could not be read."}, []string{"SECRET_HIDDEN", "{broken"}},
		{"empty", "", `{}`, []string{"Review saved action", "No action parameters were provided."}, nil},
		{"invalid resize", "browser_resize", `{"width":-1,"height":"720"}`, []string{"Resize browser"}, []string{"Resize browser to"}},
		{"encoded redaction", "custom_tool", `"{\"name\":\"Public\",\"access_token\":\"hidden-token\",\"nested\":{\"password\":\"hidden-password\",\"value\":\"SECRET_VALUE\"}}"`, []string{"Run custom tool", "Name: Public", "[redacted]"}, []string{"hidden-token", "hidden-password", "SECRET_VALUE", "Access token", "Password"}},
		{"array invalid", "custom_tool", `[]`, []string{"Saved action parameters could not be read."}, nil},
	}
	for _, tt := range tests {
		for _, status := range []store.ApprovalStatus{store.ApprovalPending, store.ApprovalConsumed} {
			t.Run(tt.name+"/"+string(status), func(t *testing.T) {
				m := newModel(context.Background(), Config{Backend: &testBotBackend{}})
				m.width = 160
				m.bots = botsState{open: true, approvals: true, decisions: []store.BotApproval{{Status: status, ActionDigest: "exact-digest", Version: 7, Action: execution.ActionDescriptor{Tool: tt.tool, Arguments: json.RawMessage(tt.args)}}}}
				got := m.renderBotsOverlay()
				for _, want := range append(tt.want, "["+string(status)+"]", "exact-digest", "Version: 7") {
					if !strings.Contains(got, want) {
						t.Errorf("missing %q in %s", want, got)
					}
				}
				for _, absent := range tt.absent {
					if strings.Contains(got, absent) {
						t.Errorf("unexpected %q in %s", absent, got)
					}
				}
			})
		}
	}
}

func TestBotApprovalFriendlyDescriptionBoundsAndRedaction(t *testing.T) {
	bounded := renderBotActionDescription(execution.ActionDescriptor{Arguments: json.RawMessage(`{"long_text":"` + strings.Repeat("x", 300) + `"}`)})
	if !strings.Contains(bounded, strings.Repeat("x", 240)+"…") || strings.Contains(bounded, strings.Repeat("x", 241)) {
		t.Fatal("parameter text was not bounded")
	}
	redacted := renderBotActionDescription(execution.ActionDescriptor{Recipient: "SECRET_RECIPIENT", TargetSnapshot: json.RawMessage(`{"private_key":"hidden-key","public":"shown"}`)})
	if !strings.Contains(redacted, "[redacted]") || !strings.Contains(redacted, "Target snapshot · Public: shown") || strings.Contains(redacted, "hidden-key") {
		t.Fatal("public descriptor fields were not safely projected")
	}
	m := newModel(context.Background(), Config{Backend: &testBotBackend{}})
	m.width = 400
	args := map[string]any{"long_text": strings.Repeat("x", 300), "credential": "hidden-credential", "nested": map[string]any{"authorization": "hidden-auth", "public": "shown"}}
	for _, key := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"} {
		args[key] = key
	}
	raw, _ := json.Marshal(args)
	m.bots = botsState{approvals: true, decisions: []store.BotApproval{{Action: execution.ActionDescriptor{Tool: "custom_tool", Arguments: raw, Recipient: "SECRET_RECIPIENT", TargetSnapshot: json.RawMessage(`{"private_key":"hidden-key"}`)}}}}
	got := m.renderBotsOverlay()
	for _, absent := range []string{strings.Repeat("x", 241), "hidden-credential", "hidden-auth", "SECRET_RECIPIENT", "hidden-key", `"arguments"`} {
		if strings.Contains(got, absent) {
			t.Errorf("unexpected %q", absent)
		}
	}
	if !strings.Contains(got, "More parameters omitted.") {
		t.Errorf("missing bounded rows notice: %s", got)
	}
}
