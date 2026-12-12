package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/go-rod/rod"
	browserlauncher "github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
	"image"
	"image/color"
	_ "image/jpeg"
	"image/png"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/skills"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

const botChatBrowserAcceptanceTask = "Load inspect-live-surface, resize the browser to 1440x900, run printf 'trusted-sandbox-proof\\n' in the sandbox, navigate to https://example.com and take a viewport PNG screenshot. Do not click, type or submit."

const botChatBrowserAcceptanceSkill = "---\nname: inspect-live-surface\ndescription: Inspect the real sandbox browser without modifying the environment.\n---\n# Fixture scoped live inspection\nUse the installed sandbox browser; never download or install software.\n"

// The only replacement is a scripted model: admission, mandate policy, default
// Chat, private worker, Docker pool, overlay and Chromium are production paths.
// Run with ASTONISH_TEST_DOCKER=1, ASTONISH_SANDBOX_IMAGE and
// ASTONISH_BOT_HOME_TEST_LAYERS set to an already-installed image/layer directory.
// The shared fixture refuses image pulls/builds and owns all cleanup.
// ASTONISH_BOT_ACCEPTANCE_UI_URL optionally serves current source from an already
// running local Vite server while every API still uses this owned production fixture.
func TestBotChatNavigateScreenshotDockerAcceptance(t *testing.T) {
	_ = os.Remove("/tmp/astonish-bot-save-first-docker-evidence.json")
	if os.Getenv("ASTONISH_TEST_DOCKER") != "1" {
		t.Skip("explicit real Docker opt-in required")
	}
	if os.Getenv("ASTONISH_BOT_HOME_TEST_TEMPLATE") != "" {
		t.Fatal("browser acceptance requires the unchanged default template")
	}
	f := newExecutorDockerAcceptance(t)
	// This controlled adapter has a fixed 1440x900 raster input contract. Supply
	// its media-aware bound; the production generic byte estimator rejects media.
	f.worker.config.ModelOptions.EstimateInput = browserAcceptanceEstimateInput
	// Configure real scoped search before admission. Its endpoint is a local tripwire,
	// not a replacement tool: any provider request makes this no-search test fail.
	var searchRequests atomic.Int64
	search := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		searchRequests.Add(1)
		http.Error(w, "search must not be invoked by this browser task", http.StatusInternalServerError)
	}))
	t.Cleanup(search.Close)
	if err := f.db.PlatformSettings().Save(f.ctx, &store.PlatformSettings{
		WebSearchTool:       "perplexity:perplexity_web_search",
		PerplexityWebSearch: &store.PerplexityWebSearchSettings{Provider: "browser-search-fixture", Model: "sonar-fixture"},
		Providers:           map[string]store.ProviderConfig{"browser-search-fixture": {"type": "litellm", "base_url": search.URL, "api_key": "owned-browser-fixture-only"}},
	}); err != nil {
		t.Fatal(err)
	}
	held, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	mdl := &botChatBrowserAcceptanceModel{t: t, held: held, release: release, captureLiveSandbox: func() error {
		return captureBotBrowserDockerEvidence(t, f)
	}}
	installBrowserAcceptanceImageCapture(t, f.worker, mdl)
	f.worker.config.ResolveModel = func(context.Context, execution.Principal, store.BotScope, string, string) (model.LLM, error) {
		return mdl, nil
	}
	org, err := f.db.ForOrg(f.org)
	if err != nil {
		t.Fatal(err)
	}
	route, err := launcher.BotEffectiveConfiguredSearchRoute(f.ctx, &store.Services{PlatformSettings: f.db.PlatformSettings(), OrgSettings: f.db.OrgSettings(f.org), Settings: org.ForTeam("team").Settings()})
	if err != nil || route.Engine != execution.BotSearchPerplexity || route.Provider != "browser-search-fixture" || route.Model != "sonar-fixture" {
		t.Fatalf("configured search must remain available before admission: %+v %v", route, err)
	}
	if err := org.ForTeam("team").Skills().Save(f.ctx, &store.Skill{Name: "inspect-live-surface", Description: "Inspect the real sandbox browser without modifying the environment.", Content: botChatBrowserAcceptanceSkill, CreatedBy: f.owner}); err != nil {
		t.Fatal(err)
	}
	if err := org.ForTeam("team").Skills().UpdateValidationStatus(f.ctx, "inspect-live-surface", skills.ValidationStatusClean, ""); err != nil {
		t.Fatal(err)
	}
	p := execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: f.owner, OrgSlug: f.org, TeamSlug: "team", Authenticated: true}
	ctx, err := execution.WithPrincipal(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	ctx, err = execution.WithAuthenticationEvidence(ctx, execution.AuthenticationEvidence{Method: p.Authentication, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	ctx = store.WithServices(ctx, &store.Services{Mode: store.ModePlatform, Platform: f.db, TenantRouter: f.db, PersonalBots: f.repo, Bots: org.ForTeam("team").Bots(), PersonalSessions: org.ForUser(f.owner).Sessions(), Sessions: org.ForTeam("team").Sessions(), BotInteractiveReady: true, BotMandatePolicy: newProductionBotMandatePolicy(f.db, &config.AppConfig{})})
	ctx = store.WithTenantContext(ctx, &store.TenantContext{UserID: f.owner, OrgSlug: f.org, TeamSlug: "team"})
	body, err := json.Marshal(store.BotMessageRequest{Version: f.bot.Version, IdempotencyKey: "browser-read", Instructions: botChatBrowserAcceptanceTask})
	if err != nil {
		t.Fatal(err)
	}
	router := mux.NewRouter()
	router.HandleFunc("/bots/{botID}/messages", api.BotMessageHandler).Methods(http.MethodPost)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/bots/"+f.bot.ID.String()+"/messages?scope=personal", bytes.NewReader(body)).WithContext(ctx)
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("production owner message admission: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var receipt store.BotMessageReceipt
	if err := json.Unmarshal(recorder.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	admitted, err := f.repo.GetRun(f.ctx, f.bot.ID, receipt.Run.ID)
	if err != nil || admitted.MandateRef == nil || !admitted.IsInteractiveChat() {
		t.Fatalf("message did not receive a durable interactive mandate: %+v %v", admitted, err)
	}
	done := make(chan error, 1)
	go func() { done <- f.worker.Poll(f.ctx) }()
	select {
	case <-held:
	case err := <-done:
		t.Fatalf("worker ended before withheld next model: %v", err)
	case <-f.ctx.Done():
		t.Fatal("next model hold not reached")
	}
	svc := store.FromContext(ctx)
	svc.BotFilesFactory = func(c context.Context, s *store.Services, scope store.BotScope) (store.BotFiles, error) {
		return productionBotFiles(c, f.backend, s, scope)
	}
	root := "/bots/{botID}"
	for _, route := range []struct {
		path    string
		handler http.HandlerFunc
	}{
		{"/api/studio/bots", api.BotListHandler}, {"/api/studio/bots/{botID}", api.BotGetHandler}, {"/api/studio/bots/{botID}/snapshot", api.BotSnapshotHandler}, {"/api/studio/bots/{botID}/activity", api.BotActivityHandler}, {"/api/studio/bots/{botID}/runs", api.BotRunsHandler}, {"/api/studio/bots/{botID}/approvals", api.BotApprovalsHandler}, {"/api/studio/bots/{botID}/proposals", api.BotControlProposalsHandler}, {"/api/studio/bots/{botID}/read", api.BotReadCursorHandler}, {"/api/studio/bots/{botID}/versions/{version}", api.BotGetVersionHandler}, {"/api/studio/bots/{botID}/artifacts", api.BotArtifactsHandler}, {"/api/studio/bots/{botID}/sessions/{sessionID}/events", api.BotEventsHandler}, {"/api/studio/bots/{botID}/sessions/{sessionID}/stream", api.BotHistoryStreamHandler}, {"/api/studio/bots/{botID}/artifacts/{artifactID}/preview", api.BotFilePreviewHandler}, {"/api/studio/bots/{botID}/artifacts/{artifactID}/download", api.BotFileDownloadHandler}} {
		router.HandleFunc(route.path, route.handler).Methods("GET")
	}
	router.HandleFunc("/api/studio/bots/{botID}/read", api.BotMarkReadHandler).Methods("POST")
	router.HandleFunc("/api/studio/bots/{botID}/artifacts/{artifactID}/download-ticket", api.BotFileDownloadTicketHandler).Methods("POST")
	router.HandleFunc("/api/studio/bots/{botID}/runs/{runID}/reports/{reportSequence}/artifacts/{artifactID}/preview", api.BotFilePreviewHandler).Methods("GET")
	router.HandleFunc("/api/studio/bots/{botID}/runs/{runID}/reports/{reportSequence}/artifacts/{artifactID}/download", api.BotFileDownloadHandler).Methods("GET")
	router.HandleFunc("/api/studio/bots/{botID}/runs/{runID}/reports/{reportSequence}/artifacts/{artifactID}/download-ticket", api.BotFileDownloadTicketHandler).Methods("POST")
	svc.PersonalCredentials = org.ForUser(f.owner).Credentials()
	svc.Credentials = org.ForTeam("team").Credentials()
	var pkg struct{ Version string }
	pkgRaw, e := os.ReadFile("../../web/package.json")
	if e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(pkgRaw, &pkg); e != nil {
		t.Fatal(e)
	}
	dist, e := filepath.Abs(filepath.Join("../../web/dist", pkg.Version))
	if e != nil {
		t.Fatal(e)
	}
	if sourceURL := os.Getenv("ASTONISH_BOT_ACCEPTANCE_UI_URL"); sourceURL == "" {
		if _, e = os.Stat(filepath.Join(dist, "index.html")); e != nil {
			t.Fatal("built Studio or ASTONISH_BOT_ACCEPTANCE_UI_URL required", e)
		}
	}
	router.HandleFunc(root+"/artifacts", api.BotArtifactsHandler).Methods("GET")
	router.HandleFunc(root+"/artifacts/{artifactID}/download", api.BotFileDownloadHandler).Methods("GET")
	router.HandleFunc(root+"/sessions/{sessionID}/events", api.BotEventsHandler).Methods("GET")
	var uiProxy *httputil.ReverseProxy
	if sourceURL := os.Getenv("ASTONISH_BOT_ACCEPTANCE_UI_URL"); sourceURL != "" {
		target, err := url.Parse(sourceURL)
		if err != nil || target.Scheme != "http" || target.Host == "" || (target.Hostname() != "127.0.0.1" && target.Hostname() != "localhost") {
			t.Fatal("invalid source UI URL")
		}
		uiProxy = httputil.NewSingleHostReverseProxy(target)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(r.Context(), cancel)
		defer stop()
		defer cancel()
		if strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/api/studio/bots") {
			var value any
			switch r.URL.Path {
			case "/api/auth/setup-status":
				value = map[string]any{"initialized": true, "auth_mode": "builtin"}
			case "/api/auth/me":
				value = map[string]any{"user": map[string]any{"id": f.owner, "email": "fixture@example.invalid", "display_name": "Docker acceptance", "role": "owner", "platform_role": "superadmin"}, "org": map[string]any{"slug": f.org, "name": "Owned fixture"}, "team": "team"}
			case "/api/orgs":
				value = map[string]any{"orgs": []any{}, "active_org": f.org}
			case "/api/teams":
				value = []any{map[string]any{"slug": "team", "name": "Team"}}
			case "/api/settings/status":
				value = map[string]any{"setupRequired": false}
			case "/api/version":
				value = map[string]any{"version": "dev"}
			case "/api/agents", "/api/tools":
				value = []any{}
			case "/api/settings/config":
				value = map[string]any{"bots_ui_enabled": true}
			case "/api/settings/providers/effective":
				value = map[string]any{"providers": map[string]any{}}
			}
			if value != nil {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(value)
				return
			}
			http.NotFound(w, r)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/bots/") {
			if uiProxy != nil {
				uiProxy.ServeHTTP(w, r)
				return
			}
			http.FileServer(http.Dir(dist)).ServeHTTP(w, r)
			return
		}
		router.ServeHTTP(w, r.WithContext(c))
	}))
	defer server.Close()
	check := func() store.BotArtifactRecord {
		res, e := server.Client().Get(server.URL + "/bots/" + f.bot.ID.String() + "/artifacts?scope=personal")
		if e != nil {
			t.Fatal(e)
		}
		raw, e := io.ReadAll(res.Body)
		res.Body.Close()
		if e != nil || res.StatusCode != 200 {
			t.Fatalf("registry HTTP: %d %s %v", res.StatusCode, raw, e)
		}
		var page store.BotArtifactPage
		if e = json.Unmarshal(raw, &page); e != nil || len(page.Artifacts) != 1 {
			t.Fatalf("single registered capture: %s %v", raw, e)
		}
		a := page.Artifacts[0]
		if a.ContentRef != nil {
			t.Fatal("private content ref leaked")
		}
		res, e = server.Client().Get(server.URL + "/bots/" + f.bot.ID.String() + "/artifacts/" + a.ID.String() + "/download?scope=personal")
		if e != nil {
			t.Fatal(e)
		}
		data, e := io.ReadAll(res.Body)
		res.Body.Close()
		if e != nil || res.StatusCode != 200 {
			t.Fatalf("download: %d %v", res.StatusCode, e)
		}
		cfg, format, e := image.DecodeConfig(bytes.NewReader(data))
		if e != nil || format != "png" || cfg.Width != 1440 || cfg.Height != 900 || fmt.Sprintf("%x", sha256.Sum256(data)) != mdl.originalSHA || a.SHA256 != mdl.originalSHA {
			t.Fatalf("producer receipt/download mismatch: format=%s dimensions=%dx%d receipt=%s registry=%s download=%x error=%v", format, cfg.Width, cfg.Height, mdl.originalSHA, a.SHA256, sha256.Sum256(data), e)
		}
		return a
	}
	first := check()
	bin := os.Getenv("ASTONISH_BOT_BROWSER_PATH")
	if bin == "" {
		bin = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
	}
	if _, e := os.Stat(bin); e != nil {
		t.Fatal("installed headed browser required", e)
	}
	launch := browserlauncher.New().Bin(bin).UserDataDir(t.TempDir()).Headless(false).Leakless(false)
	control, e := launch.Launch()
	if e != nil {
		t.Fatal(e)
	}
	defer launch.Cleanup()
	browser := rod.New().ControlURL(control).MustConnect()
	defer browser.Close()
	downloads := t.TempDir()
	if e := (proto.BrowserSetDownloadBehavior{Behavior: proto.BrowserSetDownloadBehaviorBehaviorAllow, DownloadPath: downloads}).Call(browser); e != nil {
		t.Fatal(e)
	}
	page := browser.MustPage(server.URL + "/#/chat/bots/personal/" + f.bot.ID.String()).Timeout(40 * time.Second)
	page = page.WithPanic(func(v any) {
		text, _ := page.CancelTimeout().Eval(`()=>document.body.innerText`)
		t.Fatalf("headed Docker Studio: %v %v", v, text)
	})
	selector := `[data-artifact-id="` + first.ID.String() + `"]`
	ui := func(reload bool) {
		if reload {
			page.MustReload()
		}
		page.MustElement(selector + " img").MustVisible()
		page.MustElement(`[data-testid="agent-message-bubble"] ` + selector + " img").MustVisible()
		page.MustWait(`()=>{const i=document.querySelector('` + selector + ` img');return i?.naturalWidth===1440&&i.naturalHeight===900}`)
		if len(page.MustElements(selector)) != 1 {
			t.Fatal("Chat duplicate capture")
		}
		if !strings.Contains(page.MustElement("body").MustText(), "durable controlled result") {
			t.Fatal("accepted final answer missing beside image")
		}
		download := func(surface string) {
			page.MustElement(surface).MustElementR("button", "^Download$").MustClick()
			deadline := time.Now().Add(15 * time.Second)
			var data []byte
			for time.Now().Before(deadline) {
				data, e = os.ReadFile(filepath.Join(downloads, "screenshot.png"))
				if e == nil && fmt.Sprintf("%x", sha256.Sum256(data)) == first.SHA256 {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			if fmt.Sprintf("%x", sha256.Sum256(data)) != first.SHA256 {
				t.Fatal("native Chat/library original download mismatch", e)
			}
			os.Remove(filepath.Join(downloads, "screenshot.png"))
		}
		download(selector)
		page.MustElement(`[aria-label="Executor acceptance files"]`).MustClick()
		page.MustElement(`aside [title="` + first.RelativePath + `"]`).MustClick()
		page.MustElement("aside " + selector + " img").MustVisible()
		download("aside " + selector)
		if page.MustEval(`()=>/Details|Database-backed Configuration|Show hidden/.test(document.querySelector('aside').innerText)`).Bool() {
			t.Fatal("mixed Details in flat library")
		}
		page.MustElement(`[aria-label="Close files"]`).MustClick()
	}
	// The worker has saved the original, but only Employee can deliver it.
	page.MustWait(`()=>document.body.innerText.includes('Executor acceptance')`)
	if len(page.MustElements(selector)) != 0 || strings.Contains(page.MustElement("body").MustText(), "durable controlled result") {
		t.Fatal("worker capture leaked into Chat before Employee acceptance")
	}
	historyURL := server.URL + "/api/studio/bots/" + f.bot.ID.String() + "/sessions/" + f.bot.HomeSessionID.String() + "/stream?scope=personal"
	history := func(accepted bool) {
		t.Helper()
		res, err := server.Client().Get(historyURL)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("Home history HTTP: %d %s %v", res.StatusCode, raw, err)
		}
		if !accepted && (bytes.Contains(raw, []byte(first.ID.String())) || bytes.Contains(raw, []byte(store.BotArtifactReadyKey)) || bytes.Contains(raw, []byte(store.BotFinalOutcomeKey))) {
			t.Fatalf("Home history published worker image before acceptance: %s", raw)
		}
		if accepted && (bytes.Count(raw, []byte("event: "+store.BotFinalOutcomeKey)) != 1 || !bytes.Contains(raw, []byte(first.ID.String()))) {
			t.Fatalf("Home history must deliver original in one canonical final: %s", raw)
		}
	}
	history(false)
	liveCtx, stopLive := context.WithTimeout(ctx, 40*time.Second)
	defer stopLive()
	liveRequest, e := http.NewRequestWithContext(liveCtx, http.MethodGet, server.URL+"/bots/"+f.bot.ID.String()+"/sessions/"+f.bot.HomeSessionID.String()+"/events?scope=personal", nil)
	if e != nil {
		t.Fatal(e)
	}
	live, e := server.Client().Do(liveRequest)
	if e != nil {
		t.Fatal(e)
	}
	defer live.Body.Close()
	scan := bufio.NewScanner(live.Body)
	scan.Buffer(make([]byte, 4096), 2<<20)
	for scan.Scan() {
		line := scan.Text()
		if strings.Contains(line, first.ID.String()) || line == "event: "+store.BotArtifactReadyKey || line == "event: "+store.BotFinalOutcomeKey {
			t.Fatal("Home live SSE published worker image before acceptance", line)
		}
		if line == "event: replay_complete" {
			break
		}
	}
	if e := scan.Err(); e != nil {
		t.Fatal(e)
	}
	running, e := f.repo.GetRun(f.ctx, f.bot.ID, receipt.Run.ID)
	if e != nil || running.Status.Terminal() {
		t.Fatal("artifact availability incorrectly finalized assignment", e)
	}
	releaseOnce.Do(func() { close(release) })
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	kind := ""
	var delivered store.BotFinalOutcome
	for scan.Scan() {
		line := scan.Text()
		if strings.HasPrefix(line, "event: ") {
			kind = strings.TrimPrefix(line, "event: ")
		}
		if kind == store.BotArtifactReadyKey {
			t.Fatal("legacy readiness frame after Employee acceptance")
		}
		if kind == store.BotFinalOutcomeKey && strings.HasPrefix(line, "data: ") {
			var payload map[string]json.RawMessage
			if e := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &payload); e != nil {
				t.Fatal(e)
			}
			delete(payload, "_projection")
			delete(payload, "timestamp")
			delete(payload, "invocationId")
			raw, e := json.Marshal(payload)
			if e != nil {
				t.Fatal(e)
			}
			delivered, e = store.DecodeBotFinalOutcomeJSON(raw)
			if e != nil {
				t.Fatal(e)
			}
			break
		}
	}
	if delivered.RunID != receipt.Run.ID || delivered.RunState.Status != store.RunSucceeded || delivered.FinalText != "durable controlled result" || delivered.FilePublication == nil || len(delivered.FilePublication.Artifacts) != 1 || delivered.FilePublication.Artifacts[0].ID != first.ID {
		t.Fatalf("SSE must deliver accepted original and succeeded state atomically: %+v error=%v", delivered, scan.Err())
	}
	stored, e := f.repo.(interface {
		ReadBotFinalOutcome(context.Context, store.BotID, store.RunID, int64) (*store.BotFinalOutcome, error)
	}).ReadBotFinalOutcome(f.ctx, f.bot.ID, delivered.RunID, delivered.RunState.StateSequence)
	if e != nil || stored == nil || stored.PublicationID != delivered.PublicationID {
		t.Fatal("SSE final lacks canonical committed evidence", e)
	}
	t.Logf("EMPLOYEE_ATOMIC_FINAL artifact=%s sha256=%s pre_acceptance_chat_history_SSE_images=0 registry_download=true final_succeeded_together=true committed_at=%s", first.ID, first.SHA256, delivered.RunState.CommittedAt)
	history(true)
	reportPreviewURL := server.URL + "/api/studio/bots/" + f.bot.ID.String() + "/runs/" + delivered.RunID.String() + "/reports/" + fmt.Sprint(delivered.FilePublication.ReportSequence) + "/artifacts/" + first.ID.String() + "/preview?scope=personal"
	previewResponse, previewErr := server.Client().Get(reportPreviewURL)
	if previewErr != nil {
		t.Fatal(previewErr)
	}
	previewData, previewErr := io.ReadAll(previewResponse.Body)
	previewResponse.Body.Close()
	if previewErr != nil || previewResponse.StatusCode != http.StatusOK || fmt.Sprintf("%x", sha256.Sum256(previewData)) != first.SHA256 {
		t.Fatalf("accepted report preview: status=%d body=%q error=%v", previewResponse.StatusCode, previewData, previewErr)
	}
	callsAtFinal := mdl.modelCalls.Load()
	if e := f.worker.Poll(f.ctx); e != nil {
		t.Fatal(e)
	}
	if mdl.modelCalls.Load() != callsAtFinal {
		t.Fatal("post-final model dispatch")
	}
	ui(false)
	assertPhysicalHomeDetached(t, f.ctx, f.bot.Home.StorageKey)
	reopened, e := f.db.ForOrg(f.org)
	if e != nil {
		t.Fatal(e)
	}
	svc.PersonalBots = reopened.ForUser(f.owner).Bots()
	svc.PersonalSessions = reopened.ForUser(f.owner).Sessions()
	beforeRestore := mdl.modelCalls.Load()
	again := check()
	ui(true)
	if mdl.modelCalls.Load() != beforeRestore {
		t.Fatal("restore invoked a model")
	}
	if again.ID != first.ID || mdl.captureCount != 1 {
		t.Fatal("restore changed identity or repeated capture")
	}
	t.Logf("EMPLOYEE_ACCEPTED_LIVE artifact=%s sha256=%s dimensions=1440x900 captures=1 employee_withheld=true pre_acceptance_chat_history_SSE_images=0 registry_download=true canonical_final_succeeded=true accepted_image_once=true after_final_model_dispatches=0 retained_after_executor_teardown=true", first.ID, first.SHA256)
	run, err := f.repo.GetRun(f.ctx, f.bot.ID, receipt.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	mdl.mu.Lock()
	defer mdl.mu.Unlock()
	approvals, err := f.repo.ListApprovals(f.ctx, f.bot.ID, store.BotPage{})
	if err != nil || len(approvals) != 0 {
		t.Fatalf("trusted workflow unexpectedly required approvals: %d %v", len(approvals), err)
	}
	if searchRequests.Load() != 0 || mdl.searchInvocations != 0 {
		t.Fatalf("browser-only task invoked search: provider_requests=%d tool_invocations=%d", searchRequests.Load(), mdl.searchInvocations)
	}
	if mdl.researchEpisode == nil || mdl.researchEpisode.State() != launcher.BotResearchNeedsSearch {
		t.Fatal("browser-only task must complete with an active unsatisfied research episode")
	}
	if !mdl.liveSandboxCaptured {
		t.Fatal("missing live production executor identity and configured layer-chain evidence")
	}
	if run.Status != store.RunSucceeded || !mdl.skillLoaded || !mdl.resized || !mdl.shellExecuted || !mdl.navigated || mdl.imageBytes == 0 || mdl.imageFormat != "png" || mdl.width != 1440 || mdl.height != 900 {
		t.Fatalf("admitted default Chat trusted outcome: status=%s skill=%t resize=%t shell=%t navigation=%t screenshot=%s %dx%d bytes=%d summary=%s unverified=%v work=%+v", run.Status, mdl.skillLoaded, mdl.resized, mdl.shellExecuted, mdl.navigated, mdl.imageFormat, mdl.width, mdl.height, mdl.imageBytes, run.Report.Summary, run.Report.Unverified, run.Report.Work)
	}
	source, e := os.ReadFile("bot_chat_tools_acceptance_test.go")
	if e != nil {
		t.Fatal(e)
	}
	evidence, _ := json.Marshal(map[string]any{"test": "TestBotChatNavigateScreenshotDockerAcceptance", "at": time.Now().UTC(), "source_sha256": fmt.Sprintf("%x", sha256.Sum256(source)), "artifact_id": first.ID, "sha256": first.SHA256, "width": 1440, "height": 900, "captures": mdl.captureCount, "headed": true, "passed": true, "next_model_withheld": true, "employee_withheld": true, "pre_acceptance_chat_history_sse_images": 0, "canonical_final_succeeded": true, "accepted_image_once": true, "after_final_model_dispatches": 0, "chat_library_native_download": true, "executor_teardown_restore": true})
	// Publish the stable acceptance receipt atomically without following a preexisting symlink.
	evidenceFile, e := os.CreateTemp("/tmp", "astonish-bot-save-first-docker-evidence.json-*")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = os.Remove(evidenceFile.Name()) })
	if _, e = evidenceFile.Write(evidence); e != nil {
		_ = evidenceFile.Close()
		t.Fatal(e)
	}
	if e = evidenceFile.Close(); e != nil {
		t.Fatal(e)
	}
	if e = os.Rename(evidenceFile.Name(), "/tmp/astonish-bot-save-first-docker-evidence.json"); e != nil {
		t.Fatal(e)
	}
	t.Logf("single production owner-admitted run %s: skill_lookup inspect-live-surface loaded fixture-scoped instructions; browser_resize 1440x900 succeeded; sandbox shell_command printf stdout=trusted-sandbox-proof exit=0; browser_navigate https://example.com succeeded; screenshot decoded as %s, %dx%d, %d bytes; approvals=0 search_tool_invocations=0 search_provider_requests=0 (base64 omitted)", receipt.Run.ID, mdl.imageFormat, mdl.width, mdl.height, mdl.imageBytes)
}

