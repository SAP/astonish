package launcher

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"

	"encoding/json"
	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
	"github.com/google/uuid"
	"google.golang.org/adk/tool"
)

const botGeneratedArtifactLimit int64 = 32 << 20

// botGeneratedArtifactSink is bound once to the original owner/run. Neither
// child contexts nor model-claimed paths can select its repository or Home.
type botGeneratedArtifactSink struct {
	adapter *botFileAdapter
	binding *botFactoryBinding
	mu      sync.Mutex
	staged  map[string]BotPublishedFileReceipt
	ready   map[string]*common.GeneratedArtifactReceipt
}

func newBotGeneratedArtifactSink(a *botFileAdapter, b *botFactoryBinding) *botGeneratedArtifactSink {
	return &botGeneratedArtifactSink{adapter: a, binding: b, staged: map[string]BotPublishedFileReceipt{}, ready: map[string]*common.GeneratedArtifactReceipt{}}
}

func (s *botGeneratedArtifactSink) repository() store.BotArtifactStore {
	if s == nil || s.adapter == nil || s.adapter.scope == nil || s.adapter.scope.Services == nil {
		return nil
	}
	services := s.adapter.scope.Services
	repo := services.Bots
	if s.adapter.request.Bot.Scope == store.BotScopePersonal {
		repo = services.PersonalBots
	}
	registry, _ := repo.(store.BotArtifactStore)
	return registry
}

