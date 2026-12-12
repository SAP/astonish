package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"reflect"
	"testing"
	"time"
	"unsafe"

	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/provider"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

type ownershipRegressionDispatch struct {
	t       *testing.T
	target  tool.Tool
	settled bool
}

func (d *ownershipRegressionDispatch) Dispatch(c tool.Context, target tool.Tool, args any, next func(tool.Context, any) (map[string]any, error)) (map[string]any, error) {
	if target != d.target {
		d.t.Fatalf("production policy target replaced: %T", target)
	}
	result, err := next(c, args)
	d.settled = true
	return result, err
}

func TestOwnershipDispatchObserverPreservesDeclarationAndProducer(t *testing.T) {
	data := []byte("exact production screenshot bytes")
	sha := fmt.Sprintf("%x", sha256.Sum256(data))
	productionCalls, ambientCalls := 0, 0
	sink := &browserAcceptanceRegressionSink{}
	owner := common.WithGeneratedImageObserver(common.WithGeneratedArtifactSink(t.Context(), sink), func(raw []byte, format string) {
		productionCalls++
		if !bytes.Equal(raw, data) || format != "png" {
			t.Fatal("production image observer changed")
		}
	})
	producer, err := functiontool.New(functiontool.Config{Name: "browser_take_screenshot", Description: "ownership dispatch fixture"}, func(c tool.Context, _ struct{}) (map[string]any, error) {
		if common.GeneratedArtifactSinkFromContext(c) != sink {
			t.Fatal("production sink replaced")
		}
		common.ObserveGeneratedImage(c, data, "png")
		return map[string]any{"artifact": common.GeneratedArtifactReceipt{ArtifactID: "original", SHA256: sha}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	dispatch := &ownershipRegressionDispatch{t: t, target: producer}
	runtime, err := launcher.NewScopedChatRuntime(t.Context(), launcher.ChatRuntimeDependencies{
		Config: &launcher.ChatFactoryConfig{AppConfig: &config.AppConfig{}}, LLM: provider.NewPlaceholderLLM(), Sessions: session.InMemoryService(),
		Catalog: &launcher.ChatCatalog{MainThreadTools: []tool.Tool{producer}},
	}, launcher.ChatRuntimeHooks{Context: browserAcceptanceRegressionBinding{owner: owner}, Dispatch: dispatch})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.Cleanup)
	candidate := runtime.ChatAgent.ToolIndex.GetToolEntry("browser_take_screenshot").Tool
	receiver := func() any {
		field := reflect.ValueOf(candidate).Elem().FieldByName("chatRuntimeRunnable")
		return reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface() // #nosec G103 -- test-only read of the composition-owned wrapper to verify the exact declaration receiver is retained.
	}
	original := receiver()
	probeCalls, returnCalls := 0, 0
	m := &ownershipModel{liveProbe: func() error { probeCalls++; return nil }}
	m.submissionToolReturn = func(_ context.Context, name string, at time.Time) {
		returnCalls++
		if dispatch.settled || name != "browser_take_screenshot" || at.IsZero() {
			t.Fatal("handler return not observed before production dispatch settlement")
		}
	}
	resources := &api.BotChatResources{Agent: runtime.ChatAgent}
	ownershipInstrument(t, resources, m)
	ownershipInstrument(t, resources, m) // shared bindings must not stack observers
	if receiver() != original {
		t.Fatal("declaration receiver replaced by instrumentation")
	}
	incoming := common.WithGeneratedImageObserver(t.Context(), func([]byte, string) { ambientCalls++ })
	_, err = candidate.(browserAcceptanceRunnable).Run(browserAcceptanceRegressionContext{lifetime: incoming}, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if probeCalls != 1 || returnCalls != 1 || productionCalls != 1 || ambientCalls != 0 {
		t.Fatalf("probe=%d return=%d production=%d ambient=%d", probeCalls, returnCalls, productionCalls, ambientCalls)
	}
	if len(m.captures) != 1 || m.captures[0].id != "original" || m.captures[0].sha != sha || !bytes.Equal(m.captures[0].data, data) {
		t.Fatal("original byte/receipt capture lost")
	}
}
