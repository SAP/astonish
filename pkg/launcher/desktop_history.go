package launcher

import (
	"context"
	"iter"
	"strings"

	persistentsession "github.com/SAP/astonish/pkg/session"
	"google.golang.org/adk/session"
)

// compactionSummaryMarker starts the synthetic summary message compaction
// writes at the head of a compacted session (pkg/session/compaction.go).
const compactionSummaryMarker = "[Context Summary"

// lineageSession is a session whose events are the whole compaction lineage
// (root first) instead of only the tip's compacted window. State and identity
// stay the tip's, so the latest plan snapshot still wins.
type lineageSession struct {
	session.Session
	events lineageEvents
}

func (s lineageSession) Events() session.Events { return s.events }

type lineageEvents []*session.Event

func (e lineageEvents) All() iter.Seq[*session.Event] {
	return func(yield func(*session.Event) bool) {
		for _, ev := range e {
			if !yield(ev) {
				return
			}
		}
	}
}
func (e lineageEvents) Len() int                { return len(e) }
func (e lineageEvents) At(i int) *session.Event { return e[i] }

// isApprovalPromptEvent reports whether ev is the TUI's approval prompt: a
// text-only event marked awaiting_approval / auto_approved whose text is the
// pre-rendered ANSI tool box (RenderToolBox). The terminal shows it as a
// transient overlay and its own resume hides it (loadHistory); the app's
// transcript shows the tool call and the approval card instead.
func isApprovalPromptEvent(ev *session.Event) bool {
	if ev == nil || ev.Actions.StateDelta == nil {
		return false
	}
	marked := false
	for _, key := range []string{"awaiting_approval", "auto_approved"} {
		if v, ok := ev.Actions.StateDelta[key].(bool); ok && v {
			marked = true
		}
	}
	if !marked {
		return false
	}
	// An unanswered-or-answered authorization request with its options is
	// kept: the history projection turns it into the approval card (and
	// drops its text), so a reopened session still shows the request.
	if awaiting, _ := ev.Actions.StateDelta["awaiting_approval"].(bool); awaiting && ev.Actions.StateDelta["approval_options"] != nil {
		return false
	}
	for _, p := range eventAllParts(ev) {
		if p != nil && (p.FunctionCall != nil || p.FunctionResponse != nil || p.InlineData != nil) {
			return false
		}
	}
	return true
}

// isCompactionSummary reports whether ev is compaction's synthetic summary.
func isCompactionSummary(ev *session.Event) bool {
	if ev == nil {
		return false
	}
	for _, p := range eventAllParts(ev) {
		if p != nil && strings.HasPrefix(strings.TrimSpace(p.Text), compactionSummaryMarker) {
			return true
		}
	}
	return false
}

// codeLineageSession loads tip with the events of its whole compaction chain,
// oldest first, so a restored transcript shows every turn with its plans,
// tool calls and answers where they happened. Compaction copies its retained
// tail into the new session, so events are deduplicated by id, and the
// synthetic summary messages are dropped (the real turns are shown instead).
// The TUI's approval prompt boxes are dropped too (see isApprovalPromptEvent).
func codeLineageSession(ctx context.Context, store *persistentsession.FileStore, uid, tip string) (session.Session, error) {
	resp, err := store.Get(ctx, &session.GetRequest{AppName: codeAppName, UserID: uid, SessionID: tip})
	if err != nil || resp == nil || resp.Session == nil {
		return nil, err
	}
	chain := store.AncestorChain(tip)
	if len(chain) == 0 {
		chain = []string{tip}
	}
	var all lineageEvents
	seen := make(map[string]bool)
	for _, id := range chain {
		src := resp.Session
		if id != tip {
			r, err := store.Get(ctx, &session.GetRequest{AppName: codeAppName, UserID: uid, SessionID: id})
			if err != nil || r == nil || r.Session == nil {
				// An unreadable ancestor only loses its own turns.
				continue
			}
			src = r.Session
		}
		for ev := range src.Events().All() {
			if ev == nil || isCompactionSummary(ev) || isApprovalPromptEvent(ev) {
				continue
			}
			if ev.ID != "" {
				if seen[ev.ID] {
					continue
				}
				seen[ev.ID] = true
			}
			all = append(all, ev)
		}
	}
	return lineageSession{Session: resp.Session, events: all}, nil
}
