package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Run health: is this run trustworthy enough to compare and to act on?
//
// Three kinds of problem made earlier runs misleading: a sandbox image built
// from different code than the daemon (the image was never loaded), provider
// or infrastructure failures (a VPN outage, embedding timeouts), and judge
// failures. A run with such a problem is reported as invalid, and its
// findings must not be acted on.

// Health severities.
const (
	HealthInvalid = "invalid" // do not compare or act on this run
	HealthWarn    = "warn"    // usable, but read the caveat
)

// HealthIssue is one problem found by a health check.
type HealthIssue struct {
	Severity string `json:"severity"`
	Check    string `json:"check"`
	Detail   string `json:"detail"`
}

// BuildInfo records which code produced the run: the repository HEAD, the
// daemon binary and the sandbox image's astonish binary (Go VCS stamps).
type BuildInfo struct {
	Head string `json:"head,omitempty"`
	// DaemonPath is the executable of the process listening on the base
	// URL's port (falls back to <repo>/astonish when it cannot be found).
	DaemonPath     string `json:"daemonPath,omitempty"`
	SandboxImage   string `json:"sandboxImage,omitempty"`
	Binary         string `json:"binary,omitempty"`
	BinaryModified bool   `json:"binaryModified,omitempty"`
	Image          string `json:"image,omitempty"`
	ImageModified  bool   `json:"imageModified,omitempty"`
}

// RunHealth is stored in results.json and rendered at the top of report.md.
type RunHealth struct {
	Valid  bool          `json:"valid"`
	Build  *BuildInfo    `json:"build,omitempty"`
	Issues []HealthIssue `json:"issues,omitempty"`
}

// sandboxImageRepo is the published sandbox-base repository.
const sandboxImageRepo = "ghcr.io/sap/astonish-sandbox-base"

// daemonSandboxImage resolves the image the local Docker daemon runs, the way
// pkg/sandbox/docker does: ASTONISH_SANDBOX_IMAGE, else the release tag for a
// release daemon (version "v..."), else :latest for development builds.
// sandbox.docker.sandbox_image in config.yaml is not wired into the Docker
// backend, so it is not consulted here either. ASTONISH_SANDBOX_IMAGE is read
// from the harness's environment; a daemon started by launchd/systemd may
// have another one (an API reporting the backend's image would close that).
func daemonSandboxImage(daemonVersion string) string {
	if img := strings.TrimSpace(os.Getenv("ASTONISH_SANDBOX_IMAGE")); img != "" {
		return img
	}
	if v := strings.TrimSpace(daemonVersion); strings.HasPrefix(v, "v") {
		return sandboxImageRepo + ":" + v
	}
	return sandboxImageRepo + ":latest"
}

// psTime is the layout of `ps -o lstart=` (macOS and procps).
const psTime = "Mon Jan _2 15:04:05 2006"

// daemonProcess finds the process listening on port: its executable and
// start time. ok is false when lsof/ps are unavailable or nothing listens.
func daemonProcess(ctx context.Context, ex Execer, port string) (exe string, started time.Time, ok bool) {
	out, code, err := ex.Run(ctx, "", "lsof", "-nP", "-iTCP:"+port, "-sTCP:LISTEN", "-t")
	if err != nil || code != 0 {
		return "", time.Time{}, false
	}
	pid := strings.Fields(out)
	if len(pid) == 0 {
		return "", time.Time{}, false
	}
	// The executable itself (lsof's txt entry, or /proc on Linux), not
	// argv[0]: that can be relative (./astonish) or a bare name.
	if out, code, err := ex.Run(ctx, "", "lsof", "-nP", "-a", "-p", pid[0], "-d", "txt", "-Fn"); err == nil && code == 0 {
		for _, l := range strings.Split(out, "\n") {
			if p, ok := strings.CutPrefix(strings.TrimSpace(l), "n"); ok && filepath.IsAbs(p) {
				exe = p
				break
			}
		}
	}
	if exe == "" {
		if p, err := os.Readlink("/proc/" + pid[0] + "/exe"); err == nil {
			exe = p
		}
	}
	if exe == "" {
		return "", time.Time{}, false
	}
	if lstart, code, err := ex.Run(ctx, "", "ps", "-o", "lstart=", "-p", pid[0]); err == nil && code == 0 {
		if t, perr := time.ParseInLocation(psTime, strings.Join(strings.Fields(lstart), " "), time.Local); perr == nil {
			started = t
		}
	}
	return exe, started, true
}

