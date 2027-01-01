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
	head, binary, image           string
	binaryModified, imageModified bool
	diff                          string
	// daemon: the listening process (empty: lsof finds nothing) and its
	// start time in ps lstart format.
	daemonExe, daemonStart string
	imageRef               string // the image docker create was asked for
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
		return stamp(f.image, f.imageModified), 0, nil
	case strings.HasPrefix(joined, "lsof -nP -iTCP"):
		if f.daemonExe == "" {
			return "", 1, nil
		}
		return "4242\n", 0, nil
	case strings.HasPrefix(joined, "lsof -nP -a -p"):
		// relative argv[0] is irrelevant: lsof reports the executable
		return "p4242\nftxt\nn" + f.daemonExe + "\n", 0, nil
	case strings.HasPrefix(joined, "ps -o lstart="):
		return f.daemonStart + "\n", 0, nil
	case strings.HasPrefix(joined, "docker create"):
		if f.imageRef != "" && !strings.HasSuffix(joined, " "+f.imageRef) {
			return "", 1, nil // another image than expected: no stamp
		}
		return "", 0, nil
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
// measurement silently test old tools; that must make the run invalid, as
// must a daemon that runs older code than its binary, or unreadable stamps.
func TestCheckBuild(t *testing.T) {
	const a, b = "aaaaaaaaaaaa", "bbbbbbbbbbbb"
	repo := t.TempDir()
	exe := filepath.Join(repo, "astonish")
	if err := os.WriteFile(exe, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	built := time.Now().Add(-time.Hour)
	os.Chtimes(exe, built, built)
	after := built.Add(time.Minute).Format(psTime)
	before := built.Add(-time.Minute).Format(psTime)
	t.Setenv("ASTONISH_SANDBOX_IMAGE", "")
	for _, tc := range []struct {
		name    string
		ex      fakeExec
		version string
		want    string
	}{
		{"all match", fakeExec{head: a, binary: a, image: a, daemonExe: exe, daemonStart: after}, "dev", ""},
		{"stale image", fakeExec{head: a, binary: a, image: b, daemonExe: exe, daemonStart: after}, "dev", "invalid:build"},
		{"only the binary dirty", fakeExec{head: a, binary: a, image: a, binaryModified: true, daemonExe: exe, daemonStart: after}, "dev", "invalid:build,warn:build"},
		{"only the image dirty", fakeExec{head: a, binary: a, image: a, imageModified: true, daemonExe: exe, daemonStart: after}, "dev", "invalid:build"},
		{"both dirty", fakeExec{head: a, binary: a, image: a, binaryModified: true, imageModified: true, daemonExe: exe, daemonStart: after}, "dev", "warn:build"},
		{"daemon started before the rebuild", fakeExec{head: a, binary: a, image: a, daemonExe: exe, daemonStart: before}, "dev", "invalid:build"},
		{"no daemon process found", fakeExec{head: a, binary: a, image: a}, "dev", "warn:build"},
		{"daemon start time unreadable", fakeExec{head: a, binary: a, image: a, daemonExe: exe, daemonStart: "garbage"}, "dev", "warn:build"},
		{"binary behind HEAD in product code", fakeExec{head: b, binary: a, image: a, diff: "pkg/tools/grep_search.go\n", daemonExe: exe, daemonStart: after}, "dev", "warn:build"},
		{"binary behind HEAD in harness only", fakeExec{head: b, binary: a, image: a, daemonExe: exe, daemonStart: after}, "dev", ""},
		{"no image stamp", fakeExec{head: a, binary: a, daemonExe: exe, daemonStart: after}, "dev", "invalid:build"},
		{"release daemon uses the release image", fakeExec{head: a, binary: a, image: a, daemonExe: exe, daemonStart: after, imageRef: sandboxImageRepo + ":v3.10.0"}, "v3.10.0", ""},
		{"dev daemon uses :latest", fakeExec{head: a, binary: a, image: a, daemonExe: exe, daemonStart: after, imageRef: sandboxImageRepo + ":latest"}, "dev", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, issues := CheckBuild(context.Background(), tc.ex, repo, "9393", tc.version)
			if got := severities(issues); got != tc.want {
				t.Fatalf("issues = %q (%+v), want %q", got, issues, tc.want)
			}
			if info.Binary != tc.ex.binary {
				t.Fatalf("binary = %q", info.Binary)
			}
		})
	}
	t.Setenv("ASTONISH_SANDBOX_IMAGE", "example.test/custom:1")
	if got := daemonSandboxImage("dev"); got != "example.test/custom:1" {
		t.Fatalf("env image = %q", got)
	}
}

