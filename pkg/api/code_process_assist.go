package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"google.golang.org/adk/model"
	"google.golang.org/genai"

	"github.com/SAP/astonish/pkg/process"
)

// Process Studio "Describe a change": the model proposes a list of change
// ops for the draft; the server applies them to a copy and validates the
// result like any pack. Nothing is saved: the Studio shows the changes and
// the new flow, and the user applies them to the draft and saves as usual.

const (
	codeAssistRequestMax = 4000
	codeAssistAttempts   = 2
	codeAssistTimeout    = 90 * time.Second
	// codeAssistPackMax bounds the draft sent to the model (a large pack is
	// a large prompt).
	codeAssistPackMax = 128 << 10
	// codeAssistPerHour bounds proposals per user and hour; each one is one
	// or two model calls.
	codeAssistPerHour = 30
)

// codeAssistLimiter allows one proposal at a time and codeAssistPerHour
// per hour for each user.
type codeAssistLimiter struct {
	mu       sync.Mutex
	inFlight map[string]bool
	recent   map[string][]time.Time
}

var codeAssistLimits = &codeAssistLimiter{inFlight: map[string]bool{}, recent: map[string][]time.Time{}}

// acquire reserves a proposal for user; the reason is "" when allowed.
func (l *codeAssistLimiter) acquire(user string, now time.Time) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inFlight[user] {
		return "A change is already being proposed; wait for it to finish"
	}
	var kept []time.Time
	for _, t := range l.recent[user] {
		if now.Sub(t) < time.Hour {
			kept = append(kept, t)
		}
	}
	if len(kept) >= codeAssistPerHour {
		l.recent[user] = kept
		return fmt.Sprintf("At most %d proposals per hour; try again later", codeAssistPerHour)
	}
	l.recent[user] = append(kept, now)
	l.inFlight[user] = true
	return ""
}

func (l *codeAssistLimiter) release(user string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.inFlight, user)
}

// codeAssistModel returns the model that proposes changes (tests swap it).
var codeAssistModel = func() model.LLM {
	if cm := GetChatManager(); cm.components != nil {
		return cm.components.LLM
	}
	return nil
}

type codeAssistRequest struct {
	Pack    json.RawMessage `json:"pack,omitempty"`
	YAML    string          `json:"yaml,omitempty"`
	Request string          `json:"request"`
	// Scripted is a test-only proposal used instead of the model (only
	// with ASTONISH_CODE_TEST_ROUTES=1).
	Scripted *codeAssistProposal `json:"scripted,omitempty"`
}

type codeAssistProposal struct {
	Summary string             `json:"summary"`
	Changes []process.ChangeOp `json:"changes"`
}

// CodeAssistResponse is the proposal applied to the draft.
type CodeAssistResponse struct {
	OK      bool          `json:"ok"`
	Error   string        `json:"error,omitempty"`
	Summary string        `json:"summary,omitempty"`
	Changes []string      `json:"changes,omitempty"`
	Pack    *process.Pack `json:"pack,omitempty"`
	YAML    string        `json:"yaml,omitempty"`
}

