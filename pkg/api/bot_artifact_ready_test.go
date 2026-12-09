package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"google.golang.org/adk/model"
	"image"
	"image/png"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/adk/session"
)

type readyDeliveryRepo struct {
	*fileDeliveryRepo
	record store.BotArtifactRecord
}

func (s *readyDeliveryRepo) GetArtifact(ctx context.Context, id, aid uuid.UUID) (*store.BotArtifactRecord, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
	if aid != s.record.ID {
		return nil, store.ErrBotNotFound
	}
	cp := s.record
	return &cp, nil
}
func (s *readyDeliveryRepo) ListArtifacts(ctx context.Context, id uuid.UUID, p store.BotPage) (*store.BotArtifactPage, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
	return &store.BotArtifactPage{Artifacts: []store.BotArtifactRecord{s.record}}, nil
}
func (*readyDeliveryRepo) CommitArtifact(context.Context, store.BotArtifactCommit) (*store.BotArtifactRecord, error) {
	return nil, store.ErrBotUnsupported
}
func (*readyDeliveryRepo) UpdateArtifactReview(context.Context, store.BotArtifactReviewUpdate) (*store.BotArtifactRecord, error) {
	return nil, store.ErrBotUnsupported
}

func newReadyDelivery(t *testing.T) (*readyDeliveryRepo, *fileDeliveryFiles) {
	t.Helper()
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	b := store.Bot{ID: uuid.New(), OwnerID: uuid.New(), Scope: store.BotScopePersonal, HomeSessionID: uuid.New()}
	b.Home = store.BotHomeBinding{ID: uuid.New(), BotID: b.ID, Scope: b.Scope, Revision: 1}
	hash := sha256.Sum256(data.Bytes())
	ref := &store.BotContentRef{Format: store.BotContentFormatVersion, Kind: store.BotContentArtifact, Scope: store.BotContentScope{OrgID: "org", TeamID: "team", OwnerID: b.OwnerID.String(), BotID: b.ID}, Key: "content-v1/private-storage-key", SHA256: hex.EncodeToString(hash[:]), SizeBytes: int64(data.Len()), Revision: 1}
	r := store.BotArtifactRecord{SchemaVersion: 1, BotArtifact: store.BotArtifact{ID: uuid.New(), HomeID: b.Home.ID, RelativePath: "images/capture.png", Title: "Capture", MediaType: "image/png", SHA256: ref.SHA256, SizeBytes: ref.SizeBytes, ContentRef: ref}, BotID: b.ID, RunID: uuid.New(), HomeSessionID: b.HomeSessionID, Producer: "browser", CallID: "capture", ReadyAt: time.Now().UTC(), Sequence: 1, ReviewState: store.BotArtifactReviewPending, ReviewRevision: 1}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	return &readyDeliveryRepo{fileDeliveryRepo: &fileDeliveryRepo{b: b}, record: r}, &fileDeliveryFiles{immutable: data.Bytes()}
}