// Capture identity while the supervised executor is alive, before settlement
// destroys it. These are read-only probes, not client creation or recipe setup.
func captureBotBrowserDockerEvidence(t *testing.T, f *executorDockerAcceptance) error {
	ctx, cancel := context.WithTimeout(f.ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "ps", "--filter", "volume="+f.bot.Home.StorageKey, "--format", "{{.ID}}").CombinedOutput()
	if err != nil {
		return fmt.Errorf("find live Home executor: %s: %w", out, err)
	}
	ids := strings.Fields(string(out))
	if len(ids) != 1 {
		return fmt.Errorf("expected one live Home executor, got %q", out)
	}
	out, err = exec.CommandContext(ctx, "docker", "inspect", ids[0]).CombinedOutput()
	if err != nil {
		return fmt.Errorf("inspect live executor: %s: %w", out, err)
	}
	var rows []struct {
		ID     string `json:"Id"`
		Name   string
		State  struct{ Running bool }
		Config struct {
			Env    []string
			Labels map[string]string
		}
	}
	if err := json.Unmarshal(out, &rows); err != nil || len(rows) != 1 {
		return fmt.Errorf("decode live executor inspection: %v", err)
	}
	row := rows[0]
	if !row.State.Running || !strings.HasPrefix(row.Name, "/astonish-session-") || row.Config.Labels["astonish.org"] != f.org {
		return fmt.Errorf("unexpected executor identity: id=%s name=%s running=%t org=%s", row.ID, row.Name, row.State.Running, row.Config.Labels["astonish.org"])
	}
	chain := "@base"
	if top := os.Getenv("ASTONISH_BOT_HOME_TEST_BASE_LAYER"); top != "" {
		chain += "," + top
	}
	if !slices.Contains(row.Config.Env, "ASTONISH_LAYER_CHAIN="+chain) {
		return fmt.Errorf("live executor missing expected ASTONISH_LAYER_CHAIN=%s", chain)
	}
	probe := `findmnt -n -o TARGET,FSTYPE /sandbox/rootfs && /usr/local/bin/astonish-shell /bin/sh -c 'test -x /usr/bin/chromium && printf "chromium=/usr/bin/chromium PATH=%s\n" "$PATH"'`
	out, err = exec.CommandContext(ctx, "docker", "exec", row.ID, "/bin/sh", "-c", probe).CombinedOutput()
	if err != nil {
		return fmt.Errorf("live composed-overlay/Chromium probe: %s: %w", out, err)
	}
	processes, err := exec.CommandContext(ctx, "docker", "top", row.ID, "-eo", "pid,args").CombinedOutput()
	if err != nil || !strings.Contains(string(processes), "--remote-debugging-port=") {
		return fmt.Errorf("live Chromium process missing: %s: %v", processes, err)
	}
	t.Logf("live production executor before screenshot: container=%s id=%s running=true ASTONISH_LAYER_CHAIN=%s; %s; Chromium CDP process observed", row.Name, row.ID, chain, strings.TrimSpace(string(out)))
	return nil
}

