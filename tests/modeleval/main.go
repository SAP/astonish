package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

type options struct {
	base, models, scenarios, variant, baseline, out, root string
	reps                                                  int
	keep, skipPreflight, hints                            bool
	hintThreshold                                         float64
	strongModel                                           string
	checkReport, requireModels, requireScenarios          string
	accept                                                string
	force, skipBuildCheck                                 bool
}

func parseFlags(args []string, stderr io.Writer) (options, error) {
	var o options
	fs := flag.NewFlagSet("modeleval", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.base, "base", "http://localhost:9393", "local daemon base URL (loopback only)")
	fs.StringVar(&o.models, "models", "", "required: comma-separated model names from models.yaml, or all")
	fs.StringVar(&o.scenarios, "scenarios", "", "required: comma-separated scenario ids, or all")
	fs.IntVar(&o.reps, "reps", 3, "repetitions per model × scenario")
	fs.StringVar(&o.variant, "variant", "baseline", "label for the prompt/engine variant under test")
	fs.StringVar(&o.baseline, "baseline", "", "earlier run directory to compare against, or \"accepted\" for the accepted baseline")
	fs.StringVar(&o.out, "out", ".model-eval", "output directory")
	fs.StringVar(&o.root, "root", "", "harness directory (default: <repo>/tests/modeleval)")
	fs.BoolVar(&o.keep, "keep", false, "keep sessions and Bots for inspection")
	fs.BoolVar(&o.skipPreflight, "skip-preflight", false, "skip the model and sandbox preflight")
	fs.BoolVar(&o.hints, "hints", true, "rerun failed or detoured cells once with the scenario's hints")
	fs.Float64Var(&o.hintThreshold, "hint-threshold", 0.6, "rerun with hints when the findings judge's path quality is below this")
	fs.StringVar(&o.strongModel, "strong-model", "", "model whose friction marks a service flaw (default: the judge model)")
	fs.StringVar(&o.checkReport, "check-report", "", "check a run directory (or .model-eval/latest) and exit")
	fs.StringVar(&o.requireModels, "require-models", "all", "with -check-report: required models (csv or all)")
	fs.StringVar(&o.requireScenarios, "require-scenarios", "all", "with -check-report: required scenarios (csv or all)")
	fs.StringVar(&o.accept, "accept", "", "mark a run directory (or latest) as the accepted baseline and exit")
	fs.BoolVar(&o.force, "force", false, "with -accept: accept an invalid run")
	fs.BoolVar(&o.skipBuildCheck, "skip-build-check", false, "do not compare the daemon binary and sandbox image builds")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if o.reps < 1 {
		return o, errors.New("-reps must be at least 1")
	}
	return o, nil
}

// repoRoot walks up from the working directory to the directory holding go.mod.
func repoRoot() string {
	dir, _ := os.Getwd()
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d
		}
		if filepath.Dir(d) == d {
			return dir
		}
	}
}

func csvOrAll(s string) []string {
	if strings.TrimSpace(s) == "" || strings.TrimSpace(s) == "all" {
		return nil
	}
	return splitCSV(s)
}

