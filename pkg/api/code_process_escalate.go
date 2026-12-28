package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gorilla/mux"
	"google.golang.org/adk/session"

	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

// Escalation ("Take it from here (Factory)"): a run started from the
// session's conversation. The transcript reaches only the Orchestrator's
// first message; role agents never see it.
const (
	codeConversationMax    = 24 << 10
	codeConversationMsgMax = 4000
)

// codeClipRunes clips s to n runes (rune-safe) with an ellipsis.
func codeClipRunes(s string, n int) string { return process.ClipRunes(s, n) }

// codeTranscriptRedactor is the redactor the session history endpoints use:
// hydrated from the request's personal and team credential stores, or the
// chat agent's redactor without scoped stores (local daemon).
func codeTranscriptRedactor(r *http.Request) *credentials.Redactor {
	if svc := store.FromRequest(r); svc != nil {
		if svc.PersonalCredentials == nil && svc.Credentials == nil {
			return nil
		}
		red := credentials.NewRedactor()
		red.HydrateFromStore(store.NewMergedCredentialStore(svc.PersonalCredentials, svc.Credentials))
		return red
	}
	if cm := GetChatManager(); cm.components != nil && cm.components.ChatAgent != nil {
		return cm.components.ChatAgent.Redactor
	}
	return nil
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
	// Stored on the run (and sent to the model again): known credential
	// values are redacted in every message, user-authored ones included.
	red := codeTranscriptRedactor(r)
	text, lastUser, ok = codeBuildTranscript(eventsToMessages(resp.Session.Events(), red), red)
	return text, lastUser, ok, nil
}

// codeBuildTranscript keeps user and assistant text (timestamps stripped,
// known credential values redacted, each message clipped), newest messages
// first within codeConversationMax.
func codeBuildTranscript(msgs []StudioMessage, red *credentials.Redactor) (string, string, bool) {
	var blocks []string
	lastUser, hasUser := "", false
	for _, m := range msgs {
		text := strings.TrimSpace(m.Content)
		if red != nil {
			text = red.Redact(text)
		}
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
	if err := codeSeedMessage(r, svc, m.ID, body.Role, body.Text); err != nil {
		respondError(w, http.StatusInternalServerError, "seed message: "+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// codeSeedMessage appends a text message to the session and reports
// failures (persistSessionMessage only logs them).
func codeSeedMessage(r *http.Request, svc session.Service, sessionID, role, text string) error {
	resp, err := svc.Get(r.Context(), &session.GetRequest{AppName: codeTurnAppName, UserID: effectiveUserID(r), SessionID: sessionID})
	if err != nil {
		return err
	}
	if resp == nil || resp.Session == nil {
		return errors.New("session not found")
	}
	before := resp.Session.Events().Len()
	persistSessionMessage(r.Context(), svc, effectiveUserID(r), sessionID, role, text, codeTurnAppName)
	after, err := svc.Get(r.Context(), &session.GetRequest{AppName: codeTurnAppName, UserID: effectiveUserID(r), SessionID: sessionID})
	if err != nil {
		return err
	}
	if after == nil || after.Session == nil || after.Session.Events().Len() <= before {
		return errors.New("the message was not stored")
	}
	return nil
}
