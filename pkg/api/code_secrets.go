// code_secrets.go — secrets a Code Cloud project's code needs.
//
// A project declares requirements (name, credential type, where sessions
// receive which field); it never stores values. Each user's value resolves
// like every other runtime credential: their personal credential first, then
// the team's. Delivery is push-only: the daemon writes the env file and the
// declared files into the session over the backend's file channel. Nothing
// goes through SessionSpec.Env, docker run -e or an Exec argv, and no route
// or tool returns a value.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/gorilla/mux"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/fleet"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// CodeSecretStatus is how a requirement resolves for the caller.
type CodeSecretStatus string

const (
	CodeSecretPersonal CodeSecretStatus = "personal"
	CodeSecretTeam     CodeSecretStatus = "team"
	CodeSecretMissing  CodeSecretStatus = "missing"
)

const codeSecretMaxRequirements = 32

var (
	codeSecretNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	codeSecretVarRE  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// codeSecretDeniedVars must never be overridden by a project secret.
	// Variables that change how shells and interpreters start are denied
	// too, as is every LD_* and GIT_* variable (codeSecretVarDenied).
	codeSecretDeniedVars = map[string]bool{
		"PATH": true, "HOME": true, "SHELL": true, "USER": true,
		"LD_PRELOAD": true, "LD_LIBRARY_PATH": true,
		"BASH_ENV": true, "ENV": true, "PROMPT_COMMAND": true,
		"NODE_OPTIONS": true, "PYTHONSTARTUP": true, "PYTHONPATH": true,
		"PERL5OPT": true, "RUBYOPT": true,
	}
	// codeSecretDeniedVarPrefixes deny whole families of variables.
	codeSecretDeniedVarPrefixes = []string{"LD_", "GIT_"}
	// codeSecretTypeFields lists the credential fields each type carries.
	codeSecretTypeFields = map[store.CredentialType][]string{
		store.CredAPIKey:           {"value"},
		store.CredBearer:           {"token"},
		store.CredBasic:            {"username", "password"},
		store.CredPassword:         {"username", "password"},
		store.CredOAuthClientCreds: {"client_id", "client_secret", "token_url", "scope", "auth_url"},
		store.CredRawContent:       {"content"},
	}
	// codeSecretDeniedDirs are system paths a declared file may not land in.
	codeSecretDeniedDirs = []string{envbuilder.SecretDir, "/proc", "/sys", "/dev"}
)

// codeSecretVarDenied reports whether v may not be set by a project secret.
func codeSecretVarDenied(v string) bool {
	if codeSecretDeniedVars[v] {
		return true
	}
	for _, p := range codeSecretDeniedVarPrefixes {
		if strings.HasPrefix(v, p) {
			return true
		}
	}
	return false
}

// codeSecretFieldAllowed reports whether field belongs to type t.
func codeSecretFieldAllowed(t store.CredentialType, field string) bool {
	for _, f := range codeSecretTypeFields[t] {
		if f == field {
			return true
		}
	}
	return false
}

// codeSecretFileMode parses a declared file mode (octal, at most 0644;
// default 0600).
func codeSecretFileMode(s string) (uint32, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0o600, nil
	}
	m, err := strconv.ParseUint(s, 8, 32)
	if err != nil {
		return 0, fmt.Errorf("mode %q is not an octal number", s)
	}
	if m&^0o644 != 0 || m == 0 {
		return 0, fmt.Errorf("mode %q must be at most 0644", s)
	}
	return uint32(m), nil
}

