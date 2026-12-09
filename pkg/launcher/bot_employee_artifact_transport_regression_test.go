package launcher

import (
	"bytes"
	"context"
	"testing"
	"time"

	"errors"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
	"iter"
	"strings"
	"unicode/utf8"
)

type employeeRasterFunctionModel struct{}

func (*employeeRasterFunctionModel) Name() string { return "function-handoff" }
func (*employeeRasterFunctionModel) GenerateContent(context.Context, *model.LLMRequest, bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "employee_worker_continue"}}}}}, nil)
	}
}

func TestEmployeeRasterFunctionHandoffRecordsBeforeDispatch(t *testing.T) {
	ctx, s, _, _, a := employeeInspectionFixture(t, generatedPNG(t), "image/png")
	observed := 0
	s.binding.owner = WithEmployeeArtifactInspectionObserver(s.binding.owner, func(context.Context, store.BotArtifactRecord, string, int, int) error { observed++; return nil })
	if _, err := s.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: a.ID.String()}); err != nil {
		t.Fatal(err)
	}
	l := &employeeArtifactInspectionLLM{LLM: &employeeRasterFunctionModel{}, inspection: s}
	l.GenerateContent(ctx, &model.LLMRequest{}, false)(func(_ *model.LLMResponse, err error) bool {
		if err != nil || observed != 1 {
			t.Fatalf("function handoff missing inspection: observed=%d err=%v", observed, err)
		}
		return false // ADK transfers control to the tool here.
	})
	if observed != 1 || len(s.pending) != 0 {
		t.Fatal("handoff did not consume exactly once")
	}
}

func TestEmployeeRasterBudgetPreflightRetry(t *testing.T) {
	body := generatedPNG(t)
	ctx, s, _, _, a := employeeInspectionFixture(t, body, "image/png")
	observed := 0
	s.binding.owner = WithEmployeeArtifactInspectionObserver(s.binding.owner, func(context.Context, store.BotArtifactRecord, string, int, int) error { observed++; return nil })
	if _, err := s.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: a.ID.String()}); err != nil {
		t.Fatal(err)
	}
	budget, err := bot.NewRunBudget(store.BudgetSpec{MaxRuntimeSeconds: 60}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	m := &employeeInspectionModel{}
	blocked, err := provider.NewBudgetLLM(m, budget, provider.BudgetLLMOptions{MaxOutputTokens: 100, SupportsOutputLimit: true})
	if err != nil {
		t.Fatal(err)
	}
	l := &employeeArtifactInspectionLLM{LLM: blocked, inspection: s}
	failed := false
	for _, err := range l.GenerateContent(ctx, &model.LLMRequest{}, false) {
		failed = failed || err != nil
	}
	if !failed || m.request != nil || observed != 0 || len(s.pending) != 1 {
		t.Fatalf("preflight failed=%v request=%v receipts=%d pending=%d", failed, m.request, observed, len(s.pending))
	}
	accepted, err := provider.NewBudgetLLM(m, budget, provider.BudgetLLMOptions{MaxOutputTokens: 100, SupportsOutputLimit: true, EstimateInput: func(context.Context, *model.LLMRequest) (int64, error) { return 10, nil }})
	if err != nil {
		t.Fatal(err)
	}
	l.LLM = accepted
	for _, err := range l.GenerateContent(ctx, &model.LLMRequest{}, false) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if observed != 1 || len(s.pending) != 0 {
		t.Fatalf("receipts=%d pending=%d", observed, len(s.pending))
	}
	if m.request == nil || !bytes.Equal(m.request.Contents[0].Parts[1].InlineData.Data, body) {
		t.Fatal("retry lost exact pixels")
	}
}

func TestEmployeeRasterEarlyConsumerExitRetainsPixels(t *testing.T) {
	ctx, s, _, _, a := employeeInspectionFixture(t, generatedPNG(t), "image/png")
	observed := 0
	s.binding.owner = WithEmployeeArtifactInspectionObserver(s.binding.owner, func(context.Context, store.BotArtifactRecord, string, int, int) error { observed++; return nil })
	if _, err := s.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: a.ID.String()}); err != nil {
		t.Fatal(err)
	}
	l := &employeeArtifactInspectionLLM{LLM: &employeeInspectionModel{}, inspection: s}
	l.GenerateContent(ctx, &model.LLMRequest{}, false)(func(*model.LLMResponse, error) bool { return false })
	if observed != 0 || len(s.pending) != 1 {
		t.Fatalf("early exit certified pixels: receipts=%d pending=%d", observed, len(s.pending))
	}
	m := &employeeInspectionModel{}
	l.LLM = m
	for _, err := range l.GenerateContent(ctx, &model.LLMRequest{}, false) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if observed != 1 || len(s.pending) != 0 || m.request == nil || !bytes.Equal(m.request.Contents[0].Parts[1].InlineData.Data, generatedPNG(t)) {
		t.Fatal("early-exit retry lost pixels or attestation")
	}
}

