package process

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Works group a Bot's tasks. A work is a record on the run (a slug id and a
// readable title); whether it is active or done is derived from its items,
// never stored, so it cannot go stale. Code Cloud runs have no works.

// WorkStatus is the derived state of a work.
type WorkStatus string

const (
	// WorkActive: the work has items that are not done or cancelled.
	WorkActive WorkStatus = "active"
	// WorkDone: every item of the work is done or cancelled.
	WorkDone WorkStatus = "done"
)

// MaxWorkTitleLen bounds a work's title.
const MaxWorkTitleLen = 120

// Work is one piece of work a Bot keeps: its own tasks, its own specialist
// conversations and its own outputs folder.
type Work struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// ErrUnknownWork is returned for a work the run does not know.
var ErrUnknownWork = errors.New("process: unknown work")

// ErrWorkDeleting is returned when a task names a work that was deleted and
// whose files are still being removed: the id stays reserved until then.
var ErrWorkDeleting = errors.New("process: work is being deleted")

// WorkCleanup is a deleted work whose files are still to be removed from
// the computer. Files are the paths (relative to the outputs folder) only
// the work reported; Keep are paths under the work's folder that other works
// still report, which the cleanup leaves in place.
//
// A failed removal is retried with a growing delay (NextAt); after
// MaxWorkCleanupAttempts, or a failure that cannot succeed by retrying
// (Blocked), it stops and waits for the user, who sees LastError.
type WorkCleanup struct {
	Work      string     `json:"work"`
	Files     []string   `json:"files,omitempty"`
	Keep      []string   `json:"keep,omitempty"`
	At        time.Time  `json:"at"`
	Attempts  int        `json:"attempts,omitempty"`
	LastError string     `json:"lastError,omitempty"`
	NextAt    *time.Time `json:"nextAt,omitempty"`
	Blocked   bool       `json:"blocked,omitempty"`
}

// MaxWorkCleanupAttempts bounds the automatic retries of one cleanup.
const MaxWorkCleanupAttempts = 6

// workCleanupDelay is the wait before retry n (1-based): 30s, 1m, 2m, ...
// capped at one hour.
func workCleanupDelay(n int) time.Duration {
	d := 30 * time.Second
	for i := 1; i < n && d < time.Hour; i++ {
		d *= 2
	}
	return min(d, time.Hour)
}

// WorkCleanupPending reports whether a deleted work's cleanup is recorded.
// While it is, the work's id stays reserved, also when the cleanup is
// blocked: the old files may still be in its folder, and a new work of the
// same name must not start with them. Only finishing the cleanup or the user
// dismissing it releases the id.
func (r *Run) WorkCleanupPending(id string) bool {
	for _, c := range r.WorkCleanups {
		if c.Work == id {
			return true
		}
	}
	return false
}

// WorkCleanupFirstDelay is how long a new cleanup waits before a background
// retry may pick it up: the delete request runs it first.
const WorkCleanupFirstDelay = 2 * time.Minute

// WorkCleanup returns the recorded cleanup of a work, or nil.
func (r *Run) WorkCleanup(id string) *WorkCleanup {
	for i := range r.WorkCleanups {
		if r.WorkCleanups[i].Work == id {
			return &r.WorkCleanups[i]
		}
	}
	return nil
}

// DueWorkCleanups are the cleanups to retry now (not blocked, delay over).
func (r *Run) DueWorkCleanups(now time.Time) []WorkCleanup {
	var out []WorkCleanup
	for _, c := range r.WorkCleanups {
		if !c.Blocked && (c.NextAt == nil || !now.Before(*c.NextAt)) {
			out = append(out, c)
		}
	}
	return out
}

// FailWorkCleanup records a failed removal: it is retried later, or blocked
// when permanent or out of attempts. It reports whether the cleanup exists.
func (r *Run) FailWorkCleanup(id, reason string, permanent bool, now time.Time) bool {
	for i := range r.WorkCleanups {
		c := &r.WorkCleanups[i]
		if c.Work != id {
			continue
		}
		c.Attempts++
		c.LastError = clipCleanupError(reason)
		if permanent || c.Attempts >= MaxWorkCleanupAttempts {
			if !c.Blocked {
				r.Notices = append(r.Notices, "The files of the deleted work "+id+" could not be removed ("+c.LastError+
					"); they may still be in its folder. Do not use them; the user decides what to do with them.")
			}
			c.Blocked, c.NextAt = true, nil
			return true
		}
		next := now.Add(workCleanupDelay(c.Attempts))
		c.NextAt = &next
		return true
	}
	return false
}