// codeValidateSecretRequirements checks reqs for the given workspace.
func codeValidateSecretRequirements(reqs []store.CodeSecretRequirement, workspace string) error {
	if len(reqs) > codeSecretMaxRequirements {
		return fmt.Errorf("at most %d secrets per project", codeSecretMaxRequirements)
	}
	home := envbuilder.HomeFor(workspace)
	names, vars, paths := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, q := range reqs {
		if !codeSecretNameRE.MatchString(q.Name) || store.IsInternalCredential(q.Name) {
			return fmt.Errorf("secret name %q: use letters, digits, '.', '_' or '-' (up to 64)", q.Name)
		}
		if names[q.Name] {
			return fmt.Errorf("secret %q is declared twice", q.Name)
		}
		names[q.Name] = true
		if _, ok := codeSecretTypeFields[q.Type]; !ok {
			return fmt.Errorf("secret %q: unsupported type %q", q.Name, q.Type)
		}
		if len(q.Description) > 500 {
			return fmt.Errorf("secret %q: description is longer than 500 characters", q.Name)
		}
		if len(q.Env)+len(q.Files) == 0 {
			return fmt.Errorf("secret %q: add an environment variable or a file", q.Name)
		}
		for _, e := range q.Env {
			if !codeSecretVarRE.MatchString(e.Var) || codeSecretVarDenied(e.Var) {
				return fmt.Errorf("secret %q: %q is not an allowed environment variable", q.Name, e.Var)
			}
			if vars[e.Var] {
				return fmt.Errorf("environment variable %s is used twice", e.Var)
			}
			vars[e.Var] = true
			if !codeSecretFieldAllowed(q.Type, e.Field) {
				return fmt.Errorf("secret %q: field %q does not exist on %s credentials", q.Name, e.Field, q.Type)
			}
		}
		for _, f := range q.Files {
			p := strings.TrimSpace(f.Path)
			if !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "~/") {
				return fmt.Errorf("secret %q: file path %q must be absolute or start with ~/", q.Name, f.Path)
			}
			for _, part := range strings.Split(p, "/") {
				if part == ".." {
					return fmt.Errorf("secret %q: file path %q must not contain ..", q.Name, f.Path)
				}
			}
			abs := path.Clean(envbuilder.ExpandHome(p, home))
			if abs == "/" || abs == home || abs == workspace || strings.HasPrefix(abs, strings.TrimSuffix(workspace, "/")+"/") {
				return fmt.Errorf("secret %q: file %q must be outside the repository checkout", q.Name, f.Path)
			}
			for _, d := range codeSecretDeniedDirs {
				if abs == d || strings.HasPrefix(abs, d+"/") {
					return fmt.Errorf("secret %q: file %q is in a reserved directory", q.Name, f.Path)
				}
			}
			if paths[abs] {
				return fmt.Errorf("file %s is used twice", f.Path)
			}
			paths[abs] = true
			if _, err := codeSecretFileMode(f.Mode); err != nil {
				return fmt.Errorf("secret %q: %w", q.Name, err)
			}
			if !codeSecretFieldAllowed(q.Type, f.Field) {
				return fmt.Errorf("secret %q: field %q does not exist on %s credentials", q.Name, f.Field, q.Type)
			}
		}
	}
	return nil
}

// codeCredentialField returns one field of a stored credential.
func codeCredentialField(c *store.Credential, field string) string {
	if c == nil {
		return ""
	}
	switch field {
	case "value":
		return c.Value
	case "token":
		return c.Token
	case "username":
		return c.Username
	case "password":
		return c.Password
	case "client_id":
		return c.ClientID
	case "client_secret":
		return c.ClientSecret
	case "token_url":
		return c.TokenURL
	case "scope":
		return c.Scope
	case "auth_url":
		return c.AuthURL
	case "content":
		return c.Content
	}
	return ""
}

// codeResolvedSecret is one requirement resolved for a user.
type codeResolvedSecret struct {
	Req    store.CodeSecretRequirement
	Status CodeSecretStatus
	cred   *store.Credential
}

// codeSecretComplete reports whether c carries every field q injects.
func codeSecretComplete(q store.CodeSecretRequirement, c *store.Credential) bool {
	if c == nil {
		return false
	}
	for _, e := range q.Env {
		if codeCredentialField(c, e.Field) == "" {
			return false
		}
	}
	for _, f := range q.Files {
		if codeCredentialField(c, f.Field) == "" {
			return false
		}
	}
	return true
}

