package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"google.golang.org/adk/session"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/store"
)

func checklistItems() CodeChecklistArgs {
	return CodeChecklistArgs{Items: []CodeChecklistItem{
		{ID: "install-go", Title: "Install Go 1.26.1"},
		{ID: "build", Title: "Run make build-all", Detail: "make build-all"},
		{ID: "setup", Title: "Run astonish setup"},
	}}
}

func TestCodeChecklistSnapshotLifecycle(t *testing.T) {
	s, err := codeChecklistSnapshot(nil, checklistItems(), "sid", "astonish")
	if err != nil {
		t.Fatal(err)
	}
	if s.PlanID != "setup-checklist-sid" || s.Sequence != 1 || s.Goal != "Set up the environment — astonish" || s.Document.Lifecycle != agent.PlanLifecycleExecuting {
		t.Fatalf("first snapshot %+v", s)
	}
	for _, st := range s.Steps {
		if st.Status != "pending" {
			t.Fatalf("new item %s status %s", st.Name, st.Status)
		}
	}
	s2, err := codeChecklistSnapshot(&s, CodeChecklistArgs{Updates: []CodeChecklistUpdate{{ID: "install-go", Status: CodeChecklistRunning}}}, "sid", "astonish")
	if err != nil || s2.Sequence != 2 || s2.Steps[0].Status != "running" {
		t.Fatalf("running %+v %v", s2.Steps, err)
	}
	// Replacing items keeps known statuses and drops removed ones.
	s3, err := codeChecklistSnapshot(&s2, CodeChecklistArgs{Items: []CodeChecklistItem{{ID: "install-go", Title: "Install Go 1.26.1"}, {ID: "daemon", Title: "Start daemon on :9393"}}}, "sid", "")
	if err != nil || len(s3.Steps) != 2 || s3.Steps[0].Status != "running" || s3.Steps[1].Status != "pending" {
		t.Fatalf("replace %+v %v", s3.Steps, err)
	}
	s4, err := codeChecklistSnapshot(&s3, CodeChecklistArgs{Updates: []CodeChecklistUpdate{
		{ID: "install-go", Status: CodeChecklistDone, Note: "go1.26.1"},
		{ID: "daemon", Status: CodeChecklistSkipped, Note: "user starts it"},
	}}, "sid", "")
	if err != nil {
		t.Fatal(err)
	}
	if s4.Document.Lifecycle != agent.PlanLifecycleCompleted || s4.Steps[0].Evidence != "go1.26.1" || s4.Steps[1].Status != "complete" || s4.Steps[1].Evidence != "skipped: user starts it" {
		t.Fatalf("completed %+v %+v", s4.Document, s4.Steps)
	}
	s5, _ := codeChecklistSnapshot(&s4, CodeChecklistArgs{Updates: []CodeChecklistUpdate{{ID: "daemon", Status: CodeChecklistFailed, Note: "port busy"}}}, "sid", "")
	if s5.Steps[1].Status != "failed" || s5.Document.Lifecycle != agent.PlanLifecycleExecuting {
		t.Fatalf("failed %+v", s5)
	}
}

func TestCodeChecklistValidation(t *testing.T) {
	bad := []CodeChecklistArgs{
		{},
		{Items: []CodeChecklistItem{{ID: "Bad ID", Title: "x"}}},
		{Items: []CodeChecklistItem{{ID: "a", Title: ""}}},
		{Items: []CodeChecklistItem{{ID: "a", Title: "x"}, {ID: "a", Title: "y"}}},
		{Items: []CodeChecklistItem{{ID: "a", Title: strings.Repeat("x", 161)}}},
		{Items: []CodeChecklistItem{{ID: "a", Title: "x"}}, Updates: []CodeChecklistUpdate{{ID: "a", Status: "nope"}}},
	}
	for i, a := range bad {
		if _, err := codeChecklistSnapshot(nil, a, "s", ""); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
	if _, err := codeChecklistSnapshot(nil, CodeChecklistArgs{Updates: []CodeChecklistUpdate{{ID: "a", Status: CodeChecklistDone}}}, "s", ""); err == nil {
		t.Error("update before items accepted")
	}
	many := CodeChecklistArgs{}
	for i := 0; i < 41; i++ {
		many.Items = append(many.Items, CodeChecklistItem{ID: "i" + strings.Repeat("a", i%5) + string(rune('a'+i%26)) + string(rune('a'+i/26)), Title: "x"})
	}
	if _, err := codeChecklistSnapshot(nil, many, "s", ""); err == nil {
		t.Error("41 items accepted")
	}
}

// checklistSession creates an environment step session and returns a sink
// on it plus the captured emits.
func checklistSession(t *testing.T) (*codeSetupEnv, string, *codeChecklistSink, *[]map[string]any) {
	t.Helper()
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, store.CodeSetupEnvironment).Session.ID
	req := httptest.NewRequest(http.MethodPost, "/api/studio/chat", nil)
	svc, _ := codeSessionServices(req)
	if svc == nil {
		t.Fatal("no session service")
	}
	var mu sync.Mutex
	var emitted []map[string]any
	sink := &codeChecklistSink{svc: svc, app: CodeCloudAppName, user: effectiveUserID(req), sessionID: sid, emit: func(typ string, data map[string]any) {
		if typ != "subtask_progress" {
			t.Errorf("emitted %s", typ)
		}
		mu.Lock()
		emitted = append(emitted, data)
		mu.Unlock()
	}}
	return e, sid, sink, &emitted
}

