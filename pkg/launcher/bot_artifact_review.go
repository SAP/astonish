package launcher

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"reflect"

	"github.com/SAP/astonish/pkg/store"
)

// No agent-selected path is opened. Exact registry or legacy run receipts bind
// immutable reads; storage and the live factory guard recheck owner access.
func (b *botFactoryBinding) artifactReviewReader(scope *BotChatScope, receipts *BotFileReceipts) func(context.Context, store.BotArtifact) ([]byte, error) {
	return func(ctx context.Context, artifact store.BotArtifact) ([]byte, error) {
		ctx = b.bind(ctx)
		if err := b.check(ctx); err != nil {
			return nil, err
		}
		trusted := false
		for _, a := range receipts.Artifacts(b.req) {
			if reflect.DeepEqual(a, artifact) {
				trusted = true
				break
			}
		}
		adapter := &botFileAdapter{request: b.req, scope: scope, receipts: receipts}
		if registry := newBotGeneratedArtifactSink(adapter, b).repository(); registry != nil {
			record, err := registry.GetArtifact(ctx, b.req.Bot.ID, artifact.ID)
			if err == nil {
				if record == nil || record.Validate() != nil || record.HomeID != b.req.Bot.Home.ID || !reflect.DeepEqual(record.BotArtifact, artifact) {
					return nil, store.ErrBotForbidden
				}
				trusted = true
			} else if !errors.Is(err, store.ErrBotNotFound) {
				return nil, err
			}
		}
		if !trusted || artifact.ContentRef == nil {
			return nil, store.ErrBotForbidden
		}
		if artifact.SizeBytes < 0 || artifact.SizeBytes > botGeneratedArtifactLimit {
			return nil, store.ErrBotInvalid
		}
		files, err := adapter.files(ctx)
		if err != nil {
			return nil, err
		}
		stream, err := files.OpenContent(ctx, *artifact.ContentRef, store.BotFileRange{})
		if err != nil {
			return nil, err
		}
		if stream == nil || stream.ReadCloser == nil {
			return nil, store.ErrBotInvalid
		}
		body, err := io.ReadAll(io.LimitReader(stream, artifact.SizeBytes+1))
		closeErr := stream.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if int64(len(body)) != artifact.SizeBytes || fmt.Sprintf("%x", sha256.Sum256(body)) != artifact.SHA256 {
			return nil, store.ErrBotInvalid
		}
		if err := b.check(ctx); err != nil {
			return nil, err
		}
		return body, nil
	}
}
