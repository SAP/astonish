package session

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
)

// fleetCleanupMarker records in a sessions directory that removeFleetSessions
// has run, so the index is scanned only once.
const fleetCleanupMarker = ".fleet-sessions-removed"

// removeFleetSessions deletes the sessions the removed Fleet subsystem left
// in a file store: index entries with a non-empty "fleetKey" (the field no
// longer exists on SessionMeta, so the raw JSON is read), their sub-agent
// descendants (parentId), their transcripts and their thread-index entries.
// The database scopes get the same cleanup from the entstore upgrade step
// 2026-12-remove-fleet. It runs once per directory (fleetCleanupMarker) and
// is best-effort: a failure is logged and retried on the next open.
func (s *FileStore) removeFleetSessions() {
	marker := filepath.Join(s.baseDir, fleetCleanupMarker)
	if _, err := os.Stat(marker); err == nil {
		return
	}
	if _, err := os.Stat(filepath.Join(s.baseDir, "index.json")); err != nil {
		return // no index yet: nothing to clean, nothing to record
	}
	n, err := s.removeFleetSessionsOnce()
	if err != nil {
		slog.Warn("could not remove Fleet sessions", "component", "session", "dir", s.baseDir, "error", err)
		return
	}
	if n > 0 {
		slog.Info("removed Fleet sessions", "component", "session", "dir", s.baseDir, "sessions", n)
	}
	if err := atomicWrite(marker, []byte("Fleet sessions removed\n"), 0o644); err != nil {
		slog.Warn("could not record Fleet session cleanup", "component", "session", "dir", s.baseDir, "error", err)
	}
}

func (s *FileStore) removeFleetSessionsOnce() (int, error) {
	data, err := os.ReadFile(filepath.Join(s.baseDir, "index.json"))
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var raw struct {
		Sessions map[string]struct {
			FleetKey string `json:"fleetKey"`
			ParentID string `json:"parentId"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return 0, err
	}
	doomed := map[string]bool{}
	for id, m := range raw.Sessions {
		if m.FleetKey != "" {
			doomed[id] = true
		}
	}
	if len(doomed) == 0 {
		return 0, nil
	}
	// Sub-agent descendants of Fleet sessions, at any depth.
	for changed := true; changed; {
		changed = false
		for id, m := range raw.Sessions {
			if !doomed[id] && m.ParentID != "" && doomed[m.ParentID] {
				doomed[id] = true
				changed = true
			}
		}
	}
	index, err := s.index.Load()
	if err != nil {
		return 0, err
	}
	ids := make([]string, 0, len(doomed))
	for id := range doomed {
		ids = append(ids, id)
		if meta, ok := index.Sessions[id]; ok {
			_ = os.Remove(filepath.Join(s.baseDir, meta.AppName, meta.UserID, id+".jsonl")) // best-effort
		}
		if err := s.threadIndex.RemoveSession(id); err != nil {
			slog.Warn("could not clean thread index for Fleet session", "component", "session", "session", id, "error", err)
		}
	}
	if err := s.index.RemoveSelected(ids); err != nil {
		return 0, err
	}
	return len(ids), nil
}
