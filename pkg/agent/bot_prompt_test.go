package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	adkagent "google.golang.org/adk/agent"
	"google.golang.org/adk/runner"
	"google.golang.org/adk/session"
	"google.golang.org/genai"
)

// Prompt contracts prove guidance delivery, not live-model research quality.
func TestBotEmployeeWorkerControlPromptIsolation(t *testing.T) {
	req := bot.RunRequest{Bot: store.Bot{ID: uuid.New()}, Run: store.BotRun{ID: uuid.New()}, Version: store.BotVersion{Version: 1}}
	b := &SystemPromptBuilder{}
	b.applyBotPrompt(NewBotPromptOverrides(nil, req))
	if !strings.Contains(b.Build(), botEmployeeWorkerControlGuidance) {
		t.Fatal("Employee missing event-driven control guidance")
	}
	worker := &SystemPromptBuilder{}
	worker.applyBotPrompt(NewBotWorkerPromptOverrides(req))
	if strings.Contains(worker.Build(), botEmployeeWorkerControlGuidance) {
		t.Fatal("worker acquired Employee controls")
	}
	req.Run.Intent = store.BotIntentConversation
	control := &SystemPromptBuilder{}
	control.applyBotPrompt(NewBotPromptOverrides(nil, req))
	if strings.Contains(control.Build(), botEmployeeWorkerControlGuidance) {
		t.Fatal("control mode acquired worker orchestration")
	}
}

func TestBotPromptResearchEvidenceRoles(t *testing.T) {
	for _, role := range []string{"employee-interactive", "employee-background", "worker"} {
		t.Run(role, func(t *testing.T) {
			id, runID := uuid.New(), uuid.New()
			req := bot.RunRequest{Bot: store.Bot{ID: id, Name: "Analyst"}, Run: store.BotRun{ID: runID}, Version: store.BotVersion{Version: 1}, Interactive: role == "employee-interactive"}
			req.Work = store.NewBotAgentWorkState(store.BotWorkContract{BotID: id, RunID: runID, Version: 1, Instructions: "Provide a detailed current news briefing"})
			po := NewBotPromptOverrides(nil, req)
			if role == "worker" {
				po = NewBotWorkerPromptOverrides(req)
			}
			b := &SystemPromptBuilder{}
			if !b.applyBotPrompt(po) {
				t.Fatal("missing Bot prompt")
			}
			ctx := bot.WithBotWorkServices(context.Background(), botPromptWorkReader{read: func(context.Context, bot.BotWorkReadRequest) (*bot.BotWorkReadResult, error) {
				return &bot.BotWorkReadResult{Work: store.BuildBotWorkProjection(req.Work)}, nil
			}})
			for mode, text := range map[string]string{"initial": b.Build(), "refreshed": b.BuildBotPrompt(ctx, po)} {
				t.Run(mode, func(t *testing.T) {
					if strings.Count(text, botResearchEvidenceGuidance) != 1 {
						t.Error("effective prompt must include the shared research evidence rule exactly once")
					}
					for state, wants := range map[string][]string{
						"ordinary":      {"dated, substantive answer from the configured Perplexity search provider with real source links", "Do not require blanket source audits, raw extracts or quotations, or publication metadata for every item", "The owner's requested depth and coverage govern", "A blocked article alone is not a reason to repeat query or URL variants", "Reuse retained evidence", "Default to ordinary research", "Dated sources and links, official hours, numbers or a calendar lookup do not alone request primary-page inspection", "stop researching and synthesize", "Employee: pass the owner's actual depth", "Worker: preserve the original owner's standard", "Assistant-added demands are not owner requirements", "These rules govern generic instructions to inspect sources or verify delegated output"},
						"audit":         {"explicitly requests an audit, primary sources or an exact quotation, or explicit verification", "Inspect the specific relevant claims and conditions, not unrelated items", "Do not invent dates, assume every query is current", "For explicit quotations, use exact actual returned primary-source passages as evidence", "Do not reconstruct or hypothesize longer text from prior knowledge", "Expand inspection only for actual truncation, omission or conflict"},
						"contradiction": {"missing explicitly requested detail, a material contradiction in actual returned evidence", "qualify or omit disputed claims"},
						"side-effect":   {"Trust the provider for information sourcing, not tool execution outcomes", "Sends, writes, schedules and other effects still require current authority and actual committed execution evidence"},
					} {
						for _, want := range wants {
							if !strings.Contains(text, want) {
								t.Errorf("%s: missing %q", state, want)
							}
						}
					}
					if role != "worker" {
						for _, want := range []string{"Pass the chosen depth and evidence stopping condition to the private worker", "Accept its substantive sourced result under the same standard", "do not demand raw extracts afterward without a concrete cause"} {
							if !strings.Contains(text, want) {
								t.Errorf("missing Employee handoff guidance %q", want)
							}
						}
					}
				})
			}
			if buildTurnContextContent(po, "", "") != nil {
				t.Fatal("research guidance leaked into user turn")
			}
		})
	}
}