// CodeLibraryAssistHandler handles POST /api/code/processes/_assist.
func CodeLibraryAssistHandler(w http.ResponseWriter, r *http.Request) {
	st, ok := codeLibraryRequire(w, r)
	if !ok {
		return
	}
	var req codeAssistRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, codeLibraryBodyMax)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	req.Request = strings.TrimSpace(req.Request)
	if req.Request == "" || len(req.Request) > codeAssistRequestMax {
		respondError(w, http.StatusBadRequest, fmt.Sprintf("describe the change (at most %d characters)", codeAssistRequestMax))
		return
	}
	if len(req.Pack)+len(req.YAML) > codeAssistPackMax {
		respondError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the process is too large for a proposal (at most %d KiB)", codeAssistPackMax>>10))
		return
	}
	draft, err := codeLibraryParseSubmitted(req.Pack, req.YAML, "")
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Proposals are for processes the caller may change: a stored library
	// process they can edit (built-ins are read-only; fork first).
	stored, builtin, err := codeLibraryLoad(r, st, draft.ID)
	switch {
	case builtin:
		respondError(w, http.StatusForbidden, codeLibraryReadOnly)
		return
	case errors.Is(err, process.ErrUnknownPack):
		respondError(w, http.StatusNotFound, "This process does not exist")
		return
	case err != nil:
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	case !codeLibraryEditable(r, stored, false):
		respondError(w, http.StatusForbidden, codeLibraryNoEdit)
		return
	}
	if req.Scripted != nil {
		if !codeTestRoutesEnabled() {
			respondError(w, http.StatusBadRequest, "scripted proposals require test routes")
			return
		}
		respondJSON(w, http.StatusOK, codeAssistApply(draft, req.Scripted))
		return
	}
	llm := codeAssistModel()
	if llm == nil {
		respondError(w, http.StatusServiceUnavailable, "No model is configured for this workspace")
		return
	}
	user := effectiveUserID(r)
	if reason := codeAssistLimits.acquire(user, time.Now()); reason != "" {
		respondError(w, http.StatusTooManyRequests, reason)
		return
	}
	defer codeAssistLimits.release(user)
	respondJSON(w, http.StatusOK, codeAssistPropose(r.Context(), llm, draft, req.Request))
}

func codeAssistApply(draft *process.Pack, prop *codeAssistProposal) CodeAssistResponse {
	next, notes, err := process.ApplyChange(draft, prop.Changes)
	if err != nil {
		return CodeAssistResponse{Error: err.Error(), Summary: prop.Summary}
	}
	data, err := process.PackYAML(next)
	if err != nil {
		return CodeAssistResponse{Error: err.Error()}
	}
	return CodeAssistResponse{OK: true, Summary: prop.Summary, Changes: notes, Pack: next, YAML: string(data)}
}

// codeAssistPropose asks the model for a proposal; an invalid one is sent
// back once with the validation error.
func codeAssistPropose(ctx context.Context, llm model.LLM, draft *process.Pack, request string) CodeAssistResponse {
	ctx, cancel := context.WithTimeout(ctx, codeAssistTimeout)
	defer cancel()
	data, err := process.PackYAML(draft)
	if err != nil {
		return CodeAssistResponse{Error: err.Error()}
	}
	contents := []*genai.Content{{Role: "user", Parts: []*genai.Part{{Text: codeAssistPrompt(string(data), request)}}}}
	last := CodeAssistResponse{Error: "the model gave no proposal"}
	for attempt := 0; attempt < codeAssistAttempts; attempt++ {
		text, err := codeAssistGenerate(ctx, llm, contents)
		if err != nil {
			return CodeAssistResponse{Error: "the model failed: " + err.Error()}
		}
		prop, perr := codeParseAssist(text)
		if errors.Is(perr, errCodeAssistRefused) {
			// A deliberate "cannot do this" is the answer, not a mistake to retry.
			return CodeAssistResponse{Error: prop.Summary, Summary: prop.Summary}
		}
		if perr == nil {
			last = codeAssistApply(draft, prop)
			if last.OK {
				return last
			}
		} else {
			last = CodeAssistResponse{Error: perr.Error()}
		}
		contents = append(contents,
			&genai.Content{Role: "model", Parts: []*genai.Part{{Text: text}}},
			&genai.Content{Role: "user", Parts: []*genai.Part{{Text: "That proposal is invalid: " + last.Error + "\nReply again with the corrected JSON only."}}},
		)
	}
	return last
}

func codeAssistGenerate(ctx context.Context, llm model.LLM, contents []*genai.Content) (string, error) {
	req := &model.LLMRequest{
		Contents: contents,
		Config:   &genai.GenerateContentConfig{Temperature: genai.Ptr(float32(0)), MaxOutputTokens: 8000},
	}
	var text strings.Builder
	for resp, err := range llm.GenerateContent(ctx, req, false) {
		if err != nil {
			return "", err
		}
		if resp != nil && resp.Content != nil {
			for _, part := range resp.Content.Parts {
				if !part.Thought {
					text.WriteString(part.Text)
				}
			}
		}
	}
	return text.String(), nil
}

