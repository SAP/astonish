package common

import (
	"context"
	"io"
)

// GeneratedArtifactInput is supplied by concrete output producers, never parsed
// from model claims. Body is consumed synchronously before Produce returns.
type GeneratedArtifactInput struct {
	Producer    string
	CallID      string
	OutputIndex int
	Basename    string
	MediaType   string
	SizeBytes   int64
	Body        io.Reader
	// SupersedesID is supplied only by a trusted revision adapter.
	SupersedesID string
}

type GeneratedArtifactReceipt struct {
	ArtifactID string `json:"artifact_id"`
	Path       string `json:"path"`
	MediaType  string `json:"media_type"`
	SizeBytes  int64  `json:"size_bytes"`
	SHA256     string `json:"sha256"`
}

type GeneratedArtifactSink interface {
	Produce(context.Context, GeneratedArtifactInput) (*GeneratedArtifactReceipt, error)
}

type generatedArtifactSinkKey struct{}

func WithGeneratedArtifactSink(ctx context.Context, sink GeneratedArtifactSink) context.Context {
	return context.WithValue(ctx, generatedArtifactSinkKey{}, sink)
}
func GeneratedArtifactSinkFromContext(ctx context.Context) GeneratedArtifactSink {
	if ctx == nil {
		return nil
	}
	sink, _ := ctx.Value(generatedArtifactSinkKey{}).(GeneratedArtifactSink)
	return sink
}

// GeneratedImageObserver transports producer-owned bytes only in memory. It is
// deliberately separate from serializable receipts and durable session events.
type GeneratedImageObserver func([]byte, string)
type generatedImageObserverKey struct{}

func WithGeneratedImageObserver(ctx context.Context, observe GeneratedImageObserver) context.Context {
	return context.WithValue(ctx, generatedImageObserverKey{}, observe)
}
func ObserveGeneratedImage(ctx context.Context, data []byte, format string) {
	if ctx == nil {
		return
	}
	if observe, _ := ctx.Value(generatedImageObserverKey{}).(GeneratedImageObserver); observe != nil {
		observe(data, format)
	}
}

// CompletedRecordingReader is scoped by the composition root; it accepts only
// the concrete recorder's finalized path, never a model's claimed output path.
type CompletedRecordingReader func(context.Context, string) (io.ReadCloser, error)
type completedRecordingReaderKey struct{}

func WithCompletedRecordingReader(ctx context.Context, reader CompletedRecordingReader) context.Context {
	return context.WithValue(ctx, completedRecordingReaderKey{}, reader)
}
func CompletedRecordingReaderFromContext(ctx context.Context) CompletedRecordingReader {
	if ctx == nil {
		return nil
	}
	reader, _ := ctx.Value(completedRecordingReaderKey{}).(CompletedRecordingReader)
	return reader
}
