package launcher

import (
	"context"
	"crypto/sha256"
	"fmt"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

func employeeInspectionFixture(t *testing.T, body []byte, media string) (context.Context, *employeeArtifactInspection, *generatedRegistryFixture, *artifactReviewFiles, store.BotArtifactRecord) {
	t.Helper()
	f := newBotFactoryFixture(t)
	got, err := f.construct(t)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(got.Cleanup)
	b := botFactoryModelForTest(t, got.Agent.LLM).binding
	b.req.Bot.Home.ID = uuid.New()
	b.req.Bot.HomeSessionID = uuid.New()
	ref := store.BotContentRef{Format: store.BotContentFormatVersion, Scope: store.BotContentScope{BotID: b.req.Bot.ID, OwnerID: b.req.Bot.OwnerID.String()}, Kind: store.BotContentArtifact, Key: "content-v1/artifact-inspection", Revision: 1, SizeBytes: int64(len(body)), SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
	a := store.BotArtifact{ID: uuid.New(), HomeID: b.req.Bot.Home.ID, Title: "Result", RelativePath: "outputs/result", MediaType: media, ContentRef: &ref, SHA256: ref.SHA256, SizeBytes: ref.SizeBytes}
	r := store.BotArtifactRecord{SchemaVersion: store.BotArtifactRegistryVersion, BotArtifact: a, BotID: b.req.Bot.ID, RunID: b.req.Run.ID, HomeSessionID: b.req.Bot.HomeSessionID, Producer: "fixture", CallID: "capture", ReadyAt: time.Now(), Sequence: 1, ReviewState: store.BotArtifactReviewPending, ReviewRevision: 1}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	registry := &generatedRegistryFixture{records: map[string]store.BotArtifactRecord{a.ID.String(): r}}
	files := &artifactReviewFiles{body: string(body), ref: ref}
	scope := &BotChatScope{Services: &store.Services{Bots: registry, PersonalBots: registry, BotFilesFactory: func(context.Context, *store.Services, store.BotScope) (store.BotFiles, error) { return files, nil }}}
	return f.ctx, newEmployeeArtifactInspection(b, scope), registry, files, r
}
func TestEmployeeArtifactInspectionText(t *testing.T) {
	ctx, s, registry, _, r := employeeInspectionFixture(t, []byte("aéz"), "text/plain")
	observed := 0
	s.binding.owner = WithEmployeeArtifactInspectionObserver(s.binding.owner, func(_ context.Context, a store.BotArtifactRecord, status string, offset, end int) error {
		observed++
		if a.ID != r.ID || status != "text_read" || offset != 0 || end != 1 {
			t.Fatal("wrong receipt")
		}
		return nil
	})
	out, err := s.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: r.ID.String(), Limit: 2})
	if err != nil || out.Text != "a" || out.NextOffset != 1 || out.SHA256 != r.SHA256 || observed != 1 {
		t.Fatalf("%+v %v observed=%d", out, err, observed)
	}
	if registry.records[r.ID.String()].ReviewState != store.BotArtifactReviewPending {
		t.Fatal("inspection certified registry")
	}
	if _, err = s.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: r.ID.String(), Offset: 2}); err == nil {
		t.Fatal("accepted split UTF-8")
	}
}
func TestEmployeeArtifactInspectionBinding(t *testing.T) {
	for _, mode := range []string{"foreign-run", "foreign-home", "foreign-home-session", "foreign-owner", "foreign-id", "stale-fence", "private-handle", "corrupt", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, registry, files, r := employeeInspectionFixture(t, []byte("real saved bytes"), "text/plain")
			id := r.ID.String()
			switch mode {
			case "foreign-run":
				r.RunID = uuid.New()
			case "foreign-home":
				r.HomeID = uuid.New()
			case "foreign-home-session":
				r.HomeSessionID = uuid.New()
			case "stale-fence":
				s.binding.req.Run.Lease.Fence++
			case "private-handle":
				id = "private-screenshot-handle"
			case "foreign-owner":
				ref := *r.ContentRef
				ref.Scope.OwnerID = uuid.NewString()
				r.ContentRef = &ref
			case "foreign-id":
				id = uuid.NewString()
			case "corrupt":
				files.body = "not saved bytes"
			case "revoked":
				s.binding.verifyIsolation = func(context.Context) error { return store.ErrBotForbidden }
			}
			registry.records[r.ID.String()] = r
			if _, err := s.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: id}); err == nil {
				t.Fatal("accepted " + mode)
			}
			if mode != "corrupt" && files.reads != 0 {
				t.Fatal("untrusted artifact opened")
			}
		})
	}
}

