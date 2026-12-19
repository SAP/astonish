package entstore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// newCodeProjectTestTeams provisions a SQLite platform store with one org and
// two teams ("alpha", "beta") and returns their CodeProject stores.
func newCodeProjectTestTeams(t *testing.T) (context.Context, store.CodeProjectStore, store.CodeProjectStore) {
	t.Helper()
	ctx := context.Background()
	s := newSQLitePlatformStoreForSessionIDs(t, ctx)
	orgID := uuid.NewString()
	if err := s.Organizations().Create(ctx, &store.Organization{ID: orgID, Name: "Code", Slug: "code", Status: "active"}); err != nil {
		t.Fatalf("create organization: %v", err)
	}
	if err := s.ProvisionOrg(ctx, orgID, "code"); err != nil {
		t.Fatalf("provision organization: %v", err)
	}
	orgStore, err := s.ForOrg("code")
	if err != nil {
		t.Fatalf("open organization: %v", err)
	}
	for _, slug := range []string{"alpha", "beta"} {
		team := &store.Team{ID: uuid.NewString(), Name: slug, Slug: slug, SchemaName: teamSchemaName(slug)}
		if err := orgStore.Teams().CreateTeam(ctx, team); err != nil {
			t.Fatalf("create team %s: %v", slug, err)
		}
		if err := orgStore.ProvisionTeam(ctx, slug); err != nil {
			t.Fatalf("provision team %s: %v", slug, err)
		}
	}
	a := orgStore.ForTeam("alpha").CodeProjects()
	b := orgStore.ForTeam("beta").CodeProjects()
	if a == nil || b == nil {
		t.Fatalf("CodeProjects() returned nil store")
	}
	return ctx, a, b
}

func newTestCodeProject(slug string) *store.CodeProject {
	return &store.CodeProject{
		Slug:            slug,
		Name:            "Project " + slug,
		RepoOwner:       "octo",
		RepoName:        slug,
		RepoURL:         "https://github.com/octo/" + slug,
		CloneURL:        "https://github.com/octo/" + slug + ".git",
		Private:         true,
		OriginSessionID: "sess-origin-" + slug,
		CreatedBy:       "user-1",
	}
}

