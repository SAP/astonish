package process

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// ItemStatus is the state of a work item.
type ItemStatus string

const (
	ItemOpen      ItemStatus = "open"
	ItemAssigned  ItemStatus = "assigned"
	ItemActive    ItemStatus = "active"
	ItemBlocked   ItemStatus = "blocked"
	ItemDone      ItemStatus = "done"
	ItemCancelled ItemStatus = "cancelled"
)

// Closed reports whether the item needs no more work.
func (s ItemStatus) Closed() bool { return s == ItemDone || s == ItemCancelled }

// Verdict is a review's outcome.
type Verdict string

const (
	VerdictApproved         Verdict = "approved"
	VerdictChangesRequested Verdict = "changes_requested"
)

// Item is one work item on the board.
type Item struct {
	ID     string     `json:"id"`
	Kind   KindID     `json:"kind"`
	Title  string     `json:"title"`
	Detail string     `json:"detail,omitempty"`
	Owner  RoleID     `json:"owner"`
	Status ItemStatus `json:"status"`
	Parent string     `json:"parent,omitempty"`
	// Work groups related items; a Bot's specialists get one session per
	// work (optional; see NormalizeWork).
	Work    string   `json:"work,omitempty"`
	Docs    []string `json:"docs,omitempty"`
	Loops   int      `json:"loops,omitempty"`
	Answer  string   `json:"answer,omitempty"`
	Verdict Verdict  `json:"verdict,omitempty"`
	// Risk is the risk the latest report on this item gave (risk gates).
	Risk RiskLevel `json:"risk,omitempty"`
	// Interrupts counts how often the Orchestrator interrupted this item's
	// handoffs (interrupt_limit).
	Interrupts int `json:"interrupts,omitempty"`
	// External is set on items whose work happens outside the team (another
	// Bot, a Code Cloud run); they have no owner role and are never assigned.
	External *ExternalRef `json:"external,omitempty"`
	// DoneSeq orders completions within the run (0 while not done).
	DoneSeq   int       `json:"doneSeq,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// HandoffStatus is the state of a handoff to a role.
type HandoffStatus string

const (
	HandoffPending HandoffStatus = "pending"
	HandoffRunning HandoffStatus = "running"
	HandoffDone    HandoffStatus = "done"
	HandoffFailed  HandoffStatus = "failed"
)

// InterruptMode is how the Orchestrator interrupts a working agent.
type InterruptMode string

const (
	// InterruptRedirect stops the turn and re-runs the handoff with the
	// Orchestrator's correction.
	InterruptRedirect InterruptMode = "redirect"
	// InterruptStop stops the turn and fails the handoff.
	InterruptStop InterruptMode = "stop"
)

// Valid reports whether m is a known mode.
func (m InterruptMode) Valid() bool { return m == InterruptRedirect || m == InterruptStop }

// StopRequest is the Orchestrator's request to interrupt a running handoff.
// The driver running the turn applies it (ApplyInterrupt).
type StopRequest struct {
	Mode   InterruptMode `json:"mode"`
	Reason string        `json:"reason"`
	At     time.Time     `json:"at"`
}

// HandoffProgress is a sample of a running turn: its latest actions and the
// workspace changes so far.
type HandoffProgress struct {
	Actions   []string  `json:"actions,omitempty"`
	Changes   string    `json:"changes,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// ReportStatus is how a role ended its turn.
type ReportStatus string

const (
	ReportDone     ReportStatus = "done"
	ReportBlocked  ReportStatus = "blocked"
	ReportFindings ReportStatus = "findings"
)

// Question is a blocked role's question for another role.
type Question struct {
	Topic RoleID `json:"topic"`
	Text  string `json:"text"`
}

// FindingSeverity says whether a review finding must be fixed before delivery.
type FindingSeverity string

const (
	// SeverityBlocking (the default) must be fixed: it becomes a findings
	// item for the reviewed work's owner.
	SeverityBlocking FindingSeverity = "blocking"
	// SeverityMinor is recorded in the review but does not need a fix round:
	// an approved review may carry minor findings.
	SeverityMinor FindingSeverity = "minor"
)

// Finding is one review finding.
type Finding struct {
	Title    string          `json:"title"`
	Detail   string          `json:"detail,omitempty"`
	Severity FindingSeverity `json:"severity,omitempty" jsonschema:"blocking (must be fixed before delivery; the default) or minor (worth noting, no fix round)."`
}

// Blocking reports whether the finding needs a fix (empty severity = blocking).
func (f Finding) Blocking() bool { return f.Severity != SeverityMinor }

// blockingFindings counts the findings that need a fix.
func blockingFindings(fs []Finding) int {
	n := 0
	for _, f := range fs {
		if f.Blocking() {
			n++
		}
	}
	return n
}

// changesRequested reports whether a review report asks for changes: an
// explicit changes_requested, or status findings without an approval.
func (rep Report) changesRequested() bool {
	return rep.Verdict == VerdictChangesRequested || (rep.Status == ReportFindings && rep.Verdict != VerdictApproved)
}

// Report is the structured end of a role turn.
type Report struct {
	Status    ReportStatus `json:"status"`
	Summary   string       `json:"summary"`
	Questions []Question   `json:"questions,omitempty"`
	Findings  []Finding    `json:"findings,omitempty"`
	Verdict   Verdict      `json:"verdict,omitempty"`
	// Docs names the documents the role wrote (bare file names in the
	// pack's artifacts folder). The JSON key stays "docs" for compatibility.
	Docs []string `json:"docs,omitempty"`
	// Risk is the risk the role assessed (risk-based gates read it).
	Risk RiskLevel `json:"risk,omitempty"`
	// Artifacts are named outputs of the turn (optional, additive to Docs).
	Artifacts []ArtifactRef `json:"artifacts,omitempty"`
	// Unmet lists requirements of the request or the user's process that the
	// role could not meet (optional). The Orchestrator sees them and must
	// resolve them before delivering.
	Unmet []string `json:"unmet,omitempty"`
}

// ArtifactRef is one named output of a role turn.
type ArtifactRef struct {
	Name string `json:"name"`
	Path string `json:"path,omitempty"`
}

// Handoff is one assignment of items to a role, and its result.
type Handoff struct {
	ID    string   `json:"id"`
	Role  RoleID   `json:"role"`
	Items []string `json:"items"`
	// Work is the common work of the items (empty: none).
	Work      string        `json:"work,omitempty"`
	Text      string        `json:"text"`
	Status    HandoffStatus `json:"status"`
	At        time.Time     `json:"at"`
	StartedAt *time.Time    `json:"startedAt,omitempty"`
	EndedAt   *time.Time    `json:"endedAt,omitempty"`
	Report    *Report       `json:"report,omitempty"`
	Error     string        `json:"error,omitempty"`
	// Seen is set once the Orchestrator was told about the result.
	Seen bool `json:"seen,omitempty"`
	// Attempt counts starts; a turn reports against the attempt it ran.
	Attempt int `json:"attempt,omitempty"`
	// Created lists the items the report created (clarifications, findings).
	Created []string `json:"created,omitempty"`
	// Pending is a report submitted during the turn, applied when it ends.
	Pending *Report `json:"pending,omitempty"`
	// Interrupted is set when a server restart cut the last attempt off;
	// the next handoff message says so. Recoveries counts such restarts.
	Interrupted bool `json:"interrupted,omitempty"`
	Recoveries  int  `json:"recoveries,omitempty"`
	// StopRequest is set while the Orchestrator's interrupt waits to be
	// applied by the driver running the turn.
	StopRequest *StopRequest `json:"stopRequest,omitempty"`
	// Redirect is the Orchestrator's correction for the next attempt;
	// Redirects counts redirects of this handoff.
	Redirect  string `json:"redirect,omitempty"`
	Redirects int    `json:"redirects,omitempty"`
	// Progress is the latest sample of the running turn.
	Progress *HandoffProgress `json:"progress,omitempty"`
	// Gate is set on a handoff the user's "request changes" at that gate
	// queued; GateFeedback is the user's feedback for its next message.
	Gate         string `json:"gate,omitempty"`
	GateFeedback string `json:"gateFeedback,omitempty"`
}

// Item returns the item with id, or nil.
func (r *Run) Item(id string) *Item {
	for i := range r.Items {
		if r.Items[i].ID == id {
			return &r.Items[i]
		}
	}
	return nil
}

// Handoff returns the handoff with id, or nil.
func (r *Run) Handoff(id string) *Handoff {
	for i := range r.Handoffs {
		if r.Handoffs[i].ID == id {
			return &r.Handoffs[i]
		}
	}
	return nil
}

// Children returns the items whose parent is id.
func (r *Run) Children(id string) []*Item {
	var out []*Item
	for i := range r.Items {
		if r.Items[i].Parent == id {
			out = append(out, &r.Items[i])
		}
	}
	return out
}

// CreateItem adds an item. The owner comes from the kind; a clarification
// kind needs an explicit owner that is a pack role.
func (r *Run) CreateItem(kind KindID, title, detail string, owner RoleID, parent string, now time.Time) (*Item, error) {
	r.normalize()
	k := r.Pack.Kind(kind)
	if k == nil {
		return nil, fmt.Errorf("unknown kind %q", kind)
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, errors.New("an item needs a title")
	}
	switch {
	case k.Clarification || k.AnyOwner:
		if owner == "" {
			return nil, fmt.Errorf("%s items need an owner role", k.ID)
		}
		if r.Pack.Role(owner) == nil {
			return nil, fmt.Errorf("unknown role %q", owner)
		}
	case owner != "" && owner != k.Owner:
		return nil, fmt.Errorf("%s items belong to %s", k.ID, r.Pack.RoleName(k.Owner))
	default:
		owner = k.Owner
	}
	work := ""
	if parent != "" {
		p := r.Item(parent)
		if p == nil {
			return nil, fmt.Errorf("unknown parent item %q", parent)
		}
		// A child belongs to its parent's work, whoever creates it (the
		// Orchestrator's tools or a report's findings), so it runs in that
		// work's role session.
		work = p.Work
	}
	r.Seq[kind]++
	it := Item{
		ID: fmt.Sprintf("%s-%d", k.Prefix, r.Seq[kind]), Kind: kind, Title: title, Detail: strings.TrimSpace(detail),
		Owner: owner, Status: ItemOpen, Parent: parent, Work: work, CreatedAt: now, UpdatedAt: now,
	}
	r.Items = append(r.Items, it)
	r.UpdatedAt = now
	return &r.Items[len(r.Items)-1], nil
}

// MaxWorkLen bounds a work label.
const MaxWorkLen = 48

// NormalizeWork turns a work label into its slug form ("" stays ""): lower
// case, spaces become '-', only letters, digits, '-', '_' and '.'.
func NormalizeWork(s string) (string, error) {
	w := strings.ToLower(strings.TrimSpace(s))
	w = strings.Join(strings.Fields(w), "-")
	if w == "" {
		return "", nil
	}
	bad := len(w) > MaxWorkLen
	for i, c := range w {
		alnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !alnum && (i == 0 || (c != '-' && c != '_' && c != '.')) {
			bad = true
			break
		}
	}
	if bad {
		return "", fmt.Errorf("work %q: use up to %d letters, digits, '-', '_' or '.'", s, MaxWorkLen)
	}
	return w, nil
}

// SetItemWork sets the work of an item that has not started yet.
func (r *Run) SetItemWork(id, work string) error {
	w, err := NormalizeWork(work)
	if err != nil {
		return err
	}
	it := r.Item(id)
	if it == nil {
		return fmt.Errorf("unknown item %q", id)
	}
	if it.Work == w {
		return nil
	}
	if it.Status != ItemOpen {
		return fmt.Errorf("%s already started; its work cannot change", id)
	}
	it.Work = w
	it.UpdatedAt = time.Now()
	return nil
}

func workLabel(w string) string {
	if w == "" {
		return "none"
	}
	return w
}

// Assign hands items to role. Every pack rule is checked first; a refusal
// is returned as a *RuleError and recorded as LastRefusal.
func (r *Run) Assign(role RoleID, ids []string, text string, now time.Time) (Handoff, error) {
	r.normalize()
	if rerr := CheckAssign(r, role, ids); rerr != nil {
		r.refused(rerr)
		return Handoff{}, rerr
	}
	work := ""
	for i, id := range ids {
		it := r.Item(id)
		if i == 0 {
			work = it.Work
			continue
		}
		if it.Work != work {
			rerr := &RuleError{Rule: "work", Reason: fmt.Sprintf("%s and %s belong to different works (%s, %s); hand off one work at a time",
				ids[0], id, workLabel(work), workLabel(it.Work))}
			r.refused(rerr)
			return Handoff{}, rerr
		}
	}
	r.LastRefusal = nil
	h := Handoff{
		ID: fmt.Sprintf("H-%d", len(r.Handoffs)+1), Role: role, Items: append([]string(nil), ids...),
		Work: work, Text: strings.TrimSpace(text), Status: HandoffPending, At: now,
	}
	for _, id := range ids {
		it := r.Item(id)
		it.Status = ItemAssigned
		it.UpdatedAt = now
	}
	r.Handoffs = append(r.Handoffs, h)
	r.UpdatedAt = now
	return h, nil
}

// PendingHandoffs returns the handoffs not yet started, in order.
func (r *Run) PendingHandoffs() []*Handoff {
	var out []*Handoff
	for i := range r.Handoffs {
		if r.Handoffs[i].Status == HandoffPending {
			out = append(out, &r.Handoffs[i])
		}
	}
	return out
}

// RunningHandoffs returns the handoffs in progress.
func (r *Run) RunningHandoffs() []*Handoff {
	var out []*Handoff
	for i := range r.Handoffs {
		if r.Handoffs[i].Status == HandoffRunning {
			out = append(out, &r.Handoffs[i])
		}
	}
	return out
}

// UnseenResults returns finished handoffs the Orchestrator was not told
// about yet.
func (r *Run) UnseenResults() []*Handoff {
	var out []*Handoff
	for i := range r.Handoffs {
		h := &r.Handoffs[i]
		if !h.Seen && (h.Status == HandoffDone || h.Status == HandoffFailed) {
			out = append(out, h)
		}
	}
	return out
}

// StartHandoff marks a pending handoff running, unless a rule forbids it
// now (e.g. an exclusive capability already running).
func (r *Run) StartHandoff(id string, now time.Time) error {
	r.normalize()
	h := r.Handoff(id)
	if h == nil || h.Status != HandoffPending {
		return ErrInvalidTransition
	}
	if rs := r.Roles[h.Role]; rs != nil && rs.Status == RoleRunning {
		return &RuleError{Rule: "board", Reason: r.Pack.RoleName(h.Role) + " is already working"}
	}
	if rerr := CheckStart(r, h.Role); rerr != nil {
		return rerr
	}
	items := make([]*Item, 0, len(h.Items))
	for _, iid := range h.Items {
		if it := r.Item(iid); it != nil {
			items = append(items, it)
		}
	}
	if rerr := CheckGates(r, items); rerr != nil {
		return rerr
	}
	t := now
	h.Status, h.StartedAt, h.EndedAt, h.Pending = HandoffRunning, &t, nil, nil
	h.StopRequest, h.Progress = nil, nil // Redirect stays: the next message shows it
	h.Attempt++
	for _, iid := range h.Items {
		if it := r.Item(iid); it != nil && it.Status == ItemAssigned {
			it.Status, it.UpdatedAt = ItemActive, now
		}
	}
	rs := r.Roles[h.Role]
	rs.Status = RoleRunning
	rs.Turns++
	r.UpdatedAt = now
	return nil
}

// SubmitReport validates a role's report for the running attempt of a
// handoff and keeps it until the turn ends (ApplyPending).
func (r *Run) SubmitReport(handoffID string, attempt int, rep Report) error {
	h := r.Handoff(handoffID)
	if h == nil || h.Status != HandoffRunning || h.Attempt != attempt {
		return errors.New("this handoff is no longer running")
	}
	rep.NormalizeUnmet()
	rep.NormalizeSeverities()
	if err := r.ValidateReport(h, rep); err != nil {
		return err
	}
	c := rep
	h.Pending = &c
	return nil
}

// FinishHandoff ends the running attempt of a handoff: its submitted report
// is applied, or the handoff fails with reason (when no report was given).
func (r *Run) FinishHandoff(handoffID string, attempt int, reason string, now time.Time) ([]Item, error) {
	h := r.Handoff(handoffID)
	if h == nil || h.Status != HandoffRunning || h.Attempt != attempt {
		return nil, ErrInvalidTransition
	}
	if h.Pending != nil {
		rep := *h.Pending
		h.Pending = nil
		return r.ApplyReport(handoffID, rep, now)
	}
	if reason == "" {
		reason = "the turn ended without a report"
	}
	return nil, r.FailHandoff(handoffID, reason, now)
}

// FailHandoff records a role turn that ended without a usable report.
func (r *Run) FailHandoff(id, reason string, now time.Time) error {
	h := r.Handoff(id)
	if h == nil || h.Status != HandoffRunning {
		return ErrInvalidTransition
	}
	t := now
	h.Status, h.EndedAt, h.Error = HandoffFailed, &t, reason
	h.Interrupted, h.Pending = false, nil
	h.StopRequest, h.Progress, h.Redirect, h.GateFeedback = nil, nil, "", ""
	for _, iid := range h.Items {
		if it := r.Item(iid); it != nil && !it.Status.Closed() {
			it.Status, it.UpdatedAt = ItemBlocked, now
		}
	}
	if rs := r.Roles[h.Role]; rs != nil {
		rs.Status = RoleFailed
	}
	r.UpdatedAt = now
	return nil
}

const (
	maxReportUnmet    = 20
	maxReportUnmetLen = 500
	maxArtifactDepth  = 4
)

// artifactSegmentRe is one segment of a report file path: mixed case,
// spaces and common punctuation, but never a leading dot or dash.
var artifactSegmentRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._ ()+-]{0,127}$`)

// ValidArtifactPath reports whether p is a relative file path inside the
// pack's artifacts folder: 1 to 4 segments, no "." or "..", no leading "/".
func ValidArtifactPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\\\x00") {
		return false
	}
	segs := strings.Split(p, "/")
	if len(segs) > maxArtifactDepth {
		return false
	}
	for _, s := range segs {
		if s == "." || s == ".." || !artifactSegmentRe.MatchString(s) {
			return false
		}
	}
	return true
}

// NormalizeUnmet trims the report's unmet entries and drops empty ones.
func (rep *Report) NormalizeUnmet() {
	var out []string
	for _, u := range rep.Unmet {
		if u = strings.TrimSpace(u); u != "" {
			out = append(out, u)
		}
	}
	rep.Unmet = out
}

// NormalizeSeverities lower-cases and trims finding severities, so a model's
// "Minor" or " BLOCKING" is accepted as the enum value it means.
func (rep *Report) NormalizeSeverities() {
	if len(rep.Findings) == 0 {
		return
	}
	fs := append([]Finding(nil), rep.Findings...)
	for i := range fs {
		fs[i].Severity = FindingSeverity(strings.ToLower(strings.TrimSpace(string(fs[i].Severity))))
	}
	rep.Findings = fs
}

// ValidateReport checks a report against the pack before it is applied.
func (r *Run) ValidateReport(h *Handoff, rep Report) error {
	switch rep.Status {
	case ReportDone, ReportBlocked, ReportFindings:
	default:
		return fmt.Errorf("status must be done, blocked or findings (got %q)", rep.Status)
	}
	if strings.TrimSpace(rep.Summary) == "" {
		return errors.New("a report needs a summary")
	}
	if !rep.Risk.Valid() {
		return errors.New("risk must be low, medium or high")
	}
	switch rep.Verdict {
	case "", VerdictApproved, VerdictChangesRequested:
	default:
		return fmt.Errorf("verdict must be approved or changes_requested (got %q)", rep.Verdict)
	}
	for i, d := range rep.Docs {
		if !ValidArtifactPath(d) {
			return fmt.Errorf("docs[%d]: %q must be a file path inside the %s folder", i, d, r.Pack.ArtifactsDir())
		}
	}
	for i, a := range rep.Artifacts {
		if !ValidArtifactPath(a.Name) {
			return fmt.Errorf("artifacts[%d].name: %q must be a file path inside the %s folder", i, a.Name, r.Pack.ArtifactsDir())
		}
	}
	if len(rep.Unmet) > maxReportUnmet {
		return fmt.Errorf("unmet: at most %d entries", maxReportUnmet)
	}
	for i, u := range rep.Unmet {
		if len(u) > maxReportUnmetLen {
			return fmt.Errorf("unmet[%d]: at most %d characters", i, maxReportUnmetLen)
		}
	}
	for i, q := range rep.Questions {
		if r.Pack.Role(q.Topic) == nil {
			return fmt.Errorf("questions[%d].topic: unknown role %q", i, q.Topic)
		}
		if strings.TrimSpace(q.Text) == "" {
			return fmt.Errorf("questions[%d].text is empty", i)
		}
	}
	if rep.Status == ReportBlocked && len(rep.Questions) > 0 && r.Pack.BlockedKind == "" {
		return errors.New("this process has no clarification kind for questions")
	}
	review := false
	for _, id := range h.Items {
		if it := r.Item(id); it != nil {
			if k := r.Pack.Kind(it.Kind); k != nil && k.Review {
				review = true
			}
		}
	}
	for i, f := range rep.Findings {
		if strings.TrimSpace(f.Title) == "" {
			return fmt.Errorf("findings[%d].title is empty", i)
		}
		switch f.Severity {
		case "", SeverityBlocking, SeverityMinor:
		default:
			return fmt.Errorf("findings[%d].severity must be blocking or minor (got %q)", i, f.Severity)
		}
	}
	findings := rep.Status == ReportFindings || rep.Verdict == VerdictChangesRequested || len(rep.Findings) > 0
	if findings && !review {
		return errors.New("only a review can report findings")
	}
	if review && rep.Status == ReportDone && rep.Verdict == "" {
		return errors.New("a review needs a verdict: approved or changes_requested")
	}
	// Approval and findings are separate: an approved review may list minor
	// findings (recorded, no fix round), never a blocking one.
	if rep.Verdict == VerdictApproved && blockingFindings(rep.Findings) > 0 {
		return errors.New("an approved review cannot have blocking findings: use verdict changes_requested, or mark findings that do not need a fix before delivery as severity minor")
	}
	if rep.changesRequested() {
		if len(rep.Findings) == 0 {
			return errors.New("changes were requested without findings")
		}
		if blockingFindings(rep.Findings) == 0 {
			return errors.New("changes were requested but every finding is minor: approve the review and keep the minor findings in it")
		}
		if r.Pack.FindingsKind == "" {
			return errors.New("this process has no kind for review findings")
		}
	}
	return nil
}

// rootWork returns the topmost work item on it's parent chain (it included).
func (r *Run) rootWork(it *Item, kind KindID) *Item {
	var root *Item
	seen := map[string]bool{}
	for cur := it; cur != nil && !seen[cur.ID]; cur = r.Item(cur.Parent) {
		seen[cur.ID] = true
		if kind == "" {
			if k := r.Pack.Kind(cur.Kind); k != nil && k.Work {
				root = cur
			}
		} else if cur.Kind == kind {
			root = cur
		}
		if cur.Parent == "" {
			break
		}
	}
	return root
}

func (r *Run) finishItem(it *Item, now time.Time) {
	r.DoneSeq++
	it.Status, it.DoneSeq, it.UpdatedAt = ItemDone, r.DoneSeq, now
	r.unblockParent(it, now)
}

// unblockParent reopens a blocked parent once all its clarifications are done.
func (r *Run) unblockParent(it *Item, now time.Time) {
	k := r.Pack.Kind(it.Kind)
	if k == nil || !k.Clarification || it.Parent == "" {
		return
	}
	p := r.Item(it.Parent)
	if p == nil || p.Status != ItemBlocked {
		return
	}
	for _, c := range r.Children(p.ID) {
		if ck := r.Pack.Kind(c.Kind); ck != nil && ck.Clarification && !c.Status.Closed() {
			return
		}
	}
	p.Status, p.UpdatedAt = ItemOpen, now
}

// ApplyReport applies a role's report to the board and returns the items
// it created (clarifications or findings).
func (r *Run) ApplyReport(handoffID string, rep Report, now time.Time) ([]Item, error) {
	r.normalize()
	h := r.Handoff(handoffID)
	if h == nil || h.Status != HandoffRunning {
		return nil, ErrInvalidTransition
	}
	if err := r.ValidateReport(h, rep); err != nil {
		return nil, err
	}
	var created []Item
	add := func(kind KindID, title, detail string, owner RoleID, parent string) error {
		it, err := r.CreateItem(kind, title, detail, owner, parent, now)
		if err != nil {
			return err
		}
		created = append(created, *it)
		return nil
	}
	for _, id := range h.Items {
		it := r.Item(id)
		if it == nil || it.Status.Closed() {
			continue
		}
		k := r.Pack.Kind(it.Kind)
		docs := append([]string(nil), rep.Docs...)
		for _, a := range rep.Artifacts {
			if !containsString(docs, a.Name) {
				docs = append(docs, a.Name)
			}
		}
		if len(docs) == 0 && k != nil && k.Produces != "" && rep.Status != ReportBlocked {
			docs = []string{k.Produces}
		}
		if len(docs) > 0 {
			it.Docs = docs
		}
		if rep.Risk != "" {
			it.Risk = rep.Risk
		}
		switch {
		case rep.Status == ReportBlocked:
			it.Status, it.UpdatedAt = ItemBlocked, now
		case k != nil && k.Review && rep.changesRequested():
			it.Verdict = VerdictChangesRequested
			r.finishItem(it, now)
			target := it
			if p := r.Item(it.Parent); p != nil {
				target = p
			}
			if root := r.rootWork(target, ""); root != nil {
				root.Loops++
				root.UpdatedAt = now
			}
			// A finding is work on the reviewed item: it goes to that item's
			// owner (packs whose findings kind needs an explicit owner would
			// otherwise reject the whole review report).
			findingOwner := RoleID("")
			if fk := r.Pack.Kind(r.Pack.FindingsKind); fk != nil && (fk.Clarification || fk.AnyOwner) {
				findingOwner = target.Owner
				if r.Pack.Role(findingOwner) == nil {
					findingOwner = h.Role
				}
			}
			// Only blocking findings need a fix round; minor ones stay in the
			// review's report.
			for _, f := range rep.Findings {
				if !f.Blocking() {
					continue
				}
				if err := add(r.Pack.FindingsKind, f.Title, f.Detail, findingOwner, target.ID); err != nil {
					return nil, err
				}
			}
		case k != nil && k.Review:
			it.Verdict = VerdictApproved
			r.finishItem(it, now)
		default:
			if k != nil && k.Clarification {
				it.Answer = strings.TrimSpace(rep.Summary)
			}
			r.finishItem(it, now)
		}
	}
	if rep.Status == ReportBlocked && len(h.Items) > 0 && len(rep.Questions) > 0 {
		parent := h.Items[0]
		// The questions hang under the first item; the handoff's other
		// items are not waiting on them and go back to open.
		for _, id := range h.Items[1:] {
			if it := r.Item(id); it != nil && it.Status == ItemBlocked {
				it.Status, it.UpdatedAt = ItemOpen, now
			}
		}
		for _, q := range rep.Questions {
			title := q.Text
			if rs := []rune(title); len(rs) > 80 {
				title = string(rs[:80]) + "…"
			}
			if err := add(r.Pack.BlockedKind, title, q.Text, q.Topic, parent); err != nil {
				return nil, err
			}
		}
	}
	t := now
	repCopy := rep
	h.Status, h.EndedAt, h.Report = HandoffDone, &t, &repCopy
	h.Interrupted = false
	h.StopRequest, h.Progress, h.Redirect, h.GateFeedback = nil, nil, "", ""
	if rep.Risk.Rank() > r.Risk.Rank() {
		r.Risk = rep.Risk
	}
	for _, it := range created {
		h.Created = append(h.Created, it.ID)
	}
	if rs := r.Roles[h.Role]; rs != nil {
		rs.Status = RoleIdle
	}
	r.UpdatedAt = now
	return created, nil
}

// RequestDeliver asks the driver to deliver, if the delivery rule passes.
func (r *Run) RequestDeliver(summary string) error {
	if !r.Status.Open() {
		return ErrInvalidTransition
	}
	if rerr := CheckDeliver(r); rerr != nil {
		r.refused(rerr)
		return rerr
	}
	r.LastRefusal = nil
	r.DeliverRequested = true
	r.DeliverSummary = strings.TrimSpace(summary)
	return nil
}

// CancelItems closes items that are no longer needed. Items being worked on
// (a running handoff) are refused. Open clarifications of a cancelled item
// are cancelled with it, pending handoffs lose the cancelled items (and fail
// when nothing is left), and a parent waiting only on cancelled
// clarifications reopens.
func (r *Run) CancelItems(ids []string, reason string, now time.Time) error {
	r.normalize()
	if !r.Status.Open() {
		return &RuleError{Rule: "board", Reason: fmt.Sprintf("the run is %s", r.Status)}
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return &RuleError{Rule: "board", Reason: "a reason is required to cancel items"}
	}
	if len(ids) == 0 {
		return &RuleError{Rule: "board", Reason: "no items to cancel"}
	}
	for _, id := range ids {
		it := r.Item(id)
		if it == nil {
			return &RuleError{Rule: "board", Reason: fmt.Sprintf("unknown item %q", id)}
		}
		switch it.Status {
		case ItemOpen, ItemBlocked, ItemAssigned:
		case ItemActive:
			if it.External == nil {
				return &RuleError{Rule: "board", Reason: fmt.Sprintf("%s is being worked on; wait for its handoff or pause the run", id)}
			}
		default:
			return &RuleError{Rule: "board", Reason: fmt.Sprintf("%s is already %s", id, it.Status)}
		}
	}
	cancelled := map[string]bool{}
	var cancel func(it *Item)
	cancel = func(it *Item) {
		if cancelled[it.ID] || it.Status.Closed() || (it.Status == ItemActive && it.External == nil) {
			return
		}
		it.Status, it.Answer, it.UpdatedAt = ItemCancelled, "cancelled: "+reason, now
		cancelled[it.ID] = true
		for _, c := range r.Children(it.ID) {
			if k := r.Pack.Kind(c.Kind); k != nil && k.Clarification {
				cancel(c)
			}
		}
	}
	for _, id := range ids {
		cancel(r.Item(id))
	}
	for i := range r.Handoffs {
		h := &r.Handoffs[i]
		if h.Status != HandoffPending {
			continue
		}
		kept := h.Items[:0:0]
		for _, id := range h.Items {
			if !cancelled[id] {
				kept = append(kept, id)
			}
		}
		if len(kept) == len(h.Items) {
			continue
		}
		h.Items = kept
		if len(kept) == 0 {
			t := now
			h.Status, h.EndedAt, h.Error, h.Seen = HandoffFailed, &t, "cancelled: "+reason, true
			h.Pending, h.Interrupted = nil, false
		}
	}
	for id := range cancelled {
		r.unblockParent(r.Item(id), now)
	}
	r.UpdatedAt = now
	return nil
}

// RequestInterrupt records the Orchestrator's request to redirect or stop a
// running handoff. The agent is not touched here: the driver running the
// turn sees the request and applies it (ApplyInterrupt). A rule refusal is
// returned as a *RuleError and recorded.
func (r *Run) RequestInterrupt(id string, mode InterruptMode, reason string, now time.Time) error {
	r.normalize()
	if !r.Status.Open() {
		return ErrInvalidTransition
	}
	board := func(msg string) error { return &RuleError{Rule: "board", Reason: msg} }
	h := r.Handoff(id)
	if h == nil {
		return board(fmt.Sprintf("unknown handoff %q", id))
	}
	if h.Status != HandoffRunning {
		return board(id + " is not running")
	}
	if h.StopRequest != nil {
		return board(id + " is already being stopped")
	}
	if !mode.Valid() {
		return board("mode must be redirect or stop")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return board("a reason is required")
	}
	if rerr := CheckInterrupt(r, h); rerr != nil {
		r.refused(rerr)
		return rerr
	}
	r.LastRefusal = nil
	h.StopRequest = &StopRequest{Mode: mode, Reason: reason, At: now}
	r.UpdatedAt = now
	return nil
}

// ApplyInterrupt resolves the stop request of a running handoff attempt.
// A report the role already submitted wins: it is applied and the request
// dropped (applied=false). Otherwise a redirect puts the handoff back to
// pending with the Orchestrator's correction, and a stop fails it.
func (r *Run) ApplyInterrupt(id string, attempt int, now time.Time) (bool, error) {
	r.normalize()
	h := r.Handoff(id)
	if h == nil || h.Status != HandoffRunning || h.Attempt != attempt || h.StopRequest == nil {
		return false, nil
	}
	if h.Pending != nil {
		_, err := r.FinishHandoff(id, attempt, "", now)
		return false, err
	}
	req := *h.StopRequest
	for _, iid := range h.Items {
		if it := r.Item(iid); it != nil {
			it.Interrupts++
		}
	}
	name := fmt.Sprintf("%s (%s)", h.ID, r.Pack.RoleName(h.Role))
	if req.Mode == InterruptStop {
		if err := r.FailHandoff(id, "stopped by the Orchestrator: "+req.Reason, now); err != nil {
			return false, err
		}
		h.Seen = true // the Orchestrator asked for it
		if rs := r.Roles[h.Role]; rs != nil {
			rs.Status = RoleIdle
		}
		return true, nil
	}
	h.Status, h.StartedAt = HandoffPending, nil
	h.Redirect, h.Redirects = req.Reason, h.Redirects+1
	h.StopRequest, h.Progress = nil, nil
	for _, iid := range h.Items {
		if it := r.Item(iid); it != nil && it.Status == ItemActive {
			it.Status, it.UpdatedAt = ItemAssigned, now
		}
	}
	if rs := r.Roles[h.Role]; rs != nil && rs.Status == RoleRunning {
		rs.Status = RoleIdle
	}
	r.Notices = append(r.Notices, name+" was redirected by the Orchestrator: "+req.Reason)
	r.UpdatedAt = now
	return true, nil
}

// SetProgress records a progress sample of a running attempt.
func (r *Run) SetProgress(id string, attempt int, p HandoffProgress) bool {
	h := r.Handoff(id)
	if h == nil || h.Status != HandoffRunning || h.Attempt != attempt {
		return false
	}
	c := p
	h.Progress = &c
	return true
}

// OpenItems counts the items that are not closed.
func (r *Run) OpenItems() int {
	n := 0
	for _, it := range r.Items {
		if !it.Status.Closed() {
			n++
		}
	}
	return n
}

// MarkSeen records that the Orchestrator was told about these handoffs.
func (r *Run) MarkSeen(ids []string) {
	for _, id := range ids {
		if h := r.Handoff(id); h != nil {
			h.Seen = true
		}
	}
}

// maxRefusals bounds the refusal log of a run.
const maxRefusals = 20

func (r *Run) refused(e *RuleError) {
	r.LastRefusal = e
	r.Refusals = append(r.Refusals, *e)
	if len(r.Refusals) > maxRefusals {
		r.Refusals = r.Refusals[len(r.Refusals)-maxRefusals:]
	}
}

func containsString(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
