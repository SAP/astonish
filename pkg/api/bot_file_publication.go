package api

import (
	"context"
	"encoding/json"
	"reflect"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/genai"
)

// Both finite reload and live catchup use the same committed receipt comparison.
// StateDelta is presentation data, never evidence that a publication committed.
func marshalCommittedBotTranscriptEvent(ctx context.Context, repo store.BotStore, event *session.Event, botID, sessionID uuid.UUID) ([]byte, error) {
	if event != nil {
		if value, ok := event.Actions.StateDelta[store.BotFinalOutcomeKey]; ok {
			return marshalCommittedBotFinalOutcome(ctx, repo, event, value, botID, sessionID)
		}
		if value, ok := event.Actions.StateDelta[store.BotArtifactReadyKey]; ok {
			raw, err := json.Marshal(value)
			var ready store.BotArtifactReady
			if err != nil || json.Unmarshal(raw, &ready) != nil || ready.Validate() != nil || ready.BotID != botID || ready.HomeSessionID != sessionID || event.ID != ready.EventID || event.InvocationID != ready.EventID || event.Author != "assistant" || event.Partial || !event.Timestamp.Equal(ready.ReadyAt) {
				return nil, store.ErrBotInvalid
			}
			registry, ok := repo.(store.BotArtifactStore)
			if !ok {
				return nil, store.ErrBotUnsupported
			}
			committed, err := registry.GetArtifact(ctx, botID, ready.ArtifactID)
			if err != nil {
				return nil, err
			}
			if committed == nil {
				return nil, store.ErrBotNotFound
			}
			expected := committed.Ready()
			// Review evolves independently; the committed availability envelope stays immutable.
			expected.ReviewState = store.BotArtifactReviewPending
			if !reflect.DeepEqual(ready, expected) {
				return nil, store.ErrBotInvalid
			}
			// Legacy Home readiness rows are not Employee-accepted publications.
			// Preserve transport identity but expose neither text nor artifacts, in
			// both finite history and live/reconnect canonical projections.
			clean := &session.Event{ID: ready.EventID, InvocationID: ready.EventID, Author: "bot_runtime", Timestamp: event.Timestamp}
			return json.Marshal(clean)
		}
		if value, ok := event.Actions.StateDelta[store.BotFilePublicationKey]; ok {
			p, err := decodeBotFilePublication(event, value, botID, sessionID)
			if err != nil {
				return nil, err
			}
			reader, ok := repo.(store.BotFilePublicationStore)
			if !ok {
				return nil, store.ErrBotUnsupported
			}
			committed, err := reader.ReadFilePublication(ctx, botID, p.RunID, p.ReportSequence)
			if err != nil {
				return nil, err
			}
			if !reflect.DeepEqual(p, committed) {
				return nil, store.ErrBotInvalid
			}
			// A verified file is deliverable even when its source summary is private.
			// Resolve speech independently; never let an old file envelope mint it.
			speech := false
			if receipts, ok := repo.(store.BotPublicationReader); ok {
				publication, err := receipts.ReadBotPublication(ctx, botID, p.RunID, p.ReportSequence)
				if err != nil {
					return nil, err
				}
				speech = publication != nil && publication.EmployeeSpeech && publication.Text == p.Summary && publication.EventID == event.ID
			}
			public := *p
			if !speech {
				public.Summary = ""
			}
			clean := &session.Event{ID: event.ID, InvocationID: event.InvocationID, Author: event.Author, Timestamp: event.Timestamp, Actions: session.EventActions{StateDelta: map[string]any{store.BotFilePublicationKey: &public}}}
			if speech {
				clean.Content = genai.NewContentFromText(public.Summary, "model")
			}
			return json.Marshal(clean)
		}
	}
	return marshalBotTranscriptEvent(event, botID, sessionID)
}

// marshalCommittedBotFinalOutcome constructs a fresh allowlisted event only after
// comparing the entire envelope to its immutable scoped publication receipt.
func marshalCommittedBotFinalOutcome(ctx context.Context, repo store.BotStore, event *session.Event, value any, botID, sessionID uuid.UUID) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, store.ErrBotInvalid
	}
	o, err := store.DecodeBotFinalOutcomeJSON(raw)
	if err != nil || o.BotID != botID || o.HomeSessionID != sessionID || event.ID != o.EventID || event.InvocationID != "bot-report:"+o.RunID.String() || event.Author != "assistant" || event.Partial || event.Content == nil || event.Content.Role != "model" || len(event.Content.Parts) != 1 || event.Content.Parts[0] == nil || event.Content.Parts[0].Thought || event.Content.Parts[0].Text != o.FinalText {
		return nil, store.ErrBotInvalid
	}
	var ref struct {
		BotID          uuid.UUID `json:"bot_id"`
		RunID          uuid.UUID `json:"run_id"`
		ReportSequence int64     `json:"report_sequence"`
		EventID        string    `json:"event_id"`
	}
	binding, _ := json.Marshal(event.Actions.StateDelta[store.BotPublicationKey])
	if json.Unmarshal(binding, &ref) != nil || ref.BotID != botID || ref.RunID != o.RunID || ref.EventID != o.EventID || ref.ReportSequence < 1 {
		return nil, store.ErrBotInvalid
	}
	reader, ok := repo.(store.BotPublicationReader)
	if !ok {
		return nil, store.ErrBotUnsupported
	}
	publication, err := reader.ReadBotPublication(ctx, botID, o.RunID, ref.ReportSequence)
	if err != nil {
		return nil, err
	}
	if publication == nil || !publication.EmployeeSpeech || publication.Suppressed || publication.BotID != botID || publication.RunID != o.RunID || publication.HomeSessionID != sessionID || publication.EventID != o.EventID || publication.Text != o.FinalText || publication.ReportSequence != ref.ReportSequence || !event.Timestamp.Equal(publication.PublishedAt) {
		return nil, store.ErrBotInvalid
	}

	finalReader, ok := repo.(interface {
		ReadBotFinalOutcome(context.Context, store.BotID, store.RunID, int64) (*store.BotFinalOutcome, error)
	})
	if !ok {
		return nil, store.ErrBotUnsupported
	}
	committed, err := finalReader.ReadBotFinalOutcome(ctx, botID, o.RunID, ref.ReportSequence)
	if err != nil {
		return nil, err
	}
	if committed == nil || !reflect.DeepEqual(o, *committed) {
		return nil, store.ErrBotInvalid
	}
	if o.FilePublication != nil {
		files, ok := repo.(store.BotFilePublicationStore)
		if !ok {
			return nil, store.ErrBotUnsupported
		}
		file, err := files.ReadFilePublication(ctx, botID, o.RunID, ref.ReportSequence)
		if err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(file, o.FilePublication) {
			return nil, store.ErrBotInvalid
		}
	}
	// No original Actions, content parts, private worker ledger, response metadata,
	// publication diagnostics or storage references are forwarded.
	clean := &session.Event{ID: event.ID, InvocationID: event.InvocationID, Author: "assistant", Timestamp: event.Timestamp, Actions: session.EventActions{StateDelta: map[string]any{store.BotFinalOutcomeKey: o}}}
	return json.Marshal(clean)
}

