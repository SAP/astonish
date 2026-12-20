package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

const (
	codeSecretTestKey  = "sk-test-key-0123456789"
	codeSecretTestFile = "{\"client_secret\":\"file-secret-abcdef\"}"
)

func codeSecretTestReqs() []store.CodeSecretRequirement {
	return []store.CodeSecretRequirement{
		{Name: "smoke-key", Type: store.CredAPIKey, Required: true, Env: []store.CodeSecretEnv{{Var: "SMOKE_API_KEY", Field: "value"}}},
		{Name: "smoke-file", Type: store.CredRawContent, Required: true, Files: []store.CodeSecretFile{{Path: "~/.config/smoke/creds.json", Field: "content", Mode: "0600"}}},
	}
}

// codeSecretStoresFixture installs personal/team stores for every request.
func codeSecretStoresFixture(t *testing.T) (personal, team *memCodeCredStore) {
	t.Helper()
	personal = &memCodeCredStore{creds: map[string]*store.Credential{}}
	team = &memCodeCredStore{creds: map[string]*store.Credential{}}
	codeSecretStoresOverride = func(*http.Request) (store.CredentialStore, store.CredentialStore) { return personal, team }
	t.Cleanup(func() { codeSecretStoresOverride = nil })
	return personal, team
}

func TestCodeSecretValidation(t *testing.T) {
	ok := codeSecretTestReqs()
	if err := codeValidateSecretRequirements(ok, "/root/workspace"); err != nil {
		t.Fatalf("valid requirements rejected: %v", err)
	}
	bad := func(mut func(*store.CodeSecretRequirement)) []store.CodeSecretRequirement {
		r := codeSecretTestReqs()[:1]
		r[0].Env = append([]store.CodeSecretEnv(nil), r[0].Env...)
		mut(&r[0])
		return r
	}
	cases := map[string][]store.CodeSecretRequirement{
		"bad name":          bad(func(q *store.CodeSecretRequirement) { q.Name = "bad name" }),
		"internal name":     bad(func(q *store.CodeSecretRequirement) { q.Name = "astonish-internal:x" }),
		"bad type":          bad(func(q *store.CodeSecretRequirement) { q.Type = "oauth_authorization_code" }),
		"no target":         bad(func(q *store.CodeSecretRequirement) { q.Env = nil }),
		"bad var":           bad(func(q *store.CodeSecretRequirement) { q.Env[0].Var = "1X" }),
		"denied var":        bad(func(q *store.CodeSecretRequirement) { q.Env[0].Var = "LD_PRELOAD" }),
		"field not of type": bad(func(q *store.CodeSecretRequirement) { q.Env[0].Field = "password" }),
		"relative path": bad(func(q *store.CodeSecretRequirement) {
			q.Files = []store.CodeSecretFile{{Path: "creds.json", Field: "value"}}
		}),
		"dotdot path": bad(func(q *store.CodeSecretRequirement) {
			q.Files = []store.CodeSecretFile{{Path: "~/a/../../etc/x", Field: "value"}}
		}),
		"in workspace": bad(func(q *store.CodeSecretRequirement) {
			q.Files = []store.CodeSecretFile{{Path: "/root/workspace/.env", Field: "value"}}
		}),
		"reserved dir": bad(func(q *store.CodeSecretRequirement) {
			q.Files = []store.CodeSecretFile{{Path: "/run/astonish/secrets.env", Field: "value"}}
		}),
		"wide mode": bad(func(q *store.CodeSecretRequirement) {
			q.Files = []store.CodeSecretFile{{Path: "~/x", Field: "value", Mode: "0777"}}
		}),
	}
	for name, reqs := range cases {
		if err := codeValidateSecretRequirements(reqs, "/root/workspace"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Variables that change how shells/interpreters start, and every LD_*
	// and GIT_* variable, are denied.
	for _, v := range []string{"PATH", "HOME", "LD_PRELOAD", "BASH_ENV", "ENV", "PROMPT_COMMAND", "NODE_OPTIONS",
		"PYTHONSTARTUP", "PYTHONPATH", "PERL5OPT", "RUBYOPT", "LD_AUDIT", "LD_ANYTHING", "GIT_SSH_COMMAND", "GIT_CONFIG_GLOBAL", "GIT_DIR"} {
		reqs := bad(func(q *store.CodeSecretRequirement) { q.Env[0].Var = v })
		if err := codeValidateSecretRequirements(reqs, "/root/workspace"); err == nil {
			t.Errorf("denied var %s: accepted", v)
		}
	}
	for _, v := range []string{"SMOKE_API_KEY", "GITHUB_TOKEN", "OLD_PATH", "NODE_ENV", "MY_GIT_TOKEN", "ENVIRONMENT"} {
		reqs := bad(func(q *store.CodeSecretRequirement) { q.Env[0].Var = v })
		if err := codeValidateSecretRequirements(reqs, "/root/workspace"); err != nil {
			t.Errorf("allowed var %s rejected: %v", v, err)
		}
	}
	dup := append(codeSecretTestReqs(), store.CodeSecretRequirement{Name: "other", Type: store.CredAPIKey, Env: []store.CodeSecretEnv{{Var: "SMOKE_API_KEY", Field: "value"}}})
	if err := codeValidateSecretRequirements(dup, "/root/workspace"); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Fatalf("duplicate var = %v", err)
	}
	many := make([]store.CodeSecretRequirement, codeSecretMaxRequirements+1)
	if err := codeValidateSecretRequirements(many, "/root/workspace"); err == nil {
		t.Fatal("too many accepted")
	}
}

func TestCodeSecretPersonalBeforeTeam(t *testing.T) {
	personal, team := &memCodeCredStore{creds: map[string]*store.Credential{}}, &memCodeCredStore{creds: map[string]*store.Credential{}}
	reqs := codeSecretTestReqs()[:1]
	ctx := context.Background()
	if r := codeResolveSecrets(ctx, personal, team, reqs); r[0].Status != CodeSecretMissing || len(codeMissingRequired(r)) != 1 {
		t.Fatalf("empty = %+v", r)
	}
	team.creds["smoke-key"] = &store.Credential{Type: store.CredAPIKey, Value: "team-value-123"}
	r := codeResolveSecrets(ctx, personal, team, reqs)
	if r[0].Status != CodeSecretTeam {
		t.Fatalf("team = %+v", r)
	}
	personal.creds["smoke-key"] = &store.Credential{Type: store.CredAPIKey, Value: "mine-value-456"}
	r = codeResolveSecrets(ctx, personal, team, reqs)
	payload, labels := codeSecretPayload(r)
	if r[0].Status != CodeSecretPersonal || payload.Env["SMOKE_API_KEY"] != "mine-value-456" || labels["smoke-key/value"] != "mine-value-456" {
		t.Fatalf("personal = %+v %+v", r, payload)
	}
	// A personal credential lacking the injected field does not shadow the team's.
	personal.creds["smoke-key"] = &store.Credential{Type: store.CredAPIKey}
	if r := codeResolveSecrets(ctx, personal, team, reqs); r[0].Status != CodeSecretTeam {
		t.Fatalf("empty personal field = %+v", r)
	}
}

func (e *codeSetupEnv) putSecrets(t *testing.T, id string, reqs []store.CodeSecretRequirement) *CodeProjectSecretsResponse {
	t.Helper()
	rec := e.do(t, http.MethodPut, "/api/code/projects/"+id+"/secrets", map[string]any{"requirements": reqs})
	if rec.Code != http.StatusOK {
		t.Fatalf("put secrets = %d %s", rec.Code, rec.Body.String())
	}
	var out CodeProjectSecretsResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return &out
}

func TestCodeSecretGateAndProvide(t *testing.T) {
	personal, _ := codeSecretStoresFixture(t)
	e, p := newCodeSetupEnv(t)
	got := e.putSecrets(t, p.ID, codeSecretTestReqs())
	if len(got.Requirements) != 2 || got.Requirements[0].Status != CodeSecretMissing || len(got.Missing) != 2 || got.Requirements[1].Fields[0] != "content" {
		t.Fatalf("declared = %+v", got)
	}
	if rec := e.do(t, http.MethodPut, "/api/code/projects/"+p.ID+"/secrets", map[string]any{"requirements": []map[string]any{{"name": "x", "type": "api_key", "env": []map[string]string{{"var": "PATH", "field": "value"}}}}}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "PATH") {
		t.Fatalf("invalid declaration = %d %s", rec.Code, rec.Body.String())
	}
	// Every project entry point is gated; standalone sessions are not.
	for _, path := range []string{"/api/code/projects/" + p.ID + "/sessions", "/api/code/projects/" + p.ID + "/setup/environment"} {
		rec := e.do(t, http.MethodPost, path, nil)
		if rec.Code != http.StatusPreconditionFailed || !strings.Contains(rec.Body.String(), `"missingSecrets":["smoke-key","smoke-file"]`) {
			t.Fatalf("%s = %d %s", path, rec.Code, rec.Body.String())
		}
	}
	if rec := e.do(t, http.MethodPost, "/api/code/sessions", nil); rec.Code != http.StatusCreated {
		t.Fatalf("standalone = %d", rec.Code)
	}
	// Provide: declared names only, only the type's fields, stored personal.
	if rec := e.do(t, http.MethodPut, "/api/code/projects/"+p.ID+"/secrets/nope/value", map[string]any{"fields": map[string]string{"value": "x"}}); rec.Code != http.StatusNotFound {
		t.Fatalf("undeclared = %d", rec.Code)
	}
	if rec := e.do(t, http.MethodPut, "/api/code/projects/"+p.ID+"/secrets/smoke-key/value", map[string]any{"fields": map[string]string{"password": "x"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("wrong field = %d", rec.Code)
	}
	for name, fields := range map[string]map[string]string{"smoke-key": {"value": codeSecretTestKey}, "smoke-file": {"content": codeSecretTestFile}} {
		rec := e.do(t, http.MethodPut, "/api/code/projects/"+p.ID+"/secrets/"+name+"/value", map[string]any{"fields": fields})
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), codeSecretTestKey) || strings.Contains(rec.Body.String(), "file-secret") {
			t.Fatalf("provide %s = %d %s", name, rec.Code, rec.Body.String())
		}
	}
	if c := personal.creds["smoke-key"]; c == nil || c.Type != store.CredAPIKey || c.Value != codeSecretTestKey {
		t.Fatalf("personal credential %+v", c)
	}
	if c := personal.creds["smoke-file"]; c == nil || c.Type != store.CredRawContent || c.Content != codeSecretTestFile {
		t.Fatalf("personal file credential %+v", c)
	}
	// Now the session starts and receives the values by push only.
	calls := len(e.backend.ExecCalls())
	rec := e.do(t, http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create after provide = %d %s", rec.Code, rec.Body.String())
	}
	sid := decodeCodeSession(t, rec).ID
	waitCodeSessionReady(t, e, sid)
	envFile, ok := e.sessionFile(sid, envbuilder.SecretEnvPath)
	if !ok || !strings.Contains(envFile, "export SMOKE_API_KEY='"+codeSecretTestKey+"'") {
		t.Fatalf("env file %q", envFile)
	}
	var sawFile, sawLink bool
	for _, c := range e.backend.PushFileCalls() {
		if c.SessionID == sid && strings.HasPrefix(c.Path, envbuilder.SecretFilesDir+"/") && string(c.Content) == codeSecretTestFile && c.Mode == 0o600 {
			sawFile = true
		}
		if c.SessionID == sid && c.Path == envbuilder.SecretEnvPath && c.Mode != 0o600 {
			t.Fatalf("env file mode %o", c.Mode)
		}
	}
	for _, c := range e.backend.ExecCalls()[calls:] {
		cmd := strings.Join(c.Spec.Command, " ")
		if strings.Contains(cmd, codeSecretTestKey) || strings.Contains(cmd, "file-secret") {
			t.Fatalf("secret value in exec argv: %s", cmd)
		}
		if strings.Contains(cmd, "ln -sfn") && strings.Contains(cmd, "/root/.config/smoke/creds.json") {
			sawLink = true
		}
	}
	if !sawFile || !sawLink {
		t.Fatalf("file %v link %v", sawFile, sawLink)
	}
	if v := codeSecretValues(sid); v["smoke-key/value"] != codeSecretTestKey {
		t.Fatalf("redaction map %v", v)
	}
	// Resume is gated too once the value disappears.
	delete(personal.creds, "smoke-key")
	if rec := e.do(t, http.MethodPost, "/api/code/sessions/"+sid+"/resume", nil); rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("resume without secret = %d %s", rec.Code, rec.Body.String())
	}
	// Deleting the session clears its redaction entry.
	if rec := e.do(t, http.MethodDelete, "/api/code/sessions/"+sid, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d", rec.Code)
	}
	if codeSecretValues(sid) != nil {
		t.Fatal("redaction map kept after delete")
	}
}