func run(args []string, stdout, stderr io.Writer) int {
	o, err := parseFlags(args, stderr)
	if err != nil {
		return 2
	}
	if o.root == "" {
		o.root = filepath.Join(repoRoot(), "tests", "modeleval")
	}
	if o.accept != "" {
		id, err := AcceptRun(o.out, resolveRunDir(o.accept), o.force)
		if err != nil {
			fmt.Fprintln(stderr, "accept:", err)
			return 1
		}
		fmt.Fprintf(stdout, "accepted %s as the baseline (%s)\n", id, filepath.Join(o.out, acceptedName+".txt"))
		if rf, err := LoadRunFile(resolveRunDir(o.accept)); err == nil {
			for _, w := range baselineShapeWarnings(*rf) {
				fmt.Fprintln(stderr, "warning:", w)
			}
		}
		return 0
	}
	if o.checkReport != "" {
		reqScenarios := csvOrAll(o.requireScenarios)
		if reqScenarios == nil && o.requireScenarios == "all" {
			if all, err := LoadScenarios(filepath.Join(o.root, "scenarios"), ""); err == nil {
				for _, s := range all {
					reqScenarios = append(reqScenarios, s.ID)
				}
			}
		}
		if err := CheckReport(o.checkReport, csvOrAll(o.requireModels), reqScenarios); err != nil {
			fmt.Fprintln(stderr, "check-report:", err)
			return 1
		}
		fmt.Fprintln(stdout, "check-report: every required model × scenario cell has a result")
		return 0
	}

	// Every cell is a set of real, paid model calls: the matrix is chosen
	// explicitly, never by default.
	if strings.TrimSpace(o.models) == "" || strings.TrimSpace(o.scenarios) == "" {
		fmt.Fprintln(stderr, "set -models and -scenarios (comma-separated, or all); every cell makes paid model calls. Example: make model-eval MODELS=qwen-3.8-27b SCENARIOS=chat-apple-news REPS=1")
		return 2
	}

	allModels, judgeName, err := LoadModels(filepath.Join(o.root, "models.yaml"))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	allScenarios, err := LoadScenarios(filepath.Join(o.root, "scenarios"), o.root)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	models, err := SelectModels(allModels, o.models)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	scenarios, err := SelectScenarios(allScenarios, o.scenarios)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	var baseline *RunFile
	if o.baseline == acceptedName {
		if o.baseline, err = resolveAccepted(o.out); err != nil {
			fmt.Fprintln(stderr, "baseline:", err)
			return 2
		}
	}
	if o.baseline != "" {
		if baseline, err = LoadRunFile(o.baseline); err != nil {
			fmt.Fprintln(stderr, "baseline:", err)
			return 2
		}
	}
	client, err := NewClient(o.base)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := os.MkdirAll(o.out, 0o750); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	restoreFile := filepath.Join(o.out, ".default-model-restore.json")
	if err := recoverDefaultModel(ctx, client, restoreFile, stderr); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	cleanup := &CleanupRegistry{}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	interrupted := make(chan struct{})
	go func() {
		select {
		case s := <-sigs:
			fmt.Fprintf(stderr, "\n%s: stopping, restoring settings and writing partial results…\n", s)
			cancel()
			cleanup.RunAll()
			close(interrupted)
		case <-ctx.Done():
		}
	}()
	defer signal.Stop(sigs)

	judge := &Judge{Client: client, Model: allModels[judgeName]}
	env := &Env{Client: client, Judge: judge, Analyzer: &FindingsJudge{Client: client, Model: allModels[judgeName]},
		Root: o.root, Keep: o.keep, Exec: osExec{}, Log: stderr, Cleanup: cleanup, RestoreFile: restoreFile}
	if o.strongModel == "" {
		o.strongModel = judgeName
	}

	// Which code is measured: a sandbox image from other code than the
	// daemon makes every tool result stale, so it stops the run here.
	build, buildIssues := runBuildCheck(ctx, o, client, stderr, func(ctx context.Context, port, version string) (BuildInfo, []HealthIssue) {
		return CheckBuild(ctx, osExec{}, repoRoot(), port, version)
	})
	for _, is := range buildIssues {
		if is.Severity == HealthInvalid && !o.skipBuildCheck {
			fmt.Fprintln(stderr, "stopping before any paid call; -skip-build-check runs anyway, and the run is then marked invalid")
			return 1
		}
	}

	if !o.skipPreflight {
		if err := preflight(ctx, client, append(append([]ModelSpec(nil), models...), judge.Model), scenarios, stdout); err != nil {
			fmt.Fprintln(stderr, "preflight:", err)
			return 1
		}
	}

	runID := time.Now().UTC().Format("20060102-150405")
	dir := filepath.Join(o.out, runID)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	rf := &RunFile{RunID: runID, Variant: o.variant, DaemonSHA: daemonSHA(), Branch: gitBranch(), Reps: o.reps, Models: models, StrongModel: o.strongModel, CreatedAt: time.Now().UTC()}
	for _, s := range scenarios {
		rf.Scenarios = append(rf.Scenarios, s.ID)
	}
	fmt.Fprintf(stdout, "run %s: %d scenario(s) × %d model(s) × %d rep(s) = %d cell(s) of paid model calls, plus judge and hint reruns → %s\n", runID, len(scenarios), len(models), o.reps, len(scenarios)*len(models)*o.reps, dir)

	record := func(prefix string) func(RunRecord) {
		return func(rec RunRecord) {
			rec.RunID, rec.DaemonSHA = rf.RunID, rf.DaemonSHA
			if rec.Variant != VariantHint {
				rec.Variant = rf.Variant
			}
			rf.Records = append(rf.Records, rec)
			if err := writeResults(dir, rf); err != nil {
				fmt.Fprintln(stderr, "write results:", err)
			}
			fmt.Fprintln(stdout, prefix+progressLine(rec))
		}
	}
	runMatrix(ctx, env, scenarios, models, o.reps, RunnerFor, record(""))
	if o.hints && ctx.Err() == nil {
		runHintPass(ctx, env, scenarios, models, rf.Records, o.hintThreshold, RunnerFor, record("hint "))
	}

	expected := len(scenarios) * len(models) * o.reps
	rf.Health = NewRunHealth(build, buildIssues, AssessRun(*rf, expected))
	if baseline != nil && baseline.Health != nil && !baseline.Health.Valid {
		rf.Health.Issues = append(rf.Health.Issues, HealthIssue{HealthWarn, "baseline", "the baseline run " + baseline.RunID + " is itself marked invalid"})
	}
	if err := finishRun(o.out, dir, rf, baseline); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "report: %s\n", filepath.Join(dir, "report.md"))
	if rf.Health.Valid {
		fmt.Fprintf(stdout, "run health: valid (accept it as the baseline with -accept %s)\n", dir)
	} else {
		fmt.Fprintln(stdout, "run health: INVALID; see the Run health section of the report")
	}
	select {
	case <-interrupted:
		return 130
	default:
	}
	if ctx.Err() != nil {
		return 130
	}
	return 0
}

