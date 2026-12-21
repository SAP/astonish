// code_checklist.go — the environment step's setup checklist.
//
// setup_checklist lets the agent show, before it acts, the concrete steps it
// intends to take to set up the environment, and tick them off as it works.
// The checklist is an agent.PlanSnapshot so Studio renders it with the
// existing plan checklist widget, but it lives under its own session state
// key and plan_id: the real plan runtime (astonish_plan_snapshot) never sees
// it, and it never gates execution. Its lifecycle is always "executing" or
// "completed", which hides the plan Approve button.
//
// Live: each change is emitted as subtask_progress / plan_snapshot.
// Restore: projectSessionMessages overlays the latest snapshot stored under
// CodeSetupChecklistStateKey. Both read the same snapshot.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/store"
)

// CodeSetupChecklistStateKey is the session state key of the setup
// checklist. Deliberately not agent.PlanSnapshotStateKey.
const CodeSetupChecklistStateKey = "astonish_setup_checklist"

// CodeChecklistStatus is the state of one checklist item.
type CodeChecklistStatus string

const (
	CodeChecklistPending CodeChecklistStatus = "pending"
	CodeChecklistRunning CodeChecklistStatus = "running"
	CodeChecklistDone    CodeChecklistStatus = "done"
	CodeChecklistFailed  CodeChecklistStatus = "failed"
	CodeChecklistSkipped CodeChecklistStatus = "skipped"
)

const (
	codeChecklistMaxItems = 40
	codeChecklistMaxTitle = 160
	codeChecklistMaxNote  = 400
	codeChecklistMaxGoal  = 160
	codeChecklistSkipped  = "skipped"
)

var codeChecklistIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)

// CodeChecklistItem is one planned setup action.
type CodeChecklistItem struct {
	ID     string `json:"id" jsonschema:"Short stable id, lowercase letters, digits and dashes (e.g. install-go)."`
	Title  string `json:"title" jsonschema:"What will be done, concrete (e.g. Install Go 1.26.1, Run make build-all, Start daemon on :9393)."`
	Detail string `json:"detail,omitempty" jsonschema:"Optional exact command or extra detail."`
}

// CodeChecklistUpdate changes the status of one item.
type CodeChecklistUpdate struct {
	ID     string              `json:"id" jsonschema:"Id of the item to update."`
	Status CodeChecklistStatus `json:"status" jsonschema:"pending, running, done, failed or skipped."`
	Note   string              `json:"note,omitempty" jsonschema:"Short outcome note (why it failed or was skipped, what was found)."`
}

// CodeChecklistArgs are the setup_checklist arguments.
type CodeChecklistArgs struct {
	Title   string                `json:"title,omitempty" jsonschema:"Optional checklist title."`
	Items   []CodeChecklistItem   `json:"items,omitempty" jsonschema:"The full list of planned steps, in order. Replaces the list; items whose id already existed keep their status."`
	Updates []CodeChecklistUpdate `json:"updates,omitempty" jsonschema:"Status changes for existing items."`
}

// codeChecklistPlanIDPrefix prefixes every setup checklist plan_id.
const codeChecklistPlanIDPrefix = "setup-checklist-"

// isCodeChecklistPlanID reports whether a plan_id belongs to a setup
// checklist rather than a real plan.
func isCodeChecklistPlanID(id string) bool { return strings.HasPrefix(id, codeChecklistPlanIDPrefix) }

func codeChecklistPlanStatus(s CodeChecklistStatus) string {
	switch s {
	case CodeChecklistRunning:
		return "running"
	case CodeChecklistDone, CodeChecklistSkipped:
		return "complete"
	case CodeChecklistFailed:
		return "failed"
	}
	return "pending"
}

