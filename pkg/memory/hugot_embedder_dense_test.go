package memory

import (
	"context"
	"strings"
	"testing"
)

// denseEmbeddingText is technical text that tokenizes at well under 3
// characters per token (paths, hashes, numbers, symbols), the shape of a team
// report or tool log that reaches the memory query.
func denseEmbeddingText() string {
	var b strings.Builder
	for b.Len() < 4000 {
		b.WriteString(`{"path":"/root/workspace/outputs/gpt-ada/image-test/boot_t6.png","w":1920,"h":960,"sha":"3f9a1c7e","ts":"00:04:31"} `)
	}
	return b.String()
}

// TestHugotEmbeddingFuncDenseTextFitsModel reproduces the Bot failure where a
// 1,400-character query tokenized to 525 tokens and the 512-position model
// panicked ("got shapes [1 525 384] and [1 512 384]").
func TestHugotEmbeddingFuncDenseTextFitsModel(t *testing.T) {
	skipIfNoModel(t)
	embedder, err := NewHugotEmbedder(testModelsDir(t), false)
	if err != nil {
		t.Fatalf("NewHugotEmbedder failed: %v", err)
	}
	defer embedder.Close()
	got, err := embedder.EmbeddingFunc()(context.Background(), denseEmbeddingText())
	if err != nil {
		t.Fatalf("dense text must embed: %v", err)
	}
	if len(got) != 384 {
		t.Fatalf("dimensions = %d, want 384", len(got))
	}
}