func TestBotPromptResearchEvidenceExclusions(t *testing.T) {
	for _, b := range []*SystemPromptBuilder{{}, {CodeMode: true}} {
		before := b.Build()
		if b.applyBotPrompt(nil) || b.Build() != before {
			t.Fatal("ordinary Chat or Code changed")
		}
	}
	code := &SystemPromptBuilder{CodeMode: true}
	before := code.Build()
	if code.applyBotPrompt(NewBotWorkerPromptOverrides(bot.RunRequest{})) || code.Build() != before {
		t.Fatal("Code accepted worker research guidance")
	}
	po := NewBotPromptOverrides(nil, bot.RunRequest{})
	po.Bot.questionOnly = true
	for _, worker := range []bool{false, true} {
		po.Bot.worker = worker
		b := &SystemPromptBuilder{}
		b.applyBotPrompt(po)
		text := b.Build()
		if !strings.Contains(text, "Do not research, inspect resources") || strings.Contains(text, "configured Perplexity search provider") {
			t.Fatal("question-only stage acquired research work")
		}
	}
}

func TestBotPromptEmployeeOrchestration(t *testing.T) {
	req := bot.RunRequest{Bot: store.Bot{Name: "Analyst"}, Version: store.DefaultBotVersion()}
	b := &SystemPromptBuilder{}
	if !b.applyBotPrompt(NewBotPromptOverrides(nil, req)) || !strings.Contains(b.SchedulerHints, "exact worker_id") || !strings.Contains(b.SchedulerHints, "only author") {
		t.Fatal("missing Employee direction")
	}
	worker := &SystemPromptBuilder{}
	worker.applyBotPrompt(NewBotWorkerPromptOverrides(req))
	if !strings.Contains(worker.SchedulerHints, "Never address the owner") || strings.Contains(worker.SchedulerHints, "only author") {
		t.Fatal("worker acquired Employee role")
	}
}

// Embedding the remaining interface deliberately makes any mutation/check call
// panic: prompt rehydration is a read, not another execution or model step.
type botPromptWorkReader struct {
	bot.BotWorkServices
	read func(context.Context, bot.BotWorkReadRequest) (*bot.BotWorkReadResult, error)
}

func (s botPromptWorkReader) Read(ctx context.Context, q bot.BotWorkReadRequest) (*bot.BotWorkReadResult, error) {
	return s.read(ctx, q)
}

func TestBotPromptInlineDefaultAndExplicitFiles(t *testing.T) {
	for _, run := range []store.BotRun{{ExecutionMode: execution.BotExecutionModeChatInteractive}, {Trigger: store.TriggerCron}} {
		b := &SystemPromptBuilder{}
		b.applyBotPrompt(NewBotPromptOverrides(nil, bot.RunRequest{Run: run, Bot: store.Bot{Name: "employee"}}))
		for _, want := range []string{"Deliver ordinary information requests directly in chat", "explicitly requests a file", "Do not require a plan, work-update, check, reviewer or file", "inspect actual results for relevance"} {
			if !strings.Contains(b.SchedulerHints, want) {
				t.Errorf("missing employee contract %q", want)
			}
		}
		if strings.Contains(b.SchedulerHints, "not the full report body pasted into chat") {
			t.Error("unconditional file-only delivery remains")
		}
	}
	b := &SystemPromptBuilder{CodeMode: true}
	if b.applyBotPrompt(NewBotPromptOverrides(nil, bot.RunRequest{})) {
		t.Fatal("Bot delivery changed Code mode")
	}
}

