package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Cell aggregates the repetitions of one scenario × model. Median fields are
// NaN when no repetition has the value (for example compactions for Bots).
type Cell struct {
	N                 int
	Pass              int
	PassRate          float64
	MedianScore       float64
	MedianWall        float64
	MedianTokens      float64
	MedianToolCalls   float64
	MedianInvalid     float64
	MedianCompactions float64
	MedianMaxReads    float64
	MedianDiscovery   float64
	MedianUnchanged   float64
	MedianScratch     float64
	Outcomes          map[Outcome]int
	// samples holds the per-repetition values compared against a baseline
	// (pass as 0/1, score, wall, tokens, tools).
	samples map[string][]float64
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// Aggregate groups records by scenario, then model.
func Aggregate(records []RunRecord) map[string]map[string]Cell {
	type acc struct {
		n, pass                                                                    int
		score, wall, tokens, tools, invalid, comp, reads, disc, unchanged, scratch []float64
		passes                                                                     []float64
		// passing-only cost samples for the baseline comparison
		pwall, ptokens, ptools []float64
		outcomes               map[Outcome]int
	}
	tmp := map[string]map[string]*acc{}
	for _, r := range records {
		if r.Variant == VariantHint {
			continue // hint reruns are reported in the findings, not the outcome tables
		}
		if tmp[r.Scenario] == nil {
			tmp[r.Scenario] = map[string]*acc{}
		}
		a := tmp[r.Scenario][r.Model]
		if a == nil {
			a = &acc{outcomes: map[Outcome]int{}}
			tmp[r.Scenario][r.Model] = a
		}
		a.n++
		a.outcomes[r.Outcome]++
		if r.Outcome == OutcomePass {
			a.pass++
			a.passes = append(a.passes, 1)
			// Cost is compared on passing repetitions only: an error or a
			// give-up ends early and would look like a cheaper run.
			a.pwall = append(a.pwall, r.Metrics.WallSeconds)
			a.ptokens = append(a.ptokens, float64(r.Metrics.InputTokens+r.Metrics.OutputTokens))
			a.ptools = append(a.ptools, float64(r.Metrics.ToolCalls))
		} else {
			a.passes = append(a.passes, 0)
		}
		if r.JudgeScore != nil {
			a.score = append(a.score, *r.JudgeScore)
		}
		m := r.Metrics
		a.wall = append(a.wall, m.WallSeconds)
		a.tokens = append(a.tokens, float64(m.InputTokens+m.OutputTokens))
		a.tools = append(a.tools, float64(m.ToolCalls))
		a.invalid = append(a.invalid, float64(m.InvalidToolCalls))
		if m.Compactions >= 0 {
			a.comp = append(a.comp, float64(m.Compactions))
		}
		a.reads = append(a.reads, float64(m.MaxReadsSamePath))
		a.disc = append(a.disc, float64(m.DiscoveryCalls))
		a.unchanged = append(a.unchanged, float64(m.CacheUnchanged))
		a.scratch = append(a.scratch, float64(m.ScratchFiles))
	}
	out := map[string]map[string]Cell{}
	for sc, byModel := range tmp {
		out[sc] = map[string]Cell{}
		for model, a := range byModel {
			out[sc][model] = Cell{
				N: a.n, Pass: a.pass, PassRate: float64(a.pass) / float64(a.n),
				MedianScore: median(a.score), MedianWall: median(a.wall), MedianTokens: median(a.tokens),
				MedianToolCalls: median(a.tools), MedianInvalid: median(a.invalid), MedianCompactions: median(a.comp),
				MedianMaxReads: median(a.reads), MedianDiscovery: median(a.disc), MedianUnchanged: median(a.unchanged),
				MedianScratch: median(a.scratch), Outcomes: a.outcomes,
				samples: map[string][]float64{"pass": a.passes, "score": a.score, "wall": a.pwall, "tokens": a.ptokens, "tools": a.ptools},
			}
		}
	}
	return out
}

// metricRow is one report table.
type metricRow struct {
	title string
	get   func(Cell) float64
	fmt   func(float64) string
	// lowerIsBetter is informational for readers (shown in the heading).
	lowerIsBetter bool
}

func fmtPct(v float64) string { return fmt.Sprintf("%.0f%%", v*100) }
func fmtNum(v float64) string {
	if math.Abs(v-math.Round(v)) < 1e-9 {
		return fmt.Sprintf("%.0f", v)
	}
	return fmt.Sprintf("%.1f", v)
}
func fmtScore(v float64) string { return fmt.Sprintf("%.2f", v) }
func fmtDur(v float64) string {
	if v >= 3600 {
		return fmt.Sprintf("%.1fh", v/3600)
	}
	if v >= 60 {
		return fmt.Sprintf("%.1fm", v/60)
	}
	return fmt.Sprintf("%.0fs", v)
}
func fmtTokens(v float64) string {
	if v >= 1e6 {
		return fmt.Sprintf("%.2fM", v/1e6)
	}
	if v >= 1e3 {
		return fmt.Sprintf("%.1fk", v/1e3)
	}
	return fmt.Sprintf("%.0f", v)
}

var metricRows = []metricRow{
	{title: "Pass rate", get: func(c Cell) float64 { return c.PassRate }, fmt: fmtPct},
	{title: "Judge score (median, 0-1)", get: func(c Cell) float64 { return c.MedianScore }, fmt: fmtScore},
	{title: "Wall time (median)", get: func(c Cell) float64 { return c.MedianWall }, fmt: fmtDur, lowerIsBetter: true},
	{title: "Tokens in+out (median)", get: func(c Cell) float64 { return c.MedianTokens }, fmt: fmtTokens, lowerIsBetter: true},
	{title: "Tool calls (median)", get: func(c Cell) float64 { return c.MedianToolCalls }, fmt: fmtNum, lowerIsBetter: true},
	{title: "Invalid tool calls (median)", get: func(c Cell) float64 { return c.MedianInvalid }, fmt: fmtNum, lowerIsBetter: true},
	{title: "Tool-discovery calls (median)", get: func(c Cell) float64 { return c.MedianDiscovery }, fmt: fmtNum, lowerIsBetter: true},
	{title: "Compactions (median; n/a for Bots)", get: func(c Cell) float64 { return c.MedianCompactions }, fmt: fmtNum, lowerIsBetter: true},
	{title: "Max reads of one path (median)", get: func(c Cell) float64 { return c.MedianMaxReads }, fmt: fmtNum, lowerIsBetter: true},
	{title: "Read-cache \"unchanged\" hits (median)", get: func(c Cell) float64 { return c.MedianUnchanged }, fmt: fmtNum, lowerIsBetter: true},
	{title: "Scratch files left (median)", get: func(c Cell) float64 { return c.MedianScratch }, fmt: fmtNum, lowerIsBetter: true},
}

func outcomeSummary(c Cell) string {
	var parts []string
	for _, o := range AllOutcomes {
		if n := c.Outcomes[o]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", o, n))
		}
	}
	return strings.Join(parts, ", ")
}