// -skip-build-check leaves the run unverified: invalid, so it cannot become
// the baseline without -force. Tested through the same wiring run() uses.
func TestSkippedBuildCheckIsInvalid(t *testing.T) {
	var se strings.Builder
	called := false
	check := func(context.Context, string, string) (BuildInfo, []HealthIssue) {
		called = true
		return BuildInfo{}, nil
	}
	build, issues := runBuildCheck(context.Background(), options{skipBuildCheck: true, base: "http://localhost:9393"}, nil, &se, check)
	if called || build != nil || NewRunHealth(build, issues).Valid || !strings.Contains(se.String(), "build check skipped") {
		t.Fatalf("skipped: called=%v build=%v issues=%+v stderr=%q", called, build, issues, se.String())
	}
	var gotPort string
	check = func(_ context.Context, port, _ string) (BuildInfo, []HealthIssue) {
		gotPort = port
		return BuildInfo{Binary: "a"}, nil
	}
	build, issues = runBuildCheck(context.Background(), options{base: "http://127.0.0.1:9494"}, nil, &se, check)
	if gotPort != "9494" || build == nil || !NewRunHealth(build, issues).Valid {
		t.Fatalf("checked: port=%q build=%v issues=%+v", gotPort, build, issues)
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
	legacy := write("legacy", nil)
	if _, err := AcceptRun(out, legacy, false); err == nil || !strings.Contains(err.Error(), "no health record") {
		t.Fatalf("accept a run without health = %v", err)
	}
	if _, err := AcceptRun(out, filepath.Join(t.TempDir(), "elsewhere"), false); err == nil {
		t.Fatal("accepted a run outside the output directory")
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
	md := RenderMarkdown(RunFile{RunID: "x", Health: &RunHealth{Valid: false, Issues: []HealthIssue{{HealthInvalid, "build", "stale image"}}}}, &RunFile{RunID: "base"})
	if !strings.Contains(md, "INVALID: do not compare") || !strings.Contains(md, "stale image") || !strings.Contains(md, "Not compared with `base`: this run is invalid") {
		t.Fatalf("health not rendered:\n%s", md)
	}
	if w := baselineShapeWarnings(RunFile{Reps: 1}); len(w) != 1 || !strings.Contains(w[0], "inconclusive") {
		t.Fatalf("shape warnings = %v", w)
	}
}

// Pass rate: a single flipped repetition of three is noise; all-fail to
// all-pass is a change.
func TestCompareRunsPassRate(t *testing.T) {
	mk := func(outs ...Outcome) RunFile {
		rf := RunFile{RunID: "r", Scenarios: []string{"s"}, Models: []ModelSpec{{Name: "m"}}}
		for i, o := range outs {
			rf.Records = append(rf.Records, RunRecord{Scenario: "s", Model: "m", Rep: i + 1, Outcome: o})
		}
		return rf
	}
	pass := func(cs []Change) string {
		for _, c := range cs {
			if c.Metric == "pass rate" {
				return c.Verdict
			}
		}
		return ""
	}
	if v := pass(CompareRuns(mk(OutcomePass, OutcomePass, OutcomeFail), mk(OutcomePass, OutcomeFail, OutcomeFail))); v != ChangeNoise {
		t.Fatalf("1/3 -> 2/3 = %q", v)
	}
	if v := pass(CompareRuns(mk(OutcomePass, OutcomePass, OutcomePass), mk(OutcomeFail, OutcomeFail, OutcomeFail))); v != ChangeBetter {
		t.Fatalf("0 -> 1 = %q", v)
	}
}

// Error cells end early with few tokens and tools; they must not make a
// model look cheaper. Cost compares passing repetitions only.
func TestCompareRunsCostIgnoresErrorCells(t *testing.T) {
	cell := func(o Outcome, tokens int) RunRecord {
		return RunRecord{Scenario: "s", Model: "m", Outcome: o, Metrics: Metrics{InputTokens: tokens, WallSeconds: float64(tokens) / 1000, ToolCalls: tokens / 1000}}
	}
	base := RunFile{RunID: "b", Scenarios: []string{"s"}, Models: []ModelSpec{{Name: "m"}}, Records: []RunRecord{cell(OutcomePass, 100000), cell(OutcomePass, 110000), cell(OutcomePass, 120000)}}
	cur := RunFile{RunID: "c", Scenarios: []string{"s"}, Models: []ModelSpec{{Name: "m"}}, Records: []RunRecord{cell(OutcomePass, 105000), cell(OutcomePass, 115000), cell(OutcomeError, 500)}}
	for _, c := range CompareRuns(cur, base) {
		if c.Metric == "tokens" && (c.Verdict == ChangeBetter || c.CurN != 2) {
			t.Fatalf("tokens change = %+v, want no change from 2 passing repetitions", c)
		}
	}
}