func codeChecklistValidate(args CodeChecklistArgs) error {
	if len(args.Items) == 0 && len(args.Updates) == 0 && strings.TrimSpace(args.Title) == "" {
		return fmt.Errorf("pass items, updates or a title")
	}
	if len(args.Items) > codeChecklistMaxItems {
		return fmt.Errorf("at most %d items", codeChecklistMaxItems)
	}
	if len([]rune(args.Title)) > codeChecklistMaxGoal {
		return fmt.Errorf("title is longer than %d characters", codeChecklistMaxGoal)
	}
	seen := map[string]bool{}
	for _, it := range args.Items {
		if !codeChecklistIDRe.MatchString(it.ID) {
			return fmt.Errorf("item id %q must be lowercase letters, digits and dashes", it.ID)
		}
		if seen[it.ID] {
			return fmt.Errorf("duplicate item id %q", it.ID)
		}
		seen[it.ID] = true
		if strings.TrimSpace(it.Title) == "" {
			return fmt.Errorf("item %q needs a title", it.ID)
		}
		if len([]rune(it.Title)) > codeChecklistMaxTitle {
			return fmt.Errorf("item %q title is longer than %d characters", it.ID, codeChecklistMaxTitle)
		}
		if len([]rune(it.Detail)) > codeChecklistMaxNote {
			return fmt.Errorf("item %q detail is longer than %d characters", it.ID, codeChecklistMaxNote)
		}
	}
	for _, u := range args.Updates {
		switch u.Status {
		case CodeChecklistPending, CodeChecklistRunning, CodeChecklistDone, CodeChecklistFailed, CodeChecklistSkipped:
		default:
			return fmt.Errorf("item %q: status must be pending, running, done, failed or skipped", u.ID)
		}
		if len([]rune(u.Note)) > codeChecklistMaxNote {
			return fmt.Errorf("item %q note is longer than %d characters", u.ID, codeChecklistMaxNote)
		}
	}
	return nil
}

// codeChecklistSnapshot applies args to the previous checklist (nil for the
// first call) and returns the next snapshot.
func codeChecklistSnapshot(prev *agent.PlanSnapshot, args CodeChecklistArgs, sessionID, repo string) (agent.PlanSnapshot, error) {
	if err := codeChecklistValidate(args); err != nil {
		return agent.PlanSnapshot{}, err
	}
	var s agent.PlanSnapshot
	if prev != nil {
		s = prev.Clone()
	}
	s.PlanID = codeChecklistPlanIDPrefix + sessionID
	s.Revision = 1
	s.Sequence++
	if t := strings.TrimSpace(args.Title); t != "" {
		s.Goal = t
	}
	if s.Goal == "" {
		s.Goal = "Set up the environment"
		if repo != "" {
			s.Goal += " — " + repo
		}
	}
	if len(args.Items) > 0 {
		old := map[string]agent.PlanStepInfo{}
		for _, st := range s.Steps {
			old[st.Name] = st
		}
		steps := make([]agent.PlanStepInfo, 0, len(args.Items))
		for _, it := range args.Items {
			st := agent.PlanStepInfo{Name: it.ID, Description: strings.TrimSpace(it.Title), Details: strings.TrimSpace(it.Detail), Status: "pending"}
			if o, ok := old[it.ID]; ok {
				st.Status, st.Evidence = o.Status, o.Evidence
			}
			steps = append(steps, st)
		}
		s.Steps = steps
	}
	for _, u := range args.Updates {
		i := -1
		for k := range s.Steps {
			if s.Steps[k].Name == u.ID {
				i = k
			}
		}
		if i < 0 {
			return agent.PlanSnapshot{}, fmt.Errorf("unknown item %q: send items first", u.ID)
		}
		s.Steps[i].Status = codeChecklistPlanStatus(u.Status)
		note := strings.TrimSpace(u.Note)
		if u.Status == CodeChecklistSkipped {
			note = strings.TrimSpace(codeChecklistSkipped + ": " + note)
			note = strings.TrimSuffix(note, ":")
		}
		s.Steps[i].Evidence = note
	}
	if len(s.Steps) == 0 {
		return agent.PlanSnapshot{}, fmt.Errorf("the checklist has no items yet: send items")
	}
	s.Document.PlanID, s.Document.Revision, s.Document.Sequence = s.PlanID, s.Revision, s.Sequence
	s.Document.Lifecycle = agent.PlanLifecycleExecuting
	allDone := true
	for _, st := range s.Steps {
		if st.Status != "complete" {
			allDone = false
		}
	}
	if allDone {
		s.Document.Lifecycle = agent.PlanLifecycleCompleted
	}
	return s, nil
}

// decodeChecklistSnapshot decodes a stored checklist.
func decodeChecklistSnapshot(value any) (agent.PlanSnapshot, bool) {
	if value == nil {
		return agent.PlanSnapshot{}, false
	}
	return decodePlanSnapshot(value)
}

// codeChecklistSink persists checklist snapshots in the session and emits them.
type codeChecklistSink struct {
	svc       session.Service
	app, user string
	sessionID string
	repo      string
	emit      func(string, map[string]any)
}

