package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// Learning is synchronous for explicit Poll and isolated in one joined auxiliary
// slot for a started worker. Durable extraction journals are the source of truth.
type botKnowledgeModel struct {
	llm    model.LLM
	before func(context.Context) error
}
type botKnowledgeUsageStore struct {
	store.BotKnowledgeExtractionStore
	persist func(context.Context) error
	lease   *store.BotKnowledgeExtractionLease
}

func (s botKnowledgeUsageStore) PrepareBotKnowledgeExtraction(c context.Context, l store.BotKnowledgeExtractionLease, revision int64, i store.BotKnowledgeExtractionInput) (*store.BotKnowledgeExtraction, error) {
	p, ok := s.BotKnowledgeExtractionStore.(store.BotKnowledgeExtractionPreparationStore)
	if !ok {
		return nil, store.ErrBotUnsupported
	}
	return p.PrepareBotKnowledgeExtraction(c, l, revision, i)
}

func (s botKnowledgeUsageStore) BeginBotKnowledgeExtraction(c context.Context, l store.BotKnowledgeExtractionLease, revision int64) (*store.BotKnowledgeExtraction, bool, error) {
	r, started, err := s.BotKnowledgeExtractionStore.BeginBotKnowledgeExtraction(c, l, revision)
	if err == nil && started && s.lease != nil {
		*s.lease = l
	}
	return r, started, err
}

func (s botKnowledgeUsageStore) TransitionBotKnowledgeExtraction(c context.Context, q store.BotKnowledgeExtractionTransition) (*store.BotKnowledgeExtraction, error) {
	if q.From == store.BotKnowledgeExtractionExtracting {
		if err := s.persist(c); err != nil {
			return nil, err
		}
	}
	return s.BotKnowledgeExtractionStore.TransitionBotKnowledgeExtraction(c, q)
}

func (m botKnowledgeModel) GenerateKnowledgeExtraction(c context.Context, q bot.KnowledgeExtractionModelRequest) (bot.KnowledgeExtractionModelResponse, error) {
	var out bot.KnowledgeExtractionModelResponse
	if m.before != nil {
		if err := m.before(c); err != nil {
			return out, err
		}
	}
	request := &model.LLMRequest{Contents: []*genai.Content{genai.NewContentFromText(q.InputJSON, "user")}, Config: &genai.GenerateContentConfig{SystemInstruction: genai.NewContentFromText(q.SystemInstruction, "system"), ResponseMIMEType: "application/json", MaxOutputTokens: int32(q.MaxOutputTokens)}}
	complete := false
	for r, e := range m.llm.GenerateContent(c, request, false) {
		// Preserve billed usage even when the provider returns an error with it.
		if r != nil && r.UsageMetadata != nil {
			input, output := bot.ModelUsageTokens(r.UsageMetadata)
			out.Usage.InputTokens = max(out.Usage.InputTokens, input)
			out.Usage.OutputTokens = max(out.Usage.OutputTokens, output)
		}
		if e != nil {
			return out, e
		}
		if r == nil {
			continue
		}
		if r.Interrupted || r.ErrorCode != "" || r.ErrorMessage != "" {
			return out, store.ErrBotConflict
		}
		if r.Content == nil {
			continue
		}
		if !r.Partial {
			out.JSON = ""
			complete = true
		}
		for _, p := range r.Content.Parts {
			if p == nil {
				continue
			}
			if p.FunctionCall != nil || p.FunctionResponse != nil {
				return out, store.ErrBotForbidden
			}
			if !p.Thought {
				out.JSON += p.Text
			}
		}
		if len(out.JSON) > store.BotKnowledgeExtractionMaxOutputBytes {
			return out, store.ErrBotInvalid
		}
	}
	if e := c.Err(); e != nil {
		return out, e
	}
	if !complete {
		return out, store.ErrBotConflict
	}
	return out, nil
}