func TestCodeSecretsForbiddenInSnapshotAndPushedToProver(t *testing.T) {
	personal, team := codeSecretStoresFixture(t)
	e, p := newCodeSetupEnv(t)
	e.putSecrets(t, p.ID, codeSecretTestReqs())
	personal.creds["smoke-key"] = &store.Credential{Type: store.CredAPIKey, Value: codeSecretTestKey}
	team.creds["smoke-file"] = &store.Credential{Type: store.CredRawContent, Content: codeSecretTestFile}
	savedJob := codeJobSecretStoresFn
	t.Cleanup(func() { codeJobSecretStoresFn = savedJob })
	codeJobSecretStoresFn = func(context.Context) (store.CredentialStore, store.CredentialStore) { return personal, team }
	var snapped sandbox.SnapshotOptions
	e.backend.SnapshotFn = func(_ string, o sandbox.SnapshotOptions) (*sandbox.TemplateArtifact, error) {
		snapped = o
		return &sandbox.TemplateArtifact{LayerID: "layer-s", SizeBytes: 1}, nil
	}
	var proved envbuilder.Options
	codeEnvProveSnapshotFn = func(ctx context.Context, o envbuilder.Options, chain []string) (envbuilder.ProofResult, error) {
		proved = o
		return envbuilder.ProofResult{Log: "ran " + codeSecretTestKey, Warnings: []string{"start script printed " + codeSecretTestKey}}, nil
	}
	sid := e.start(t, p.ID, store.CodeSetupEnvironment).Session.ID
	e.saveEnv(t, p.ID, sid)
	got := e.waitProject(t, p.ID, store.CodeProjectReady)
	joined := strings.Join(snapped.Forbidden, "\n")
	if !strings.Contains(joined, codeSecretTestKey) || !strings.Contains(joined, "file-secret-abcdef") || !strings.Contains(joined, codeProjectTestToken) {
		t.Fatalf("snapshot forbidden %q", snapped.Forbidden)
	}
	if proved.Secrets == nil || proved.Secrets.Env["SMOKE_API_KEY"] != codeSecretTestKey || len(proved.Secrets.Files) != 1 || proved.Secrets.Files[0].Content != codeSecretTestFile {
		t.Fatalf("prover secrets %+v", proved.Secrets)
	}
	ev, _ := e.projects.GetEnvVersion(context.Background(), p.ID, got.CurrentEnv)
	if strings.Contains(ev.ProofLog, codeSecretTestKey) {
		t.Fatalf("proof log leaks the secret: %q", ev.ProofLog)
	}
	// A background job (team store only) names the skipped personal secret.
	codeJobSecretStoresFn = func(context.Context) (store.CredentialStore, store.CredentialStore) { return nil, team }
	payload, _, skipped := codeJobSecrets(context.Background(), &store.CodeProject{SecretRequirements: codeSecretTestReqs()})
	if len(skipped) != 1 || skipped[0] != "smoke-key" || payload == nil || len(payload.Env) != 0 {
		t.Fatalf("background skipped %v payload %+v", skipped, payload)
	}
}

