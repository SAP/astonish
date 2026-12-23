package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
)

// recoverFakeProjects holds process records for the recovery sweep.
type recoverFakeProjects struct {
	store.CodeProjectStore
	mu       sync.Mutex
	recs     map[string]*store.CodeProcessRecord
	bindings map[string]*store.CodeSessionBinding
}

func (f *recoverFakeProjects) ListRecoverableProcesses(_ context.Context, now time.Time, _ int) ([]*store.CodeSessionBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*store.CodeSessionBinding
	for id, rec := range f.recs {
		if rec.LeaseOwner != "" && rec.LeaseUntil != nil && rec.LeaseUntil.After(now) {
			continue
		}
		out = append(out, f.bindings[id])
	}
	return out, nil
}

func (f *recoverFakeProjects) GetProcess(_ context.Context, id string) (*store.CodeProcessRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec := f.recs[id]
	if rec == nil {
		return nil, nil
	}
	cp := *rec
	return &cp, nil
}

func (f *recoverFakeProjects) CASProcess(_ context.Context, id string, expect int64, rec store.CodeProcessRecord) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur := f.recs[id]
	if cur == nil || cur.Rev != expect {
		return 0, store.ErrCodeProcessConflict
	}
	rec.Rev = expect + 1
	rec.LeaseOwner, rec.LeaseUntil = cur.LeaseOwner, cur.LeaseUntil
	f.recs[id] = &rec
	return rec.Rev, nil
}

func (f *recoverFakeProjects) AcquireProcessLease(_ context.Context, id, owner string, until time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec := f.recs[id]
	if rec == nil {
		return store.ErrCodeProjectNotFound
	}
	if rec.LeaseOwner != "" && rec.LeaseOwner != owner && rec.LeaseUntil != nil && rec.LeaseUntil.After(time.Now()) {
		return store.ErrCodeProcessLeased
	}
	rec.LeaseOwner, rec.LeaseUntil = owner, &until
	return nil
}

func (f *recoverFakeProjects) ReleaseProcessLease(_ context.Context, id, owner string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rec := f.recs[id]; rec != nil && rec.LeaseOwner == owner {
		rec.LeaseOwner, rec.LeaseUntil = "", nil
	}
	return nil
}

func (f *recoverFakeProjects) status(t *testing.T, id string) (process.RunStatus, string) {
	t.Helper()
	rec, _ := f.GetProcess(context.Background(), id)
	run, err := process.DecodeRun(rec.Run)
	if err != nil {
		t.Fatal(err)
	}
	return run.Status, run.Error
}

type recoverFakeTeams struct {
	store.TeamManagementStore
	members map[string]bool // "user/team"
}

func (f recoverFakeTeams) IsTeamMember(_ context.Context, user, team string) (bool, error) {
	return f.members[user+"/"+team], nil
}

type recoverFakeOrgStore struct {
	ccFakeOrgStore
	teams recoverFakeTeams
}

func (f recoverFakeOrgStore) Teams() store.TeamManagementStore { return f.teams }

type recoverFakeBackend struct {
	ccFakeBackend
	org recoverFakeOrgStore
}

func (f recoverFakeBackend) ForOrg(string) (store.OrgDataStore, error) { return f.org, nil }

func recoverRunJSON(t *testing.T, status process.RunStatus, owner *process.RunOwner) json.RawMessage {
	t.Helper()
	p, err := process.Builtin(process.DefaultPackID)
	if err != nil {
		t.Fatal(err)
	}
	run := process.NewRun(p, "r", "x", p.Tracks[0].ID, nil, "f", time.Now())
	run.Status, run.Owner = status, owner
	raw, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type recoverCall struct {
	session string
	user    string
	org     string
	team    string
	auth    execution.AuthMethod
	tenant  bool
}

func newRecoverFixture(t *testing.T, members map[string]bool) (*recoverFakeProjects, codeCloudRecoverDeps, *[]recoverCall) {
	t.Helper()
	past := time.Now().Add(-time.Minute)
	future := time.Now().Add(time.Minute)
	ps := &recoverFakeProjects{recs: map[string]*store.CodeProcessRecord{}, bindings: map[string]*store.CodeSessionBinding{}}
	add := func(id string, status process.RunStatus, owner *process.RunOwner, leaseUntil *time.Time) {
		ps.recs[id] = &store.CodeProcessRecord{Run: recoverRunJSON(t, status, owner), Rev: 1, LeaseOwner: "dead-pod", LeaseUntil: leaseUntil}
		ps.bindings[id] = &store.CodeSessionBinding{SessionID: id, UserID: "u1", Role: store.CodeSessionProject}
	}
	add("expired", process.RunRunning, &process.RunOwner{UserID: "u1", OrgSlug: "acme", TeamSlug: "general"}, &past)
	add("legacy-owner", process.RunRunning, nil, &past)
	add("live", process.RunRunning, nil, &future)
	add("paused", process.RunPaused, nil, &past)
	add("waiting", process.RunWaitingUser, nil, &past)
	add("removed", process.RunRunning, &process.RunOwner{UserID: "gone", OrgSlug: "acme", TeamSlug: "general"}, &past)

	org := recoverFakeOrgStore{teams: recoverFakeTeams{members: members}}
	org.ts = map[string]ccFakeTeamStore{"general": {projects: ps}}
	backend := recoverFakeBackend{org: org}
	var mu sync.Mutex
	var calls []recoverCall
	deps := codeCloudRecoverDeps{
		teams: func(context.Context) ([]entstore.TeamSandboxStoreTarget, error) {
			return []entstore.TeamSandboxStoreTarget{{OrgSlug: "acme", TeamSlug: "general"}}, nil
		},
		backend:      backend,
		baseServices: &store.Services{Mode: store.ModePlatform},
		tenantMW: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// The real middleware builds request-scoped stores from the
				// tenant context; the fake only checks it is there.
				svc := store.FromRequest(r)
				tc := store.TenantContextFrom(r.Context())
				if svc == nil || tc == nil {
					t.Error("recovery request lacks services or tenant")
				}
				next.ServeHTTP(w, r)
			})
		},
		recover: func(r *http.Request, id string) api.CodeRecoverOutcome {
			p, _ := execution.PrincipalFromContext(r.Context())
			tc := store.TenantContextFrom(r.Context())
			mu.Lock()
			calls = append(calls, recoverCall{session: id, user: p.Subject, org: p.OrgSlug, team: p.TeamSlug, auth: p.Authentication, tenant: tc != nil && tc.UserID == p.Subject})
			mu.Unlock()
			return api.CodeRecoverRecovered
		},
	}
	return ps, deps, &calls
}