func (w *BotWorker) knowledgeCommitContext(c context.Context, repo store.BotStore, ss store.SessionStore) context.Context {
	backend, _ := w.config.Sandbox.(launcher.BotKnowledgeHomePublisher)
	workspace := &launcher.BotKnowledgeWorkspace{Backend: backend, Bots: repo}
	var expected store.BotKnowledgeExtractionInput
	var sourceRedactor *credentials.Redactor
	var safetyUnavailable bool
	var credentialSource bool
	c = entstore.WithBotKnowledgeSourceVerifier(c, func(_ context.Context, i store.BotKnowledgeExtractionInput) error {
		check := i.Clone()
		check.Source = store.BotKnowledgeExtractionSource{}
		check.Outcome.Status = ""
		check.Outcome.Answer = ""
		if !reflect.DeepEqual(check, expected) {
			return fmt.Errorf("knowledge source mismatch check=%s expected=%s: %w", store.BotKnowledgeDigest(check), store.BotKnowledgeDigest(expected), store.ErrBotConflict)
		}
		return nil
	})
	c = entstore.WithBotKnowledgeInputSanitizer(c, func(live context.Context, input store.BotKnowledgeExtractionInput) (store.BotKnowledgeExtractionInput, string, error) {
		r := sourceRedactor
		if r == nil && !safetyUnavailable {
			r = credentials.RedactorFromContext(live)
		}
		if r == nil {
			// Keep the canonical source receipt without retaining unredacted text.
			input.Complete = false
			input.OwnerMessage = ""
			input.Conversation = ""
			input.PriorFiles = nil
			input.Outcome.Answer = ""
			input.Outcome.Tools = nil
			input.Outcome.Review = ""
			return input, "safety_unavailable", nil
		}
		unsafe, inspectable := knowledgeRedactionDetected(r, input)
		reason := ""
		if !inspectable {
			input.Complete = false
			input.OwnerMessage = ""
			input.Conversation = ""
			input.PriorFiles = nil
			input.Outcome.Answer = ""
			input.Outcome.Failure = ""
			input.Outcome.Review = ""
			input.Outcome.Tools = nil
			reason = "source_uninspectable"
		} else if credentialSource || unsafe {
			// Do not retain a redacted serialization as if it were the canonical
			// source: it would no longer match source provenance/digests. A held
			// journal carries only its immutable source tuple and no evidence bytes.
			input.Complete = false
			input.OwnerMessage = ""
			input.Conversation = ""
			input.PriorFiles = nil
			input.Outcome.Answer = ""
			input.Outcome.Failure = ""
			input.Outcome.Review = ""
			input.Outcome.Tools = nil
			reason = "credential_source"
		}
		var conversation struct {
			Current json.RawMessage `json:"current"`
		}
		if e := json.Unmarshal([]byte(input.Conversation), &conversation); e != nil && input.Conversation != "" {
			return input, "", e
		}
		essential, e := json.Marshal(struct {
			Owner   string
			Current json.RawMessage
			Outcome store.BotKnowledgeOutcome
		}{input.OwnerMessage, conversation.Current, input.Outcome})
		if e != nil {
			return input, "", e
		}
		if len(essential) > knowledgeCurrentBytes {
			input.Complete = false
		}
		if !input.Complete && reason == "" {
			reason = "incomplete_source"
		}
		bounded, e := json.Marshal(input)
		if e != nil {
			return input, "", e
		}
		if len(bounded) > store.BotKnowledgeExtractionMaxInputBytes-4096 {
			input.Complete = false
			input.Conversation = ""
			input.PriorFiles = nil
			input.Outcome.Tools = nil
			input.Outcome.Review = ""
			if reason != "credential_source" {
				reason = "source_too_large"
			}
		}
		// Huge owner text/answer is not silently described as complete, and is not
		// duplicated into the journal. The immutable source tuple remains the receipt.
		if len(input.OwnerMessage)+len(input.Outcome.Answer) > store.BotKnowledgeExtractionMaxInputBytes/2 {
			input.OwnerMessage = "[oversize source retained in canonical run]"
			input.Outcome.Answer = ""
			input.Complete = false
			if reason != "credential_source" {
				reason = "source_too_large"
			}
		}
		if reason == "" && input.Validate() != nil {
			input.Complete = false
			reason = "invalid_source"
		}
		bounded, e = json.Marshal(input)
		if e != nil {
			return input, "", e
		}
		if len(bounded) > store.BotKnowledgeExtractionMaxInputBytes {
			input.Complete = false
			input.OwnerMessage = "[oversize source retained in canonical run]"
			input.Conversation = ""
			input.PriorFiles = nil
			input.Outcome = store.BotKnowledgeOutcome{Status: input.Outcome.Status}
			if reason != "credential_source" {
				reason = "source_too_large"
			}
		}
		return input, reason, nil
	})
	return entstore.WithBotKnowledgeCommitSource(c, func(live context.Context, l store.BotLease) (store.BotKnowledgeExtractionInput, error) {
		run, e := repo.GetRun(live, l.BotID, l.RunID)
		if e != nil {
			return expected, e
		}
		in, e := entstore.ReadBotKnowledgeTurnInput(live, repo, l)
		if e != nil {
			return expected, fmt.Errorf("knowledge load run input: %w", e)
		}
		b, e := repo.Get(live, l.BotID)
		if e != nil {
			return expected, e
		}
		files, fileErr := workspace.Snapshot(live, l.BotID)
		snapshot := selectedKnowledgeInput(live, ss, *b, *run, in.Instructions, files, fileErr)
		if len(in.Attachments) != 0 {
			// Binary/attachment source parts are not silently described as complete.
			snapshot.Complete = false
		}
		if in.Work != nil && in.Work.Review != nil {
			review, e := json.Marshal(in.Work.Review)
			if e != nil {
				return expected, e
			}
			snapshot.Outcome.Review = string(review)
		}
		redactor := credentials.RedactorFromContext(live)
		if w.config.KnowledgeRedactor != nil {
			p, _ := execution.PrincipalFromContext(live)
			redactor, e = w.config.KnowledgeRedactor(live, p, b.Scope)
			if e != nil {
				redactor = nil
			}
		}
		sourceRedactor = redactor
		safetyUnavailable = redactor == nil
		if redactor == nil {
			// Missing trusted safety must not prevent the answer commit, nor
			// retain any of its sensitive evidence in the extraction journal.
			snapshot.Complete = false
			snapshot.Conversation = ""
			snapshot.PriorFiles = nil
			snapshot.Outcome.Tools = nil
			snapshot.Outcome.Review = ""
			expected = snapshot.Clone()
			return snapshot, nil
		}
		// A credential in omitted prior-file content still makes the source unsafe.
		for _, file := range files {
			if redactor.Redact(file.Summary) != file.Summary {
				credentialSource = true
			}
		}
		// Canonical evidence is verified before redaction or bounded retention.
		expected = snapshot.Clone()
		return snapshot, nil
	})
}

