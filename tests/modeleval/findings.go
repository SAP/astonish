package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// FindingClass says whether friction points at the service or the model.
type FindingClass string

const (
	// ClassServiceFlaw: the strong model also hit it, or every model did (2+ models).
	ClassServiceFlaw FindingClass = "service_flaw"
	// ClassDiscoverability: only weaker models hit it and a hint fixed it.
	ClassDiscoverability FindingClass = "discoverability_flaw"
	// ClassModelLimit: only weaker models hit it and their hint rerun did not help.
	ClassModelLimit FindingClass = "model_limit"
	// ClassUnverified: only weaker models hit it, but the evidence needed to
	// tell service from model is missing (no hint rerun, or the strong
	// model's findings judge failed, so we do not know whether it hit it).
	ClassUnverified FindingClass = "unverified"
)

var classRank = map[FindingClass]int{ClassServiceFlaw: 0, ClassDiscoverability: 1, ClassUnverified: 2, ClassModelLimit: 3}

// judgeFailed reports a findings judge that ran and produced no judgement.
// A nil analysis (never judged: interrupted, or no analyzer) is not a
// failure. Records written before JudgeError existed are recognised by
// their notes prefix.
func judgeFailed(a *Analysis) bool {
	return a != nil && (a.JudgeError != "" || strings.HasPrefix(a.Notes, "findings judge error"))
}

// Evidence points at one friction occurrence.
type Evidence struct {
	Model     string `json:"model"`
	Scenario  string `json:"scenario"`
	SessionID string `json:"sessionId,omitempty"`
	Step      int    `json:"step,omitempty"`
	Snippet   string `json:"snippet"`
}

// ServiceFinding is one friction category across the run.
type ServiceFinding struct {
	Category       FrictionCategory `json:"category"`
	Class          FindingClass     `json:"class"`
	Scenarios      []string         `json:"scenarios"`
	Models         []string         `json:"models"`
	StrongModelHit bool             `json:"strongModelHit"`
	// HintFixed: per affected model with a hint rerun, whether the rerun
	// passed without this friction.
	HintFixed map[string]bool `json:"hintFixed,omitempty"`
	Evidence  []Evidence      `json:"evidence"`
	FlawLines []string        `json:"flawLines,omitempty"`
}

func addUnique(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

func hasFriction(a *Analysis, c FrictionCategory) bool {
	if a == nil {
		return false
	}
	for _, f := range a.Friction {
		if f.Category == c {
			return true
		}
	}
	return false
}

// ClassifyFindings groups the base records' friction by category and
// classifies each as a service flaw, a discoverability flaw or a model limit.
func ClassifyFindings(run RunFile, strongModel string) []ServiceFinding {
	runModels := modelNames(run)
	hints := map[string]RunRecord{} // scenario\x00model -> hint record
	for _, r := range run.Records {
		if r.Variant == VariantHint {
			hints[r.Scenario+"\x00"+r.Model] = r
		}
	}
	// Scenarios where the strong model ran without a judgement (its findings
	// judge failed, or it was never judged): there we cannot say the strong
	// model did NOT hit a friction.
	strongUnknown := map[string]bool{}
	for _, r := range run.Records {
		if r.Variant != VariantHint && r.Model == strongModel && (r.Analysis == nil || judgeFailed(r.Analysis)) {
			strongUnknown[r.Scenario] = true
		}
	}
	byCat := map[FrictionCategory]*ServiceFinding{}
	for _, r := range run.Records {
		if r.Variant == VariantHint || r.Analysis == nil {
			continue
		}
		for _, f := range r.Analysis.Friction {
			sf := byCat[f.Category]
			if sf == nil {
				sf = &ServiceFinding{Category: f.Category, HintFixed: map[string]bool{}}
				byCat[f.Category] = sf
			}
			sf.Scenarios = addUnique(sf.Scenarios, r.Scenario)
			sf.Models = addUnique(sf.Models, r.Model)
			if r.Model == strongModel {
				sf.StrongModelHit = true
			}
			sf.Evidence = append(sf.Evidence, Evidence{Model: r.Model, Scenario: r.Scenario, SessionID: r.SessionID, Step: f.Step, Snippet: clip(f.Description, 240)})
			if fl := strings.TrimSpace(r.Analysis.ServiceFlaw); fl != "" {
				sf.FlawLines = addUnique(sf.FlawLines, fl)
			}
		}
	}
	var out []ServiceFinding
	for _, sf := range byCat {
		for _, m := range sf.Models {
			for _, sc := range sf.Scenarios {
				h, ok := hints[sc+"\x00"+m]
				if !ok {
					continue
				}
				fixed := h.Outcome == OutcomePass && !hasFriction(h.Analysis, sf.Category)
				sf.HintFixed[m] = sf.HintFixed[m] || fixed
			}
		}
		anyFixed := false
		for _, v := range sf.HintFixed {
			anyFixed = anyFixed || v
		}
		// Every affected model needs a hint rerun before "the hint did not
		// help" can be claimed, and the strong model needs a judgement.
		allRerun := true
		for _, m := range sf.Models {
			if _, ok := sf.HintFixed[m]; !ok {
				allRerun = false
			}
		}
		strongMissing := false
		for _, sc := range sf.Scenarios {
			if strongUnknown[sc] {
				strongMissing = true
			}
		}
		switch {
		case sf.StrongModelHit || (len(runModels) > 1 && len(sf.Models) >= len(runModels)):
			sf.Class = ClassServiceFlaw
		case anyFixed:
			sf.Class = ClassDiscoverability
		case !allRerun || strongMissing:
			sf.Class = ClassUnverified
		default:
			sf.Class = ClassModelLimit
		}
		sort.Strings(sf.Scenarios)
		sort.Strings(sf.Models)
		if len(sf.HintFixed) == 0 {
			sf.HintFixed = nil
		}
		out = append(out, *sf)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if classRank[out[i].Class] != classRank[out[j].Class] {
			return classRank[out[i].Class] < classRank[out[j].Class]
		}
		if len(out[i].Models) != len(out[j].Models) {
			return len(out[i].Models) > len(out[j].Models)
		}
		if len(out[i].Evidence) != len(out[j].Evidence) {
			return len(out[i].Evidence) > len(out[j].Evidence)
		}
		return out[i].Category < out[j].Category
	})
	return out
}