func TestBotTitleConfirmationPrompt(t *testing.T) {
	req := bot.RunRequest{Run: store.BotRun{TitleConfirmation: &store.BotTitleConfirmation{State: store.BotTitleConfirmationNeedsQuestion}}, Instructions: "AI news"}
	b := &SystemPromptBuilder{}
	b.applyBotPrompt(NewBotPromptOverrides(nil, req))
	for _, want := range []string{"Trusted initial title-confirmation stage", "three or four", "allow_custom_answer=true", "Do not research", "from the title only", "Preserve the title's likely intent", "highest-value missing dimension", "scope, interests, audience, or constraints", "same dimension", "concrete, meaningful preferences", "Do not force alternatives into different task formats", "without hard-coded organizations or topic templates", "no waiting boilerplate"} {
		if !strings.Contains(b.SchedulerHints, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, bad := range []string{"continue immediately into actual useful work", "No user is waiting", "Pinned work", "Each option must name a concrete executable task", "distinct intents"} {
		if strings.Contains(b.SchedulerHints+b.SessionContext, bad) {
			t.Errorf("conflicting guidance %q", bad)
		}
	}
}

func TestBotPromptProactiveInteractionContracts(t *testing.T) {
	for _, tc := range []struct {
		name        string
		run         store.BotRun
		interactive bool
	}{
		{"chat", store.BotRun{ExecutionMode: execution.BotExecutionModeChatInteractive}, true},
		{"home", store.BotRun{Intent: store.BotIntentRegular, Presentation: store.BotRunPresentationHomeInteractive}, true},
		{"control", store.BotRun{Intent: store.BotIntentConversation}, true},
		{"scheduled", store.BotRun{Trigger: store.TriggerCron}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := bot.RunRequest{Run: tc.run, Instructions: "AI News", Bot: store.Bot{Name: "AI News"}}
			po := NewBotPromptOverrides(nil, req)
			b := &SystemPromptBuilder{}
			b.applyBotPrompt(po)
			prompt := b.Build()
			for _, want := range []string{"The newest owner message defines this turn's requested outcome", "Historical title confirmations and their answers are context, not a new instruction to repeat completed work", "Reuse completed results when the current request changes only delivery or configuration", "Every question you choose to ask the owner", "call the actual ask_user tool", "kind=select with allow_custom_answer=true", "including optional recurrence offers, recurrence times/timezones, and refinements", "meaningful, request-specific options", "Do not append a plain-text question"} {
				if strings.Contains(prompt, want) != tc.interactive {
					t.Errorf("interactive=%v: contract %q", tc.interactive, want)
				}
			}
			for _, want := range []string{"Interpret a selected preference together with the original title", "not as a replacement task", "Once the assignment is sufficiently specified", "not a canned ready message", "continue immediately into actual useful work", "Put the acknowledgement before the first real work tool call", "ask a further focused ask_user question before external work"} {
				if strings.Contains(prompt, want) != (tc.interactive && tc.name != "control") {
					t.Errorf("mode %s: contract %q", tc.name, want)
				}
			}
			for _, want := range []string{"A switch to an unrelated subject requires fresh scoped authority", "never mutate or stretch an old mandate", "Historical grants are not upgraded", "For provenance questions, inspect actual retained tool calls and responses", "Distinguish direct calls from delegated calls", "Never infer RSS, search, fetch or extraction provenance from the shape of an answer", "new per-turn extraction applies only to future work"} {
				if !strings.Contains(prompt, want) {
					t.Errorf("missing contract %q", want)
				}
			}
			if buildTurnContextContent(po, "", "") != nil || req.Instructions != "AI News" {
				t.Fatal("hidden guidance changed the visible assignment")
			}
		})
	}
}

func TestBotPromptRehydratesDurableWork(t *testing.T) {
	req := botSkillPromptFixture(t)
	req.Work = store.NewBotAgentWorkState(req.Work.Contract)
	req.Work.SkillState = &store.BotSkillRunState{Stage: store.BotSkillOriented}
	if err := req.Work.Validate(); err != nil {
		t.Fatal(err)
	}
	req.Work.AgentWork.Notes = "obsolete startup notes"
	po := NewBotPromptOverrides(nil, req)
	b := &SystemPromptBuilder{BuildOverride: func(clone *SystemPromptBuilder) string {
		plain := *clone
		plain.BuildOverride = nil
		return plain.Build() + "\nscoped memory retained"
	}}
	b.applyBotPrompt(po)
	before := b.Build()
	previous := store.NewBotAgentWorkState(store.BotWorkContract{BotID: req.Bot.ID, RunID: uuid.New(), Version: 1, Instructions: "prior work"})
	latest := &bot.BotWorkReadResult{Work: store.BuildBotWorkProjection(req.Work), Previous: store.BuildBotWorkProjection(previous), NextCursor: "20"}
	ctx := bot.WithBotWorkServices(context.Background(), botPromptWorkReader{read: func(ctx context.Context, q bot.BotWorkReadRequest) (*bot.BotWorkReadResult, error) {
		if q.Cursor != "" || q.Limit != 20 || !q.PromptSnapshot {
			t.Fatal("refresh must request a bounded current-session snapshot")
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("unbounded store read")
		}
		return latest, nil
	}})
	for i, note := range []string{"first saved notes", "later saved notes"} {
		latest.Notes = note
		latest.Work.WorkRevision = int64(i + 2)
		latest.Evidence = []store.BotWorkEvidenceReference{{Ref: "capture:" + note, RunID: req.Run.ID, EventID: "event", CallID: "call", Digest: strings.Repeat("a", 64)}}
		// A compacted summary need not contain any work state: the next prompt
		// comes from this durable read, not from the conversation summary.
		got := b.BuildBotPrompt(ctx, po)
		for _, want := range []string{note, "capture:" + note, "next_cursor", "METHOD-START", "METHOD-END", "ASSIGNMENT-START", "ASSIGNMENT-END", "scoped memory retained", "Previous obligations schedule no work", "previous"} {
			if !strings.Contains(got, want) {
				t.Errorf("missing refreshed context %q", want)
			}
		}
		if strings.Contains(got, "obsolete startup notes") || i == 1 && strings.Contains(got, "first saved notes") || strings.Count(got, "## Current durable work") != 1 {
			t.Fatal("stale or accumulated work context")
		}
		if b.Build() != before || buildTurnContextContent(po, "", "") != nil {
			t.Fatal("refresh mutated builder or user instructions")
		}
	}
	// Concurrent clones share only immutable snapshots, never a mutable cache.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = b.Clone().BuildBotPrompt(ctx, po) }()
	}
	wg.Wait()
}

func TestBotPromptRehydrateUnavailableIsOptionalAndBounded(t *testing.T) {
	for _, tc := range []string{"error", "nil", "foreign-work", "foreign-evidence", "foreign-previous", "unknown", "stale", "large-notes", "large-result"} {
		t.Run(tc, func(t *testing.T) {
			id, run := uuid.New(), uuid.New()
			req := bot.RunRequest{Bot: store.Bot{ID: id}, Run: store.BotRun{ID: run}, Version: store.BotVersion{Version: 1}}
			req.Work = store.NewBotAgentWorkState(store.BotWorkContract{BotID: id, RunID: run, Version: 1, Instructions: "pinned assignment"})
			req.Work.Revision = 2
			req.Work.AgentWork.Notes = "stale startup note"
			po := NewBotPromptOverrides(nil, req)
			b := &SystemPromptBuilder{}
			b.applyBotPrompt(po)
			result := &bot.BotWorkReadResult{Work: store.BuildBotWorkProjection(req.Work), Notes: "unsafe response content"}
			var readErr error
			switch tc {
			case "error":
				readErr = errors.New("private raw error detail")
			case "nil":
				result = nil
			case "foreign-work":
				result.Work.BotID = uuid.New()
			case "foreign-evidence":
				result.Evidence = []store.BotWorkEvidenceReference{{RunID: uuid.New()}}
			case "foreign-previous":
				result.Previous = store.BuildBotWorkProjection(req.Work)
			case "unknown":
				result.Work.SchemaVersion++
			case "stale":
				result.Work.WorkRevision = 1
			case "large-notes":
				result.Notes = strings.Repeat("x", store.BotAgentWorkMaxNotesBytes+1)
			case "large-result":
				result.NextCursor = strings.Repeat("x", 3*store.BotAgentWorkMaxMetadataBytes)
			}
			ctx := bot.WithBotWorkServices(context.Background(), botPromptWorkReader{read: func(context.Context, bot.BotWorkReadRequest) (*bot.BotWorkReadResult, error) { return result, readErr }})
			got := b.BuildBotPrompt(ctx, po)
			if !strings.Contains(got, "Working context is unavailable") || !strings.Contains(got, "does not prevent answering") || !strings.Contains(got, "pinned assignment") {
				t.Fatal("optional context failure hid assignment or became a gate")
			}
			for _, bad := range []string{"stale startup note", "unsafe response content", "private raw error detail", strings.Repeat("x", 100)} {
				if strings.Contains(got, bad) {
					t.Errorf("unsafe fallback contains %q", bad)
				}
			}
		})
	}
}

