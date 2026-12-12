package store

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

const BotFinalOutcomeKey = "bot_final_outcome_v1"
const BotFinalOutcomeSchemaVersion = 1
const BotFinalOutcomeMaxTextBytes = 262144
const BotFinalOutcomeMaxBytes = 1048576

// BotFinalOutcome is the public projection of ONE committed publication and
// terminal run state. Shape validation is not commit proof: transport must obtain
// it from the scoped committed store, never trust model-written StateDelta.
type BotFinalOutcome struct {
	SchemaVersion   int                 `json:"schema_version"`
	PublicationID   uuid.UUID           `json:"publication_id"`
	EventID         string              `json:"event_id"`
	BotID           BotID               `json:"bot_id"`
	HomeID          uuid.UUID           `json:"home_id"`
	HomeSessionID   uuid.UUID           `json:"home_session_id"`
	RunID           RunID               `json:"run_id"`
	RunState        BotRunState         `json:"run_state"`
	FinalText       string              `json:"final_text"`
	FilePublication *BotFilePublication `json:"file_publication,omitempty"`
}

func (o BotFinalOutcome) Validate() error {
	if o.SchemaVersion != BotFinalOutcomeSchemaVersion {
		return ErrBotUnsupported
	}
	s := o.RunState
	if o.PublicationID == uuid.Nil || o.BotID == uuid.Nil || o.HomeID == uuid.Nil || o.HomeSessionID == uuid.Nil || o.RunID == uuid.Nil || !workerIDValid(o.EventID) || !utf8.ValidString(o.FinalText) || strings.TrimSpace(o.FinalText) == "" || len(o.FinalText) > BotFinalOutcomeMaxTextBytes {
		return ErrBotInvalid
	}
	if s.SchemaVersion != BotRunStateSchemaVersion || s.BotID != o.BotID || s.RunID != o.RunID || s.HomeSessionID != o.HomeSessionID || s.SessionID == uuid.Nil || s.StateSequence < 1 || s.CommittedAt.IsZero() || !s.Status.Terminal() || (s.Presentation != BotRunPresentationLegacy && s.Presentation != BotRunPresentationHomeInteractive) {
		return ErrBotInvalid
	}
	if err := s.ValidateProgress(); err != nil {
		return err
	}
	if s.Work != nil && (s.Work.Validate() != nil || s.Work.BotID != o.BotID || s.Work.RunID != o.RunID) {
		return ErrBotInvalid
	}
	if p := o.FilePublication; p != nil {
		if p.Validate() != nil || p.BotID != o.BotID || p.RunID != o.RunID || p.HomeID != o.HomeID || p.HomeSessionID != o.HomeSessionID || p.EventID != o.EventID || p.Summary != o.FinalText {
			return ErrBotInvalid
		}
	}
	return nil
}

// DecodeBotFinalOutcomeJSON rejects unknown fields, trailing values and oversized
// payloads, including unknown fields inside canonical run/file projections.
func DecodeBotFinalOutcomeJSON(raw []byte) (BotFinalOutcome, error) {
	var o BotFinalOutcome
	if len(raw) > BotFinalOutcomeMaxBytes {
		return o, ErrBotInvalid
	}
	if err := decodeWorkerJSON(raw, &o); err != nil {
		return o, err
	}
	return o, o.Validate()
}
func EncodeBotFinalOutcome(o BotFinalOutcome) ([]byte, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(o)
	if err != nil || len(raw) > BotFinalOutcomeMaxBytes {
		return nil, ErrBotInvalid
	}
	return raw, nil
}
