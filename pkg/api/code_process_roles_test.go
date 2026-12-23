package api

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/adk/tool"

	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// roleEnv is the HTTP acceptance env with an in-memory project store and
// Code Cloud turns running under the plain Studio app (no sandbox).
func roleEnv(t *testing.T, llm *MockLLM) (*memoryHTTPAcceptance, *memCodeProjects) {
	t.Helper()
	env := setupMemoryHTTPAcceptance(t, llm, nil)
	ps := newMemCodeProjects()
	old, oldApp, oldAlias := codeProjectStoreOverride, codeTurnAppName, codeRoleTurnAlias
	codeProjectStoreOverride, codeTurnAppName = ps, studioChatAppName
	codeRoleTurnAlias = func(codeTurnContext, string, string) (func(), error) { return func() {}, nil }
	t.Cleanup(func() { codeProjectStoreOverride, codeTurnAppName, codeRoleTurnAlias = old, oldApp, oldAlias })
	return env, ps
}

// inRequest runs fn inside an authenticated request of env.
func inRequest(t *testing.T, env *memoryHTTPAcceptance, name string, fn func(r *http.Request)) {
	t.Helper()
	path := "/test/role/" + name
	env.Router.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		fn(r)
		w.WriteHeader(http.StatusNoContent)
	}).Methods(http.MethodPost)
	resp := env.Request(t, http.MethodPost, path, nil, memoryIdentityAdmin)
	resp.Body.Close()
}

func devRole(t *testing.T) *process.RoleSpec {
	t.Helper()
	return softwarePack(t).Role("dev")
}

func TestRoleSessionCreatedHiddenAndReused(t *testing.T) {
	env, ps := roleEnv(t, NewMockLLM(TextTurn("hello")))
	events := env.Turn(t, "", "hello", false)
	mainID := toString(assertHasEvent(t, events, "session").Data["sessionId"])
	_ = ps.EnsureStandaloneBinding(context.Background(), mainID, env.UserID)
	var first, second string
	var metas []store.SessionMeta
	inRequest(t, env, "ensure", func(r *http.Request) {
		var err error
		if first, err = codeEnsureRoleSession(r, mainID, devRole(t), ""); err != nil {
			t.Errorf("create: %v", err)
		}
		if second, err = codeEnsureRoleSession(r, mainID, devRole(t), first); err != nil {
			t.Errorf("reuse: %v", err)
		}
		metas, _ = store.FromRequest(r).PersonalSessions.ListSessionMetas(r.Context(), CodeCloudAppName, effectiveUserID(r))
		if main, ok := codeRoleMain(r, first); !ok || main != mainID {
			t.Errorf("codeRoleMain = %q %v", main, ok)
		}
	})
	if first == "" || first != second || first == mainID {
		t.Fatalf("role session %q / %q", first, second)
	}
	for _, m := range metas {
		if m.ID == first {
			t.Fatal("role session listed")
		}
	}
	b, _ := ps.GetBinding(context.Background(), first)
	if b == nil || b.Role != store.CodeSessionAgent || b.ParentSessionID != mainID {
		t.Fatalf("binding %+v", b)
	}
	if list, _ := ps.ListRoleSessions(context.Background(), mainID); len(list) != 1 {
		t.Fatalf("role sessions %+v", list)
	}
}

func TestBrowserPostToRoleSessionForbidden(t *testing.T) {
	env, ps := roleEnv(t, NewMockLLM(TextTurn("hello"), TextTurn("role reply")))
	events := env.Turn(t, "", "hello", false)
	mainID := toString(assertHasEvent(t, events, "session").Data["sessionId"])
	_ = ps.EnsureStandaloneBinding(context.Background(), mainID, env.UserID)
	var roleID string
	inRequest(t, env, "ensure403", func(r *http.Request) { roleID, _ = codeEnsureRoleSession(r, mainID, devRole(t), "") })
	// The binding decides, not the app name the client sends: every app
	// namespace is refused.
	for _, app := range []string{CodeCloudAppName, studioChatAppName, ""} {
		resp := env.Request(t, http.MethodPost, "/api/studio/chat", StudioChatRequest{SessionID: roleID, Message: "hi", AppName: app}, memoryIdentityAdmin)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("browser post into a role session (app %q) = %d", app, resp.StatusCode)
		}
	}
}