// runBuildCheck runs the build check (or records that it was skipped, which
// makes the run invalid) and prints its issues.
func runBuildCheck(ctx context.Context, o options, client *Client, stderr io.Writer, check func(ctx context.Context, port, version string) (BuildInfo, []HealthIssue)) (*BuildInfo, []HealthIssue) {
	if o.skipBuildCheck {
		fmt.Fprintf(stderr, "build check %s: %s\n", skippedBuildIssue.Severity, skippedBuildIssue.Detail)
		return nil, []HealthIssue{skippedBuildIssue}
	}
	bctx, bcancel := context.WithTimeout(ctx, 2*time.Minute)
	defer bcancel()
	port := "9393"
	if u, perr := url.Parse(o.base); perr == nil && u.Port() != "" {
		port = u.Port()
	}
	version := ""
	if client != nil {
		version = client.DaemonVersion(bctx)
	}
	bi, issues := check(bctx, port, version)
	for _, is := range issues {
		fmt.Fprintf(stderr, "build check %s: %s\n", is.Severity, is.Detail)
	}
	return &bi, issues
}

// runMatrix runs rep × scenario × model, interleaving models so drift over
// time (provider load) affects every model alike. It stops at ctx end.
func runMatrix(ctx context.Context, env *Env, scenarios []Scenario, models []ModelSpec, reps int, runnerFor func(Surface) Runner, onRecord func(RunRecord)) {
	for rep := 1; rep <= reps; rep++ {
		for _, sc := range scenarios {
			for _, m := range models {
				if ctx.Err() != nil {
					return
				}
				rec := runnerFor(sc.Surface)(ctx, env, sc, m, rep)
				if rec.Scenario == "" {
					rec.Scenario, rec.Model, rec.Rep = sc.ID, m.Name, rep
				}
				onRecord(rec)
			}
		}
	}
}