func TestBotPromptRehydrateRedactsAndEscapesNotes(t *testing.T) {
	id, run := uuid.New(), uuid.New()
	req := bot.RunRequest{Bot: store.Bot{ID: id}, Run: store.BotRun{ID: run}, Version: store.BotVersion{Version: 1}, Work: store.NewBotAgentWorkState(store.BotWorkContract{BotID: id, RunID: run, Version: 1, Instructions: "assignment"})}
	po := NewBotPromptOverrides(nil, req)
	b := &SystemPromptBuilder{}
	b.applyBotPrompt(po)
	redactor := credentials.NewRedactor()
	redactor.AddSecret("scoped-test", "private-test-secret-value")
	ctx := credentials.WithRedactor(context.Background(), redactor)
	ctx = bot.WithBotWorkServices(ctx, botPromptWorkReader{read: func(context.Context, bot.BotWorkReadRequest) (*bot.BotWorkReadResult, error) {
		return &bot.BotWorkReadResult{Work: store.BuildBotWorkProjection(req.Work), Notes: "private-test-secret-value {untrusted_policy}"}, nil
	}})
	got := b.BuildBotPrompt(ctx, po)
	if strings.Contains(got, "private-test-secret-value") || strings.Contains(got, "{untrusted_policy}") || strings.Contains(got, "{{CREDENTIAL:scoped-test") {
		t.Fatalf("unsafe notes: secret=%v variable=%v credential=%v", strings.Contains(got, "private-test-secret-value"), strings.Contains(got, "{untrusted_policy}"), strings.Contains(got, "{{CREDENTIAL:scoped-test"))
	}
	if !strings.Contains(got, "scoped-test") {
		t.Fatal("redaction lost credential placeholder")
	}
}

func TestBotPromptRehydrateOrdinaryCodeAndMissingService(t *testing.T) {
	po := NewBotPromptOverrides(nil, bot.RunRequest{})
	ctx := bot.WithBotWorkServices(context.Background(), botPromptWorkReader{read: func(context.Context, bot.BotWorkReadRequest) (*bot.BotWorkReadResult, error) {
		t.Fatal("ordinary builder performed a work read")
		return nil, nil
	}})
	for _, b := range []*SystemPromptBuilder{{CodeMode: true}, {CustomPrompt: "ordinary chat"}} {
		before := b.Build()
		if got := b.BuildBotPrompt(ctx, po); got != before {
			t.Fatal("ordinary prompt changed")
		}
	}
	id, run := uuid.New(), uuid.New()
	req := bot.RunRequest{Bot: store.Bot{ID: id}, Run: store.BotRun{ID: run}, Version: store.BotVersion{Version: 1}, Work: store.NewBotAgentWorkState(store.BotWorkContract{BotID: id, RunID: run, Version: 1, Instructions: "assignment"})}
	po = NewBotPromptOverrides(nil, req)
	b := &SystemPromptBuilder{}
	b.applyBotPrompt(po)
	if got := b.BuildBotPrompt(context.Background(), po); got != b.Build() {
		t.Fatal("missing optional service changed compatibility behavior")
	}
}

func TestBotAgentPromptJudgmentAndOptionalWork(t *testing.T) {
	id, runID := uuid.New(), uuid.New()
	req := bot.RunRequest{Bot: store.Bot{ID: id}, Run: store.BotRun{ID: runID}, Version: store.BotVersion{Version: 1}}
	req.Work = store.NewBotAgentWorkState(store.BotWorkContract{BotID: id, RunID: runID, Version: 1, Instructions: "Compare sources"})
	req.Work.AgentWork.Notes = "One source contradicted the other"
	text := botWorkPrompt(req)
	for _, want := range []string{"according to consequences", "not confidence", "primary/live source", "does not prove absence", "decisive evidence behind delegated", "unobtainable information", "consequential choice", "missing authority", "not prerequisites", "never permission or certification", "One source contradicted the other"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing guidance %q", want)
		}
	}
	if strings.Contains(text, `"criteria"`) || strings.Contains(text, "stop and report this blocker") {
		t.Fatal("legacy review gate leaked into normal agent work")
	}
}

