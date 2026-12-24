package process

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Approval gates.
//
// A gate is declared in the pack (Pack.Gates): when the items of a kind are
// done, the user must approve the documents they produced before the kinds
// the gate blocks may start. Approval is tied to the documents' content
// (a hash), not to the item: a later change of an approved document raises
// a new gate, an answer that leaves it unchanged raises nothing. Only the
// user decides a gate (DecideGate, called from the owner-only HTTP route);
// no tool exposes it.

// RiskLevel is the risk a role reported for the change.
type RiskLevel string

const (
	RiskLow    RiskLevel = "low"
	RiskMedium RiskLevel = "medium"
	RiskHigh   RiskLevel = "high"
)

// Rank orders risk levels ("" is 0).
func (l RiskLevel) Rank() int {
	switch l {
	case RiskLow:
		return 1
	case RiskMedium:
		return 2
	case RiskHigh:
		return 3
	}
	return 0
}

// Valid reports whether l is empty or a known level.
func (l RiskLevel) Valid() bool { return l == "" || l.Rank() > 0 }

// GateSpec declares one approval gate.
type GateSpec struct {
	ID          string    `yaml:"id" json:"id"`
	Kind        KindID    `yaml:"kind" json:"kind"`
	Documents   []string  `yaml:"documents,omitempty" json:"documents,omitempty"`
	RiskAtLeast RiskLevel `yaml:"risk_at_least,omitempty" json:"riskAtLeast,omitempty"`
	Approver    string    `yaml:"approver,omitempty" json:"approver,omitempty"`
	Blocks      []KindID  `yaml:"blocks,omitempty" json:"blocks,omitempty"`
	Reason      string    `yaml:"reason,omitempty" json:"reason,omitempty"`
}

// GateStatus is the state of a raised gate.
type GateStatus string

const (
	GatePending          GateStatus = "pending"
	GateApproved         GateStatus = "approved"
	GateChangesRequested GateStatus = "changes_requested"
	GateSuperseded       GateStatus = "superseded"
)

// GateSnapshotMax caps the stored text of one gated document.
const GateSnapshotMax = 32 << 10

