package launcher

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

type artifactReviewFiles struct {
	store.BotFiles
	body  string
	ref   store.BotContentRef
	reads int
}

func (f *artifactReviewFiles) OpenContent(_ context.Context, ref store.BotContentRef, _ store.BotFileRange) (*store.BotFileStream, error) {
	f.reads++
	if ref != f.ref {
		return nil, store.ErrBotForbidden
	}
	return &store.BotFileStream{ReadCloser: io.NopCloser(strings.NewReader(f.body))}, nil
}
func TestBotArtifactReviewTrustedSnapshot(t *testing.T) {
	f := newBotFactoryFixture(t)
	got, err := f.construct(t)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Cleanup()
	if got.ArtifactBody == nil {
		t.Fatal("production reader unwired")
	}
	binding := botFactoryModelForTest(t, got.Agent.LLM).binding
	body := "complete immutable design\n"
	ref := store.BotContentRef{Format: store.BotContentFormatVersion, Scope: store.BotContentScope{BotID: f.req.Bot.ID, OwnerID: f.req.Bot.OwnerID.String()}, Kind: store.BotContentArtifact, Key: "content-v1/artifact-1-review", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(body))), SizeBytes: int64(len(body)), Revision: 1}
	files := &artifactReviewFiles{body: body, ref: ref}
	scope := &BotChatScope{Services: &store.Services{BotFilesFactory: func(context.Context, *store.Services, store.BotScope) (store.BotFiles, error) { return files, nil }}}
	receipts := &BotFileReceipts{receipts: []BotPublishedFileReceipt{{RunID: f.req.Run.ID, Path: "outputs/report.md", Ref: ref}}}
	reader := binding.artifactReviewReader(scope, receipts)
	a := receipts.Artifacts(f.req)[0]
	data, err := reader(f.ctx, a)
	if err != nil || string(data) != body {
		t.Fatalf("read: %v", err)
	}
	for _, mode := range []string{"foreign-run", "foreign-owner", "different-path", "corrupt"} {
		t.Run(mode, func(t *testing.T) {
			bad := a
			r := *a.ContentRef
			bad.ContentRef = &r
			before := files.reads
			switch mode {
			case "foreign-run":
				bad.ID = uuid.New()
			case "foreign-owner":
				r.Scope.OwnerID = uuid.NewString()
			case "different-path":
				bad.RelativePath = "elsewhere.md"
			case "corrupt":
				files.body = "corrupt"
			}
			if _, err := reader(f.ctx, bad); err == nil {
				t.Fatal("accepted untrusted bytes")
			}
			if mode != "corrupt" && files.reads != before {
				t.Fatal("untrusted reference reached storage")
			}
		})
	}
}

func TestBotArtifactReviewRegistrySurvivesFactory(t *testing.T) {
	f := newBotFactoryFixture(t)
	got, err := f.construct(t)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Cleanup()
	binding := botFactoryModelForTest(t, got.Agent.LLM).binding
	data := generatedPNG(t)
	binding.req.Bot.Home.ID = uuid.New()
	f.req.Bot.Home.ID = binding.req.Bot.Home.ID
	ref := store.BotContentRef{Format: store.BotContentFormatVersion, Scope: store.BotContentScope{BotID: f.req.Bot.ID, OwnerID: f.req.Bot.OwnerID.String()}, Kind: store.BotContentArtifact, Key: "content-v1/artifact-1-registry", Revision: 1, SizeBytes: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	a := store.BotArtifact{ID: uuid.New(), HomeID: f.req.Bot.Home.ID, Title: "Screenshot", RelativePath: "outputs/image.png", MediaType: "image/png", ContentRef: &ref, SHA256: ref.SHA256, SizeBytes: ref.SizeBytes}
	record := store.BotArtifactRecord{SchemaVersion: store.BotArtifactRegistryVersion, BotArtifact: a, BotID: f.req.Bot.ID, RunID: uuid.New(), HomeSessionID: uuid.New(), Producer: "browser_take_screenshot", CallID: "capture", ReadyAt: time.Now(), Sequence: 1, ReviewState: store.BotArtifactReviewPending, ReviewRevision: 1}
	if err := record.Validate(); err != nil {
		t.Fatal(err)
	}
	registry := &generatedRegistryFixture{records: map[string]store.BotArtifactRecord{a.ID.String(): record}}
	files := &artifactReviewFiles{body: string(data), ref: ref}
	scope := &BotChatScope{Services: &store.Services{Bots: registry, PersonalBots: registry, BotFilesFactory: func(context.Context, *store.Services, store.BotScope) (store.BotFiles, error) { return files, nil }}}
	reader := binding.artifactReviewReader(scope, &BotFileReceipts{})
	if body, err := reader(f.ctx, a); err != nil || string(body) != string(data) {
		t.Fatalf("registry read: %v", err)
	}
	for _, mode := range []string{"forged-id", "forged-mime", "forged-home", "corrupt", "revision"} {
		bad := a
		before := files.reads
		switch mode {
		case "forged-id":
			bad.ID = uuid.New()
		case "forged-mime":
			bad.MediaType = "image/jpeg"
		case "forged-home":
			bad.HomeID = uuid.New()
		case "corrupt":
			files.body = "corrupt"
		case "revision":
			copy := ref
			copy.Revision++
			bad.ContentRef = &copy
		}
		if _, err := reader(f.ctx, bad); err == nil {
			t.Fatal("accepted " + mode)
		}
		if mode != "corrupt" && files.reads != before {
			t.Fatal("forged ref opened storage")
		}
	}
}