func TestBotArtifactReadyDeliveryAfterTeardown(t *testing.T) {
	repo, files := newReadyDelivery(t)
	svc := &store.Services{PersonalBots: repo, BotFilesFactory: func(context.Context, *store.Services, store.BotScope) (store.BotFiles, error) { return files, nil }}
	router := mux.NewRouter()
	registerBotFileRoutes(router)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, team := repo.b.OwnerID.String(), "team"
		if r.Header.Get("X-User") != "" {
			user = r.Header.Get("X-User")
		}
		if r.Header.Get("X-Team") != "" {
			team = r.Header.Get("X-Team")
		}
		ctx, _ := execution.WithPrincipal(r.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Subject: user, OrgSlug: "org", TeamSlug: team, Authenticated: true, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio})
		ctx = store.WithTenantContext(ctx, &store.TenantContext{UserID: user, OrgSlug: "org", TeamSlug: team})
		router.ServeHTTP(w, r.WithContext(store.WithServices(ctx, svc)))
	}))
	defer server.Close()
	base := server.URL + "/api/studio/bots/" + repo.b.ID.String() + "/artifacts"
	object := base + "/" + repo.record.ID.String()
	request := func(method, path string, headers map[string]string) (*http.Response, []byte) {
		t.Helper()
		r, _ := http.NewRequest(method, path, nil)
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		res, err := server.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return res, data
	}
	for _, action := range []string{"preview", "download"} {
		res, data := request("GET", object+"/"+action, nil)
		if res.StatusCode != 200 || !bytes.Equal(data, files.immutable) || res.Header.Get("Cache-Control") != "private, no-store" || res.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s: %d %s", action, res.StatusCode, data)
		}
	}
	res, data := request("GET", base, nil)
	if res.StatusCode != 200 || strings.Contains(string(data), "private-storage-key") || strings.Contains(string(data), "content_ref") {
		t.Fatal(res.StatusCode, string(data))
	}
	res, data = request("GET", object+"/download", map[string]string{"Range": "bytes=1-3"})
	if res.StatusCode != 206 || !bytes.Equal(data, files.immutable[1:4]) {
		t.Fatal(res.StatusCode, data)
	}
	res, data = request("HEAD", object+"/download", nil)
	if res.StatusCode != 200 || len(data) != 0 {
		t.Fatal(res.StatusCode)
	}
	for _, headers := range []map[string]string{{"X-User": uuid.NewString()}, {"X-Team": "other"}} {
		res, _ = request("GET", object+"/preview", headers)
		if res.StatusCode != 403 {
			t.Fatal("cross scope", res.StatusCode)
		}
	}
	res, _ = request("GET", base+"/"+uuid.NewString()+"/download", nil)
	if res.StatusCode != 404 {
		t.Fatal(res.StatusCode)
	}
	res, _ = request("GET", base+"/forged/preview", nil)
	if res.StatusCode != 400 {
		t.Fatal(res.StatusCode)
	}
	res, data = request("POST", object+"/download-ticket", nil)
	if res.StatusCode != 200 || strings.Contains(string(data), "private-storage-key") || len(res.Cookies()) != 1 {
		t.Fatal(res.StatusCode, string(data))
	}
	var ticket struct {
		URL string `json:"url"`
	}
	json.Unmarshal(data, &ticket)
	cookie := res.Cookies()[0]
	// Revoke after issuing: cookie is not durable access authority.
	repo.mu.Lock()
	repo.denied = true
	repo.mu.Unlock()
	res, _ = request("GET", server.URL+ticket.URL, map[string]string{"Cookie": cookie.Name + "=" + cookie.Value, "Sec-Fetch-Mode": "navigate"})
	if res.StatusCode != 403 {
		t.Fatal("revoked ticket", res.StatusCode)
	}
	repo.mu.Lock()
	repo.denied = false
	repo.b.PermanentDelete = true
	repo.mu.Unlock()
	res, _ = request("GET", object+"/preview", nil)
	if res.StatusCode != 410 {
		t.Fatal(res.StatusCode)
	}
	if files.opens.Load() != files.closed.Load() {
		t.Fatal("stream leaked")
	}
}

func TestBotReportArtifactImagePreview(t *testing.T) {
	repo, files := newReadyDelivery(t)
	repo.pub = store.BotPublication{BotID: repo.b.ID, RunID: repo.record.RunID, ReportSequence: 1, HomeSessionID: repo.b.HomeSessionID, EventID: uuid.NewString(), Artifacts: []store.BotArtifact{repo.record.BotArtifact}}
	svc := &store.Services{PersonalBots: repo, BotFilesFactory: func(context.Context, *store.Services, store.BotScope) (store.BotFiles, error) { return files, nil }}
	router := mux.NewRouter()
	registerBotFileRoutes(router)
	url := "/api/studio/bots/" + repo.b.ID.String() + "/runs/" + repo.record.RunID.String() + "/reports/1/artifacts/" + repo.record.ID.String() + "/preview?scope=personal"
	for _, mode := range []string{"accepted", "wrong-user", "wrong-team", "suppressed", "wrong-digest", "unpublished"} {
		t.Run(mode, func(t *testing.T) {
			user, team := repo.b.OwnerID.String(), "team"
			original := repo.pub
			defer func() { repo.pub = original }()
			repo.pub.Artifacts = append([]store.BotArtifact(nil), original.Artifacts...)
			switch mode {
			case "wrong-user":
				user = uuid.NewString()
			case "wrong-team":
				team = "other-team"
			case "suppressed":
				repo.pub.Suppressed = true
			case "wrong-digest":
				repo.pub.Artifacts[0].SHA256 = strings.Repeat("0", 64)
			case "unpublished":
				repo.pub.Artifacts = nil
			}
			ctx, _ := execution.WithPrincipal(context.Background(), execution.Principal{Kind: execution.PrincipalKindUser, Subject: user, OrgSlug: "org", TeamSlug: team, Authenticated: true, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio})
			ctx = store.WithTenantContext(ctx, &store.TenantContext{UserID: user, OrgSlug: "org", TeamSlug: team})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url, nil).WithContext(store.WithServices(ctx, svc)))
			if mode == "accepted" {
				if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" || !bytes.Equal(w.Body.Bytes(), files.immutable) {
					t.Fatalf("published PNG must preserve media type and exact bytes: status=%d type=%s body=%q", w.Code, w.Header().Get("Content-Type"), w.Body.Bytes())
				}
			} else if w.Code == http.StatusOK || strings.HasPrefix(w.Header().Get("Content-Type"), "image/") {
				t.Fatalf("unauthorized/unpublished PNG exposed: status=%d type=%s", w.Code, w.Header().Get("Content-Type"))
			}
		})
	}
}