func TestCodeProjectCRUD(t *testing.T) {
	ctx, cp, _ := newCodeProjectTestTeams(t)

	p := newTestCodeProject("demo")
	if err := cp.CreateProject(ctx, p); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if p.ID == "" || p.CreatedAt.IsZero() {
		t.Fatalf("CreateProject did not fill ID/CreatedAt: %+v", p)
	}
	if p.Status != store.CodeProjectPublishing || p.DefaultBranch != "main" || p.CurrentEnv != 0 {
		t.Fatalf("unexpected defaults: status=%q branch=%q env=%d", p.Status, p.DefaultBranch, p.CurrentEnv)
	}

	got, err := cp.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if got.Slug != "demo" || got.RepoOwner != "octo" || !got.Private || got.OriginSessionID != "sess-origin-demo" || got.CreatedBy != "user-1" {
		t.Fatalf("GetProject mismatch: %+v", got)
	}

	now := time.Now().UTC().Truncate(time.Second)
	got.Status = store.CodeProjectReady
	got.CurrentEnv = 1
	got.Name = "Renamed"
	got.Publish = store.CodePublishState{
		TargetVersion: 1,
		CommitSHA:     "abc123",
		Steps: []store.CodePublishStep{
			{ID: store.CodeStepCreateRepo, Status: store.CodeStepDone, StartedAt: &now, FinishedAt: &now},
			{ID: store.CodeStepPush, Status: store.CodeStepFailed, Log: "boom", Error: "push failed"},
		},
	}
	if err := cp.UpdateProject(ctx, got); err != nil {
		t.Fatalf("UpdateProject: %v", err)
	}
	again, err := cp.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatalf("GetProject after update: %v", err)
	}
	if again.Status != store.CodeProjectReady || again.CurrentEnv != 1 || again.Name != "Renamed" {
		t.Fatalf("update not persisted: %+v", again)
	}
	if again.Publish.TargetVersion != 1 || again.Publish.CommitSHA != "abc123" || len(again.Publish.Steps) != 2 {
		t.Fatalf("publish state round-trip mismatch: %+v", again.Publish)
	}
	s0, s1 := again.Publish.Steps[0], again.Publish.Steps[1]
	if s0.ID != store.CodeStepCreateRepo || s0.Status != store.CodeStepDone || s0.StartedAt == nil || !s0.StartedAt.Equal(now) {
		t.Fatalf("step 0 mismatch: %+v", s0)
	}
	if s1.ID != store.CodeStepPush || s1.Status != store.CodeStepFailed || s1.Log != "boom" || s1.Error != "push failed" {
		t.Fatalf("step 1 mismatch: %+v", s1)
	}

	list, err := cp.ListProjects(ctx)
	if err != nil || len(list) != 1 || list[0].ID != p.ID {
		t.Fatalf("ListProjects = %v, %v", list, err)
	}

	if err := cp.PutEnvVersion(ctx, &store.CodeEnvVersion{ProjectID: p.ID, Version: 1}); err != nil {
		t.Fatalf("PutEnvVersion: %v", err)
	}
	if err := cp.BindSession(ctx, &store.CodeSessionBinding{SessionID: "s1", ProjectID: p.ID, EnvVersion: 1, Role: store.CodeSessionOrigin}); err != nil {
		t.Fatalf("BindSession: %v", err)
	}
	if err := cp.DeleteProject(ctx, p.ID); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	if _, err := cp.GetProject(ctx, p.ID); !errors.Is(err, store.ErrCodeProjectNotFound) {
		t.Fatalf("GetProject after delete err = %v, want ErrCodeProjectNotFound", err)
	}
	if vs, err := cp.ListEnvVersions(ctx, p.ID); err != nil || len(vs) != 0 {
		t.Fatalf("env versions after delete = %v, %v", vs, err)
	}
	if b, err := cp.GetBinding(ctx, "s1"); err != nil || b != nil {
		t.Fatalf("binding after delete = %+v, %v", b, err)
	}
	if err := cp.DeleteProject(ctx, p.ID); !errors.Is(err, store.ErrCodeProjectNotFound) {
		t.Fatalf("second DeleteProject err = %v", err)
	}
	if err := cp.UpdateProject(ctx, again); !errors.Is(err, store.ErrCodeProjectNotFound) {
		t.Fatalf("UpdateProject missing err = %v", err)
	}
	if _, err := cp.GetProject(ctx, "not-a-uuid"); !errors.Is(err, store.ErrCodeProjectNotFound) {
		t.Fatalf("GetProject invalid id err = %v", err)
	}
}

func TestCodeProjectSlugUnique(t *testing.T) {
	ctx, cp, _ := newCodeProjectTestTeams(t)
	if err := cp.CreateProject(ctx, newTestCodeProject("dup")); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	other := newTestCodeProject("dup")
	other.RepoName = "different"
	if err := cp.CreateProject(ctx, other); !errors.Is(err, store.ErrCodeProjectExists) {
		t.Fatalf("duplicate slug err = %v, want ErrCodeProjectExists", err)
	}
	sameRepo := newTestCodeProject("other-slug")
	sameRepo.RepoName = "dup"
	if err := cp.CreateProject(ctx, sameRepo); !errors.Is(err, store.ErrCodeProjectExists) {
		t.Fatalf("duplicate repo err = %v, want ErrCodeProjectExists", err)
	}
}