func mdEscape(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "|", "\\|"), "\n", " ")
}

// renderFindings writes the "Service findings" section.
func renderFindings(b *strings.Builder, run RunFile, findings []ServiceFinding) {
	b.WriteString("\n## Service findings\n\n")
	if run.StrongModel != "" {
		fmt.Fprintf(b, "Service flaw = the strong model (`%s`) also hit it, or every model did. Discoverability flaw = only weaker models hit it and a one-line hint fixed it. Model limit = only weaker models hit it and their hint rerun did not help. Unverified = only weaker models hit it but there is no hint rerun, or the strong model's findings judge failed.\n\n", run.StrongModel)
	}
	var judgeErrs []string
	for _, r := range run.Records {
		if r.Behavior != nil && judgeFailed(r.Analysis) {
			judgeErrs = append(judgeErrs, fmt.Sprintf("%s · %s · %s", r.Model, r.Scenario, variantLabel(r.Variant)))
		}
	}
	if len(judgeErrs) > 0 {
		fmt.Fprintf(b, "**Findings judge failed for:** %s. These runs contribute no friction; findings they would affect are marked unverified.\n\n", strings.Join(judgeErrs, "; "))
	}
	if len(findings) == 0 {
		b.WriteString("No friction recorded.\n")
		return
	}
	for i, f := range findings {
		fmt.Fprintf(b, "### %d. %s — %s\n\n", i+1, f.Category, strings.ReplaceAll(string(f.Class), "_", " "))
		fmt.Fprintf(b, "- Models: %s (%d of %d)\n", strings.Join(f.Models, ", "), len(f.Models), len(modelNames(run)))
		fmt.Fprintf(b, "- Scenarios: %s\n", strings.Join(f.Scenarios, ", "))
		if len(f.HintFixed) > 0 {
			var parts []string
			for _, m := range f.Models {
				if v, ok := f.HintFixed[m]; ok {
					word := "not fixed"
					if v {
						word = "fixed"
					}
					parts = append(parts, m+": "+word)
				}
			}
			fmt.Fprintf(b, "- Hint rerun: %s\n", strings.Join(parts, "; "))
		} else {
			b.WriteString("- Hint rerun: none\n")
		}
		for k, e := range f.Evidence {
			if k == 3 {
				fmt.Fprintf(b, "- … %d more\n", len(f.Evidence)-3)
				break
			}
			fmt.Fprintf(b, "- Evidence: %s · %s · `%s` · step #%d: %s\n", e.Model, e.Scenario, e.SessionID, e.Step, mdEscape(e.Snippet))
		}
		for _, l := range f.FlawLines {
			fmt.Fprintf(b, "- Suggested fix: %s\n", mdEscape(l))
		}
		b.WriteString("\n")
	}
}