type failedInspectionWorker struct {
	result bot.EmployeeChatResult
}

func (w *failedInspectionWorker) Send(context.Context, bot.EmployeeChatRequest) (*bot.EmployeeChatResult, error) {
	return &w.result, nil
}

func TestEmployeeArtifactInspectionFailedWorkerRegistry(t *testing.T) {
	body := generatedPNG(t)
	ctx, s, registry, _, r := employeeInspectionFixture(t, body, "image/png")
	worker := &failedInspectionWorker{result: bot.EmployeeChatResult{WorkerID: uuid.NewString(), Status: bot.EmployeeChatFailed}}
	s.binding.owner = bot.WithEmployeeChatService(s.binding.owner, worker)
	observed := 0
	s.binding.owner = WithEmployeeArtifactInspectionObserver(s.binding.owner, func(_ context.Context, record store.BotArtifactRecord, status string, offset, end int) error {
		if record.ID != r.ID || status != "image_model_input" || offset != 0 || end != len(body) {
			t.Fatal("wrong saved-image inspection receipt")
		}
		observed++
		return nil
	})
	result, err := worker.Send(ctx, bot.EmployeeChatRequest{})
	if err != nil || result.Status != bot.EmployeeChatFailed || len(result.Artifacts) != 0 {
		t.Fatal("fixture did not omit failed-worker completion artifacts")
	}
	sealed, err := s.tool()
	if err != nil {
		t.Fatal(err)
	}
	call := employeeInteractiveToolContext{botFactoryHandoffContext{base: s.binding.owner, session: s.binding.req.Run.SessionID.String(), functionCallID: "inspect-failed-worker-image"}}
	out, err := sealed.(botRunnableTool).Run(call, map[string]any{"artifact_id": r.ID.String(), "offset": float64(0), "limit": float64(1000)})
	if err != nil || out == nil || len(s.pending) != 1 {
		t.Fatalf("saved registry image not inspectable after failed worker: %+v %v", out, err)
	}
	m := &employeeInspectionModel{}
	llm := &employeeArtifactInspectionLLM{LLM: m, inspection: s}
	for _, err := range llm.GenerateContent(ctx, &model.LLMRequest{}, false) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if m.request == nil || observed != 1 || string(m.request.Contents[0].Parts[1].InlineData.Data) != string(body) {
		t.Fatal("saved pixels not delivered")
	}
	if worker.result.Status != bot.EmployeeChatFailed || registry.records[r.ID.String()].ReviewState != store.BotArtifactReviewPending {
		t.Fatal("read-only inspection certified worker success or artifact quality")
	}
}

func TestEmployeeArtifactInspectionImagePagingContract(t *testing.T) {
	for _, limit := range []int{0, 1000, employeeArtifactTextPage} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			ctx, s, _, _, r := employeeInspectionFixture(t, generatedPNG(t), "image/png")
			out, err := s.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: r.ID.String(), Limit: limit})
			if err != nil || out.Status != "image_queued" || (limit != 0 && out.Limitation == "") || out.Text != "" || out.NextOffset != 0 {
				t.Fatalf("image paging contract: %+v %v", out, err)
			}
		})
	}
	for _, in := range []employeeArtifactInspectionRequest{{Offset: 1}, {Limit: -1}, {Limit: employeeArtifactTextPage + 1}} {
		ctx, s, _, _, r := employeeInspectionFixture(t, generatedPNG(t), "image/png")
		in.ArtifactID = r.ID.String()
		if _, err := s.inspect(ctx, in); err == nil || len(s.pending) != 0 {
			t.Fatalf("accepted invalid image paging: %+v", in)
		}
	}
}

