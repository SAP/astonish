package daemon

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

type homePreparationResource struct {
	closed *int
	err    error
}

func (r *homePreparationResource) Close() error { *r.closed++; return r.err }

type homePreparationFiles struct {
	sandbox.BotHomeFilesBackend
	creates, closes, stats int
	closeErr               error
	operation              *sandbox.BotHomeFileOperation
}

func (b *homePreparationFiles) StatBotHomeFile(ctx context.Context, h *sandbox.BotHomeBinding, path string) (*store.BotFileEntry, error) {
	b.stats++
	op := sandbox.BotHomeFileOperationFromContext(ctx)
	if op == nil {
		return nil, errors.New("document preparation has no attachment lifetime")
	}
	if b.operation != nil && op != b.operation {
		return nil, errors.New("preparation changed attachment lifetime")
	}
	b.operation = op
	_, _, release, err := op.Borrow(ctx, "read-only", func(context.Context) (sandbox.BotHomeFileResource, error) {
		b.creates++
		return &homePreparationResource{closed: &b.closes, err: b.closeErr}, nil
	})
	if err != nil {
		return nil, err
	}
	if err = release(true); err != nil {
		return nil, err
	}
	return &store.BotFileEntry{Path: path, Kind: store.BotFileRegular}, nil
}

// OpenBotHomeFile returns empty bytes: every document exists and nothing merges.
func (b *homePreparationFiles) OpenBotHomeFile(ctx context.Context, _ *sandbox.BotHomeBinding, path string, _ store.BotFileRange) (*store.BotFileStream, error) {
	if sandbox.BotHomeFileOperationFromContext(ctx) != b.operation {
		return nil, errors.New("preparation changed attachment lifetime")
	}
	return &store.BotFileStream{ReadCloser: io.NopCloser(strings.NewReader("")), Entry: store.BotFileEntry{Path: path, Kind: store.BotFileRegular}}, nil
}
func TestBotHomeDocumentsBoundedAttachmentLifetime(t *testing.T) {
	for _, failClose := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "cleanup-error"}[failClose], func(t *testing.T) {
			b := &homePreparationFiles{}
			if failClose {
				b.closeErr = errors.New("cleanup failed")
			}
			err := initializeBotHomeDocuments(t.Context(), b, &sandbox.BotHomeBinding{}, store.DefaultBotVersion(), func(commit func() error) error { return commit() })
			if failClose && !errors.Is(err, b.closeErr) || !failClose && err != nil {
				t.Fatalf("error=%v", err)
			}
			if b.stats != 5 || b.creates != 1 || b.closes != 1 {
				t.Fatalf("stats=%d creates=%d closes=%d", b.stats, b.creates, b.closes)
			}
			_, _, _, err = b.operation.Borrow(t.Context(), "read-only", func(context.Context) (sandbox.BotHomeFileResource, error) {
				t.Fatal("closed operation reused")
				return nil, nil
			})
			if err == nil {
				t.Fatal("preparation lifetime escaped")
			}
		})
	}
}
