package api

import (
	"context"
	"fmt"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
)

// Index only persisted current-run private tool responses. The runtime envelope
// validator requires the worker's start, dispatch and matching invocation before
// releasing response bytes; employee private_text is never an evidence channel.
func botEmployeeCaptureLegacyPrivateContent(ctx context.Context, req bot.RunRequest, resources *BotChatResources, w *store.BotWorkState) error {
	if _, err := botEmployeeBindPrivateEvidence(ctx, req, resources, w); err != nil {
		return err
	}
	w.Candidate.Digest = w.Candidate.ContentDigest()
	return nil
}

// Trusted complete bodies are call-local and keyed by the full immutable identity,
// never by model-authored Candidate.Bodies. No errors or authority are retained.
func botEmployeeBindPrivateEvidence(ctx context.Context, req bot.RunRequest, resources *BotChatResources, w *store.BotWorkState) (trusted map[store.BotWorkEvidenceReference]string, returnErr error) {
	trusted = make(map[store.BotWorkEvidenceReference]string)
	finish := entstore.ObserveBotExecutionStage(ctx, entstore.BotStageEvidenceHydration)
	defer func() { finish(returnErr) }()
	if resources == nil || resources.EvidenceReader == nil {
		return trusted, nil
	}
	if w == nil || w.Candidate == nil || w.Contract.BotID != req.Bot.ID || w.Contract.RunID != req.Run.ID {
		return nil, store.ErrBotForbidden
	}
	if w.Candidate.Bodies == nil {
		w.Candidate.Bodies = map[string]string{}
	}
	dispatches := make(map[string]*botPrivateEvidenceDispatch)
	var cursor int64
	for page := 0; page < 100; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entstore.ObserveBotExecutionCount(ctx, entstore.BotCounterTranscriptPage, 0, 1)
		rows, err := resources.EvidenceReader.ReadBotTranscript(ctx, req.Run.SessionID, cursor, 100)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if row.Event == nil || row.Event.Partial {
				continue
			}
			if _, private := row.Event.Actions.StateDelta[botEmployeeWorkerTraceKey]; !private {
				continue
			}
			content := botPrivateEvidenceContent(row, "", dispatches)
			if content == nil {
				continue
			}
			for _, part := range content.Parts {
				response := part.FunctionResponse
				entstore.ObserveBotExecutionCount(ctx, entstore.BotCounterResponseSerialization, 0, 1)
				raw, err := botCapturedResponseJSON(response.Response)
				if err != nil {
					return nil, err
				}
				reference := store.BotWorkEvidenceReference{Ref: "capture:" + response.ID, RunID: req.Run.ID, EventID: row.Event.ID, CallID: response.ID, Digest: botAgentDigest(raw)}
				if w.AgentWork != nil {
					if err := bindBotCapturedEvidence(w, reference); err != nil {
						return nil, err
					}
				}
				if len(raw) > store.BotWorkMaxCandidateBytes {
					return nil, store.ErrBotInvalid
				}
				if _, exists := trusted[reference]; !exists {
					entstore.ObserveBotExecutionCount(ctx, entstore.BotCounterEvidenceHydration, 0, 1)
					entstore.ObserveBotExecutionCount(ctx, entstore.BotCounterEvidenceBytes, 0, int64(len(raw)))
				}
				trusted[reference] = string(raw)
				w.Candidate.Bodies["tool-response:"+response.ID] = string(raw)
			}
		}
		if len(rows) < 100 {
			return trusted, nil
		}
		next := rows[len(rows)-1].Cursor
		if next <= cursor {
			return nil, store.ErrBotInvalid
		}
		cursor = next
	}
	return nil, fmt.Errorf("%w: private review evidence scan limit reached", store.ErrBotUnsupported)
}