type employeeInspectionModel struct{ request *model.LLMRequest }

func (m *employeeInspectionModel) Name() string { return "inspection-model" }
func (m *employeeInspectionModel) GenerateContent(_ context.Context, r *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		m.request = r
		yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{Text: "actual image assessed"}}}}, nil)
	}
}
func TestEmployeeArtifactInspectionImageModelInput(t *testing.T) {
	body := generatedPNG(t)
	ctx, s, registry, _, r := employeeInspectionFixture(t, body, "image/png")
	observed := 0
	s.binding.owner = WithEmployeeArtifactInspectionObserver(s.binding.owner, func(_ context.Context, a store.BotArtifactRecord, status string, _, _ int) error {
		if a.ID != r.ID || status != "image_model_input" {
			t.Fatal("wrong model input receipt")
		}
		observed++
		return nil
	})
	out, err := s.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: r.ID.String(), Offset: 0, Limit: 1000})
	if err != nil || out.Status != "image_queued" || out.Limitation == "" || observed != 0 {
		t.Fatalf("%+v %v", out, err)
	}
	m := &employeeInspectionModel{}
	llm := &employeeArtifactInspectionLLM{LLM: m, inspection: s}
	original := &model.LLMRequest{Contents: []*genai.Content{{Role: "user", Parts: []*genai.Part{{Text: "inspect"}}}}}
	for _, err := range llm.GenerateContent(ctx, original, false) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if m.request == original || len(original.Contents) != 1 || len(m.request.Contents) != 2 || observed != 1 {
		t.Fatal("private model transport missing or persisted")
	}
	parts := m.request.Contents[1].Parts
	if len(parts) != 2 || parts[1].InlineData == nil || parts[1].InlineData.MIMEType != "image/png" || string(parts[1].InlineData.Data) != string(body) {
		t.Fatal("actual pixels not transported")
	}
	if registry.records[r.ID.String()].ReviewState != store.BotArtifactReviewPending {
		t.Fatal("read assessed registry")
	}
}
func TestEmployeeArtifactInspectionImageRevokedBeforeModel(t *testing.T) {
	ctx, s, _, _, r := employeeInspectionFixture(t, generatedPNG(t), "image/png")
	if _, err := s.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: r.ID.String()}); err != nil {
		t.Fatal(err)
	}
	s.binding.verifyIsolation = func(context.Context) error { return store.ErrBotForbidden }
	m := &employeeInspectionModel{}
	llm := &employeeArtifactInspectionLLM{LLM: m, inspection: s}
	denied := false
	for _, err := range llm.GenerateContent(ctx, &model.LLMRequest{}, false) {
		denied = err != nil
	}
	if !denied || m.request != nil {
		t.Fatal("revoked pixels reached model")
	}
}

type inspectionRevisionProbe struct {
	calls int
	input common.GeneratedArtifactInput
}

