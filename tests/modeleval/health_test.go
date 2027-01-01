package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeExec answers the commands CheckBuild runs.
type fakeExec struct {
	head, binary, image string
	binaryModified      bool
	diff                string
}

func (f fakeExec) Run(_ context.Context, _ string, name string, args ...string) (string, int, error) {
	joined := name + " " + strings.Join(args, " ")
	stamp := func(rev string, modified bool) string {
		m := "false"
		if modified {
			m = "true"
		}
		return "\tpath\tgithub.com/SAP/astonish\n\tbuild\tvcs.revision=" + rev + "\n\tbuild\tvcs.modified=" + m + "\n"
	}
	switch {
	case strings.HasPrefix(joined, "git rev-parse HEAD"):
		return f.head + "\n", 0, nil
	case strings.HasPrefix(joined, "go version -m") && strings.HasSuffix(joined, "astonish-host"):
		if f.image == "" {
			return "", 1, nil
		}
		return stamp(f.image, f.binaryModified), 0, nil
	case strings.HasPrefix(joined, "go version -m"):
		return stamp(f.binary, f.binaryModified), 0, nil
	case strings.HasPrefix(joined, "git diff --name-only"):
		return f.diff, 0, nil
	}
	return "", 0, nil // docker create/cp/rm
}

func severities(issues []HealthIssue) string {
	var s []string
	for _, is := range issues {
		s = append(s, is.Severity+":"+is.Check)
	}
	return strings.Join(s, ",")
}

// The sandbox image built from other code than the daemon made an earlier
// measurement silently test old tools; that must make the run invalid.
func TestCheckBuild(t *testing.T) {
	const a, b = "aaaaaaaaaaaa", "bbbbbbbbbbbb"
	for _, tc := range []struct {
		name string
		ex   fakeExec
		want string
	}{
		{"all match", fakeExec{head: a, binary: a, image: a}, ""},
		{"stale image", fakeExec{head: a, binary: a, image: b}, "invalid:build"},
		{"binary behind HEAD in product code", fakeExec{head: b, binary: a, image: a, diff: "pkg/tools/grep_search.go\n"}, "warn:build"},
		{"binary behind HEAD in harness only", fakeExec{head: b, binary: a, image: a, diff: ""}, ""},
		{"modified worktree", fakeExec{head: a, binary: a, image: a, binaryModified: true}, "warn:build"},
		{"no image stamp", fakeExec{head: a, binary: a}, "warn:build"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, issues := CheckBuild(context.Background(), tc.ex, t.TempDir())
			if got := severities(issues); got != tc.want {
				t.Fatalf("issues = %q (%+v), want %q", got, issues, tc.want)
			}
			if info.Binary != tc.ex.binary {
				t.Fatalf("binary = %q", info.Binary)
			}
		})
	}
}

func TestAssessRun(t *testing.T) {
	r := func(model string, o Outcome, reason string) RunRecord {
		return RunRecord{Scenario: "s", Model: model, Outcome: o, Reason: reason}
	}
	// Complete, one infra error out of three for a model: invalid for that
	// model (a third), one judge failure: warn.
	rf := RunFile{Records: []RunRecord{
		r("opus", OutcomePass, ""), r("opus", OutcomePass, ""), r("opus", OutcomePass, ""),
		r("qwen", OutcomeError, "Failed to construct scoped Chat runtime"), r("qwen", OutcomeFail, ""), r("qwen", OutcomePass, ""),
		{Scenario: "s", Model: "opus", Outcome: OutcomePass, Analysis: &Analysis{JudgeError: "timeout"}},
	}}
	issues := AssessRun(rf, 6)
	if got := severities(issues); got != "invalid:infrastructure,warn:judge" {
		t.Fatalf("issues = %q: %+v", got, issues)
	}
	if h := NewRunHealth(nil, issues); h.Valid {
		t.Fatal("run with a model's third of cells in error is valid")
	}
	// A model outcome (fail, timeout) is never an infrastructure issue.
	rf = RunFile{Records: []RunRecord{r("qwen", OutcomeTimeout, ""), r("qwen", OutcomeFail, "")}}
	if issues := AssessRun(rf, 2); len(issues) != 0 {
		t.Fatalf("model outcomes reported as health issues: %+v", issues)
	}
	// Missing cells (interrupted run).
	if got := severities(AssessRun(rf, 6)); got != "invalid:complete" {
		t.Fatalf("incomplete = %q", got)
	}
}