func TestCodeEnvVersionUpsertAndList(t *testing.T) {
	ctx, cp, _ := newCodeProjectTestTeams(t)
	p := newTestCodeProject("env")
	if err := cp.CreateProject(ctx, p); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if _, err := cp.GetEnvVersion(ctx, p.ID, 1); !errors.Is(err, store.ErrCodeProjectNotFound) {
		t.Fatalf("missing env version err = %v", err)
	}

	v1 := &store.CodeEnvVersion{ProjectID: p.ID, Version: 1, TemplateSlug: "code-env-env-v1", CommitSHA: "c1", EnvYAMLHash: "h1"}
	if err := cp.PutEnvVersion(ctx, v1); err != nil {
		t.Fatalf("PutEnvVersion v1: %v", err)
	}
	if v1.ID == "" || v1.Status != store.CodeEnvBuilding {
		t.Fatalf("v1 defaults: %+v", v1)
	}
	firstID := v1.ID

	proven := time.Now().UTC().Truncate(time.Second)
	v1.Status = store.CodeEnvProven
	v1.LayerID = "sha256:layer1"
	v1.LayerChain = []string{"base", "sha256:layer1"}
	v1.SizeBytes = 4096
	v1.ProofLog = "ok"
	v1.ProvenAt = &proven
	v1.ID = ""
	if err := cp.PutEnvVersion(ctx, v1); err != nil {
		t.Fatalf("PutEnvVersion v1 upsert: %v", err)
	}
	if v1.ID != firstID {
		t.Fatalf("upsert created new row: %s != %s", v1.ID, firstID)
	}
	if err := cp.PutEnvVersion(ctx, &store.CodeEnvVersion{ProjectID: p.ID, Version: 2, CommitSHA: "c2"}); err != nil {
		t.Fatalf("PutEnvVersion v2: %v", err)
	}

	got, err := cp.GetEnvVersion(ctx, p.ID, 1)
	if err != nil {
		t.Fatalf("GetEnvVersion: %v", err)
	}
	if got.Status != store.CodeEnvProven || got.LayerID != "sha256:layer1" || len(got.LayerChain) != 2 || got.LayerChain[1] != "sha256:layer1" ||
		got.SizeBytes != 4096 || got.ProofLog != "ok" || got.ProvenAt == nil || !got.ProvenAt.Equal(proven) ||
		got.CommitSHA != "c1" || got.EnvYAMLHash != "h1" || got.TemplateSlug != "code-env-env-v1" {
		t.Fatalf("GetEnvVersion mismatch: %+v", got)
	}

	list, err := cp.ListEnvVersions(ctx, p.ID)
	if err != nil {
		t.Fatalf("ListEnvVersions: %v", err)
	}
	if len(list) != 2 || list[0].Version != 1 || list[1].Version != 2 {
		t.Fatalf("ListEnvVersions = %+v", list)
	}
	if err := cp.PutEnvVersion(ctx, &store.CodeEnvVersion{ProjectID: p.ID, Version: 0}); err == nil {
		t.Fatalf("PutEnvVersion version 0 should fail")
	}
}

func TestCodeProjectImportFieldsRoundTrip(t *testing.T) {
	ctx, cp, _ := newCodeProjectTestTeams(t)

	legacy := newTestCodeProject("legacy")
	if err := cp.CreateProject(ctx, legacy); err != nil {
		t.Fatalf("CreateProject legacy: %v", err)
	}
	if legacy.Source != store.CodeSourcePublish || legacy.RemoteSHA != "" || legacy.CheckedAt != nil {
		t.Fatalf("legacy defaults: source=%q remote=%q checked=%v", legacy.Source, legacy.RemoteSHA, legacy.CheckedAt)
	}
	if legacy.Publish.EffectiveKind() != store.CodeJobPublish {
		t.Fatalf("legacy EffectiveKind = %q", legacy.Publish.EffectiveKind())
	}

	checked := time.Now().UTC().Truncate(time.Second)
	p := newTestCodeProject("imported")
	p.Source = store.CodeSourceImport
	p.Status = store.CodeProjectAwaitingMerge
	p.RemoteSHA = "sha-create"
	p.CheckedAt = &checked
	p.Publish = store.CodePublishState{
		Kind:     store.CodeJobImport,
		Reason:   "import",
		PRNumber: 7,
		PRURL:    "https://github.com/octo/imported/pull/7",
		PRBranch: "astonish/onboarding",
		Steps:    []store.CodePublishStep{{ID: store.CodeStepMerge, Status: store.CodeStepWaiting}},
	}
	if err := cp.CreateProject(ctx, p); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	got, err := cp.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if got.Source != store.CodeSourceImport || got.Status != store.CodeProjectAwaitingMerge || got.RemoteSHA != "sha-create" ||
		got.CheckedAt == nil || !got.CheckedAt.Equal(checked) {
		t.Fatalf("create round-trip mismatch: %+v", got)
	}
	if got.Publish.EffectiveKind() != store.CodeJobImport || got.Publish.PRNumber != 7 || got.Publish.PRURL != p.Publish.PRURL ||
		got.Publish.PRBranch != "astonish/onboarding" || got.Publish.Reason != "import" ||
		len(got.Publish.Steps) != 1 || got.Publish.Steps[0].Status != store.CodeStepWaiting {
		t.Fatalf("publish state mismatch: %+v", got.Publish)
	}

	later := checked.Add(time.Minute)
	got.Status = store.CodeProjectReady
	got.RemoteSHA = "sha-update"
	got.CheckedAt = &later
	got.Publish.Kind = store.CodeJobRebuild
	got.Publish.Reason = "lockfile changed"
	got.Publish.SourceSHA = "sha-update"
	got.Publish.RepairAttempts = 2
	got.Publish.OnboardNote = "done"
	if err := cp.UpdateProject(ctx, got); err != nil {
		t.Fatalf("UpdateProject: %v", err)
	}
	again, err := cp.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatalf("GetProject after update: %v", err)
	}
	if again.Source != store.CodeSourceImport || again.Status != store.CodeProjectReady || again.RemoteSHA != "sha-update" ||
		again.CheckedAt == nil || !again.CheckedAt.Equal(later) {
		t.Fatalf("update round-trip mismatch: %+v", again)
	}
	if again.Publish.EffectiveKind() != store.CodeJobRebuild || again.Publish.Reason != "lockfile changed" ||
		again.Publish.SourceSHA != "sha-update" || again.Publish.RepairAttempts != 2 || again.Publish.OnboardNote != "done" ||
		again.Publish.PRNumber != 7 {
		t.Fatalf("publish state after update mismatch: %+v", again.Publish)
	}

	again.CheckedAt = nil
	if err := cp.UpdateProject(ctx, again); err != nil {
		t.Fatalf("UpdateProject clear checked_at: %v", err)
	}
	cleared, err := cp.GetProject(ctx, p.ID)
	if err != nil || cleared.CheckedAt != nil {
		t.Fatalf("checked_at not cleared: %+v, %v", cleared, err)
	}
}

