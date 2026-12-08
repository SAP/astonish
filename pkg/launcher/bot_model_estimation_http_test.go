package launcher

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/provider/sap"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// Controlled HTTP proof: saved PNG/JPEG -> real SAP resolution and adapter ->
// production budget estimator -> Employee synthesis gate. No EstimateInput hook.
func TestEmployeeSavedRasterSAPBudgetFinalHTTP(t *testing.T) {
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
					fmt.Fprint(w, `{"resources":[{"id":"raster","status":"RUNNING","details":{"resources":{"backendDetails":{"model":{"name":"gpt-4o"}}}}}]}`)
				case strings.HasSuffix(r.URL.Path, "/chat/completions"):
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
					fmt.Fprintf(w, `{"id":"final","choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120}}`, answer)
				default:
					t.Errorf("unexpected route %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			native, err := sap.NewProviderWithConfig(context.Background(), "gpt-4o", "fixture-id", "fixture-secret", server.URL, server.URL, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			tokens := int64(200000)
			budget, err := bot.NewRunBudget(store.BudgetSpec{MaxRuntimeSeconds: 60, MaxTokens: &tokens}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			metered, err := provider.NewBudgetLLM(provider.NewSwappableLLM(native), budget, provider.BudgetLLMOptions{MaxOutputTokens: 4096, SupportsOutputLimit: true})
			if err != nil {
				t.Fatal(err)
			}
			private := &employeeArtifactInspectionLLM{LLM: metered, inspection: inspection}
			binding := inspection.binding
			binding.req.Budget = budget
			binding.synthesisReserve = newBotSynthesisReserve(budget, store.BudgetSpec{MaxRuntimeSeconds: 60})
			binding.synthesisReserve.final = true
			outer := &botFactoryLLM{LLM: private, binding: binding}
			req := &model.LLMRequest{Contents: []*genai.Content{genai.NewContentFromText("Finish from the saved screenshot.", "user")}}
			finals := 0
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
			if finals != 1 || inference.Load() != 1 || observed != 1 {
				t.Fatalf("finals=%d HTTP calls=%d; unexpected after-final call", finals, inference.Load())
			}
			if u := budget.Usage(); u.InputTokens != 100 || u.OutputTokens != 20 {
				t.Fatal("actual usage not settled", u)
			}
			if len(req.Contents) != 1 {
				t.Fatal("private image persisted into source history")
			}
		})
	}
}

func estimationJPEG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, 128, 128)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
