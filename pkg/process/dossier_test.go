package process

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// dossierRun plays REQ (approved at G-1) → CODE → REV with findings →
// the finding fixed → REV approved, and requests delivery.
func dossierRun(t *testing.T) (*Run, string) {
	t.Helper()
	r, _ := gatedReqDone(t, "v1")
	if err := r.DecideGate("G-1", true, "", "u1", t0); err != nil {
		t.Fatal(err)
	}
	code := mk(t, r, "CODE", "", "")
	work(t, r, "dev", []string{code}, Report{Status: ReportDone, Summary: "Coupon field implemented."})
	rev := mk(t, r, "REV", "", code)
	created := work(t, r, "qa", []string{rev}, Report{Status: ReportFindings, Summary: "One issue.", Verdict: VerdictChangesRequested,
		Findings: []Finding{{Title: "Spaces accepted"}}})
	if len(created) != 1 {
		t.Fatalf("findings created %+v", created)
	}
	work(t, r, "dev", []string{created[0].ID}, Report{Status: ReportDone, Summary: "Trimmed input."})
	rev2 := mk(t, r, "REV", "", code)
	work(t, r, "qa", []string{rev2}, Report{Status: ReportDone, Summary: "Looks good.", Verdict: VerdictApproved})
	r.AddUsage("po", Usage{InputTokens: 100, OutputTokens: 10})
	r.AddUsage("dev", Usage{InputTokens: 300, OutputTokens: 30})
	r.AddUsage("", Usage{InputTokens: 50, OutputTokens: 5})
	r.OrchTurns = 4
	if err := r.RequestDeliver("Coupon field."); err != nil {
		t.Fatal(err)
	}
	return r, code
}

func TestBuildDossierContent(t *testing.T) {
	r, code := dossierRun(t)
	at := t0.Add(90 * time.Minute)
	if err := r.MarkDelivered("", at); err != nil {
		t.Fatal(err)
	}
	d := r.Dossier
	if d == nil || d.Outcome != DossierInPlace || d.Delivery != 1 || r.Deliveries != 1 || d.LeadSeconds != 5400 {
		t.Fatalf("dossier %+v", d)
	}
	if d.Request != "Add a coupon field" || d.Summary != "Coupon field." || d.Pack == "" || d.PackDigest == "" {
		t.Fatalf("header %+v", d)
	}
	byID := map[string]DossierItem{}
	for _, it := range d.Items {
		byID[it.ID] = it
	}
	c := byID[code]
	if c.OwnerName != "Developer" || c.Loops != 1 || c.Summary != "Coupon field implemented." || c.KindLabel == "" {
		t.Fatalf("code item %+v", c)
	}
	approved := false
	for _, it := range d.Items {
		approved = approved || (it.Kind == "REV" && it.Verdict == VerdictApproved && it.OwnerName == "QA Engineer")
	}
	if !approved {
		t.Fatalf("no approved review %+v", d.Items)
	}
	if len(d.Documents) == 0 || d.Documents[0] != "docs/coupon/requirements.md" {
		t.Fatalf("documents %v", d.Documents)
	}
	if len(d.Gates) != 1 || d.Gates[0].ID != "G-1" || d.Gates[0].Status != GateApproved {
		t.Fatalf("gates %+v", d.Gates)
	}
	if d.Orchestrator.Turns != 4 || d.Orchestrator.Usage.InputTokens != 50 || d.Orchestrator.Usage.OutputTokens != 5 {
		t.Fatalf("orchestrator %+v", d.Orchestrator)
	}
	var names []string
	for _, ro := range d.Roles {
		names = append(names, string(ro.Role))
	}
	if strings.Join(names, ",") != "po,dev,qa" {
		t.Fatalf("roles %v", names)
	}
	// It survives the run JSON round trip (history keeps raw run JSON).
	raw, _ := json.Marshal(r)
	got, err := DecodeRun(raw)
	if err != nil || got.Dossier == nil || got.Dossier.Delivery != 1 || len(got.Dossier.Items) != len(d.Items) {
		t.Fatalf("round trip %v %+v", err, got.Dossier)
	}
}

func TestDossierPullRequestOutcome(t *testing.T) {
	r := newSoftwareRun(t, nil)
	runToApproved(t, r)
	_ = r.RequestDeliver("done")
	if err := r.MarkDelivered("https://x/pull/1", t0); err != nil {
		t.Fatal(err)
	}
	if r.Dossier.Outcome != DossierPullRequest || r.Dossier.PRURL != "https://x/pull/1" || r.Dossier.LeadSeconds != 0 {
		t.Fatalf("dossier %+v", r.Dossier)
	}
}

