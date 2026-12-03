package session

import (
	"context"
	"encoding/json"
	"fmt"

	adksession "google.golang.org/adk/session"
)

// delegationIdentity is runner-owned state, retained in every archive. It is
// used only to separate delegation edges from compaction, never to grant access.
func (s *FileStore) delegationIdentity(meta SessionMeta) string {
	resp, err := s.Get(context.Background(), &adksession.GetRequest{AppName: meta.AppName, UserID: meta.UserID, SessionID: meta.ID})
	if err != nil || resp == nil || resp.Session == nil {
		return ""
	}
	state := resp.Session.State()
	if raw, err := state.Get("astonish_delegation_handoff"); err == nil {
		if text, ok := raw.(string); ok && text != "" {
			return text
		}
	}
	values := make([]string, 0, 4)
	for _, key := range []string{"batch_id", "task_id", "child_session_id", "attempt"} {
		value, err := state.Get(key)
		if err != nil || value == nil || ((key == "child_session_id" || key == "attempt") && fmt.Sprint(value) == "") {
			return ""
		}
		values = append(values, fmt.Sprint(value))
	}
	raw, _ := json.Marshal(values)
	return string(raw)
}

// IsCompactionEdge requires the same scope and, for delegates, identical durable
// attempt provenance on both ends. A delegate/archive root must not become the
// parent's resumable tip merely because it shares the Code app and user.
func (s *FileStore) compactionChild(parentID string, child SessionMeta) bool {
	parent, err := s.GetSessionMeta(parentID)
	return err == nil && parent != nil && s.IsCompactionEdge(*parent, child)
}

func (s *FileStore) IsCompactionEdge(parent, child SessionMeta) bool {
	if child.ParentID != parent.ID || parent.AppName != child.AppName || parent.UserID != child.UserID {
		return false
	}
	childIdentity := s.delegationIdentity(child)
	parentIdentity := s.delegationIdentity(parent)
	return childIdentity == parentIdentity
}