type botChatBrowserAcceptanceModel struct {
	held, release       chan struct{}
	gateOnce            sync.Once
	captureCount        int
	modelCalls          atomic.Int64
	originalSHA         string
	captureLiveSandbox  func() error
	liveSandboxCaptured bool
	t                   *testing.T
	mu                  sync.Mutex
	step                int
	employeeStarted     bool
	skillLoaded         bool
	resized             bool
	shellExecuted       bool
	navigated           bool
	searchInvocations   int
	researchEpisode     *launcher.BotResearchEpisode
	imageCaptured       bool
	imageBytes          int
	imageFormat         string
	width, height       int
}

func browserAcceptanceEstimateInput(_ context.Context, r *model.LLMRequest) (int64, error) {
	cloned := *r
	cloned.Contents = nil
	tokens := int64(64)
	for _, content := range r.Contents {
		if content == nil {
			continue
		}
		copy := *content
		copy.Parts = nil
		for _, part := range content.Parts {
			if part == nil {
				continue
			}
			p := *part
			if part.FileData != nil {
				return 0, fmt.Errorf("controlled fixture rejects remote media")
			}
			if part.InlineData != nil {
				cfg, format, err := image.DecodeConfig(bytes.NewReader(part.InlineData.Data))
				if err != nil || format != "png" || cfg.Width != 1440 || cfg.Height != 900 {
					return 0, fmt.Errorf("unexpected controlled raster budget input")
				}
				// Fixed adapter contract: maximum one 1440x900 raster input is 4096 tokens.
				tokens += 4096
				p.InlineData = nil
			}
			copy.Parts = append(copy.Parts, &p)
		}
		cloned.Contents = append(cloned.Contents, &copy)
	}
	raw, err := json.Marshal(cloned)
	return tokens + int64(len(raw)), err
}

