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
	if f.opened == 5 {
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
	if len(projection.Documents) != 5 || files.opened != 5 {
		t.Fatalf("unexpected projection/read count: %+v %d", projection, files.opened)
	}
}
