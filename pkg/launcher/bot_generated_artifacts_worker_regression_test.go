package launcher

import (
	"context"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/session"
)

type builtinWorkerRegistry struct {
	botFactoryTestRepo
	store.BotArtifactStore
	registry generatedRegistryFixture
}

func (r *builtinWorkerRegistry) Get(c context.Context, id store.BotID) (*store.Bot, error) {
	return r.botFactoryTestRepo.Get(c, id)
}

func (r *builtinWorkerRegistry) CommitArtifact(c context.Context, q store.BotArtifactCommit) (*store.BotArtifactRecord, error) {
	return r.registry.CommitArtifact(c, q)
}
func (r *builtinWorkerRegistry) GetArtifact(c context.Context, b store.BotID, id uuid.UUID) (*store.BotArtifactRecord, error) {
	return r.registry.GetArtifact(c, b, id)
}
func TestEmployeeWorkerBuiltinOutputRegistration(t *testing.T) {
	f := newBotFactoryFixture(t)
	f.files.scope = store.BotContentScope{BotID: f.req.Bot.ID, OwnerID: f.req.Bot.OwnerID.String()}
	registry := &builtinWorkerRegistry{botFactoryTestRepo: botFactoryTestRepo{fixture: f}}
	f.services.Bots, f.services.PersonalBots = registry, registry
	got, err := f.construct(t)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Cleanup()
	parent := botFactoryModelForTest(t, got.Agent.LLM).binding
	ss := session.InMemoryService()
	id := uuid.NewString()
	if _, err = ss.Create(f.ctx, &session.CreateRequest{AppName: "astonish", UserID: f.req.Bot.OwnerID.String(), SessionID: id}); err != nil {
		t.Fatal(err)
	}
	worker, err := got.WorkerFactory(agent.WithBotPrivateWorkerExecution(parent.owner), api.BotEmployeeWorkerRequest{Request: f.req, ConversationID: id, Sessions: ss})
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Cleanup()
	b := botFactoryModelForTest(t, worker.Agent.LLM).binding
	if !b.workerOnly {
		t.Fatal("not actual workerOnly composition")
	}
	if _, ok := common.GeneratedArtifactSinkFromContext(b.owner).(*employeeCorrectionArtifactSink); !ok {
		t.Fatal("missing composed correction wrapper")
	}
	t.Logf("parent service %T worker service %T", bot.EmployeeWorkerControlServiceFromContext(parent.owner), bot.EmployeeWorkerControlServiceFromContext(b.owner))
	call := botFactoryHandoffContext{base: b.owner, session: f.req.Run.SessionID.String(), functionCallID: "saved-output"}
	entry, err := f.files.Write(f.ctx, f.req.Bot.ID, store.BotFileWrite{Path: "outputs/generated.md", SizeBytes: 11, Body: strings.NewReader("saved bytes"), CreateOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{"path": "/workspace/outputs/generated.md", "readback_sha256": entry.SHA256, "content_changed": true}
	if err = registerBotBuiltinOutput(call, "write_file", map[string]any{"path": out["path"], "content": "saved bytes"}, out); err != nil {
		t.Fatal(err)
	}
	if out["artifact"] == nil || registry.registry.commits != 1 || len(worker.PublishedFiles()) != 1 {
		t.Fatalf("worker output silently lost: result=%v commits=%d published=%d", out, registry.registry.commits, len(worker.PublishedFiles()))
	}
	// Genuine continued-worker correction and callback coverage lives in
	// TestEmployeeArtifactCorrectionHTTPAcceptance (HTTP + actual NodeTool).
}