// codeResolveSecrets resolves reqs: the caller's personal credential of
// the same name wins over the team's, and a team credential is used only
// when no complete personal one exists. A credential missing an injected
// field counts as missing. Nothing is cached. Resolution only reads the
// team store; Code Cloud never writes to it (values are provided into the
// personal store only, see codeProvideStore).
func codeResolveSecrets(ctx context.Context, personal, team store.CredentialStore, reqs []store.CodeSecretRequirement) []codeResolvedSecret {
	out := make([]codeResolvedSecret, 0, len(reqs))
	for _, q := range reqs {
		r := codeResolvedSecret{Req: q, Status: CodeSecretMissing}
		if !store.IsInternalCredential(q.Name) {
			if personal != nil {
				if c := personal.Get(ctx, q.Name); codeSecretComplete(q, c) {
					r.Status, r.cred = CodeSecretPersonal, c
				}
			}
			if r.cred == nil && team != nil {
				if c := team.Get(ctx, q.Name); codeSecretComplete(q, c) {
					r.Status, r.cred = CodeSecretTeam, c
				}
			}
		}
		out = append(out, r)
	}
	return out
}

// codeMissingRequired lists required secrets that did not resolve.
func codeMissingRequired(res []codeResolvedSecret) []string {
	var out []string
	for _, r := range res {
		if r.Req.Required && r.Status == CodeSecretMissing {
			out = append(out, r.Req.Name)
		}
	}
	return out
}

// codeSecretPayload builds what a session receives from the resolved
// secrets, and the values by label for redaction (name/field).
func codeSecretPayload(res []codeResolvedSecret) (*envbuilder.Secrets, map[string]string) {
	s := &envbuilder.Secrets{Env: map[string]string{}}
	labels := map[string]string{}
	for _, r := range res {
		if r.cred == nil {
			continue
		}
		for _, e := range r.Req.Env {
			v := codeCredentialField(r.cred, e.Field)
			s.Env[e.Var] = v
			labels[r.Req.Name+"/"+e.Field] = v
		}
		for _, f := range r.Req.Files {
			v := codeCredentialField(r.cred, f.Field)
			mode, _ := codeSecretFileMode(f.Mode)
			s.Files = append(s.Files, envbuilder.SecretFile{Path: strings.TrimSpace(f.Path), Content: v, Mode: os.FileMode(mode)})
			labels[r.Req.Name+"/"+f.Field] = v
		}
	}
	if len(s.Env) == 0 && len(s.Files) == 0 {
		return nil, labels
	}
	return s, labels
}

// codeSecretStoresOverride replaces request store resolution (tests).
var codeSecretStoresOverride func(r *http.Request) (personal, team store.CredentialStore)

// codeSecretStores returns the caller's personal and team credential stores.
// Outside platform mode the single store serves as both.
func codeSecretStores(r *http.Request) (personal, team store.CredentialStore) {
	if codeSecretStoresOverride != nil {
		return codeSecretStoresOverride(r)
	}
	return effectivePersonalCredentialStore(r), effectiveTeamCredentialStore(r)
}

// codeJobSecretStoresFn returns the stores a pipeline job resolves with:
// the context's Services (a request's personal + team stores, or only the
// team store for background refresh jobs).
var codeJobSecretStoresFn = func(ctx context.Context) (personal, team store.CredentialStore) {
	if svc := store.FromContext(ctx); svc != nil {
		return svc.PersonalCredentials, svc.Credentials
	}
	return nil, nil
}

// codeSessionSecrets maps a session to the values pushed into it (label ->
// value) for chat redaction. Cleared on session delete.
var codeSessionSecrets sync.Map

// codeSecretValues returns the redaction map of a session.
func codeSecretValues(sessionID string) map[string]string {
	v, ok := codeSessionSecrets.Load(sessionID)
	if !ok {
		return nil
	}
	return v.(map[string]string)
}