// vcsField extracts one `build vcs.<field>=` value from `go version -m`.
func vcsField(out, field string) string {
	re := regexp.MustCompile(`(?m)^\s*build\s+vcs\.` + regexp.QuoteMeta(field) + `=(\S+)`)
	if m := re.FindStringSubmatch(out); m != nil {
		return m[1]
	}
	return ""
}

func short(rev string) string {
	if len(rev) > 8 {
		return rev[:8]
	}
	return rev
}

// harnessOnlyPaths are excluded when deciding whether the daemon binary
// differs from HEAD in a way that matters: harness and docs changes do not
// change what the daemon does. This assumes no Markdown ships in the binary
// (today go:embed covers YAML, schemas, fonts and web/dist only); revisit it
// if prompts or skills are ever embedded from .md files.
// The Makefile is excluded too: it is not part of the binary.
var harnessOnlyPaths = []string{":(exclude)tests/modeleval", ":(exclude)docs", ":(exclude)*.md", ":(exclude)Makefile"}

// CheckBuild compares the repository HEAD, the running daemon's binary and
// the sandbox image the daemon uses. The run is invalid when the image and
// the binary come from different code (tools run inside the image), when
// the running daemon started before its binary was rebuilt (it runs older
// code than the stamp says), or when a stamp cannot be read (the code is
// unverified). A binary that differs from HEAD in non-harness files, or was
// built from a modified tree, is a warning.
func CheckBuild(ctx context.Context, ex Execer, repo, port, daemonVersion string) (BuildInfo, []HealthIssue) {
	var info BuildInfo
	var issues []HealthIssue
	warn := func(check, format string, args ...any) {
		issues = append(issues, HealthIssue{HealthWarn, check, fmt.Sprintf(format, args...)})
	}
	invalid := func(check, format string, args ...any) {
		issues = append(issues, HealthIssue{HealthInvalid, check, fmt.Sprintf(format, args...)})
	}
	if out, code, err := ex.Run(ctx, repo, "git", "rev-parse", "HEAD"); err == nil && code == 0 {
		info.Head = strings.TrimSpace(out)
	}
	info.DaemonPath = filepath.Join(repo, "astonish")
	if exe, started, ok := daemonProcess(ctx, ex, port); ok {
		info.DaemonPath = exe
		st, err := os.Stat(exe)
		switch {
		case err != nil || started.IsZero():
			warn("build", "could not compare the daemon's start time with %s; a daemon not restarted after a rebuild would go unnoticed", exe)
		case st.ModTime().After(started.Add(time.Second)):
			// Also trips after a rebuild of identical code: fails safe.
			invalid("build", "the daemon on port %s started at %s, before %s was rebuilt (%s): it runs older code than the stamp. Restart it (`./astonish daemon stop && ./astonish daemon start`, or `make dev-reinstall`)",
				port, started.Format(time.Kitchen), exe, st.ModTime().Format(time.Kitchen))
		}
	} else {
		warn("build", "could not find the process listening on port %s (lsof/ps); checked %s instead", port, info.DaemonPath)
	}
	info.SandboxImage = daemonSandboxImage(daemonVersion)
	if out, code, err := ex.Run(ctx, repo, "go", "version", "-m", info.DaemonPath); err == nil && code == 0 {
		info.Binary = vcsField(out, "revision")
		info.BinaryModified = vcsField(out, "modified") == "true"
	}
	tmp, err := os.MkdirTemp("", "modeleval-image-")
	if err == nil {
		defer os.RemoveAll(tmp)
		name := filepath.Base(tmp)
		bin := filepath.Join(tmp, "astonish-host")
		if _, code, cerr := ex.Run(ctx, repo, "docker", "create", "--name", name, info.SandboxImage); cerr == nil && code == 0 {
			if _, code, cerr := ex.Run(ctx, repo, "docker", "cp", name+":/usr/local/bin/astonish-host", bin); cerr == nil && code == 0 {
				if out, code, verr := ex.Run(ctx, repo, "go", "version", "-m", bin); verr == nil && code == 0 {
					info.Image = vcsField(out, "revision")
					info.ImageModified = vcsField(out, "modified") == "true"
				}
			}
			_, _, _ = ex.Run(ctx, repo, "docker", "rm", "-f", name)
		}
	}

	switch {
	case info.Binary == "" || info.Image == "":
		invalid("build", "could not read the build stamps (daemon binary %s: %q, sandbox image %s: %q); the run's code is unverified. Check docker, the image and that the binary was built with VCS stamps",
			info.DaemonPath, short(info.Binary), info.SandboxImage, short(info.Image))
	case info.Binary != info.Image:
		invalid("build", "the sandbox image %s was built from %s and the daemon binary from %s: tools would run other code. Run `make docker-sandbox-base` (or `make dev-reinstall`)",
			info.SandboxImage, short(info.Image), short(info.Binary))
	case info.BinaryModified != info.ImageModified:
		invalid("build", "the daemon binary and the sandbox image share base commit %s, but only %s was built from a modified worktree: they are different code. Rebuild both with `make dev-reinstall`",
			short(info.Binary), map[bool]string{true: "the binary", false: "the image"}[info.BinaryModified])
	}
	if info.BinaryModified {
		// Both dirty from the same base commit is treated as a match; the
		// edits themselves cannot be compared from the stamps.
		warn("build", "the daemon binary was built from a modified worktree; the fingerprint names only its base commit %s, not the edits", short(info.Binary))
	}
	if info.Binary != "" && info.Head != "" && info.Binary != info.Head {
		args := append([]string{"diff", "--name-only", info.Binary, info.Head, "--", "."}, harnessOnlyPaths...)
		out, code, derr := ex.Run(ctx, repo, "git", args...)
		switch {
		case derr != nil || code != 0:
			warn("build", "the daemon binary (%s) is not HEAD (%s) and the difference could not be checked", short(info.Binary), short(info.Head))
		case strings.TrimSpace(out) != "":
			warn("build", "the daemon binary (%s) differs from HEAD (%s) in %d non-harness file(s); rebuild with `make dev-reinstall` to measure HEAD",
				short(info.Binary), short(info.Head), len(strings.Fields(out)))
		}
	}
	return info, issues
}