func decodeBotFilePublication(event *session.Event, value any, botID, sessionID uuid.UUID) (*store.BotFilePublication, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var p store.BotFilePublication
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Validate() != nil || p.BotID != botID || p.HomeSessionID != sessionID || p.EventID != event.ID || event.InvocationID != "bot-report:"+p.RunID.String() || event.Author != "assistant" || event.Partial || event.Content == nil || event.Content.Role != "model" || len(event.Content.Parts) != 1 || event.Content.Parts[0] == nil || event.Content.Parts[0].Text != p.Summary || event.Content.Parts[0].Thought {
		return nil, store.ErrBotInvalid
	}
	return &p, nil
}

func marshalBotFilePublication(event *session.Event, value any, botID, sessionID uuid.UUID) ([]byte, error) {
	p, err := decodeBotFilePublication(event, value, botID, sessionID)
	if err != nil {
		return nil, err
	}
	// Construct a fresh event: unknown fields, content parts, actions, storage refs,
	// thought signatures and private response metadata cannot leak through replay.
	clean := &session.Event{ID: event.ID, InvocationID: event.InvocationID, Author: event.Author, Timestamp: event.Timestamp, LLMResponse: model.LLMResponse{Content: genai.NewContentFromText(p.Summary, "model")}, Actions: session.EventActions{StateDelta: map[string]any{store.BotFilePublicationKey: p}}}
	return json.Marshal(clean)
}

func duplicateBotFilePublication(event *session.Event, seen map[string]bool) bool {
	if event == nil {
		return false
	}
	if event.Actions.StateDelta[store.BotFilePublicationKey] == nil && event.Actions.StateDelta[store.BotArtifactReadyKey] == nil && event.Actions.StateDelta[store.BotFinalOutcomeKey] == nil {
		return false
	}
	if seen[event.ID] {
		return true
	}
	seen[event.ID] = true
	return false
}

// verifyBotHomePublication checks server-held receipt authority BEFORE stripping
// metadata. Identical text from a private source never inherits Employee authorship.
func verifyBotHomePublication(ctx context.Context, repo store.BotStore, e *session.Event, botID, homeID, sessionID uuid.UUID) (*session.Event, error) {
	if e == nil || homeID != sessionID {
		return e, nil
	}
	value, ok := e.Actions.StateDelta[store.BotPublicationKey]
	if !ok {
		return e, nil
	}
	var ref struct {
		BotID          uuid.UUID `json:"bot_id"`
		RunID          uuid.UUID `json:"run_id"`
		ReportSequence int64     `json:"report_sequence"`
		EventID        string    `json:"event_id"`
	}
	raw, err := json.Marshal(value)
	if err != nil || json.Unmarshal(raw, &ref) != nil || ref.BotID != botID || ref.RunID == uuid.Nil || ref.ReportSequence < 1 || ref.EventID != e.ID {
		return nil, store.ErrBotInvalid
	}
	reader, ok := repo.(store.BotPublicationReader)
	if !ok {
		return nil, store.ErrBotUnsupported
	}
	committed, err := reader.ReadBotPublication(ctx, botID, ref.RunID, ref.ReportSequence)
	if err != nil {
		return nil, err
	}
	if committed == nil || committed.BotID != botID || committed.RunID != ref.RunID || committed.ReportSequence != ref.ReportSequence || committed.HomeSessionID != homeID || committed.EventID != e.ID || e.InvocationID != "bot-report:"+ref.RunID.String() || e.Author != "assistant" || e.Partial || e.Content == nil || e.Content.Role != "model" || len(e.Content.Parts) != 1 || e.Content.Parts[0] == nil || e.Content.Parts[0].Thought || e.Content.Parts[0].Text != committed.Text {
		return nil, store.ErrBotInvalid
	}
	clean := *e
	clean.Actions.StateDelta = make(map[string]any, len(e.Actions.StateDelta))
	for k, v := range e.Actions.StateDelta {
		clean.Actions.StateDelta[k] = v
	}
	if !committed.EmployeeSpeech {
		delete(clean.Actions.StateDelta, store.BotPublicationKey)
		clean.Content = genai.NewContentFromText("", "model")
	}
	return &clean, nil
}
