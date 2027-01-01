package session

import (
	"context"
	"testing"

	adksession "google.golang.org/adk/session"
)

func TestSessionModelPinSetGetClear(t *testing.T) {
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	resp, err := store.Create(context.Background(), &adksession.CreateRequest{AppName: "a", UserID: "u"})
	if err != nil {
		t.Fatal(err)
	}
	id := resp.Session.ID()

	pins, err := store.SessionModelPins(id)
	if err != nil || pins != nil {
		t.Fatalf("legacy session: pins=%v err=%v", pins, err)
	}
	if err := store.SetSessionModelPin(id, "normal", ModelPin{Provider: "p", Model: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSessionModelPin(id, "plan", ModelPin{Provider: "p", Model: "c"}); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewFileStore(store.baseDir)
	if err != nil {
		t.Fatal(err)
	}
	pins, _ = reopened.SessionModelPins(id)
	if pins["normal"].Model != "a" || pins["plan"].Model != "c" {
		t.Fatalf("pins after reopen: %v", pins)
	}
	if err := reopened.SetSessionModelPin(id, "plan", ModelPin{}); err != nil {
		t.Fatal(err)
	}
	pins, _ = reopened.SessionModelPins(id)
	if _, ok := pins["plan"]; ok || pins["normal"].Model != "a" {
		t.Fatalf("clear plan: %v", pins)
	}
}
