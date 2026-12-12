package launcher

import (
	"github.com/SAP/astonish/pkg/api"
	"github.com/google/uuid"
	"google.golang.org/adk/session"
	"testing"
)

func TestBotRuntimeEfficiency(t *testing.T) {
	f := newBotFactoryFixture(t)
	builds := 0
	f.ctx = WithChatConstructionObserver(f.ctx, func() { builds++ })
	got, err := f.construct(t)
	if err != nil {
		t.Fatal(err)
	}
	if builds != 1 {
		t.Fatalf("Employee indexes=%d want 1 (legacy: 3)", builds)
	}
	if got.Agent.ToolIndex.GetToolEntry("read_file") != nil {
		t.Fatal("Employee execution leak")
	}
	ss := session.InMemoryService()
	id := uuid.NewString()
	if _, err = ss.Create(f.ctx, &session.CreateRequest{AppName: "astonish", UserID: f.req.Bot.OwnerID.String(), SessionID: id}); err != nil {
		t.Fatal(err)
	}
	worker, err := got.WorkerFactory(f.ctx, api.BotEmployeeWorkerRequest{Request: f.req, ConversationID: id, Sessions: ss})
	if err != nil {
		t.Fatal(err)
	}
	if builds != 3 {
		t.Fatalf("Employee+worker indexes=%d want 3 (legacy: 6)", builds)
	}
	if worker.Agent.ToolIndex.GetToolEntry("read_file") == nil {
		t.Fatal("worker lost guarded execution")
	}
	worker.Cleanup()
	worker.Cleanup()
	got.Cleanup()
	got.Cleanup()
	if f.scopeCleaned != 1 || f.safeCleaned != 1 {
		t.Fatalf("cleanup=%d/%d", f.scopeCleaned, f.safeCleaned)
	}
}