func TestCodeEnvVersionSupersededAndDelete(t *testing.T) {
	ctx, cp, _ := newCodeProjectTestTeams(t)
	p := newTestCodeProject("gc")
	if err := cp.CreateProject(ctx, p); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	v := &store.CodeEnvVersion{
		ProjectID:    p.ID,
		Version:      1,
		Status:       store.CodeEnvProven,
		Reason:       "initial publish",
		LockHash:     "lock-1",
		TestBaseline: "exit 0\nok",
	}
	if err := cp.PutEnvVersion(ctx, v); err != nil {
		t.Fatalf("PutEnvVersion create: %v", err)
	}
	got, err := cp.GetEnvVersion(ctx, p.ID, 1)
	if err != nil {
		t.Fatalf("GetEnvVersion: %v", err)
	}
	if got.Reason != "initial publish" || got.LockHash != "lock-1" || got.TestBaseline != "exit 0\nok" {
		t.Fatalf("create round-trip mismatch: %+v", got)
	}

	got.Status = store.CodeEnvSuperseded
	got.Reason = "lockfile changed"
	got.LockHash = "lock-2"
	got.TestBaseline = "exit 1\nfail"
	if err := cp.PutEnvVersion(ctx, got); err != nil {
		t.Fatalf("PutEnvVersion upsert: %v", err)
	}
	again, err := cp.GetEnvVersion(ctx, p.ID, 1)
	if err != nil {
		t.Fatalf("GetEnvVersion after upsert: %v", err)
	}
	if again.Status != store.CodeEnvSuperseded || again.Reason != "lockfile changed" || again.LockHash != "lock-2" || again.TestBaseline != "exit 1\nfail" {
		t.Fatalf("upsert round-trip mismatch: %+v", again)
	}
	if err := cp.PutEnvVersion(ctx, &store.CodeEnvVersion{ProjectID: p.ID, Version: 2}); err != nil {
		t.Fatalf("PutEnvVersion v2: %v", err)
	}

	if err := cp.DeleteEnvVersion(ctx, p.ID, 1); err != nil {
		t.Fatalf("DeleteEnvVersion: %v", err)
	}
	if _, err := cp.GetEnvVersion(ctx, p.ID, 1); !errors.Is(err, store.ErrCodeEnvVersionNotFound) {
		t.Fatalf("GetEnvVersion after delete err = %v", err)
	}
	if list, err := cp.ListEnvVersions(ctx, p.ID); err != nil || len(list) != 1 || list[0].Version != 2 {
		t.Fatalf("ListEnvVersions after delete = %+v, %v", list, err)
	}
	if err := cp.DeleteEnvVersion(ctx, p.ID, 1); !errors.Is(err, store.ErrCodeEnvVersionNotFound) {
		t.Fatalf("second DeleteEnvVersion err = %v, want ErrCodeEnvVersionNotFound", err)
	}
}