func (w *BotWorker) reconcileKnowledgePage(c context.Context, repo store.BotStore, ss store.SessionStore, b store.Bot, after string) (error, string, bool) {
	pending, ok := repo.(store.BotKnowledgeExtractionPendingStore)
	if !ok {
		return w.reconcileKnowledge(c, repo, ss, b), "", false
	}
	journal, ok := repo.(store.BotKnowledgeExtractionStore)
	if !ok {
		return store.ErrBotUnsupported, "", false
	}
	end := entstore.ObserveBotExecutionStage(c, entstore.BotStageLearningDiscovery)
	records, err := pending.ListPendingBotKnowledgeExtractions(c, b.ID, store.BotKnowledgeExtractionPendingQuery{Now: w.now(), WorkerID: w.config.WorkerID, Page: store.BotPage{Limit: 200, After: after}})
	end(err)
	if err != nil {
		return err, "", false
	}
	backend, _ := w.config.Sandbox.(launcher.BotKnowledgeHomePublisher)
	workspace := &launcher.BotKnowledgeWorkspace{Backend: backend, Bots: repo}
	var failures []error
	for _, state := range []bool{true, false} {
		for i := range records {
			if (records[i].State == store.BotKnowledgeExtractionExtracting) != state {
				continue
			}
			if err := c.Err(); err != nil {
				return err, "", false
			}
			if err := w.processKnowledgeRecord(c, repo, journal, workspace, b, &records[i]); err != nil {
				failures = append(failures, err)
			}
		}
	}
	if len(records) != 0 {
		after = store.BotKnowledgePendingCursor(records[len(records)-1])
	}
	return errors.Join(failures...), after, len(records) == 200
}