// codeSecretMountScript tries to put the secret dir on tmpfs (kept off the
// overlay). It fails without CAP_SYS_ADMIN; the caller falls back.
const codeSecretMountScript = "mkdir -p " + envbuilder.SecretDir + " && (grep -qs ' " + envbuilder.SecretDir + " ' /proc/mounts || mount -t tmpfs -o mode=0700,size=8m tmpfs " + envbuilder.SecretDir + ")"

func codeSessionExec(ctx context.Context, b sandbox.Backend, sessionID string) func(string) error {
	return func(script string) error {
		res, err := b.Exec(ctx, sessionID, sandbox.ExecSpec{Command: []string{"sh", "-c", script}})
		if err != nil {
			return err
		}
		if res != nil && res.ExitCode != 0 {
			return fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
		}
		return nil
	}
}

// codePushSessionSecrets pushes payload into a running session and records
// the values for redaction. Values travel only through PushFile.
func codePushSessionSecrets(ctx context.Context, b sandbox.Backend, sessionID, workspace, projectID string, res []codeResolvedSecret) error {
	payload, labels := codeSecretPayload(res)
	if payload == nil {
		codeSessionSecrets.Delete(sessionID)
		// Clear values from an earlier push (a removed or renamed secret).
		_ = codeSessionExec(ctx, b, sessionID)("rm -f " + envbuilder.SecretEnvPath + " " + envbuilder.SecretFilesDir + "/* 2>/dev/null; true")
		return nil
	}
	exec := codeSessionExec(ctx, b, sessionID)
	if err := exec(codeSecretMountScript); err != nil {
		slog.Warn("code secrets: tmpfs unavailable, using the container filesystem", "session", sessionID, "error", err)
	}
	if err := envbuilder.ApplySecrets(ctx, b, sessionID, workspace, payload, exec); err != nil {
		return err
	}
	for _, r := range res {
		if r.cred == nil {
			continue
		}
		for _, e := range r.Req.Env {
			fleet.LogInjectionAudit("code:"+projectID, sessionID, r.Req.Name, "env", e.Var, "")
		}
		for _, f := range r.Req.Files {
			fleet.LogInjectionAudit("code:"+projectID, sessionID, r.Req.Name, "file", f.Path, "raw")
		}
	}
	codeSessionSecrets.Store(sessionID, labels)
	return nil
}

// codePushProjectSecrets resolves p's secrets for the request's user and
// pushes them into sessionID (optional missing secrets are skipped).
func codePushProjectSecrets(ctx context.Context, r *http.Request, pool sandbox.ToolNodePool, p *store.CodeProject, sessionID string) error {
	if p == nil || len(p.SecretRequirements) == 0 {
		codeSessionSecrets.Delete(sessionID)
		return nil
	}
	personal, team := codeSecretStores(r)
	res := codeResolveSecrets(ctx, personal, team, p.SecretRequirements)
	return codePushSessionSecrets(ctx, pool.GetBackend(), sessionID, codeWorkspace(pool), p.ID, res)
}

// codeCloudSessionSecrets returns the values to redact in a Code Cloud chat
// turn. After a daemon restart the map is empty: re-push to recover it.
func codeCloudSessionSecrets(r *http.Request, codeCloud bool, pool sandbox.ToolNodePool, sessionID string) map[string]string {
	if !codeCloud || pool == nil || pool.GetBackend() == nil {
		return nil
	}
	if v := codeSecretValues(sessionID); len(v) > 0 {
		return v
	}
	p := codeBoundProject(r, sessionID)
	if p == nil || len(p.SecretRequirements) == 0 {
		return nil
	}
	if err := codePushProjectSecrets(r.Context(), r, pool, p, sessionID); err != nil {
		slog.Warn("code secrets: re-push", "session", sessionID, "error", err)
	}
	return codeSecretValues(sessionID)
}

