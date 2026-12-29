package process

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ExternalKind says where an external item's work happens.
type ExternalKind string

const (
	// ExternalBot is work handed to another Bot.
	ExternalBot ExternalKind = "bot"
	// ExternalCode is a Code Cloud Factory run.
	ExternalCode ExternalKind = "code"
	// ExternalRoutine is a Bot routine that asked for the run and wants its
	// result sent to the owner's channels too (Run.Requesters only).
	ExternalRoutine ExternalKind = "routine"
)

// ExternalCodeState is the state of a Code Cloud request a Bot tracks.
type ExternalCodeState string

const (
	ExternalStarting      ExternalCodeState = "starting"
	ExternalWorking       ExternalCodeState = "working"
	ExternalNeedsApproval ExternalCodeState = "needs_approval"
	ExternalDone          ExternalCodeState = "done"
	ExternalDelivered     ExternalCodeState = "delivered"
	ExternalFailed        ExternalCodeState = "failed"
)

// ExternalCodeMode is how a Code Cloud request runs: one coding agent turn
// (normal) or a Factory run (factory).
type ExternalCodeMode string

const (
	ExternalModeNormal  ExternalCodeMode = "normal"
	ExternalModeFactory ExternalCodeMode = "factory"
)

// ExternalRef points at work done outside this run's team: another team's
// run (a Bot handoff) or a Code Cloud run. On an item it says what the item
// waits for; on a run (Requester) it says who asked for the run.
type ExternalRef struct {
	Type ExternalKind `json:"type"`
	// BotID, Scope and Name identify a Bot (ExternalBot, or the Bot that
	// requested a Code Cloud run).
	BotID string `json:"botId,omitempty"`
	Scope string `json:"scope,omitempty"`
	Name  string `json:"name,omitempty"`
	// SessionID and ProjectID identify a Code Cloud session and project.
	SessionID string `json:"sessionId,omitempty"`
	ProjectID string `json:"projectId,omitempty"`
	// URL is the delivered result (a pull request).
	URL string `json:"url,omitempty"`
	// Hop counts how many team-to-team handoffs led here.
	Hop int `json:"hop,omitempty"`
	// RoutineID and Channels identify an ExternalRoutine requester: the
	// routine and the channel types to notify (empty: every linked channel).
	RoutineID string   `json:"routineId,omitempty"`
	Channels  []string `json:"channels,omitempty"`
	// Mode, Process, State and Note describe a Code Cloud request (Bots):
	// how it runs, the Factory process, its state and the latest status.
	Mode    ExternalCodeMode  `json:"mode,omitempty"`
	Process string            `json:"process,omitempty"`
	State   ExternalCodeState `json:"state,omitempty"`
	Note    string            `json:"note,omitempty"`
	// Gates are the Factory gate ids already reported to the Bot.
	Gates []string `json:"gates,omitempty"`
	// Follower and FollowUntil are the lease of the API process that
	// follows a Code Cloud request (runs its Normal turn or watches its
	// Factory run). Kept on the run so several replicas agree on who
	// follows it and when it was cut off.
	Follower    string     `json:"follower,omitempty"`
	FollowUntil *time.Time `json:"followUntil,omitempty"`
}

// FollowLive reports whether a process other than owner holds a live
// follow lease at now.
func (e ExternalRef) FollowLive(owner string, now time.Time) bool {
	return e.Follower != "" && e.Follower != owner && e.FollowUntil != nil && e.FollowUntil.After(now)
}

func (e ExternalRef) label() string {
	switch {
	case e.Type == ExternalCode:
		return "a Code Cloud run"
	case e.Name != "":
		return e.Name
	default:
		return "another Bot"
	}
}

// TrackExternal adds an item for work done outside the team. It has no role
// owner and starts active: it cannot be assigned and is closed with
// CloseExternal when the other side reports back.
func (r *Run) TrackExternal(kind KindID, title string, ext ExternalRef, now time.Time) (*Item, error) {
	r.normalize()
	k := r.Pack.Kind(kind)
	if k == nil {
		return nil, fmt.Errorf("unknown kind %q", kind)
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, errors.New("an item needs a title")
	}
	if ext.Type != ExternalBot && ext.Type != ExternalCode {
		return nil, fmt.Errorf("unknown external type %q", ext.Type)
	}
	r.Seq[kind]++
	e := ext
	r.Items = append(r.Items, Item{
		ID: fmt.Sprintf("%s-%d", k.Prefix, r.Seq[kind]), Kind: kind, Title: title,
		Status: ItemActive, External: &e, CreatedAt: now, UpdatedAt: now,
	})
	r.UpdatedAt = now
	return &r.Items[len(r.Items)-1], nil
}

// CloseExternal marks the open external items that match done with answer
// (and the result url, if any) and returns their ids.
func (r *Run) CloseExternal(match func(ExternalRef) bool, answer, url string, now time.Time) []string {
	var ids []string
	for i := range r.Items {
		it := &r.Items[i]
		if it.External == nil || it.Status.Closed() || !match(*it.External) {
			continue
		}
		if a := strings.TrimSpace(answer); a != "" {
			it.Answer = a
		}
		if url != "" {
			it.External.URL = url
		}
		if it.External.Type == ExternalCode && it.External.State != ExternalFailed && it.External.State != ExternalDone {
			it.External.State = ExternalDelivered
		}
		r.finishItem(it, now)
		ids = append(ids, it.ID)
	}
	if len(ids) > 0 {
		r.UpdatedAt = now
	}
	return ids
}

// CancelExternal cancels the open external items that match, whatever the
// run's status (an external item has no handoff or role turn to stop), and
// returns their ids.
func (r *Run) CancelExternal(match func(ExternalRef) bool, reason string, now time.Time) []string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "external work ended"
	}
	var ids []string
	for i := range r.Items {
		it := &r.Items[i]
		if it.External == nil || it.Status.Closed() || !match(*it.External) {
			continue
		}
		ids = append(ids, it.ID)
	}
	if len(ids) == 0 {
		return nil
	}
	if r.Status.Open() && r.CancelItems(ids, reason, now) == nil {
		return ids
	}
	// A paused or delivered run refuses CancelItems. External items have no
	// handoff, role turn or clarification children (TrackExternal creates
	// none), so closing them directly skips nothing CancelItems would do.
	for _, id := range ids {
		it := r.Item(id)
		it.Status, it.Answer, it.UpdatedAt = ItemCancelled, "cancelled: "+reason, now
	}
	r.UpdatedAt = now
	return ids
}

// ExternalItem returns the open external item that matches, or nil.
func (r *Run) ExternalItem(match func(ExternalRef) bool) *Item {
	for i := range r.Items {
		it := &r.Items[i]
		if it.External != nil && !it.Status.Closed() && match(*it.External) {
			return it
		}
	}
	return nil
}

// SetExternalState sets the state and note of the open external items that
// match. It reports whether anything changed.
func (r *Run) SetExternalState(match func(ExternalRef) bool, state ExternalCodeState, note string, now time.Time) bool {
	changed := false
	for i := range r.Items {
		it := &r.Items[i]
		if it.External == nil || it.Status.Closed() || !match(*it.External) {
			continue
		}
		if it.External.State == state && it.External.Note == note {
			continue
		}
		it.External.State, it.External.Note = state, note
		it.UpdatedAt = now
		changed = true
	}
	if changed {
		r.UpdatedAt = now
	}
	return changed
}
