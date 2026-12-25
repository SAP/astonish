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
		r.finishItem(it, now)
		ids = append(ids, it.ID)
	}
	if len(ids) > 0 {
		r.UpdatedAt = now
	}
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