// needsHint reports whether a base record should be rerun with hints:
// it failed, hit an anti-pattern, or the findings judge saw a poor path.
func needsHint(r RunRecord, threshold float64) bool {
	if r.Variant == VariantHint || (r.Outcome == OutcomeError && r.Reason == "interrupted") {
		return false
	}
	if r.Outcome != OutcomePass {
		return true
	}
	if r.Behavior != nil && len(r.Behavior.AntiPatterns) > 0 {
		return true
	}
	// A judge error leaves PathQuality at 0; that is no evidence of a poor path.
	return r.Analysis != nil && !judgeFailed(r.Analysis) && r.Analysis.PathQuality < threshold
}

// runHintPass reruns each failed or detoured cell once (first matching
// repetition per scenario × model) with the scenario's hints.
func runHintPass(ctx context.Context, env *Env, scenarios []Scenario, models []ModelSpec, records []RunRecord, threshold float64, runnerFor func(Surface) Runner, onRecord func(RunRecord)) {
	byID := map[string]Scenario{}
	for _, s := range scenarios {
		byID[s.ID] = s
	}
	byName := map[string]ModelSpec{}
	for _, m := range models {
		byName[m.Name] = m
	}
	done := map[string]bool{}
	base := append([]RunRecord(nil), records...)
	henv := *env
	henv.HintMode = true
	for _, r := range base {
		sc, ok := byID[r.Scenario]
		m, mok := byName[r.Model]
		k := r.Scenario + "\x00" + r.Model
		if !ok || !mok || len(sc.Hints) == 0 || done[k] || !needsHint(r, threshold) {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		done[k] = true
		rec := runnerFor(sc.Surface)(ctx, &henv, sc, m, r.Rep)
		if rec.Scenario == "" {
			rec.Scenario, rec.Model, rec.Rep = sc.ID, m.Name, r.Rep
		}
		rec.Variant = VariantHint
		onRecord(rec)
	}
}

func progressLine(r RunRecord) string {
	score := "-"
	if r.JudgeScore != nil {
		score = fmtScore(*r.JudgeScore)
	}
	if r.HiddenTotal > 0 {
		score += fmt.Sprintf(" tests=%d/%d", r.HiddenPassed, r.HiddenTotal)
	}
	line := fmt.Sprintf("%-22s %-20s rep=%d %-10s score=%s wall=%s tokens=%s tools=%d",
		r.Scenario, r.Model, r.Rep, r.Outcome, score, fmtDur(r.Metrics.WallSeconds),
		fmtTokens(float64(r.Metrics.InputTokens+r.Metrics.OutputTokens)), r.Metrics.ToolCalls)
	if r.Reason != "" && r.Outcome != OutcomePass {
		line += " — " + clip(strings.ReplaceAll(r.Reason, "\n", " "), 140)
	}
	return line
}

// writeResults rewrites results.json atomically after every record.
func writeResults(dir string, rf *RunFile) error {
	data, err := json.MarshalIndent(rf, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "results.json.tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "results.json"))
}

// finishRun writes results.json and report.md and points `latest` at dir.
func finishRun(outDir, dir string, rf *RunFile, baseline *RunFile) error {
	if err := writeResults(dir, rf); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "report.md"), []byte(RenderMarkdown(*rf, baseline)), 0o600); err != nil {
		return err
	}
	if err := WriteFindings(dir, ClassifyFindings(*rf, rf.StrongModel)); err != nil {
		return err
	}
	latest := filepath.Join(outDir, "latest")
	_ = os.Remove(latest)
	if err := os.Symlink(filepath.Base(dir), latest); err != nil {
		return os.WriteFile(filepath.Join(outDir, "latest.txt"), []byte(filepath.Base(dir)+"\n"), 0o600)
	}
	_ = os.WriteFile(filepath.Join(outDir, "latest.txt"), []byte(filepath.Base(dir)+"\n"), 0o600)
	return nil
}

