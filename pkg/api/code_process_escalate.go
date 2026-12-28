package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gorilla/mux"
	"google.golang.org/adk/session"
)

// Escalation ("Take it from here (Factory)"): a run started from the
// session's conversation. The transcript reaches only the Orchestrator's
// first message; role agents never see it.
const (
	codeConversationMax    = 24 << 10
	codeConversationMsgMax = 4000
)

// codeClipRunes clips s to n runes (rune-safe) with an ellipsis.
func codeClipRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n])) + "…"
}

// codeConversationTranscript loads the owner's main session history and
// builds the transcript for an escalated run.
func codeConversationTranscript(r *http.Request, sessionID string) (text, lastUser string, ok bool, err error) {
	svc, _ := codeSessionServices(r)
	if svc == nil {
		return "", "", false, nil
	}
	resp, err := svc.Get(r.Context(), &session.GetRequest{AppName: codeTurnAppName, UserID: effectiveUserID(r), SessionID: sessionID})
	if err != nil {
		return "", "", false, err
	}
	if resp == nil || resp.Session == nil {
		return "", "", false, nil
	}
	text, lastUser, ok = codeBuildTranscript(eventsToMessages(resp.Session.Events(), nil))
	return text, lastUser, ok, nil
}

// codeBuildTranscript keeps user and assistant text (timestamps stripped,
// each message clipped), newest messages first within codeConversationMax.
func codeBuildTranscript(msgs []StudioMessage) (string, string, bool) {
	var blocks []string
	lastUser, hasUser := "", false
	for _, m := range msgs {
		text := strings.TrimSpace(m.Content)
		switch m.Type {
		case "user":
			text = strings.TrimSpace(userTimestampRe.ReplaceAllString(text, ""))
			if text == "" {
				continue
			}
			lastUser, hasUser = text, true
			blocks = append(blocks, "**User:** "+codeClipRunes(text, codeConversationMsgMax))
		case "agent":
			if text == "" {
				continue
			}
			blocks = append(blocks, "**Assistant:** "+codeClipRunes(text, codeConversationMsgMax))
		}
	}
	if !hasUser {
		return "", "", false
	}
	total, start := 0, len(blocks)
	for i := len(blocks) - 1; i >= 0; i-- {
		n := len(blocks[i]) + 2
		if total+n > codeConversationMax && start < len(blocks) {
			break
		}
		total += n
		start = i
	}
	out := strings.Join(blocks[start:], "\n\n")
	if start > 0 {
		out = "(earlier messages omitted)\n\n" + out
	}
	return out, lastUser, true
}

// CodeTestSeedMessageHandler handles POST /api/code/sessions/{id}/_message
// (test routes only): appends a user or model text message to the session.
func CodeTestSeedMessageHandler(w http.ResponseWriter, r *http.Request) {
	if !codeTestRoutesEnabled() {
		http.NotFound(w, r)
		return
	}
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	var body struct {
		Role string `json:"role"`
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil ||
		(body.Role != "user" && body.Role != "model") || strings.TrimSpace(body.Text) == "" {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	svc, _ := codeSessionServices(r)
	if svc == nil {
		respondError(w, http.StatusServiceUnavailable, errors.New("no session store").Error())
		return
	}
	persistSessionMessage(r.Context(), svc, effectiveUserID(r), m.ID, body.Role, body.Text, codeTurnAppName)
	w.WriteHeader(http.StatusNoContent)
}