func TestCodeSessionBindingRoundTrip(t *testing.T) {
	ctx, cp, _ := newCodeProjectTestTeams(t)
	p := newTestCodeProject("bind")
	if err := cp.CreateProject(ctx, p); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if b, err := cp.GetBinding(ctx, "unbound"); err != nil || b != nil {
		t.Fatalf("GetBinding unbound = %+v, %v; want nil, nil", b, err)
	}
	if err := cp.BindSession(ctx, &store.CodeSessionBinding{SessionID: "s-origin", ProjectID: p.ID, EnvVersion: 0, Role: store.CodeSessionOrigin, UserID: "u1"}); err != nil {
		t.Fatalf("BindSession origin: %v", err)
	}
	if err := cp.BindSession(ctx, &store.CodeSessionBinding{SessionID: "s-proj", ProjectID: p.ID, EnvVersion: 1, Role: store.CodeSessionProject, UserID: "u2"}); err != nil {
		t.Fatalf("BindSession project: %v", err)
	}
	b, err := cp.GetBinding(ctx, "s-proj")
	if err != nil || b == nil {
		t.Fatalf("GetBinding = %+v, %v", b, err)
	}
	if b.ProjectID != p.ID || b.EnvVersion != 1 || b.Role != store.CodeSessionProject || b.UserID != "u2" || b.CreatedAt.IsZero() {
		t.Fatalf("binding mismatch: %+v", b)
	}

	// Rebinding replaces the existing row.
	if err := cp.BindSession(ctx, &store.CodeSessionBinding{SessionID: "s-origin", ProjectID: p.ID, EnvVersion: 1, Role: store.CodeSessionOrigin, UserID: "u1"}); err != nil {
		t.Fatalf("BindSession rebind: %v", err)
	}
	list, err := cp.ListBindings(ctx, p.ID)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListBindings = %+v, %v", list, err)
	}
	for _, item := range list {
		if item.SessionID == "s-origin" && (item.EnvVersion != 1 || item.Role != store.CodeSessionOrigin) {
			t.Fatalf("rebind not applied: %+v", item)
		}
	}
	if err := cp.UnbindSession(ctx, "s-proj"); err != nil {
		t.Fatalf("UnbindSession: %v", err)
	}
	if b, err := cp.GetBinding(ctx, "s-proj"); err != nil || b != nil {
		t.Fatalf("GetBinding after unbind = %+v, %v", b, err)
	}
	if err := cp.UnbindSession(ctx, "s-proj"); err != nil {
		t.Fatalf("UnbindSession twice: %v", err)
	}
	if err := cp.BindSession(ctx, &store.CodeSessionBinding{SessionID: "bad", ProjectID: p.ID, Role: "weird"}); err == nil {
		t.Fatalf("BindSession invalid role should fail")
	}
}

func TestCodeProjectTeamIsolation(t *testing.T) {
	ctx, alpha, beta := newCodeProjectTestTeams(t)
	p := newTestCodeProject("iso")
	if err := alpha.CreateProject(ctx, p); err != nil {
		t.Fatalf("CreateProject alpha: %v", err)
	}
	if err := alpha.PutEnvVersion(ctx, &store.CodeEnvVersion{ProjectID: p.ID, Version: 1}); err != nil {
		t.Fatalf("PutEnvVersion: %v", err)
	}
	if err := alpha.BindSession(ctx, &store.CodeSessionBinding{SessionID: "s-iso", ProjectID: p.ID, Role: store.CodeSessionOrigin}); err != nil {
		t.Fatalf("BindSession: %v", err)
	}

	if _, err := beta.GetProject(ctx, p.ID); !errors.Is(err, store.ErrCodeProjectNotFound) {
		t.Fatalf("beta GetProject err = %v, want not found", err)
	}
	if list, err := beta.ListProjects(ctx); err != nil || len(list) != 0 {
		t.Fatalf("beta ListProjects = %+v, %v", list, err)
	}
	if vs, err := beta.ListEnvVersions(ctx, p.ID); err != nil || len(vs) != 0 {
		t.Fatalf("beta ListEnvVersions = %+v, %v", vs, err)
	}
	if b, err := beta.GetBinding(ctx, "s-iso"); err != nil || b != nil {
		t.Fatalf("beta GetBinding = %+v, %v", b, err)
	}
	// Same slug is allowed in a different team.
	if err := beta.CreateProject(ctx, newTestCodeProject("iso")); err != nil {
		t.Fatalf("beta CreateProject same slug: %v", err)
	}
	if list, err := alpha.ListProjects(ctx); err != nil || len(list) != 1 {
		t.Fatalf("alpha ListProjects = %+v, %v", list, err)
	}
}