func (w *BotWorker) reconcileKnowledge(c context.Context, repo store.BotStore, ss store.SessionStore, b store.Bot) error {
	journal, supported := repo.(store.BotKnowledgeExtractionStore)
	backend, _ := w.config.Sandbox.(launcher.BotKnowledgeHomePublisher)
	// Intake and generation do not depend on the optional physical publisher.
	// An unavailable Home snapshot produces a durable Held source at commit;
	// already-Pending sources still get their one bounded extraction attempt.
	workspace := &launcher.BotKnowledgeWorkspace{Backend: backend, Bots: repo}
	var failures []error
	if pending, ok := repo.(store.BotKnowledgeExtractionPendingStore); ok {
		if !supported {
			return store.ErrBotUnsupported
		}
		query := store.BotKnowledgeExtractionPendingQuery{Now: w.now(), WorkerID: w.config.WorkerID, Page: store.BotPage{Limit: 200}}
		for {
			records, e := pending.ListPendingBotKnowledgeExtractions(c, b.ID, query)
			if e != nil {
				return e
			} // Never hide optimized-store errors with report replay.
			// Resolve uncertain attempts before any fresh model reservation consumes
			// the source run's shared budget or publication authority.
			for i := range records {
				if records[i].State == store.BotKnowledgeExtractionExtracting {
					if e := w.processKnowledgeRecord(c, repo, journal, workspace, b, &records[i]); e != nil {
						failures = append(failures, e)
					}
				}
			}
			for i := range records {
				if records[i].State != store.BotKnowledgeExtractionExtracting {
					if e := w.processKnowledgeRecord(c, repo, journal, workspace, b, &records[i]); e != nil {
						failures = append(failures, fmt.Errorf("knowledge %s %s: %w", records[i].ID, records[i].State, e))
					}
				}
				query.Page.After = store.BotKnowledgePendingCursor(records[i])
			}
			if len(records) < query.Page.Limit {
				return errors.Join(failures...)
			}
		}
	}
	// Only legacy adapters lacking the optional capability replay report identities.
	list := repo.ListActivity
	if reader, ok := repo.(interface {
		ListBotPublicationActivity(context.Context, store.BotID, int64, int) ([]store.BotActivity, error)
	}); ok {
		list = reader.ListBotPublicationActivity
	}
	after := int64(0)
	for {
		activities, e := list(c, b.ID, after, 200)
		if e != nil {
			return e
		}
		for _, a := range activities {
			after = a.Sequence
			if a.Kind != store.BotActivityReport || a.RunID == nil {
				continue
			}
			var envelope struct {
				Source *store.BotKnowledgeExtractionSource `json:"knowledge_source"`
			}
			if e := json.Unmarshal(a.Payload, &envelope); e != nil {
				return e
			}
			if envelope.Source == nil {
				continue
			} // pre-extraction legacy result
			// Empty/legacy activity has no extraction to reconcile. Require the
			// journal only for an actual source; never hide a lost eligible turn
			// behind optional-store compatibility during retirement/publication.
			if !supported {
				return store.ErrBotUnsupported
			}
			run, e := repo.GetRun(c, b.ID, *a.RunID)
			if e != nil {
				return e
			}
			if !run.Status.Terminal() {
				continue
			}
			if envelope.Source.BotID != b.ID || envelope.Source.RunID != run.ID || envelope.Source.Sequence != a.Sequence {
				return store.ErrBotConflict
			}
			record, e := journal.ReadBotKnowledgeExtraction(c, *envelope.Source)
			if e != nil {
				failures = append(failures, e)
				continue
			}
			if e := w.processKnowledgeRecord(c, repo, journal, workspace, b, record); e != nil {
				failures = append(failures, e)
			}
		}
		if len(activities) < 200 {
			break
		}
	}
	_ = ss
	return errors.Join(failures...)
}

