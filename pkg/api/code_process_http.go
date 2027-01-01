package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"google.golang.org/adk/model"

	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// HTTP surface and view of Code Cloud process runs (code_process.go).

type CodeProcessFile struct {
	Path   string `json:"path"`
	Exists *bool  `json:"exists"`
}

type CodeProcessPackRole struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Instructions is the role's brief: what it does and how. Tool groups
	// stay server-side (the Bot's Lead chooses them).
	Instructions string `json:"instructions,omitempty"`
	// Provider and Model are the role's chosen LLM (empty: Default).
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}

type CodeProcessPackKind struct {
	ID            string `json:"id"`
	Label         string `json:"label"`
	Prefix        string `json:"prefix"`
	Owner         string `json:"owner,omitempty"`
	Work          bool   `json:"work,omitempty"`
	Review        bool   `json:"review,omitempty"`
	Clarification bool   `json:"clarification,omitempty"`
}

type CodeProcessPackView struct {
	ID      string                `json:"id"`
	Name    string                `json:"name"`
	Version string                `json:"version"`
	Digest  string                `json:"digest"`
	Roles   []CodeProcessPackRole `json:"roles"`
	Kinds   []CodeProcessPackKind `json:"kinds"`
	Rules   string                `json:"rules"`
	Gates   []CodeProcessPackGate `json:"gates"`
}

// CodeProcessPackGate is one approval gate the pack declares.
type CodeProcessPackGate struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"`
	Documents   []string `json:"documents"`
	RiskAtLeast string   `json:"riskAtLeast,omitempty"`
	Approver    string   `json:"approver,omitempty"`
	Blocks      []string `json:"blocks"`
}

// CodeProcessGateDocView is one document of a raised gate. Changed: an
// approval exists and this document differs from it; New: nothing was
// approved yet.
type CodeProcessGateDocView struct {
	Path    string `json:"path"`
	Exists  bool   `json:"exists"`
	Changed bool   `json:"changed,omitempty"`
	New     bool   `json:"new,omitempty"`
	// Truncated: the snapshot shows only the start of the document (the
	// approval still covers the whole file).
	Truncated bool `json:"truncated,omitempty"`
}

// CodeProcessGateView is a raised approval gate.
type CodeProcessGateView struct {
	ID        string                   `json:"id"`
	Spec      string                   `json:"spec"`
	Kind      string                   `json:"kind"`
	KindLabel string                   `json:"kindLabel"`
	Item      string                   `json:"item,omitempty"`
	Status    string                   `json:"status"`
	Reason    string                   `json:"reason"`
	Approver  string                   `json:"approver"`
	Blocks    []string                 `json:"blocks"`
	Documents []CodeProcessGateDocView `json:"documents"`
	RaisedAt  time.Time                `json:"raisedAt"`
	DecidedAt *time.Time               `json:"decidedAt,omitempty"`
	Feedback  string                   `json:"feedback,omitempty"`
}

func kindStrings(ks []process.KindID) []string {
	out := make([]string, len(ks))
	for i, k := range ks {
		out[i] = string(k)
	}
	return out
}

func codeGateView(run *process.Run, g *process.Gate) CodeProcessGateView {
	v := CodeProcessGateView{ID: g.ID, Spec: g.Spec, Kind: string(g.Kind), KindLabel: run.Pack.KindLabel(g.Kind), Item: g.Item,
		Status: string(g.Status), Reason: g.Reason, Approver: g.Approver, Blocks: kindStrings(g.Blocks),
		Documents: []CodeProcessGateDocView{}, RaisedAt: g.RaisedAt, DecidedAt: g.DecidedAt, Feedback: g.Feedback}
	approved := map[string]string{}
	a := run.Approvals[g.Spec]
	if a != nil {
		for _, d := range a.Docs {
			approved[d.Name] = d.Hash
		}
	}
	for _, d := range g.Docs {
		dv := CodeProcessGateDocView{Path: d.Path, Exists: d.Exists, Truncated: d.Truncated}
		if a == nil {
			dv.New = true
		} else if h, ok := approved[d.Name]; !ok || h != d.Hash {
			dv.Changed = true
		}
		v.Documents = append(v.Documents, dv)
	}
	return v
}

type CodeProcessItemView struct {
	// External is set on Bot items handled outside the team (another Bot,
	// a Code Cloud run); Code Cloud items never have it.
	External *process.ExternalRef `json:"external,omitempty"`
	ID       string               `json:"id"`
	Kind     string               `json:"kind"`
	Title    string               `json:"title"`
	Detail   string               `json:"detail,omitempty"`
	Owner    string               `json:"owner"`
	Status   string               `json:"status"`
	Parent   string               `json:"parent,omitempty"`
	// Work is a Bot item's work label (Code Cloud items never have one).
	Work    string            `json:"work,omitempty"`
	Docs    []CodeProcessFile `json:"docs"`
	Loops   int               `json:"loops"`
	Answer  string            `json:"answer,omitempty"`
	Verdict string            `json:"verdict,omitempty"`
	// Interrupts counts Orchestrator interrupts of the item's handoffs.
	Interrupts int `json:"interrupts,omitempty"`
}

// CodeProcessProgressView is the latest sample of a running role turn.
type CodeProcessProgressView struct {
	Actions   []string  `json:"actions"`
	Changes   string    `json:"changes,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type CodeProcessRoleView struct {
	SessionID string `json:"sessionId,omitempty"`
	// Sessions and Work are a Bot role's session per work and its current
	// work (Code Cloud roles never have them).
	Sessions map[string]string `json:"sessions,omitempty"`
	Work     string            `json:"work,omitempty"`
	Status   string            `json:"status"`
	Usage    process.Usage     `json:"usage"`
	Turns    int               `json:"turns"`
}

type CodeProcessHandoffView struct {
	ID    string   `json:"id"`
	Role  string   `json:"role"`
	Items []string `json:"items"`
	// Work is a Bot handoff's work (Code Cloud handoffs never have one).
	Work      string     `json:"work,omitempty"`
	Status    string     `json:"status"`
	Attempt   int        `json:"attempt"`
	At        time.Time  `json:"at"`
	StartedAt *time.Time `json:"startedAt,omitempty"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
	Report    string     `json:"report,omitempty"`
	Summary   string     `json:"summary,omitempty"`
	Error     string     `json:"error,omitempty"`
	Created   []string   `json:"created,omitempty"`
	// Interrupted: the last attempt was cut off by a server restart and the
	// handoff re-runs; Recoveries counts such restarts.
	Interrupted bool `json:"interrupted,omitempty"`
	Recoveries  int  `json:"recoveries,omitempty"`
	// ElapsedSeconds and Progress describe a running turn. Redirect is the
	// Orchestrator's pending correction, Redirects how often it redirected
	// this handoff, StopRequested the mode of an interrupt not applied yet.
	ElapsedSeconds int                      `json:"elapsedSeconds,omitempty"`
	Progress       *CodeProcessProgressView `json:"progress,omitempty"`
	Redirects      int                      `json:"redirects,omitempty"`
	Redirect       string                   `json:"redirect,omitempty"`
	StopRequested  string                   `json:"stopRequested,omitempty"`
	StopReason     string                   `json:"stopReason,omitempty"`
}

