package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"

	"github.com/SAP/astonish/pkg/agentteam"
	"github.com/SAP/astonish/pkg/process"
	providerpkg "github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/store"
)

// Bot team tools: how the Lead grows and edits its team.
//
// team_propose_role records a proposal on the run and shows the ordinary
// ask-user card (Approve / Change / Skip); the user's answer arrives as an
// ordinary message and the Lead then calls team_apply_proposal. Every
// pack write is a digest compare-and-set on the Bot's AgentPack; the run
// adopts new roles with process.Run.AdoptPack (roles are only added).

// BotRoleArgs describes a role.
type BotRoleArgs struct {
	ID              string   `json:"id" jsonschema:"Short lowercase id (letters, digits, - or _), e.g. researcher."`
	Name            string   `json:"name" jsonschema:"Display name, e.g. Researcher."`
	Description     string   `json:"description" jsonschema:"One sentence: what this agent does."`
	Instructions    string   `json:"instructions" jsonschema:"How the agent works: its job, its standards, what it produces."`
	ToolGroups      []string `json:"tool_groups,omitempty" jsonschema:"Optional limit on the tool groups this agent may use (browser, web, files, shell, mcp, memory). Leave empty for all tools; set it only when the user or their process asks to limit this agent."`
	Provider        string   `json:"provider,omitempty" jsonschema:"Optional (team_update_role only): the provider of the agent's model, set only when the user asks to change the agent's model. Leave empty to keep the current one."`
	Model           string   `json:"model,omitempty" jsonschema:"Optional (team_update_role only): the agent's model id, set together with provider only when the user asks. Leave empty to keep the current one."`
	UseDefaultModel bool     `json:"use_default_model,omitempty" jsonschema:"Optional (team_update_role only): true puts the agent back on the default model (provider and model must then be empty)."`
}

// BotProposalArgs answers a role proposal.
type BotProposalArgs struct {
	Proposal string `json:"proposal" jsonschema:"The proposal id (P-n) from team_propose_role."`
	Decision string `json:"decision" jsonschema:"approve or reject, as the user decided."`
}

// BotRemoveRoleArgs removes a role.
type BotRemoveRoleArgs struct {
	ID string `json:"id" jsonschema:"The role id."`
}

var botRoleIDRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,31}$`)

// botAllowedToolGroups are the tool groups a Bot role may name.
var botAllowedToolGroups = []process.ToolGroup{
	process.ToolGroupBrowser, process.ToolGroupWeb, process.ToolGroupFiles,
	process.ToolGroupShell, process.ToolGroupMCP, process.ToolGroupMemory,
}

func (a BotRoleArgs) spec() (process.RoleSpec, error) {
	id := strings.TrimSpace(a.ID)
	if !botRoleIDRe.MatchString(id) {
		return process.RoleSpec{}, fmt.Errorf("id %q must be 2-32 lowercase letters, digits, - or _", a.ID)
	}
	if strings.TrimSpace(a.Name) == "" || strings.TrimSpace(a.Instructions) == "" {
		return process.RoleSpec{}, errors.New("name and instructions are required")
	}
	ok := map[string]bool{}
	for _, g := range botAllowedToolGroups {
		ok[string(g)] = true
	}
	for _, g := range a.ToolGroups {
		if !ok[g] {
			return process.RoleSpec{}, fmt.Errorf("unknown tool group %q (allowed: browser, web, files, shell, mcp, memory)", g)
		}
	}
	return process.RoleSpec{ID: process.RoleID(id), Name: strings.TrimSpace(a.Name), Description: strings.TrimSpace(a.Description),
		Instructions: strings.TrimSpace(a.Instructions), ToolGroups: append([]string(nil), a.ToolGroups...)}, nil
}

// botUpdatePack applies fn to the Bot's pack with a digest CAS (retried on
// conflicts) and adopts the result into the open run.
func botUpdatePack(ctx context.Context, t *botTeam, fn func(*process.Pack) (*process.Pack, error), adopt bool) (*process.Pack, error) {
	for i := 0; i < 8; i++ {
		cur, err := botPack(ctx, t)
		if err != nil {
			return nil, err
		}
		next, err := fn(cur)
		if err != nil {
			return nil, err
		}
		expect := ""
		if data, err := t.stores.Packs.GetPack(ctx, botPackScope(t.bot.ID), cur.ID); err == nil {
			expect = process.StoredDigest(data)
		}
		err = process.SavePack(ctx, t.stores.Packs, botPackScope(t.bot.ID), next, expect)
		if errors.Is(err, process.ErrPackConflict) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if adopt {
			if _, err := agentteam.Update(ctx, t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
				added, err := run.AdoptPack(next)
				return len(added) > 0, err
			}); err != nil {
				return nil, err
			}
		}
		return next, nil
	}
	return nil, process.ErrPackConflict
}

// botProposeRole records a role proposal on the run.
func botProposeRole(ctx context.Context, t *botTeam, spec process.RoleSpec) (*process.RoleProposal, error) {
	cur, err := botPack(ctx, t)
	if err != nil {
		return nil, err
	}
	if cur.Role(spec.ID) != nil {
		return nil, fmt.Errorf("the team already has a %q role", spec.ID)
	}
	if _, err := cur.WithRole(spec); err != nil {
		return nil, err
	}
	var prop process.RoleProposal
	_, err = agentteam.Update(ctx, t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		for _, p := range run.RoleProposals {
			if p.Status == process.ProposalPending && p.Role.ID == spec.ID {
				prop = p
				return false, nil
			}
		}
		prop = process.RoleProposal{ID: fmt.Sprintf("P-%d", len(run.RoleProposals)+1), Role: spec, Status: process.ProposalPending, At: time.Now()}
		run.RoleProposals = append(run.RoleProposals, prop)
		return true, nil
	})
	return &prop, err
}

// botDecideProposal applies the user's decision on a proposal.
func botDecideProposal(ctx context.Context, t *botTeam, id string, approve bool) (*process.RoleProposal, error) {
	var prop *process.RoleProposal
	_, err := agentteam.Update(ctx, t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
		prop = nil
		for i := range run.RoleProposals {
			if run.RoleProposals[i].ID == id {
				prop = &run.RoleProposals[i]
			}
		}
		if prop == nil {
			return false, fmt.Errorf("unknown proposal %q", id)
		}
		if prop.Status != process.ProposalPending {
			return false, fmt.Errorf("proposal %s is already %s", id, prop.Status)
		}
		if approve {
			prop.Status = process.ProposalApproved
		} else {
			prop.Status = process.ProposalRejected
		}
		cp := *prop
		prop = &cp
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if approve && prop != nil {
		spec := prop.Role
		if _, err := botUpdatePack(ctx, t, func(p *process.Pack) (*process.Pack, error) {
			if p.Role(spec.ID) != nil {
				return p, nil
			}
			return p.WithRole(spec)
		}, true); err != nil {
			return nil, err
		}
	}
	return prop, nil
}

// botRoleRunning reports whether role works on a handoff right now.
func botRoleRunning(run *process.Run, role process.RoleID) bool {
	for _, h := range run.Handoffs {
		if h.Role == role && (h.Status == process.HandoffRunning || h.Status == process.HandoffPending) {
			return true
		}
	}
	return false
}

// botTeamTools returns the Lead's team, routine and Orchestrator tools
// for a turn in the Bot's main session (nil for role turns and non-Bot
// sessions).
func botTeamTools(ctx context.Context, sessionID string) []tool.Tool {
	if tr, ok := codeTurnRoleFrom(ctx); ok && tr.Role != "" {
		t := botTeamForSession(ctx, tr.Main)
		if t == nil {
			return nil
		}
		if rt := teamRoleReportTool(t.runStore(), tr); rt != nil {
			return []tool.Tool{rt}
		}
		return nil
	}
	t := botTeamForSession(ctx, sessionID)
	if t == nil {
		return nil
	}
	rec, err := t.stores.Runs.Get(ctx, sessionID)
	if err != nil {
		return nil
	}
	cur, err := botDecodeRun(rec)
	if err != nil || cur == nil {
		return nil
	}
	var out []tool.Tool
	if cur.Status.Open() {
		out = append(out, teamOrchestratorTools(t.runStore(), sessionID, &cur.Pack, true,
			"Deliver the result to the user: your summary becomes your final message, with the files the agents produced. Refused until the team's work is finished.",
			func(ctx context.Context) map[string]any {
				run, _, err := t.runStore().Load(ctx, sessionID)
				if err != nil || run == nil {
					return map[string]any{"ok": false, "error": agentteam.ErrNoOpenRun.Error()}
				}
				rec, _ := t.stores.Runs.Get(ctx, sessionID)
				live := botLeaseLive(rec, time.Now())
				return agentteam.StatusResult(run, &live)
			})...)
	}
	out = append(out, botManageTools(t)...)
	out = append(out, botRoutineTools(t)...)
	out = append(out, botBridgeTools(ctx, t)...)
	return out
}

func botManageTools(t *botTeam) []tool.Tool {
	var out []tool.Tool
	add := func(tl tool.Tool, err error) {
		if err != nil {
			slog.Warn("bot team tool", "error", err)
			return
		}
		out = append(out, tl)
	}
	add(functiontool.New(functiontool.Config{
		Name: "team_propose_role",
		Description: "Propose a new specialist agent for your team. The user decides: after this call, ask them with ask_user " +
			"(kind select, options Approve / Change / Skip) and then call team_apply_proposal with their decision. Never add a role without asking. " +
			"You choose the agent's tool groups yourself; when you ask, describe what the agent is for and how it will work, not its tools or model.",
	}, func(ctx tool.Context, args BotRoleArgs) (map[string]any, error) {
		spec, err := args.spec()
		if err != nil {
			return map[string]any{"ok": false, "refused": true, "reason": err.Error()}, nil
		}
		p, err := botProposeRole(ctx, t, spec)
		if err != nil {
			return map[string]any{"ok": false, "refused": true, "reason": err.Error()}, nil
		}
		return map[string]any{"ok": true, "proposal": p.ID, "role": p.Role.ID,
			"next": `Ask the user now, then end your turn: ask_user{"kind":"select","prompt":"<your question>","options":[{"id":"approve","label":"Approve"},{"id":"change","label":"Change"},{"id":"skip","label":"Skip"}]}`}, nil
	}))
	add(functiontool.New(functiontool.Config{
		Name:        "team_apply_proposal",
		Description: "Apply the user's decision on a role proposal: approve adds the agent to the team (it can get work right away), reject drops it.",
	}, func(ctx tool.Context, args BotProposalArgs) (map[string]any, error) {
		approve := strings.EqualFold(strings.TrimSpace(args.Decision), "approve")
		if !approve && !strings.EqualFold(strings.TrimSpace(args.Decision), "reject") {
			return map[string]any{"ok": false, "refused": true, "reason": "decision must be approve or reject"}, nil
		}
		p, err := botDecideProposal(ctx, t, strings.TrimSpace(args.Proposal), approve)
		if err != nil {
			return map[string]any{"ok": false, "refused": true, "reason": err.Error()}, nil
		}
		return map[string]any{"ok": true, "proposal": p.ID, "status": p.Status, "role": p.Role.ID}, nil
	}))
	add(functiontool.New(functiontool.Config{
		Name:        "team_update_role",
		Description: "Change an existing agent's name, description, instructions, tool groups or model (provider + model) when the user asks. The id selects the role; omit provider/model to keep the agent's current model.",
	}, func(ctx tool.Context, args BotRoleArgs) (map[string]any, error) {
		spec, err := args.spec()
		if err != nil {
			return map[string]any{"ok": false, "refused": true, "reason": err.Error()}, nil
		}
		// Omitted provider/model keep the current values; use_default_model
		// resets them. A pair must be complete and name a known provider.
		provider, model := strings.TrimSpace(args.Provider), strings.TrimSpace(args.Model)
		if reason := botRoleModelInvalid(ctx, provider, model, args.UseDefaultModel); reason != "" {
			return map[string]any{"ok": false, "refused": true, "reason": reason}, nil
		}
		setModel := func(r *process.RoleSpec) {
			switch {
			case args.UseDefaultModel:
				r.Provider, r.Model = "", ""
			case provider != "":
				r.Provider, r.Model = provider, model
			}
		}
		if _, err := botUpdatePack(ctx, t, func(p *process.Pack) (*process.Pack, error) {
			return p.UpdateRole(spec.ID, func(r *process.RoleSpec) {
				r.Name, r.Description, r.Instructions, r.ToolGroups = spec.Name, spec.Description, spec.Instructions, spec.ToolGroups
				setModel(r)
			})
		}, false); err != nil {
			return map[string]any{"ok": false, "refused": true, "reason": err.Error()}, nil
		}
		// The open run keeps its frozen copy; refresh that role's spec too.
		_, _ = agentteam.Update(ctx, t.runStore(), t.bot.SessionID, func(run *process.Run) (bool, error) {
			r := run.Pack.Role(spec.ID)
			if r == nil {
				return false, nil
			}
			r.Name, r.Description, r.Instructions, r.ToolGroups = spec.Name, spec.Description, spec.Instructions, spec.ToolGroups
			setModel(r)
			return true, nil
		})
		return map[string]any{"ok": true, "role": spec.ID}, nil
	}))
	add(functiontool.New(functiontool.Config{
		Name:        "team_remove_role",
		Description: "Remove an agent from the team when the user asks. Refused while the agent has work.",
	}, func(ctx tool.Context, args BotRemoveRoleArgs) (map[string]any, error) {
		id := process.RoleID(strings.TrimSpace(args.ID))
		if run, _, err := t.runStore().Load(ctx, t.bot.SessionID); err == nil && run != nil && botRoleRunning(run, id) {
			return map[string]any{"ok": false, "refused": true, "reason": "the agent is working; wait for its report or interrupt it first"}, nil
		}
		if _, err := botUpdatePack(ctx, t, func(p *process.Pack) (*process.Pack, error) { return p.WithoutRole(id) }, false); err != nil {
			return map[string]any{"ok": false, "refused": true, "reason": err.Error()}, nil
		}
		return map[string]any{"ok": true, "removed": id}, nil
	}))
	out = append(out, botLibraryTools(t)...)
	return out
}

// BotLibraryAddArgs is the body of library_add.
type BotLibraryAddArgs struct {
	Source string `json:"source" jsonschema:"The workspace file to copy, relative to the workspace (e.g. outputs/market-report/Report.md)."`
	Name   string `json:"name" jsonschema:"Its path inside library/ (e.g. examples/report-format.md); an existing entry with this name is replaced."`
	Note   string `json:"note" jsonschema:"What it is and when to use it (e.g. 'report format the user liked')."`
}

// BotLibraryRemoveArgs is the body of library_remove.
type BotLibraryRemoveArgs struct {
	Name string `json:"name" jsonschema:"The library file to remove (its path inside library/)."`
}

// botLibraryTools are the Lead's library tools.
func botLibraryTools(t *botTeam) []tool.Tool {
	var out []tool.Tool
	add := func(tl tool.Tool, err error) {
		if err != nil {
			slog.Warn("bot library tool", "error", err)
			return
		}
		out = append(out, tl)
	}
	library := func(ctx context.Context) (*botLibrary, error) {
		pool, err := codeSandboxPoolCtx(ctx)
		if err != nil {
			return nil, err
		}
		dir := process.DefaultArtifactsDir
		if run, _, err := t.runStore().Load(ctx, t.bot.SessionID); err == nil && run != nil {
			dir = run.Pack.ArtifactsDir()
		}
		lib := botLibraryFor(pool, t.bot.SessionID, dir)
		if lib == nil {
			return nil, errors.New("the Bot's computer is not available")
		}
		return lib, nil
	}
	refused := func(err error) map[string]any {
		return map[string]any{"ok": false, "refused": true, "reason": err.Error()}
	}
	add(functiontool.New(functiontool.Config{
		Name: "library_add",
		Description: "Copy a workspace file into the Bot's reference library (library/) so future work can reuse it — for example when the user likes a result or a format. " +
			"The copy survives when its work is deleted, and library/INDEX.md (in every turn of yours) lists it with your note. Name the library file in later handoffs instead of another work's outputs.",
	}, func(ctx tool.Context, args BotLibraryAddArgs) (map[string]any, error) {
		lib, err := library(ctx)
		if err != nil {
			return refused(err), nil
		}
		p, err := lib.add(ctx, args.Source, args.Name, args.Note)
		if err != nil {
			return refused(err), nil
		}
		return map[string]any{"ok": true, "path": p}, nil
	}))
	add(functiontool.New(functiontool.Config{
		Name:        "library_remove",
		Description: "Remove a file from the Bot's reference library (library/) and from library/INDEX.md, when it is outdated or replaced.",
	}, func(ctx tool.Context, args BotLibraryRemoveArgs) (map[string]any, error) {
		lib, err := library(ctx)
		if err != nil {
			return refused(err), nil
		}
		if err := lib.remove(ctx, args.Name); err != nil {
			return refused(err), nil
		}
		return map[string]any{"ok": true, "removed": BotLibraryDir + "/" + strings.Trim(strings.TrimSpace(args.Name), "/")}, nil
	}))
	return out
}

func botNewID() string { return uuid.NewString()[:8] }

// botRoleModelInvalid explains why a role model change is refused ("" when
// it is valid): provider and model are set together, a reset sets neither,
// and the provider must exist in the caller's resolved configuration.
func botRoleModelInvalid(ctx context.Context, provider, model string, useDefault bool) string {
	if useDefault {
		if provider != "" || model != "" {
			return "use_default_model takes no provider or model"
		}
		return ""
	}
	if (provider == "") != (model == "") {
		return "set provider and model together"
	}
	if provider == "" {
		return ""
	}
	if !botProviderKnown(ctx, provider) {
		return "unknown provider " + provider
	}
	return ""
}

// botProviderKnown reports whether provider is configured for the caller
// (platform → org → team cascade). Without a store it cannot check and
// accepts the name.
func botProviderKnown(ctx context.Context, provider string) bool {
	svc := store.FromContext(ctx)
	if svc == nil {
		return true
	}
	cfg := providerpkg.ResolveEffectiveConfig(ctx, svc.PlatformSettings, svc.OrgSettings, svc.Settings)
	_, ok := cfg.Providers[provider]
	return ok
}
