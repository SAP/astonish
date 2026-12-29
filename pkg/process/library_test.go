package process

import (
	"context"
	"errors"
	"testing"
)

func TestForkPack(t *testing.T) {
	src, err := Builtin(DefaultPackID)
	if err != nil {
		t.Fatal(err)
	}
	p, err := ForkPack(src, "software-dev-copy", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if p.ID != "software-dev-copy" || p.Version != "1.0.0" || p.Name != src.Name+" (copy)" {
		t.Fatalf("fork: %s %s %q", p.ID, p.Version, p.Name)
	}
	if p.Library == nil || p.Library.ForkedFrom != src.ID+"@"+src.Version {
		t.Fatalf("library: %+v", p.Library)
	}
	if len(p.Roles) != len(src.Roles) || p.Roles[0].ID != src.Roles[0].ID {
		t.Fatalf("roles differ")
	}
	if src.Library != nil || src.ID != DefaultPackID {
		t.Fatal("source changed by fork")
	}
	if _, err := ForkPack(src, "Bad Id!", "", ""); err == nil {
		t.Fatal("bad id accepted")
	}
}

func TestBumpVersion(t *testing.T) {
	for in, want := range map[string]string{"1.0.0": "1.0.1", "2.3.9": "2.3.10", "2.3": "2.3.1", "x": "x.1", "": "1.0.0"} {
		if got := BumpVersion(in); got != want {
			t.Errorf("BumpVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestContentDigestIgnoresVersionAndLibrary(t *testing.T) {
	src, _ := Builtin(DefaultPackID)
	a := src.Clone()
	b := src.Clone()
	b.Version = "9.9.9"
	b.Library = &LibraryInfo{CreatedBy: "u", UpdatedBy: "v"}
	if ContentDigest(a) != ContentDigest(b) {
		t.Fatal("version/library changed content digest")
	}
	if a.Digest() == b.Digest() {
		t.Fatal("full digest should differ")
	}
	b.Roles[0].Name = "Product Lead"
	if ContentDigest(a) == ContentDigest(b) {
		t.Fatal("role change not in content digest")
	}
}

func TestLibraryRoundTrip(t *testing.T) {
	src, _ := Builtin(DefaultPackID)
	p, _ := ForkPack(src, "copy", "Copy", "d")
	p.Library.CreatedBy = "alice"
	p.Library.UpdatedBy = "bob"
	data, err := PackYAML(p)
	if err != nil {
		t.Fatal(err)
	}
	q, err := ParsePack(data)
	if err != nil {
		t.Fatal(err)
	}
	if q.Library == nil || *q.Library != *p.Library {
		t.Fatalf("library lost: %+v", q.Library)
	}
	c := q.Clone()
	c.Library.CreatedBy = "x"
	if q.Library.CreatedBy != "alice" {
		t.Fatal("clone shares library")
	}
	long := q.Clone()
	long.Library.ForkedFrom = string(make([]byte, 121))
	if err := long.Validate(); err == nil {
		t.Fatal("long forked_from accepted")
	}
}

func TestMemPackStoreDeletePack(t *testing.T) {
	ctx := context.Background()
	m := NewMemPackStore()
	src, _ := Builtin(DefaultPackID)
	p, _ := ForkPack(src, "copy", "", "")
	if err := SavePack(ctx, m, "code:library", p, ""); err != nil {
		t.Fatal(err)
	}
	data, _ := m.GetPack(ctx, "code:library", "copy")
	d := StoredDigest(data)
	var del PackDeleter = m
	if err := del.DeletePack(ctx, "code:library", "copy", "stale"); !errors.Is(err, ErrPackConflict) {
		t.Fatalf("stale: %v", err)
	}
	if err := del.DeletePack(ctx, "code:library", "copy", d); err != nil {
		t.Fatal(err)
	}
	if err := del.DeletePack(ctx, "code:library", "copy", d); !errors.Is(err, ErrUnknownPack) {
		t.Fatalf("second delete: %v", err)
	}
}