func formatDelta(cur, base float64, f func(float64) string) string {
	d := cur - base
	if math.Abs(d) < 1e-9 {
		return "±0"
	}
	sign := "+"
	if d < 0 {
		sign = "-"
	}
	return sign + f(math.Abs(d))
}

func sortedScenarioIDs(run RunFile) []string {
	if len(run.Scenarios) > 0 {
		return run.Scenarios
	}
	seen := map[string]bool{}
	var ids []string
	for _, r := range run.Records {
		if !seen[r.Scenario] {
			seen[r.Scenario] = true
			ids = append(ids, r.Scenario)
		}
	}
	sort.Strings(ids)
	return ids
}

func modelNames(run RunFile) []string {
	var names []string
	for _, m := range run.Models {
		names = append(names, m.Name)
	}
	if len(names) > 0 {
		return names
	}
	seen := map[string]bool{}
	for _, r := range run.Records {
		if !seen[r.Model] {
			seen[r.Model] = true
			names = append(names, r.Model)
		}
	}
	sort.Strings(names)
	return names
}

// RenderMarkdown renders report.md: models as columns, scenarios as rows.
// With a baseline each cell also shows the change from the baseline.
func RenderMarkdown(run RunFile, baseline *RunFile) string {
	var b strings.Builder
	cur := Aggregate(run.Records)
	var base map[string]map[string]Cell
	if baseline != nil {
		base = Aggregate(baseline.Records)
	}
	models := modelNames(run)
	scenarios := sortedScenarioIDs(run)

	fmt.Fprintf(&b, "# Model comparison: %s\n\n", run.RunID)
	daemon := run.DaemonSHA
	if run.Branch != "" {
		daemon += "` on `" + run.Branch
	}
	fmt.Fprintf(&b, "- Variant: `%s`\n- Daemon: `%s`\n- Repetitions: %d\n- Created: %s\n", run.Variant, daemon, run.Reps, run.CreatedAt.UTC().Format("2006-01-02 15:04 UTC"))
	if baseline != nil {
		fmt.Fprintf(&b, "- Baseline: `%s` (variant `%s`, daemon `%s`); cells show `value (Δ change)`\n", baseline.RunID, baseline.Variant, baseline.DaemonSHA)
	}
	b.WriteString("\n| Model | Provider | Model id |\n|---|---|---|\n")
	for _, m := range run.Models {
		fmt.Fprintf(&b, "| %s | %s | `%s` |\n", m.Name, m.Provider, m.Model)
	}
	renderHealth(&b, run.Health)
	if baseline != nil {
		if run.Health != nil && !run.Health.Valid {
			fmt.Fprintf(&b, "\n## Changes vs baseline\n\nNot compared with `%s`: this run is invalid (see Run health).\n", baseline.RunID)
		} else {
			renderChanges(&b, CompareRuns(run, *baseline), *baseline)
		}
	}
	renderFindings(&b, run, ClassifyFindings(run, run.StrongModel))
	renderBehaviorCards(&b, run, models, scenarios)

	header := func(title string) {
		fmt.Fprintf(&b, "\n## %s\n\n| Scenario |", title)
		for _, m := range models {
			fmt.Fprintf(&b, " %s |", m)
		}
		b.WriteString("\n|---|")
		for range models {
			b.WriteString("---|")
		}
		b.WriteString("\n")
	}

	header("Outcomes")
	for _, sc := range scenarios {
		fmt.Fprintf(&b, "| %s |", sc)
		for _, m := range models {
			c, ok := cur[sc][m]
			if !ok {
				b.WriteString(" — |")
				continue
			}
			fmt.Fprintf(&b, " %s |", outcomeSummary(c))
		}
		b.WriteString("\n")
	}

	for _, row := range metricRows {
		title := row.title
		if row.lowerIsBetter {
			title += " — lower is better"
		}
		header(title)
		for _, sc := range scenarios {
			fmt.Fprintf(&b, "| %s |", sc)
			for _, m := range models {
				c, ok := cur[sc][m]
				v := math.NaN()
				if ok {
					v = row.get(c)
				}
				if math.IsNaN(v) {
					b.WriteString(" n/a |")
					continue
				}
				cell := row.fmt(v)
				if bc, ok := base[sc][m]; ok {
					if bv := row.get(bc); !math.IsNaN(bv) {
						cell += " (Δ " + formatDelta(v, bv, row.fmt) + ")"
					}
				}
				fmt.Fprintf(&b, " %s |", cell)
			}
			b.WriteString("\n")
		}
	}

	b.WriteString("\n## Runs\n\n| Scenario | Model | Rep | Variant | Outcome | Score | Wall | Tokens | Session / Bot | Reason |\n|---|---|---|---|---|---|---|---|---|---|\n")
	recs := append([]RunRecord(nil), run.Records...)
	sort.SliceStable(recs, func(i, j int) bool {
		if recs[i].Scenario != recs[j].Scenario {
			return recs[i].Scenario < recs[j].Scenario
		}
		if recs[i].Model != recs[j].Model {
			return recs[i].Model < recs[j].Model
		}
		if recs[i].Rep != recs[j].Rep {
			return recs[i].Rep < recs[j].Rep
		}
		return recs[i].Variant != VariantHint && recs[j].Variant == VariantHint
	})
	for _, r := range recs {
		score := "—"
		if r.JudgeScore != nil {
			score = fmtScore(*r.JudgeScore)
		}
		if r.HiddenTotal > 0 {
			score += fmt.Sprintf(" (tests %d/%d)", r.HiddenPassed, r.HiddenTotal)
		}
		ids := r.SessionID
		if r.BotID != "" {
			ids = "bot " + r.BotID + " / " + r.SessionID
		}
		reason := strings.ReplaceAll(clip(r.Reason, 160), "|", "\\|")
		reason = strings.ReplaceAll(reason, "\n", " ")
		fmt.Fprintf(&b, "| %s | %s | %d | %s | %s | %s | %s | %s | `%s` | %s |\n", r.Scenario, r.Model, r.Rep, r.Variant, r.Outcome, score,
			fmtDur(r.Metrics.WallSeconds), fmtTokens(float64(r.Metrics.InputTokens+r.Metrics.OutputTokens)), ids, reason)
	}
	return b.String()
}