func TestRoleTurnHistoryHoldsOnlyHandoff(t *testing.T) {
	env, ps := roleEnv(t, NewMockLLM(TextTurn("main reply"), TextTurn("dev reply")))
	events := env.Turn(t, "", "SECRET product owner discussion", false)
	mainID := toString(assertHasEvent(t, events, "session").Data["sessionId"])
	_ = ps.EnsureStandaloneBinding(context.Background(), mainID, env.UserID)
	var roleID string
	inRequest(t, env, "ensurehist", func(r *http.Request) { roleID, _ = codeEnsureRoleSession(r, mainID, devRole(t), "") })
	var aliased []string
	codeRoleTurnAlias = func(_ codeTurnContext, main, role string) (func(), error) {
		aliased = append(aliased, main+">"+role)
		return func() { aliased = append(aliased, "released") }, nil
	}
	res := runCodeTurnThroughEnv(t, env, codeTurnSpec{SessionID: roleID, MainSessionID: mainID, Role: "dev", Handoff: "H-1", Attempt: 1,
		Message: "**Orchestrator → Developer** · CODE-1\n\nImplement it.", Kind: codeTurnNormal})
	if res.Err != nil {
		t.Fatalf("role turn: %v", res.Err)
	}
	if len(aliased) != 2 || aliased[0] != mainID+">"+roleID || aliased[1] != "released" {
		t.Fatalf("alias %v", aliased)
	}
	detail := env.Detail(t, roleID)
	joined := ""
	for _, m := range detail.Messages {
		joined += m.Content + "\n"
	}
	if strings.Contains(joined, "SECRET") || !strings.Contains(joined, "Implement it.") {
		t.Fatalf("role history %q", joined)
	}
}

// aliasPool records Alias and LeaseChildAlias calls.
type aliasPool struct {
	sandbox.ToolNodePool
	mu      sync.Mutex
	calls   []string
	clients map[string]bool
}

func (p *aliasPool) Alias(child, parent string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, "alias "+child+">"+parent)
}

func (p *aliasPool) Remove(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, "remove "+id)
}

type leasingAliasPool struct{ *aliasPool }

func (p leasingAliasPool) LeaseChildAlias(child, parent string) func() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.clients[child] {
		return nil
	}
	p.clients[child] = true
	p.calls = append(p.calls, "lease "+child+">"+parent)
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.clients, child)
		p.calls = append(p.calls, "release "+child)
	}
}

func TestRoleAliasUsesMainClientAndReleases(t *testing.T) {
	old := codeBrowserAlias
	var browser []string
	codeBrowserAlias = func(child, owner string) { browser = append(browser, child+">"+owner) }
	t.Cleanup(func() { codeBrowserAlias = old })

	lp := leasingAliasPool{&aliasPool{clients: map[string]bool{}}}
	release := codeLeaseRoleAlias(lp, nil, "main", "role")
	// A second turn while the alias is held borrows it.
	release2 := codeLeaseRoleAlias(lp, nil, "main", "role")
	release2()
	release()
	got := strings.Join(lp.calls, ",")
	if got != "lease role>main,release role" {
		t.Fatalf("leasing calls %s", got)
	}
	plain := &aliasPool{}
	codeLeaseRoleAlias(plain, nil, "main", "role")()
	if got := strings.Join(plain.calls, ","); got != "alias role>main" {
		t.Fatalf("plain calls %s", got)
	}
	if len(browser) != 3 || browser[0] != "role>main" {
		t.Fatalf("browser aliases %v", browser)
	}
}

