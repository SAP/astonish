package launcher

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/chatruntime"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/sandbox"
	sboxdocker "github.com/SAP/astonish/pkg/sandbox/docker"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/session"
)

type studioLayerSettings struct {
	store.SettingsStore
	template string
}

func (s studioLayerSettings) Get(context.Context) (*store.TeamSettings, error) {
	return &store.TeamSettings{TemplateName: s.template}, nil
}

type studioLayerPool struct {
	productionCapabilityPool
	acquired bool
	template string
	chain    []string
	image    string
}

func (p *studioLayerPool) capture(template string, chain []string, image string) sandbox.ToolNodeClient {
	if !p.acquired {
		p.acquired = true
		p.template, p.chain, p.image = template, append([]string(nil), chain...), image
	}
	return p.client
}
func (p *studioLayerPool) GetOrCreate(string) sandbox.ToolNodeClient {
	return p.capture("", nil, "")
}
func (p *studioLayerPool) GetOrCreateWithTemplate(_ string, template string) sandbox.ToolNodeClient {
	return p.capture(template, nil, "")
}
func (p *studioLayerPool) GetOrCreateWithImage(_ string, template string, chain []string, image string) sandbox.ToolNodeClient {
	return p.capture(template, chain, image)
}

// Opt-in live acceptance uses an existing image and configured platform layer;
// it installs nothing and never changes an existing chat's retained recipe.
func TestStudioChatOrderedLayersDockerLive(t *testing.T) {
	layers := os.Getenv("ASTONISH_TEST_ORDERED_LAYERS_DIR")
	platform := os.Getenv("ASTONISH_TEST_ORDERED_PLATFORM_LAYER")
	image := os.Getenv("ASTONISH_TEST_ORDERED_IMAGE")
	if layers == "" || platform == "" || image == "" {
		t.Skip("set ASTONISH_TEST_ORDERED_LAYERS_DIR, ASTONISH_TEST_ORDERED_PLATFORM_LAYER and ASTONISH_TEST_ORDERED_IMAGE")
	}
	if !filepath.IsAbs(layers) {
		t.Fatal("layers directory must be absolute")
	}
	if _, err := os.Stat(filepath.Join(layers, platform, "rootfs/usr/bin/chromium")); err != nil {
		t.Fatal(err)
	}
	teamDir, err := os.MkdirTemp(layers, "ordered-team-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(teamDir) })
	if err := os.MkdirAll(filepath.Join(teamDir, "rootfs/etc"), 0755); err != nil {
		t.Fatal(err)
	}
	// Override a seed file to prove the last (team) layer has precedence.
	if err := os.WriteFile(filepath.Join(teamDir, "rootfs/etc/hostname"), []byte("ordered-team-proof\n"), 0644); err != nil {
		t.Fatal(err)
	}
	registry, err := sandbox.NewSessionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	uppers, err := os.MkdirTemp(filepath.Dir(layers), "ordered-uppers-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(uppers) })
	backend, err := sboxdocker.New(sboxdocker.Config{Sessions: registry, SandboxImage: image, LayersDir: layers, UppersDir: uppers})
	if err != nil {
		t.Fatal(err)
	}
	pool := sandbox.NewBackendPool(backend, sandbox.ResourceLimits{}, registry)
	t.Cleanup(pool.Cleanup)
	f := newBotFactoryFixture(t)
	f.services.Settings = studioLayerSettings{template: "team-live-proof"}
	cfg := &config.AppConfig{}
	chain := []string{"@base", platform, filepath.Base(teamDir)}
	inputs, err := chatruntime.Build(t.Context(), chatruntime.BuildOptions{
		Principal: f.req.Principal, Services: f.services, ResourceScope: chatruntime.ResourceScopePersonal, AppConfig: cfg,
		Templates: chatruntime.SandboxSelectors{TemplateLayerChain: func(context.Context, string) []string { return chain }},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inputs.Close() })
	id := "ordered-live-" + time.Now().Format("150405.000000000")
	factory := newStudioChatRuntimeFactory(ChatFactoryConfig{AppConfig: cfg}, ChatCatalogResources{Backend: backend, Pool: pool, SessionRegistry: registry}, nil)
	runtime, err := factory(t.Context(), api.StudioChatRuntimeRequest{Inputs: inputs, AppConfig: cfg, LLM: provider.NewPlaceholderLLM(), SessionService: session.InMemoryService(), SessionID: id, UserID: f.req.Principal.Subject})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.Cleanup)
	ctx := orderedLayerToolContext{runtimeTestToolContext: runtimeTestToolContext{lifetime: t.Context()}, id: id}
	entry := runtime.ChatAgent.ToolIndex.GetToolEntry("browser_navigate")
	if entry == nil {
		t.Fatal("browser_navigate missing")
	}
	out, err := entry.Tool.(chatRuntimeRunnable).Run(ctx, map[string]any{"url": "https://example.com"})
	if err != nil {
		t.Fatalf("browser-first navigation: %v", err)
	}
	t.Logf("browser_navigate: %v", out)
	share := runtime.ChatAgent.ToolIndex.GetToolEntry("browser_request_human")
	if share == nil {
		t.Fatal("browser_request_human missing")
	}
	shared, err := share.Tool.(chatRuntimeRunnable).Run(ctx, map[string]any{"reason": "Verify sharing survives turn completion", "capture_actions": false})
	if err != nil {
		t.Fatalf("sharing: %v", err)
	}
	t.Logf("Sharing started: %v", shared)
	runtime.Cleanup()
	// Turn completion must leave the visible page alive, not an empty VNC desktop.
	live, err := backend.Exec(t.Context(), id, sandbox.ExecSpec{Command: []string{"/usr/local/bin/astonish-shell", "sh", "-c", `curl -fsS http://127.0.0.1:9222/json/list`}})
	if err != nil || live == nil || live.ExitCode != 0 || !strings.Contains(string(live.Stdout), "Example Domain") {
		t.Fatalf("browser closed after turn cleanup: %+v %v", live, err)
	}
	second, err := factory(t.Context(), api.StudioChatRuntimeRequest{Inputs: inputs, AppConfig: cfg, LLM: provider.NewPlaceholderLLM(), SessionService: session.InMemoryService(), SessionID: id, UserID: f.req.Principal.Subject})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(second.Cleanup)
	secondNavigate := second.ChatAgent.ToolIndex.GetToolEntry("browser_navigate")
	if _, err := secondNavigate.Tool.(chatRuntimeRunnable).Run(ctx, map[string]any{"url": "https://example.com"}); err != nil {
		t.Fatal(err)
	}
	second.Cleanup()
	live, err = backend.Exec(t.Context(), id, sandbox.ExecSpec{Command: []string{"/usr/local/bin/astonish-shell", "sh", "-c", `curl -fsS http://127.0.0.1:9222/json/list`}})
	if err != nil || live == nil || live.ExitCode != 0 || !strings.Contains(string(live.Stdout), "Example Domain") {
		t.Fatalf("second turn closed shared browser: %+v %v", live, err)
	}
	doneCtx, err := execution.WithPrincipal(t.Context(), f.req.Principal)
	if err != nil {
		t.Fatal(err)
	}
	done := httptest.NewRecorder()
	api.BrowserHandoffDoneHandler(done, httptest.NewRequest(http.MethodPost, "/api/browser/handoff-done?session_id="+id, nil).WithContext(doneCtx))
	if done.Code != http.StatusOK {
		t.Fatalf("sharing Done after turn cleanup: %d %s", done.Code, done.Body.String())
	}
	t.Log("Visible browser survived turn cleanup; owner Done succeeded")
	res, err := backend.Exec(t.Context(), id, sandbox.ExecSpec{Command: []string{"/usr/local/bin/astonish-shell", "sh", "-c", `test -x /usr/bin/chromium && test -x /usr/bin/Xkasmvnc && test -x /usr/bin/socat && test "$(cat /etc/hostname)" = ordered-team-proof && tr '\0' '\n' < /proc/1/environ | grep '^ASTONISH_LAYER_CHAIN='`}})
	if err != nil || res == nil || res.ExitCode != 0 {
		t.Fatalf("overlay/team precedence: %+v %v", res, err)
	}
	if strings.TrimSpace(string(res.Stdout)) != "ASTONISH_LAYER_CHAIN="+strings.Join(chain, ",") {
		t.Fatalf("live chain: %s; want %v", res.Stdout, chain)
	}
	t.Logf("Live oldest-first chain and team override verified: %s", res.Stdout)
}

type orderedLayerToolContext struct {
	runtimeTestToolContext
	id string
}

func (c orderedLayerToolContext) SessionID() string { return c.id }

// The first lookup pins the backend client's recipe. Email catalog construction
// must not discard the resolved chain before browser/shell/MCP tools can use it.
func TestStudioChatRuntimeFactoryPinsOrderedLayerChain(t *testing.T) {
	for _, tc := range []struct {
		name     string
		template string
		chain    []string
	}{
		{"seed", "", []string{"@base"}},
		{"platform", "", []string{"@base", "platform"}},
		{"team", "team-example", []string{"@base", "platform", "team"}},
		{"multiple-ancestors", "team-example", []string{"@base", "platform", "team-parent", "team"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBotFactoryFixture(t)
			f.services.Settings = studioLayerSettings{template: tc.template}
			cfg := &config.AppConfig{}
			inputs, err := chatruntime.Build(t.Context(), chatruntime.BuildOptions{
				Principal: f.req.Principal, Services: f.services, ResourceScope: chatruntime.ResourceScopePersonal, AppConfig: cfg,
				Templates: chatruntime.SandboxSelectors{
					BaseLayerChain: func(context.Context) []string { return tc.chain },
					TemplateLayerChain: func(_ context.Context, template string) []string {
						if template != tc.template {
							t.Fatalf("wrong template: %s", template)
						}
						return tc.chain
					},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = inputs.Close() })
			backend := &productionCapabilityBackend{}
			pool := &studioLayerPool{productionCapabilityPool: productionCapabilityPool{backend: backend, client: &emailRecordingClient{backend: backend}}}
			factory := newStudioChatRuntimeFactory(ChatFactoryConfig{AppConfig: cfg}, ChatCatalogResources{Backend: backend, Pool: pool}, nil)
			runtime, err := factory(t.Context(), api.StudioChatRuntimeRequest{Inputs: inputs, AppConfig: cfg, LLM: provider.NewPlaceholderLLM(), SessionService: session.InMemoryService(), SessionID: "layer-owner", UserID: f.req.Principal.Subject})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(runtime.Cleanup)
			if !pool.acquired || pool.template != tc.template || !reflect.DeepEqual(pool.chain, tc.chain) {
				t.Fatalf("first sandbox acquisition lost ordered recipe: template=%q chain=%v; want template=%q chain=%v", pool.template, pool.chain, tc.template, tc.chain)
			}
			if runtime.ChatAgent.ToolIndex.GetToolEntry("browser_navigate") == nil || runtime.ChatAgent.ToolIndex.GetToolEntry("email_list") == nil {
				t.Fatal("missing browser/email tools")
			}
		})
	}
}