type employeeRasterIncompleteModel struct{ mode string }

func (m *employeeRasterIncompleteModel) Name() string { return "incomplete" }
func (m *employeeRasterIncompleteModel) GenerateContent(context.Context, *model.LLMRequest, bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		if !yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{Text: "partial"}}}, Partial: true}, nil) {
			return
		}
		if m.mode == "metadata-error" || m.mode == "interrupted" {
			r := &model.LLMResponse{Content: genai.NewContentFromText("untrusted terminal content", "model")}
			if m.mode == "metadata-error" {
				r.ErrorCode = "FAILED"
			} else {
				r.Interrupted = true
			}
			yield(r, nil)
			return
		}
		if m.mode == "error" {
			yield(nil, errors.New("stream failed"))
		}
	}
}
func TestEmployeeRasterIncompleteResponseRetainsPixels(t *testing.T) {
	for _, mode := range []string{"error", "partial-eof", "metadata-error", "interrupted"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, _, _, a := employeeInspectionFixture(t, generatedPNG(t), "image/png")
			observed := 0
			s.binding.owner = WithEmployeeArtifactInspectionObserver(s.binding.owner, func(context.Context, store.BotArtifactRecord, string, int, int) error { observed++; return nil })
			if _, err := s.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: a.ID.String()}); err != nil {
				t.Fatal(err)
			}
			l := &employeeArtifactInspectionLLM{LLM: &employeeRasterIncompleteModel{mode: mode}, inspection: s}
			for range l.GenerateContent(ctx, &model.LLMRequest{}, true) {
			}
			if observed != 0 || len(s.pending) != 1 {
				t.Fatal("incomplete response certified or dequeued pixels")
			}
			accepted := &employeeInspectionModel{}
			l.LLM = accepted
			for _, err := range l.GenerateContent(ctx, &model.LLMRequest{}, false) {
				if err != nil {
					t.Fatal(err)
				}
			}
			if observed != 1 || len(s.pending) != 0 || accepted.request == nil || !bytes.Equal(accepted.request.Contents[0].Parts[1].InlineData.Data, generatedPNG(t)) {
				t.Fatal("failed-envelope retry lost exact pixels or certified prematurely")
			}
		})
	}
}

func TestEmployeeTextPagesMultibyteConsumedRanges(t *testing.T) {
	// The first default page ends inside é: attest only the returned bytes.
	body := []byte(strings.Repeat("x", employeeArtifactTextPage-1) + "é" + strings.Repeat("y", (20<<10)-employeeArtifactTextPage-1))
	ctx, s, _, _, a := employeeInspectionFixture(t, body, "text/plain")
	var ranges [][2]int
	s.binding.owner = WithEmployeeArtifactInspectionObserver(s.binding.owner, func(_ context.Context, r store.BotArtifactRecord, status string, start, end int) error {
		if r.ID != a.ID || r.SHA256 != a.SHA256 || status != "text_read" {
			t.Fatal("wrong immutable range receipt")
		}
		ranges = append(ranges, [2]int{start, end})
		return nil
	})
	first, err := s.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: a.ID.String()})
	if err != nil {
		t.Fatal(err)
	}
	if first.NextOffset != employeeArtifactTextPage-1 || !utf8.ValidString(first.Text) {
		t.Fatal("split rune or wrong next byte offset")
	}
	if _, err := s.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: a.ID.String(), Offset: employeeArtifactTextPage}); err == nil {
		t.Fatal("accepted split-rune offset")
	}
	if len(ranges) != 1 {
		t.Fatal("failed read registered consumed bytes")
	}
	second, err := s.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: a.ID.String(), Offset: first.NextOffset})
	if err != nil {
		t.Fatal(err)
	}
	if first.Text+second.Text != string(body) || second.NextOffset != 0 || !utf8.ValidString(second.Text) || len(ranges) != 2 || ranges[0] != [2]int{0, first.NextOffset} || ranges[1] != [2]int{first.NextOffset, len(body)} {
		t.Fatalf("incorrect consumed pages: %v", ranges)
	}
}
