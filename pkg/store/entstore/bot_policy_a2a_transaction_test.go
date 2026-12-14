package entstore

import (
	"context"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/store"
)

func TestBotPolicyTeamA2ATransaction(t *testing.T) {
	client := newTeamClient(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	outer := &teamA2AAgentStore{client: client}
	tx, err := client.Tx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	inside := &teamA2AAgentStore{client: tx.Client()}
	if err := inside.Save(ctx, &store.A2AAgent{Name: "current-policy", URL: "https://current.invalid"}); err != nil {
		t.Fatal(err)
	}
	routed := botPolicyContext(ctx, teamBotDB{client: tx.Client(), policyOuter: client})
	rows, err := outer.List(routed)
	if err != nil || len(rows) != 1 || rows[0].Name != "current-policy" {
		t.Fatalf("transaction-local A2A policy: %+v %v", rows, err)
	}
	// A second read must observe changes in this transaction, not cached metadata.
	if err := inside.Delete(ctx, "current-policy"); err != nil {
		t.Fatal(err)
	}
	rows, err = outer.List(routed)
	if err != nil || len(rows) != 0 {
		t.Fatalf("stale A2A policy: %+v %v", rows, err)
	}
	foreign := &teamA2AAgentStore{client: newTeamClient(t)}
	if err := foreign.Save(ctx, &store.A2AAgent{Name: "foreign-policy", URL: "https://foreign.invalid"}); err != nil {
		t.Fatal(err)
	}
	rows, err = foreign.List(routed)
	if err != nil || len(rows) != 1 || rows[0].Name != "foreign-policy" {
		t.Fatalf("A2A policy crossed clients: %+v %v", rows, err)
	}
}