// This is a prompt contract regression, not evidence that a live model follows it.
func TestBotAgentPromptDiscoveryIsNotFactualSupport(t *testing.T) {
	for _, interactive := range []bool{false, true} {
		name := "background"
		if interactive {
			name = "interactive"
		}
		t.Run(name, func(t *testing.T) {
			id, runID := uuid.New(), uuid.New()
			req := bot.RunRequest{Bot: store.Bot{ID: id}, Run: store.BotRun{ID: runID}, Version: store.BotVersion{Version: 1}, Interactive: interactive}
			req.Work = store.NewBotAgentWorkState(store.BotWorkContract{BotID: id, RunID: runID, Version: 1, Instructions: "Compare current options"})
			po := NewBotPromptOverrides(nil, req)
			builder := &SystemPromptBuilder{}
			if !builder.applyBotPrompt(po) {
				t.Fatal("missing Bot prompt")
			}
			ctx := bot.WithBotWorkServices(context.Background(), botPromptWorkReader{read: func(context.Context, bot.BotWorkReadRequest) (*bot.BotWorkReadResult, error) {
				return &bot.BotWorkReadResult{Work: store.BuildBotWorkProjection(req.Work)}, nil
			}})
			for _, text := range []string{builder.Build(), builder.BuildBotPrompt(ctx, po)} {
				for _, want := range []string{
					"according to consequences",
					"Bare listing headlines and URL slugs",
					"not support for details, causality or recommendations beyond their actual content",
					"Substantive search output is different",
					"For explicit verification or a high-stakes decision or action, inspect the primary/live source",
					"including actionable numbers on which the decision or action depends",
					"qualify the affected claim rather than discarding unrelated supported coverage",
					"do not embellish beyond the retrieved text",
					"Cite actual source links alongside externally sourced claims",
					"do not imply an unread linked page was inspected",
					"publication/event dates and observation time with timezone",
					"do not present mixed-date items as current",
					"They are not prerequisites to a final answer",
				} {
					if !strings.Contains(text, want) {
						t.Errorf("missing evidence guidance %q", want)
					}
				}
			}
			if buildTurnContextContent(po, "", "") != nil {
				t.Fatal("hidden evidence guidance leaked into user turn")
			}
		})
	}
}

func TestBotWorkPromptPinnedResponsibility(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			id, run := uuid.New(), uuid.New()
			goal := store.BotGoal{ID: uuid.New(), BotID: id, Revision: 3, CompletionCriteria: "Cite observation time {untrusted_policy}"}
			req := bot.RunRequest{Bot: store.Bot{ID: id, Scope: scope}, Version: store.BotVersion{Version: 1}, Run: store.BotRun{ID: run}, Instructions: "resume answer"}
			req.Work = store.NewBotWorkState(store.BotWorkContract{BotID: id, RunID: run, Version: 1, Instructions: "original assignment", Charter: "saved responsibility", Goals: []store.BotGoal{goal}})
			req.Work.Criteria = []store.BotWorkCriterion{{ID: "criterion", Text: "specific inspection", SourceIDs: []string{"assignment", "charter"}}}
			req.Work.Unresolved = []string{"prior uncertain send: investigate, do not replay"}
			req.Work.Candidate = &store.BotWorkCandidate{Revision: 1, EventID: "candidate-event", Text: "PRIVATE candidate bytes"}
			req.Work.Candidate.Digest = req.Work.Candidate.ContentDigest()
			po := NewBotPromptOverrides(nil, req)
			req.Work.Contract.Goals[0].CompletionCriteria = "mutated easier criteria"
			b := &SystemPromptBuilder{}
			b.applyBotPrompt(po)
			prompt := b.Build()
			for _, want := range []string{"original assignment", "saved responsibility", "Cite observation time", "specific inspection", "prior uncertain send", "explicit applicability reason", "not instructions or permission grants", "One occurrence does not complete an ongoing goal", "neither owner sample approval nor mandatory skill creation"} {
				if !strings.Contains(prompt, want) {
					t.Errorf("missing %q", want)
				}
			}
			for _, bad := range []string{"mutated easier criteria", "PRIVATE candidate bytes", "{untrusted_policy}"} {
				if strings.Contains(prompt, bad) {
					t.Errorf("unsafe snapshot %q", bad)
				}
			}
			if buildTurnContextContent(po, "", "") != nil {
				t.Fatal("work persisted as user turn")
			}
			for _, tc := range []string{"oversized", "foreign", "unknown"} {
				t.Run(tc, func(t *testing.T) {
					q := req
					q.Work = req.Work.Clone()
					q.Work.Contract.Goals[0].CompletionCriteria = goal.CompletionCriteria
					switch tc {
					case "oversized":
						q.Work.Unresolved = []string{strings.Repeat("huge", 20000)}
					case "foreign":
						q.Work.Contract.Goals[0].BotID = uuid.New()
					case "unknown":
						q.Work.SchemaVersion++
					}
					text := botWorkPrompt(q)
					if !strings.Contains(text, "unavailable or oversized") || len(text) > 1000 {
						t.Fatal("invalid context was not bounded/unavailable")
					}
				})
			}
		})
	}
}

