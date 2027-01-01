package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/agentteam"
	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

// HTTP surface of a Bot's team run. GET .../team returns the same JSON shape
// as GET /api/code/sessions/{id}/process (CodeProcessView), so the shared UI
// kit renders both.

// BotTeamView is the team run view plus the Bot's proposals and roster.
type BotTeamView struct {
	CodeProcessView
	Proposals []process.RoleProposal `json:"proposals"`
	Events    []process.RunEvent     `json:"events"`
	// Lead is the model of the Lead (the Bot session's Normal pin).
	Lead BotLeadModel `json:"lead"`
}

// BotLeadModel is the Lead's chosen model (empty: Default) and the model it
// resolves to.
type BotLeadModel struct {
	Provider          string `json:"provider"`
	Model             string `json:"model"`
	EffectiveProvider string `json:"effectiveProvider"`
	EffectiveModel    string `json:"effectiveModel"`
}

// botModelBody is the body of the Lead and role model routes.
type botModelBody struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

func registerBotTeamRoutes(router *mux.Router) {
	router.HandleFunc("/api/studio/bots/{id}/team", BotTeamGetHandler).Methods(http.MethodGet)
	router.HandleFunc("/api/studio/bots/{id}/team/pause", BotTeamPauseHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/studio/bots/{id}/team/continue", BotTeamContinueHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/studio/bots/{id}/team/cancel", BotTeamCancelHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/studio/bots/{id}/team/roles/{role}/history", BotRoleHistoryHandler).Methods(http.MethodGet)
	router.HandleFunc("/api/studio/bots/{id}/team/lead/model", BotLeadModelHandler).Methods(http.MethodPut)
	router.HandleFunc("/api/studio/bots/{id}/team/roles/{role}/model", BotRoleModelHandler).Methods(http.MethodPut)
	router.HandleFunc("/api/studio/bots/{id}/team/proposals/{pid}/{decision:approve|reject}", BotProposalDecisionHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/studio/bots/{id}/works/{work}", BotWorkDeleteHandler).Methods(http.MethodDelete)
	router.HandleFunc("/api/studio/bots/{id}/works/{work}/cleanup", BotWorkCleanupDismissHandler).Methods(http.MethodDelete)
	if codeTestRoutesEnabled() {
		// Test-only: a message for the Lead without a model turn, and
		// the user's decision on a role proposal (the card's answer).
		router.HandleFunc("/api/studio/bots/{id}/team/_input", BotTeamTestInputHandler).Methods(http.MethodPost)
		router.HandleFunc("/api/studio/bots/{id}/team/_proposal", BotTeamTestProposalHandler).Methods(http.MethodPost)
		// Test-only stand-in for the Lead's bot_handoff tool.
		router.HandleFunc("/api/studio/bots/{id}/team/_handoff", BotTeamTestHandoffHandler).Methods(http.MethodPost)
	}
}

// botTeamView builds the view of a Bot's team run.
func botTeamView(ctx context.Context, t *botTeam) (BotTeamView, error) {
	view := BotTeamView{CodeProcessView: CodeProcessView{History: []CodeProcessHistoryItem{}}, Proposals: []process.RoleProposal{}, Events: []process.RunEvent{}}
	rec, err := t.stores.Runs.Get(ctx, t.bot.SessionID)
	if err != nil || rec == nil {
		return view, err
	}
	run, err := botDecodeRun(rec)
	if err != nil {
		return view, err
	}
	crec := &store.CodeProcessRecord{Run: rec.Run, History: rec.History, Rev: rec.Rev, LeaseOwner: rec.LeaseOwner, LeaseUntil: rec.LeaseUntil}
	view.CodeProcessView = codeProcessViewOf(crec, run, true, nil)
	if run != nil {
		view.Proposals = append(view.Proposals, run.RoleProposals...)
		view.Events = append(view.Events, run.Events...)
		if view.Run != nil {
			// A Bot run has no pull request or feature folder: artifact
			// paths are relative to the workspace (outputs/<name>).
			for i := range view.Run.Items {
				for j := range view.Run.Items[i].Docs {
					d := &view.Run.Items[i].Docs[j]
					d.Path = run.Pack.ArtifactsDir() + "/" + strings.TrimPrefix(d.Path, run.FeatureDir+"/")
				}
			}
		}
	}
	return view, nil
}

// BotTeamGetHandler handles GET /api/studio/bots/{id}/team.
func BotTeamGetHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	botRespondTeam(w, r, t)
}

func botRespondTeam(w http.ResponseWriter, r *http.Request, t *botTeam) {
	view, err := botTeamView(r.Context(), t)
	if err != nil {
		botInternalError(w, "bot request", err)
		return
	}
	view.Lead = botLeadModel(r, t)
	respondJSON(w, http.StatusOK, view)
}

// botLeadModel reports the Lead's model: the Bot session's Normal pin and
// what it resolves to. Best effort: empty when unavailable.
func botLeadModel(r *http.Request, t *botTeam) BotLeadModel {
	if t == nil || t.bot == nil || t.bot.SessionID == "" {
		return BotLeadModel{}
	}
	ep, em, pp, pm, _ := resolveSessionEffectiveModel(r, t.bot.SessionID, store.ModelModeNormal)
	return BotLeadModel{Provider: pp, Model: pm, EffectiveProvider: ep, EffectiveModel: em}
}

// botDecodeModelBody decodes {provider, model} and checks a named provider
// exists in the resolved config; it writes the error response itself.
func botDecodeModelBody(w http.ResponseWriter, r *http.Request, t *botTeam) (string, string, bool) {
	var body botModelBody
	if err := decodeJSONBody(w, r, &body); err != nil {
		return "", "", false
	}
	p, m := strings.TrimSpace(body.Provider), strings.TrimSpace(body.Model)
	if (p == "") != (m == "") {
		respondError(w, http.StatusBadRequest, "set provider and model together, or both empty for the default")
		return "", "", false
	}
	if p != "" {
		_, _, _, _, providers := resolveSessionEffectiveModel(r, t.bot.SessionID, store.ModelModeNormal)
		if _, ok := providers[p]; !ok {
			respondError(w, http.StatusBadRequest, "unknown provider "+p)
			return "", "", false
		}
	}
	return p, m, true
}

// BotLeadModelHandler handles PUT .../team/lead/model: the Lead's model (the
// Bot session's Normal pin; empty clears to Default). It applies from the
// Lead's next turn.
func BotLeadModelHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	p, m, ok := botDecodeModelBody(w, r, t)
	if !ok {
		return
	}
	if err := persistSessionModePin(r, t.bot.SessionID, store.ModelModeNormal, p, m); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			respondError(w, http.StatusNotFound, "the Bot's session was not found")
			return
		}
		botInternalError(w, "bot lead model", err)
		return
	}
	botRespondTeam(w, r, t)
}

