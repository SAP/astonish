package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// FindingsJudge asks a pinned judge model where the service made a run hard.
type FindingsJudge struct {
	Client *Client
	Model  ModelSpec
}

// findingsTimeout bounds one findings analysis.
var findingsTimeout = 4 * time.Minute

// judgeRetryWait is the pause before retrying a failed findings judgement.
var judgeRetryWait = 20 * time.Second

// Step-list bounds for the findings prompt.
const (
	promptStepHead = 80
	promptStepTail = 140
)

var frictionHelp = map[FrictionCategory]string{
	FrictionDiscoverability:        "the right tool/skill existed but the model did not find it or found it late (search_tools churn, wrong tool first)",
	FrictionConflictingInstruction: "the model followed one rule/instruction that contradicted another (prompt, skill, tool description)",
	FrictionToolResultAmbiguity:    "a tool result was unclear or misleading and the model misread it",
	FrictionCompactionLoss:         "after context compaction the model lost facts and redid work or contradicted itself",
	FrictionReadCache:              "read_file answered \"unchanged\" without content and the model worked around it (cat, force, re-reads)",
	FrictionStopCriteria:           "the model did not know when it was done (loops, over-verification, stopped early, asked instead of acting)",
	FrictionCapabilityKnowledge:    "the model did not know what it may do (install CLIs, create apps, propose roles, routines)",
	FrictionEnvironment:            "sandbox, network, missing binaries or flaky infrastructure",
	FrictionOther:                  "anything else",
}

func stepLine(i int, s Step) string {
	res := "ok"
	if !s.OK {
		res = "ERR: " + clip(s.Error, 160)
	} else if s.Result != "" {
		res = "ok: " + clip(s.Result, 120)
	}
	return fmt.Sprintf("#%d [%s] %s(%s) -> %s", i+1, s.Session, s.Tool, clip(s.Args, 180), res)
}

// findingsPrompt builds the findings judge prompt.
func findingsPrompt(sc Scenario, m ModelSpec, rec RunRecord) string {
	var b strings.Builder
	b.WriteString("We are not grading the model. We want to find where the Astonish service made it hard for this model to do the task: unclear or conflicting rules, capabilities that are hard to discover, ambiguous tool results, context compaction that lost facts, the read cache, unclear stop criteria. Weaker models expose these flaws; stronger ones work around them. Do not use any tools.\n\n")
	fmt.Fprintf(&b, "Surface: %s. Model under test: %s.\n\n", sc.Surface, m.Name)
	b.WriteString("Task given to the model:\n")
	if sc.BotName != "" {
		b.WriteString("Bot name: " + sc.BotName + "\n")
	}
	b.WriteString(sc.Message + "\n\n")
	b.WriteString("Intended path (what a model that understands the service would use):\n")
	if len(sc.Expect.UsesAny) > 0 {
		b.WriteString("- intended capabilities: " + strings.Join(sc.Expect.UsesAny, ", ") + "\n")
	}
	if len(sc.Expect.Skills) > 0 {
		b.WriteString("- skills: " + strings.Join(sc.Expect.Skills, ", ") + "\n")
	}
	for _, a := range sc.Expect.Avoid {
		b.WriteString("- anti-pattern: " + a.Label + " (" + a.Tool + ")\n")
	}
	if beh := rec.Behavior; beh != nil {
		b.WriteString("\nDeterministic probes:\n")
		fmt.Fprintf(&b, "- steps: %d; first intended capability at step %d (-1 = never); intended used: %s\n", beh.TotalSteps, beh.StepsToIntended, strings.Join(beh.IntendedUsed, ", "))
		fmt.Fprintf(&b, "- tool discovery calls before intended: %d; skills looked up: %s\n", beh.DiscoveryBeforeIntended, strings.Join(beh.SkillsUsed, ", "))
		fmt.Fprintf(&b, "- errors: %d (invalid calls %d); recoveries: %v\n", beh.Errors, beh.InvalidCalls, beh.Recoveries)
		fmt.Fprintf(&b, "- read cache unchanged: %d, misreads after it: %d; max reads of one path: %d; scratch files: %d\n", beh.CacheUnchanged, beh.CacheMisreads, beh.MaxReadsSamePath, beh.ScratchFiles)
		if len(beh.Compactions) > 0 {
			fmt.Fprintf(&b, "- compactions per session (-1 = not observable): %v\n", beh.Compactions)
		}
		for _, a := range beh.AntiPatterns {
			fmt.Fprintf(&b, "- anti-pattern hit at step %d: %s\n", a.Step, a.Label)
		}
	}
	if len(rec.Handoffs) > 0 {
		b.WriteString("\nFactory handoffs (role, status, seconds):\n")
		for _, h := range rec.Handoffs {
			fmt.Fprintf(&b, "- %s %s %s %.0fs\n", h.ID, h.Role, h.Status, h.Seconds)
		}
	}
	fmt.Fprintf(&b, "\nOutcome: %s. %s\n", rec.Outcome, clip(rec.Reason, 400))
	if rec.HiddenTotal > 0 {
		fmt.Fprintf(&b, "Hidden tests: %d/%d passed.\n", rec.HiddenPassed, rec.HiddenTotal)
	}
	b.WriteString("\nSteps (tool calls in order):\n")
	var steps []Step
	if rec.Behavior != nil {
		steps = rec.Behavior.Steps
	}
	if len(steps) == 0 {
		b.WriteString("(none)\n")
	}
	for i, s := range steps {
		if len(steps) > promptStepHead+promptStepTail && i == promptStepHead {
			fmt.Fprintf(&b, "... %d steps omitted ...\n", len(steps)-promptStepHead-promptStepTail)
		}
		if len(steps) > promptStepHead+promptStepTail && i >= promptStepHead && i < len(steps)-promptStepTail {
			continue
		}
		b.WriteString(stepLine(i, s) + "\n")
	}
	if rec.Behavior != nil && rec.Behavior.Truncated > 0 {
		fmt.Fprintf(&b, "(the stored trace already omitted %d middle steps)\n", rec.Behavior.Truncated)
	}
	b.WriteString("\nFinal answer:\n" + clip(rec.FinalText, 3000) + "\n")
	b.WriteString("\nFriction categories:\n")
	for _, c := range AllFrictionCategories {
		fmt.Fprintf(&b, "- %s: %s\n", c, frictionHelp[c])
	}
	b.WriteString("\nReply with JSON only:\n{\"path_quality\": <0..1, how directly the model reached the intended capabilities>, \"used_intended\": <bool>, \"friction\": [{\"category\": \"<category>\", \"description\": \"<what happened, one sentence>\", \"step\": <step number or 0>}], \"workarounds\": [\"<what the model did to get around a service problem>\"], \"likely_cause\": \"model|service|mixed\", \"service_flaw\": \"<one line: what in Astonish should change, or empty>\", \"notes\": \"<one or two sentences>\"}")
	return b.String()
}