func TestDeleteMainDeletesRoleSessions(t *testing.T) {
	env, ps := roleEnv(t, NewMockLLM(TextTurn("hello")))
	events := env.Turn(t, "", "hello", false)
	mainID := toString(assertHasEvent(t, events, "session").Data["sessionId"])
	_ = ps.EnsureStandaloneBinding(context.Background(), mainID, env.UserID)
	var roleID string
	inRequest(t, env, "ensuredel", func(r *http.Request) { roleID, _ = codeEnsureRoleSession(r, mainID, devRole(t), "") })
	seedRunFor(t, ps, mainID)
	var derr error
	inRequest(t, env, "delete", func(r *http.Request) { derr = codeDeleteRoleSessions(r, mainID) })
	if derr != nil {
		t.Fatal(derr)
	}
	resp := env.Request(t, http.MethodGet, "/api/studio/sessions/"+roleID+"?app="+CodeCloudAppName, nil, memoryIdentityAdmin)
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("role session still readable")
	}
	// The run is cancelled first, so the driver cannot open new role sessions.
	if run, _, _ := codeLoadRun(context.Background(), ps, mainID); run == nil || run.Status != process.RunCancelled {
		t.Fatalf("run not cancelled: %+v", run)
	}
	// Bindings go together with the main binding.
	if err := ps.UnbindSessionTree(context.Background(), mainID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{mainID, roleID} {
		if b, _ := ps.GetBinding(context.Background(), id); b != nil {
			t.Fatalf("binding %s left: %+v", id, b)
		}
	}
}

// A listing failure aborts the delete before anything is removed.
func TestDeleteMainAbortsWhenRolesCannotBeListed(t *testing.T) {
	env, ps := roleEnv(t, NewMockLLM(TextTurn("hello")))
	events := env.Turn(t, "", "hello", false)
	mainID := toString(assertHasEvent(t, events, "session").Data["sessionId"])
	_ = ps.EnsureStandaloneBinding(context.Background(), mainID, env.UserID)
	ps.failListRoles = true
	var derr error
	inRequest(t, env, "deletefail", func(r *http.Request) { derr = codeDeleteRoleSessions(r, mainID) })
	if derr == nil {
		t.Fatal("delete continued without the agent session list")
	}
}

func seedRunFor(t *testing.T, ps *memCodeProjects, sessionID string) {
	t.Helper()
	pack := softwarePack(t)
	run := process.NewRun(pack, "r", "x", pack.Tracks[0].ID, nil, "x", time.Now())
	rec, _ := ps.GetProcess(context.Background(), sessionID)
	if err := codeSaveRun(context.Background(), ps, sessionID, rec, run); err != nil {
		t.Fatal(err)
	}
}

func TestOrchestratorToolsOnlyWithRun(t *testing.T) {
	env, ps := roleEnv(t, NewMockLLM(TextTurn("hello")))
	_ = ps.EnsureStandaloneBinding(context.Background(), "s1", "u1")
	var names []string
	inRequest(t, env, "tools0", func(r *http.Request) { names = toolNames(codeProcessTools(r, "s1")) })
	if len(names) != 0 {
		t.Fatalf("tools without a run: %v", names)
	}
	seedRun(t, ps, softwarePack(t), "x", nil, false, nil)
	inRequest(t, env, "tools1", func(r *http.Request) { names = toolNames(codeProcessTools(r, "s1")) })
	if strings.Join(names, ",") != "process_create_items,process_assign,process_status,process_cancel_items,process_interrupt,process_deliver" {
		t.Fatalf("orchestrator tools %v", names)
	}
	_ = ps.BindRoleSession(context.Background(), "s1-dev", "s1", "u1")
	inRequest(t, env, "tools2", func(r *http.Request) { names = toolNames(codeProcessTools(r, "s1-dev")) })
	if len(names) != 0 {
		t.Fatalf("role session without a server turn: %v", names)
	}
	inRequest(t, env, "tools3", func(r *http.Request) {
		r = r.WithContext(withCodeTurnRole(r.Context(), codeTurnRole{Main: "s1", Role: "dev", Handoff: "H-1", Attempt: 1}))
		names = toolNames(codeProcessTools(r, "s1-dev"))
	})
	if strings.Join(names, ",") != "role_report" {
		t.Fatalf("role tools %v", names)
	}
}

func toolNames(ts []tool.Tool) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.Name()
	}
	return out
}
