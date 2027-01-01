package main

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func f64(v float64) *float64 { return &v }

func rec(sc, model string, rep int, o Outcome, score *float64, wall float64, tokens, tools, comp int) RunRecord {
	return RunRecord{Scenario: sc, Model: model, Rep: rep, Outcome: o, JudgeScore: score,
		Metrics: Metrics{WallSeconds: wall, InputTokens: tokens, ToolCalls: tools, Compactions: comp}}
}

func sampleRun() RunFile {
	return RunFile{
		RunID: "20260101-000000", Variant: "baseline", DaemonSHA: "abc123", Reps: 3,
		Models:    []ModelSpec{{Name: "opus-5.5", Provider: "sap_ai_core_sci", Model: "opus"}, {Name: "qwen-3.8-27b", Provider: "thalamus", Model: "qwen"}},
		Scenarios: []string{"chat-apple-news", "bot-apple-news"},
		CreatedAt: time.Unix(0, 0),
		Records: []RunRecord{
			rec("chat-apple-news", "opus-5.5", 1, OutcomePass, f64(0.9), 30, 1000, 4, 0),
			rec("chat-apple-news", "opus-5.5", 2, OutcomePass, f64(0.8), 50, 3000, 6, 0),
			rec("chat-apple-news", "opus-5.5", 3, OutcomeFail, f64(0.5), 40, 2000, 5, 1),
			rec("chat-apple-news", "qwen-3.8-27b", 1, OutcomeGaveUp, f64(0.1), 20, 500, 1, 0),
			rec("bot-apple-news", "opus-5.5", 1, OutcomePass, f64(1), 300, 9000, 12, -1),
			rec("bot-apple-news", "qwen-3.8-27b", 1, OutcomeAskedUser, nil, 100, 800, 2, -1),
		},
	}
}

func TestAggregateMediansAndPassRate(t *testing.T) {
	agg := Aggregate(sampleRun().Records)
	c := agg["chat-apple-news"]["opus-5.5"]
	if c.N != 3 || c.Pass != 2 || math.Abs(c.PassRate-2.0/3) > 1e-9 {
		t.Fatalf("pass = %+v", c)
	}
	if c.MedianScore != 0.8 || c.MedianWall != 40 || c.MedianTokens != 2000 || c.MedianToolCalls != 5 || c.MedianCompactions != 0 {
		t.Fatalf("medians = %+v", c)
	}
	if c.Outcomes[OutcomeFail] != 1 || c.Outcomes[OutcomePass] != 2 {
		t.Fatalf("outcomes = %+v", c.Outcomes)
	}
	b := agg["bot-apple-news"]["qwen-3.8-27b"]
	if !math.IsNaN(b.MedianScore) || !math.IsNaN(b.MedianCompactions) || b.PassRate != 0 {
		t.Fatalf("bot n/a cell = %+v", b)
	}
	if m := median([]float64{1, 2, 3, 4}); m != 2.5 {
		t.Fatalf("even median = %v", m)
	}
}

func TestRenderMarkdownModelsAsColumns(t *testing.T) {
	md := RenderMarkdown(sampleRun(), nil)
	for _, want := range []string{
		"| Scenario | opus-5.5 | qwen-3.8-27b |",
		"## Pass rate",
		"| chat-apple-news | 67% | 0% |",
		"## Compactions",
		"| bot-apple-news | n/a | n/a |",
		"| bot-apple-news | pass 1 | asked_user 1 |",
		"| chat-apple-news | pass 2, fail 1 | gave_up 1 |",
		"Variant: `baseline`",
		"## Runs",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("report missing %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "Δ") && strings.Contains(md, "Baseline:") {
		t.Fatal("no baseline expected")
	}
}

func TestRenderMarkdownBaselineDelta(t *testing.T) {
	base := sampleRun()
	base.RunID = "20251201-000000"
	cur := sampleRun()
	cur.Variant = "slim-prompt"
	cur.Records[3] = rec("chat-apple-news", "qwen-3.8-27b", 1, OutcomePass, f64(0.85), 15, 400, 3, 0)
	md := RenderMarkdown(cur, &base)
	for _, want := range []string{
		"Baseline: `20251201-000000`",
		"| chat-apple-news | 67% (Δ ±0) | 100% (Δ +100%) |",
		"0.85 (Δ +0.75)",
		"15s (Δ -5s)",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("report missing %q:\n%s", want, md)
		}
	}
}