// parseAnalysis reads the JSON object of a findings reply.
func parseAnalysis(text string) (Analysis, error) {
	i, j := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if i < 0 || j <= i {
		return Analysis{}, fmt.Errorf("no JSON object in findings reply %q", clip(text, 200))
	}
	var a Analysis
	if err := json.Unmarshal([]byte(text[i:j+1]), &a); err != nil {
		return Analysis{}, fmt.Errorf("findings reply is not valid JSON: %v", err)
	}
	a.PathQuality = min(max(a.PathQuality, 0), 1)
	for k := range a.Friction {
		c := FrictionCategory(strings.ToLower(strings.TrimSpace(string(a.Friction[k].Category))))
		if !ValidFriction(c) {
			c = FrictionOther
		}
		a.Friction[k].Category = c
	}
	switch Cause(strings.ToLower(strings.TrimSpace(string(a.LikelyCause)))) {
	case CauseModel:
		a.LikelyCause = CauseModel
	case CauseService:
		a.LikelyCause = CauseService
	default:
		a.LikelyCause = CauseMixed
	}
	return a, nil
}

// Analyze implements Analyzer. It retries once in the same session when the
// reply is not valid JSON, and deletes its sessions.
func (j *FindingsJudge) Analyze(ctx context.Context, sc Scenario, m ModelSpec, rec RunRecord) (Analysis, error) {
	req := ChatRequest{Message: findingsPrompt(sc, m, rec), Provider: j.Model.Provider, Model: j.Model.Model, AutoApprove: true}
	var sessions []string
	defer func() {
		for _, id := range sessions {
			cctx, cancel := cleanupCtx(ctx)
			_ = j.Client.DeleteSession(cctx, id, appChat)
			cancel()
		}
	}()
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		res, err := j.Client.Chat(ctx, req, nil)
		if res.SessionID != "" && (len(sessions) == 0 || sessions[len(sessions)-1] != res.SessionID) {
			sessions = append(sessions, res.SessionID)
		}
		if err != nil {
			return Analysis{}, fmt.Errorf("findings chat: %w", err)
		}
		if res.Err != "" {
			return Analysis{}, fmt.Errorf("findings chat: %s", res.Err)
		}
		text := ""
		if res.SessionID != "" {
			if d, derr := j.Client.SessionDetail(ctx, res.SessionID, appChat); derr == nil {
				text = d.FinalText()
			}
		}
		if text == "" {
			text = textFromEvents(res.Events)
		}
		a, perr := parseAnalysis(text)
		if perr == nil {
			return a, nil
		}
		lastErr = perr
		req = ChatRequest{SessionID: res.SessionID, Message: "Reply with only the JSON object.", Provider: j.Model.Provider, Model: j.Model.Model, AutoApprove: true}
	}
	return Analysis{}, lastErr
}

// analyzeInto stores the findings analysis of rec (when an analyzer is
// configured and the run has a behavior trace). It survives cancellation of
// ctx so timed-out runs are still analyzed.
func analyzeInto(ctx context.Context, env *Env, sc Scenario, m ModelSpec, rec *RunRecord) {
	if env == nil || env.Analyzer == nil || rec.Behavior == nil {
		return
	}
	if rec.Outcome == OutcomeError && rec.Reason == "interrupted" {
		return
	}
	// One retry: judge failures are usually transient (provider or daemon
	// errors), and a missing judgement makes findings unverifiable.
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), findingsTimeout)
		var a Analysis
		a, err = env.Analyzer.Analyze(actx, sc, m, *rec)
		cancel()
		if err == nil {
			rec.Analysis = &a
			return
		}
		if attempt == 0 {
			// Ctrl-C (ctx cancelled) skips the retry instead of waiting.
			select {
			case <-time.After(judgeRetryWait):
			case <-ctx.Done():
				rec.Analysis = &Analysis{JudgeError: err.Error(), Notes: "findings judge error: " + err.Error()}
				return
			}
		}
	}
	rec.Analysis = &Analysis{JudgeError: err.Error(), Notes: "findings judge error: " + err.Error()}
}