// AssessRun checks a finished (or interrupted) run: missing cells, cells
// that ended in an infrastructure error, and failed findings judges.
// expected is scenarios × models × reps (0: skip the completeness check).
func AssessRun(rf RunFile, expected int) []HealthIssue {
	var issues []HealthIssue
	base := 0
	errByModel := map[string][]string{}
	cellsByModel := map[string]int{}
	var judgeFails []string
	for _, r := range rf.Records {
		if judgeFailed(r.Analysis) {
			judgeFails = append(judgeFails, fmt.Sprintf("%s · %s · %s", r.Model, r.Scenario, variantLabel(r.Variant)))
		}
		if r.Variant == VariantHint {
			continue
		}
		base++
		cellsByModel[r.Model]++
		if r.Outcome == OutcomeError {
			errByModel[r.Model] = append(errByModel[r.Model], fmt.Sprintf("%s r%d: %s", r.Scenario, r.Rep, clip(r.Reason, 120)))
		}
	}
	if expected > 0 && base < expected {
		issues = append(issues, HealthIssue{HealthInvalid, "complete",
			fmt.Sprintf("%d of %d cells ran (interrupted?)", base, expected)})
	}
	models := make([]string, 0, len(errByModel))
	for m := range errByModel {
		models = append(models, m)
	}
	sort.Strings(models)
	for _, m := range models {
		errs := errByModel[m]
		sev := HealthWarn
		// An error is never a model outcome (those are fail, gave_up,
		// asked_user, timeout): it is the daemon, a provider or the
		// harness. A third of a model's cells failing that way leaves
		// nothing to compare for it.
		if 3*len(errs) >= cellsByModel[m] {
			sev = HealthInvalid
		}
		issues = append(issues, HealthIssue{sev, "infrastructure",
			fmt.Sprintf("%s: %d of %d cells ended in an error: %s", m, len(errs), cellsByModel[m], strings.Join(errs, "; "))})
	}
	if len(judgeFails) > 0 {
		issues = append(issues, HealthIssue{HealthWarn, "judge",
			fmt.Sprintf("findings judge failed for %s; findings they affect are unverified", strings.Join(judgeFails, ", "))})
	}
	return issues
}

// skippedBuildIssue marks a run whose build check was skipped: its code is
// unverified, so it is invalid (and cannot be accepted without -force).
var skippedBuildIssue = HealthIssue{HealthInvalid, "build", "build check skipped (-skip-build-check); the run's code is unverified"}