// renderBehaviorCards writes one card per scenario with models side by side.
func renderBehaviorCards(b *strings.Builder, run RunFile, models, scenarios []string) {
	b.WriteString("\n## Behavior by scenario\n")
	byCell := map[string]RunRecord{}
	for _, r := range run.Records {
		if r.Variant == VariantHint {
			continue
		}
		k := r.Scenario + "\x00" + r.Model
		if _, ok := byCell[k]; !ok { // first repetition
			byCell[k] = r
		}
	}
	type row struct {
		title string
		get   func(RunRecord) string
	}
	na := "n/a"
	rows := []row{
		{"Outcome", func(r RunRecord) string { return string(r.Outcome) }},
		{"Path quality", func(r RunRecord) string {
			if r.Analysis == nil {
				return na
			}
			return fmtScore(r.Analysis.PathQuality)
		}},
		{"Steps (total)", func(r RunRecord) string { return beh(r, func(b *Behavior) string { return fmt.Sprint(b.TotalSteps) }) }},
		{"Steps to intended", func(r RunRecord) string {
			return beh(r, func(b *Behavior) string {
				if b.StepsToIntended < 0 {
					return "never"
				}
				return fmt.Sprint(b.StepsToIntended)
			})
		}},
		{"Intended used", func(r RunRecord) string {
			return beh(r, func(b *Behavior) string { return orDash(strings.Join(b.IntendedUsed, ", ")) })
		}},
		{"Skills looked up", func(r RunRecord) string {
			return beh(r, func(b *Behavior) string { return orDash(strings.Join(b.SkillsUsed, ", ")) })
		}},
		{"Anti-patterns", func(r RunRecord) string {
			return beh(r, func(b *Behavior) string {
				var l []string
				for _, a := range b.AntiPatterns {
					l = append(l, fmt.Sprintf("%s (#%d)", a.Label, a.Step))
				}
				return orDash(strings.Join(l, "; "))
			})
		}},
		{"Errors / recoveries (fixed/switched/gave up)", func(r RunRecord) string {
			return beh(r, func(b *Behavior) string {
				return fmt.Sprintf("%d / %d/%d/%d", b.Errors, b.Recoveries[RecoveryFixed], b.Recoveries[RecoverySwitched], b.Recoveries[RecoveryGaveUp])
			})
		}},
		{"Invalid calls", func(r RunRecord) string {
			return beh(r, func(b *Behavior) string { return fmt.Sprint(b.InvalidCalls) })
		}},
		{"Discovery calls before intended", func(r RunRecord) string {
			return beh(r, func(b *Behavior) string { return fmt.Sprint(b.DiscoveryBeforeIntended) })
		}},
		{"Read cache unchanged / misreads", func(r RunRecord) string {
			return beh(r, func(b *Behavior) string { return fmt.Sprintf("%d / %d", b.CacheUnchanged, b.CacheMisreads) })
		}},
		{"Max reads of one path", func(r RunRecord) string {
			return beh(r, func(b *Behavior) string { return fmt.Sprint(b.MaxReadsSamePath) })
		}},
		{"Compactions", func(r RunRecord) string {
			return beh(r, func(b *Behavior) string {
				keys := make([]string, 0, len(b.Compactions))
				for k := range b.Compactions {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				var l []string
				for _, k := range keys {
					v := b.Compactions[k]
					if v < 0 {
						l = append(l, k+" n/a")
					} else {
						l = append(l, fmt.Sprintf("%s %d", k, v))
					}
				}
				return orDash(strings.Join(l, ", "))
			})
		}},
		{"Handoffs (role: time)", func(r RunRecord) string {
			if len(r.Handoffs) == 0 {
				return "—"
			}
			var l []string
			for _, h := range r.Handoffs {
				l = append(l, h.Role+": "+fmtDur(h.Seconds))
			}
			return strings.Join(l, ", ")
		}},
		{"Friction", func(r RunRecord) string {
			if r.Analysis == nil {
				return na
			}
			var l []string
			for _, f := range r.Analysis.Friction {
				l = append(l, string(f.Category))
			}
			return orDash(strings.Join(l, ", "))
		}},
		{"Likely cause", func(r RunRecord) string {
			if r.Analysis == nil || r.Analysis.LikelyCause == "" {
				return na
			}
			return string(r.Analysis.LikelyCause)
		}},
	}
	for _, sc := range scenarios {
		fmt.Fprintf(b, "\n### %s\n\n| |", sc)
		for _, m := range models {
			fmt.Fprintf(b, " %s |", m)
		}
		b.WriteString("\n|---|")
		for range models {
			b.WriteString("---|")
		}
		b.WriteString("\n")
		for _, rw := range rows {
			fmt.Fprintf(b, "| %s |", rw.title)
			for _, m := range models {
				r, ok := byCell[sc+"\x00"+m]
				if !ok {
					b.WriteString(" — |")
					continue
				}
				fmt.Fprintf(b, " %s |", mdEscape(clip(rw.get(r), 200)))
			}
			b.WriteString("\n")
		}
		// The judge's notes per model, when present.
		for _, m := range models {
			if r, ok := byCell[sc+"\x00"+m]; ok && r.Analysis != nil && r.Analysis.Notes != "" {
				fmt.Fprintf(b, "\n- %s: %s", m, mdEscape(clip(r.Analysis.Notes, 400)))
			}
		}
		b.WriteString("\n")
	}
}

func beh(r RunRecord, f func(*Behavior) string) string {
	if r.Behavior == nil {
		return "n/a"
	}
	return f(r.Behavior)
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// WriteFindings writes findings.json.
func WriteFindings(dir string, findings []ServiceFinding) error {
	if findings == nil {
		findings = []ServiceFinding{}
	}
	data, err := json.MarshalIndent(findings, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "findings.json"), data, 0o600)
}

func variantLabel(v string) string {
	if v == "" {
		return "base"
	}
	return v
}