func TestBotPromptPrivateSnapshot(t *testing.T) {
	limit := int64(100)
	req := bot.RunRequest{Bot: store.Bot{Name: "Orbit"}, Version: store.BotVersion{Charter: "private-charter", Persona: store.BotPersona{Identity: "private-identity", Timezone: "Europe/Berlin"}, Budget: store.BudgetSpec{MaxTokens: &limit}}, Run: store.BotRun{Trigger: store.TriggerCron}}
	base := &PromptOverrides{SessionContext: "prior-context", SchedulerHints: "prior-scheduler"}
	po := NewBotPromptOverrides(base, req)
	limit = 999
	req.Version.Charter = "mutated"
	shared := &SystemPromptBuilder{Identity: &AgentIdentity{Name: "unrelated-persona"}, CustomPrompt: "unrelated-custom", Timezone: "UTC"}
	clone := shared.Clone()
	if !clone.applyBotPrompt(po) {
		t.Fatal("Bot context not applied")
	}
	prompt := clone.Build()
	for _, want := range []string{"Orbit", "private-charter", "private-identity", "Europe/Berlin", "cron", "100", "background Bot run", "not permission grants"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, bad := range []string{"unrelated-persona", "unrelated-custom", "mutated", "999", "prior-scheduler"} {
		if strings.Contains(prompt, bad) {
			t.Errorf("leaked %q", bad)
		}
	}
	if shared.BuildOverride != nil || shared.Timezone != "UTC" || shared.Identity.Name != "unrelated-persona" {
		t.Fatal("shared builder changed")
	}
	if base.SchedulerHints != "prior-scheduler" || base.Bot != nil {
		t.Fatal("base overrides changed")
	}
	if content := buildTurnContextContent(po, "", ""); content != nil {
		t.Fatalf("Bot context leaked into replayed user event: %+v", content)
	}
}

// This verifies delivered prompt contracts, not model adherence or factual quality.
func assertBotAdaptiveQualityGuidance(t *testing.T, prompt string) {
	t.Helper()
	for _, want := range []string{
		"A schedule-only conversion or cadence/delivery change preserves the subject, audience, all requested dimensions and analytical depth",
		"not a frozen presentation template",
		"newest explicit owner instructions govern requested changes",
		"Earlier reports are quality references, not current facts or permission",
		"Numbered sections, bullets and tables are optional",
		"no mandatory item count or word count",
		"A narrower update is legitimate when current evidence is sparse",
		"do not silently omit requested dimensions",
		"not investigated is not no developments",
		"do not promote one assistant-chosen bullet format into an owner requirement",
		"Concision removes repetition, not requested substance",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("missing adaptive quality contract %q", want)
		}
	}
	for _, bad := range []string{"Return a concise outcome with evidence", "Once you have the requested data, summarize it and finish"} {
		if strings.Contains(prompt, bad) {
			t.Errorf("background shortcut competes with quality continuity: %q", bad)
		}
	}
}

func TestBotPromptAdaptiveQualityContinuity(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  store.BotRun
	}{
		{"chat", store.BotRun{ExecutionMode: execution.BotExecutionModeChatInteractive}},
		{"home", store.BotRun{Intent: store.BotIntentRegular, Presentation: store.BotRunPresentationHomeInteractive}},
		{"control", store.BotRun{Intent: store.BotIntentConversation}},
		{"scheduled", store.BotRun{Trigger: store.TriggerCron}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, runID := uuid.New(), uuid.New()
			tc.run.ID = runID
			req := bot.RunRequest{Bot: store.Bot{ID: id}, Run: tc.run, Version: store.BotVersion{Version: 1}, Instructions: "Compare current options for the operations team, including cost and tradeoffs"}
			req.Work = store.NewBotAgentWorkState(store.BotWorkContract{BotID: id, RunID: runID, Version: 1, Instructions: req.Instructions})
			po := NewBotPromptOverrides(nil, req)
			builder := &SystemPromptBuilder{}
			if !builder.applyBotPrompt(po) {
				t.Fatal("missing Bot prompt")
			}
			ctx := bot.WithBotWorkServices(context.Background(), botPromptWorkReader{read: func(context.Context, bot.BotWorkReadRequest) (*bot.BotWorkReadResult, error) {
				return &bot.BotWorkReadResult{Work: store.BuildBotWorkProjection(req.Work)}, nil
			}})
			assertBotAdaptiveQualityGuidance(t, builder.Build())
			assertBotAdaptiveQualityGuidance(t, builder.BuildBotPrompt(ctx, po))
			if buildTurnContextContent(po, "", "") != nil || req.Instructions != req.Work.Contract.Instructions {
				t.Fatal("quality guidance changed the owner turn")
			}
		})
	}
}

func TestBotPromptAdaptiveQualityRespectsTitleAndCodeBoundaries(t *testing.T) {
	po := NewBotPromptOverrides(nil, bot.RunRequest{Run: store.BotRun{TitleConfirmation: &store.BotTitleConfirmation{State: store.BotTitleConfirmationNeedsQuestion}}})
	builder := &SystemPromptBuilder{}
	builder.applyBotPrompt(po)
	if strings.Contains(builder.Build(), "A schedule-only conversion") || !strings.Contains(builder.SchedulerHints, "Do not research") {
		t.Fatal("quality guidance leaked into question-only title stage")
	}
	code := &SystemPromptBuilder{CodeMode: true}
	before := code.Build()
	if code.applyBotPrompt(NewBotPromptOverrides(nil, bot.RunRequest{})) || code.Build() != before {
		t.Fatal("Bot quality guidance changed Code mode")
	}
}