func TestDossierCaps(t *testing.T) {
	r := newSoftwareRun(t, nil)
	long := strings.Repeat("é", 1000)
	for i := 0; i < 130; i++ {
		r.Items = append(r.Items, Item{ID: "CODE-" + string(rune('a'+i%26)) + strings.Repeat("x", i/26), Kind: "CODE", Title: long, Owner: "dev", Status: ItemDone, DoneSeq: i + 1})
	}
	r.Items = append(r.Items, Item{ID: "CODE-c", Kind: "CODE", Status: ItemCancelled})
	d := BuildDossier(r, t0)
	if len(d.Items) != DossierMaxItems || d.ItemsOmitted != 30 || d.Cancelled != 1 {
		t.Fatalf("items %d omitted %d cancelled %d", len(d.Items), d.ItemsOmitted, d.Cancelled)
	}
	if d.Items[0].ID != r.Items[30].ID {
		t.Fatalf("kept the wrong items: %s", d.Items[0].ID)
	}
	if n := len([]rune(d.Items[0].Title)); n > dossierSummaryMax+1 || !strings.HasSuffix(d.Items[0].Title, "…") {
		t.Fatalf("title not clipped: %d", n)
	}
	for i := 0; i < 30; i++ {
		now := t0
		r.Gates = append(r.Gates, Gate{ID: "G-x", Kind: "REQ", Status: GateApproved, DecidedAt: &now})
	}
	if d := BuildDossier(r, t0); len(d.Gates) != DossierMaxGates {
		t.Fatalf("gates %d", len(d.Gates))
	}
	if !strings.Contains(DossierMarkdown(d), "… and 30 earlier items") {
		t.Fatal("markdown lacks the omitted line")
	}
}

func TestDossierRebuiltOnSecondDelivery(t *testing.T) {
	r := newSoftwareRun(t, nil)
	runToApproved(t, r)
	_ = r.RequestDeliver("first")
	_ = r.MarkDelivered("", t0)
	first := len(r.Dossier.Items)
	if err := r.Reopen(); err != nil || r.Dossier == nil {
		t.Fatalf("reopen %v dossier kept %v", err, r.Dossier != nil)
	}
	_ = r.Wake()
	bug := mk(t, r, "BUG", "", "")
	work(t, r, "dev", []string{bug}, done)
	rev := mk(t, r, "REV", "", bug)
	work(t, r, "qa", []string{rev}, Report{Status: ReportDone, Summary: "ok", Verdict: VerdictApproved})
	if err := r.RequestDeliver("second"); err != nil {
		t.Fatal(err)
	}
	if err := r.MarkDelivered("", t0); err != nil {
		t.Fatal(err)
	}
	if r.Dossier.Delivery != 2 || len(r.Dossier.Items) != first+2 || r.Dossier.Summary != "second" {
		t.Fatalf("second dossier %+v", r.Dossier)
	}
}

func TestDossierMarkdown(t *testing.T) {
	r, _ := dossierRun(t)
	_ = r.MarkDelivered("", t0.Add(2*time.Hour))
	md := DossierMarkdown(r.Dossier)
	for _, want := range []string{"## Delivery dossier", "lead time 2h 0m", "### What was done", "(Developer, 1 review loops)", "### Reviews", "approved", "### Approvals", "G-1 Requirements: approved", "### Team", "- Orchestrator: 4 turns, 55 tokens"} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown lacks %q:\n%s", want, md)
		}
	}
	r2 := newSoftwareRun(t, nil)
	runToApproved(t, r2)
	_ = r2.RequestDeliver("x")
	_ = r2.MarkDelivered("", t0)
	if strings.Contains(DossierMarkdown(r2.Dossier), "### Approvals") {
		t.Fatal("approvals without gates")
	}
	if DossierMarkdown(nil) != "" {
		t.Fatal("nil dossier")
	}
}

func TestFormatLead(t *testing.T) {
	for s, want := range map[int64]string{0: "<1 min", 45: "<1 min", 600: "10 min", 3900: "1h 5m"} {
		if got := FormatLead(s); got != want {
			t.Fatalf("FormatLead(%d) = %q, want %q", s, got, want)
		}
	}
}