func (s *botGeneratedArtifactSink) Produce(ctx context.Context, in common.GeneratedArtifactInput) (*common.GeneratedArtifactReceipt, error) {
	if ctx == nil || s == nil || s.adapter == nil {
		return nil, store.ErrBotForbidden
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.binding != nil {
		if err := s.binding.check(ctx); err != nil {
			return nil, err
		}
	}
	if in.Producer == "" || in.CallID == "" || len(in.Producer) > 128 || len(in.CallID) > 256 || strings.ContainsAny(in.Producer+in.CallID, "\x00\r\n") || in.OutputIndex < 0 || in.OutputIndex > 1023 || in.Body == nil || in.SizeBytes < 1 || in.SizeBytes > botGeneratedArtifactLimit || in.Basename == "" || in.Basename != path.Base(in.Basename) || in.Basename == "." || in.Basename == ".." || len(in.Basename) > 200 || strings.ContainsAny(in.Basename, "\\\x00\r\n") {
		return nil, fmt.Errorf("generated output: %w", store.ErrBotInvalid)
	}
	media, params, err := mime.ParseMediaType(in.MediaType)
	if err != nil || media != in.MediaType || len(params) != 0 {
		return nil, store.ErrBotInvalid
	}
	registry := s.repository()
	if registry == nil {
		return nil, store.ErrBotUnsupported
	}
	data, err := io.ReadAll(io.LimitReader(in.Body, in.SizeBytes+1))
	if err != nil {
		return nil, fmt.Errorf("generated output stream: %w", err)
	}
	if int64(len(data)) != in.SizeBytes {
		return nil, fmt.Errorf("generated output size mismatch: %w", store.ErrBotInvalid)
	}
	// Concrete producers supply MIME, but raster and PDF claims still must match
	// actual bytes. Inert HTML/SVG remain download-only at the API boundary.
	if media == "image/png" || media == "image/jpeg" {
		_, format, e := image.DecodeConfig(bytes.NewReader(data))
		if e != nil || "image/"+format != media {
			return nil, fmt.Errorf("generated raster MIME mismatch: %w", store.ErrBotInvalid)
		}
	} else if media == "application/pdf" && !bytes.HasPrefix(data, []byte("%PDF-")) {
		return nil, store.ErrBotInvalid
	} else if media == "video/mp4" && (len(data) < 12 || string(data[4:8]) != "ftyp") {
		return nil, store.ErrBotInvalid
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	req := s.adapter.request
	key := store.BotArtifactDedupKey(req.Run.ID, in.Producer, in.CallID, in.OutputIndex)
	var supersedes *uuid.UUID
	if in.SupersedesID != "" {
		id, err := uuid.Parse(in.SupersedesID)
		if err != nil || id == uuid.Nil {
			return nil, store.ErrBotInvalid
		}
		supersedes = &id
	}
	lease := req.Run.Lease
	if req.CurrentLease != nil {
		lease = req.CurrentLease()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// The immutable snapshot key determines identity across runtime reconstruction.
	// Recheck the repository's current lease even for a previously ready output.
	snapshotKey := "runs/" + req.Run.ID.String() + "/generated/" + key
	artifactID := uuid.NewSHA1(req.Run.ID, []byte(snapshotKey+":"+digest))
	prior, lookupErr := registry.GetArtifact(ctx, req.Bot.ID, artifactID)
	if lookupErr != nil && !errors.Is(lookupErr, store.ErrBotNotFound) {
		return nil, lookupErr
	}
	if prior != nil {
		if prior.RunID != req.Run.ID || prior.HomeID != req.Bot.Home.ID || prior.Producer != in.Producer || prior.CallID != in.CallID || prior.OutputIndex != in.OutputIndex || prior.SHA256 != digest || prior.MediaType != media || prior.SizeBytes != in.SizeBytes || prior.ContentRef == nil || prior.ContentRef.Validate() != nil {
			return nil, store.ErrBotConflict
		}
		record, err := registry.CommitArtifact(ctx, store.BotArtifactCommit{Lease: lease, Artifact: prior.BotArtifact, Producer: in.Producer, CallID: in.CallID, OutputIndex: in.OutputIndex, SupersedesID: supersedes})
		if err != nil {
			return nil, err
		}
		if record == nil || record.ID != prior.ID {
			return nil, store.ErrBotConflict
		}
		s.adapter.receipts.add(BotPublishedFileReceipt{RunID: req.Run.ID, Path: prior.RelativePath, Title: prior.Title, Purpose: prior.Purpose, MemorySummary: prior.MemorySummary, Ref: *prior.ContentRef, MediaType: media, ArtifactID: prior.ID.String()})
		return &common.GeneratedArtifactReceipt{ArtifactID: prior.ID.String(), Path: prior.RelativePath, MediaType: media, SizeBytes: in.SizeBytes, SHA256: digest}, nil
	}
	if prior := s.ready[key]; prior != nil && (prior.SHA256 != digest || prior.MediaType != media || prior.SizeBytes != in.SizeBytes) {
		return nil, store.ErrBotConflict
	}
	receipt, exists := s.staged[key]
	if exists && (receipt.Ref.SHA256 != digest || receipt.MediaType != media) {
		return nil, store.ErrBotConflict
	}
	if !exists {
		f, e := s.adapter.files(ctx)
		if e != nil {
			return nil, e
		}
		output := "outputs/generated/" + key + "/" + in.Basename
		entry, e := f.Write(ctx, req.Bot.ID, store.BotFileWrite{Path: output, SizeBytes: in.SizeBytes, Body: bytes.NewReader(data), CreateOnly: true})
		// A retry after a snapshot/registration failure may reuse only the exact
		// create-only output selected by this identity, never overwrite saved bytes.
		if errors.Is(e, store.ErrBotConflict) {
			entry, e = f.Stat(ctx, req.Bot.ID, output)
		}
		if e != nil {
			return nil, fmt.Errorf("save generated output: %w", e)
		}
		if entry == nil || entry.Kind != store.BotFileRegular || entry.SizeBytes != in.SizeBytes || entry.SHA256 != digest {
			return nil, store.ErrBotConflict
		}
		ref, e := f.PublishSnapshot(ctx, req.Bot.ID, output, snapshotKey, nil)
		if e != nil {
			return nil, fmt.Errorf("snapshot saved generated output %s: %w", output, e)
		}
		if ref == nil || ref.Validate() != nil || ref.Kind != store.BotContentArtifact || ref.Scope.BotID != req.Bot.ID || ref.Scope.OwnerID != req.Bot.OwnerID.String() || ref.SHA256 != digest || ref.SizeBytes != in.SizeBytes {
			return nil, store.ErrBotConflict
		}
		receipt = BotPublishedFileReceipt{RunID: req.Run.ID, Path: output, Title: in.Basename, Purpose: "Generated by " + in.Producer, MemorySummary: "Saved output " + in.Basename, Ref: *ref, MediaType: media}
		s.staged[key] = receipt
	}
	ref := receipt.Ref
	artifact := store.BotArtifact{ID: uuid.NewSHA1(req.Run.ID, []byte(ref.Key+":"+ref.SHA256)), HomeID: req.Bot.Home.ID, RelativePath: receipt.Path, SHA256: digest, Title: receipt.Title, Purpose: receipt.Purpose, MemorySummary: receipt.MemorySummary, SizeBytes: in.SizeBytes, MediaType: media, ContentRef: &ref}
	record, err := registry.CommitArtifact(ctx, store.BotArtifactCommit{Lease: lease, Artifact: artifact, Producer: in.Producer, CallID: in.CallID, OutputIndex: in.OutputIndex, SupersedesID: supersedes})
	if err != nil {
		return nil, fmt.Errorf("register saved generated output %s: %w", receipt.Path, err)
	}
	if record == nil || record.ID != artifact.ID || record.SHA256 != digest {
		return nil, store.ErrBotConflict
	}
	receipt.ArtifactID = record.ID.String()
	s.adapter.receipts.add(receipt)
	ready := &common.GeneratedArtifactReceipt{ArtifactID: record.ID.String(), Path: receipt.Path, MediaType: media, SizeBytes: in.SizeBytes, SHA256: digest}
	s.ready[key] = ready
	copy := *ready
	return &copy, nil
}

func botSavedFileMediaType(name string, prefix []byte) string {
	// Raster/PDF/video types must be established from actual saved bytes.
	media := http.DetectContentType(prefix)
	if media == "application/octet-stream" {
		media = mime.TypeByExtension(path.Ext(name))
	} else if strings.HasPrefix(media, "text/plain") {
		// Sniffed text may be refined by extension (text/markdown, JSON...), but
		// never turned binary: host mime tables map e.g. ".mmd" (Mermaid) to
		// application/vnd.chipnuts.karaoke-mmd and ".ts" to video/mp2t, which
		// would mark readable text as uninspectable binary in review.
		if byExt := mime.TypeByExtension(path.Ext(name)); botTextualMediaType(byExt) {
			media = byExt
		}
	}
	if media == "" {
		media = http.DetectContentType(prefix)
	}
	parsed, _, err := mime.ParseMediaType(media)
	if err != nil {
		return "application/octet-stream"
	}
	return parsed
}

func botTextualMediaType(media string) bool {
	parsed, _, err := mime.ParseMediaType(media)
	if err != nil {
		return false
	}
	switch parsed {
	case "application/json", "application/xml", "application/yaml", "application/javascript", "image/svg+xml":
		return true
	}
	return strings.HasPrefix(parsed, "text/")
}

// registerBotBuiltinOutput is called only inside the successful, pinned NodeTool
// continuation. Reads/edits and arbitrary MCP result paths never enter here.
func registerBotBuiltinOutput(ctx tool.Context, name string, args any, result map[string]any) error {
	sink, ok := common.GeneratedArtifactSinkFromContext(ctx).(botBuiltinArtifactRegistrar)
	if !ok {
		return nil
	}
	return sink.registerBuiltinOutput(ctx, name, args, result, nil)
}

// This private capability preserves pinned NodeTool registration through trusted
// producer decorators without exposing model-selected registry references.
type botBuiltinArtifactRegistrar interface {
	registerBuiltinOutput(tool.Context, string, any, map[string]any, common.GeneratedArtifactSink) error
}

func (sink *botGeneratedArtifactSink) registerBuiltinOutput(ctx tool.Context, name string, args any, result map[string]any, producer common.GeneratedArtifactSink) error {
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	var values map[string]any
	if err = json.Unmarshal(raw, &values); err != nil {
		return err
	}
	values, err = common.NormalizeFileToolArguments(name, values)
	if err != nil {
		return err
	}
	filename, _, verified := tools.VerifiedBuiltinFileReceipt(name, values, result)
	if !verified {
		// Untrusted load metadata cannot publish bytes, but does not change the
		// successful pinned read into a consequential effect failure.
		if name == "load_file" {
			return nil
		}
		return store.ErrBotConflict
	}
	// The retained volume is mounted at /workspace; other sandbox or host paths
	// are not eligible automatic generator output.
	filename = strings.TrimPrefix(filename, "/workspace/")
	if !strings.HasPrefix(filename, "outputs/") || botToolFilePath(filename, false, true) != nil {
		return nil
	}
	files, err := sink.adapter.files(ctx)
	if err != nil {
		return err
	}
	entry, err := files.Stat(ctx, sink.adapter.request.Bot.ID, filename)
	if err != nil {
		return err
	}
	digest := result["readback_sha256"]
	if name == "load_file" {
		digest = result["inspected_sha256"]
	}
	if entry == nil || entry.Kind != store.BotFileRegular || entry.SHA256 != digest {
		if name == "load_file" {
			return nil
		}
		return store.ErrBotConflict
	}
	if producer != nil {
		stream, e := files.Open(ctx, sink.adapter.request.Bot.ID, filename, store.BotFileRange{})
		if e != nil {
			return e
		}
		if stream == nil || stream.ReadCloser == nil {
			return store.ErrBotConflict
		}
		data, e := io.ReadAll(io.LimitReader(stream, botGeneratedArtifactLimit+1))
		closeErr := stream.Close()
		if e != nil {
			return e
		}
		if closeErr != nil {
			return closeErr
		}
		if int64(len(data)) != entry.SizeBytes || fmt.Sprintf("%x", sha256.Sum256(data)) != entry.SHA256 {
			return store.ErrBotConflict
		}
		receipt, e := producer.Produce(ctx, common.GeneratedArtifactInput{Producer: "saved_file", CallID: fmt.Sprintf("%x", sha256.Sum256([]byte(filename+":"+entry.SHA256))), Basename: path.Base(filename), MediaType: botSavedFileMediaType(filename, data), SizeBytes: entry.SizeBytes, Body: bytes.NewReader(data)})
		if e != nil {
			return e
		}
		if receipt == nil {
			return store.ErrBotConflict
		}
		result["artifact"] = *receipt
		return nil
	}
	receipt, err := sink.adapter.publish(ctx, BotPublishFileArgs{Path: filename, Title: path.Base(filename), Purpose: "Completed retained output", MemorySummary: "Saved output " + filename})
	if err != nil {
		return err
	}
	result["artifact"] = common.GeneratedArtifactReceipt{ArtifactID: receipt.ArtifactID, Path: receipt.Path, MediaType: receipt.MediaType, SizeBytes: receipt.Ref.SizeBytes, SHA256: receipt.Ref.SHA256}
	return nil
}