// BotRoleModelHandler handles PUT .../team/roles/{role}/model: an agent's
// model (empty: Default). The stored pack and the open run's frozen copy
// change, so the agent's next turn uses it.
func BotRoleModelHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	id := process.RoleID(mux.Vars(r)["role"])
	cur, err := botPack(r.Context(), t)
	if err != nil {
		botInternalError(w, "bot role model", err)
		return
	}
	if cur.Role(id) == nil {
		respondError(w, http.StatusNotFound, "no such agent")
		return
	}
	p, m, ok := botDecodeModelBody(w, r, t)
	if !ok {
		return
	}
	// The open run keeps a frozen copy of the pack: update it first, so a
	// failure here leaves both copies unchanged (a failed pack write after
	// it only lasts until the next run, which copies the stored pack).
	if _, err := agentteam.Update(r.Context(), t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		rs := run.Pack.Role(id)
		if rs == nil {
			return false, nil
		}
		rs.Provider, rs.Model = p, m
		return true, nil
	}); err != nil {
		botInternalError(w, "bot role model", err)
		return
	}
	if _, err := botUpdatePack(r.Context(), t, func(pk *process.Pack) (*process.Pack, error) {
		return pk.UpdateRole(id, func(rs *process.RoleSpec) { rs.Provider, rs.Model = p, m })
	}, false); err != nil {
		botInternalError(w, "bot role model", err)
		return
	}
	botRespondTeam(w, r, t)
}

// BotTeamPauseHandler handles POST .../team/pause.
func BotTeamPauseHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	paused, err := botPauseRun(r.Context(), t)
	if err != nil {
		botInternalError(w, "bot request", err)
		return
	}
	if !paused {
		respondError(w, http.StatusConflict, "the team is not working")
		return
	}
	botRespondTeam(w, r, t)
}

// BotTeamContinueHandler handles POST .../team/continue: a paused or
// interrupted run continues.
func BotTeamContinueHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	if pool, err := codeSandboxPool(r); err == nil {
		if err := botEnsureContainer(r, pool, t.bot.SessionID); err != nil {
			respondError(w, http.StatusBadGateway, err.Error())
			return
		}
	}
	run, err := botResumeRun(r, t)
	if err != nil {
		botInternalError(w, "bot request", err)
		return
	}
	if run == nil || run.Status != process.RunRunning {
		respondError(w, http.StatusConflict, "nothing to continue")
		return
	}
	botRespondTeam(w, r, t)
}

