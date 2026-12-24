package process

import (
	"context"
	"errors"
	"testing"
)

func TestStoreSourceShadowsBuiltinAndCAS(t *testing.T) {
	ctx := context.Background()
	store := NewMemPackStore()
	custom, err := Builtin(DefaultPackID)
	if err != nil {
		t.Fatal(err)
	}
	custom.Name = "Our software team"
	if err := SavePack(ctx, store, "u1", custom, ""); err != nil {
		t.Fatal(err)
	}
	src := ChainSource{StoreSource{Store: store, ScopeKey: "u1"}, BuiltinSource{}}
	p, err := src.Pack(ctx, DefaultPackID)
	if err != nil || p.Name != "Our software team" {
		t.Fatalf("pack %+v err %v", p, err)
	}
	// Another scope sees the built-in pack.
	other, err := (ChainSource{StoreSource{Store: store, ScopeKey: "u2"}, BuiltinSource{}}).Pack(ctx, DefaultPackID)
	if err != nil || other.Name == "Our software team" {
		t.Fatalf("scope leak: %+v %v", other, err)
	}
	// Unknown in the store falls through to the built-ins.
	if a, err := src.Pack(ctx, "assistant"); err != nil || a.ID != "assistant" {
		t.Fatalf("assistant: %v", err)
	}
	if _, err := src.Pack(ctx, "nope"); !errors.Is(err, ErrUnknownPack) {
		t.Fatalf("err = %v", err)
	}
	infos, err := src.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, in := range infos {
		names[in.ID] = in.Name
	}
	if names[DefaultPackID] != "Our software team" || names["assistant"] == "" {
		t.Fatalf("list %v", names)
	}
	// CAS: create-only, wrong digest and right digest.
	if err := SavePack(ctx, store, "u1", custom, ""); !errors.Is(err, ErrPackConflict) {
		t.Fatalf("create twice: %v", err)
	}
	custom.Name = "Renamed"
	if err := SavePack(ctx, store, "u1", custom, "000000000000"); !errors.Is(err, ErrPackConflict) {
		t.Fatalf("wrong digest: %v", err)
	}
	if err := SavePack(ctx, store, "u1", custom, p.Digest()); err != nil {
		t.Fatalf("right digest: %v", err)
	}
	if p, _ := src.Pack(ctx, DefaultPackID); p.Name != "Renamed" {
		t.Fatalf("name %q", p.Name)
	}
	// Invalid YAML is rejected before it is stored.
	if err := store.PutPack(ctx, "u1", "bad", []byte("schema: 2\nid: bad\n"), ""); err == nil {
		t.Fatal("invalid pack stored")
	}
}