// current returns the stored checklist, if any.
func (k *codeChecklistSink) current(ctx context.Context) (*agent.PlanSnapshot, *session.GetResponse, error) {
	resp, err := k.svc.Get(ctx, &session.GetRequest{AppName: k.app, UserID: k.user, SessionID: k.sessionID})
	if err != nil {
		return nil, nil, err
	}
	if resp == nil || resp.Session == nil {
		return nil, nil, fmt.Errorf("session not found")
	}
	if v, err := resp.Session.State().Get(CodeSetupChecklistStateKey); err == nil {
		if s, ok := decodeChecklistSnapshot(v); ok {
			return &s, resp, nil
		}
	}
	return nil, resp, nil
}

// apply builds the next snapshot from args, stores it and emits it.
func (k *codeChecklistSink) apply(ctx context.Context, args CodeChecklistArgs) (agent.PlanSnapshot, error) {
	prev, resp, err := k.current(ctx)
	if err != nil {
		return agent.PlanSnapshot{}, err
	}
	s, err := codeChecklistSnapshot(prev, args, k.sessionID, k.repo)
	if err != nil {
		return agent.PlanSnapshot{}, err
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return agent.PlanSnapshot{}, err
	}
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		return agent.PlanSnapshot{}, err
	}
	event := &session.Event{ID: fmt.Sprintf("%s-%d", s.PlanID, s.Sequence), Author: "system", Timestamp: time.Now(), Actions: session.EventActions{StateDelta: map[string]any{CodeSetupChecklistStateKey: value}}}
	if err := k.svc.AppendEvent(ctx, resp.Session, event); err != nil {
		return agent.PlanSnapshot{}, err
	}
	if k.emit != nil {
		k.emit("subtask_progress", planSnapshotData(redactPlanSnapshot(s, credentials.RedactorFromContext(ctx))))
	}
	return s, nil
}

func codeChecklistResult(s agent.PlanSnapshot) map[string]any {
	done := 0
	for _, st := range s.Steps {
		if st.Status == "complete" {
			done++
		}
	}
	return map[string]any{"ok": true, "items": len(s.Steps), "done": done, "lifecycle": s.Document.Lifecycle}
}

// codeChecklistTools returns setup_checklist for environment step sessions
// (nil otherwise).
func codeChecklistTools(r *http.Request, sessionID string, sink *codeChecklistSink) []tool.Tool {
	if sink == nil || sink.svc == nil {
		return nil
	}
	p, step, ok := codeSetupStepForSession(r.Context(), codeProjectStore(r), sessionID)
	if !ok || step != store.CodeSetupEnvironment {
		return nil
	}
	if sink.repo == "" {
		sink.repo = p.RepoName
	}
	t, err := functiontool.New(functiontool.Config{
		Name: "setup_checklist",
		Description: "Show and track the environment setup checklist in the chat. " +
			"Before installing or building anything, call it with `items`: the concrete steps you plan (exact toolchain versions, the project's own Make/CLI setup commands, one item per service with its port, the recipe files). " +
			"Then ask the user with ask_user whether the list is right, and call it again with `items` to apply their edits. " +
			"While working, call it with `updates` to mark each item running before it starts and done, failed or skipped (with a short note) after. It is a progress view, not an approval gate.",
	}, func(ctx tool.Context, args CodeChecklistArgs) (map[string]any, error) {
		s, err := sink.apply(ctx, args)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		return codeChecklistResult(s), nil
	})
	if err != nil {
		return nil
	}
	return []tool.Tool{t}
}

// CodeSessionTestChecklistHandler handles POST /api/code/sessions/{id}/_checklist
// (test-only): it applies setup_checklist args to the session, so the smoke
// harness can prove persistence and restore without an LLM.
func CodeSessionTestChecklistHandler(w http.ResponseWriter, r *http.Request) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	var args CodeChecklistArgs
	if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
		respondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	svc, _ := codeSessionServices(r)
	if svc == nil {
		respondError(w, http.StatusServiceUnavailable, errCodeSessionStore.Error())
		return
	}
	sink := &codeChecklistSink{svc: svc, app: CodeCloudAppName, user: effectiveUserID(r), sessionID: m.ID}
	if p, _, ok := codeSetupStepForSession(r.Context(), codeProjectStore(r), m.ID); ok {
		sink.repo = p.RepoName
	}
	s, err := sink.apply(r.Context(), args)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"snapshot": s, "result": codeChecklistResult(s)})
}