// codeRequireProjectSecrets writes 412 and returns false when a required
// secret does not resolve for the caller.
func codeRequireProjectSecrets(w http.ResponseWriter, r *http.Request, p *store.CodeProject) bool {
	if p == nil || len(p.SecretRequirements) == 0 {
		return true
	}
	personal, team := codeSecretStores(r)
	missing := codeMissingRequired(codeResolveSecrets(r.Context(), personal, team, p.SecretRequirements))
	if len(missing) == 0 {
		return true
	}
	respondJSON(w, http.StatusPreconditionFailed, map[string]any{
		"error":          "Provide the required secrets in Project settings",
		"missingSecrets": missing,
	})
	return false
}

// codeJobSecrets resolves the secrets a pipeline job's prover receives.
// Skipped lists requirements the job's stores could not resolve.
func codeJobSecrets(ctx context.Context, p *store.CodeProject) (payload *envbuilder.Secrets, values []string, skipped []string) {
	if len(p.SecretRequirements) == 0 {
		return nil, nil, nil
	}
	personal, team := codeJobSecretStoresFn(ctx)
	res := codeResolveSecrets(ctx, personal, team, p.SecretRequirements)
	for _, r := range res {
		if r.Status == CodeSecretMissing {
			skipped = append(skipped, r.Req.Name)
		}
	}
	payload, labels := codeSecretPayload(res)
	for _, v := range labels {
		if v != "" {
			values = append(values, v)
		}
	}
	values = append(values, payload.SecretValues()...)
	return payload, values, skipped
}

// CodeSecretView is one requirement with the caller's status. It never
// carries a value.
type CodeSecretView struct {
	store.CodeSecretRequirement
	Status CodeSecretStatus `json:"status"`
	// Fields are the credential fields the type stores (for the provide form).
	Fields []string `json:"fields"`
}

// CodeProjectSecretsResponse is GET /api/code/projects/{id}/secrets.
type CodeProjectSecretsResponse struct {
	Requirements []CodeSecretView `json:"requirements"`
	// Missing lists required secrets the caller cannot resolve.
	Missing []string `json:"missing"`
}

func codeSecretsResponse(r *http.Request, p *store.CodeProject) CodeProjectSecretsResponse {
	personal, team := codeSecretStores(r)
	res := codeResolveSecrets(r.Context(), personal, team, p.SecretRequirements)
	out := CodeProjectSecretsResponse{Requirements: []CodeSecretView{}, Missing: []string{}}
	for _, x := range res {
		out.Requirements = append(out.Requirements, CodeSecretView{CodeSecretRequirement: x.Req, Status: x.Status, Fields: codeSecretTypeFields[x.Req.Type]})
	}
	out.Missing = append(out.Missing, codeMissingRequired(res)...)
	return out
}

// CodeProjectSecretsHandler handles GET /api/code/projects/{id}/secrets.
func CodeProjectSecretsHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	respondJSON(w, http.StatusOK, codeSecretsResponse(r, p))
}

// codeNormalizeRequirements trims and defaults requirements.
func codeNormalizeRequirements(reqs []store.CodeSecretRequirement) []store.CodeSecretRequirement {
	out := make([]store.CodeSecretRequirement, 0, len(reqs))
	for _, q := range reqs {
		q.Name = strings.TrimSpace(q.Name)
		q.Description = strings.TrimSpace(q.Description)
		for i := range q.Env {
			q.Env[i].Var = strings.TrimSpace(q.Env[i].Var)
		}
		for i := range q.Files {
			q.Files[i].Path = strings.TrimSpace(q.Files[i].Path)
			q.Files[i].Mode = strings.TrimSpace(q.Files[i].Mode)
		}
		out = append(out, q)
	}
	return out
}

// codeSaveRequirements validates and stores reqs on project id.
func codeSaveRequirements(ctx context.Context, ps store.CodeProjectStore, id, workspace string, reqs []store.CodeSecretRequirement) (*store.CodeProject, error) {
	reqs = codeNormalizeRequirements(reqs)
	if err := codeValidateSecretRequirements(reqs, workspace); err != nil {
		return nil, fmt.Errorf("%w: %v", errCodeSecretInvalid, err)
	}
	cur, err := ps.GetProject(ctx, id)
	if err != nil {
		return nil, err
	}
	cur.SecretRequirements = reqs
	if err := ps.UpdateProject(ctx, cur); err != nil {
		return nil, err
	}
	return cur, nil
}

