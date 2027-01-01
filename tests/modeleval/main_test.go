package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunMatrixOrderInterleavesModels(t *testing.T) {
	scs := []Scenario{{ID: "s1", Surface: SurfaceChat}, {ID: "s2", Surface: SurfaceBot}}
	models := []ModelSpec{{Name: "a"}, {Name: "b"}}
	var order []string
	runner := func(ctx context.Context, env *Env, sc Scenario, m ModelSpec, rep int) RunRecord {
		return RunRecord{Scenario: sc.ID, Model: m.Name, Rep: rep, Outcome: OutcomePass}
	}
	runMatrix(context.Background(), &Env{}, scs, models, 2, func(Surface) Runner { return runner }, func(r RunRecord) {
		order = append(order, r.Scenario+"/"+r.Model+"/"+string(rune('0'+r.Rep)))
	})
	want := "s1/a/1 s1/b/1 s2/a/1 s2/b/1 s1/a/2 s1/b/2 s2/a/2 s2/b/2"
	if got := strings.Join(order, " "); got != want {
		t.Fatalf("order = %s\nwant    %s", got, want)
	}
}

func TestInterruptRestoresAndWritesPartial(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cleanup := &CleanupRegistry{}
	restored := 0
	env := &Env{Cleanup: cleanup}
	scs := []Scenario{{ID: "chat", Surface: SurfaceChat}, {ID: "bot", Surface: SurfaceBot}, {ID: "later", Surface: SurfaceChat}}
	runnerFor := func(s Surface) Runner {
		return func(ctx context.Context, env *Env, sc Scenario, m ModelSpec, rep int) RunRecord {
			if s == SurfaceBot {
				remove := env.Cleanup.Add(func() { restored++ })
				_ = remove // the interrupted bot never reaches its own restore
				// Simulate SIGINT arriving mid-run: the handler cancels and runs cleanups.
				cancel()
				env.Cleanup.RunAll()
				return RunRecord{Scenario: sc.ID, Model: m.Name, Rep: rep, Outcome: OutcomeError, Reason: "interrupted"}
			}
			return RunRecord{Scenario: sc.ID, Model: m.Name, Rep: rep, Outcome: OutcomePass}
		}
	}
	out := t.TempDir()
	dir := filepath.Join(out, "run")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	rf := &RunFile{RunID: "run", Models: []ModelSpec{{Name: "m"}}}
	runMatrix(ctx, env, scs, rf.Models, 1, runnerFor, func(r RunRecord) {
		rf.Records = append(rf.Records, r)
		if err := writeResults(dir, rf); err != nil {
			t.Fatal(err)
		}
	})
	if restored != 1 || cleanup.Len() != 0 {
		t.Fatalf("restored=%d remaining=%d", restored, cleanup.Len())
	}
	cleanup.RunAll()
	if restored != 1 {
		t.Fatal("cleanup ran twice")
	}
	data, err := os.ReadFile(filepath.Join(dir, "results.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got RunFile
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Records) != 2 || got.Records[1].Reason != "interrupted" {
		t.Fatalf("partial results = %+v", got.Records)
	}
	for _, r := range got.Records {
		if r.Scenario == "later" {
			t.Fatal("matrix kept running after interrupt")
		}
	}
	if err := finishRun(out, dir, rf, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "latest", "report.md")); err != nil {
		t.Fatalf("latest link: %v", err)
	}
}

func TestParseFlagsAndCheckReportCLI(t *testing.T) {
	var so, se strings.Builder
	if code := run([]string{"-reps", "0"}, &so, &se); code != 2 {
		t.Fatalf("reps 0 exit = %d", code)
	}
	se.Reset()
	if code := run([]string{"-root", ".", "-skip-preflight"}, &so, &se); code != 2 || !strings.Contains(se.String(), "paid model calls") {
		t.Fatalf("no -models/-scenarios must refuse to run: exit = %d stderr=%s", code, se.String())
	}
	se.Reset()
	if code := run([]string{"-base", "http://10.1.2.3:9393", "-root", ".", "-skip-preflight", "-models", "all", "-scenarios", "all"}, &so, &se); code != 2 || !strings.Contains(se.String(), "local daemon") {
		t.Fatalf("non-loopback exit = %d stderr=%s", code, se.String())
	}
	if code := run([]string{"-check-report", t.TempDir(), "-root", "."}, &so, &se); code != 1 {
		t.Fatalf("check-report on empty dir exit = %d", code)
	}
}

