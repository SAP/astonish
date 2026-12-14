package launcher

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/store"
)

type bootstrapOverlapFiles struct {
	store.BotFiles
	mu     sync.Mutex
	opened int
	all    chan struct{}
}

func (*bootstrapOverlapFiles) BotBootstrapReadsConcurrent() bool { return true }

func (f *bootstrapOverlapFiles) Open(ctx context.Context, id store.BotID, name string, r store.BotFileRange) (*store.BotFileStream, error) {
	f.mu.Lock()
	f.opened++
	if f.opened == 2 {
		close(f.all)
	}
	f.mu.Unlock()
	select {
	case <-f.all:
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.BotFiles.Open(ctx, id, name, r)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestBotBootstrapDocumentsOverlap(t *testing.T) {
	f := newBotFactoryFixture(t)
	files := &bootstrapOverlapFiles{BotFiles: f.files, all: make(chan struct{})}
	ctx, cancel := context.WithTimeout(f.ctx, time.Second)
	defer cancel()
	projection, err := loadBotBootstrapDocuments(ctx, f.services.PersonalBots, files, f.req.Bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(projection.Documents) != 2 || files.opened != 2 || projection.Documents[0].Name != "IDENTITY.md" || projection.Documents[1].Name != "MEMORY.md" {
		t.Fatalf("unexpected projection/read count: %+v %d", projection, files.opened)
	}
}

type bootstrapMissingFiles struct {
	store.BotFiles
	missing string
}

func (*bootstrapMissingFiles) BotBootstrapReadsConcurrent() bool { return true }

func (f *bootstrapMissingFiles) Open(ctx context.Context, id store.BotID, name string, r store.BotFileRange) (*store.BotFileStream, error) {
	if name == f.missing {
		return nil, store.ErrBotNotFound
	}
	return f.BotFiles.Open(ctx, id, name, r)
}

// A Home without the Bot-owned IDENTITY.md still bootstraps: the missing file
// projects as empty and editable instead of failing the run.
func TestBotBootstrapDocumentsMissingIdentity(t *testing.T) {
	f := newBotFactoryFixture(t)
	files := &bootstrapMissingFiles{BotFiles: f.files, missing: "IDENTITY.md"}
	projection, err := loadBotBootstrapDocuments(f.ctx, f.services.PersonalBots, files, f.req.Bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(projection.Documents) != 2 || projection.Documents[0].Content != "" || projection.Documents[0].ReadOnly {
		t.Fatalf("missing identity: %+v", projection)
	}
	files.missing = "MEMORY.md"
	if _, err := loadBotBootstrapDocuments(f.ctx, f.services.PersonalBots, files, f.req.Bot.ID); err == nil {
		t.Fatal("missing MEMORY.md must still fail")
	}
}
