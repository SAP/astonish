package entstore

import (
	"context"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/store"
)

func TestBotPolicyTeamMCPCacheTransaction(t *testing.T) {
	client := newTeamClient(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	outer := &teamMCPServerStore{client: client}
	tx, err := client.Tx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	inside := &teamMCPServerStore{client: tx.Client()}
	if err := inside.Save(ctx, &store.MCPServer{Name: "current-policy", Command: "test", CachedTools: []byte(`[{"name":"current_tool"}]`)}); err != nil {
		t.Fatal(err)
	}
	routed := botPolicyContext(ctx, teamBotDB{client: tx.Client(), policyOuter: client})
	row, err := outer.Get(routed, "current-policy")
	if err != nil || row == nil || string(row.CachedTools) != `[{"name":"current_tool"}]` {
		t.Fatalf("transaction-local MCP cache: %+v %v", row, err)
	}
	if err := inside.Delete(ctx, "current-policy"); err != nil {
		t.Fatal(err)
	}
	row, err = outer.Get(routed, "current-policy")
	if err != nil || row != nil {
		t.Fatalf("stale MCP cache: %+v %v", row, err)
	}
	foreign := &teamMCPServerStore{client: newTeamClient(t)}
	if err := foreign.Save(ctx, &store.MCPServer{Name: "current-policy", Command: "foreign"}); err != nil {
		t.Fatal(err)
	}
	row, err = foreign.Get(routed, "current-policy")
	if err != nil || row == nil || row.Command != "foreign" {
		t.Fatalf("MCP cache crossed clients: %+v %v", row, err)
	}
}