func TestHintPassSelectsFailedAndDetoured(t *testing.T) {
	hinted := Scenario{ID: "h", Surface: SurfaceChat, Hints: []string{"use search"}}
	noHints := Scenario{ID: "n", Surface: SurfaceChat}
	models := []ModelSpec{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}, {Name: "e"}}
	records := []RunRecord{
		{Scenario: "h", Model: "a", Rep: 1, Outcome: OutcomeFail},                                                             // failed
		{Scenario: "h", Model: "b", Rep: 1, Outcome: OutcomePass, Behavior: &Behavior{AntiPatterns: []AntiHit{{Label: "x"}}}}, // detoured
		{Scenario: "h", Model: "c", Rep: 1, Outcome: OutcomePass, Analysis: &Analysis{PathQuality: 0.3}},                      // poor path
		{Scenario: "h", Model: "d", Rep: 1, Outcome: OutcomePass, Analysis: &Analysis{PathQuality: 0.9}},                      // clean
		{Scenario: "h", Model: "e", Rep: 1, Outcome: OutcomePass, Analysis: &Analysis{Notes: "findings judge error: boom"}},   // judge error
		{Scenario: "h", Model: "a", Rep: 2, Outcome: OutcomeFail},                                                             // same cell again
		{Scenario: "n", Model: "a", Rep: 1, Outcome: OutcomeFail},                                                             // no hints
		{Scenario: "h", Model: "d", Rep: 2, Outcome: OutcomeError, Reason: "interrupted"},                                     // interrupted
	}
	var ran []string
	runner := func(ctx context.Context, env *Env, sc Scenario, m ModelSpec, rep int) RunRecord {
		if !env.HintMode {
			t.Errorf("hint rerun without HintMode")
		}
		return RunRecord{Scenario: sc.ID, Model: m.Name, Rep: rep, Outcome: OutcomePass}
	}
	env := &Env{}
	runHintPass(context.Background(), env, []Scenario{hinted, noHints}, models, records, 0.6, func(Surface) Runner { return runner }, func(r RunRecord) {
		if r.Variant != VariantHint {
			t.Errorf("variant = %q", r.Variant)
		}
		ran = append(ran, r.Scenario+"/"+r.Model)
	})
	if got := strings.Join(ran, " "); got != "h/a h/b h/c" {
		t.Fatalf("hint reruns = %q", got)
	}
	if env.HintMode {
		t.Fatal("the shared env must not be switched to hint mode")
	}
}

// An untracked source file changes the fingerprint; gitignored output does not.
func TestDaemonSHACountsUntrackedFiles(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".model-eval/\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0o644)
	git("add", ".")
	git("commit", "-q", "-m", "init")
	t.Chdir(dir)

	clean := daemonSHA()
	if strings.Contains(clean, "dirty") {
		t.Fatalf("clean tree = %q", clean)
	}
	os.MkdirAll(filepath.Join(dir, ".model-eval"), 0o755)
	os.WriteFile(filepath.Join(dir, ".model-eval", "results.json"), []byte("{}"), 0o644)
	if got := daemonSHA(); got != clean {
		t.Fatalf("ignored harness output changed the fingerprint: %q", got)
	}
	os.WriteFile(filepath.Join(dir, "new.go"), []byte("package a\n"), 0o644)
	one := daemonSHA()
	if !strings.Contains(one, "-dirty.") {
		t.Fatalf("untracked source file not noticed: %q", one)
	}
	os.WriteFile(filepath.Join(dir, "new.go"), []byte("package a // changed\n"), 0o644)
	if two := daemonSHA(); two == one {
		t.Fatalf("untracked file content change kept fingerprint %q", two)
	}
}