// errCodeAssistRefused means the model declined the change (no changes,
// with its reason as the summary).
var errCodeAssistRefused = errors.New("the model declined the change")

func codeParseAssist(text string) (*codeAssistProposal, error) {
	s := text
	if i, j := strings.Index(s, "{"), strings.LastIndex(s, "}"); i >= 0 && j > i {
		s = s[i : j+1]
	}
	var p codeAssistProposal
	dec := json.NewDecoder(strings.NewReader(s))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("the reply is not a proposal: %v", err)
	}
	if len(p.Changes) == 0 {
		if strings.TrimSpace(p.Summary) != "" {
			return &p, errCodeAssistRefused
		}
		return nil, errors.New("the proposal has no changes")
	}
	return &p, nil
}

func codeAssistPrompt(packYAML, request string) string {
	return `You edit a Factory process: a team of AI agents run by an Orchestrator.
The process is data. Roles are the agents. Kinds are the kinds of work items; each
kind has an owner role. Rules constrain the Orchestrator (it decides the order
itself within them). Gates make a person approve a kind's result before the
kinds the gate blocks may start. Flags are request conditions a classifier
detects (for example "the request changes the UI"); a requires rule with
whenFlag applies only when the condition holds.

How work is placed in the flow:
- "X comes after Y": a requires rule {type: requires, kind: X, needs: [Y]}.
- A kind with review: true is a review of code changes and comes after work kinds
  (work: true). A review kind's owner reports a verdict.
- "X must happen in every run": add X to the allDone list of the
  deliver_requires rule (update_rule with the rule's index, keeping its
  other fields), and say in the playbook when to create X items.
- "X needs approval": set_gate {kind: X, documents: [the file X produces],
  blocks: [the kinds that must wait], riskAtLeast: low|medium|high for a
  risk-based approval, approver: a label}.
- The Orchestrator only creates the kinds its playbook mentions or the user
  asks for, so for a new kind also append_playbook with one short line saying
  when to create it.

The YAML below uses snake_case keys; your JSON uses camelCase (when_flag →
whenFlag, all_done → allDone, risk_at_least → riskAtLeast, owns_docs → ownsDocs).

Reply with JSON only, no prose:
{"summary": "<one sentence>", "changes": [<op>, ...]}
Ops (JSON field names are camelCase):
- {"op":"add_role","role":{"id","name","description","instructions","ownsDocs"?,"capabilities"?,"toolGroups"?}}
- {"op":"update_role","id":"<role>","role":{<fields to change>}}
- {"op":"remove_role","id":"<role>"}
- {"op":"add_kind","kind":{"id":"ABC","label","prefix":"ABC","owner":"<role>","produces"?:"file.md","work"?:true,"review"?:true}}
- {"op":"update_kind","id":"<kind>","kind":{<fields to change>}}
- {"op":"remove_kind","id":"<kind>"}
- {"op":"add_rule","rule":{"type":"requires","kind","needs":[...],"whenFlag"?,"satisfiedByPrior"?,"reason"?}}
- {"op":"update_rule","index":<n>,"rule":{<the whole rule>}}
- {"op":"remove_rule","index":<n>}
- {"op":"set_gate","gate":{"kind","documents"?,"blocks":[...],"riskAtLeast"?,"approver"?,"reason"?}}
- {"op":"remove_gate","id":"<kind>"}
- {"op":"add_flag","flag":{"id":"snake_case","description":"<plain condition>"}}
- {"op":"update_flag","id":"<flag>","flag":{"description"}}
- {"op":"append_playbook","text":"<guidance for the Orchestrator>"}
Rule indexes refer to the rules list as it is before your changes and after
earlier ops in your list. Kind ids and prefixes are 2-6 capital letters.
Role and flag ids are lowercase. Make only the change asked for. If the
request cannot be done with these ops, reply {"summary":"<why>","changes":[]}.

The process (YAML):
` + packYAML + `
Change requested:
` + request
}