// NewRunHealth combines build and run issues.
func NewRunHealth(build *BuildInfo, issues ...[]HealthIssue) *RunHealth {
	h := &RunHealth{Valid: true, Build: build}
	for _, list := range issues {
		for _, is := range list {
			h.Issues = append(h.Issues, is)
			if is.Severity == HealthInvalid {
				h.Valid = false
			}
		}
	}
	return h
}

func renderHealth(b *strings.Builder, h *RunHealth) {
	if h == nil {
		return
	}
	b.WriteString("\n## Run health\n\n")
	if h.Valid {
		b.WriteString("**Valid.** ")
	} else {
		b.WriteString("**INVALID: do not compare this run or act on its findings.** ")
	}
	if bi := h.Build; bi != nil {
		fmt.Fprintf(b, "HEAD `%s`, daemon binary `%s`, sandbox image `%s`.", short(bi.Head), short(bi.Binary), short(bi.Image))
	}
	b.WriteString("\n")
	if len(h.Issues) == 0 {
		b.WriteString("\nNo issues.\n")
		return
	}
	b.WriteString("\n")
	for _, is := range h.Issues {
		fmt.Fprintf(b, "- **%s** (%s): %s\n", is.Severity, is.Check, is.Detail)
	}
}

// --- noise-aware comparison ----------------------------------------------------

// Change verdicts.
const (
	ChangeBetter       = "better"
	ChangeWorse        = "worse"
	ChangeNoise        = "within noise"
	ChangeInconclusive = "inconclusive (single run)"
)

// Change is one metric of one scenario × model compared with the baseline.
type Change struct {
	Scenario string  `json:"scenario"`
	Model    string  `json:"model"`
	Metric   string  `json:"metric"`
	Base     float64 `json:"base"`
	Cur      float64 `json:"cur"`
	BaseN    int     `json:"baseN"`
	CurN     int     `json:"curN"`
	Verdict  string  `json:"verdict"`
}

// compared metrics: name, sample key, whether higher is better, formatter.
var comparedMetrics = []struct {
	name, key    string
	higherBetter bool
	fmt          func(float64) string
}{
	{"pass rate", "pass", true, fmtPct},
	{"judge score", "score", true, fmtScore},
	{"wall time", "wall", false, fmtDur},
	{"tokens", "tokens", false, fmtTokens},
	{"tool calls", "tools", false, fmtNum},
}

// minRelChange ignores changes smaller than this fraction of the baseline,
// even when the samples do not overlap.
const minRelChange = 0.10

func minMax(xs []float64) (float64, float64) {
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, x := range xs {
		lo, hi = math.Min(lo, x), math.Max(hi, x)
	}
	return lo, hi
}

// judgeChange decides a verdict from the two sample sets. With fewer than
// two samples on either side nothing can be told from noise. Otherwise a
// change counts only when the samples do not overlap at all and the medians
// differ by at least minRelChange; pass rate (0/1 samples) counts when the
// rate moved by more than half.
func judgeChange(key string, base, cur []float64, higherBetter bool) string {
	if len(base) < 2 || len(cur) < 2 {
		return ChangeInconclusive
	}
	mb, mc := median(base), median(cur)
	if key == "pass" {
		mb, mc = mean(base), mean(cur)
		if math.Abs(mc-mb) <= 0.5 {
			return ChangeNoise
		}
	} else {
		bl, bh := minMax(base)
		cl, ch := minMax(cur)
		overlap := cl <= bh && bl <= ch
		rel := math.Abs(mc-mb) / math.Max(math.Abs(mb), 1e-9)
		if overlap || rel < minRelChange {
			return ChangeNoise
		}
	}
	if (mc > mb) == higherBetter {
		return ChangeBetter
	}
	return ChangeWorse
}

