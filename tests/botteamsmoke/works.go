package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func init() { register("works", worksStage) }

// worksScript: the Lead proposes a Researcher; after approval it starts two
// works at once (Lisbon for the Researcher, Porto for the Generalist), both
// agents work in parallel in their own work's conversation and folder, and the
// Lead delivers.
var worksScript = json.RawMessage(`[
  {"op":"reply","text":"Hi! I will plan both trips. I suggest adding a Researcher to the team."},
  {"op":"propose_role","roleSpec":{"id":"researcher","name":"Researcher","description":"Researches the web.","instructions":"Research carefully and save what you find in outputs.","toolGroups":["browser","web","files"]}},
  {"op":"wait"},
  {"op":"create","label":"a","kind":"TASK","title":"Plan Lisbon","owner":"researcher","work":"lisbon","workTitle":"Lisbon trip"},
  {"op":"create","label":"b","kind":"TASK","title":"Plan Porto","owner":"generalist","work":"porto","workTitle":"Porto trip"},
  {"op":"assign","role":"researcher","items":["a"],"text":"Plan the Lisbon trip.","delay":"8s","report":{"status":"done","summary":"Lisbon plan ready.","artifacts":[{"name":"lisbon/Plan.md"}]},"writes":{"lisbon/Plan.md":"# Lisbon plan"}},
  {"op":"assign","role":"generalist","items":["b"],"text":"Plan the Porto trip.","delay":"8s","report":{"status":"done","summary":"Porto plan ready.","artifacts":[{"name":"porto/Plan.md"}]},"writes":{"porto/Plan.md":"# Porto plan"}},
  {"op":"wait"},
  {"op":"library_add","text":"outputs/lisbon/Plan.md","title":"examples/trip-plan.md","detail":"format the user liked"},
  {"op":"deliver","text":"Both plans are ready."}
]`)

func hasName(list []string, name string) bool {
	for _, n := range list {
		if strings.TrimSuffix(n, "/") == name {
			return true
		}
	}
	return false
}

// worksStage proves a Bot keeps two requests as two works that run at the
// same time, each with its own tasks, specialist conversation and folder.
func worksStage(h *harness) error {
	b, err := h.createBot("Trips "+randToken(), "Plan a Lisbon trip and a Porto trip", worksScript)
	if err != nil {
		return h.fail("create", err)
	}
	defer h.deleteBot(b.ID)
	if err := h.waitBotRunning(b.ID, 180*time.Second); err != nil {
		return h.fail("computer-starts", err)
	}
	v, err := h.waitTeam(b.ID, 60*time.Second, func(v *teamView) bool {
		for _, p := range v.Proposals {
			if p.Status == "pending" && p.Role.ID == "researcher" {
				return true
			}
		}
		return false
	})
	if err != nil {
		return h.fail("lead-proposes-role", err)
	}
	if err := h.decide(b.ID, v.Proposals[len(v.Proposals)-1].ID, "approve"); err != nil {
		return h.fail("approve-role", err)
	}
	if err := h.input(b.ID, "Approve"); err != nil {
		return h.fail("approve-role", err)
	}

	// Both works are listed, and every task carries its work.
	v, err = h.waitTeam(b.ID, 60*time.Second, func(v *teamView) bool { return len(v.Run.Works) >= 2 && len(v.Run.Items) >= 2 })
	if err != nil {
		return h.fail("works-listed", err)
	}
	titles := map[string]string{}
	for _, w := range v.Run.Works {
		titles[w.ID] = w.Title
	}
	if titles["lisbon"] != "Lisbon trip" || titles["porto"] != "Porto trip" {
		return h.fail("works-listed", fmt.Errorf("works %+v", v.Run.Works))
	}
	for _, it := range v.Run.Items {
		if it.Work != "lisbon" && it.Work != "porto" {
			return h.fail("works-listed", fmt.Errorf("item without its work: %+v", it))
		}
	}
	h.pass("works-listed")

	// The two works run at the same time (different specialists).
	if _, err := h.waitTeam(b.ID, 30*time.Second, func(v *teamView) bool {
		running := map[string]bool{}
		for _, hd := range v.Run.Handoffs {
			if hd.Status == "running" {
				running[hd.Role+"/"+hd.Work] = true
			}
		}
		return running["researcher/lisbon"] && running["generalist/porto"]
	}); err != nil {
		return h.fail("two-works-parallel", err)
	}
	h.pass("two-works-parallel")
	if err := worksDeleteWhileRunning(h, b.ID); err != nil {
		return err
	}

	v, err = h.waitTeam(b.ID, 90*time.Second, func(v *teamView) bool { return v.Run.Status == "delivered" })
	if err != nil {
		return h.fail("delivers", err)
	}
	ls, ps := v.Run.Roles["researcher"].Sessions["lisbon"], v.Run.Roles["generalist"].Sessions["porto"]
	if ls == "" || ps == "" || ls == ps {
		return h.fail("work-sessions", fmt.Errorf("roles %+v", v.Run.Roles))
	}
	h.pass("work-sessions")
	out, err := h.files(b.ID, "outputs")
	if err != nil {
		return h.fail("work-folders", err)
	}
	if !hasName(out, "lisbon") || !hasName(out, "porto") {
		return h.fail("work-folders", fmt.Errorf("outputs %v", out))
	}
	h.pass("work-folders")
	lib, err := h.files(b.ID, "library")
	if err != nil || !hasName(lib, "examples") || !hasName(lib, "INDEX.md") {
		return h.fail("library-copy", fmt.Errorf("library %v %v", lib, err))
	}
	code, idx, err := h.request(http.MethodGet, "/api/studio/bots/"+b.ID+"/files/content?path="+url.QueryEscape("library/INDEX.md"), nil)
	if err != nil || code != http.StatusOK || !strings.Contains(string(idx), "format the user liked") || !strings.Contains(string(idx), "examples/trip-plan.md") {
		return h.fail("library-copy", fmt.Errorf("INDEX.md HTTP %d %s %v", code, idx, err))
	}
	h.pass("library-copy")
	if err := worksAfterDelivery(h, b.ID, ls); err != nil {
		return err
	}
	ex, err := h.files(b.ID, "library/examples")
	if err != nil || !hasName(ex, "trip-plan.md") {
		return h.fail("library-survives-delete", fmt.Errorf("library/examples %v %v", ex, err))
	}
	h.pass("library-survives-delete")
	return nil
}

