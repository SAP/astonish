package memory

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/gomlx/go-huggingface/tokenizers/api"
	"github.com/gomlx/gomlx/backends"
	"github.com/gomlx/gomlx/backends/simplego"

	"github.com/SAP/astonish/pkg/config"
	"github.com/knights-analytics/hugot"
	"github.com/knights-analytics/hugot/pipelines"
)

const (
	// DefaultEmbeddingModel is the HuggingFace model used for local embeddings.
	// all-MiniLM-L6-v2 produces 384-dim vectors, is fast on CPU, and is the
	// same model ChromaDB uses by default.
	DefaultEmbeddingModel = "sentence-transformers/all-MiniLM-L6-v2"

	// embeddingPipelineName is the internal name for the Hugot pipeline.
	embeddingPipelineName = "astonish_embedding"
)

// HugotEmbedder wraps a Hugot FeatureExtractionPipeline to provide
// in-process, pure-Go sentence embeddings with zero external dependencies.
type HugotEmbedder struct {
	session   *hugot.Session
	pipeline  *pipelines.FeatureExtractionPipeline
	run       func(context.Context, string) ([]float32, error)
	gate      chan struct{}
	cacheMu   sync.Mutex
	cache     map[string][]float32
	cacheFIFO []string
	inflight  map[string]*embeddingCall
}

type embeddingCall struct {
	done chan struct{}
	emb  []float32
	err  error
}

const embeddingCacheSize = 256

// patchGoMLXBackendForLowCPU works around a deadlock in GoMLX's simplego backend
// that occurs when runtime.NumCPU() is low (typically 1-2 CPUs in containers).
//
// The simplego backend's parallel execution mode uses a worker pool sized by
// runtime.NumCPU(). The DotGeneral operation (matrix multiplication) internally
// calls WaitToStart() to spawn sub-tasks from within an already-running worker
// goroutine. With a small worker pool, this causes a deadlock: all worker slots
// are occupied by goroutines waiting to spawn sub-tasks, but no slots are free.
//
// The fix: override the "go" backend constructor to always use ops_sequential
// when CPU count is low. Sequential execution has negligible performance impact
// for sentence embedding workloads (~140ms per embedding on a single core).
func patchGoMLXBackendForLowCPU() {
	if runtime.NumCPU() > 2 {
		return
	}
	backends.Register(simplego.BackendName, func(config string) (backends.Backend, error) {
		if config == "" {
			config = "ops_sequential"
		} else {
			config += ",ops_sequential"
		}
		return simplego.New(config)
	})
}

// NewHugotEmbedder creates a local embedding pipeline using Hugot's pure Go backend.
// modelsDir is where ONNX models are stored (e.g., ~/.config/astonish/models/).
// The model is downloaded from HuggingFace on first use (~23 MB).
func NewHugotEmbedder(modelsDir string, debugMode bool) (*HugotEmbedder, error) {
	// Patch GoMLX backend before creating the session to avoid deadlock on low-CPU systems.
	patchGoMLXBackendForLowCPU()

	if err := os.MkdirAll(modelsDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create models directory: %w", err)
	}

	// Determine model path on disk.
	// hugot.DownloadModel stores at: modelsDir/sentence-transformers_all-MiniLM-L6-v2/
	modelDirName := "sentence-transformers_all-MiniLM-L6-v2"
	modelPath := filepath.Join(modelsDir, modelDirName)

	// Download if not present
	if _, err := os.Stat(modelPath); os.IsNotExist(err) {
		fmt.Printf("Downloading embedding model (one-time, ~23 MB)...\n")
		if debugMode {
			slog.Debug("hugot downloading embedding model", "model", DefaultEmbeddingModel)
		}
		opts := hugot.NewDownloadOptions()
		opts.Verbose = debugMode
		opts.OnnxFilePath = "onnx/model.onnx" // Select the standard (non-quantized) ONNX model
		downloadedPath, dlErr := hugot.DownloadModel(context.Background(), DefaultEmbeddingModel, modelsDir, opts)
		if dlErr != nil {
			return nil, fmt.Errorf("failed to download embedding model: %w", dlErr)
		}
		modelPath = downloadedPath
		fmt.Printf("Embedding model ready.\n")
	} else if debugMode {
		slog.Debug("hugot using cached model", "path", modelPath)
	}

	// Create Hugot session with pure Go backend (GoMLX simplego)
	session, err := hugot.NewGoSession(context.Background())
	if err != nil {
		return nil, fmt.Errorf("failed to create Hugot Go session: %w", err)
	}

	// Create FeatureExtraction pipeline with L2 normalization
	pipelineCfg := hugot.FeatureExtractionConfig{
		ModelPath:    modelPath,
		Name:         embeddingPipelineName,
		OnnxFilename: "model.onnx",
		Options: []hugot.FeatureExtractionOption{
			pipelines.WithNormalization(),
		},
	}

	pipeline, err := hugot.NewPipeline(session, pipelineCfg)
	if err != nil {
		_ = session.Destroy()
		return nil, fmt.Errorf("failed to create embedding pipeline: %w", err)
	}

	h := &HugotEmbedder{
		session:  session,
		pipeline: pipeline,
		gate:     make(chan struct{}, 1),
		cache:    make(map[string][]float32),
		inflight: make(map[string]*embeddingCall),
	}
	h.run = func(ctx context.Context, text string) ([]float32, error) {
		text = h.fitToModel(text)
		output, err := h.pipeline.RunPipeline(ctx, []string{text})
		if err != nil {
			return nil, fmt.Errorf("embedding failed: %w", err)
		}
		if output == nil || len(output.Embeddings) == 0 {
			return nil, fmt.Errorf("embedding returned no results")
		}
		return output.Embeddings[0], nil
	}
	return h, nil
}

