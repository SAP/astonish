package common

import (
	"context"
	"io"
	"strings"
	"testing"
)

type generatedSinkFixture struct{}

func (*generatedSinkFixture) Produce(context.Context, GeneratedArtifactInput) (*GeneratedArtifactReceipt, error) {
	return nil, nil
}
func TestGeneratedArtifactContext(t *testing.T) {
	if GeneratedArtifactSinkFromContext(nil) != nil || GeneratedArtifactSinkFromContext(context.Background()) != nil { //nolint:staticcheck // SA1012: intentional nil-context contract verifies no ambient artifact sink.
		t.Fatal("ambient sink")
	}
	sink := &generatedSinkFixture{}
	ctx := WithGeneratedArtifactSink(context.Background(), sink)
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	if GeneratedArtifactSinkFromContext(child) != sink {
		t.Fatal("child lost original sink")
	}
	var got string
	ctx = WithGeneratedImageObserver(ctx, func(data []byte, format string) { got = string(data) + ":" + format })
	ObserveGeneratedImage(ctx, []byte("bytes"), "png")
	if got != "bytes:png" {
		t.Fatal("memory-only observer lost bytes")
	}
	reader := func(context.Context, string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("recording")), nil
	}
	if CompletedRecordingReaderFromContext(WithCompletedRecordingReader(ctx, reader)) == nil {
		t.Fatal("recording reader lost")
	}
}
