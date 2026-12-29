package process

import (
	"fmt"
	"path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// DossierOutcome is how a delivery ended.
type DossierOutcome string

const (
	// DossierPullRequest: delivered as a pull request.
	DossierPullRequest DossierOutcome = "pull_request"
	// DossierInPlace: delivered without a PR (a standalone sandbox, a Bot).
	DossierInPlace DossierOutcome = "in_place"
)

// Dossier bounds: the record lives in the run JSON (Code Cloud and Bots).
const (
	DossierMaxItems   = 100
	DossierMaxGates   = 20
	dossierSummaryMax = 300
	dossierTextMax    = 2000
)

// DossierUsage is the Orchestrator's share of a run's cost.
type DossierUsage struct {
	Turns int   `json:"turns"`
	Usage Usage `json:"usage"`
}

// DossierRole is one role's share of a run's cost.
type DossierRole struct {
	Role  RoleID `json:"role"`
	Name  string `json:"name"`
	Turns int    `json:"turns"`
	Usage Usage  `json:"usage"`
}

// DossierItem is one done work item.
type DossierItem struct {
	ID        string  `json:"id"`
	Kind      KindID  `json:"kind"`
	KindLabel string  `json:"kindLabel"`
	Title     string  `json:"title"`
	Owner     RoleID  `json:"owner,omitempty"`
	OwnerName string  `json:"ownerName,omitempty"`
	Loops     int     `json:"loops,omitempty"`
	Summary   string  `json:"summary,omitempty"`
	Verdict   Verdict `json:"verdict,omitempty"`
}

// DossierGate is one decided approval gate.
type DossierGate struct {
	ID        string     `json:"id"`
	KindLabel string     `json:"kindLabel"`
	Status    GateStatus `json:"status"`
	DecidedAt *time.Time `json:"decidedAt,omitempty"`
	Feedback  string     `json:"feedback,omitempty"`
}

// Dossier summarizes a delivery: what was done, by whom, the reviews and
// approvals, time and tokens. It is built when the run is delivered
// (MarkDelivered) and kept on the run, so earlier runs keep theirs.
type Dossier struct {
	Delivery     int            `json:"delivery"`
	Request      string         `json:"request"`
	Track        TrackID        `json:"track"`
	Pack         string         `json:"pack"`
	PackVersion  string         `json:"packVersion"`
	PackDigest   string         `json:"packDigest"`
	Outcome      DossierOutcome `json:"outcome"`
	PRURL        string         `json:"prUrl,omitempty"`
	Summary      string         `json:"summary,omitempty"`
	StartedAt    time.Time      `json:"startedAt"`
	DeliveredAt  time.Time      `json:"deliveredAt"`
	LeadSeconds  int64          `json:"leadSeconds"`
	Usage        Usage          `json:"usage"`
	Orchestrator DossierUsage   `json:"orchestrator"`
	Roles        []DossierRole  `json:"roles,omitempty"`
	Documents    []string       `json:"documents,omitempty"`
	Items        []DossierItem  `json:"items,omitempty"`
	ItemsOmitted int            `json:"itemsOmitted,omitempty"`
	Cancelled    int            `json:"cancelled,omitempty"`
	Gates        []DossierGate  `json:"gates,omitempty"`
	Risk         RiskLevel      `json:"risk,omitempty"`
	Refusals     int            `json:"refusals,omitempty"`
	Recoveries   int            `json:"recoveries,omitempty"`
	Interrupts   int            `json:"interrupts,omitempty"`
}

// ClipRunes trims s and clips it to n runes (rune-safe), ending with "…".
func ClipRunes(s string, n int) string { return clipRunes(s, n) }

func clipRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n])) + "…"
}

func nonNeg(u Usage) Usage {
	if u.InputTokens < 0 {
		u.InputTokens = 0
	}
	if u.OutputTokens < 0 {
		u.OutputTokens = 0
	}
	if u.Seconds < 0 {
		u.Seconds = 0
	}
	return u
}