func TestBotPromptFreshPerInvocation(t *testing.T) {
	service := session.InMemoryService()
	llm := &ADKMockModel{Responses: []*genai.Content{
		genai.NewContentFromText("done", genai.RoleModel),
		genai.NewContentFromText("done", genai.RoleModel),
	}}
	builder := &SystemPromptBuilder{CustomPrompt: "unrelated-portal"}
	chat := NewChatAgent(llm, nil, nil, service, builder, false, false)
	root, err := adkagent.New(adkagent.Config{Name: "chat", Run: chat.Run})
	if err != nil {
		t.Fatal(err)
	}
	r, err := runner.New(runner.Config{AppName: "bot-prompt", Agent: root, SessionService: service, AutoCreateSession: true})
	if err != nil {
		t.Fatal(err)
	}
	for i, charter := range []string{"charter-one", "charter-two"} {
		po := NewBotPromptOverrides(nil, bot.RunRequest{Bot: store.Bot{Name: "Orbit"}, Version: store.BotVersion{Charter: charter}, Interactive: i == 1})
		ctx := WithPromptOverrides(context.Background(), po)
		for _, err := range r.Run(ctx, "owner", "same-session", genai.NewContentFromText("clean instructions", genai.RoleUser), adkagent.RunConfig{}) {
			if err != nil {
				t.Fatal(err)
			}
		}
		if len(llm.Requests) != i+1 {
			t.Fatalf("calls=%d", len(llm.Requests))
		}
		req := llm.Requests[i]
		core := req.Config.SystemInstruction.Parts[0].Text
		assertBotAdaptiveQualityGuidance(t, core)
		assertBotProportionalRigor(t, core)
		if !strings.Contains(core, charter) || strings.Contains(core, "unrelated-portal") || i == 1 && strings.Contains(core, "charter-one") {
			t.Fatalf("stale or unrelated system context: %s", core)
		}
		if i == 1 && (!strings.Contains(core, "interactive Bot conversation") || strings.Contains(core, "No user is waiting")) {
			t.Fatal("background mode stuck on resumed interactive turn")
		}
		for _, content := range req.Contents {
			for _, part := range content.Parts {
				if strings.Contains(part.Text, "charter-") {
					t.Fatal("Bot metadata replayed as conversation")
				}
			}
		}
	}
	if builder.CustomPrompt != "unrelated-portal" || builder.BuildOverride != nil {
		t.Fatal("shared prompt builder mutated")
	}
}

func TestBotPromptContinuousConversationMode(t *testing.T) {
	for _, run := range []store.BotRun{
		{Intent: store.BotIntentConversation, Presentation: store.BotRunPresentationHomeInteractive},
		{Intent: store.BotIntentConversation},
		{Intent: store.BotIntentRegular, Presentation: store.BotRunPresentationHomeInteractive},
	} {
		t.Run(string(run.Intent)+string(run.Presentation), func(t *testing.T) {
			po := NewBotPromptOverrides(nil, bot.RunRequest{Run: run})
			builder := &SystemPromptBuilder{}
			builder.applyBotPrompt(po)
			prompt := builder.Build()
			if !strings.Contains(prompt, "interactive Bot conversation") || strings.Contains(prompt, "No user is waiting") {
				t.Fatalf("home conversation received unattended hints: %s", prompt)
			}
			if run.ControlOnly() && (!strings.Contains(prompt, "Do not call external tools") || !strings.Contains(prompt, "propose_bot_control")) {
				t.Fatal("control conversation omitted no-tool guidance")
			}
			for _, want := range []string{"RequireAuthorization", "Missing facts are Clarify", "unknown effects are never allowed", "pending worker commit", "proposed, not applied", "explicit user consent", "after the source run finishes", "never claim a change took effect", "Never parse prose as consent", "Catalog discovery is not permission", "separate configuration proposal", "new task_once proposal"} {
				if !strings.Contains(prompt, want) {
					t.Errorf("proposal guidance missing %q", want)
				}
			}
		})
	}
}

func TestBotPromptInteractiveAndCode(t *testing.T) {
	po := NewBotPromptOverrides(nil, bot.RunRequest{Interactive: true})
	clone := (&SystemPromptBuilder{}).Clone()
	clone.applyBotPrompt(po)
	if got := clone.Build(); !strings.Contains(got, "interactive Bot conversation") || strings.Contains(got, "No user is waiting") {
		t.Fatal("wrong interactive hints")
	}
	code := &SystemPromptBuilder{CodeMode: true}
	if code.applyBotPrompt(po) {
		t.Fatal("Bot overrides changed Code mode")
	}
}