var errCodeSecretInvalid = errors.New("invalid secret requirements")

// CodeProjectSecretsSaveHandler handles PUT /api/code/projects/{id}/secrets
// {requirements}: any team member may declare what the project needs.
func CodeProjectSecretsSaveHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	var req struct {
		Requirements []store.CodeSecretRequirement `json:"requirements"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	ws := CodeCloudWorkspaceFor("")
	if pool, err := codeSandboxPool(r); err == nil {
		ws = codeWorkspace(pool)
	}
	updated, err := codeSaveRequirements(r.Context(), ps, p.ID, ws, req.Requirements)
	if errors.Is(err, errCodeSecretInvalid) {
		respondError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), errCodeSecretInvalid.Error()+": "))
		return
	}
	if err != nil {
		slog.Warn("code secrets: save requirements", "project", p.ID, "error", err)
		respondError(w, http.StatusInternalServerError, "Could not save the secret requirements")
		return
	}
	respondJSON(w, http.StatusOK, codeSecretsResponse(r, updated))
}

// codeProvideStore is where a provided value is saved: the caller's
// personal store. Code Cloud never writes to the team credential store:
// in platform mode (or with a test override) a missing personal store
// returns nil. Only outside platform mode, where the single local store
// serves as both personal and team, is that store returned.
func codeProvideStore(r *http.Request) store.CredentialStore {
	personal, team := codeSecretStores(r)
	if personal != nil {
		return personal
	}
	if !isPlatformMode(r) && codeSecretStoresOverride == nil {
		return team
	}
	return nil
}

// CodeProjectSecretProvideHandler handles PUT
// /api/code/projects/{id}/secrets/{name}/value {fields}: stores the
// caller's personal credential for a declared secret (write-only) and
// re-pushes it into the caller's running sessions of the project.
func CodeProjectSecretProvideHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	name := mux.Vars(r)["name"]
	var req *store.CodeSecretRequirement
	for i := range p.SecretRequirements {
		if p.SecretRequirements[i].Name == name {
			req = &p.SecretRequirements[i]
		}
	}
	if req == nil {
		respondError(w, http.StatusNotFound, "This project does not declare that secret")
		return
	}
	var body struct {
		Fields map[string]string `json:"fields"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	cred := &store.Credential{Type: req.Type}
	for k, v := range body.Fields {
		if !codeSecretFieldAllowed(req.Type, k) {
			respondError(w, http.StatusBadRequest, fmt.Sprintf("field %q does not exist on %s credentials", k, req.Type))
			return
		}
		codeSetCredentialField(cred, k, v)
	}
	if !codeSecretComplete(*req, cred) {
		respondError(w, http.StatusBadRequest, "Fill in every field this secret needs")
		return
	}
	cs := codeProvideStore(r)
	if cs == nil {
		respondError(w, http.StatusConflict, "No personal credential store is available")
		return
	}
	if err := cs.Set(r.Context(), name, cred); err != nil {
		respondError(w, http.StatusInternalServerError, "Failed to save credential: "+err.Error())
		return
	}
	codeRepushUserSessions(r, ps, p)
	respondJSON(w, http.StatusOK, codeSecretsResponse(r, p))
}

func codeSetCredentialField(c *store.Credential, field, v string) {
	switch field {
	case "value":
		c.Value = v
	case "token":
		c.Token = v
	case "username":
		c.Username = v
	case "password":
		c.Password = v
	case "client_id":
		c.ClientID = v
	case "client_secret":
		c.ClientSecret = v
	case "token_url":
		c.TokenURL = v
	case "scope":
		c.Scope = v
	case "auth_url":
		c.AuthURL = v
	case "content":
		c.Content = v
	}
}