func browserAcceptanceHasTool(r *model.LLMRequest, name string) bool {
	if _, ok := r.Tools[name]; ok {
		return true
	}
	if r.Config != nil {
		for _, ts := range r.Config.Tools {
			for _, d := range ts.FunctionDeclarations {
				if d.Name == name {
					return true
				}
			}
		}
	}
	return false
}

func (*botChatBrowserAcceptanceModel) Name() string { return "controlled-browser-acceptance" }
func (m *botChatBrowserAcceptanceModel) GenerateContent(ctx context.Context, r *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	m.modelCalls.Add(1)
	if r.Config != nil && r.Config.SystemInstruction != nil && len(r.Config.SystemInstruction.Parts) > 0 && strings.HasPrefix(r.Config.SystemInstruction.Parts[0].Text, "BOT_WORK_REVIEW_V1") && len(r.Contents) == 1 && len(r.Contents[0].Parts) > 1 {
		var input struct {
			store.BotWorkState
			workerContentInput
		}
		if err := json.Unmarshal([]byte(r.Contents[0].Parts[0].Text), &input); err != nil {
			return func(yield func(*model.LLMResponse, error) bool) { yield(nil, err) }
		}
		images := 0
		for _, part := range r.Contents[0].Parts {
			if part.InlineData != nil {
				images++
				if fmt.Sprintf("%x", sha256.Sum256(part.InlineData.Data)) != m.originalSHA {
					return func(yield func(*model.LLMResponse, error) bool) {
						yield(nil, fmt.Errorf("review changed captured image"))
					}
				}
			}
		}
		if images != 1 {
			return func(yield func(*model.LLMResponse, error) bool) {
				yield(nil, fmt.Errorf("review must inspect one captured image"))
			}
		}
		criteria := []store.BotCriterionAssessment{}
		for _, c := range input.Criteria {
			if !c.Excluded {
				criteria = append(criteria, store.BotCriterionAssessment{CriterionID: c.ID, Verdict: store.BotCriterionSatisfied, Method: store.BotAssessmentModel, EvidenceRefs: []string{"candidate:" + input.Candidate.Digest}, Explanation: "Exact retained screenshot visually inspected"})
			}
		}
		content := []workerContentAssessment{}
		for _, item := range input.Items {
			content = append(content, workerContentAssessment{ItemID: item.ID, ClaimType: workerClaimNonfactual, Relevance: store.BotCriterionSatisfied, Support: store.BotCriterionSatisfied, Explanation: "Captured screenshot inspected", Sources: []workerContentSource{}, ExecutionSources: []workerContentSource{}})
		}
		raw, _ := json.Marshal(map[string]any{"candidate_digest": input.Candidate.Digest, "criteria": criteria, "content_assessments": content, "repair_kind": "none"})
		return func(yield func(*model.LLMResponse, error) bool) {
			yield(&model.LLMResponse{Content: genai.NewContentFromText(string(raw), "model"), TurnComplete: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 7, CandidatesTokenCount: 3, TotalTokenCount: 10}}, nil)
		}
	}
	if assessment, ok := workerWorkAssessment(r, func(*store.BotWorkState) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.skillLoaded && m.resized && m.shellExecuted && m.navigated && m.imageBytes > 0 && m.imageFormat == "png" && m.width == 1440 && m.height == 900
	}); ok {
		return assessment
	}
	// Learning extraction is auxiliary JSON, not another execution turn. Handle
	// it only after the strict work-review protocol, which must not be replaced.
	if r.Config != nil && r.Config.ResponseMIMEType == "application/json" {
		return func(yield func(*model.LLMResponse, error) bool) {
			yield(&model.LLMResponse{Content: genai.NewContentFromText(`{"schema_version":1,"kind":"no_change","reason":"no durable preference","proposals":[]}`, "model"), TurnComplete: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 10, CandidatesTokenCount: 10, TotalTokenCount: 20}}, nil)
		}
	}
	return func(yield func(*model.LLMResponse, error) bool) {
		m.mu.Lock()
		gate := m.step >= 5 && m.held != nil && browserAcceptanceHasTool(r, "employee_chat")
		m.mu.Unlock()
		if gate {
			m.gateOnce.Do(func() {
				close(m.held)
				select {
				case <-m.release:
				case <-ctx.Done():
				}
			})
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		available := func(name string) bool {
			if _, ok := r.Tools[name]; ok {
				return true
			}
			if r.Config != nil {
				for _, ts := range r.Config.Tools {
					for _, d := range ts.FunctionDeclarations {
						if d.Name == name {
							return true
						}
					}
				}
			}
			return false
		}
		for _, content := range r.Contents {
			if content == nil {
				continue
			}
			for _, part := range content.Parts {
				if part == nil || part.FunctionResponse == nil {
					continue
				}
				if strings.Contains(part.FunctionResponse.Name, "search") || part.FunctionResponse.Name == launcher.BotConfiguredSearchToolName {
					m.searchInvocations++
				}
				response := part.FunctionResponse.Response
				if failure, ok := response["error"]; ok {
					if m.t != nil {
						m.t.Errorf("browser tool failed: %v", failure)
					}
					yield(nil, fmt.Errorf("browser tool failed: %v", failure))
					return
				}
				if err := m.observe(response); err != nil {
					if m.t != nil {
						m.t.Errorf("browser result invalid: %v", err)
					}
					yield(nil, err)
					return
				}
			}
		}
		if available("employee_chat") {
			if !m.employeeStarted {
				m.employeeStarted = true
				yield(configuredFixtureCall("employee_chat", map[string]any{"message": botChatBrowserAcceptanceTask}), nil)
				return
			}
			if !m.navigated || m.imageBytes == 0 && !m.imageCaptured {
				yield(nil, fmt.Errorf("private browser worker returned without navigation and decoded screenshot"))
				return
			}
		} else if len(r.Tools) > 0 || r.Config != nil && len(r.Config.Tools) > 0 {
			var name string
			var args map[string]any
			switch m.step {
			case 0:
				name, args = "skill_lookup", map[string]any{"name": "inspect-live-surface"}
			case 1:
				if !m.skillLoaded {
					yield(nil, fmt.Errorf("skill_lookup returned no fixture-scoped instructions"))
					return
				}
				name, args = "browser_resize", map[string]any{"width": 1440, "height": 900}
			case 2:
				if !m.resized {
					yield(nil, fmt.Errorf("browser_resize returned no successful 1440x900 viewport"))
					return
				}
				name, args = "shell_command", map[string]any{"command": "printf 'trusted-sandbox-proof\\n'"}
			case 3:
				if !m.shellExecuted {
					yield(nil, fmt.Errorf("sandbox shell_command returned no expected stdout and zero exit"))
					return
				}
				name, args = "browser_navigate", map[string]any{"url": "https://example.com"}
			case 4:
				if !m.navigated {
					yield(nil, fmt.Errorf("browser_navigate returned no successful example.com navigation"))
					return
				}
				name, args = "browser_take_screenshot", map[string]any{"fullPage": false, "format": "png"}
			default:
				if m.imageBytes == 0 && !m.imageCaptured {
					yield(nil, fmt.Errorf("browser_take_screenshot returned no decodable image_base64"))
					return
				}
			}
			if name != "" {
				m.step++
				if !available(name) {
					name, args = "execute_tool", map[string]any{"name": name, "arguments": args}
				}
				yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: uuid.NewString(), Name: name, Args: args}}}}, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 7, CandidatesTokenCount: 3, TotalTokenCount: 10}}, nil)
				return
			}
		}
		yield(&model.LLMResponse{Content: genai.NewContentFromText("durable controlled result", "model"), TurnComplete: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 7, CandidatesTokenCount: 3, TotalTokenCount: 10}}, nil)
	}
}