func (w *BotWorker) processKnowledgeRecord(c context.Context, repo store.BotStore, journal store.BotKnowledgeExtractionStore, workspace *launcher.BotKnowledgeWorkspace, b store.Bot, record *store.BotKnowledgeExtraction) (err error) {
	stage := entstore.BotStageLearningPublication
	switch record.State {
	case store.BotKnowledgeExtractionPending:
		stage = entstore.BotStageLearningExtraction
	case store.BotKnowledgeExtractionExtracting:
		stage = entstore.BotStageLearningRecovery
	}
	end := entstore.ObserveBotExecutionStage(c, stage)
	defer func() { end(err) }()
	source := record.Input.Source
	if source.Validate() != nil || source.BotID != b.ID {
		return store.ErrBotConflict
	}
	run, e := repo.GetRun(c, b.ID, source.RunID)
	if e != nil {
		return e
	}
	if !run.Status.Terminal() {
		return store.ErrBotConflict
	}
	if source.RunID != run.ID || source.Version != run.Version || record.Input.Outcome.Status != string(run.Status) || record.Input.Outcome.Answer != run.Report.Summary || source.OutcomeDigest != store.BotKnowledgeDigest(record.Input.Outcome) {
		return store.ErrBotConflict
	}
	if record.State == store.BotKnowledgeExtractionExtracting {
		// Expiry recovery records Held, never Pending; no model replay.
		_, e := journal.ClaimBotKnowledgeExtraction(c, record.Input.Source, w.config.WorkerID, time.Minute)
		if errors.Is(e, store.ErrBotConflict) {
			return nil
		}
		return e
	}
	if record.State == store.BotKnowledgeExtractionPending {
		if w.config.KnowledgeSafety == nil {
			return store.ErrBotUnsupported
		}
		principal, _ := execution.PrincipalFromContext(c)
		version, e := repo.GetVersion(c, b.ID, run.Version)
		if e != nil {
			return e
		}
		budget, e := bot.RestoreRunAccounting(version.Budget, time.Now(), run.Usage)
		if e != nil {
			return e
		}
		scope, e := w.loadScope(c, bot.RunRequest{Bot: b, Run: *run, Version: *version, Principal: principal})
		if e != nil {
			return e
		}
		selected, e := scope.Models.Resolve(c, run.SessionID)
		if e != nil {
			return e
		}
		var usageLease store.BotKnowledgeExtractionLease
		persist := func(ctx context.Context) error {
			u := budget.Usage()
			u.InputTokens -= run.Usage.InputTokens
			u.OutputTokens -= run.Usage.OutputTokens
			u.ToolCalls -= run.Usage.ToolCalls
			u.RuntimeNanos -= run.Usage.RuntimeNanos
			if u.CostMicros != nil && run.Usage.CostMicros != nil {
				n := *u.CostMicros - *run.Usage.CostMicros
				u.CostMicros = &n
			} else {
				u.CostMicros = nil
			}
			return entstore.RecordBotKnowledgeUsage(ctx, repo, record.Input.Source, usageLease, u)
		}
		if w.config.KnowledgeRedactor != nil {
			r, e := w.config.KnowledgeRedactor(c, principal, b.Scope)
			if e != nil {
				return e
			}
			c = credentials.WithRedactor(c, r)
		}
		// Exactly one meter owns the auxiliary reservation; do not wrap this
		// model in BudgetLLM and charge the same call twice.
		price := botModelBudgetOptions(selected.LLM, w.config.ModelOptions).Price
		requireRedactor := w.config.KnowledgeRedactor != nil
		extractor, e := bot.NewKnowledgeExtractor(bot.KnowledgeExtractorConfig{PrepareInput: func(ctx context.Context, original store.BotKnowledgeExtractionInput) (store.BotKnowledgeExtractionInput, error) {
			projection, err := workspace.ReadCommitted(ctx, b.ID)
			if err != nil {
				return original, err
			}
			texts, inspectable := knowledgeSourceStrings(original)
			if !inspectable {
				return original, bot.ErrKnowledgeSourceUninspectable
			}
			files := make([]store.BotKnowledgeFileSummary, 0, len(projection.Files))
			for _, f := range projection.Files {
				texts = append(texts, f.Path, f.Content)
				files = append(files, store.BotKnowledgeFileSummary{Path: f.Path, Digest: f.Digest, Summary: f.Content})
			}
			if err := validateKnowledgeSourceRedaction(ctx, requireRedactor, texts...); err != nil {
				return original, err
			}
			i := original.Clone()
			if i.Selection == nil {
				return original, nil
			}
			i.PriorFiles, i.Selection.PriorFiles = selectKnowledgePriorFilesForSource(files, true, i.OwnerMessage+" "+i.Conversation+" "+i.Outcome.Answer)
			if err := i.Validate(); err != nil {
				return original, err
			}
			return i, nil
		}, ValidateSource: func(ctx context.Context, in store.BotKnowledgeExtractionInput) error {
			texts, inspectable := knowledgeSourceStrings(in)
			if !inspectable {
				return bot.ErrKnowledgeSourceUninspectable
			}
			return validateKnowledgeSourceRedaction(ctx, requireRedactor, texts...)
		}, Store: botKnowledgeUsageStore{BotKnowledgeExtractionStore: journal, persist: persist, lease: &usageLease}, Model: botKnowledgeModel{llm: selected.LLM, before: persist}, Budget: budget, WorkerID: w.config.WorkerID, ValidateSafety: w.config.KnowledgeSafety, EstimateCost: func(in, out int64) *int64 {
			if price == nil {
				return nil
			}
			cost, e := price(in, out)
			if e != nil {
				return nil
			}
			return cost
		}})
		if e != nil {
			return e
		}
		end := entstore.ObserveBotExecutionStage(c, entstore.BotStageLearningExtraction)
		record, e = extractor.Extract(c, record.Input)
		end(e)
		if e != nil {
			return e
		}
	}
	if record.State != store.BotKnowledgeExtractionPrepared && record.State != store.BotKnowledgeExtractionFilesReady {
		return nil
	}
	lease, e := journal.ClaimBotKnowledgeExtraction(c, record.Input.Source, w.config.WorkerID, time.Minute)
	if errors.Is(e, store.ErrBotConflict) {
		return nil
	}
	if e != nil {
		return e
	}
	e = workspace.PublishCommitted(c, lease, *record)
	if errors.Is(e, store.ErrBotKnowledgeStaleCAS) || errors.Is(e, store.ErrBotKnowledgeQuota) || errors.Is(e, store.ErrBotKnowledgeNoSafeRotation) || errors.Is(e, store.ErrBotKnowledgeOversizedIncoming) {
		return nil
	} // repository durably Held; never regenerate
	return e
}