// resolveRunDir resolves `.model-eval/latest` (symlink or latest.txt).
func resolveRunDir(dir string) string {
	if _, err := os.Stat(filepath.Join(dir, "results.json")); err == nil {
		return dir
	}
	if filepath.Base(dir) == "latest" {
		if data, err := os.ReadFile(filepath.Join(filepath.Dir(dir), "latest.txt")); err == nil { // #nosec G304 -- harness output dir
			return filepath.Join(filepath.Dir(dir), strings.TrimSpace(string(data)))
		}
	}
	return dir
}

// LoadRunFile reads results.json from a run directory (or `latest`).
func LoadRunFile(dir string) (*RunFile, error) {
	dir = resolveRunDir(dir)
	data, err := os.ReadFile(filepath.Join(dir, "results.json")) // #nosec G304 -- harness output dir
	if err != nil {
		return nil, err
	}
	var rf RunFile
	if err := json.Unmarshal(data, &rf); err != nil {
		return nil, fmt.Errorf("parse %s/results.json: %w", dir, err)
	}
	return &rf, nil
}

// CheckReport verifies that every required model × scenario cell has a
// recorded result and that report.md exists. Empty lists mean "all in the run".
func CheckReport(dir string, models, scenarios []string) error {
	rf, err := LoadRunFile(dir)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(resolveRunDir(dir), "report.md")); err != nil {
		return fmt.Errorf("report.md missing in %s", resolveRunDir(dir))
	}
	if len(models) == 0 {
		models = modelNames(*rf)
	}
	if len(scenarios) == 0 {
		scenarios = sortedScenarioIDs(*rf)
	}
	have := map[string]bool{}
	analyzed := false
	for _, r := range rf.Records {
		have[r.Scenario+"\x00"+r.Model] = true
		if r.Analysis != nil {
			analyzed = true
		}
	}
	if analyzed {
		if st, err := os.Stat(filepath.Join(resolveRunDir(dir), "findings.json")); err != nil || st.Size() == 0 {
			return fmt.Errorf("findings.json missing in %s", resolveRunDir(dir))
		}
	}
	var missing []string
	for _, sc := range scenarios {
		for _, m := range models {
			if !have[sc+"\x00"+m] {
				missing = append(missing, sc+" × "+m)
			}
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing results: %s", strings.Join(missing, ", "))
	}
	return nil
}