func TestBotArtifactReadyCommittedProjection(t *testing.T) {
	repo, _ := newReadyDelivery(t)
	ctx, _ := execution.WithPrincipal(context.Background(), execution.Principal{Kind: execution.PrincipalKindUser, Subject: repo.b.OwnerID.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio})
	ready := repo.record.Ready()
	e := &session.Event{ID: ready.EventID, InvocationID: ready.EventID, Author: "assistant", Timestamp: ready.ReadyAt, Actions: session.EventActions{StateDelta: map[string]any{store.BotArtifactReadyKey: ready, "private": "PRIVATE_SENTINEL"}}}
	projector := &SessionEventProjector{BotID: repo.b.ID, HomeSessionID: repo.b.HomeSessionID, SessionID: repo.b.HomeSessionID, Repository: repo}
	p, err := projector.ProjectBot(ctx, store.BotTranscriptEvent{Cursor: 1, Event: e}, nil)
	if err != nil || len(p.Events) != 0 || p.Cursor != 1 {
		t.Fatal(p, err)
	}
	raw, _ := json.Marshal(p)
	if strings.Contains(string(raw), "PRIVATE_SENTINEL") || strings.Contains(string(raw), "private-storage-key") || strings.Contains(string(raw), "turn_complete") {
		t.Fatal(string(raw))
	}
	duplicate, err := projector.ProjectBot(ctx, store.BotTranscriptEvent{Cursor: 2, Event: e}, nil)
	if err != nil || len(duplicate.Events) != 0 {
		t.Fatal(duplicate, err)
	}
	for _, state := range []store.BotArtifactReviewState{store.BotArtifactReviewAssessed, store.BotArtifactReviewFailed, store.BotArtifactReviewUnverified} {
		repo.record.ReviewState = state
		projection, err := (&SessionEventProjector{BotID: repo.b.ID, HomeSessionID: repo.b.HomeSessionID, SessionID: repo.b.HomeSessionID, Repository: repo}).ProjectBot(ctx, store.BotTranscriptEvent{Cursor: 1, Event: e}, nil)
		if err != nil || len(projection.Events) != 0 || strings.Contains(string(projection.Transcript), store.BotArtifactReadyKey) {
			t.Fatalf("intermediate %s became chat publication: %+v %v", state, projection, err)
		}
	}
	ready.Artifact.Title = "forged"
	e.Actions.StateDelta[store.BotArtifactReadyKey] = ready
	if _, err := marshalCommittedBotTranscriptEvent(ctx, repo, e, repo.b.ID, repo.b.HomeSessionID); err == nil {
		t.Fatal("forged receipt accepted")
	}
	if _, err := marshalBotTranscriptEvent(e, repo.b.ID, repo.b.HomeSessionID); err == nil {
		t.Fatal("uncommitted codec accepted readiness")
	}
}

type readyStreamRepo struct {
	*botSessionFixtureStore
	store.BotArtifactStore
}

func (*readyStreamRepo) ListApprovals(context.Context, store.BotID, store.BotPage) ([]store.BotApproval, error) {
	return nil, nil
}