// GateDoc is one gated document as it was when the gate was raised. Hash
// covers the whole file; Text is a snapshot clipped to GateSnapshotMax
// (Truncated when the file is longer).
type GateDoc struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Hash      string `json:"hash"`
	Exists    bool   `json:"exists"`
	Text      string `json:"text,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Gate is a raised approval gate. Run.Gates is append-only (ids are
// "G-<n>" from its length), so gate ids are never reused.
type Gate struct {
	ID        string     `json:"id"`
	Spec      string     `json:"spec"`
	Kind      KindID     `json:"kind"`
	Item      string     `json:"item,omitempty"`
	Docs      []GateDoc  `json:"docs"`
	Status    GateStatus `json:"status"`
	Reason    string     `json:"reason"`
	Approver  string     `json:"approver"`
	Blocks    []KindID   `json:"blocks"`
	RaisedAt  time.Time  `json:"raisedAt"`
	DecidedAt *time.Time `json:"decidedAt,omitempty"`
	DecidedBy string     `json:"decidedBy,omitempty"`
	Feedback  string     `json:"feedback,omitempty"`
}

// Approval is the approved content of a gate spec's documents.
type Approval struct {
	Gate string    `json:"gate"`
	Docs []GateDoc `json:"docs"`
	At   time.Time `json:"at"`
}

// DocState is a gated document as read from the workspace. Text may be a
// prefix of the file: Hash (when set) is the hash of the whole file and
// Size its length; otherwise Text is the whole file.
type DocState struct {
	Exists bool
	Text   string
	Hash   string
	Size   int64
}

var (
	ErrUnknownGate      = errors.New("unknown gate")
	ErrGateDecided      = errors.New("this approval was already decided")
	ErrFeedbackRequired = errors.New("feedback is required to request changes")
	// ErrGateItemBusy: the gated document is being revised; the user
	// decides on the revised version instead.
	ErrGateItemBusy = errors.New("the document is being revised; decide on the revised version")
)

// HashDoc is the content hash of a document: the first 16 hex digits of
// its sha256 (a missing document has the hash "", see SyncGates).
func HashDoc(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:16]
}

func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut]
}

// GateSpec returns the gate spec with id, or nil.
func (p *Pack) GateSpec(id string) *GateSpec {
	for i := range p.Gates {
		if p.Gates[i].ID == id {
			return &p.Gates[i]
		}
	}
	return nil
}

// GateDocs is the documents a gate reviews: its own list, else the kind's
// produced document.
func (p *Pack) GateDocs(g *GateSpec) []string {
	if len(g.Documents) > 0 {
		return g.Documents
	}
	if k := p.Kind(g.Kind); k != nil && k.Produces != "" {
		return []string{k.Produces}
	}
	return nil
}

// GateBlocks is the kinds a gate holds back: its own list, else every kind
// whose requires rules need the gated kind.
func (p *Pack) GateBlocks(g *GateSpec) []KindID {
	if len(g.Blocks) > 0 {
		return g.Blocks
	}
	var out []KindID
	for _, r := range p.Rules {
		if r.Type == RuleRequires && kindIn(g.Kind, r.Needs) && !kindIn(r.Kind, out) {
			out = append(out, r.Kind)
		}
	}
	return out
}

// GateDocNames is the union of every gate's documents.
func (r *Run) GateDocNames() []string {
	var out []string
	seen := map[string]bool{}
	for i := range r.Pack.Gates {
		for _, d := range r.Pack.GateDocs(&r.Pack.Gates[i]) {
			if !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		}
	}
	return out
}

// PendingGates returns the gates waiting for the user.
func (r *Run) PendingGates() []*Gate {
	var out []*Gate
	for i := range r.Gates {
		if r.Gates[i].Status == GatePending {
			out = append(out, &r.Gates[i])
		}
	}
	return out
}

// Gate returns the gate with id, or nil.
func (r *Run) Gate(id string) *Gate {
	for i := range r.Gates {
		if r.Gates[i].ID == id {
			return &r.Gates[i]
		}
	}
	return nil
}

func (r *Run) pendingGateFor(spec string) *Gate {
	for i := range r.Gates {
		if r.Gates[i].Spec == spec && r.Gates[i].Status == GatePending {
			return &r.Gates[i]
		}
	}
	return nil
}

// kindRisk is the highest risk the latest reports of kind's items gave.
// A revision that reports a lower risk lowers it; a report without a risk
// keeps the item's earlier one.
func (r *Run) kindRisk(kind KindID) RiskLevel {
	var out RiskLevel
	for _, it := range r.Items {
		if it.Kind == kind && it.Status != ItemCancelled && it.Risk.Rank() > out.Rank() {
			out = it.Risk
		}
	}
	return out
}

// gateState says whether gate spec i currently applies (its kind's items
// are done, the risk its items reported is reached) and whether it is
// satisfied, with the reason when it is not. A gate that does not apply
// yet because its items are unfinished is unsatisfied (reason set); one
// that does not apply at all is satisfied with no reason.
func (r *Run) gateState(i int) (applies, satisfied bool, reason string) {
	if r.GatesOff {
		return false, true, ""
	}
	g := &r.Pack.Gates[i]
	label := r.Pack.KindLabel(g.Kind)
	any := false
	for _, it := range r.Items {
		if it.Kind != g.Kind || it.Status == ItemCancelled {
			continue
		}
		any = true
		if it.Status != ItemDone {
			if g.RiskAtLeast != "" {
				return false, false, fmt.Sprintf("%s (%s) must finish first (it reports the risk)", it.ID, label)
			}
			return false, false, fmt.Sprintf("%s (%s) must be done and approved first", it.ID, label)
		}
	}
	if !any {
		return false, true, ""
	}
	if g.RiskAtLeast != "" && r.kindRisk(g.Kind).Rank() < g.RiskAtLeast.Rank() {
		return false, true, ""
	}
	if p := r.pendingGateFor(g.ID); p != nil {
		return true, false, p.ID + " is waiting for the user's approval"
	}
	if r.Approvals[g.ID] != nil {
		return true, true, ""
	}
	return true, false, label + " has not been approved by the user yet"
}

// GateSyncNeeded reports whether the run's gates must be synced with the
// workspace before work goes on: a sync was missed (GateSyncDue: a report
// applied on recovery, or the documents could not be read), or a gate
// applies with neither a pending gate nor an approval.
func (r *Run) GateSyncNeeded() bool {
	if r.GatesOff || len(r.Pack.Gates) == 0 {
		return false
	}
	if r.GateSyncDue {
		return true
	}
	for i := range r.Pack.Gates {
		if applies, _, _ := r.gateState(i); applies && r.pendingGateFor(r.Pack.Gates[i].ID) == nil && r.Approvals[r.Pack.Gates[i].ID] == nil {
			return true
		}
	}
	return false
}

// CheckGates refuses work on items a gate holds back. Clarification items
// and items of the gated kind itself are never held back.
func CheckGates(run *Run, items []*Item) *RuleError {
	p := &run.Pack
	for i := range p.Gates {
		g := &p.Gates[i]
		blocks := p.GateBlocks(g)
		for _, it := range items {
			if it.Kind == g.Kind || !kindIn(it.Kind, blocks) {
				continue
			}
			if k := p.Kind(it.Kind); k == nil || k.Clarification {
				continue
			}
			if _, ok, why := run.gateState(i); !ok {
				generated := it.ID + " cannot start: " + why
				reason := generated
				if s := strings.TrimSpace(g.Reason); s != "" {
					reason = s + " (" + generated + ")"
				}
				return &RuleError{Rule: fmt.Sprintf("gates[%d].%s", i, g.ID), Reason: reason}
			}
		}
	}
	return nil
}

func docHashes(docs []GateDoc) string {
	parts := make([]string, len(docs))
	for i, d := range docs {
		parts[i] = d.Name + "=" + d.Hash
	}
	return strings.Join(parts, ";")
}

func docPaths(docs []GateDoc) string {
	parts := make([]string, len(docs))
	for i, d := range docs {
		parts[i] = d.Path
	}
	return strings.Join(parts, ", ")
}

func stripTexts(docs []GateDoc) {
	for i := range docs {
		docs[i].Text = ""
	}
}

// SyncGates raises a gate for every applying spec whose documents differ
// from the approved ones (and from any pending gate's), superseding a
// pending gate whose documents changed again. docs is keyed by bare file
// name. It returns the ids of the raised gates.
func (r *Run) SyncGates(docs map[string]DocState, now time.Time) []string {
	if r.GatesOff || len(r.Pack.Gates) == 0 {
		return nil
	}
	r.normalize()
	r.GateSyncDue = false
	var raised []string
	for i := range r.Pack.Gates {
		g := &r.Pack.Gates[i]
		applies, _, why := r.gateState(i)
		if !applies {
			// No longer needed at all (e.g. a revision lowered the risk):
			// a waiting card goes away. Unfinished items keep it.
			if p := r.pendingGateFor(g.ID); p != nil && why == "" {
				t := now
				p.Status, p.DecidedAt = GateSuperseded, &t
				stripTexts(p.Docs)
				r.Notices = append(r.Notices, fmt.Sprintf("%s (%s) no longer needs approval", p.ID, r.Pack.KindLabel(g.Kind)))
				r.UpdatedAt = now
			}
			continue
		}
		var cur []GateDoc
		for _, name := range r.Pack.GateDocs(g) {
			st := docs[name]
			d := GateDoc{Name: name, Path: r.FeatureDir + "/" + name, Exists: st.Exists}
			if st.Exists {
				d.Hash, d.Size = st.Hash, st.Size
				if d.Hash == "" {
					d.Hash = HashDoc(st.Text)
				}
				if d.Size < int64(len(st.Text)) {
					d.Size = int64(len(st.Text))
				}
				d.Text = clipBytes(st.Text, GateSnapshotMax)
				d.Truncated = d.Size > int64(len(d.Text))
			}
			cur = append(cur, d)
		}
		key := docHashes(cur)
		if p := r.pendingGateFor(g.ID); p != nil {
			if docHashes(p.Docs) == key {
				continue
			}
			t := now
			p.Status, p.DecidedAt = GateSuperseded, &t
			stripTexts(p.Docs)
		} else if a := r.Approvals[g.ID]; a != nil && docHashes(a.Docs) == key {
			continue
		}
		item := ""
		best := -1
		for _, it := range r.Items {
			if it.Kind == g.Kind && it.Status == ItemDone && it.DoneSeq > best {
				item, best = it.ID, it.DoneSeq
			}
		}
		blocks := r.Pack.GateBlocks(g)
		label := r.Pack.KindLabel(g.Kind)
		reason := strings.TrimSpace(g.Reason)
		if reason == "" {
			reason = fmt.Sprintf("The %s must be approved by the user before %s work starts", label, joinKinds(blocks, ", "))
		}
		approver := g.Approver
		if approver == "" {
			approver = "requester"
		}
		gate := Gate{ID: fmt.Sprintf("G-%d", len(r.Gates)+1), Spec: g.ID, Kind: g.Kind, Item: item, Docs: cur,
			Status: GatePending, Reason: reason, Approver: approver, Blocks: append([]KindID(nil), blocks...), RaisedAt: now}
		r.Gates = append(r.Gates, gate)
		raised = append(raised, gate.ID)
		r.Notices = append(r.Notices, fmt.Sprintf("%s: %s wait for the user's approval (%s). %s work cannot start until the user decides on the approval card; a chat message is not an approval.",
			gate.ID, docPaths(cur), approver, joinKinds(blocks, ", ")))
	}
	if len(raised) > 0 {
		r.UpdatedAt = now
	}
	return raised
}

// DecideGate records the user's decision on a pending gate, exactly once.
// Approve records the documents as approved. Request changes (feedback
// required) hands the gated item back to its owner with the feedback.
func (r *Run) DecideGate(id string, approve bool, feedback, by string, now time.Time) error {
	if !r.Status.Open() {
		return ErrInvalidTransition
	}
	r.normalize()
	g := r.Gate(id)
	if g == nil {
		return ErrUnknownGate
	}
	if g.Status != GatePending {
		return ErrGateDecided
	}
	feedback = strings.TrimSpace(feedback)
	if !approve && feedback == "" {
		return ErrFeedbackRequired
	}
	if it := r.Item(g.Item); !approve && it != nil && it.Status != ItemDone {
		// The owner is already revising it (the Orchestrator reassigned
		// it): the revised version raises its own gate.
		return ErrGateItemBusy
	}
	t := now
	g.DecidedAt, g.DecidedBy = &t, by
	label := r.Pack.KindLabel(g.Kind)
	if approve {
		g.Status = GateApproved
		r.Approvals[g.Spec] = &Approval{Gate: g.ID, Docs: append([]GateDoc(nil), g.Docs...), At: now}
		stripTexts(g.Docs)
		r.Notices = append(r.Notices, fmt.Sprintf("%s (%s) was approved by the user", g.ID, label))
	} else {
		g.Status, g.Feedback = GateChangesRequested, feedback
		stripTexts(g.Docs)
		if it := r.Item(g.Item); it != nil && it.Status == ItemDone {
			it.Status, it.UpdatedAt = ItemAssigned, now
			h := Handoff{ID: fmt.Sprintf("H-%d", len(r.Handoffs)+1), Role: it.Owner, Items: []string{it.ID},
				Text:   fmt.Sprintf("The user requested changes to %s at %s.", docPaths(g.Docs), g.ID),
				Status: HandoffPending, At: now, Gate: g.ID, GateFeedback: feedback}
			r.Handoffs = append(r.Handoffs, h)
			r.Notices = append(r.Notices, fmt.Sprintf("The user requested changes at %s (%s): %s. %s revises %s (handoff %s); do not assign it again.",
				g.ID, label, feedback, r.Pack.RoleName(it.Owner), docPaths(g.Docs), h.ID))
		} else {
			r.Notices = append(r.Notices, fmt.Sprintf("The user requested changes at %s (%s): %s.", g.ID, label, feedback))
		}
	}
	if r.Status == RunWaitingUser {
		_ = r.Wake()
	}
	r.UpdatedAt = now
	return nil
}

// GatesSummary renders the pack's gates as plain sentences.
func GatesSummary(p *Pack) string {
	var b strings.Builder
	for i := range p.Gates {
		g := &p.Gates[i]
		approver := g.Approver
		if approver == "" {
			approver = "requester"
		}
		fmt.Fprintf(&b, "- Gate %s: when the %s items are done", g.ID, p.KindLabel(g.Kind))
		if g.RiskAtLeast != "" {
			fmt.Fprintf(&b, " and the reported risk is at least %s", g.RiskAtLeast)
		}
		fmt.Fprintf(&b, ", the user must approve %s (approver: %s) before %s work starts. A document changed after approval needs approval again; answers that leave it unchanged need none.\n",
			strings.Join(p.GateDocs(g), ", "), approver, joinKinds(p.GateBlocks(g), ", "))
	}
	return strings.TrimRight(b.String(), "\n")
}