// worksDeleteWhileRunning: a work an agent is on cannot be deleted.
func worksDeleteWhileRunning(h *harness, id string) error {
	code, data, err := h.deleteWork(id, "lisbon")
	if err != nil || code != http.StatusConflict || !strings.Contains(string(data), "An agent is working on this work") {
		return h.fail("delete-refused-while-running", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	h.pass("delete-refused-while-running")
	return nil
}

// worksAfterDelivery deletes the Lisbon work: its tasks, handoffs,
// specialist conversation and folder go; Porto stays.
func worksAfterDelivery(h *harness, id, lisbonSession string) error {
	code, data, err := h.deleteWork(id, "lisbon")
	if err != nil || code != http.StatusOK {
		return h.fail("delete-work", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	v, err := h.team(id)
	if err != nil {
		return h.fail("delete-work", err)
	}
	if len(v.Run.Works) != 1 || v.Run.Works[0].ID != "porto" {
		return h.fail("delete-work", fmt.Errorf("works %+v", v.Run.Works))
	}
	// The files were removed in the same request, so no cleanup is left
	// and the lisbon id is free again.
	if len(v.Run.PendingWorkCleanups) != 0 {
		return h.fail("delete-work", fmt.Errorf("cleanup still pending: %v", v.Run.PendingWorkCleanups))
	}
	for _, it := range v.Run.Items {
		if it.Work == "lisbon" {
			return h.fail("delete-work", fmt.Errorf("item kept: %+v", it))
		}
	}
	for _, hd := range v.Run.Handoffs {
		if hd.Work == "lisbon" {
			return h.fail("delete-work", fmt.Errorf("handoff kept: %+v", hd))
		}
	}
	if s := v.Run.Roles["researcher"].Sessions["lisbon"]; s != "" {
		return h.fail("delete-work", fmt.Errorf("researcher still has a lisbon session %s", s))
	}
	if msgs, err := h.messages(lisbonSession); err == nil && strings.Contains(msgs, "Plan the Lisbon trip") {
		return h.fail("delete-work", fmt.Errorf("the lisbon conversation survived: %s", msgs))
	}
	out, err := h.files(id, "outputs")
	if err != nil {
		return h.fail("delete-work", err)
	}
	if hasName(out, "lisbon") || !hasName(out, "porto") {
		return h.fail("delete-work", fmt.Errorf("outputs %v", out))
	}
	h.pass("delete-work")
	return nil
}