// daemonSHA fingerprints the code under test: the short HEAD sha, plus
// "-dirty.<hash>" when the worktree differs from HEAD. The hash covers the
// tracked diff and every untracked, non-ignored file (name and content), so
// a new source file the daemon build picks up changes it too; gitignored
// harness output (.model-eval/) does not.
func daemonSHA() string {
	out, err := exec.Command("git", "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return "unknown"
	}
	sha := strings.TrimSpace(string(out))
	st, err := exec.Command("git", "status", "--porcelain").Output()
	if err != nil || len(strings.TrimSpace(string(st))) == 0 {
		return sha
	}
	h := sha256.New()
	if diff, err := exec.Command("git", "diff", "HEAD").Output(); err == nil {
		h.Write(diff)
	}
	if others, err := exec.Command("git", "ls-files", "-z", "--others", "--exclude-standard").Output(); err == nil {
		for _, name := range strings.Split(string(others), "\x00") {
			if name == "" {
				continue
			}
			h.Write([]byte("\x00untracked\x00" + name + "\x00"))
			if data, err := os.ReadFile(name); err == nil { // #nosec G304 -- repo-relative path from git
				h.Write(data)
			}
		}
	}
	return sha + "-dirty." + hex.EncodeToString(h.Sum(nil))[:8]
}

// gitBranch is the current branch, or "" on a detached HEAD.
func gitBranch() string {
	br, err := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD").Output()
	if b := strings.TrimSpace(string(br)); err == nil && b != "HEAD" {
		return b
	}
	return ""
}

// preflight checks that each model answers through the daemon (this is where
// a wrong provider or model id shows up) and, for code scenarios, that the
// session file upload used to seed fixtures works.
func preflight(ctx context.Context, c *Client, models []ModelSpec, scenarios []Scenario, out io.Writer) error {
	seen := map[string]bool{}
	var failures []string
	for _, m := range models {
		if seen[m.Name] {
			continue
		}
		seen[m.Name] = true
		pctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		res, err := c.Chat(pctx, ChatRequest{Message: "Reply with just ok.", Provider: m.Provider, Model: m.Model, AutoApprove: true}, nil)
		cancel()
		msg := ""
		switch {
		case err != nil:
			msg = err.Error()
		case res.Err != "":
			msg = res.Err
		case strings.TrimSpace(textFromEvents(res.Events)) == "":
			msg = "no reply text"
		}
		effective := ""
		if res.SessionID != "" {
			sctx, scancel := cleanupCtx(ctx)
			if st, err := c.ModelStatus(sctx, res.SessionID); err == nil {
				effective = st.EffectiveProvider + "/" + st.EffectiveModel
			}
			_ = c.DeleteSession(sctx, res.SessionID, appChat)
			scancel()
		}
		if msg != "" {
			fmt.Fprintf(out, "preflight %-20s %s/%s FAILED: %s\n", m.Name, m.Provider, m.Model, clip(msg, 300))
			failures = append(failures, m.Name)
			continue
		}
		fmt.Fprintf(out, "preflight %-20s %s/%s ok (effective %s)\n", m.Name, m.Provider, m.Model, effective)
	}
	if len(failures) > 0 {
		return fmt.Errorf("model(s) not reachable through the daemon: %s (check the ids in models.yaml)", strings.Join(failures, ", "))
	}
	for _, s := range scenarios {
		if s.Surface != SurfaceCode {
			continue
		}
		if err := uploadProbe(ctx, c, models[0]); err != nil {
			return fmt.Errorf("code scenarios need a sandbox-enabled daemon with session files: %w", err)
		}
		fmt.Fprintln(out, "preflight sandbox upload ok")
		break
	}
	return nil
}

func uploadProbe(ctx context.Context, c *Client, m ModelSpec) error {
	pctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	res, err := c.Chat(pctx, ChatRequest{Message: "Reply with just ok.", Provider: m.Provider, Model: m.Model, AutoApprove: true}, nil)
	if res.SessionID != "" {
		defer func() {
			sctx, scancel := cleanupCtx(ctx)
			defer scancel()
			_ = c.DeleteSession(sctx, res.SessionID, appChat)
		}()
	}
	if err != nil {
		return err
	}
	if res.SessionID == "" {
		return errors.New("no session id")
	}
	return c.UploadFile(pctx, res.SessionID, "/workspace/.modeleval-probe/probe.txt", []byte("probe\n"))
}