// embeddingMaxChars is a cheap first cut of the input text before tokenizing.
// The exact limit is the model's position count, enforced by fitToModel:
// dense technical text (paths, hashes, numbers, JSON) can tokenize at under
// 2 characters per token, so a character cap alone does not keep the input
// under the model's 512 positions.
const embeddingMaxChars = 1400

// fitToModel cuts text so its tokenization, including special tokens, fits
// the model's position embeddings. Longer input makes the model graph fail
// with a shape mismatch ("[1 525 384] and [1 512 384]").
func (h *HugotEmbedder) fitToModel(text string) string {
	if h.pipeline == nil || h.pipeline.Model == nil || h.pipeline.Model.Tokenizer == nil || h.pipeline.Model.Tokenizer.GoTokenizer == nil {
		return text
	}
	limit := h.pipeline.Model.MaxPositionEmbeddings
	if limit <= 0 {
		return text
	}
	return fitTokens(h.pipeline.Model.Tokenizer.GoTokenizer.Tokenizer, text, limit)
}

// fitTokens returns the longest prefix of text, cut at a token boundary, that
// encodes to at most limit tokens.
func fitTokens(tk api.Tokenizer, text string, limit int) string {
	for range 4 {
		enc := tk.EncodeWithAnnotations(text)
		if len(enc.IDs) <= limit {
			return text
		}
		special := 0
		var ends []int
		for i := range enc.IDs {
			if i < len(enc.SpecialTokensMask) && enc.SpecialTokensMask[i] == 1 {
				special++
				continue
			}
			if i < len(enc.Spans) {
				ends = append(ends, enc.Spans[i].End)
			}
		}
		keep := limit - special
		if keep <= 0 || len(ends) == 0 {
			return ""
		}
		cut := len(text) * keep / len(enc.IDs)
		if keep < len(ends) && ends[keep-1] > 0 && ends[keep-1] <= len(text) {
			cut = ends[keep-1]
		}
		text = text[:cut]
	}
	return text
}

// EmbeddingFunc returns an EmbeddingFunc that uses the local Hugot pipeline.
// The returned function signature is: func(ctx, text) ([]float32, error).
func (h *HugotEmbedder) EmbeddingFunc() EmbeddingFunc {
	return func(ctx context.Context, text string) ([]float32, error) {
		if len(text) > embeddingMaxChars {
			text = text[:embeddingMaxChars]
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		h.cacheMu.Lock()
		if emb, ok := h.cache[text]; ok {
			h.cacheMu.Unlock()
			return append([]float32(nil), emb...), nil
		}
		if call, ok := h.inflight[text]; ok {
			h.cacheMu.Unlock()
			select {
			case <-call.done:
				return append([]float32(nil), call.emb...), call.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		call := &embeddingCall{done: make(chan struct{})}
		h.inflight[text] = call
		h.cacheMu.Unlock()

		select {
		case h.gate <- struct{}{}:
		case <-ctx.Done():
			h.finishEmbedding(text, call, nil, ctx.Err())
			return nil, ctx.Err()
		}
		emb, err := h.run(ctx, text)
		<-h.gate
		h.finishEmbedding(text, call, emb, err)
		return append([]float32(nil), emb...), err
	}
}

func (h *HugotEmbedder) finishEmbedding(text string, call *embeddingCall, emb []float32, err error) {
	h.cacheMu.Lock()
	defer h.cacheMu.Unlock()
	delete(h.inflight, text)
	call.emb = append([]float32(nil), emb...)
	call.err = err
	if err == nil {
		if len(h.cacheFIFO) == embeddingCacheSize {
			delete(h.cache, h.cacheFIFO[0])
			h.cacheFIFO = h.cacheFIFO[1:]
		}
		h.cache[text] = append([]float32(nil), emb...)
		h.cacheFIFO = append(h.cacheFIFO, text)
	}
	close(call.done)
}

// Close destroys the Hugot session and frees resources.
func (h *HugotEmbedder) Close() error {
	if h.session != nil {
		return h.session.Destroy()
	}
	return nil
}

// resolveLocalEmbedder creates a local embedding function using the Hugot library.
// This runs entirely in-process using the GoMLX pure-Go backend.
func resolveLocalEmbedder(debugMode bool) (*EmbedderResult, error) {
	modelsDir, err := config.GetModelsDir()
	if err != nil {
		return nil, fmt.Errorf("failed to resolve models directory: %w", err)
	}

	embedder, err := NewHugotEmbedder(modelsDir, debugMode)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize local embedder: %w", err)
	}

	return &EmbedderResult{
		EmbeddingFunc: embedder.EmbeddingFunc(),
		Cleanup:       embedder.Close,
	}, nil
}