func clipCleanupError(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// FinishWorkCleanup drops the cleanup of a work once its files are gone (or
// the user dismissed it).
func (r *Run) FinishWorkCleanup(id string) bool {
	out := r.WorkCleanups[:0]
	found := false
	for _, c := range r.WorkCleanups {
		if c.Work == id {
			found = true
			continue
		}
		out = append(out, c)
	}
	r.WorkCleanups = out
	if len(r.WorkCleanups) == 0 {
		r.WorkCleanups = nil
	}
	return found
}

// ErrWorkBusy is returned when a work cannot be deleted because an agent is
// on it (a pending or running handoff, or an active item).
var ErrWorkBusy = errors.New("process: work is busy")

// WorkTitleFromID is the default title of a work: its slug with '-' and '_'
// as spaces and the first letter upper case.
func WorkTitleFromID(id string) string {
	t := strings.TrimSpace(strings.NewReplacer("-", " ", "_", " ").Replace(id))
	if t == "" {
		return ""
	}
	r, n := utf8.DecodeRuneInString(t)
	return string(unicode.ToUpper(r)) + t[n:]
}

func clipWorkTitle(t string) string {
	t = strings.Join(strings.Fields(t), " ")
	if utf8.RuneCountInString(t) <= MaxWorkTitleLen {
		return t
	}
	rs := []rune(t)
	return strings.TrimSpace(string(rs[:MaxWorkTitleLen]))
}

// Work returns the work with id, or nil.
func (r *Run) Work(id string) *Work {
	for i := range r.Works {
		if r.Works[i].ID == id {
			return &r.Works[i]
		}
	}
	return nil
}

// EnsureWork returns the work with id, creating it when missing. A given
// title replaces only the default title (a later item of the work never
// renames it). UpdatedAt is bumped either way.
func (r *Run) EnsureWork(id, title string, now time.Time) (*Work, error) {
	w, err := NormalizeWork(id)
	if err != nil {
		return nil, err
	}
	if w == "" {
		return nil, errors.New("a work needs a name")
	}
	if r.WorkCleanupPending(w) {
		return nil, fmt.Errorf("%w: %s was just deleted; use another name", ErrWorkDeleting, w)
	}
	title = clipWorkTitle(title)
	if cur := r.Work(w); cur != nil {
		if title != "" && cur.Title == WorkTitleFromID(w) {
			cur.Title = title
		}
		cur.UpdatedAt = now
		return cur, nil
	}
	if title == "" {
		title = WorkTitleFromID(w)
	}
	r.Works = append(r.Works, Work{ID: w, Title: title, CreatedAt: now, UpdatedAt: now})
	return &r.Works[len(r.Works)-1], nil
}

// WorkSummary is a work with its derived status and progress.
type WorkSummary struct {
	Work
	Status WorkStatus
	// Open counts items not done or cancelled, Done the done ones; Total
	// excludes cancelled items.
	Open, Done, Total int
	// Roles are the roles with a conversation in this work (sorted).
	Roles []RoleID
}

// WorkSummaries lists the run's works: active ones first, then done ones,
// each newest activity first.
func (r *Run) WorkSummaries() []WorkSummary {
	out := make([]WorkSummary, 0, len(r.Works))
	for _, w := range r.Works {
		s := WorkSummary{Work: w}
		for _, it := range r.Items {
			if it.Work != w.ID {
				continue
			}
			switch it.Status {
			case ItemCancelled:
				continue
			case ItemDone:
				s.Done++
			default:
				s.Open++
			}
			s.Total++
		}
		for id, rs := range r.Roles {
			if rs != nil && rs.Sessions[w.ID] != "" {
				s.Roles = append(s.Roles, id)
			}
		}
		sort.Slice(s.Roles, func(i, j int) bool { return s.Roles[i] < s.Roles[j] })
		s.Status = WorkDone
		if s.Open > 0 {
			s.Status = WorkActive
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].Status == WorkActive) != (out[j].Status == WorkActive) {
			return out[i].Status == WorkActive
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

// WorkRemoval is what DeleteWork removed from the run; the caller deletes
// the sessions and files.
type WorkRemoval struct {
	Work     Work
	Items    []string
	Sessions []string
	// Files are report paths (relative to the outputs folder) that only
	// the removed handoffs reported.
	Files []string
	// Keep are paths under the work's folder that kept handoffs still
	// report; the file cleanup leaves them in place.
	Keep []string
}

// DeleteWork removes a work and everything on the board that belongs to it:
// its items, its handoffs, the gates of its items and the roles' sessions
// for it. It is refused (ErrWorkBusy) while an agent is on the work. A
// WorkCleanup is recorded in the same change: the work's id stays reserved
// until the caller has removed its files (FinishWorkCleanup).
func (r *Run) DeleteWork(id string, now time.Time) (*WorkRemoval, error) {
	r.normalize()
	w, err := NormalizeWork(id)
	if err != nil || w == "" {
		return nil, ErrUnknownWork
	}
	rec := r.Work(w)
	known := rec != nil
	for _, it := range r.Items {
		if it.Work == w {
			known = true
			if it.Status == ItemActive {
				return nil, ErrWorkBusy
			}
		}
	}
	for _, h := range r.Handoffs {
		if h.Work == w {
			known = true
		}
	}
	for _, rs := range r.Roles {
		if rs != nil && rs.Sessions[w] != "" {
			known = true
		}
	}
	if !known {
		return nil, ErrUnknownWork
	}
	for _, h := range r.Handoffs {
		if h.Work == w && (h.Status == HandoffPending || h.Status == HandoffRunning) {
			return nil, ErrWorkBusy
		}
	}
	rem := &WorkRemoval{Work: Work{ID: w, Title: WorkTitleFromID(w)}}
	if rec != nil {
		rem.Work = *rec
	}

	removedItem := map[string]bool{}
	items := r.Items[:0]
	for _, it := range r.Items {
		if it.Work == w {
			removedItem[it.ID] = true
			rem.Items = append(rem.Items, it.ID)
			continue
		}
		items = append(items, it)
	}
	r.Items = items
	// A kept task whose parent was removed (a cross-work parent from older
	// runs) loses the parent, so no reference dangles.
	for i := range r.Items {
		if removedItem[r.Items[i].Parent] {
			r.Items[i].Parent = ""
		}
	}

	reported := func(h *Handoff, add func(string)) {
		for _, rep := range []*Report{h.Report, h.Pending} {
			if rep == nil {
				continue
			}
			for _, d := range rep.Docs {
				add(d)
			}
			for _, a := range rep.Artifacts {
				add(a.Name)
			}
		}
	}
	kept := map[string]bool{}
	var files []string
	seen := map[string]bool{}
	handoffs := r.Handoffs[:0]
	for i := range r.Handoffs {
		h := r.Handoffs[i]
		if h.Work == w {
			reported(&h, func(p string) {
				if !seen[p] {
					seen[p] = true
					files = append(files, p)
				}
			})
			continue
		}
		reported(&h, func(p string) { kept[p] = true })
		handoffs = append(handoffs, h)
	}
	r.Handoffs = handoffs
	for _, f := range files {
		if !kept[f] {
			rem.Files = append(rem.Files, f)
		}
	}
	for f := range kept {
		if strings.HasPrefix(f, w+"/") {
			rem.Keep = append(rem.Keep, f)
		}
	}
	sort.Strings(rem.Keep)

	removedGate := map[string]bool{}
	gates := r.Gates[:0]
	for _, g := range r.Gates {
		if g.Item != "" && removedItem[g.Item] {
			removedGate[g.ID] = true
			continue
		}
		gates = append(gates, g)
	}
	r.Gates = gates
	for spec, a := range r.Approvals {
		if a != nil && removedGate[a.Gate] {
			delete(r.Approvals, spec)
		}
	}

	for _, rs := range r.Roles {
		if rs == nil {
			continue
		}
		if sid := rs.Sessions[w]; sid != "" {
			rem.Sessions = append(rem.Sessions, sid)
		}
		delete(rs.Sessions, w)
		if rs.Work == w {
			rs.Work = ""
		}
	}
	sort.Strings(rem.Sessions)

	works := r.Works[:0]
	for _, x := range r.Works {
		if x.ID != w {
			works = append(works, x)
		}
	}
	r.Works = works
	r.FinishWorkCleanup(w)
	next := now.Add(WorkCleanupFirstDelay)
	r.WorkCleanups = append(r.WorkCleanups, WorkCleanup{Work: w, Files: rem.Files, Keep: rem.Keep, At: now, NextAt: &next})
	r.UpdatedAt = now
	return rem, nil
}

// backfillWorks gives every work label on the board a record (runs created
// before works were records).
func (r *Run) backfillWorks() {
	first := map[string]time.Time{}
	var order []string
	for _, it := range r.Items {
		if it.Work == "" {
			continue
		}
		at, ok := first[it.Work]
		if !ok {
			order = append(order, it.Work)
		}
		if !ok || it.CreatedAt.Before(at) {
			first[it.Work] = it.CreatedAt
		}
	}
	for _, id := range order {
		if r.Work(id) != nil {
			continue
		}
		at := first[id]
		r.Works = append(r.Works, Work{ID: id, Title: WorkTitleFromID(id), CreatedAt: at, UpdatedAt: at})
	}
}
