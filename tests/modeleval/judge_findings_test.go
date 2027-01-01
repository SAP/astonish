package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseAnalysisClampsAndNormalizes(t *testing.T) {
	text := "Here you go:\n```json\n" + `{"path_quality": 1.7, "used_intended": true,
	"friction": [{"category": "Read_Cache", "description": "re-read via cat", "step": 4},
	             {"category": "weird", "description": "x", "step": 0}],
	"workarounds": ["cat the file"], "likely_cause": "SERVICE", "service_flaw": "unchanged has no hint", "notes": "n"}` + "\n```"
	a, err := parseAnalysis(text)
	if err != nil {
		t.Fatal(err)
	}
	if a.PathQuality != 1 || !a.UsedIntended || a.LikelyCause != CauseService || a.ServiceFlaw == "" {
		t.Fatalf("analysis = %+v", a)
	}
	if a.Friction[0].Category != FrictionReadCache || a.Friction[1].Category != FrictionOther || a.Friction[0].Step != 4 {
		t.Fatalf("friction = %+v", a.Friction)
	}
	b, err := parseAnalysis(`{"path_quality": -2, "likely_cause": "dunno"}`)
	if err != nil || b.PathQuality != 0 || b.LikelyCause != CauseMixed {
		t.Fatalf("defaults = %+v %v", b, err)
	}
	if _, err := parseAnalysis("I think it went fine."); err == nil {
		t.Fatal("prose must fail")
	}
}

func TestFindingsPromptIncludesExpectAndSteps(t *testing.T) {
	sc := Scenario{ID: "chat-research-app", Surface: SurfaceChat, Message: "Compare Qdrant, Weaviate and Milvus.",
		Expect: Expect{UsesAny: []string{"perplexity_web_search", "marker:astonish-app"}, Skills: []string{"generative-ui"},
			Avoid: []AvoidRule{{Tool: "web_fetch", Label: "web_fetch on a search engine"}}}}
	var steps []Step
	for i := 0; i < 300; i++ {
		steps = append(steps, Step{Session: "main", Tool: fmt.Sprintf("tool%d", i), Args: `{"a":1}`, OK: i != 2, Error: "boom"})
	}
	rec := RunRecord{Outcome: OutcomeFail, Reason: "failed checks", FinalText: "final words",
		Behavior: &Behavior{Steps: steps, TotalSteps: 300, StepsToIntended: -1, CacheUnchanged: 3, AntiPatterns: []AntiHit{{Label: "web_fetch on a search engine", Step: 5}}},
		Handoffs: []HandoffTiming{{ID: "h1", Role: "developer", Status: "done", Seconds: 600}}}
	p := findingsPrompt(sc, ModelSpec{Name: "qwen"}, rec)
	for _, want := range []string{
		"We are not grading the model", "Compare Qdrant", "perplexity_web_search, marker:astonish-app", "skills: generative-ui",
		"anti-pattern: web_fetch on a search engine", "first intended capability at step -1", "read cache unchanged: 3",
		"anti-pattern hit at step 5", "h1 developer done 600s", "Outcome: fail", "#1 [main] tool0", "#3 [main] tool2({\"a\":1}) -> ERR: boom",
		"80 steps omitted", "#300 [main] tool299", "final words", "read_cache:", `"service_flaw"`,
	} {
		if !strings.Contains(p, want) {
			t.Fatalf("prompt lacks %q", want)
		}
	}
	if strings.Contains(p, "[main] tool100(") {
		t.Fatal("middle steps must be omitted")
	}
}