type CodeProcessRunView struct {
	ID      string              `json:"id"`
	Version int                 `json:"version"`
	Pack    CodeProcessPackView `json:"pack"`
	// Gates are the raised approval gates (all, in order); PendingGates
	// counts those waiting for the user; Risk the highest risk reported.
	Gates        []CodeProcessGateView          `json:"gates"`
	PendingGates int                            `json:"pendingGates"`
	Risk         string                         `json:"risk,omitempty"`
	Request      string                         `json:"request"`
	Track        string                         `json:"track"`
	Flags        []string                       `json:"flags"`
	Feature      string                         `json:"feature"`
	FeatureDir   string                         `json:"featureDir"`
	Branch       string                         `json:"branch,omitempty"`
	Status       string                         `json:"status"`
	WaitingUser  bool                           `json:"waitingUser"`
	Items        []CodeProcessItemView          `json:"items"`
	Roles        map[string]CodeProcessRoleView `json:"roles"`
	Handoffs     []CodeProcessHandoffView       `json:"handoffs"`
	LastRefusal  *process.RuleError             `json:"lastRefusal,omitempty"`
	Refusals     []process.RuleError            `json:"refusals"`
	Inbox        int                            `json:"inbox"`
	OrchTurns    int                            `json:"orchTurns"`
	Usage        process.Usage                  `json:"usage"`
	Error        string                         `json:"error,omitempty"`
	PRURL        string                         `json:"prUrl,omitempty"`
	Delivered    bool                           `json:"delivered"`
	Standalone   bool                           `json:"standalone"`
	StartedAt    time.Time                      `json:"startedAt"`
	UpdatedAt    time.Time                      `json:"updatedAt"`
	FinishedAt   *time.Time                     `json:"finishedAt,omitempty"`
	// RecoveredAt / Recoveries: the run was continued after a server
	// restart. InterruptReason says why an interrupted run cannot continue
	// by itself.
	RecoveredAt     *time.Time `json:"recoveredAt,omitempty"`
	Recoveries      int        `json:"recoveries,omitempty"`
	InterruptReason string     `json:"interruptReason,omitempty"`
	// Works are a Bot run's works with their derived status and progress
	// (active first, newest activity first). Code Cloud runs have none.
	Works []CodeProcessWorkView `json:"works,omitempty"`
	// WorkCleanups are deleted works (Bots) whose files are not removed yet:
	// retried in the background, or blocked until the user dismisses them.
	WorkCleanups []CodeProcessWorkCleanupView `json:"workCleanups,omitempty"`
	// ArtifactsDir is the folder agents save into (Bots: outputs/<work>/).
	ArtifactsDir string `json:"artifactsDir,omitempty"`
	// Dossier summarizes the last delivery; FromConversation marks a run
	// that took over the session's conversation (the transcript itself is
	// never sent to the client).
	Dossier          *process.Dossier `json:"dossier,omitempty"`
	FromConversation bool             `json:"fromConversation,omitempty"`
}