// Chat bridge results can wrap the concrete browser response under result.
// Inspect fields rather than printing payloads (screenshots can be very large).
func (m *botChatBrowserAcceptanceModel) observe(response map[string]any) error {
	if failure, ok := response["error"]; ok && failure != nil && failure != "" {
		return fmt.Errorf("trusted workflow tool failed: %v", failure)
	}
	if name, _ := response["name"].(string); name == "inspect-live-surface" {
		if content, _ := response["content"].(string); strings.Contains(content, "# Fixture scoped live inspection") && strings.Contains(content, "never download or install software") {
			m.skillLoaded = true
		}
	}
	number := func(v any) float64 {
		switch n := v.(type) {
		case int:
			return float64(n)
		case float64:
			return n
		}
		return -1
	}
	if success, _ := response["success"].(bool); success && number(response["width"]) == 1440 && number(response["height"]) == 900 {
		m.resized = true
	}
	if stdout, _ := response["stdout"].(string); strings.TrimSpace(stdout) == "trusted-sandbox-proof" && number(response["exit_code"]) == 0 {
		m.shellExecuted = true
	}
	if url, _ := response["url"].(string); url == "https://example.com" || url == "https://example.com/" {
		if title, _ := response["title"].(string); title == "Example Domain" {
			m.navigated = true
		}
	}
	if encoded, _ := response["image_base64"].(string); strings.HasPrefix(encoded, "[screenshot captured, ") {
		// Chat deliberately replaces binary data in model history; the fixture
		// observes the real bytes at the guarded screenshot dispatch boundary.
		m.imageCaptured = true
	}
	if encoded, _ := response["image_base64"].(string); encoded != "" && !strings.HasPrefix(encoded, "[screenshot captured, ") && m.imageBytes == 0 {
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return fmt.Errorf("screenshot base64: %w", err)
		}
		img, format, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("screenshot image decode: %w", err)
		}
		if format != "png" && format != "jpeg" {
			return fmt.Errorf("unexpected screenshot format %q", format)
		}
		m.imageBytes, m.imageFormat, m.width, m.height = len(data), format, img.Bounds().Dx(), img.Bounds().Dy()
		if m.width == 0 || m.height == 0 {
			return fmt.Errorf("empty screenshot dimensions")
		}
	}
	for _, value := range response {
		if child, ok := value.(map[string]any); ok {
			if err := m.observe(child); err != nil {
				return err
			}
		}
	}
	return nil
}

