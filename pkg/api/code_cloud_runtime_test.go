package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/execution"
	persistent "github.com/SAP/astonish/pkg/session"
)

func TestGraphPlanModeRequestValidation(t *testing.T) {
	cases := []struct {
		name string
		req  StudioChatRequest
		app  string
		want string
	}{
		{"off", StudioChatRequest{}, studioChatAppName, ""},
		{"cloud", StudioChatRequest{GraphPlanMode: true}, CodeCloudAppName, ""},
		{"exclusive", StudioChatRequest{GraphPlanMode: true, PlanMode: true}, CodeCloudAppName, "mutually exclusive"},
		{"studio app", StudioChatRequest{GraphPlanMode: true}, studioChatAppName, "requires the Code Cloud app"},
		{"plan decision", StudioChatRequest{GraphPlanMode: true, ApprovedPlanExecution: true}, CodeCloudAppName, "plan decisions"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateGraphPlanChatRequest(tc.req, tc.app)
			if tc.want == "" && err != nil {
				t.Fatalf("unexpected error %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCodeCloudRunnerSetsGraphPlanOverrides(t *testing.T) {
	r := newChatRunner("s", "u", CodeCloudAppName, true)
	defer r.Stop()
	r.InjectGraphPlanMode(true)
	r.InjectSessionContext(CodeCloudSystemContext("/root/workspace"))
	po := r.turnPromptOverrides("caller {ctx}", nil, false)
	if po == nil || !po.GraphPlanMode || po.PlanMode {
		t.Fatalf("overrides = %+v", po)
	}
	if !strings.Contains(po.SessionContext, agent.GraphPlanModeSystemContext) {
		t.Fatal("graph plan system context missing")
	}
	if !strings.Contains(po.SessionContext, "make_targets") || strings.Contains(po.SessionContext, "start-services") {
		t.Fatal("code cloud context missing")
	}
	if strings.Index(po.SessionContext, "caller") > strings.Index(po.SessionContext, "GRAPH-OPTIMIZED") {
		t.Fatal("caller context must come first")
	}

	plain := newChatRunner("s2", "u", studioChatAppName, true)
	defer plain.Stop()
	if po := plain.turnPromptOverrides("", nil, false); po != nil {
		t.Fatalf("ordinary turn gained overrides: %+v", po)
	}
	if po := plain.turnPromptOverrides("", nil, true); po == nil || !po.PlanMode || po.GraphPlanMode {
		t.Fatalf("plan mode overrides = %+v", po)
	}
}

func TestCodeCloudChatRequiresSandbox(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fs, err := persistent.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cm := GetChatManager()
	cm.mu.Lock()
	old := cm.components
	cm.components = &StudioChatComponents{SessionService: fs, ChatAgent: &agent.ChatAgent{}}
	cm.mu.Unlock()
	t.Cleanup(func() { cm.mu.Lock(); cm.components = old; cm.mu.Unlock() })

	send := func(body StudioChatRequest) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/studio/chat", bytes.NewReader(raw))
		ctx, err := execution.WithPrincipal(req.Context(), execution.Principal{
			Kind: execution.PrincipalKindLocal, Authentication: execution.AuthMethodLocalOS,
			Surface: execution.SurfaceStudio, Subject: studioChatUserID, Authenticated: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()
		StudioChatHandler(rec, req)
		return rec
	}
	if rec := send(StudioChatRequest{Message: "x", AppName: CodeCloudAppName, PlanMode: true, GraphPlanMode: true}); rec.Code != http.StatusBadRequest {
		t.Fatalf("exclusive modes = %d %s", rec.Code, rec.Body.String())
	}
	if rec := send(StudioChatRequest{Message: "x", GraphPlanMode: true}); rec.Code != http.StatusBadRequest {
		t.Fatalf("graph plan on studio app = %d %s", rec.Code, rec.Body.String())
	}
	rec := send(StudioChatRequest{Message: "x", AppName: CodeCloudAppName})
	if !strings.Contains(rec.Body.String(), codeCloudSandboxRequiredMessage) {
		t.Fatalf("cloud chat without sandbox = %d %s", rec.Code, rec.Body.String())
	}
}
