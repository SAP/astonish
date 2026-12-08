package launcher

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/provider/sap"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

type noEstimateHTTPModel struct {
	model.LLM
	t *testing.T
}

func (m noEstimateHTTPModel) EstimateInputTokens(context.Context, *model.LLMRequest) (int64, error) {
	m.t.Error("model estimator called on production accounting path")
	return 0, fmt.Errorf("estimation unavailable")
}

// Controlled HTTP proof: saved PNG/JPEG -> real SAP resolution and adapter ->
// accounting-only dispatch -> Employee final and correction. Estimation must never run.
func TestEmployeeSavedRasterNoBudgetHTTP(t *testing.T) {
	for _, media := range []string{"image/png", "image/jpeg"} {
		t.Run(media, func(t *testing.T) {
			body := generatedPNG(t)
			if media == "image/jpeg" {
				body = estimationJPEG(t)
			}
			ctx, inspection, _, _, record := employeeInspectionFixture(t, body, media)
			observed := 0
			inspection.binding.owner = WithEmployeeArtifactInspectionObserver(inspection.binding.owner, func(_ context.Context, r store.BotArtifactRecord, status string, _, _ int) error {
				if r.ID != record.ID || status != "image_model_input" {
					t.Error("wrong raster receipt")
				}
				observed++
				return nil
			})
			out, err := inspection.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: record.ID.String()})
			if err != nil || out.Status != "image_queued" {
				t.Fatal(out, err)
			}
			var inference atomic.Int32
			const answer = "The saved screenshot was inspected. The work is complete."
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == "/oauth/token":
					fmt.Fprint(w, `{"access_token":"fixture","expires_in":3600}`)
				case r.URL.Path == "/v2/lm/deployments":
					fmt.Fprint(w, `{"resources":[{"id":"raster","status":"RUNNING","details":{"resources":{"backendDetails":{"model":{"name":"gpt-6.1-sol"}}}}}]}`)
				case strings.HasSuffix(r.URL.Path, "/responses"):
					inference.Add(1)
					var request map[string]any
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
						t.Error(err)
						return
					}
					raw, _ := json.Marshal(request)
					if !bytes.Contains(raw, []byte("data:"+media+";base64,"+base64.StdEncoding.EncodeToString(body))) {
						t.Error("saved raster absent from actual model wire")
					}
					if tools, ok := request["tools"].([]any); ok && len(tools) > 0 {
						t.Error("final synthesis exposed tools")
					}
					fmt.Fprintf(w, `{"id":"final","object":"response","status":"completed","output":[{"id":"msg","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":%q,"annotations":[]}]}],"usage":{"input_tokens":100,"output_tokens":20,"total_tokens":120}}`, answer)
				default:
					t.Errorf("unexpected route %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			native, err := sap.NewProviderWithConfig(context.Background(), "gpt-6.1-sol", "fixture-id", "fixture-secret", server.URL, server.URL, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			tokens := int64(0)
			budget, err := bot.RestoreRunAccounting(store.BudgetSpec{MaxRuntimeSeconds: 0, MaxTokens: &tokens, MaxToolCalls: &tokens, MaxModelCostMicros: &tokens}, time.Now(), store.BotUsage{InputTokens: 1000, OutputTokens: 500, ToolCalls: 42})
			if err != nil {
				t.Fatal(err)
			}
			metered, err := provider.NewAccountingLLM(provider.NewSwappableLLM(noEstimateHTTPModel{LLM: native, t: t}), budget, provider.BudgetLLMOptions{EstimateInput: func(context.Context, *model.LLMRequest) (int64, error) {
				t.Error("estimator called")
				return 0, fmt.Errorf("blocked estimator")
			}})
			if err != nil {
				t.Fatal(err)
			}
			private := &employeeArtifactInspectionLLM{LLM: metered, inspection: inspection}
			binding := inspection.binding
			binding.req.Budget = budget
			binding.req.Version.Budget.RuntimePolicy = execution.NewBotProgressRuntimePolicy()
			progress := &progressDispatchProbe{}
			binding.owner = bot.WithProgressDispatch(binding.owner, progress)
			binding.installProgressBridge()
			binding.synthesisReserve = newBotSynthesisReserve(budget, store.BudgetSpec{MaxRuntimeSeconds: 60})
			if binding.synthesisReserve != nil {
				t.Fatal("production synthesis reserve")
			}
			outer := &botFactoryLLM{LLM: &botProgressLLM{LLM: private, binding: binding}, binding: binding}
			req := &model.LLMRequest{Contents: []*genai.Content{genai.NewContentFromText("Finish from the saved screenshot.", "user")}}
			finals := 0
			for attempt := range 2 {
				if attempt == 1 {
					if _, err := inspection.inspect(ctx, employeeArtifactInspectionRequest{ArtifactID: record.ID.String()}); err != nil {
						t.Fatal(err)
					}
					req = &model.LLMRequest{Contents: []*genai.Content{genai.NewContentFromText("Correct your final answer using the same saved screenshot.", "user")}}
				}
				for response, err := range outer.GenerateContent(ctx, req, false) {
					if err != nil {
						t.Fatalf("raster final rejected: %v", err)
					}
					finals++
					if response == nil || response.Partial || response.FinishReason != genai.FinishReasonStop || response.Content.Parts[0].Text != answer {
						raw, _ := json.Marshal(response)
						t.Fatalf("not an atomic final: %s", raw)
					}
				}
			}
			if err := binding.progress.boundary(binding.owner); err != nil {
				t.Fatal(err)
			}
			if progress.began != 2 || progress.settled != 2 || progress.actualUsage.InputTokens != 100 || progress.actualUsage.OutputTokens != 20 {
				t.Fatalf("missing joined actual model usage: %+v", progress)
			}
			if finals != 2 || inference.Load() != 2 || observed != 2 {
				t.Fatalf("finals=%d HTTP calls=%d; unexpected after-final call", finals, inference.Load())
			}
			if u := budget.Usage(); u.InputTokens != 1200 || u.OutputTokens != 540 || u.ToolCalls != 42 {
				t.Fatal("actual usage not settled", u)
			}
			if len(req.Contents) != 1 {
				t.Fatal("private image persisted into source history")
			}
		})
	}
}