func TestAnalyzeRetriesOnProse(t *testing.T) {
	var mu sync.Mutex
	var reqs []ChatRequest
	var deleted []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/studio/chat":
			var req ChatRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			n := len(reqs)
			reqs = append(reqs, req)
			mu.Unlock()
			text := "The model mostly did fine."
			if n > 0 {
				text = `{"path_quality":0.4,"used_intended":false,"friction":[{"category":"discoverability","description":"used web_fetch on google","step":2}],"likely_cause":"mixed","service_flaw":"search tool not obvious"}`
			}
			raw, _ := json.Marshal(map[string]string{"text": text})
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: session\ndata: {\"sessionId\":\"j1\"}\n\nevent: text\ndata: %s\n\nevent: done\ndata: {}\n\n", raw)
		case strings.HasPrefix(r.URL.Path, "/api/studio/sessions/") && r.Method == http.MethodDelete:
			mu.Lock()
			deleted = append(deleted, r.URL.Path)
			mu.Unlock()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, _ := NewClient(srv.URL)
	j := &FindingsJudge{Client: c, Model: ModelSpec{Name: "opus", Provider: "sap_ai_core_sci", Model: "opus"}}
	a, err := j.Analyze(context.Background(), Scenario{Message: "m"}, ModelSpec{Name: "qwen"}, RunRecord{Behavior: &Behavior{}})
	if err != nil {
		t.Fatal(err)
	}
	if a.PathQuality != 0.4 || len(a.Friction) != 1 || a.Friction[0].Category != FrictionDiscoverability {
		t.Fatalf("analysis = %+v", a)
	}
	if len(reqs) != 2 || reqs[1].SessionID != "j1" || reqs[1].Message != "Reply with only the JSON object." || reqs[0].Provider != "sap_ai_core_sci" {
		t.Fatalf("requests = %+v", reqs)
	}
	if len(deleted) != 1 {
		t.Fatalf("deleted = %v", deleted)
	}

	// analyzeInto stores errors as notes and skips runs without behavior.
	oldWait := judgeRetryWait
	judgeRetryWait = 0
	t.Cleanup(func() { judgeRetryWait = oldWait })
	env := &Env{Analyzer: failingAnalyzer{}}
	rec := RunRecord{Behavior: &Behavior{}}
	analyzeInto(context.Background(), env, Scenario{}, ModelSpec{}, &rec)
	if rec.Analysis == nil || rec.Analysis.JudgeError == "" || !strings.Contains(rec.Analysis.Notes, "findings judge error") {
		t.Fatalf("analysis = %+v", rec.Analysis)
	}
	none := RunRecord{}
	analyzeInto(context.Background(), env, Scenario{}, ModelSpec{}, &none)
	if none.Analysis != nil {
		t.Fatal("no behavior → no analysis")
	}
}

type failingAnalyzer struct{}

func (failingAnalyzer) Analyze(context.Context, Scenario, ModelSpec, RunRecord) (Analysis, error) {
	return Analysis{}, fmt.Errorf("boom")
}

type flakyAnalyzer struct{ calls int }

func (f *flakyAnalyzer) Analyze(context.Context, Scenario, ModelSpec, RunRecord) (Analysis, error) {
	f.calls++
	if f.calls == 1 {
		return Analysis{}, fmt.Errorf("operational failure")
	}
	return Analysis{PathQuality: 0.7}, nil
}

func TestAnalyzeIntoRetriesOnce(t *testing.T) {
	oldWait := judgeRetryWait
	judgeRetryWait = 0
	t.Cleanup(func() { judgeRetryWait = oldWait })
	fa := &flakyAnalyzer{}
	rec := RunRecord{Behavior: &Behavior{}}
	analyzeInto(context.Background(), &Env{Analyzer: fa}, Scenario{}, ModelSpec{}, &rec)
	if fa.calls != 2 || rec.Analysis == nil || rec.Analysis.PathQuality != 0.7 {
		t.Fatalf("calls=%d analysis=%+v", fa.calls, rec.Analysis)
	}
}

// Ctrl-C during the retry wait skips the retry instead of sleeping it out.
func TestAnalyzeIntoSkipsRetryWhenCancelled(t *testing.T) {
	oldWait := judgeRetryWait
	judgeRetryWait = time.Hour
	t.Cleanup(func() { judgeRetryWait = oldWait })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fa := &flakyAnalyzer{}
	rec := RunRecord{Behavior: &Behavior{}}
	done := make(chan struct{})
	go func() { analyzeInto(ctx, &Env{Analyzer: fa}, Scenario{}, ModelSpec{}, &rec); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("retry wait ignored cancellation")
	}
	if fa.calls != 1 || rec.Analysis == nil || rec.Analysis.JudgeError == "" {
		t.Fatalf("calls=%d analysis=%+v", fa.calls, rec.Analysis)
	}
}