func (s *inspectionRevisionProbe) Produce(_ context.Context, in common.GeneratedArtifactInput) (*common.GeneratedArtifactReceipt, error) {
	s.calls++
	s.input = in
	return &common.GeneratedArtifactReceipt{ArtifactID: uuid.NewString()}, nil
}
func TestEmployeeArtifactInspectionRevisionSink(t *testing.T) {
	ctx, inspection, _, _, record := employeeInspectionFixture(t, []byte("saved"), "text/plain")
	ctx = inspection.binding.bind(ctx)
	probe := &inspectionRevisionProbe{}
	bound := WithEmployeeArtifactRevisionSink(ctx, probe, record)
	sink := common.GeneratedArtifactSinkFromContext(bound)
	if _, err := sink.Produce(bound, common.GeneratedArtifactInput{CallID: "correction"}); err != nil || probe.calls != 1 || probe.input.SupersedesID != record.ID.String() {
		t.Fatalf("revision: %v %+v", err, probe.input)
	}
	if _, err := sink.Produce(bound, common.GeneratedArtifactInput{SupersedesID: uuid.NewString()}); err == nil || probe.calls != 1 {
		t.Fatal("model supersedes accepted")
	}
	id, _ := execution.BotRunIdentityFromContext(ctx)
	id.RunID = uuid.New()
	if _, err := sink.Produce(execution.WithBotRunIdentity(bound, id), common.GeneratedArtifactInput{}); err == nil || probe.calls != 1 {
		t.Fatal("foreign revision dispatched")
	}
}

func TestEmployeeArtifactInspectionMIMEAndUnsupported(t *testing.T) {
	ctx, s, _, _, r := employeeInspectionFixture(t, generatedPNG(t), "image/jpeg")
	if _, err := s.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: r.ID.String()}); err == nil {
		t.Fatal("MIME forgery accepted")
	}
	ctx, s, _, files, r := employeeInspectionFixture(t, []byte("%PDF-fake"), "application/pdf")
	out, err := s.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: r.ID.String()})
	if err != nil || out.Status != "unverified" || out.Limitation == "" || files.reads != 0 {
		t.Fatalf("unsupported: %+v %v", out, err)
	}
}

func TestEmployeeSavedArtifactRevisionIdentity(t *testing.T) {
	ctx, inspection, _, _, a := employeeInspectionFixture(t, []byte("saved"), "text/plain")
	ctx = inspection.binding.bind(ctx)
	probe := &inspectionRevisionProbe{}
	produce := func(record store.BotArtifactRecord, body string) common.GeneratedArtifactInput {
		t.Helper()
		bound := WithEmployeeArtifactRevisionSink(ctx, probe, record)
		_, err := common.GeneratedArtifactSinkFromContext(bound).Produce(bound, common.GeneratedArtifactInput{Producer: "saved_file", CallID: "saved-path-digest", Basename: "result.txt", MediaType: "text/plain", SizeBytes: int64(len(body)), Body: strings.NewReader(body)})
		if err != nil {
			t.Fatal(err)
		}
		return probe.input
	}
	first := produce(a, "revision")
	retry := produce(a, "revision")
	if first.CallID != retry.CallID || first.SupersedesID != a.ID.String() {
		t.Fatal("revision retry lost deterministic trusted identity")
	}
	b := a
	b.ID = uuid.New()
	b.CallID = first.CallID
	b.SupersedesID = &a.ID
	b.SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte("revision")))
	b.SizeBytes = int64(len("revision"))
	ref := *b.ContentRef
	ref.SHA256, ref.SizeBytes = b.SHA256, b.SizeBytes
	b.ContentRef = &ref
	back := produce(b, "saved")
	if back.CallID == first.CallID || back.CallID == "saved-path-digest" || back.SupersedesID != b.ID.String() {
		t.Fatal("A -> B -> A reused old revision identity")
	}
	for _, record := range []store.BotArtifactRecord{a, b} {
		body := "saved"
		if record.ID == b.ID {
			body = "revision"
		}
		unchanged := produce(record, body)
		wantSupersedes := ""
		if record.SupersedesID != nil {
			wantSupersedes = record.SupersedesID.String()
		}
		if unchanged.Producer != record.Producer || unchanged.CallID != record.CallID || unchanged.OutputIndex != record.OutputIndex || unchanged.SupersedesID != wantSupersedes {
			t.Fatal("unchanged receipt must recommit original identity, not self-supersede")
		}
	}
}