func TestDossierChatSummary(t *testing.T) {
	r, code := dossierRun(t)
	_ = r.MarkDelivered("", t0.Add(10*time.Minute))
	md := DossierChatSummary(r.Dossier, true)
	for _, want := range []string{"**Delivery Dossier** · Delivered in the sandbox", "| Lead time | Tokens in / out | Items done | Risk |", "| 10 min |",
		"**What was done**", "| " + code + " |", "Developer", "approved", "1 review loop", "**Approvals:** G-1 Requirements approved", "](" + DossierChatLink + ")"} {
		if !strings.Contains(md, want) && !strings.Contains(md, strings.TrimPrefix(want, "| ")) {
			t.Fatalf("summary lacks %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "Coupon field implemented.") {
		t.Fatal("the chat summary carries the item reports")
	}
	r.Dossier.Items = append(r.Dossier.Items, make([]DossierItem, 20)...)
	if !strings.Contains(DossierChatSummary(r.Dossier, true), "more items.") {
		t.Fatal("long lists are not cut")
	}
	pr := &Dossier{Outcome: DossierPullRequest, PRURL: "https://x/pull/1", Items: []DossierItem{{ID: "A-1", Title: "a | b"}}}
	if s := DossierChatSummary(pr, false); !strings.Contains(s, "[pull request](https://x/pull/1)") || !strings.Contains(s, `a \| b`) {
		t.Fatalf("pr summary %s", s)
	}
	if DossierChatSummary(nil, true) != "" {
		t.Fatal("nil")
	}
}

func TestDossierMarkdownEscapesAgentText(t *testing.T) {
	d := &Dossier{Items: []DossierItem{{ID: "CODE-1", KindLabel: "Code", Title: "# <details>[x](http://e) | *b*", Summary: "line1\n## h"}},
		Gates: []DossierGate{{ID: "G-1", KindLabel: "Req", Status: GateChangesRequested, Feedback: "<script>"}}}
	md := DossierMarkdown(d)
	for _, bad := range []string{"<details>", "<script>", "[x](http", "\n## h", "| *b*"} {
		if strings.Contains(md, bad) {
			t.Fatalf("unescaped %q in:\n%s", bad, md)
		}
	}
}

func TestDossierMarkdownLimit(t *testing.T) {
	long := strings.Repeat("é", 300)
	d := &Dossier{}
	for i := 0; i < 100; i++ {
		d.Items = append(d.Items, DossierItem{ID: fmt.Sprintf("CODE-%d", i), KindLabel: "Code", Title: long, Summary: long})
	}
	full := DossierMarkdown(d)
	for _, max := range []int{len(full), 40000, 5000, 400} {
		s := DossierMarkdownLimit(d, max)
		if len(s) > max || s == "" {
			t.Fatalf("max %d: got %d bytes", max, len(s))
		}
		if max < len(full) && !strings.Contains(s, "Process tab") {
			t.Fatalf("max %d: no pointer to the full dossier", max)
		}
	}
	if s := DossierMarkdownLimit(d, len(full)); s != full {
		t.Fatal("a body that fits is changed")
	}
	if DossierMarkdownLimit(d, 10) != "" {
		t.Fatal("too small a budget should give nothing")
	}
}

func TestDossierEmptyFeatureDir(t *testing.T) {
	r := newSoftwareRun(t, nil)
	runToApproved(t, r)
	r.FeatureDir = ""
	r.Items[0].Docs = []string{"requirements.md"}
	for _, p := range BuildDossier(r, t0).Documents {
		if strings.HasPrefix(p, "/") {
			t.Fatalf("absolute document path %q", p)
		}
	}
}

func TestLegacyDeliveredRunCountsOneDelivery(t *testing.T) {
	r := newSoftwareRun(t, nil)
	r.Delivered = true
	raw, _ := json.Marshal(r)
	got, err := DecodeRun(raw)
	if err != nil || got.Deliveries != 1 {
		t.Fatalf("deliveries %d %v", got.Deliveries, err)
	}
}

func TestConversationDroppedAfterFirstOrchestratorTurn(t *testing.T) {
	r := newSoftwareRun(t, nil)
	r.Conversation, r.FromConversation = "**User:** hi", true
	r.BeginOrchTurn(nil, 0, 0)
	// A turn cut off by a restart is repeated with the conversation.
	r.Recover(t0)
	if r.Conversation == "" {
		t.Fatal("conversation dropped by a cut-off turn")
	}
	r.BeginOrchTurn(nil, 0, 0)
	r.EndOrchTurn()
	if r.Conversation != "" || !r.FromConversation {
		t.Fatalf("conversation %q from %v", r.Conversation, r.FromConversation)
	}
}
