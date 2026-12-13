package launcher

import (
	"context"
	"errors"
	"sync"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
)

// bootstrapBotFiles owns only the streams of this synchronous bootstrap.
// It is never installed on Services or retained by an agent. Documents.Load still
// checks current Bot metadata, bounds and hashes each stream, and closes it.
type bootstrapBotFiles struct {
	store.BotFiles
	streams map[string]*store.BotFileStream
}

func (f *bootstrapBotFiles) Open(ctx context.Context, id store.BotID, name string, r store.BotFileRange) (*store.BotFileStream, error) {
	if stream, ok := f.streams[name]; ok {
		delete(f.streams, name)
		return stream, nil
	}
	return f.BotFiles.Open(ctx, id, name, r)
}

// BotBootstrapReadsConcurrent opts the production stateless file adapter into
// independent opens. Other BotFiles implementations keep their serial contract.
func (*BotHomeManager) BotBootstrapReadsConcurrent() bool { return true }

// loadBotBootstrapDocuments overlaps independent bounded Home reads. Every Open
// still resolves its current scoped binding and enforces filesystem confinement.
// Cancel/join all readers before returning, then run the existing document
// validation unchanged; the caller rechecks authority after this operation.
func loadBotBootstrapDocuments(ctx context.Context, repo store.BotStore, files store.BotFiles, id store.BotID) (*bot.DocumentProjection, error) {
	parallel, ok := files.(interface{ BotBootstrapReadsConcurrent() bool })
	if !ok || !parallel.BotBootstrapReadsConcurrent() {
		documents, err := bot.NewDocuments(repo, files)
		if err != nil {
			return nil, err
		}
		return documents.Load(ctx, id, 0)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	names := []bot.DocumentName{bot.DocumentIdentity, bot.DocumentMemory}
	streams := make([]*store.BotFileStream, len(names))
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func(i int, name bot.DocumentName) {
			defer wg.Done()
			limit := bot.BotCriticalDocumentBytes
			if name == bot.DocumentMemory {
				limit = bot.BotMemoryBootstrapBytes
			}
			streams[i], errs[i] = files.Open(ctx, id, string(name), store.BotFileRange{Length: int64(limit + 1)})
			if errs[i] != nil && !(name == bot.DocumentIdentity && errors.Is(errs[i], store.ErrBotNotFound)) {
				cancel()
			}
		}(i, name)
	}
	wg.Wait()
	prefetched := &bootstrapBotFiles{BotFiles: files, streams: make(map[string]*store.BotFileStream, len(names))}
	defer func() {
		for _, stream := range prefetched.streams {
			if stream != nil && stream.ReadCloser != nil {
				_ = stream.Close()
			}
		}
	}()
	var firstErr error
	for i, name := range names {
		if name == bot.DocumentIdentity && errors.Is(errs[i], store.ErrBotNotFound) {
			// A missing Bot-owned identity is valid; Load reopens and projects it empty.
			continue
		}
		prefetched.streams[string(name)] = streams[i]
		if firstErr == nil && errs[i] != nil {
			firstErr = errs[i]
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	documents, err := bot.NewDocuments(repo, prefetched)
	if err != nil {
		return nil, err
	}
	return documents.Load(ctx, id, 0)
}
