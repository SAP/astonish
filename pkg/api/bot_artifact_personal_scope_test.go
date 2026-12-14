package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

// multiArtifactRepo serves a fixed registry page with several records.
type multiArtifactRepo struct {
	*readyDeliveryRepo
	records []store.BotArtifactRecord
}

func (s *multiArtifactRepo) ListArtifacts(ctx context.Context, id uuid.UUID, _ store.BotPage) (*store.BotArtifactPage, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
	return &store.BotArtifactPage{Artifacts: append([]store.BotArtifactRecord(nil), s.records...)}, nil
}
func (s *multiArtifactRepo) GetArtifact(ctx context.Context, id store.BotID, aid uuid.UUID) (*store.BotArtifactRecord, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
	for _, r := range s.records {
		if r.ID == aid {
			cp := r
			return &cp, nil
		}
	}
	return nil, store.ErrBotNotFound
}

func artifactTestServer(t *testing.T, svc *store.Services, owner string) *httptest.Server {
	t.Helper()
	router := mux.NewRouter()
	registerBotFileRoutes(router)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, _ := execution.WithPrincipal(r.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Subject: owner, OrgSlug: "org", TeamSlug: "team", Authenticated: true, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio})
		ctx = store.WithTenantContext(ctx, &store.TenantContext{UserID: owner, OrgSlug: "org", TeamSlug: "team"})
		router.ServeHTTP(w, r.WithContext(store.WithServices(ctx, svc)))
	}))
}

func artifactGet(t *testing.T, s *httptest.Server, path string) (int, []byte) {
	t.Helper()
	res, err := s.Client().Get(s.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, body
}

// Review item 5: personal Bot content lives in the owner's personal namespace
// (personal_<owner>), not the request team. The artifact list, stat, preview
// and download must serve those records, and one malformed record must not
// hide the rest of the registry.
func TestPersonalBotArtifactsUsePersonalContentNamespace(t *testing.T) {
	base, files := newReadyDelivery(t)
	owner := base.b.OwnerID.String()
	personal := base.record
	ref := *personal.ContentRef
	ref.Scope.TeamID = store.PersonalBotContentTeamID(owner)
	personal.ContentRef = &ref
	legacy := base.record // written under the request team before the personal namespace
	legacy.ID = uuid.New()
	legacyRef := *legacy.ContentRef
	legacy.ContentRef = &legacyRef
	foreign := base.record // another team's namespace: never visible
	foreign.ID = uuid.New()
	foreignRef := *foreign.ContentRef
	foreignRef.Scope.TeamID = "other-team"
	foreign.ContentRef = &foreignRef
	corrupt := base.record // malformed: must be skipped, not fail the list
	corrupt.ID = uuid.New()
	corrupt.SchemaVersion = 99
	repo := &multiArtifactRepo{readyDeliveryRepo: base, records: []store.BotArtifactRecord{personal, corrupt, foreign, legacy}}
	svc := &store.Services{PersonalBots: repo, BotFilesFactory: func(context.Context, *store.Services, store.BotScope) (store.BotFiles, error) { return files, nil }}
	server := artifactTestServer(t, svc, owner)
	defer server.Close()
	root := "/api/studio/bots/" + base.b.ID.String() + "/artifacts"

	status, body := artifactGet(t, server, root+"?scope=personal")
	if status != 200 {
		t.Fatalf("list: %d %s", status, body)
	}
	var page struct {
		Artifacts []store.BotArtifactRecord `json:"artifacts"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]bool{}
	for _, a := range page.Artifacts {
		got[a.ID] = true
		if a.ContentRef != nil {
			t.Fatal("private content reference exposed")
		}
	}
	if len(page.Artifacts) != 2 || !got[personal.ID] || !got[legacy.ID] || got[foreign.ID] || got[corrupt.ID] {
		t.Fatalf("unexpected visible artifacts: %+v", got)
	}
	for _, action := range []string{"stat", "preview", "download"} {
		if status, body := artifactGet(t, server, root+"/"+personal.ID.String()+"/"+action+"?scope=personal"); status != 200 {
			t.Fatalf("personal %s: %d %s", action, status, body)
		}
		if status, _ := artifactGet(t, server, root+"/"+foreign.ID.String()+"/"+action+"?scope=personal"); status != 404 {
			t.Fatalf("foreign-team %s: %d", action, status)
		}
	}
	// A team Bot never accepts the personal namespace.
	if store.BotContentTeamMatches(store.BotScopeTeam, owner, store.PersonalBotContentTeamID(owner), "team") {
		t.Fatal("team bot accepted personal content namespace")
	}
	// Another owner's personal namespace is never accepted.
	if store.BotContentTeamMatches(store.BotScopePersonal, owner, store.PersonalBotContentTeamID(uuid.NewString()), "team") {
		t.Fatal("foreign personal namespace accepted")
	}
}

// Review item 6: image previews are capped well below the old 64 Mpx limit.
func TestBotArtifactImagePreviewRejectsHugeImages(t *testing.T) {
	base, files := newReadyDelivery(t)
	// 4097x4097 > 16 Mpx; PNG of a uniform image stays small on disk.
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewGray(image.Rect(0, 0, 4097, 4097))); err != nil {
		t.Fatal(err)
	}
	if int64(data.Len()) > botArtifactImagePreviewMaxBytes {
		t.Skip("fixture exceeds byte cap; pixel cap not reachable")
	}
	files.immutable = data.Bytes()
	ref := *base.record.ContentRef
	ref.SHA256 = fileDeliveryEntry("x", data.Bytes()).Freshness
	ref.SizeBytes = int64(data.Len())
	base.record.ContentRef = &ref
	base.record.SHA256, base.record.SizeBytes = ref.SHA256, ref.SizeBytes
	svc := &store.Services{PersonalBots: base, BotFilesFactory: func(context.Context, *store.Services, store.BotScope) (store.BotFiles, error) { return files, nil }}
	server := artifactTestServer(t, svc, base.b.OwnerID.String())
	defer server.Close()
	status, _ := artifactGet(t, server, "/api/studio/bots/"+base.b.ID.String()+"/artifacts/"+base.record.ID.String()+"/preview?scope=personal")
	if status != http.StatusUnsupportedMediaType {
		t.Fatalf("huge image preview status %d", status)
	}
	if cap(botArtifactImageDecodeSlots) < 1 || cap(botArtifactImageDecodeSlots) > 8 {
		t.Fatal("image decode concurrency must be bounded")
	}
}