func TestCheckReportMissingCell(t *testing.T) {
	out := t.TempDir()
	dir := filepath.Join(out, "20260101-000000")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	rf := sampleRun()
	if err := finishRun(out, dir, &rf, nil); err != nil {
		t.Fatal(err)
	}
	if err := CheckReport(filepath.Join(out, "latest"), nil, nil); err != nil {
		t.Fatalf("complete run via latest: %v", err)
	}
	if err := CheckReport(dir, []string{"opus-5.5"}, []string{"chat-apple-news", "code-connect-four"}); err == nil || !strings.Contains(err.Error(), "code-connect-four × opus-5.5") {
		t.Fatalf("missing cell err = %v", err)
	}
	rf.Records = rf.Records[:4] // drop the bot cells
	if err := writeResults(dir, &rf); err != nil {
		t.Fatal(err)
	}
	if err := CheckReport(dir, nil, nil); err == nil || !strings.Contains(err.Error(), "bot-apple-news") {
		t.Fatalf("dropped bot cells err = %v", err)
	}
	if err := CheckReport(t.TempDir(), nil, nil); err == nil {
		t.Fatal("empty dir must fail")
	}
}

func analyzed(sc, model, variant string, o Outcome, cats ...FrictionCategory) RunRecord {
	r := RunRecord{Scenario: sc, Model: model, Rep: 1, Variant: variant, Outcome: o, SessionID: "s-" + model,
		Behavior: &Behavior{TotalSteps: 7, StepsToIntended: 3, IntendedUsed: []string{"perplexity_web_search"},
			AntiPatterns: []AntiHit{{Label: "web_fetch on a search engine", Step: 2}}, Errors: 1,
			Recoveries: map[string]int{RecoverySwitched: 1}, CacheUnchanged: 2, CacheMisreads: 1, Compactions: map[string]int{"main": 1}},
		Analysis: &Analysis{PathQuality: 0.4, LikelyCause: CauseService, ServiceFlaw: "say unchanged means already in context"}}
	for _, c := range cats {
		r.Analysis.Friction = append(r.Analysis.Friction, Friction{Category: c, Description: string(c) + " seen", Step: 2})
	}
	return r
}

func classifyRun() RunFile {
	return RunFile{RunID: "r", StrongModel: "opus", Scenarios: []string{"chat-x"},
		Models: []ModelSpec{{Name: "opus"}, {Name: "deepseek"}, {Name: "qwen"}},
		Records: []RunRecord{
			analyzed("chat-x", "opus", "baseline", OutcomePass, FrictionReadCache),
			analyzed("chat-x", "deepseek", "baseline", OutcomeFail, FrictionReadCache, FrictionDiscoverability, FrictionStopCriteria),
			analyzed("chat-x", "qwen", "baseline", OutcomeFail, FrictionDiscoverability, FrictionStopCriteria),
			// Hints: discoverability fixed for both, stop criteria not fixed for qwen.
			analyzed("chat-x", "deepseek", VariantHint, OutcomePass),
			analyzed("chat-x", "qwen", VariantHint, OutcomeFail, FrictionStopCriteria),
		}}
}

func TestClassifyFindingsServiceVsDiscoverabilityVsModel(t *testing.T) {
	fs := ClassifyFindings(classifyRun(), "opus")
	got := map[FrictionCategory]ServiceFinding{}
	for _, f := range fs {
		got[f.Category] = f
	}
	if f := got[FrictionReadCache]; f.Class != ClassServiceFlaw || !f.StrongModelHit || len(f.Models) != 2 {
		t.Fatalf("read cache = %+v", f)
	}
	// qwen's hint rerun still failed, so it does not count as fixed for qwen.
	if f := got[FrictionDiscoverability]; f.Class != ClassDiscoverability || !f.HintFixed["deepseek"] || f.HintFixed["qwen"] {
		t.Fatalf("discoverability = %+v", f)
	}
	// deepseek's hint rerun passed without stop_criteria, qwen's did not:
	// fixed for one weaker model, so a discoverability flaw.
	if f := got[FrictionStopCriteria]; f.Class != ClassDiscoverability || f.HintFixed["qwen"] || !f.HintFixed["deepseek"] {
		t.Fatalf("stop criteria = %+v", f)
	}
	if fs[0].Category != FrictionReadCache || fs[0].Class != ClassServiceFlaw {
		t.Fatalf("service flaws must rank first: %+v", fs[0])
	}
	if len(fs[0].FlawLines) != 1 || len(fs[0].Evidence) != 2 {
		t.Fatalf("evidence/flaw lines = %+v", fs[0])
	}

	// Every model hitting a category is a service flaw even without the strong model.
	run := RunFile{StrongModel: "opus", Models: []ModelSpec{{Name: "a"}, {Name: "b"}}, Records: []RunRecord{
		analyzed("s", "a", "", OutcomeFail, FrictionCompactionLoss), analyzed("s", "b", "", OutcomeFail, FrictionCompactionLoss)}}
	if f := ClassifyFindings(run, "opus"); len(f) != 1 || f[0].Class != ClassServiceFlaw {
		t.Fatalf("all models = %+v", f)
	}
	// A single-model run cannot call friction a service flaw by itself.
	solo := RunFile{StrongModel: "opus", Models: []ModelSpec{{Name: "a"}}, Records: run.Records[:1]}
	if f := ClassifyFindings(solo, "opus"); f[0].Class != ClassUnverified {
		t.Fatalf("single model without hint rerun = %+v", f)
	}
	// Weaker model only, no hint rerun: unverified, not model limit.
	run.Records = run.Records[:1]
	if f := ClassifyFindings(run, "opus"); f[0].Class != ClassUnverified || f[0].HintFixed != nil {
		t.Fatalf("no hint rerun = %+v", f)
	}
	// With a failed hint rerun it is a model limit...
	run.Records = append(run.Records, analyzed("s", "a", VariantHint, OutcomeFail, FrictionCompactionLoss))
	if f := ClassifyFindings(run, "opus"); f[0].Class != ClassModelLimit {
		t.Fatalf("model limit = %+v", f)
	}
	// ...unless the strong model ran the scenario and its judge failed.
	run.Records = append(run.Records, RunRecord{Scenario: "s", Model: "opus", Outcome: OutcomePass, Behavior: &Behavior{}, Analysis: &Analysis{Notes: "findings judge error: boom"}})
	if f := ClassifyFindings(run, "opus"); f[0].Class != ClassUnverified {
		t.Fatalf("strong judge failed = %+v", f)
	}
	if md := RenderMarkdown(run, nil); !strings.Contains(md, "Findings judge failed for:** opus · s") {
		t.Fatalf("judge failure not reported:\n%s", md)
	}
	// The typed field marks a failure without relying on the notes text.
	run.Records[len(run.Records)-1].Analysis = &Analysis{JudgeError: "timeout"}
	if f := ClassifyFindings(run, "opus"); f[0].Class != ClassUnverified {
		t.Fatalf("JudgeError = %+v", f)
	}
	// A strong record that was never judged is still unknown evidence, but
	// it is not reported as a judge failure.
	run.Records[len(run.Records)-1].Analysis = nil
	if f := ClassifyFindings(run, "opus"); f[0].Class != ClassUnverified {
		t.Fatalf("never judged = %+v", f)
	}
	if md := RenderMarkdown(run, nil); strings.Contains(md, "Findings judge failed for:") {
		t.Fatalf("never-judged record listed as a judge failure:\n%s", md)
	}
}