func TestCodeSecretDeclareToolOnlyInEnvironmentSteps(t *testing.T) {
	codeSecretStoresFixture(t)
	e, p := newCodeSetupEnv(t)
	pool, err := codeSandboxPoolCtx(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	names := func(sid string) string {
		req, _ := http.NewRequest(http.MethodPost, "/api/studio/chat", nil)
		var out []string
		for _, tl := range codeSetupTools(req, pool, sid) {
			out = append(out, tl.Name())
		}
		return strings.Join(out, ",")
	}
	env := e.start(t, p.ID, store.CodeSetupEnvironment).Session.ID
	und := e.start(t, p.ID, store.CodeSetupUnderstand).Session.ID
	if !strings.Contains(names(env), "project_secret_declare") || strings.Contains(names(und), "project_secret_declare") {
		t.Fatalf("environment %q understand %q", names(env), names(und))
	}
	decl, err := codeSecretDeclareTool(e.projects, p.ID, "/root/workspace")
	if err != nil {
		t.Fatal(err)
	}
	if decl.Name() != "project_secret_declare" {
		t.Fatal(decl.Name())
	}
	if _, err := codeSaveRequirements(context.Background(), e.projects, p.ID, "/root/workspace", codeSecretTestReqs()); err != nil {
		t.Fatal(err)
	}
	cur, _ := e.projects.GetProject(context.Background(), p.ID)
	if len(cur.SecretRequirements) != 2 {
		t.Fatalf("requirements %+v", cur.SecretRequirements)
	}
}

func TestCodeRepushSkipsOtherAndUnknownUsers(t *testing.T) {
	personal, _ := codeSecretStoresFixture(t)
	e, p := newCodeSetupEnv(t)
	ctx := context.Background()
	if _, err := codeSaveRequirements(ctx, e.projects, p.ID, "/root/workspace", codeSecretTestReqs()[:1]); err != nil {
		t.Fatal(err)
	}
	personal.creds["smoke-key"] = &store.Credential{Type: store.CredAPIKey, Value: codeSecretTestKey}
	owners := map[string]string{"repush-mine": studioChatUserID, "repush-other": "someone-else", "repush-unknown": ""}
	for sid, uid := range owners {
		if _, err := e.backend.CreateSession(ctx, sandbox.SessionSpec{SessionID: sid}); err != nil {
			t.Fatal(err)
		}
		if err := e.projects.BindSession(ctx, &store.CodeSessionBinding{SessionID: sid, ProjectID: p.ID, Role: store.CodeSessionProject, UserID: uid}); err != nil {
			t.Fatal(err)
		}
	}
	cur, err := e.projects.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/code/projects/"+p.ID+"/secrets/smoke-key/value", nil)
	if uid := effectiveUserID(req); uid != studioChatUserID {
		t.Fatalf("caller = %q", uid)
	}
	codeRepushUserSessions(req, e.projects, cur)
	pushed := map[string]bool{}
	for _, c := range e.backend.PushFileCalls() {
		if c.Path == envbuilder.SecretEnvPath && strings.Contains(string(c.Content), codeSecretTestKey) {
			pushed[c.SessionID] = true
		}
	}
	if !pushed["repush-mine"] || pushed["repush-other"] || pushed["repush-unknown"] {
		t.Fatalf("pushed to %v, want only repush-mine", pushed)
	}
	for _, sid := range []string{"repush-other", "repush-unknown"} {
		if codeSecretValues(sid) != nil {
			t.Fatalf("%s got a redaction map", sid)
		}
	}
}

// Platform mode: a provided value lands in the personal store, never in
// the team store, even when no personal store is available.
func TestCodeSecretProvideNeverWritesTeamStoreInPlatformMode(t *testing.T) {
	personal := &memCodeCredStore{creds: map[string]*store.Credential{}}
	team := &memCodeCredStore{creds: map[string]*store.Credential{}}
	req := func(svc *store.Services) *http.Request {
		r := httptest.NewRequest(http.MethodPut, "/api/code/projects/x/secrets/smoke-key/value", nil)
		return r.WithContext(store.WithServices(r.Context(), svc))
	}
	if cs := codeProvideStore(req(&store.Services{Mode: store.ModePlatform, PersonalCredentials: personal, Credentials: team})); cs != store.CredentialStore(personal) {
		t.Fatalf("platform with personal store = %T %v, want the personal store", cs, cs)
	}
	if cs := codeProvideStore(req(&store.Services{Mode: store.ModePlatform, Credentials: team})); cs != nil {
		t.Fatalf("platform without personal store = %v, want nil (never the team store)", cs)
	}
}

func TestCodeSecretPushWithoutSecretsClears(t *testing.T) {
	e, p := newCodeSetupEnv(t)
	sid := e.start(t, p.ID, store.CodeSetupEnvironment).Session.ID
	codeSessionSecrets.Store(sid, map[string]string{"x/value": "old"})
	if err := codePushSessionSecrets(context.Background(), e.backend, sid, "/root/workspace", p.ID, nil); err != nil {
		t.Fatal(err)
	}
	if codeSecretValues(sid) != nil {
		t.Fatal("stale redaction map")
	}
	var cleared bool
	for _, c := range e.backend.ExecCalls() {
		cleared = cleared || (c.SessionID == sid && strings.Contains(strings.Join(c.Spec.Command, " "), "rm -f "+envbuilder.SecretEnvPath))
	}
	if !cleared {
		t.Fatal("old secret files not removed")
	}
	_ = sandbox.ExecSpec{}
}
