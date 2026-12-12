package launcher

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"google.golang.org/adk/tool"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

type generatedRegistryFixture struct {
	store.BotStore
	store.BotArtifactStore
	commits int
	fail    error
	last    store.BotArtifactCommit
	records map[string]store.BotArtifactRecord
}

func (r *generatedRegistryFixture) CommitArtifact(_ context.Context, q store.BotArtifactCommit) (*store.BotArtifactRecord, error) {
	r.commits++
	r.last = q
	if r.fail != nil {
		return nil, r.fail
	}
	if r.records == nil {
		r.records = map[string]store.BotArtifactRecord{}
	}
	for _, prior := range r.records {
		if prior.RunID == q.Lease.RunID && prior.Producer == q.Producer && prior.CallID == q.CallID && prior.OutputIndex == q.OutputIndex {
			if prior.ID != q.Artifact.ID || prior.MediaType != q.Artifact.MediaType {
				return nil, store.ErrBotConflict
			}
			return &prior, nil
		}
	}
	record := store.BotArtifactRecord{BotArtifact: q.Artifact, BotID: q.Lease.BotID, RunID: q.Lease.RunID, Producer: q.Producer, CallID: q.CallID, OutputIndex: q.OutputIndex, SupersedesID: q.SupersedesID}
	r.records[record.ID.String()] = record
	return &record, nil
}
func (r *generatedRegistryFixture) GetArtifact(_ context.Context, _ store.BotID, id uuid.UUID) (*store.BotArtifactRecord, error) {
	if record, ok := r.records[id.String()]; ok {
		return &record, nil
	}
	return nil, store.ErrBotNotFound
}
func generatedPNG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func TestBotGeneratedArtifactSaveRegisterRetry(t *testing.T) {
	req, scope, files, ctx := confinedFixture(t)
	registry := &generatedRegistryFixture{}
	scope.Services.PersonalBots = registry
	scope.Services.Bots = registry
	receipts := &BotFileReceipts{}
	sink := newBotGeneratedArtifactSink(&botFileAdapter{request: req, scope: scope, receipts: receipts}, nil)
	data := generatedPNG(t)
	input := common.GeneratedArtifactInput{Producer: "browser_take_screenshot", CallID: "capture-once", Basename: "screenshot.png", MediaType: "image/png", SizeBytes: int64(len(data))}
	input.Body = bytes.NewReader(data)
	registry.fail = errors.New("registration unavailable")
	if _, err := sink.Produce(ctx, input); err == nil {
		t.Fatal("missing registration failure")
	}
	if len(receipts.Snapshot()) != 0 || files.writes != 1 {
		t.Fatal("failure exposed ready receipt or lost working file")
	}
	registry.fail = nil
	input.Body = bytes.NewReader(data)
	got, err := sink.Produce(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(filepath.Join(files.root, got.Path))
	if err != nil || !bytes.Equal(saved, data) {
		t.Fatal("saved bytes changed", err)
	}
	if got.MediaType != "image/png" || got.ArtifactID == "" || files.writes != 1 || len(receipts.Snapshot()) != 1 {
		t.Fatal("not saved once", got)
	}
	input.Body = bytes.NewReader(data)
	if _, err := sink.Produce(ctx, input); err != nil {
		t.Fatal(err)
	}
	if registry.commits != 3 || len(receipts.Snapshot()) != 1 {
		t.Fatal("duplicate registration")
	}
	input.MediaType = "application/octet-stream"
	input.Body = bytes.NewReader(data)
	if _, err := sink.Produce(ctx, input); !errors.Is(err, store.ErrBotConflict) {
		t.Fatal("conflicting identity accepted", err)
	}
}
func TestBotGeneratedArtifactInvalidInput(t *testing.T) {
	req, scope, files, ctx := confinedFixture(t)
	registry := &generatedRegistryFixture{}
	scope.Services.PersonalBots = registry
	scope.Services.Bots = registry
	sink := newBotGeneratedArtifactSink(&botFileAdapter{request: req, scope: scope, receipts: &BotFileReceipts{}}, nil)
	for _, in := range []common.GeneratedArtifactInput{
		{Producer: "capture", CallID: "one", Basename: "x.png", MediaType: "image/png", SizeBytes: 3, Body: bytes.NewBufferString("bad")},
		{Producer: "capture", CallID: "one", Basename: "../x", MediaType: "text/plain", SizeBytes: 1, Body: bytes.NewBufferString("a")},
		{Producer: "capture", CallID: "one", Basename: "x", MediaType: "text/plain", SizeBytes: botGeneratedArtifactLimit + 1, Body: bytes.NewBufferString("a")},
		{Producer: "capture", CallID: "one", Basename: "x", MediaType: "text/plain", SizeBytes: 2, Body: bytes.NewBufferString("a")},
	} {
		if _, err := sink.Produce(ctx, in); err == nil {
			t.Fatal("invalid input accepted")
		}
	}
	if files.writes != 0 || registry.commits != 0 {
		t.Fatal("invalid bytes reached storage")
	}
}
func TestBotGeneratedArtifactModelInlineData(t *testing.T) {
	req, scope, _, ctx := confinedFixture(t)
	registry := &generatedRegistryFixture{}
	scope.Services.PersonalBots = registry
	scope.Services.Bots = registry
	sink := newBotGeneratedArtifactSink(&botFileAdapter{request: req, scope: scope, receipts: &BotFileReceipts{}}, nil)
	var observed []byte
	bound := common.WithGeneratedImageObserver(common.WithGeneratedArtifactSink(ctx, sink), func(data []byte, _ string) { observed = append([]byte(nil), data...) })
	data := generatedPNG(t)
	response := &model.LLMResponse{Content: &genai.Content{Parts: []*genai.Part{{InlineData: &genai.Blob{MIMEType: "image/png", Data: data}}}}}
	index := 0
	if err := saveBotModelImages(bound, response, "model-call", &index); err != nil {
		t.Fatal(err)
	}
	if index != 1 || !bytes.Equal(observed, data) || response.Content.Parts[0].InlineData != nil || response.Content.Parts[0].Text == "" {
		t.Fatal("image not saved before compact event")
	}
}

func TestBotGeneratedArtifactDelegatedOwnership(t *testing.T) {
	original := &generatedSinkFixtureLauncher{}
	forged := &generatedSinkFixtureLauncher{}
	owner := common.WithGeneratedArtifactSink(context.Background(), original)
	binding := &botFactoryBinding{owner: owner}
	caller := common.WithGeneratedArtifactSink(context.Background(), forged)
	if common.GeneratedArtifactSinkFromContext(binding.bind(caller)) != original {
		t.Fatal("delegated caller selected a different sink")
	}
}

type generatedSinkFixtureLauncher struct{}

func (*generatedSinkFixtureLauncher) Produce(context.Context, common.GeneratedArtifactInput) (*common.GeneratedArtifactReceipt, error) {
	return nil, nil
}

func (f *confinedTestFiles) Stat(_ context.Context, _ store.BotID, p string) (*store.BotFileEntry, error) {
	return f.entry(p)
}
func (f *confinedTestFiles) OpenContent(_ context.Context, ref store.BotContentRef, _ store.BotFileRange) (*store.BotFileStream, error) {
	data, ok := f.snapshots[ref.Key]
	if !ok {
		return nil, store.ErrBotNotFound
	}
	return &store.BotFileStream{ReadCloser: io.NopCloser(bytes.NewReader(data))}, nil
}
func TestBotGeneratedArtifactCrossRuntimeRecoveryAndStaleLease(t *testing.T) {
	req, scope, files, ctx := confinedFixture(t)
	registry := &generatedRegistryFixture{}
	scope.Services.PersonalBots, scope.Services.Bots = registry, registry
	data := generatedPNG(t)
	in := common.GeneratedArtifactInput{Producer: "capture", CallID: "original-call", Basename: "capture.png", MediaType: "image/png", SizeBytes: int64(len(data)), Body: bytes.NewReader(data)}
	adapter := &botFileAdapter{request: req, scope: scope, receipts: &BotFileReceipts{}}
	registry.fail = store.ErrBotConflict
	if _, err := newBotGeneratedArtifactSink(adapter, nil).Produce(ctx, in); err == nil {
		t.Fatal("registration failure lost")
	}
	registry.fail = nil
	in.Body = bytes.NewReader(data)
	first, err := newBotGeneratedArtifactSink(adapter, nil).Produce(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	adapter.receipts = &BotFileReceipts{}
	in.Body = bytes.NewReader(data)
	second, err := newBotGeneratedArtifactSink(adapter, nil).Produce(ctx, in)
	if err != nil || *first != *second || files.writes != 1 || len(adapter.receipts.Snapshot()) != 1 {
		t.Fatal("reconstructed runtime duplicated or lost output", err)
	}
	registry.fail = store.ErrBotForbidden
	in.Body = bytes.NewReader(data)
	if _, err := newBotGeneratedArtifactSink(adapter, nil).Produce(ctx, in); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatal("cached receipt bypassed current lease", err)
	}
}
func TestBotGeneratedArtifactBuiltinOutputEligibility(t *testing.T) {
	req, scope, files, ctx := confinedFixture(t)
	registry := &generatedRegistryFixture{}
	scope.Services.PersonalBots, scope.Services.Bots = registry, registry
	adapter := &botFileAdapter{request: req, scope: scope, receipts: &BotFileReceipts{}}
	sink := newBotGeneratedArtifactSink(adapter, nil)
	bound := botBoundToolContext{Context: ctx, owner: common.WithGeneratedArtifactSink(ctx, sink)}
	var call tool.Context = bound
	for _, p := range []string{"outputs/generated.md", "src/source.go"} {
		body := "saved bytes"
		entry, err := files.Write(ctx, req.Bot.ID, store.BotFileWrite{Path: p, SizeBytes: int64(len(body)), Body: strings.NewReader(body), CreateOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]any{"path": "/workspace/" + p, "readback_sha256": entry.SHA256, "content_changed": true}
		if err := registerBotBuiltinOutput(call, "write_file", map[string]any{"path": "/workspace/" + p, "content": body}, out); err != nil {
			t.Fatal(err)
		}
		if _, ok := out["artifact"]; ok != strings.HasPrefix(p, "outputs/") {
			t.Fatal("wrong output eligibility", p)
		}
	}
	if len(adapter.receipts.Snapshot()) != 1 {
		t.Fatal("source file automatically registered")
	}
	out := map[string]any{"path": "/workspace/outputs/generated.md", "inspected_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("forged")))}
	if err := registerBotBuiltinOutput(call, "load_file", map[string]any{"path": out["path"]}, out); err != nil || out["artifact"] != nil || len(adapter.receipts.Snapshot()) != 1 {
		t.Fatal("forged inspection published or poisoned successful read", err)
	}
	for _, name := range []string{"write_file", "arbitrary_write"} {
		untrusted := map[string]any{"path": "/workspace/outputs/generated.md", "readback_sha256": "forged", "content_changed": true}
		if err := registerBotBuiltinOutput(call, name, map[string]any{"path": untrusted["path"], "content": "saved bytes"}, untrusted); !errors.Is(err, store.ErrBotConflict) || untrusted["artifact"] != nil || len(adapter.receipts.Snapshot()) != 1 {
			t.Fatal("invalid consequential/unknown producer accepted", name, err)
		}
	}
	out["inspected_sha256"] = adapter.receipts.Snapshot()[0].Ref.SHA256
	if err := registerBotBuiltinOutput(call, "load_file", map[string]any{"path": out["path"]}, out); err != nil {
		t.Fatal(err)
	}
	if len(adapter.receipts.Snapshot()) != 1 {
		t.Fatal("load duplicated write registration")
	}
}

func TestBotGeneratedArtifactSupersedesAndStreamFailure(t *testing.T) {
	req, scope, files, ctx := confinedFixture(t)
	registry := &generatedRegistryFixture{}
	scope.Services.PersonalBots, scope.Services.Bots = registry, registry
	sink := newBotGeneratedArtifactSink(&botFileAdapter{request: req, scope: scope, receipts: &BotFileReceipts{}}, nil)
	data := generatedPNG(t)
	in := common.GeneratedArtifactInput{Producer: "capture", CallID: "revision", Basename: "capture.png", MediaType: "image/png", SizeBytes: int64(len(data)), Body: bytes.NewReader(data), SupersedesID: "forged"}
	if _, err := sink.Produce(ctx, in); !errors.Is(err, store.ErrBotInvalid) || files.writes != 0 {
		t.Fatal("invalid revision reached storage", err)
	}
	prior := uuid.New()
	in.SupersedesID = prior.String()
	in.Body = bytes.NewReader(data)
	if _, err := sink.Produce(ctx, in); err != nil {
		t.Fatal(err)
	}
	if registry.last.SupersedesID == nil || *registry.last.SupersedesID != prior {
		t.Fatal("revision relationship lost")
	}
	in.CallID = "stream-failure"
	in.Body = generatedErrorReader{}
	if _, err := sink.Produce(ctx, in); err == nil || files.writes != 1 {
		t.Fatal("failed stream reached storage")
	}
}

type generatedErrorReader struct{}

func (generatedErrorReader) Read([]byte) (int, error) { return 0, errors.New("stream failed") }