func knowledgeSourceStrings(in store.BotKnowledgeExtractionInput) ([]string, bool) {
	out := make([]string, 0, 5+5*len(in.Outcome.Tools)+2*len(in.PriorFiles))
	inspectable := true
	// Every field is checked as supplied. Supported JSON evidence also contributes
	// its decoded scalar strings so JSON escaping cannot hide a credential.
	out = append(out, in.OwnerMessage, in.Conversation, in.Outcome.Answer, in.Outcome.Failure, in.Outcome.Review)
	for _, raw := range []string{in.Conversation, in.Outcome.Review} {
		values, complete := knowledgeJSONStrings(raw)
		out = append(out, values...)
		inspectable = inspectable && complete
	}
	for _, tool := range in.Outcome.Tools {
		out = append(out, tool.ID, tool.Name, tool.Arguments, tool.Result, tool.Failure)
		for _, raw := range []string{tool.Arguments, tool.Result} {
			values, complete := knowledgeJSONStrings(raw)
			out = append(out, values...)
			inspectable = inspectable && complete
		}
	}
	for _, file := range in.PriorFiles {
		out = append(out, file.Path, file.Summary)
	}
	return out, inspectable
}

const (
	knowledgeJSONScanDepth   = 16
	knowledgeJSONScanScalars = 4096
)

// knowledgeJSONStrings scans only the established JSON-bearing evidence fields.
// Invalid JSON remains represented by its raw field, rather than being accepted
// as an alternate source encoding.
func knowledgeJSONStrings(raw string) ([]string, bool) {
	if raw == "" {
		return nil, true
	}
	var value any
	if json.Unmarshal([]byte(raw), &value) != nil {
		return nil, true
	}
	out := make([]string, 0)
	complete := true
	var walk func(any, int)
	walk = func(v any, depth int) {
		if !complete {
			return
		}
		if depth > knowledgeJSONScanDepth || len(out) >= knowledgeJSONScanScalars {
			complete = false
			return
		}
		switch x := v.(type) {
		case string:
			out = append(out, x)
		case []any:
			for _, item := range x {
				walk(item, depth+1)
			}
		case map[string]any:
			for key, item := range x {
				walk(key, depth+1)
				walk(item, depth+1)
			}
		}
	}
	walk(value, 0)
	return out, complete
}

func knowledgeRedactionDetected(r *credentials.Redactor, in store.BotKnowledgeExtractionInput) (bool, bool) {
	texts, inspectable := knowledgeSourceStrings(in)
	for _, text := range texts {
		if r.Redact(text) != text {
			return true, inspectable
		}
	}
	return false, inspectable
}

func validateKnowledgeSourceRedaction(ctx context.Context, requireRedactor bool, texts ...string) error {
	r := credentials.RedactorFromContext(ctx)
	if r == nil {
		if requireRedactor {
			return bot.ErrKnowledgeSafetyUnavailable
		}
		return nil
	}
	for _, t := range texts {
		if r.Redact(t) != t {
			return bot.ErrKnowledgeCredentialSource
		}
	}
	return nil
}

// The production composition installs its scoped redactor and inert-file policy
// without another model call or a producer tool.