// BuildDossier projects the run into its delivery dossier (pure).
func BuildDossier(r *Run, now time.Time) *Dossier {
	d := &Dossier{
		Delivery:    r.Deliveries,
		Request:     clipRunes(r.Request, dossierTextMax),
		Track:       r.Track,
		Pack:        r.Pack.Name,
		PackVersion: r.PackVersion,
		PackDigest:  r.PackDigest,
		Outcome:     DossierInPlace,
		PRURL:       r.PRURL,
		Summary:     clipRunes(r.DeliverSummary, dossierTextMax),
		StartedAt:   r.StartedAt,
		DeliveredAt: now,
		Usage:       r.Usage,
		Risk:        r.Risk,
		Refusals:    len(r.Refusals),
		Recoveries:  r.Recoveries,
	}
	if r.PRURL != "" {
		d.Outcome = DossierPullRequest
	}
	if lead := int64(now.Sub(r.StartedAt).Seconds()); lead > 0 {
		d.LeadSeconds = lead
	}
	orch := r.Usage
	for _, rs := range r.Pack.Roles {
		st := r.Roles[rs.ID]
		if st == nil || st.Turns == 0 {
			continue
		}
		d.Roles = append(d.Roles, DossierRole{Role: rs.ID, Name: rs.Name, Turns: st.Turns, Usage: st.Usage})
		orch.InputTokens -= st.Usage.InputTokens
		orch.OutputTokens -= st.Usage.OutputTokens
		orch.Seconds -= st.Usage.Seconds
	}
	d.Orchestrator = DossierUsage{Turns: r.OrchTurns, Usage: nonNeg(orch)}

	last := map[string]string{}
	for _, h := range r.Handoffs {
		if h.Status != HandoffDone || h.Report == nil {
			continue
		}
		if h.Report.Status != ReportDone && h.Report.Verdict == "" {
			continue
		}
		for _, id := range h.Items {
			last[id] = clipRunes(h.Report.Summary, dossierSummaryMax)
		}
	}
	var done []*Item
	seenDoc := map[string]bool{}
	for i := range r.Items {
		it := &r.Items[i]
		switch it.Status {
		case ItemCancelled:
			d.Cancelled++
		case ItemDone:
			done = append(done, it)
			for _, doc := range it.Docs {
				p := doc
				if r.FeatureDir != "" {
					p = path.Join(r.FeatureDir, doc)
				}
				if !seenDoc[p] {
					seenDoc[p] = true
					d.Documents = append(d.Documents, p)
				}
			}
		}
		d.Interrupts += it.Interrupts
	}
	sort.SliceStable(done, func(a, b int) bool { return done[a].DoneSeq < done[b].DoneSeq })
	if len(done) > DossierMaxItems {
		d.ItemsOmitted = len(done) - DossierMaxItems
		done = done[d.ItemsOmitted:]
	}
	for _, it := range done {
		di := DossierItem{ID: it.ID, Kind: it.Kind, KindLabel: r.Pack.KindLabel(it.Kind), Title: clipRunes(it.Title, dossierSummaryMax),
			Owner: it.Owner, Loops: it.Loops, Summary: last[it.ID], Verdict: it.Verdict}
		if it.Owner != "" {
			di.OwnerName = r.Pack.RoleName(it.Owner)
		}
		d.Items = append(d.Items, di)
	}
	for _, g := range r.Gates {
		if g.Status != GateApproved && g.Status != GateChangesRequested {
			continue
		}
		d.Gates = append(d.Gates, DossierGate{ID: g.ID, KindLabel: r.Pack.KindLabel(g.Kind), Status: g.Status,
			DecidedAt: g.DecidedAt, Feedback: clipRunes(g.Feedback, dossierSummaryMax)})
	}
	if len(d.Gates) > DossierMaxGates {
		d.Gates = d.Gates[len(d.Gates)-DossierMaxGates:]
	}
	return d
}

// FormatLead renders a lead time: "<1 min", "N min" or "Hh Mm".
func FormatLead(seconds int64) string {
	switch {
	case seconds < 60:
		return "<1 min"
	case seconds < 3600:
		return fmt.Sprintf("%d min", seconds/60)
	}
	return fmt.Sprintf("%dh %dm", seconds/3600, (seconds%3600)/60)
}