func TestRenderMarkdownFindingsFirstAndBehaviorCards(t *testing.T) {
	md := RenderMarkdown(classifyRun(), nil)
	iFind, iCards, iOut := strings.Index(md, "## Service findings"), strings.Index(md, "## Behavior by scenario"), strings.Index(md, "## Outcomes")
	if iFind < 0 || iCards < iFind || iOut < iCards {
		t.Fatalf("section order findings=%d cards=%d outcomes=%d\n%s", iFind, iCards, iOut, md)
	}
	for _, want := range []string{
		"### 1. read_cache — service flaw",
		"- Models: deepseek, opus (2 of 3)",
		"Hint rerun: deepseek: fixed",
		"opus · chat-x · `s-opus` · step #2: read_cache seen",
		"Suggested fix: say unchanged means already in context",
		"discoverability flaw",
		"| | opus | deepseek | qwen |",
		"| Steps to intended | 3 | 3 | 3 |",
		"| Anti-patterns | web_fetch on a search engine (#2) |",
		"| Errors / recoveries (fixed/switched/gave up) | 1 / 0/1/0 |",
		"| Read cache unchanged / misreads | 2 / 1 |",
		"| Compactions | main 1 |",
		"| Path quality | 0.40 |",
		"| Variant |",
		"| chat-x | qwen | 1 | hint |",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("report missing %q:\n%s", want, md)
		}
	}
	if !strings.Contains(RenderMarkdown(sampleRun(), nil), "No friction recorded.") {
		t.Fatal("empty findings text missing")
	}
}

func TestAggregateIgnoresHintVariant(t *testing.T) {
	agg := Aggregate(classifyRun().Records)
	if c := agg["chat-x"]["qwen"]; c.N != 1 || c.Outcomes[OutcomeFail] != 1 {
		t.Fatalf("qwen cell = %+v", c)
	}
	if c := agg["chat-x"]["deepseek"]; c.N != 1 || c.Pass != 0 {
		t.Fatalf("deepseek cell must ignore the passing hint rerun: %+v", c)
	}
}

func TestFindingsJSONAndCheckReport(t *testing.T) {
	out := t.TempDir()
	dir := filepath.Join(out, "r")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	rf := classifyRun()
	if err := writeResults(dir, &rf); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "report.md"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckReport(dir, nil, nil); err == nil || !strings.Contains(err.Error(), "findings.json") {
		t.Fatalf("analyzed run without findings.json: %v", err)
	}
	if err := finishRun(out, dir, &rf, nil); err != nil {
		t.Fatal(err)
	}
	if err := CheckReport(dir, nil, nil); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "findings.json"))
	if !strings.Contains(string(data), `"class": "service_flaw"`) {
		t.Fatalf("findings.json = %s", data)
	}
}
