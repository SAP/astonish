package process

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestEnsureWorkCreatesAndTitles(t *testing.T) {
	r := workRun(t)
	t0 := time.Now()
	w, err := r.EnsureWork("Market Report", "", t0)
	if err != nil || w.ID != "market-report" || w.Title != "Market report" {
		t.Fatalf("default title: %+v %v", w, err)
	}
	// A title given later replaces only the default title.
	w, _ = r.EnsureWork("market-report", "Q3 market report", t0.Add(time.Second))
	if w.Title != "Q3 market report" || !w.UpdatedAt.After(t0) {
		t.Fatalf("titled: %+v", w)
	}
	w, _ = r.EnsureWork("market-report", "Something else", t0.Add(2*time.Second))
	if w.Title != "Q3 market report" {
		t.Fatalf("an explicit title was renamed: %+v", w)
	}
	if len(r.Works) != 1 {
		t.Fatalf("works %+v", r.Works)
	}
	if _, err := r.EnsureWork("", "x", t0); err == nil {
		t.Fatal("empty work accepted")
	}
	if _, err := r.EnsureWork("a/b", "x", t0); err == nil {
		t.Fatal("bad slug accepted")
	}
}

func twoWorks(t *testing.T) (*Run, string, string) {
	t.Helper()
	r := workRun(t)
	a := workItem(t, r, "plan lisbon", "lisbon")
	b := workItem(t, r, "plan porto", "porto")
	now := time.Now()
	if _, err := r.EnsureWork("lisbon", "Lisbon trip", now); err != nil {
		t.Fatal(err)
	}
	if _, err := r.EnsureWork("porto", "Porto trip", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	return r, a, b
}

// finish runs a handoff of ids to done with the given report.
func finish(t *testing.T, r *Run, ids []string, rep Report) *Handoff {
	t.Helper()
	h, err := r.Assign("generalist", ids, "go", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.StartHandoff(h.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ApplyReport(h.ID, rep, time.Now()); err != nil {
		t.Fatal(err)
	}
	return r.Handoff(h.ID)
}

func TestWorkSummariesOrderAndStatus(t *testing.T) {
	r, a, _ := twoWorks(t)
	finish(t, r, []string{a}, Report{Status: ReportDone, Summary: "ok"})
	// lisbon is done; porto (open) comes first although lisbon was updated later.
	r.Work("lisbon").UpdatedAt = time.Now().Add(time.Hour)
	r.Role("generalist").SetSession("lisbon", "s-l")
	got := r.WorkSummaries()
	if len(got) != 2 || got[0].ID != "porto" || got[0].Status != WorkActive || got[1].Status != WorkDone {
		t.Fatalf("order/status %+v", got)
	}
	if got[1].Done != 1 || got[1].Total != 1 || got[1].Open != 0 || !reflect.DeepEqual(got[1].Roles, []RoleID{"generalist"}) {
		t.Fatalf("lisbon summary %+v", got[1])
	}
	if got[0].Open != 1 || got[0].Total != 1 || len(got[0].Roles) != 0 {
		t.Fatalf("porto summary %+v", got[0])
	}
}

func TestDeleteWorkRemovesOnlyThatWork(t *testing.T) {
	r, a, b := twoWorks(t)
	finish(t, r, []string{a}, Report{Status: ReportDone, Summary: "ok", Artifacts: []ArtifactRef{{Name: "lisbon/Plan.md"}}})
	rs := r.Role("generalist")
	rs.SetSession("lisbon", "s-l")
	rs.SetSession("porto", "s-p")
	rs.Work = "lisbon"
	rem, err := r.DeleteWork("lisbon", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if rem.Work.Title != "Lisbon trip" || !reflect.DeepEqual(rem.Items, []string{a}) || !reflect.DeepEqual(rem.Sessions, []string{"s-l"}) ||
		!reflect.DeepEqual(rem.Files, []string{"lisbon/Plan.md"}) {
		t.Fatalf("removal %+v", rem)
	}
	if r.Item(a) != nil || r.Item(b) == nil {
		t.Fatal("items not removed precisely")
	}
	for _, h := range r.Handoffs {
		if h.Work == "lisbon" {
			t.Fatalf("handoff kept: %+v", h)
		}
	}
	if rs.SessionFor("lisbon") != "" || rs.SessionFor("porto") != "s-p" || rs.Work != "" {
		t.Fatalf("role state %+v", rs)
	}
	if r.Work("lisbon") != nil || r.Work("porto") == nil {
		t.Fatalf("works %+v", r.Works)
	}
	// Backfill must not resurrect the deleted work.
	r.normalize()
	if r.Work("lisbon") != nil {
		t.Fatal("deleted work came back")
	}
}

func TestDeleteWorkRefusesBusy(t *testing.T) {
	r, a, _ := twoWorks(t)
	h, err := r.Assign("generalist", []string{a}, "go", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.DeleteWork("lisbon", time.Now()); !errors.Is(err, ErrWorkBusy) {
		t.Fatalf("pending: %v", err)
	}
	if err := r.StartHandoff(h.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.DeleteWork("lisbon", time.Now()); !errors.Is(err, ErrWorkBusy) {
		t.Fatalf("running: %v", err)
	}
	if r.Item(a) == nil || r.Work("lisbon") == nil {
		t.Fatal("a refused delete changed the run")
	}
	// The other work can still be deleted.
	if _, err := r.DeleteWork("porto", time.Now()); err != nil {
		t.Fatalf("other work: %v", err)
	}
}

func TestDeleteWorkUnknown(t *testing.T) {
	r, _, _ := twoWorks(t)
	for _, w := range []string{"nope", "", "a/b"} {
		if _, err := r.DeleteWork(w, time.Now()); !errors.Is(err, ErrUnknownWork) {
			t.Fatalf("%q: %v", w, err)
		}
	}
}

func TestDeleteWorkFilesExcludeShared(t *testing.T) {
	r, a, b := twoWorks(t)
	finish(t, r, []string{a}, Report{Status: ReportDone, Summary: "ok", Docs: []string{"shared/notes.md", "lisbon/qc.md"}})
	finish(t, r, []string{b}, Report{Status: ReportDone, Summary: "ok", Artifacts: []ArtifactRef{{Name: "shared/notes.md"}}})
	rem, err := r.DeleteWork("lisbon", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rem.Files, []string{"lisbon/qc.md"}) {
		t.Fatalf("files %v", rem.Files)
	}
}

// A file under the deleted work's folder that another work still reports is
// listed in Keep, so the folder removal leaves it in place.
func TestDeleteWorkKeepsSharedFilesInItsFolder(t *testing.T) {
	r, a, b := twoWorks(t)
	finish(t, r, []string{a}, Report{Status: ReportDone, Summary: "ok", Artifacts: []ArtifactRef{{Name: "lisbon/Plan.md"}, {Name: "lisbon/map.png"}}})
	finish(t, r, []string{b}, Report{Status: ReportDone, Summary: "ok", Artifacts: []ArtifactRef{{Name: "lisbon/map.png"}}})
	rem, err := r.DeleteWork("lisbon", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rem.Keep, []string{"lisbon/map.png"}) || !reflect.DeepEqual(rem.Files, []string{"lisbon/Plan.md"}) {
		t.Fatalf("keep %v files %v", rem.Keep, rem.Files)
	}
	if len(r.WorkCleanups) != 1 || !reflect.DeepEqual(r.WorkCleanups[0].Keep, rem.Keep) {
		t.Fatalf("cleanup %+v", r.WorkCleanups)
	}
}

// A deleted work's id stays reserved until its files are removed.
func TestDeletedWorkReservedUntilCleanup(t *testing.T) {
	r, _, _ := twoWorks(t)
	if _, err := r.DeleteWork("lisbon", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.EnsureWork("lisbon", "", time.Now()); !errors.Is(err, ErrWorkDeleting) {
		t.Fatalf("reuse before cleanup: %v", err)
	}
	if !r.FinishWorkCleanup("lisbon") || r.WorkCleanups != nil {
		t.Fatalf("finish: %+v", r.WorkCleanups)
	}
	if _, err := r.EnsureWork("lisbon", "", time.Now()); err != nil {
		t.Fatalf("reuse after cleanup: %v", err)
	}
}

// A kept task whose parent was in the deleted work loses the parent.
func TestDeleteWorkClearsDanglingParents(t *testing.T) {
	r, a, _ := twoWorks(t)
	child, err := r.CreateItem("TASK", "child", "", "generalist", a, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	child.Work = "porto" // a cross-work parent from an older run
	if _, err := r.DeleteWork("lisbon", time.Now()); err != nil {
		t.Fatal(err)
	}
	if it := r.Item(child.ID); it == nil || it.Parent != "" {
		t.Fatalf("child %+v", it)
	}
}

// A work known only through a handoff or a role session can be deleted.
func TestDeleteWorkKnownOnlyByHandoffOrSession(t *testing.T) {
	r := workRun(t)
	r.Role("generalist").SetSession("ghost", "s-ghost")
	rem, err := r.DeleteWork("ghost", time.Now())
	if err != nil || !reflect.DeepEqual(rem.Sessions, []string{"s-ghost"}) {
		t.Fatalf("rem %+v err %v", rem, err)
	}
}

func TestNormalizeBackfillsWorks(t *testing.T) {
	r := workRun(t)
	workItem(t, r, "one", "trip")
	workItem(t, r, "two", "trip")
	r.Works = nil
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeRun(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Works) != 1 || got.Works[0].ID != "trip" || got.Works[0].Title != "Trip" || got.Works[0].CreatedAt.IsZero() {
		t.Fatalf("backfilled %+v", got.Works)
	}
}