// BotTeamCancelHandler handles POST .../team/cancel: the open work stops and
// the next message starts a fresh run.
func BotTeamCancelHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	cancelled := false
	run, err := agentteam.Update(r.Context(), t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		cancelled = run.Cancel(time.Now()) == nil
		return cancelled, nil
	})
	if err != nil {
		botInternalError(w, "bot request", err)
		return
	}
	if !cancelled {
		respondError(w, http.StatusConflict, "nothing to cancel")
		return
	}
	codeStopRunners(t.bot.SessionID, run)
	botRespondTeam(w, r, t)
}

// BotRoleHistoryHandler handles GET .../team/roles/{role}/history: the
// role session's transcript (read-only).
func BotRoleHistoryHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	run, _, err := t.runStore().Load(r.Context(), t.bot.SessionID)
	if err != nil || run == nil {
		respondError(w, http.StatusNotFound, "no team run")
		return
	}
	rs := run.Roles[process.RoleID(mux.Vars(r)["role"])]
	sid := ""
	if rs != nil {
		// A Bot role's current work session, else its single session.
		if sid = rs.SessionFor(rs.Work); sid == "" {
			sid = rs.SessionID
		}
	}
	if sid == "" {
		respondJSON(w, http.StatusOK, map[string]any{"sessionId": "", "messages": []any{}})
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"sessionId": sid})
}

// BotProposalDecisionHandler handles POST .../team/proposals/{pid}/{approve|reject}:
// the user decides a role proposal from the Team panel. The Lead is told
// with an ordinary input so it can hand the new specialist work.
func BotProposalDecisionHandler(w http.ResponseWriter, r *http.Request) {
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	approve := mux.Vars(r)["decision"] == "approve"
	p, err := botDecideProposal(r.Context(), t, mux.Vars(r)["pid"], approve)
	if err != nil {
		respondError(w, http.StatusConflict, err.Error())
		return
	}
	verb := "skipped"
	if approve {
		verb = "approved"
	}
	if pool, err := codeSandboxPool(r); err == nil {
		_ = botEnsureContainer(r, pool, t.bot.SessionID)
	}
	if err := botInput(r, t, "**Team** I "+verb+" the proposed "+p.Role.Name+" ("+string(p.Role.ID)+")."); err != nil {
		respondError(w, http.StatusConflict, err.Error())
		return
	}
	botRespondTeam(w, r, t)
}

// BotTeamTestInputHandler handles POST .../team/_input (test routes only).
func BotTeamTestInputHandler(w http.ResponseWriter, r *http.Request) {
	if !codeTestRoutesEnabled() {
		http.NotFound(w, r)
		return
	}
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		respondError(w, http.StatusBadRequest, "text is required")
		return
	}
	// Like a user's message: an idle-paused Bot's computer starts again.
	if pool, err := codeSandboxPool(r); err == nil {
		if err := botEnsureContainer(r, pool, t.bot.SessionID); err != nil {
			respondError(w, http.StatusBadGateway, err.Error())
			return
		}
	}
	if err := botInput(r, t, body.Text); err != nil {
		respondError(w, http.StatusConflict, err.Error())
		return
	}
	botRespondTeam(w, r, t)
}

// BotTeamTestProposalHandler handles POST .../team/_proposal (test routes).
func BotTeamTestProposalHandler(w http.ResponseWriter, r *http.Request) {
	if !codeTestRoutesEnabled() {
		http.NotFound(w, r)
		return
	}
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	var body BotProposalArgs
	if err := decodeJSONBody(w, r, &body); err != nil {
		return
	}
	if _, err := botDecideProposal(r.Context(), t, body.Proposal, strings.EqualFold(body.Decision, "approve")); err != nil {
		respondError(w, http.StatusConflict, err.Error())
		return
	}
	botRespondTeam(w, r, t)
}

// BotTeamTestHandoffHandler handles POST .../team/_handoff (test routes):
// the Lead's bot_handoff without a model turn.
func BotTeamTestHandoffHandler(w http.ResponseWriter, r *http.Request) {
	if !codeTestRoutesEnabled() {
		http.NotFound(w, r)
		return
	}
	t, ok := botFromRequest(w, r)
	if !ok {
		return
	}
	var body struct {
		Bot     string `json:"bot"`
		Request string `json:"request"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		return
	}
	if _, _, err := botHandoff(r.Context(), t, body.Bot, body.Request, true); err != nil {
		respondError(w, http.StatusConflict, err.Error())
		return
	}
	botRespondTeam(w, r, t)
}

// decodeJSONBody decodes a small JSON body or writes 400.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(v); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return err
	}
	return nil
}