// The next model response is deliberately withheld. A legacy readiness row
// must remain invisible in owner chat during live delivery and reconnect.
func TestBotArtifactReadyWhileNextModelHeld(t *testing.T) {
	registry, _ := newReadyDelivery(t)
	b := registry.b
	repo := &readyStreamRepo{botSessionFixtureStore: &botSessionFixtureStore{b: b}, BotArtifactStore: registry}
	ss := &filePublicationSessions{botSessionMetaFixture: &botSessionMetaFixture{meta: &store.SessionMeta{ID: b.HomeSessionID.String(), UserID: b.OwnerID.String(), BotID: b.ID.String(), Purpose: store.SessionPurposeBotHome, Retention: store.SessionRetentionBot}}}
	svc := &store.Services{PersonalBots: repo, PersonalSessions: ss}
	router := mux.NewRouter()
	registerBotRoutes(router)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, _ := execution.WithPrincipal(r.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Subject: b.OwnerID.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio})
		ctx = store.WithTenantContext(ctx, &store.TenantContext{UserID: b.OwnerID.String(), OrgSlug: "org", TeamSlug: "team"})
		router.ServeHTTP(w, r.WithContext(store.WithServices(ctx, svc)))
	}))
	defer server.Close()
	client := server.Client()
	client.Timeout = 5 * time.Second
	base := server.URL + "/api/studio/bots/" + b.ID.String() + "/sessions/" + b.HomeSessionID.String()
	live, err := client.Get(base + "/events")
	if err != nil {
		t.Fatal(err)
	}
	defer live.Body.Close()
	reader := bufio.NewReader(live.Body)
	if f := readBotSSE(t, reader); f.event != botReplayComplete {
		t.Fatal(f)
	}
	release := make(chan struct{})
	held := make(chan struct{})
	var finish sync.WaitGroup
	finish.Add(1)
	llm := &artifactHeldLLM{held: held, release: release}
	go func() {
		defer finish.Done()
		for range llm.GenerateContent(context.Background(), &model.LLMRequest{}, true) {
		}
	}()
	defer func() { close(release); finish.Wait() }()
	<-held
	ready := registry.record.Ready()
	event := &session.Event{ID: ready.EventID, InvocationID: ready.EventID, Author: "assistant", Timestamp: ready.ReadyAt, Actions: session.EventActions{StateDelta: map[string]any{store.BotArtifactReadyKey: ready, "private": "PRIVATE_SENTINEL"}}}
	raw, _ := json.Marshal(event)
	ss.mu.Lock()
	ss.raw = append(ss.raw, raw, raw)
	ss.mu.Unlock()
	first := readBotSSE(t, reader)
	if first.event != botCursorEvent || strings.Contains(first.data, "PRIVATE_SENTINEL") || strings.Contains(first.data, "private-storage-key") {
		t.Fatal(first)
	}
	select {
	case <-release:
		t.Fatal("next model response released early")
	default:
	}
	live.Body.Close()
	replay, err := client.Get(base + "/events")
	if err != nil {
		t.Fatal(err)
	}
	rr := bufio.NewReader(replay.Body)
	again := readBotSSE(t, rr)
	if again.event != botCursorEvent || first.data != again.data || first.id != again.id {
		t.Fatal("live/restore mismatch")
	}
	if f := readBotSSE(t, rr); f.event != botCursorEvent {
		t.Fatal("duplicate visible", f)
	}
	if f := readBotSSE(t, rr); f.event != botReplayComplete {
		t.Fatal(f)
	}
	replay.Body.Close()
	history, err := client.Get(base + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(history.Body)
	history.Body.Close()
	if strings.Contains(string(data), store.BotArtifactReadyKey) || strings.Contains(string(data), "PRIVATE_SENTINEL") || strings.Contains(string(data), "images/capture.png") {
		t.Fatal(string(data))
	}
	if getChatRunnerRegistry().Get(b.HomeSessionID.String()) != nil {
		t.Fatal("read admitted compute")
	}
}

type artifactHeldLLM struct {
	held    chan struct{}
	release chan struct{}
}

func (*artifactHeldLLM) Name() string { return "artifact-held-fixture" }
func (m *artifactHeldLLM) GenerateContent(ctx context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		close(m.held)
		select {
		case <-m.release:
			yield(&model.LLMResponse{TurnComplete: true}, nil)
		case <-ctx.Done():
			yield(nil, ctx.Err())
		}
	}
}

func TestBotArtifactReadyImageValidation(t *testing.T) {
	for _, kind := range []string{"digest", "mime", "truncated", "oversized", "svg"} {
		t.Run(kind, func(t *testing.T) {
			repo, files := newReadyDelivery(t)
			original := repo.record
			o := &botFileObject{entry: store.BotFileEntry{Kind: store.BotFileRegular, SizeBytes: original.SizeBytes, SHA256: original.SHA256}, mediaType: original.MediaType, open: func(br store.BotFileRange) (*store.BotFileStream, error) {
				return files.OpenContent(context.Background(), *original.ContentRef, br)
			}}
			switch kind {
			case "digest":
				o.entry.SHA256 = strings.Repeat("a", 64)
			case "mime":
				o.mediaType = "image/jpeg"
			case "truncated":
				files.immutable = files.immutable[:len(files.immutable)-5]
			case "oversized":
				o.entry.SizeBytes = botArtifactImagePreviewMaxBytes + 1
			case "svg":
				files.immutable = []byte(`<svg><script>alert(1)</script></svg>`)
				o.entry.SizeBytes = int64(len(files.immutable))
				h := sha256.Sum256(files.immutable)
				o.entry.SHA256 = hex.EncodeToString(h[:])
			}
			w := httptest.NewRecorder()
			botArtifactImagePreview(w, httptest.NewRequest("GET", "/preview", nil), o)
			if w.Code == 200 || strings.HasPrefix(w.Header().Get("Content-Type"), "image/") {
				t.Fatal("unsafe preview", w.Code, w.Body.String())
			}
			if files.opens.Load() != files.closed.Load() {
				t.Fatal("leaked preview")
			}
		})
	}
}
