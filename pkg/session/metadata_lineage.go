package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	adksession "google.golang.org/adk/session"
)

// MetadataCompactionEdge is a discovery hint, not an authorization check. Unknown
// legacy provenance fails closed; runtime resume continues using IsCompactionEdge.
func MetadataCompactionEdge(parent, child SessionMeta) bool {
	return child.ParentID == parent.ID && equalFileStorage(parent.FileStorage, child.FileStorage) && parent.AppName == child.AppName && parent.UserID == child.UserID && parent.DelegationIdentityKnown && child.DelegationIdentityKnown && parent.DelegationIdentityHash == child.DelegationIdentityHash
}

func delegationStateIdentity(state map[string]any) string {
	if text, ok := state["astonish_delegation_handoff"].(string); ok && text != "" {
		return text
	}
	values := make([]string, 0, 4)
	for _, key := range []string{"batch_id", "task_id", "child_session_id", "attempt"} {
		value := state[key]
		if value == nil || ((key == "child_session_id" || key == "attempt") && fmt.Sprint(value) == "") {
			return ""
		}
		values = append(values, fmt.Sprint(value))
	}
	raw, _ := json.Marshal(values)
	return string(raw)
}

func projectDelegationIdentity(meta *SessionMeta, state map[string]any) {
	meta.DelegationIdentityKnown = true
	meta.DelegationIdentityHash = ""
	if identity := delegationStateIdentity(state); identity != "" {
		hash := sha256.Sum256([]byte(identity))
		meta.DelegationIdentityHash = hex.EncodeToString(hash[:])
	}
}

func eventState(events []*adksession.Event) map[string]any {
	state := make(map[string]any)
	for _, event := range events {
		if event == nil {
			continue
		}
		for key, value := range event.Actions.StateDelta {
			if !strings.HasPrefix(key, adksession.KeyPrefixTemp) {
				state[key] = value
			}
		}
	}
	return state
}