func tokens(u Usage) int64 { return u.InputTokens + u.OutputTokens }

// mdText makes agent- or user-written text safe inline markdown: one line,
// no HTML, links, headings or table pipes.
func mdText(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.NewReplacer(`\`, `\\`, "<", "&lt;", ">", "&gt;", "[", `\[`, "]", `\]`, "|", `\|`, "#", `\#`, "`", "\\`", "*", `\*`, "_", `\_`).Replace(s)
}

// DossierMarkdown renders d as a markdown section (for PR bodies).
func DossierMarkdown(d *Dossier) string { return dossierMarkdown(d, true, len(d.itemsOrNil())) }

func (d *Dossier) itemsOrNil() []DossierItem {
	if d == nil {
		return nil
	}
	return d.Items
}

// DossierMarkdownLimit renders d within max bytes: it drops the item
// summaries first, then the oldest items, and ends with a pointer to the
// Process tab when anything was left out ("" when even the header does not
// fit).
func DossierMarkdownLimit(d *Dossier, max int) string {
	if d == nil || max <= 0 {
		return ""
	}
	if s := dossierMarkdown(d, true, len(d.Items)); len(s) <= max {
		return s
	}
	const more = "\n_Shortened to fit the pull request; the full Delivery Dossier is in the session's Process tab._\n"
	for n := len(d.Items); ; n /= 2 {
		if s := dossierMarkdown(d, false, n) + more; len(s) <= max {
			return s
		}
		if n == 0 {
			return ""
		}
	}
}

// dossierMarkdown renders d with the last n items (with or without their
// report summaries).
func dossierMarkdown(d *Dossier, summaries bool, n int) string {
	if d == nil {
		return ""
	}
	items := d.Items
	omitted := d.ItemsOmitted
	if n < len(items) {
		omitted += len(items) - n
		items = items[len(items)-n:]
	}
	var b strings.Builder
	b.WriteString("\n## Delivery dossier\n\n")
	fmt.Fprintf(&b, "Delivery %d · lead time %s · %d in / %d out tokens\n", d.Delivery, FormatLead(d.LeadSeconds), d.Usage.InputTokens, d.Usage.OutputTokens)
	if len(items) > 0 || omitted > 0 {
		b.WriteString("\n### What was done\n\n")
		for _, it := range items {
			fmt.Fprintf(&b, "- %s %s: %s", mdText(it.ID), mdText(it.KindLabel), mdText(it.Title))
			var meta []string
			if it.OwnerName != "" {
				meta = append(meta, mdText(it.OwnerName))
			}
			if it.Loops > 0 {
				meta = append(meta, fmt.Sprintf("%d review loops", it.Loops))
			}
			if len(meta) > 0 {
				fmt.Fprintf(&b, " (%s)", strings.Join(meta, ", "))
			}
			b.WriteString("\n")
			if summaries && it.Summary != "" {
				fmt.Fprintf(&b, "  %s\n", mdText(it.Summary))
			}
		}
		if omitted > 0 {
			fmt.Fprintf(&b, "- … and %d earlier items\n", omitted)
		}
	}
	var reviews []DossierItem
	for _, it := range items {
		if it.Verdict != "" {
			reviews = append(reviews, it)
		}
	}
	if len(reviews) > 0 {
		b.WriteString("\n### Reviews\n\n")
		for _, it := range reviews {
			fmt.Fprintf(&b, "- %s: %s\n", mdText(it.ID), strings.ReplaceAll(string(it.Verdict), "_", " "))
		}
	}
	if len(d.Gates) > 0 {
		b.WriteString("\n### Approvals\n\n")
		for _, g := range d.Gates {
			st := "approved"
			if g.Status == GateChangesRequested {
				st = "changes requested"
				if g.Feedback != "" {
					st += ": " + mdText(g.Feedback)
				}
			}
			fmt.Fprintf(&b, "- %s %s: %s\n", mdText(g.ID), mdText(g.KindLabel), st)
		}
	}
	b.WriteString("\n### Team\n\n")
	fmt.Fprintf(&b, "- Orchestrator: %d turns, %d tokens\n", d.Orchestrator.Turns, tokens(d.Orchestrator.Usage))
	for _, r := range d.Roles {
		fmt.Fprintf(&b, "- %s: %d turns, %d tokens\n", mdText(r.Name), r.Turns, tokens(r.Usage))
	}
	var extra []string
	if d.Risk != "" {
		extra = append(extra, "Risk reported: "+string(d.Risk))
	}
	if d.Refusals > 0 || d.Recoveries > 0 || d.Interrupts > 0 {
		extra = append(extra, fmt.Sprintf("%d refusals, %d recoveries, %d interrupts", d.Refusals, d.Recoveries, d.Interrupts))
	}
	if len(extra) > 0 {
		b.WriteString("\n" + strings.Join(extra, " · ") + "\n")
	}
	return b.String()
}

// DossierChatLink is the link target of the chat summary's "full Dossier"
// link; the Code UI opens the Process tab at the Dossier.
const DossierChatLink = "#dossier"

const dossierChatItems = 10

func fmtTok(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 10_000:
		return fmt.Sprintf("%dk", n/1000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return fmt.Sprint(n)
}

func cell(s string) string { return mdText(s) }

// DossierChatSummary renders a short markdown summary of d for the chat:
// the outcome, the key figures, the work done (at most 10 rows) and the
// approvals as tables, and a link to the full Dossier.
func DossierChatSummary(d *Dossier, standalone bool) string {
	if d == nil {
		return ""
	}
	var b strings.Builder
	head := "Delivered"
	switch {
	case d.Outcome == DossierPullRequest && d.PRURL != "":
		head = "Delivered as a [pull request](" + d.PRURL + ")"
	case standalone:
		head = "Delivered in the sandbox"
	}
	title := "**Delivery Dossier**"
	if d.Delivery > 1 {
		title += fmt.Sprintf(" · delivery %d", d.Delivery)
	}
	fmt.Fprintf(&b, "%s · %s\n\n", title, head)
	done := len(d.Items) + d.ItemsOmitted
	risk := string(d.Risk)
	if risk == "" {
		risk = "—"
	}
	b.WriteString("| Lead time | Tokens in / out | Items done | Risk |\n|---|---|---|---|\n")
	fmt.Fprintf(&b, "| %s | %s / %s | %d | %s |\n", FormatLead(d.LeadSeconds), fmtTok(d.Usage.InputTokens), fmtTok(d.Usage.OutputTokens), done, risk)
	if len(d.Items) > 0 {
		b.WriteString("\n**What was done**\n\n| Item | Title | Owner | Review |\n|---|---|---|---|\n")
		rows := d.Items
		if len(rows) > dossierChatItems {
			rows = rows[:dossierChatItems]
		}
		for _, it := range rows {
			review := strings.ReplaceAll(string(it.Verdict), "_", " ")
			if it.Loops > 0 {
				if review != "" {
					review += ", "
				}
				review += fmt.Sprintf("%d review loop", it.Loops)
				if it.Loops > 1 {
					review += "s"
				}
			}
			fmt.Fprintf(&b, "| %s %s | %s | %s | %s |\n", cell(it.KindLabel), it.ID, cell(it.Title), cell(it.OwnerName), review)
		}
		if more := done - len(rows); more > 0 {
			fmt.Fprintf(&b, "\n… and %d more items.\n", more)
		}
	}
	if len(d.Gates) > 0 {
		var gs []string
		for _, g := range d.Gates {
			st := "approved"
			if g.Status == GateChangesRequested {
				st = "changes requested"
			}
			gs = append(gs, fmt.Sprintf("%s %s %s", g.ID, g.KindLabel, st))
		}
		fmt.Fprintf(&b, "\n**Approvals:** %s\n", strings.Join(gs, " · "))
	}
	fmt.Fprintf(&b, "\n[Open the full Delivery Dossier](%s) — reports, team usage and documents are in the Process tab.\n", DossierChatLink)
	return b.String()
}