func TestBotChatBrowserAcceptanceEmployeeGate(t *testing.T) {
	held, release := make(chan struct{}), make(chan struct{})
	m := &botChatBrowserAcceptanceModel{step: 5, held: held, release: release, imageCaptured: true, navigated: true}
	// A completed worker must return its candidate; the gate belongs to Employee.
	for _, err := range m.GenerateContent(t.Context(), &model.LLMRequest{Tools: map[string]any{"browser_take_screenshot": nil}}, false) {
		if err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-held:
		t.Fatal("worker incorrectly held Employee gate")
	default:
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, err := range m.GenerateContent(t.Context(), &model.LLMRequest{Tools: map[string]any{"employee_chat": nil}}, false) {
			if err != nil {
				t.Error(err)
			}
		}
	}()
	select {
	case <-held:
	case <-time.After(time.Second):
		t.Fatal("Employee gate not reached")
	}
	select {
	case <-done:
		t.Fatal("Employee answered before release")
	default:
	}
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Employee gate not released")
	}
}

func TestBotChatBrowserAcceptanceTrustedWorkflowStart(t *testing.T) {
	m := &botChatBrowserAcceptanceModel{}
	r := &model.LLMRequest{Tools: map[string]any{"skill_lookup": nil, "browser_navigate": nil}}
	for response, err := range m.GenerateContent(t.Context(), r, false) {
		if err != nil {
			t.Fatal(err)
		}
		call := response.Content.Parts[0].FunctionCall
		if call == nil || call.Name != "skill_lookup" || call.Args["name"] != "inspect-live-surface" {
			t.Fatalf("first private worker action must load real scoped skill: %+v", call)
		}
	}
}

