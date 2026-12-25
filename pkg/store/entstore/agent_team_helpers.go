package entstore

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

// nextUpdatedAt returns a microsecond-precision timestamp strictly after
// prev so optimistic updated_at checks work on SQLite and PostgreSQL.
func nextUpdatedAt(prev time.Time) time.Time {
	now := time.Now().UTC().Truncate(time.Microsecond)
	if !now.After(prev) {
		now = prev.Add(time.Microsecond)
	}
	return now
}

// agentRunStatus extracts run.status from the encoded run.
func agentRunStatus(run json.RawMessage) string {
	if len(run) == 0 {
		return ""
	}
	var head struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(run, &head); err != nil {
		return ""
	}
	return head.Status
}

// agentRunEncode converts a record into the JSON column values and the
// mirrored status. History is trimmed to store.AgentRunHistoryLimit.
func agentRunEncode(rec store.AgentRunRecord) (map[string]any, []map[string]any, string, error) {
	var run map[string]any
	if len(rec.Run) > 0 && string(rec.Run) != "null" {
		if err := json.Unmarshal(rec.Run, &run); err != nil {
			return nil, nil, "", fmt.Errorf("encode agent run: %w", err)
		}
	}
	hist := rec.History
	if len(hist) > store.AgentRunHistoryLimit {
		hist = hist[len(hist)-store.AgentRunHistoryLimit:]
	}
	var out []map[string]any
	for _, h := range hist {
		var m map[string]any
		if err := json.Unmarshal(h, &m); err != nil {
			return nil, nil, "", fmt.Errorf("encode agent run history: %w", err)
		}
		out = append(out, m)
	}
	return run, out, agentRunStatus(rec.Run), nil
}

// agentRunDecode converts the JSON column values back into raw messages.
func agentRunDecode(run map[string]any, hist []map[string]any) (json.RawMessage, []json.RawMessage, error) {
	var rawRun json.RawMessage
	if len(run) > 0 {
		b, err := json.Marshal(run)
		if err != nil {
			return nil, nil, fmt.Errorf("decode agent run: %w", err)
		}
		rawRun = b
	}
	var out []json.RawMessage
	for _, h := range hist {
		b, err := json.Marshal(h)
		if err != nil {
			return nil, nil, fmt.Errorf("decode agent run history: %w", err)
		}
		out = append(out, b)
	}
	return rawRun, out, nil
}

// agentPackValidate parses data and checks it is stored under its own id.
func agentPackValidate(id string, data []byte) error {
	p, err := process.ParsePack(data)
	if err != nil {
		return err
	}
	if p.ID != id {
		return fmt.Errorf("process pack %s: cannot store under id %q", p.ID, id)
	}
	return nil
}