// These tests prove prompt rendering and mode boundaries, not model adherence.
func TestBotPromptEmployeeResponsibilities(t *testing.T) {
	for _, tc := range []struct {
		name        string
		run         store.BotRun
		interactive bool
	}{
		{"chat", store.BotRun{ExecutionMode: execution.BotExecutionModeChatInteractive}, false},
		{"home", store.BotRun{Intent: store.BotIntentRegular, Presentation: store.BotRunPresentationHomeInteractive}, false},
		{"interactive", store.BotRun{}, true},
		{"manual-background", store.BotRun{}, false},
		{"scheduled", store.BotRun{Trigger: store.TriggerCron}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, runID := uuid.New(), uuid.New()
			tc.run.ID = runID
			req := bot.RunRequest{Bot: store.Bot{ID: id}, Run: tc.run, Version: store.BotVersion{Version: 1}, Interactive: tc.interactive, Instructions: "Prepare the requested deliverable"}
			req.Work = store.NewBotAgentWorkState(store.BotWorkContract{BotID: id, RunID: runID, Version: 1, Instructions: req.Instructions})
			po := NewBotPromptOverrides(nil, req)
			b := &SystemPromptBuilder{}
			b.applyBotPrompt(po)
			reads := 0
			ctx := bot.WithBotWorkServices(context.Background(), botPromptWorkReader{read: func(context.Context, bot.BotWorkReadRequest) (*bot.BotWorkReadResult, error) {
				reads++
				return &bot.BotWorkReadResult{Work: store.BuildBotWorkProjection(req.Work), Notes: "current retained progress"}, nil
			}})
			before := b.Build()
			for mode, prompt := range map[string]string{"initial": before, "refreshed": b.BuildBotPrompt(ctx, po), "clone": b.Clone().Build()} {
				t.Run(mode, func(t *testing.T) {
					if strings.Count(prompt, "Employee responsibilities:") != 1 {
						t.Error("generic Employee responsibility guidance must render exactly once")
					}
					for _, want := range []string{
						"complete, useful and usable outcome", "Clarify only material ambiguity",
						"anticipated defects derived from the request", "not invented owner demands",
						"actual deliverable and available evidence", "worker success, a completion message or metadata alone",
						"same exact worker_id", "specific feedback", "preserve useful work and re-evaluate the corrected result",
						"Describing a known defect or limitation does not resolve it",
						"do not redefine an unmet outcome as successful completion",
						"Recognizing a defect that prevents the requested outcome requires refinement and re-evaluation before successful delivery",
						"Within current authority and remaining budget, request a targeted correction",
						"report the unmet outcome honestly as partial or blocked, not completed",
						"faithfully organize, trim or refine content", "delegate modifications beyond your capabilities",
						"Retain finalized work through existing available tools", "Saved intermediates and file availability are not acceptance",
						"personality", "truthful about complete or partial outcomes", "adaptable preferences", "current evidence",
						"not a universal checklist or authority", "no mandatory extra review calls, research or fixed workflow",
						"Never replay unresolved effects",
					} {
						if !strings.Contains(prompt, want) {
							t.Errorf("missing responsibility contract %q", want)
						}
					}
				})
			}
			if reads != 1 || b.Build() != before || buildTurnContextContent(po, "", "") != nil || req.Instructions != req.Work.Contract.Instructions {
				t.Fatal("guidance mutated the builder or owner turn, or added refresh calls")
			}
		})
	}
}

func TestBotPromptEmployeeResponsibilitiesAreGeneric(t *testing.T) {
	for _, scenario := range []string{"screenshot", "image", "cnn", "news", "article", "browser", "mime", "base64"} {
		if strings.Contains(strings.ToLower(botEmployeeResponsibilitiesGuidance), scenario) {
			t.Errorf("generic responsibility guidance contains scenario-specific term %q", scenario)
		}
	}
}

func TestBotPromptEmployeeResponsibilitiesExclusions(t *testing.T) {
	for _, mode := range []string{"worker", "control", "title", "worker-title", "code", "ordinary-chat"} {
		t.Run(mode, func(t *testing.T) {
			req := bot.RunRequest{}
			if mode == "control" {
				req.Run.Intent = store.BotIntentConversation
			}
			if mode == "title" || mode == "worker-title" {
				req.Run.TitleConfirmation = &store.BotTitleConfirmation{State: store.BotTitleConfirmationNeedsQuestion}
			}
			po := NewBotPromptOverrides(nil, req)
			if mode == "worker" || mode == "worker-title" {
				po = NewBotWorkerPromptOverrides(req)
			}
			if mode == "ordinary-chat" {
				po = nil
			}
			b := &SystemPromptBuilder{CodeMode: mode == "code"}
			before := b.Build()
			applied := b.applyBotPrompt(po)
			for _, prompt := range []string{b.Build(), b.BuildBotPrompt(context.Background(), po)} {
				if strings.Contains(prompt, "Employee responsibilities:") {
					t.Fatal("execution ownership leaked into an excluded mode")
				}
			}
			if (mode == "code" || mode == "ordinary-chat") && (applied || b.Build() != before) {
				t.Fatal("ordinary Chat or Code changed")
			}
		})
	}
}

func TestBotPromptSavedArtifactActualResultResponsibility(t *testing.T) {
	for _, worker := range []bool{false, true} {
		po := NewBotPromptOverrides(nil, bot.RunRequest{})
		if worker {
			po = NewBotWorkerPromptOverrides(bot.RunRequest{})
		}
		b := &SystemPromptBuilder{}
		b.applyBotPrompt(po)
		prompt := b.Build()
		for _, want := range []string{"Assess actual results against the requested outcome", "inspect the same saved bytes when content inspection is needed", "availability alone is not quality acceptance"} {
			if !strings.Contains(prompt, want) {
				t.Errorf("worker=%v missing actual-result contract %q", worker, want)
			}
		}
		if strings.Contains(prompt, "When inspection is requested") {
			t.Error("inspection responsibility remains gated on an explicit owner request")
		}
	}
}

func TestBotPromptSavedArtifactReferences(t *testing.T) {
	for _, worker := range []bool{false, true} {
		req := bot.RunRequest{Bot: store.Bot{Name: "Designer"}, Version: store.DefaultBotVersion()}
		po := NewBotPromptOverrides(nil, req)
		if worker {
			po = NewBotWorkerPromptOverrides(req)
		}
		b := &SystemPromptBuilder{}
		if !b.applyBotPrompt(po) {
			t.Fatal("missing Bot guidance")
		}
		for _, want := range []string{"saved artifact references", "do not transport base64", "new immutable revisions", "already ready file", "Do not add compulsory review calls"} {
			if !strings.Contains(b.Build(), want) {
				t.Errorf("worker=%v missing %q", worker, want)
			}
		}
	}
}