func TestCodeChecklistToolPersistsAndEmits(t *testing.T) {
	_, sid, sink, emitted := checklistSession(t)
	ctx := context.Background()
	if _, err := sink.apply(ctx, checklistItems()); err != nil {
		t.Fatal(err)
	}
	if _, err := sink.apply(ctx, CodeChecklistArgs{Updates: []CodeChecklistUpdate{{ID: "install-go", Status: CodeChecklistDone}}}); err != nil {
		t.Fatal(err)
	}
	if len(*emitted) != 2 {
		t.Fatalf("emits %d", len(*emitted))
	}
	for i, d := range *emitted {
		if d["event_type"] != "plan_snapshot" || d["plan_id"] != "setup-checklist-"+sid || d["sequence"] != int64(i+1) {
			t.Fatalf("emit %d = %+v", i, d)
		}
	}
	cur, resp, err := sink.current(ctx)
	if err != nil || cur == nil || cur.Sequence != 2 || cur.Steps[0].Status != "complete" {
		t.Fatalf("stored %+v %v", cur, err)
	}
	if v, err := resp.Session.State().Get(agent.PlanSnapshotStateKey); err == nil && v != nil {
		t.Fatalf("real plan key written: %v", v)
	}
}

func TestCodeChecklistRestoredFromHistory(t *testing.T) {
	_, sid, sink, _ := checklistSession(t)
	ctx := context.Background()
	_, _ = sink.apply(ctx, checklistItems())
	_, _ = sink.apply(ctx, CodeChecklistArgs{Updates: []CodeChecklistUpdate{{ID: "build", Status: CodeChecklistRunning}}})
	resp, err := sink.svc.Get(ctx, &session.GetRequest{AppName: sink.app, UserID: sink.user, SessionID: sid})
	if err != nil {
		t.Fatal(err)
	}
	var plans []StudioMessage
	for _, m := range eventsToMessages(resp.Session.Events(), nil) {
		if m.Type == "plan" {
			plans = append(plans, m)
		}
	}
	if len(plans) != 1 || plans[0].Snapshot == nil {
		t.Fatalf("plan messages %+v", plans)
	}
	s := plans[0].Snapshot
	if s.PlanID != "setup-checklist-"+sid || s.Sequence != 2 || len(s.Steps) != 3 || s.Steps[1].Status != "running" || s.Document.Lifecycle != agent.PlanLifecycleExecuting {
		t.Fatalf("restored %+v", s)
	}
	if _, ok := sessionPlanSnapshotFromState(resp.Session); ok {
		t.Fatal("checklist leaked into the real plan state")
	}
	// The plan runtime's history fallback must not adopt the checklist.
	if s, ok := sessionPlanSnapshot(resp.Session); ok {
		t.Fatalf("plan runtime adopted the checklist: %s", s.PlanID)
	}
	// The Studio session view still shows exactly one checklist.
	var n int
	for _, m := range overlaySessionPlan(eventsToMessages(resp.Session.Events(), nil), resp.Session, nil) {
		if m.Type == "plan" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("session view plan messages = %d", n)
	}
}

func sessionPlanSnapshotFromState(sess session.Session) (agent.PlanSnapshot, bool) {
	if v, err := sess.State().Get(agent.PlanSnapshotStateKey); err == nil && v != nil {
		return decodePlanSnapshot(v)
	}
	return agent.PlanSnapshot{}, false
}

func TestCodeChecklistOnlyForEnvironmentStep(t *testing.T) {
	e, sid, sink, _ := checklistSession(t)
	req := httptest.NewRequest(http.MethodPost, "/api/studio/chat", nil)
	has := func(id string, k *codeChecklistSink) bool {
		for _, tl := range codeChecklistTools(req, id, k) {
			if tl.Name() == "setup_checklist" {
				return true
			}
		}
		return false
	}
	if !has(sid, sink) {
		t.Fatal("environment step lacks setup_checklist")
	}
	if has(sid, nil) {
		t.Fatal("tool without a sink")
	}
	p, _ := e.projects.ListProjects(context.Background())
	under := e.start(t, p[0].ID, store.CodeSetupUnderstand).Session.ID
	if has(under, sink) {
		t.Fatal("understand step got setup_checklist")
	}
	plain := decodeCodeSession(t, e.do(t, http.MethodPost, "/api/code/projects/"+p[0].ID+"/sessions", nil))
	if has(plain.ID, sink) {
		t.Fatal("plain session got setup_checklist")
	}
	// The native tool list wires it for the environment step.
	pool, _ := codeSandboxPoolCtx(context.Background())
	var names []string
	for _, tl := range codeCloudNativeTools(req, true, pool, sid, sink) {
		names = append(names, tl.Name())
	}
	if !strings.Contains(strings.Join(names, ","), "setup_checklist") {
		t.Fatalf("native tools %v", names)
	}
}

func TestCodeChecklistTestRouteGated(t *testing.T) {
	t.Setenv("ASTONISH_CODE_TEST_ROUTES", "")
	e, sid, _, _ := checklistSession(t)
	body, _ := json.Marshal(checklistItems())
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/code/sessions/"+sid+"/_checklist", strings.NewReader(string(body))))
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("test route registered without the env: %d", rec.Code)
	}
}