func TestCodeCloudRecoverPicksOnlyExpired(t *testing.T) {
	_, deps, calls := newRecoverFixture(t, map[string]bool{"u1/general": true, "gone/general": true})
	tickCodeCloudRecover(context.Background(), deps, log.New(io.Discard, "", 0))
	got := map[string]bool{}
	for _, c := range *calls {
		got[c.session] = true
	}
	if len(got) != 3 || !got["expired"] || !got["legacy-owner"] || !got["removed"] {
		t.Fatalf("recovered %v (live, paused and waiting runs must be left alone)", got)
	}
}

func TestCodeCloudRecoverRevokesNonMember(t *testing.T) {
	ps, deps, calls := newRecoverFixture(t, map[string]bool{"u1/general": true})
	tickCodeCloudRecover(context.Background(), deps, log.New(io.Discard, "", 0))
	for _, c := range *calls {
		if c.session == "removed" {
			t.Fatal("a run whose owner left the team was recovered")
		}
	}
	status, reason := ps.status(t, "removed")
	if status != process.RunInterrupted || reason != "recovery refused: the owner is no longer a member of the team" {
		t.Fatalf("status %s reason %q", status, reason)
	}
}

func TestCodeCloudRecoverBuildsOwnerScopedRequest(t *testing.T) {
	_, deps, calls := newRecoverFixture(t, map[string]bool{"u1/general": true, "gone/general": true})
	tickCodeCloudRecover(context.Background(), deps, log.New(io.Discard, "", 0))
	for _, c := range *calls {
		if c.auth != execution.AuthMethodCodeRecovery || c.org != "acme" || c.team != "general" || !c.tenant {
			t.Fatalf("call %+v", c)
		}
		want := "u1"
		if c.session == "removed" {
			want = "gone"
		}
		if c.user != want {
			t.Fatalf("session %s recovered as %q, want %q", c.session, c.user, want)
		}
	}
}

func TestCodeCloudRecoverDisabledAtZero(t *testing.T) {
	t.Setenv("ASTONISH_CODE_TEST_ROUTES", "1")
	t.Setenv(codeCloudRecoverEnvVar, "0")
	if got := codeCloudRecoverInterval(); got != 0 {
		t.Fatalf("interval = %s", got)
	}
	t.Setenv(codeCloudRecoverEnvVar, "2s")
	if got := codeCloudRecoverInterval(); got != 2*time.Second {
		t.Fatalf("interval = %s", got)
	}
	// Without test routes the knob is ignored.
	t.Setenv("ASTONISH_CODE_TEST_ROUTES", "")
	if got := codeCloudRecoverInterval(); got != codeCloudRecoverDefault {
		t.Fatalf("interval without test routes = %s", got)
	}
	_, deps, calls := newRecoverFixture(t, map[string]bool{"u1/general": true})
	done := make(chan struct{})
	go func() { runCodeCloudRecover(context.Background(), deps, 0, log.New(io.Discard, "", 0)); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("a zero interval did not disable the loop")
	}
	if len(*calls) != 0 {
		t.Fatal("disabled loop recovered runs")
	}
}

// A panic while recovering one run is contained: the sweep logs it and
// still recovers the other runs (a bad row must not crash every pod).
func TestCodeCloudRecoverContainsPanic(t *testing.T) {
	_, deps, calls := newRecoverFixture(t, map[string]bool{"u1/general": true, "gone/general": true})
	inner := deps.recover
	deps.recover = func(r *http.Request, id string) api.CodeRecoverOutcome {
		if id == "expired" {
			panic("bad record")
		}
		return inner(r, id)
	}
	var buf strings.Builder
	tickCodeCloudRecover(context.Background(), deps, log.New(&buf, "", 0))
	if !strings.Contains(buf.String(), "panic: bad record") {
		t.Fatalf("panic not logged: %q", buf.String())
	}
	if len(*calls) != 2 {
		t.Fatalf("other runs not recovered: %+v", *calls)
	}
}