func TestBotChatBrowserAcceptanceResultCodec(t *testing.T) {
	t.Run("producer-observer-preserves-production", testBotChatBrowserAcceptanceProducerObserver)
	t.Run("controlled-media-budget", func(t *testing.T) {
		var data bytes.Buffer
		if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 1440, 900))); err != nil {
			t.Fatal(err)
		}
		q := &model.LLMRequest{Contents: []*genai.Content{{Parts: []*genai.Part{{InlineData: &genai.Blob{MIMEType: "image/png", Data: data.Bytes()}}}}}}
		bound, err := browserAcceptanceEstimateInput(t.Context(), q)
		if err != nil || bound < 4096 {
			t.Fatal("fixed raster allowance", bound, err)
		}
		q.Contents[0].Parts[0].InlineData.Data = []byte("broken")
		if _, err = browserAcceptanceEstimateInput(t.Context(), q); err == nil {
			t.Fatal("corrupt media budget accepted")
		}
	})

	t.Run("exact-image-review-json-contract", func(t *testing.T) {
		data := []byte("captured-image-protocol-fixture")
		m := &botChatBrowserAcceptanceModel{originalSHA: fmt.Sprintf("%x", sha256.Sum256(data))}
		state := store.BotWorkState{Candidate: &store.BotWorkCandidate{Digest: "captured"}, Criteria: []store.BotWorkCriterion{{ID: "fixture-result"}}}
		raw, _ := json.Marshal(struct {
			store.BotWorkState
			workerContentInput
		}{state, workerContentInput{Items: []workerContentItem{{ID: "artifact:one", Text: "Saved image"}}}})
		q := &model.LLMRequest{Config: &genai.GenerateContentConfig{SystemInstruction: genai.NewContentFromText("BOT_WORK_REVIEW_V1", "system")}, Contents: []*genai.Content{{Role: "user", Parts: []*genai.Part{{Text: string(raw)}, {InlineData: &genai.Blob{MIMEType: "image/png", Data: data}}}}}}
		for response, err := range m.GenerateContent(t.Context(), q, false) {
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err = json.Unmarshal([]byte(response.Content.Parts[0].Text), &got); err != nil {
				t.Fatal(err)
			}
			if got["repair_kind"] != "none" || got["repair_feedback"] != nil {
				t.Fatal("fixture must obey strict production Employee review schema", got)
			}
			if len(got["content_assessments"].([]any)) != 1 {
				t.Fatal("missing exact image assessment")
			}
		}
	})

	t.Run("strict-review-before-learning-extraction", func(t *testing.T) {
		m := &botChatBrowserAcceptanceModel{skillLoaded: true, resized: true, shellExecuted: true, navigated: true, imageBytes: 1, imageFormat: "png", width: 1440, height: 900}
		state := store.BotWorkState{Candidate: &store.BotWorkCandidate{Text: "durable controlled result", Digest: "captured"}, Criteria: []store.BotWorkCriterion{{ID: "fixture-result"}}}
		raw, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		r := &model.LLMRequest{Config: &genai.GenerateContentConfig{ResponseMIMEType: "application/json", SystemInstruction: genai.NewContentFromText("BOT_WORK_REVIEW_V1", "system")}, Contents: []*genai.Content{genai.NewContentFromText(string(raw), "user")}}
		for response, err := range m.GenerateContent(t.Context(), r, false) {
			if err != nil {
				t.Fatal(err)
			}
			var review store.BotWorkReview
			if err := json.Unmarshal([]byte(response.Content.Parts[0].Text), &review); err != nil || review.CandidateDigest != "captured" || len(review.Criteria) != 1 || review.Criteria[0].Verdict != store.BotCriterionSatisfied {
				t.Fatalf("strict review was replaced by auxiliary JSON: %+v %v", review, err)
			}
		}
	})
	var encoded bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 2, 3))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	if err := png.Encode(&encoded, img); err != nil {
		t.Fatal(err)
	}
	m := &botChatBrowserAcceptanceModel{}
	for _, response := range []map[string]any{
		{"result": map[string]any{"name": "inspect-live-surface", "content": botChatBrowserAcceptanceSkill}},
		{"result": map[string]any{"success": true, "width": float64(1440), "height": float64(900)}},
		{"result": map[string]any{"stdout": "trusted-sandbox-proof\n", "exit_code": float64(0)}},
	} {
		if err := m.observe(response); err != nil {
			t.Fatal(err)
		}
	}
	if !m.skillLoaded || !m.resized || !m.shellExecuted {
		t.Fatalf("prerequisites not recognized: skill=%t resize=%t shell=%t", m.skillLoaded, m.resized, m.shellExecuted)
	}
	fresh := &botChatBrowserAcceptanceModel{}
	for _, response := range []map[string]any{
		{"name": "inspect-live-surface", "content": "unrelated built-in content"},
		{"success": false, "width": 1440, "height": 900},
		{"success": true, "width": 800, "height": 600},
		{"stdout": "trusted-sandbox-proof", "exit_code": 1},
		{"stdout": "trusted-sandbox-proof"},
	} {
		if err := fresh.observe(response); err != nil {
			t.Fatal(err)
		}
	}
	if fresh.skillLoaded || fresh.resized || fresh.shellExecuted {
		t.Fatal("invalid prerequisite result accepted")
	}
	if err := fresh.observe(map[string]any{"result": map[string]any{"error": "skill blocked"}}); err == nil {
		t.Fatal("nested tool failure accepted")
	}
	if err := m.observe(map[string]any{"result": map[string]any{"url": "https://example.com", "title": "Example Domain"}}); err != nil || !m.navigated {
		t.Fatalf("navigation result not recognized: %v", err)
	}
	if err := m.observe(map[string]any{"result": map[string]any{"image_base64": base64.StdEncoding.EncodeToString(encoded.Bytes())}}); err != nil || m.imageFormat != "png" || m.width != 2 || m.height != 3 || m.imageBytes != encoded.Len() {
		t.Fatalf("wrapped screenshot not decoded: format=%s size=%dx%d bytes=%d error=%v", m.imageFormat, m.width, m.height, m.imageBytes, err)
	}
	for _, invalid := range []string{"not-base64!", base64.StdEncoding.EncodeToString([]byte("not an image"))} {
		fresh := &botChatBrowserAcceptanceModel{}
		if err := fresh.observe(map[string]any{"image_base64": invalid}); err == nil {
			t.Fatal("invalid screenshot accepted")
		}
	}
}