// CodeProcessWorkView is one work of a Bot run.
type CodeProcessWorkView struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Status    string    `json:"status"`
	Open      int       `json:"open"`
	Done      int       `json:"done"`
	Total     int       `json:"total"`
	Roles     []string  `json:"roles"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// CodeProcessWorkCleanupView is a deleted work whose files are not removed
// yet (Bots).
type CodeProcessWorkCleanupView struct {
	Work      string     `json:"work"`
	Attempts  int        `json:"attempts,omitempty"`
	LastError string     `json:"lastError,omitempty"`
	NextAt    *time.Time `json:"nextAt,omitempty"`
	Blocked   bool       `json:"blocked,omitempty"`
}

// codeWorkViews lists a run's works for the view (nil for runs without works).
func codeWorkViews(run *process.Run) []CodeProcessWorkView {
	if !run.WorksRequired && len(run.Works) == 0 {
		return nil
	}
	out := []CodeProcessWorkView{}
	for _, w := range run.WorkSummaries() {
		roles := make([]string, len(w.Roles))
		for i, r := range w.Roles {
			roles[i] = string(r)
		}
		out = append(out, CodeProcessWorkView{ID: w.ID, Title: w.Title, Status: string(w.Status), Open: w.Open, Done: w.Done,
			Total: w.Total, Roles: roles, CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt})
	}
	return out
}

type CodeProcessHistoryItem struct {
	ID         string           `json:"id"`
	Request    string           `json:"request"`
	Status     string           `json:"status"`
	PRURL      string           `json:"prUrl,omitempty"`
	FinishedAt *time.Time       `json:"finishedAt,omitempty"`
	Dossier    *process.Dossier `json:"dossier,omitempty"`
}

type CodeProcessView struct {
	Run     *CodeProcessRunView      `json:"run"`
	History []CodeProcessHistoryItem `json:"history"`
}

// codeEffectiveStatus reports a running run whose driver lost its lease as
// interrupted (without writing it).
func codeEffectiveStatus(run *process.Run, rec *store.CodeProcessRecord, now time.Time) process.RunStatus {
	if run.Status == process.RunRunning && !codeLeaseLive(rec, now) {
		return process.RunInterrupted
	}
	return run.Status
}

func codeHistoryItem(raw json.RawMessage) (CodeProcessHistoryItem, bool) {
	var h CodeProcessHistoryItem
	return h, json.Unmarshal(raw, &h) == nil && h.ID != ""
}

func codeProcessViewOf(rec *store.CodeProcessRecord, run *process.Run, standalone bool, exists func([]string) map[string]bool) CodeProcessView {
	view := CodeProcessView{History: []CodeProcessHistoryItem{}}
	if rec != nil {
		if run == nil && len(rec.Run) > 0 {
			// A legacy current run is shown as history only.
			if h, ok := codeHistoryItem(rec.Run); ok {
				view.History = append(view.History, h)
			}
		}
		for _, raw := range rec.History {
			if h, ok := codeHistoryItem(raw); ok {
				view.History = append(view.History, h)
			}
		}
	}
	if run == nil {
		return view
	}
	var paths []string
	for _, it := range run.Items {
		for _, d := range it.Docs {
			paths = append(paths, run.FeatureDir+"/"+d)
		}
	}
	var have map[string]bool
	if exists != nil && len(paths) > 0 {
		have = exists(paths)
	}
	status := codeEffectiveStatus(run, rec, time.Now())
	v := &CodeProcessRunView{
		ID: run.ID, Version: run.Version, Request: run.Request, Track: string(run.Track), Flags: codeRunFlags(run),
		Feature: run.Feature, FeatureDir: run.FeatureDir, Branch: run.Branch, Status: string(status),
		WaitingUser: status == process.RunWaitingUser, Items: []CodeProcessItemView{}, Roles: map[string]CodeProcessRoleView{},
		Handoffs: []CodeProcessHandoffView{}, LastRefusal: run.LastRefusal, Refusals: append([]process.RuleError{}, run.Refusals...),
		Inbox: len(run.Inbox), OrchTurns: run.OrchTurns, Usage: run.Usage, Error: run.Error, PRURL: run.PRURL,
		Delivered: run.Delivered, Standalone: standalone, StartedAt: run.StartedAt, UpdatedAt: run.UpdatedAt, FinishedAt: run.FinishedAt,
		RecoveredAt: run.RecoveredAt, Recoveries: run.Recoveries,
		Gates: []CodeProcessGateView{}, PendingGates: len(run.PendingGates()), Risk: string(run.Risk),
		Dossier: run.Dossier, FromConversation: run.FromConversation || run.Conversation != "",
	}
	for i := range run.Gates {
		v.Gates = append(v.Gates, codeGateView(run, &run.Gates[i]))
	}
	if run.Status == process.RunInterrupted {
		v.InterruptReason = run.Error
	}
	v.Works = codeWorkViews(run)
	if v.Works != nil {
		v.ArtifactsDir = run.Pack.ArtifactsDir()
		for _, c := range run.WorkCleanups {
			v.WorkCleanups = append(v.WorkCleanups, CodeProcessWorkCleanupView{Work: c.Work, Attempts: c.Attempts,
				LastError: c.LastError, NextAt: c.NextAt, Blocked: c.Blocked})
		}
	}
	v.Pack = CodeProcessPackView{ID: run.PackID, Name: run.Pack.Name, Version: run.PackVersion, Digest: run.PackDigest,
		Roles: []CodeProcessPackRole{}, Kinds: []CodeProcessPackKind{}, Rules: process.RulesSummary(&run.Pack), Gates: []CodeProcessPackGate{}}
	for i := range run.Pack.Gates {
		g := &run.Pack.Gates[i]
		v.Pack.Gates = append(v.Pack.Gates, CodeProcessPackGate{ID: g.ID, Kind: string(g.Kind), Documents: run.Pack.GateDocs(g),
			RiskAtLeast: string(g.RiskAtLeast), Approver: g.Approver, Blocks: kindStrings(run.Pack.GateBlocks(g))})
	}
	for _, r := range run.Pack.Roles {
		v.Pack.Roles = append(v.Pack.Roles, CodeProcessPackRole{ID: string(r.ID), Name: r.Name, Description: r.Description, Instructions: strings.TrimSpace(r.Instructions),
			Provider: r.Provider, Model: r.Model})
	}
	for _, k := range run.Pack.Kinds {
		v.Pack.Kinds = append(v.Pack.Kinds, CodeProcessPackKind{ID: string(k.ID), Label: k.Label, Prefix: k.Prefix, Owner: string(k.Owner),
			Work: k.Work, Review: k.Review, Clarification: k.Clarification})
	}
	for _, it := range run.Items {
		iv := CodeProcessItemView{ID: it.ID, Kind: string(it.Kind), Title: it.Title, Detail: it.Detail, Owner: string(it.Owner),
			Status: string(it.Status), Parent: it.Parent, Docs: []CodeProcessFile{}, Loops: it.Loops, Answer: it.Answer, Verdict: string(it.Verdict),
			Interrupts: it.Interrupts, External: it.External, Work: it.Work}
		for _, d := range it.Docs {
			p := run.FeatureDir + "/" + d
			f := CodeProcessFile{Path: p}
			if have != nil {
				ok := have[p]
				f.Exists = &ok
			}
			iv.Docs = append(iv.Docs, f)
		}
		v.Items = append(v.Items, iv)
	}
	for id, rs := range run.Roles {
		if rs != nil {
			v.Roles[string(id)] = CodeProcessRoleView{SessionID: rs.SessionID, Sessions: rs.Sessions, Work: rs.Work, Status: string(rs.Status), Usage: rs.Usage, Turns: rs.Turns}
		}
	}
	for _, h := range run.Handoffs {
		hv := CodeProcessHandoffView{ID: h.ID, Role: string(h.Role), Items: h.Items, Work: h.Work, Status: string(h.Status), Attempt: h.Attempt,
			At: h.At, StartedAt: h.StartedAt, EndedAt: h.EndedAt, Error: h.Error, Created: h.Created,
			Interrupted: h.Interrupted, Recoveries: h.Recoveries, Redirects: h.Redirects, Redirect: h.Redirect}
		if h.Status == process.HandoffRunning && h.StartedAt != nil {
			hv.ElapsedSeconds = int(time.Since(*h.StartedAt).Seconds())
		}
		if p := h.Progress; p != nil {
			hv.Progress = &CodeProcessProgressView{Actions: append([]string{}, p.Actions...), Changes: p.Changes, UpdatedAt: p.UpdatedAt}
		}
		if h.StopRequest != nil {
			hv.StopRequested = string(h.StopRequest.Mode)
			hv.StopReason = h.StopRequest.Reason
		}
		if h.Report != nil {
			hv.Report, hv.Summary = string(h.Report.Status), codeClip(h.Report.Summary, 500)
		}
		v.Handoffs = append(v.Handoffs, hv)
	}
	view.Run = v
	return view
}

// --- handlers ----------------------------------------------------------------

func registerCodeProcessRoutes(router *mux.Router) {
	router.HandleFunc("/api/code/sessions/{id}/process", CodeProcessGetHandler).Methods(http.MethodGet)
	router.HandleFunc("/api/code/sessions/{id}/process", CodeProcessStartHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/code/sessions/{id}/process/input", CodeProcessInputHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/code/sessions/{id}/process/pause", CodeProcessPauseHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/code/sessions/{id}/process/continue", CodeProcessContinueHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/code/sessions/{id}/process/cancel", CodeProcessCancelHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/code/sessions/{id}/process/gates/{gid}", CodeProcessGateGetHandler).Methods(http.MethodGet)
	router.HandleFunc("/api/code/sessions/{id}/process/gates/{gid}", CodeProcessGateDecideHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/code/process/packs", CodeProcessPacksHandler).Methods(http.MethodGet)
	if codeTestRoutesEnabled() {
		// Test-only stand-in for the Orchestrator's process_interrupt tool.
		router.HandleFunc("/api/code/sessions/{id}/process/_interrupt", CodeProcessTestInterruptHandler).Methods(http.MethodPost)
		// Test-only: seed a chat message (escalation smoke stages).
		router.HandleFunc("/api/code/sessions/{id}/_message", CodeTestSeedMessageHandler).Methods(http.MethodPost)
	}
}

// CodeProcessTestInterruptHandler handles POST .../process/_interrupt (test
// routes only): the same operation as the process_interrupt tool.
func CodeProcessTestInterruptHandler(w http.ResponseWriter, r *http.Request) {
	if !codeTestRoutesEnabled() {
		http.NotFound(w, r)
		return
	}
	c, ok := codeProcessResolve(w, r)
	if !ok {
		return
	}
	var body struct {
		Handoff string `json:"handoff"`
		Mode    string `json:"mode"`
		Reason  string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil || body.Handoff == "" {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if c.ps == nil {
		respondError(w, http.StatusConflict, "no process run in this session")
		return
	}
	refusal, err := codeOpInterrupt(r.Context(), c.ps, c.meta.ID, body.Handoff, body.Mode, body.Reason)
	switch {
	case err != nil:
		respondError(w, http.StatusConflict, err.Error())
	case refusal != nil:
		respondJSON(w, http.StatusConflict, codeRefusalResult(refusal))
	default:
		codeRespondProcess(w, r, c)
	}
}

// codeProcessGateFeedbackMax caps the user's request-changes feedback (in
// characters); the body cap leaves room for 4-byte characters and JSON
// escaping, so a long feedback gets the "too long" message.
const (
	codeProcessGateFeedbackMax = 4000
	codeProcessGateBodyMax     = 32 << 10
)

// CodeProcessGateGetHandler handles GET .../process/gates/{gid}: the gate
// and, per document, its snapshot and the currently approved text.
func CodeProcessGateGetHandler(w http.ResponseWriter, r *http.Request) {
	c, ok := codeProcessResolve(w, r)
	if !ok {
		return
	}
	run, _, err := codeLoadRun(r.Context(), c.ps, c.meta.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var g *process.Gate
	if run != nil {
		g = run.Gate(mux.Vars(r)["gid"])
	}
	if g == nil {
		respondError(w, http.StatusNotFound, "unknown gate")
		return
	}
	respondJSON(w, http.StatusOK, codeGateDetail(run, g))
}

// CodeProcessGateDocDetail is one gated document's snapshot and the
// currently approved text (empty when nothing was approved).
type CodeProcessGateDocDetail struct {
	Path         string `json:"path"`
	Exists       bool   `json:"exists"`
	Text         string `json:"text"`
	ApprovedText string `json:"approvedText"`
	// Truncated: text (or approvedText) is only the start of the document.
	Truncated bool `json:"truncated,omitempty"`
}

// CodeProcessGateDetail is the body of GET .../process/gates/{gid}.
type CodeProcessGateDetail struct {
	Gate      CodeProcessGateView        `json:"gate"`
	Documents []CodeProcessGateDocDetail `json:"documents"`
}

func codeGateDetail(run *process.Run, g *process.Gate) CodeProcessGateDetail {
	approved := map[string]process.GateDoc{}
	if a := run.Approvals[g.Spec]; a != nil {
		for _, d := range a.Docs {
			approved[d.Name] = d
		}
	}
	out := CodeProcessGateDetail{Gate: codeGateView(run, g), Documents: []CodeProcessGateDocDetail{}}
	for _, d := range g.Docs {
		a := approved[d.Name]
		out.Documents = append(out.Documents, CodeProcessGateDocDetail{Path: d.Path, Exists: d.Exists, Text: d.Text, ApprovedText: a.Text,
			Truncated: d.Truncated || a.Truncated})
	}
	return out
}

// CodeProcessGateDecideHandler handles POST .../process/gates/{gid}: the
// session owner approves a gate or requests changes with feedback. This is
// the only way a gate is decided; no tool or model turn reaches it.
func CodeProcessGateDecideHandler(w http.ResponseWriter, r *http.Request) {
	c, ok := codeProcessResolve(w, r)
	if !ok {
		return
	}
	run, status, msg := codeDecideGateRequest(r.Context(), c.ps, c.meta.ID, mux.Vars(r)["gid"], http.MaxBytesReader(w, r.Body, codeProcessGateBodyMax), effectiveUserID(r))
	if status != http.StatusOK {
		respondError(w, status, msg)
		return
	}
	// The decision wakes a waiting run. Its driver runs in the container;
	// when that is stopped, the run stays running until the session is
	// resumed or the recovery sweep picks it up (as for a user message).
	if run.Status == process.RunRunning && c.running {
		codeStartDriver(r, c.meta.ID)
	}
	codeRespondProcess(w, r, c)
}

// codeDecideGateRequest decodes a gate decision and applies it. It returns
// the updated run and 200, or the HTTP status and message of the refusal.
func codeDecideGateRequest(ctx context.Context, ps store.CodeProjectStore, sessionID, gateID string, body io.Reader, by string) (*process.Run, int, string) {
	var req struct {
		Decision string `json:"decision"`
		Feedback string `json:"feedback"`
	}
	if err := json.NewDecoder(body).Decode(&req); err != nil {
		return nil, http.StatusBadRequest, "invalid request body"
	}
	approve := false
	switch req.Decision {
	case "approve":
		approve = true
	case "request_changes":
	default:
		return nil, http.StatusBadRequest, "decision must be approve or request_changes"
	}
	if utf8.RuneCountInString(req.Feedback) > codeProcessGateFeedbackMax {
		return nil, http.StatusBadRequest, fmt.Sprintf("feedback is too long (at most %d characters)", codeProcessGateFeedbackMax)
	}
	if ps == nil {
		return nil, http.StatusConflict, "no process run in this session"
	}
	run, err := codeOpDecideGate(ctx, ps, sessionID, gateID, approve, req.Feedback, by)
	switch {
	case errors.Is(err, process.ErrUnknownGate):
		return nil, http.StatusNotFound, err.Error()
	case errors.Is(err, process.ErrGateDecided), errors.Is(err, process.ErrInvalidTransition), errors.Is(err, process.ErrGateItemBusy):
		return nil, http.StatusConflict, err.Error()
	case errors.Is(err, process.ErrFeedbackRequired):
		return nil, http.StatusBadRequest, err.Error()
	case err != nil:
		return nil, http.StatusInternalServerError, err.Error()
	case run == nil:
		return nil, http.StatusConflict, "no process run in this session"
	}
	return run, http.StatusOK, ""
}

// codePackListInfo is a pack in the packs listing.
type codePackListInfo struct {
	process.PackInfo
	Builtin bool `json:"builtin,omitempty"`
}

// CodeProcessPacksHandler handles GET /api/code/process/packs: the packs a
// run can use (id, name, tracks) and the default id. With ?projectId= it
// lists only the processes that project offers and its default.
func CodeProcessPacksHandler(w http.ResponseWriter, r *http.Request) {
	infos, err := codePackSourceFor(r).List(r.Context())
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defaultID := process.DefaultPackID
	var project *store.CodeProject
	if pid := strings.TrimSpace(r.URL.Query().Get("projectId")); pid != "" {
		ps := codeProjectStore(r)
		if ps == nil {
			respondError(w, http.StatusServiceUnavailable, codeProjectStoreMissing)
			return
		}
		p, err := ps.GetProject(r.Context(), pid)
		if errors.Is(err, store.ErrCodeProjectNotFound) || (err == nil && p == nil) {
			respondError(w, http.StatusNotFound, "Project not found")
			return
		}
		if err != nil {
			respondError(w, http.StatusInternalServerError, err.Error())
			return
		}
		project = p
	}
	builtin := map[string]bool{}
	for _, id := range process.BuiltinIDs() {
		builtin[id] = true
	}
	out := []codePackListInfo{}
	for _, in := range infos {
		if project != nil && !project.Process.Offers(in.ID) {
			continue
		}
		out = append(out, codePackListInfo{PackInfo: in, Builtin: builtin[in.ID]})
	}
	if project != nil {
		defaultID = codeProjectDefaultPackID(project, out)
	}
	respondJSON(w, http.StatusOK, map[string]any{"packs": out, "defaultPackId": defaultID})
}

// codeProjectDefaultPackID is the project's default process among offered:
// its configured default, else the built-in default when offered, else the
// first offered process.
func codeProjectDefaultPackID(p *store.CodeProject, offered []codePackListInfo) string {
	has := func(id string) bool {
		for _, o := range offered {
			if o.ID == id {
				return true
			}
		}
		return false
	}
	if id := strings.TrimSpace(p.Process.PackID); id != "" && has(id) {
		return id
	}
	if has(process.DefaultPackID) || len(offered) == 0 {
		return process.DefaultPackID
	}
	return offered[0].ID
}

// codeProcessCtx resolves the owned session, its store and sandbox state.
type codeProcessCtx struct {
	meta    *codeSessionMeta
	ps      store.CodeProjectStore
	pool    sandbox.ToolNodePool
	running bool
}

func codeProcessResolve(w http.ResponseWriter, r *http.Request) (*codeProcessCtx, bool) {
	m, ok := getCodeSessionMeta(w, r, mux.Vars(r)["id"])
	if !ok {
		return nil, false
	}
	c := &codeProcessCtx{meta: m, ps: codeProjectStore(r)}
	if pool, err := codeSandboxPool(r); err == nil {
		c.pool = pool
		if state, err := pool.GetBackend().SessionState(r.Context(), m.ID); err == nil && state == sandbox.SessionStateRunning {
			c.running = true
		}
	}
	return c, true
}

func (c *codeProcessCtx) exists(ctx context.Context) func([]string) map[string]bool {
	if !c.running || c.pool == nil {
		return nil
	}
	return func(paths []string) map[string]bool {
		ws := codeWorkspace(c.pool)
		var script strings.Builder
		script.WriteString("cd " + shellQuote(ws) + " || exit 0\n")
		for _, p := range paths {
			script.WriteString("if [ -s " + shellQuote(p) + " ]; then echo 1; else echo 0; fi\n")
		}
		out, _, err := codeExecScript(ctx, c.pool.GetBackend(), c.meta.ID, script.String())
		if err != nil {
			return nil
		}
		lines := strings.Fields(out)
		have := map[string]bool{}
		for i, p := range paths {
			have[p] = i < len(lines) && lines[i] == "1"
		}
		return have
	}
}

// CodeProcessGetHandler handles GET /api/code/sessions/{id}/process.
func CodeProcessGetHandler(w http.ResponseWriter, r *http.Request) {
	c, ok := codeProcessResolve(w, r)
	if !ok {
		return
	}
	if c.ps == nil {
		respondJSON(w, http.StatusOK, CodeProcessView{History: []CodeProcessHistoryItem{}})
		return
	}
	run, rec, err := codeLoadRun(r.Context(), c.ps, c.meta.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), codeExecTimeout)
	defer cancel()
	respondJSON(w, http.StatusOK, codeProcessViewOf(rec, run, codeBoundProject(r, c.meta.ID) == nil, c.exists(ctx)))
}

type codeProcessStartRequest struct {
	Request  string `json:"request"`
	Track    string `json:"track,omitempty"`
	PackID   string `json:"packId,omitempty"`
	Scripted bool   `json:"scripted,omitempty"`
	// Flags and Script are test-only (scripted runs).
	Flags  []string        `json:"flags,omitempty"`
	Script json.RawMessage `json:"script,omitempty"`
	// Gates "off" ignores the pack's approval gates (test-only, scripted
	// runs).
	Gates string `json:"gates,omitempty"`
	// FromConversation takes over the session's chat conversation ("Take
	// it from here"); request is then optional.
	FromConversation bool `json:"fromConversation,omitempty"`
	// Provider and Model pin the session's Factory-mode model (the
	// Orchestrator and roles without an explicit model use it).
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}

// codePersistFactoryPin stores the start request's provider/model as the
// session's Factory pin. No-op when neither is set; failures are logged.
func codePersistFactoryPin(r *http.Request, sessionID string, req codeProcessStartRequest) {
	p, m := strings.TrimSpace(req.Provider), strings.TrimSpace(req.Model)
	if p == "" && m == "" {
		return
	}
	if err := persistSessionModePin(r, sessionID, store.ModelModeFactory, p, m); err != nil {
		slog.Warn("code process: persist factory model pin", "session", sessionID, "provider", p, "model", m, "error", err)
	}
}

// codeCheckGatesOption validates the test-only gates option: "off" is
// accepted only for scripted runs (which need test routes).
func codeCheckGatesOption(gates string, scripted bool) error {
	switch {
	case gates == "":
		return nil
	case gates != "off":
		return errors.New(`gates must be "off" or omitted`)
	case !scripted:
		return errors.New("gates:off requires a scripted run")
	}
	return nil
}

// errCodePackNotOffered means the project does not offer the process.
var errCodePackNotOffered = errors.New("not available in this project")

// codeResolvePack picks the pack: the request's id, then the project's,
// then the default. A project only runs the processes it offers.
func codeResolvePack(r *http.Request, reqID string, project *store.CodeProject) (*process.Pack, error) {
	id := strings.TrimSpace(reqID)
	if id == "" && project != nil {
		id = strings.TrimSpace(project.Process.PackID)
	}
	if id == "" {
		id = process.DefaultPackID
	}
	if project != nil && !project.Process.Offers(id) {
		return nil, fmt.Errorf("process %q is %w", id, errCodePackNotOffered)
	}
	p, err := codePackSourceFor(r).Pack(r.Context(), id)
	if errors.Is(err, process.ErrUnknownPack) && project != nil && strings.TrimSpace(reqID) == "" {
		// The project names a process that was deleted (or no longer loads).
		return nil, fmt.Errorf("this project's default process %q no longer exists; choose another on the project page: %w", id, err)
	}
	return p, err
}

// CodeProcessStartHandler handles POST /api/code/sessions/{id}/process.
func CodeProcessStartHandler(w http.ResponseWriter, r *http.Request) {
	c, ok := codeProcessResolve(w, r)
	if !ok {
		return
	}
	var req codeProcessStartRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, codeProcessRequestMax+64<<10)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Request = strings.TrimSpace(req.Request)
	if (req.Request == "" && !req.FromConversation) || len(req.Request) > codeProcessRequestMax {
		respondError(w, http.StatusBadRequest, fmt.Sprintf("request is required (at most %d bytes)", codeProcessRequestMax))
		return
	}
	scripted, err := codeProcessScripted(req.Scripted)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !scripted && (len(req.Flags) > 0 || len(req.Script) > 0) {
		respondError(w, http.StatusBadRequest, "flags and script are only accepted for scripted runs")
		return
	}
	if err := codeCheckGatesOption(req.Gates, scripted); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if c.ps == nil {
		respondError(w, http.StatusServiceUnavailable, "process runs need the team store")
		return
	}
	id := c.meta.ID
	if _, isRole := codeRoleMain(r, id); isRole {
		respondError(w, http.StatusForbidden, errCodeRoleSessionForbidden)
		return
	}
	conversation := ""
	if req.FromConversation {
		conv, last, ok, err := codeConversationTranscript(r, id)
		switch {
		case err != nil:
			respondError(w, http.StatusInternalServerError, "load conversation: "+err.Error())
			return
		case !ok:
			respondError(w, http.StatusBadRequest, "this session has no conversation to take over")
			return
		}
		conversation = conv
		if req.Request == "" {
			req.Request = codeClipRunes(last, 2000)
		}
	}
	project := codeBoundProject(r, id)
	pack, err := codeResolvePack(r, req.PackID, project)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Track != "" && !pack.HasTrack(process.TrackID(req.Track)) {
		var names []string
		for _, t := range pack.Tracks {
			names = append(names, string(t.ID))
		}
		respondError(w, http.StatusBadRequest, "track must be one of: "+strings.Join(names, ", "))
		return
	}
	var script json.RawMessage
	if scripted {
		script = req.Script
		if len(script) == 0 {
			script = codeDefaultScript(pack)
		}
		if _, err := codeParseScript(script); err != nil {
			respondError(w, http.StatusBadRequest, "script: "+err.Error())
			return
		}
	}
	if !c.running {
		respondError(w, http.StatusPreconditionFailed, "start or resume the session first")
		return
	}
	if codeRunnerActive(id) {
		respondError(w, http.StatusConflict, "the agent is working")
		return
	}
	if project == nil {
		if err := c.ps.EnsureStandaloneBinding(r.Context(), id, effectiveUserID(r)); err != nil {
			respondError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	codePersistFactoryPin(r, id, req)
	rec, err := c.ps.GetProcess(r.Context(), id)
	if err != nil || rec == nil {
		respondError(w, http.StatusInternalServerError, fmt.Sprintf("load process: %v", err))
		return
	}
	prev, err := codeDecodeRun(rec)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if prev != nil && !prev.Status.Terminal() {
		respondError(w, http.StatusConflict, "a process run is already running; continue or cancel it first")
		return
	}

	track, flags := process.TrackID(req.Track), map[process.FlagID]bool{}
	if scripted {
		for _, f := range req.Flags {
			flags[process.FlagID(f)] = true
		}
	} else {
		var llm model.LLM
		if cm := GetChatManager(); cm.components != nil {
			llm = cm.components.LLM
		}
		ct, cf := codeClassifyRequest(r.Context(), llm, pack, req.Request)
		flags = cf
		if track == "" {
			track = ct
		}
	}
	if track == "" {
		track = pack.Tracks[0].ID
	}

	base := store.CodeProcessDefaultBase
	if project != nil {
		base = project.Process.Base()
	}
	backend := c.pool.GetBackend()
	ws := codeWorkspace(c.pool)
	ctx, cancel := context.WithTimeout(r.Context(), codeExecTimeout)
	defer cancel()
	feature := rec.Feature
	if feature == "" {
		feature = process.UniqueSlug(process.Slug(req.Request), func(s string) bool {
			_, code, err := codeExecScript(ctx, backend, id, "[ -e "+shellQuote(strings.TrimRight(ws, "/")+"/"+base+"/"+s)+" ]")
			return err == nil && code == 0
		})
	}
	featureDir, err := process.FeatureDir(base, feature)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	branch := ""
	if project != nil {
		branch = process.Branch(feature)
		out, code, err := codeExecScript(ctx, backend, id, "cd "+shellQuote(ws)+" && git checkout -q -B "+shellQuote(branch))
		if err != nil || code != 0 {
			respondError(w, http.StatusInternalServerError, fmt.Sprintf("switch to %s: %s %v", branch, strings.TrimSpace(out), err))
			return
		}
	}
	run := process.NewRun(pack, uuid.NewString(), req.Request, track, flags, feature, time.Now())
	run.FeatureDir, run.Branch, run.Scripted, run.Script = featureDir, branch, scripted, script
	run.GatesOff = req.Gates == "off"
	run.Conversation, run.FromConversation = conversation, conversation != ""
	run.OrchPending = true
	// The owner lets a server continue the run after its pod died
	// (code_process_recover.go).
	owner := &process.RunOwner{UserID: effectiveUserID(r)}
	if tc := store.TenantContextFrom(r.Context()); tc != nil {
		owner.OrgSlug, owner.TeamSlug = tc.OrgSlug, tc.TeamSlug
	}
	run.Owner = owner
	if ref, ok := codeRunRequesterFrom(r.Context()); ok {
		// A Bot asked for this run (code_request): it is told the result.
		run.Requesters = append(run.Requesters, ref)
	}
	if prev != nil {
		codeCarryOver(prev, run)
	}

	next := *rec
	next.Feature = feature
	if len(rec.Run) > 0 && string(rec.Run) != "null" {
		next.History = append([]json.RawMessage{rec.Run}, rec.History...)
		if len(next.History) > codeProcessHistoryMax {
			next.History = next.History[:codeProcessHistoryMax]
		}
	}
	if err := codeSaveRun(r.Context(), c.ps, id, &next, run); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, store.ErrCodeProcessConflict) {
			status = http.StatusConflict
		}
		respondError(w, status, err.Error())
		return
	}
	codeStartDriver(r, id)
	codeTouchActivity(r, id)
	respondJSON(w, http.StatusAccepted, codeProcessViewOf(&next, run, project == nil, nil))
}

// codeCarryOver keeps what a session's earlier run established: kinds done
// in a delivery satisfy "prior" requirements, and role sessions (with their
// memory) carry over when the pack is the same.
func codeCarryOver(prev, run *process.Run) {
	for k, v := range prev.Prior {
		if v && run.Pack.Kind(k) != nil {
			run.Prior[k] = true
		}
	}
	if prev.Delivered {
		for _, it := range prev.Items {
			if it.Status == process.ItemDone && run.Pack.Kind(it.Kind) != nil {
				run.Prior[it.Kind] = true
			}
		}
	}
	if prev.PackID != run.PackID {
		return
	}
	for rid, rs := range prev.Roles {
		if cur := run.Roles[rid]; cur != nil && rs != nil {
			cur.SessionID = rs.SessionID
		}
	}
}

// CodeProcessInputHandler handles POST .../process/input: a message for
// the Orchestrator. It reopens a delivered run and wakes a waiting one.
func CodeProcessInputHandler(w http.ResponseWriter, r *http.Request) {
	c, ok := codeProcessResolve(w, r)
	if !ok {
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, codeProcessInputMax+1<<10)).Decode(&body); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	body.Text = strings.TrimSpace(body.Text)
	if body.Text == "" {
		respondError(w, http.StatusBadRequest, "text is required")
		return
	}
	if len(body.Text) > codeProcessInputMax {
		respondError(w, http.StatusRequestEntityTooLarge, "input is too long")
		return
	}
	if c.ps == nil {
		respondError(w, http.StatusConflict, "no process run in this session")
		return
	}
	// A lease taken to recover a driverless run is kept until the driver
	// below starts (or released when none does).
	_, held := codeRecoverStaleRunHeld(r.Context(), c.ps, c.meta.ID)
	defer held.release()
	full, closed := false, false
	run, _, err := codeUpdateRun(r.Context(), c.ps, c.meta.ID, func(run *process.Run) (bool, error) {
		full, closed = false, false
		if run.Status == process.RunDelivered {
			_ = run.Reopen()
		}
		if run.Status.Terminal() {
			closed = true
			return false, nil
		}
		if len(run.Inbox) >= codeProcessInboxMax {
			full = true
			return false, nil
		}
		_ = run.Wake()
		run.Inbox = append(run.Inbox, body.Text)
		return true, nil
	})
	switch {
	case err != nil:
		respondError(w, http.StatusInternalServerError, err.Error())
	case run == nil || closed:
		respondError(w, http.StatusConflict, "no process run in progress")
	case full:
		respondError(w, http.StatusRequestEntityTooLarge, "too many queued inputs")
	default:
		if run.Status == process.RunRunning && c.running && codeStartDriver(r, c.meta.ID) {
			held.handOver() // the driver holds the lease now
		}
		respondJSON(w, http.StatusOK, map[string]any{"queued": len(run.Inbox)})
	}
}

// codeWaitStopped waits for the main and role runners to finish.
func codeWaitStopped(mainID string, run *process.Run, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for _, id := range codeRunSessionIDs(mainID, run) {
		for codeRunnerActive(id) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
	}
}

// codePauseProcessRun pauses a running or waiting run and stops its turns
// (the Orchestrator's and every role's). It reports whether a run paused.
func codePauseProcessRun(r *http.Request, sessionID string) (bool, error) {
	ps := codeProjectStore(r)
	if ps == nil {
		return false, nil
	}
	paused := false
	run, _, err := codeUpdateRun(r.Context(), ps, sessionID, func(run *process.Run) (bool, error) {
		paused = run.Pause() == nil
		return paused, nil
	})
	if paused {
		codeStopRunners(sessionID, run)
		codeWaitStopped(sessionID, run, 15*time.Second)
	}
	return paused, err
}

// codeResumeProcessRun continues a paused or interrupted run (or a running
// one whose driver lost its lease) with this request's context.
func codeResumeProcessRun(r *http.Request, sessionID string) (*process.Run, error) {
	ps := codeProjectStore(r)
	if ps == nil {
		return nil, nil
	}
	resumed := false
	// Taking the lease does not change the run's CAS revision, so a lease
	// check inside the update could pass after another pod took the run
	// over. Take the lease first instead; the driver started below keeps it.
	leased := codeTakeStaleLease(r.Context(), ps, sessionID)
	run, _, err := codeUpdateRun(r.Context(), ps, sessionID, func(run *process.Run) (bool, error) {
		resumed = false
		now := time.Now()
		if run.Status == process.RunRunning {
			// A running run whose driver died: recover it in place, under
			// the lease taken below (a live lease means a driver runs it).
			if !leased {
				return false, nil
			}
			run.Recover(now)
			resumed = true
			return true, nil
		}
		if run.Resume() != nil {
			return false, nil
		}
		run.Recover(now)
		resumed = true
		return true, nil
	})
	if err == nil && resumed {
		codeStartDriver(r, sessionID)
	} else if leased {
		_ = ps.ReleaseProcessLease(context.WithoutCancel(r.Context()), sessionID, codeProcessOwner)
	}
	return run, err
}

// CodeProcessPauseHandler handles POST .../process/pause.
func CodeProcessPauseHandler(w http.ResponseWriter, r *http.Request) {
	c, ok := codeProcessResolve(w, r)
	if !ok {
		return
	}
	paused, err := codePauseProcessRun(r, c.meta.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !paused {
		respondError(w, http.StatusConflict, "no running process run")
		return
	}
	codeRespondProcess(w, r, c)
}

// CodeProcessContinueHandler handles POST .../process/continue.
func CodeProcessContinueHandler(w http.ResponseWriter, r *http.Request) {
	c, ok := codeProcessResolve(w, r)
	if !ok {
		return
	}
	if !c.running {
		respondError(w, http.StatusPreconditionFailed, "resume the session first")
		return
	}
	run, err := codeResumeProcessRun(r, c.meta.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if run == nil || run.Status != process.RunRunning {
		respondError(w, http.StatusConflict, "no paused or interrupted process run")
		return
	}
	codeRespondProcess(w, r, c)
}

// CodeProcessCancelHandler handles POST .../process/cancel.
func CodeProcessCancelHandler(w http.ResponseWriter, r *http.Request) {
	c, ok := codeProcessResolve(w, r)
	if !ok {
		return
	}
	if c.ps == nil {
		respondError(w, http.StatusConflict, "no process run in this session")
		return
	}
	cancelled := false
	run, _, err := codeUpdateRun(r.Context(), c.ps, c.meta.ID, func(run *process.Run) (bool, error) {
		cancelled = run.Cancel(time.Now()) == nil
		return cancelled, nil
	})
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !cancelled {
		respondError(w, http.StatusConflict, "no process run in progress")
		return
	}
	codeStopRunners(c.meta.ID, run)
	codeRespondProcess(w, r, c)
}

func codeRespondProcess(w http.ResponseWriter, r *http.Request, c *codeProcessCtx) {
	run, rec, err := codeLoadRun(r.Context(), c.ps, c.meta.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, codeProcessViewOf(rec, run, codeBoundProject(r, c.meta.ID) == nil, nil))
}

// codeProcessBlocksIdle reports whether a session's process run is being
// driven (the idle sweep must not pause it). Role turns run under the same
// driver lease.
func codeProcessBlocksIdle(ctx context.Context, ps store.CodeProjectStore, sessionID string) bool {
	run, rec, err := codeLoadRun(ctx, ps, sessionID)
	if err != nil || run == nil || run.Status != process.RunRunning {
		return false
	}
	now := time.Now()
	if codeLeaseLive(rec, now) {
		return true
	}
	// A run whose driver just died is about to be recovered by the sweep:
	// do not pause its container meanwhile.
	return rec != nil && rec.LeaseUntil != nil && now.Sub(*rec.LeaseUntil) < 2*codeProcessLeaseTTL
}

// codeSessionProcessSummary reports a session's non-terminal run (nil when
// there is none). One record read per session view.
func codeSessionProcessSummary(ctx context.Context, ps store.CodeProjectStore, sessionID string) *CodeSessionProcessSummary {
	run, rec, err := codeLoadRun(ctx, ps, sessionID)
	if err != nil || run == nil || run.Status.Terminal() {
		return nil
	}
	sum := &CodeSessionProcessSummary{Status: string(codeEffectiveStatus(run, rec, time.Now())), Open: run.OpenItems(), Total: len(run.Items),
		Gates: len(run.PendingGates())}
	if run.Status == process.RunInterrupted {
		sum.Reason = run.Error
	}
	for _, it := range run.Items {
		if it.Status == process.ItemDone {
			sum.Done++
		}
	}
	return sum
}

// --- user turns --------------------------------------------------------------

// codeProcessTurnContext is the Orchestrator contract added to a main
// session's turn while it has an open run ("" otherwise, and for role
// sessions).
func codeProcessTurnContext(r *http.Request, sessionID string) string {
	if tr, ok := codeTurnRoleFrom(r.Context()); ok && tr.Role != "" {
		return ""
	}
	if _, isRole := codeRoleMain(r, sessionID); isRole {
		return ""
	}
	run, _, err := codeLoadRun(r.Context(), codeProjectStore(r), sessionID)
	if err != nil || run == nil || !run.Status.Open() {
		return ""
	}
	return codeOrchestratorSystemContext(run)
}

// codeProcessBeforeUserTurn reopens a delivered run when the user writes to
// the Orchestrator, so the turn has the process tools. It returns a function
// that undoes the reopen (for a turn rejected before it starts), or nil when
// nothing was reopened.
func codeProcessBeforeUserTurn(r *http.Request, sessionID string) func() {
	if _, server := codeTurnRoleFrom(r.Context()); server || sessionID == "" {
		return nil
	}
	ps := codeProjectStore(r)
	if ps == nil {
		return nil
	}
	if _, isRole := codeRoleMain(r, sessionID); isRole {
		return nil
	}
	// A running run whose driver died is recovered first, so this turn
	// sees the real board (and the recovery notices), not stale "active"
	// work. The lease taken for that is kept for the whole turn (no other
	// pod's sweep may start an Orchestrator turn in this session meanwhile)
	// and handed to the driver that starts after it (codeProcessAfterUserTurn).
	_, held := codeRecoverStaleRunHeld(r.Context(), ps, sessionID)
	codeParkUserTurnLease(sessionID, held)
	epoch, reopened := 0, false
	_, _, _ = codeUpdateRun(r.Context(), ps, sessionID, func(run *process.Run) (bool, error) {
		reopened = run.Reopen() == nil
		epoch = run.Epoch
		return reopened, nil
	})
	if !reopened && held == nil {
		return nil
	}
	ctx := context.WithoutCancel(r.Context())
	return func() {
		// The turn was rejected before it started: give the lease up.
		codeClaimUserTurnLease(sessionID).release()
		if reopened {
			_, _, _ = codeUpdateRun(ctx, ps, sessionID, func(run *process.Run) (bool, error) {
				return run.RevertReopen(epoch, time.Now()) == nil, nil
			})
		}
	}
}

// codeProcessAfterUserTurn restarts the driver, with this user request's
// context, once the user's own turn in a session with an open run ends.
func codeProcessAfterUserTurn(r *http.Request, sessionID string, runner *ChatRunner) {
	// The lease a recovery before this turn took (if any) stays held until
	// the driver below takes it over, or is released when none starts.
	held := codeClaimUserTurnLease(sessionID)
	if _, server := codeTurnRoleFrom(r.Context()); server || runner == nil {
		held.release()
		return
	}
	ps := codeProjectStore(r)
	run, _, err := codeLoadRun(r.Context(), ps, sessionID)
	if err != nil || run == nil || !run.Status.Open() {
		held.release()
		return
	}
	tc := newCodeTurnContext(r)
	go func() {
		defer held.release() // no-op once handed over
		for !runner.IsDone() {
			time.Sleep(100 * time.Millisecond)
		}
		// Wake a waiting run, or drive a running one whose driver died.
		cur, rec, err := codeUpdateRun(tc.ctx, ps, sessionID, func(cur *process.Run) (bool, error) {
			return cur.Wake() == nil, nil
		})
		if err != nil || cur == nil || cur.Status != process.RunRunning {
			return
		}
		if rec != nil && codeLeaseLive(rec, time.Now()) && rec.LeaseOwner != codeProcessOwner {
			return // another pod drives it
		}
		if codeShuttingDown() {
			return
		}
		if err := ps.AcquireProcessLease(tc.ctx, sessionID, codeProcessOwner, time.Now().Add(codeProcessLeaseTTL)); err != nil {
			return
		}
		held.handOver()
		codeDriveProcess(tc, sessionID)
	}()
}

// codeRecoverStaleRun applies Recover to a running run whose lease is dead
// (its driver died), without starting a driver. It reports whether it did.
func codeRecoverStaleRun(ctx context.Context, ps store.CodeProjectStore, sessionID string) bool {
	recovered, held := codeRecoverStaleRunHeld(ctx, ps, sessionID)
	held.release()
	return recovered
}

// codeHeldLease is a run lease this process took outside a driver and keeps
// renewed until it is handed to a driver (handOver) or given up (release).
// Both are idempotent; a nil lease does nothing.
type codeHeldLease struct {
	once      sync.Once
	ps        store.CodeProjectStore
	sessionID string
	stopHold  func()
}

func (h *codeHeldLease) end(release bool) {
	if h == nil {
		return
	}
	h.once.Do(func() {
		h.stopHold()
		if release {
			_ = h.ps.ReleaseProcessLease(context.Background(), h.sessionID, codeProcessOwner)
		}
	})
}

// release gives the lease up so any pod's sweep can take the run.
func (h *codeHeldLease) release() { h.end(true) }

// handOver stops renewing; the driver that is about to start (same owner)
// takes the lease over and releases it when it ends.
func (h *codeHeldLease) handOver() { h.end(false) }

// codeRecoverStaleRunHeld is codeRecoverStaleRun that keeps the lease it took
// (renewed) instead of releasing it, so no pod's sweep drives the run until
// the caller hands it to a driver. held is nil when no lease was taken.
func codeRecoverStaleRunHeld(ctx context.Context, ps store.CodeProjectStore, sessionID string) (recovered bool, held *codeHeldLease) {
	if ps == nil {
		return false, nil
	}
	run, _, err := codeLoadRun(ctx, ps, sessionID)
	if err != nil || run == nil || run.Status != process.RunRunning {
		return false, nil
	}
	// The lease is taken before Recover (see codeResumeProcessRun): a pod
	// that has just taken the run over keeps it, and its running turn is
	// never reverted under it.
	if !codeTakeStaleLease(ctx, ps, sessionID) {
		return false, nil
	}
	bg := context.WithoutCancel(ctx)
	_, stopHold := codeHoldLease(bg, ps, sessionID)
	held = &codeHeldLease{ps: ps, sessionID: sessionID, stopHold: stopHold}
	_, _, _ = codeUpdateRun(ctx, ps, sessionID, func(run *process.Run) (bool, error) {
		recovered = false
		if run.Status != process.RunRunning {
			return false, nil
		}
		recovered = run.Recover(time.Now()).Any()
		return recovered, nil
	})
	return recovered, held
}

// codeUserTurnLeases holds, per main session, the lease a user's turn took
// when it found the run without a driver (codeProcessBeforeUserTurn). The
// lease stays with this process for the whole turn, so no other pod's sweep
// starts an Orchestrator turn in the same session meanwhile; the driver that
// starts after the turn (codeProcessAfterUserTurn) takes it over.
var (
	codeUserTurnLeasesMu sync.Mutex
	codeUserTurnLeases   = map[string]*codeHeldLease{}
)

func codeParkUserTurnLease(sessionID string, h *codeHeldLease) {
	if h == nil {
		return
	}
	codeUserTurnLeasesMu.Lock()
	prev := codeUserTurnLeases[sessionID]
	codeUserTurnLeases[sessionID] = h
	codeUserTurnLeasesMu.Unlock()
	prev.handOver() // the same lease, now renewed by h
}

// codeClaimUserTurnLease removes and returns the parked lease (or nil).
func codeClaimUserTurnLease(sessionID string) *codeHeldLease {
	codeUserTurnLeasesMu.Lock()
	defer codeUserTurnLeasesMu.Unlock()
	h := codeUserTurnLeases[sessionID]
	delete(codeUserTurnLeases, sessionID)
	return h
}

// codeTakeStaleLease takes a running run's lease for this process when no
// driver holds it (free or expired). A live lease, including one this
// process holds for its own driver, means the run is being driven.
func codeTakeStaleLease(ctx context.Context, ps store.CodeProjectStore, sessionID string) bool {
	rec, err := ps.GetProcess(ctx, sessionID)
	if err != nil || rec == nil || codeLeaseLive(rec, time.Now()) {
		return false
	}
	return ps.AcquireProcessLease(ctx, sessionID, codeProcessOwner, time.Now().Add(codeProcessLeaseTTL)) == nil
}

// codeDefaultScript is the built-in scripted-run script of pack, or of the
// built-in pack a library pack was forked from (scripted runs are test-only).
func codeDefaultScript(pack *process.Pack) json.RawMessage {
	if s, ok := process.BuiltinScript(pack.ID); ok {
		return s
	}
	if pack.Library != nil {
		if src, _, ok := strings.Cut(pack.Library.ForkedFrom, "@"); ok {
			if s, ok := process.BuiltinScript(src); ok {
				return s
			}
		}
	}
	return nil
}