func TestCodeProjectSetupStateRoundTrip(t *testing.T) {
	ctx, cp, _ := newCodeProjectTestTeams(t)
	now := time.Now().UTC().Truncate(time.Second)
	p := newTestCodeProject("setup")
	p.Setup = store.CodeSetupState{
		RepoMap: &store.CodeRepoMap{
			FileCount: 12, Shape: "multi",
			Manifests:   []store.CodeRepoManifest{{Path: ".", Kind: "go"}, {Path: "web", Kind: "node"}},
			Languages:   []string{"go", "node"},
			HasAgentsMD: true, ComputedAt: now, CommitSHA: "abc",
		},
	}
	p.Setup.SetStep(store.CodeSetupUnderstand, store.CodeSetupStepState{Status: store.CodeSetupDone, SessionID: "s1", StartedAt: &now, CompletedAt: &now})
	if err := cp.CreateProject(ctx, p); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	got, err := cp.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if got.Setup.RepoMap == nil || got.Setup.RepoMap.Shape != "multi" || len(got.Setup.RepoMap.Manifests) != 2 || !got.Setup.RepoMap.HasAgentsMD {
		t.Fatalf("repo map not round-tripped: %+v", got.Setup.RepoMap)
	}
	if st := got.Setup.Step(store.CodeSetupUnderstand); st.Status != store.CodeSetupDone || st.SessionID != "s1" || st.CompletedAt == nil {
		t.Fatalf("understand step = %+v", st)
	}
	got.Setup.SetStep(store.CodeSetupEnvironment, store.CodeSetupStepState{Status: store.CodeSetupInProgress, SessionID: "s2", StartedAt: &now})
	got.Setup.EnvBranch = "astonish/s2"
	got.Setup.RecipeOnDefault = true
	got.Setup.PinnedTargets = []string{"daemon", "test"}
	if err := cp.UpdateProject(ctx, got); err != nil {
		t.Fatalf("UpdateProject: %v", err)
	}
	again, err := cp.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if st := again.Setup.Step(store.CodeSetupEnvironment); st.Status != store.CodeSetupInProgress || st.SessionID != "s2" {
		t.Fatalf("environment step = %+v", st)
	}
	if strings.Join(again.Setup.PinnedTargets, ",") != "daemon,test" {
		t.Fatalf("pinned targets = %v", again.Setup.PinnedTargets)
	}
	if again.Setup.EnvBranch != "astonish/s2" || !again.Setup.RecipeOnDefault {
		t.Fatalf("env branch/recipeOnDefault = %q/%v", again.Setup.EnvBranch, again.Setup.RecipeOnDefault)
	}
	if st := again.Setup.Step(store.CodeSetupPreview); st.Status != store.CodeSetupPending {
		t.Fatalf("absent step should be pending, got %+v", st)
	}
}

func TestCodeProjectSetupStateEmpty(t *testing.T) {
	ctx, cp, _ := newCodeProjectTestTeams(t)
	p := newTestCodeProject("nosetup")
	if err := cp.CreateProject(ctx, p); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	got, err := cp.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if got.Setup.RepoMap != nil || len(got.Setup.Steps) != 0 || got.Setup.EnvBranch != "" || got.Setup.RecipeOnDefault {
		t.Fatalf("expected empty setup, got %+v", got.Setup)
	}
}

func TestCodeProjectResourcesRoundTrip(t *testing.T) {
	ctx, cp, _ := newCodeProjectTestTeams(t)
	p := newTestCodeProject("res")
	if err := cp.CreateProject(ctx, p); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	got, err := cp.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if got.Resources != (store.CodeResources{}) {
		t.Fatalf("expected empty resources, got %+v", got.Resources)
	}
	got.Resources = store.CodeResources{MemoryMiB: 4096, CPUs: 3}
	if err := cp.UpdateProject(ctx, got); err != nil {
		t.Fatalf("UpdateProject: %v", err)
	}
	again, err := cp.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if again.Resources.MemoryMiB != 4096 || again.Resources.CPUs != 3 {
		t.Fatalf("resources not persisted: %+v", again.Resources)
	}
	again.Resources = store.CodeResources{}
	if err := cp.UpdateProject(ctx, again); err != nil {
		t.Fatalf("UpdateProject reset: %v", err)
	}
	reset, _ := cp.GetProject(ctx, p.ID)
	if reset.Resources != (store.CodeResources{}) {
		t.Fatalf("expected reset resources, got %+v", reset.Resources)
	}
}

