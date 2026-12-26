package process

import (
	"testing"
	"time"
)

// TestReviewFindingsGetAnOwner reproduces the Bot failure "the report could
// not be applied: TASK items need an owner role": in the assistant pack the
// findings kind (TASK) needs an explicit owner, so a review's findings must
// go to the reviewed item's owner instead of failing the whole report.
func TestReviewFindingsGetAnOwner(t *testing.T) {
	p, err := Builtin("assistant")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	r := NewRun(p, "r1", "help", "request", nil, "f", now)
	work, err := r.CreateItem("TASK", "draft", "", "generalist", "", now)
	if err != nil {
		t.Fatal(err)
	}
	review, err := r.CreateItem("REVIEW", "check the draft", "", "generalist", work.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	h, err := r.Assign("generalist", []string{review.ID}, "review it", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.StartHandoff(h.ID, now); err != nil {
		t.Fatal(err)
	}
	created, err := r.ApplyReport(h.ID, Report{
		Status: ReportFindings, Summary: "two issues",
		Findings: []Finding{{Title: "opening does not prove the promise"}, {Title: "mechanism missing"}},
	}, now)
	if err != nil {
		t.Fatalf("review report rejected: %v", err)
	}
	if len(created) != 2 {
		t.Fatalf("created %d findings", len(created))
	}
	for _, f := range created {
		if f.Kind != "TASK" || f.Owner != "generalist" || f.Parent != work.ID {
			t.Fatalf("finding %+v", f)
		}
	}
}