func repsRecords(sc, model string, walls ...float64) []RunRecord {
	var out []RunRecord
	for i, w := range walls {
		out = append(out, RunRecord{Scenario: sc, Model: model, Rep: i + 1, Outcome: OutcomePass, Metrics: Metrics{WallSeconds: w, InputTokens: 1000, ToolCalls: 10}})
	}
	return out
}

// A single repetition is never a change; overlapping repetitions are noise;
// separated repetitions beyond the minimum relative change are a change.
func TestCompareRunsNoiseAware(t *testing.T) {
	mk := func(recs ...[]RunRecord) RunFile {
		rf := RunFile{RunID: "r", Scenarios: []string{"s"}, Models: []ModelSpec{{Name: "m"}}}
		for _, r := range recs {
			rf.Records = append(rf.Records, r...)
		}
		return rf
	}
	wall := func(cs []Change) string {
		for _, c := range cs {
			if c.Metric == "wall time" {
				return c.Verdict
			}
		}
		return ""
	}
	if v := wall(CompareRuns(mk(repsRecords("s", "m", 600)), mk(repsRecords("s", "m", 1200)))); v != ChangeInconclusive {
		t.Fatalf("single rep = %q", v)
	}
	// DeepSeek-like QA variance: 7 to 17 minutes, overlapping.
	if v := wall(CompareRuns(mk(repsRecords("s", "m", 450, 700, 1000)), mk(repsRecords("s", "m", 420, 900, 1020)))); v != ChangeNoise {
		t.Fatalf("overlap = %q", v)
	}
	if v := wall(CompareRuns(mk(repsRecords("s", "m", 600, 650, 700)), mk(repsRecords("s", "m", 1000, 1100, 1200)))); v != ChangeBetter {
		t.Fatalf("clearly faster = %q", v)
	}
	if v := wall(CompareRuns(mk(repsRecords("s", "m", 1000, 1100, 1200)), mk(repsRecords("s", "m", 600, 650, 700)))); v != ChangeWorse {
		t.Fatalf("clearly slower = %q", v)
	}
	// Separated but tiny: noise.
	if v := wall(CompareRuns(mk(repsRecords("s", "m", 1000, 1001, 1002)), mk(repsRecords("s", "m", 1010, 1011, 1012)))); v != ChangeNoise {
		t.Fatalf("tiny separated = %q", v)
	}
	md := RenderMarkdown(mk(repsRecords("s", "m", 600, 650, 700)), ptr(mk(repsRecords("s", "m", 1000, 1100, 1200))))
	if !strings.Contains(md, "## Changes vs baseline") || !strings.Contains(md, "| s | m | wall time |") || !strings.Contains(md, "**better**") {
		t.Fatalf("report lacks the change table:\n%s", md)
	}
}

func ptr[T any](v T) *T { return &v }

func TestAcceptRunRefusesInvalid(t *testing.T) {
	out := t.TempDir()
	write := func(id string, h *RunHealth) string {
		dir := filepath.Join(out, id)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := writeResults(dir, &RunFile{RunID: id, Health: h, CreatedAt: time.Unix(0, 0)}); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	bad := write("bad", &RunHealth{Valid: false, Issues: []HealthIssue{{HealthInvalid, "build", "stale image"}}})
	good := write("good", &RunHealth{Valid: true})
	if _, err := resolveAccepted(out); err != errNoAccepted {
		t.Fatalf("no accepted yet = %v", err)
	}
	if _, err := AcceptRun(out, bad, false); err == nil || !strings.Contains(err.Error(), "stale image") {
		t.Fatalf("accept invalid = %v", err)
	}
	if id, err := AcceptRun(out, good, false); err != nil || id != "good" {
		t.Fatalf("accept valid = %q %v", id, err)
	}
	if dir, err := resolveAccepted(out); err != nil || dir != good {
		t.Fatalf("resolve = %q %v", dir, err)
	}
	if _, err := AcceptRun(out, bad, true); err != nil {
		t.Fatalf("forced accept = %v", err)
	}
	md := RenderMarkdown(RunFile{RunID: "x", Health: &RunHealth{Valid: false, Issues: []HealthIssue{{HealthInvalid, "build", "stale image"}}}}, nil)
	if !strings.Contains(md, "INVALID: do not compare") || !strings.Contains(md, "stale image") {
		t.Fatalf("health not rendered:\n%s", md)
	}
}