func mean(xs []float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	s := 0.0
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

// CompareRuns compares every scenario × model × metric present in both runs.
func CompareRuns(cur, base RunFile) []Change {
	ca, ba := Aggregate(cur.Records), Aggregate(base.Records)
	var out []Change
	for _, sc := range sortedScenarioIDs(cur) {
		for _, m := range modelNames(cur) {
			c, ok1 := ca[sc][m]
			b, ok2 := ba[sc][m]
			if !ok1 || !ok2 {
				continue
			}
			for _, cm := range comparedMetrics {
				cs, bs := c.samples[cm.key], b.samples[cm.key]
				if len(cs) == 0 || len(bs) == 0 {
					continue
				}
				ch := Change{Scenario: sc, Model: m, Metric: cm.name, BaseN: len(bs), CurN: len(cs),
					Base: median(bs), Cur: median(cs), Verdict: judgeChange(cm.key, bs, cs, cm.higherBetter)}
				if cm.key == "pass" {
					ch.Base, ch.Cur = mean(bs), mean(cs)
				}
				out = append(out, ch)
			}
		}
	}
	return out
}

func renderChanges(b *strings.Builder, changes []Change, base RunFile) {
	b.WriteString("\n## Changes vs baseline\n\n")
	fmt.Fprintf(b, "Baseline `%s` (variant `%s`). A change counts only when the repetitions do not overlap and the medians differ by at least %.0f%% (pass rate: by more than half, so with 3 repetitions a single flipped cell never counts). Wall time, tokens and tool calls use only the passing repetitions. With a single repetition on either side nothing is concluded.\n\n", base.RunID, base.Variant, minRelChange*100)
	var sig, inconclusive []Change
	noise := 0
	for _, c := range changes {
		switch c.Verdict {
		case ChangeBetter, ChangeWorse:
			sig = append(sig, c)
		case ChangeInconclusive:
			inconclusive = append(inconclusive, c)
		default:
			noise++
		}
	}
	fmtFor := func(metric string) func(float64) string {
		for _, cm := range comparedMetrics {
			if cm.name == metric {
				return cm.fmt
			}
		}
		return fmtNum
	}
	if len(sig) == 0 {
		fmt.Fprintf(b, "No change outside the noise (%d comparisons within noise, %d inconclusive).\n", noise, len(inconclusive))
	} else {
		b.WriteString("| Scenario | Model | Metric | Baseline | Now | Verdict |\n|---|---|---|---|---|---|\n")
		for _, c := range sig {
			f := fmtFor(c.Metric)
			fmt.Fprintf(b, "| %s | %s | %s | %s (n=%d) | %s (n=%d) | **%s** |\n", c.Scenario, c.Model, c.Metric, f(c.Base), c.BaseN, f(c.Cur), c.CurN, c.Verdict)
		}
		fmt.Fprintf(b, "\n%d other comparisons within noise, %d inconclusive.\n", noise, len(inconclusive))
	}
}

// --- accepted baseline ---------------------------------------------------------

const acceptedName = "accepted"

// AcceptRun marks a run as the reference for later comparisons. An invalid
// run is refused unless force is set.
func AcceptRun(outDir, runDir string, force bool) (string, error) {
	rf, err := LoadRunFile(runDir)
	if err != nil {
		return "", err
	}
	if abs, aerr := filepath.Abs(runDir); aerr == nil {
		if out, oerr := filepath.Abs(outDir); oerr == nil && filepath.Dir(abs) != out {
			return "", fmt.Errorf("run %s is not in the output directory %s; the accepted pointer stores only the run id", runDir, outDir)
		}
	}
	h := rf.Health
	var why []string
	switch {
	case h == nil:
		why = append(why, "the run has no health record (recorded before health checks existed), so its build was never checked")
	case !h.Valid:
		for _, is := range h.Issues {
			if is.Severity == HealthInvalid {
				why = append(why, is.Detail)
			}
		}
	}
	if len(why) > 0 && !force {
		return "", fmt.Errorf("run %s cannot be the baseline (%s); pass -force to accept it anyway", rf.RunID, strings.Join(why, "; "))
	}
	if err := os.WriteFile(filepath.Join(outDir, acceptedName+".txt"), []byte(rf.RunID+"\n"), 0o600); err != nil {
		return "", err
	}
	return rf.RunID, nil
}

// baselineShapeWarnings notes an accepted run that cannot support later
// comparisons well: fewer than 2 repetitions makes every comparison
// inconclusive.
func baselineShapeWarnings(rf RunFile) []string {
	var w []string
	if rf.Reps < 2 {
		w = append(w, fmt.Sprintf("the run has %d repetition(s): every comparison against it will be inconclusive (use REPS=3)", rf.Reps))
	}
	return w
}

// errNoAccepted means no run has been accepted yet.
var errNoAccepted = errors.New("no accepted baseline yet (accept a valid run with -accept)")

// resolveAccepted returns the run directory the accepted pointer names.
func resolveAccepted(outDir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(outDir, acceptedName+".txt")) // #nosec G304 -- harness output dir
	if errors.Is(err, os.ErrNotExist) {
		return "", errNoAccepted
	}
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(data))
	if id == "" {
		return "", errNoAccepted
	}
	return filepath.Join(outDir, id), nil
}