func TestCodeRecipeRevisionRoundTrip(t *testing.T) {
	ctx, cp, _ := newCodeProjectTestTeams(t)
	p := newTestCodeProject("recipe")
	if err := cp.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	for i, src := range []store.CodeRecipeSource{store.CodeRecipeImported, store.CodeRecipeFromSession} {
		r := &store.CodeRecipeRevision{ProjectID: p.ID, Revision: i + 1, RecipeYAML: "version: 1\n", StartScript: "echo hi", Source: src, Author: "u1", Note: "n"}
		if err := cp.PutRecipeRevision(ctx, r); err != nil {
			t.Fatalf("put %d: %v", i+1, err)
		}
		if r.ID == "" || r.CreatedAt.IsZero() {
			t.Fatalf("fill: %+v", r)
		}
	}
	if err := cp.PutRecipeRevision(ctx, &store.CodeRecipeRevision{ProjectID: p.ID, Revision: 2, RecipeYAML: "x"}); !errors.Is(err, store.ErrCodeProjectExists) {
		t.Fatalf("duplicate = %v", err)
	}
	list, err := cp.ListRecipeRevisions(ctx, p.ID)
	if err != nil || len(list) != 2 || list[0].Revision != 2 || list[1].Source != store.CodeRecipeImported {
		t.Fatalf("list %+v %v", list, err)
	}
	got, err := cp.GetRecipeRevision(ctx, p.ID, 2)
	if err != nil || got.StartScript != "echo hi" || got.Source != store.CodeRecipeFromSession || got.Author != "u1" {
		t.Fatalf("get %+v %v", got, err)
	}
	if _, err := cp.GetRecipeRevision(ctx, p.ID, 9); !errors.Is(err, store.ErrCodeProjectNotFound) {
		t.Fatalf("missing = %v", err)
	}
	if err := cp.DeleteProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := cp.ListRecipeRevisions(ctx, p.ID); len(list) != 0 {
		t.Fatalf("revisions survived delete: %d", len(list))
	}
}

func TestCodeProjectRecipeAndSecretFields(t *testing.T) {
	ctx, cp, _ := newCodeProjectTestTeams(t)
	p := newTestCodeProject("secfields")
	p.RecipeRevision = 3
	p.SecretRequirements = []store.CodeSecretRequirement{{Name: "sap-aicore", Type: store.CredOAuthClientCreds, Required: true,
		Env: []store.CodeSecretEnv{{Var: "AICORE_CLIENT_ID", Field: "client_id"}}, Files: []store.CodeSecretFile{{Path: "~/.x/k.json", Field: "client_secret", Mode: "0600"}}}}
	if err := cp.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, err := cp.GetProject(ctx, p.ID)
	if err != nil || got.RecipeRevision != 3 || len(got.SecretRequirements) != 1 || got.SecretRequirements[0].Files[0].Mode != "0600" || !got.SecretRequirements[0].Required {
		t.Fatalf("got %+v %v", got, err)
	}
	got.RecipeRevision, got.SecretRequirements = 4, nil
	if err := cp.UpdateProject(ctx, got); err != nil {
		t.Fatal(err)
	}
	again, _ := cp.GetProject(ctx, p.ID)
	if again.RecipeRevision != 4 || len(again.SecretRequirements) != 0 {
		t.Fatalf("update %+v", again)
	}
	v := &store.CodeEnvVersion{ProjectID: p.ID, Version: 1, RecipeRevision: 4, Status: store.CodeEnvBuilding}
	if err := cp.PutEnvVersion(ctx, v); err != nil {
		t.Fatal(err)
	}
	ev, err := cp.GetEnvVersion(ctx, p.ID, 1)
	if err != nil || ev.RecipeRevision != 4 {
		t.Fatalf("env %+v %v", ev, err)
	}
}