// codeRepushUserSessions pushes p's secrets into the caller's sessions of
// the project (stopped containers fail and pick them up on resume).
func codeRepushUserSessions(r *http.Request, ps store.CodeProjectStore, p *store.CodeProject) {
	pool, err := codeSandboxPool(r)
	if err != nil {
		return
	}
	bindings, err := ps.ListBindings(r.Context(), p.ID)
	if err != nil {
		return
	}
	// Only the caller's own sessions receive the caller's secrets; a
	// binding with an unknown owner is never pushed to.
	uid := effectiveUserID(r)
	if uid == "" {
		return
	}
	for _, b := range bindings {
		if b.UserID != uid {
			continue
		}
		ctx, cancel := context.WithTimeout(r.Context(), codeShortStepTimeout)
		if err := codePushProjectSecrets(ctx, r, pool, p, b.SessionID); err != nil {
			slog.Info("code secrets: re-push skipped", "session", b.SessionID, "error", err)
		}
		cancel()
	}
}

// CodeSecretDeclareArgs is the project_secret_declare tool input. It
// declares a requirement only; values are never accepted.
type CodeSecretDeclareArgs struct {
	Name        string                 `json:"name" jsonschema:"Credential name, e.g. sap-aicore (letters, digits, . _ -)"`
	Type        string                 `json:"type" jsonschema:"One of api_key, bearer, basic, password, oauth_client_credentials, raw_content"`
	Description string                 `json:"description,omitempty" jsonschema:"What the secret is for and where to get it"`
	Required    bool                   `json:"required" jsonschema:"Sessions cannot start without it"`
	Env         []store.CodeSecretEnv  `json:"env,omitempty" jsonschema:"Environment variables to set: var and the credential field"`
	Files       []store.CodeSecretFile `json:"files,omitempty" jsonschema:"Files to write: absolute or ~/ path outside the repository, the credential field and optional mode"`
}

// codeSecretDeclareTool lets the environment/checks agent declare a needed
// secret on the project.
func codeSecretDeclareTool(ps store.CodeProjectStore, projectID, workspace string) (tool.Tool, error) {
	return functiontool.New(functiontool.Config{
		Name: "project_secret_declare",
		Description: "Declare a secret this project's code needs (API key, password, OAuth client, credentials file) and where sessions receive it (environment variables and/or files). " +
			"It records only the requirement — never pass or write values. The user provides the value in Project settings → Required secrets; it then appears in this session on the next tool call (restart services with service_restart). Calling it again with the same name replaces the declaration.",
	}, func(ctx tool.Context, a CodeSecretDeclareArgs) (map[string]any, error) {
		cur, err := ps.GetProject(ctx, projectID)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		next := store.CodeSecretRequirement{Name: a.Name, Type: store.CredentialType(a.Type), Description: a.Description, Required: a.Required, Env: a.Env, Files: a.Files}
		reqs := make([]store.CodeSecretRequirement, 0, len(cur.SecretRequirements)+1)
		replaced := false
		for _, q := range cur.SecretRequirements {
			if q.Name == strings.TrimSpace(a.Name) {
				q, replaced = next, true
			}
			reqs = append(reqs, q)
		}
		if !replaced {
			reqs = append(reqs, next)
		}
		if _, err := codeSaveRequirements(ctx, ps, projectID, workspace, reqs); err != nil {
			return map[string]any{"ok": false, "error": strings.TrimPrefix(err.Error(), errCodeSecretInvalid.Error()+": ")}, nil
		}
		return map[string]any{"ok": true, "status": "declared; ask the user to provide it in Project settings → Required secrets"}, nil
	})
}

func registerCodeSecretRoutes(router *mux.Router) {
	router.HandleFunc("/api/code/projects/{id}/secrets", CodeProjectSecretsHandler).Methods("GET")
	router.HandleFunc("/api/code/projects/{id}/secrets", CodeProjectSecretsSaveHandler).Methods("PUT")
	router.HandleFunc("/api/code/projects/{id}/secrets/{name}/value", CodeProjectSecretProvideHandler).Methods("PUT")
}
