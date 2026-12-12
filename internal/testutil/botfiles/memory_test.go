package botfiles_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/internal/testutil/botfiles"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
)

func grant(h *botfiles.Harness) sandbox.FileServiceGrant {
	return sandbox.FileServiceGrant{Protocol: sandbox.FileServiceProtocol, Audience: h.Audience, Binding: store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "private-content", StorageInstanceID: h.Instance, OrgID: "org", ResourceScope: store.FileResourceUser, OwnerID: uuid.NewString(), ResourceID: uuid.NewString(), Generation: uuid.NewString()}, Namespace: sandbox.FileServiceSessions, Domain: sandbox.FileServiceContent, ExpiresAt: time.Now().Add(time.Minute).Unix()}
}
func signed(t *testing.T, h *botfiles.Harness, g sandbox.FileServiceGrant, q map[string]any) (string, []byte) {
	t.Helper()
	raw, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	g.Operation = q["op"].(string)
	g.OperationID = uuid.NewString()
	g.RequestDigest = sandbox.FileServiceRequestDigest(raw)
	token, err := h.Sign(g)
	if err != nil {
		t.Fatal(err)
	}
	return token, raw
}
func run(t *testing.T, h *botfiles.Harness, g sandbox.FileServiceGrant, q map[string]any, body io.Reader, barrier sandbox.BotHomeWorkspaceCommitBarrier) ([]byte, error) {
	t.Helper()
	token, raw := signed(t, h, g, q)
	var out bytes.Buffer
	_, err := h.Client.Do(t.Context(), token, raw, body, &out, barrier)
	return out.Bytes(), err
}
func ensure(t *testing.T, h *botfiles.Harness, g sandbox.FileServiceGrant) {
	t.Helper()
	if _, err := run(t, h, g, map[string]any{"op": "ensure"}, nil, nil); err != nil {
		t.Fatal(err)
	}
}
func publish(t *testing.T, h *botfiles.Harness, g sandbox.FileServiceGrant, data []byte) store.BotFileEntry {
	t.Helper()
	ensure(t, h, g)
	b, err := run(t, h, g, map[string]any{"op": "put", "kind": "document", "revision": 1, "size": len(data)}, bytes.NewReader(data), func(f func() error) error { return f() })
	if err != nil {
		t.Fatal(err)
	}
	var entry store.BotFileEntry
	if err = sandbox.DecodeBotHomeFileLine(b, &entry); err != nil {
		t.Fatal(err)
	}
	if entry.SizeBytes != int64(len(data)) || entry.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) {
		t.Fatal("incorrect metadata", entry)
	}
	return entry
}
func openQuery(e store.BotFileEntry) map[string]any {
	return map[string]any{"op": "open", "path": e.Path, "private": true, "size": e.SizeBytes, "sha256": e.SHA256}
}

func TestMemoryGCRequiresAuthorityAndRetainsYoungBytes(t *testing.T) {
	h := botfiles.NewMemory(t, nil)
	g := grant(h)
	e := publish(t, h, g, []byte("young bytes"))
	q := map[string]any{"op": "gc_content", "private": true, "cutoff": time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339Nano), "referenced": []string{e.Path}}
	out, err := run(t, h, g, q, nil, func(f func() error) error { return f() })
	if err != nil {
		t.Fatal(err)
	}
	var report sandbox.BotHomeContentGCReport
	if err := sandbox.DecodeBotHomeFileLine(out, &report); err != nil || report.Referenced != 1 || report.Removed != 0 {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	q["referenced"] = []string{}
	out, err = run(t, h, g, q, nil, func(f func() error) error { return f() })
	if err != nil {
		t.Fatal(err)
	}
	if err := sandbox.DecodeBotHomeFileLine(out, &report); err != nil || report.Young != 1 || report.Removed != 0 {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	denied := errors.New("denied commit")
	if _, err := run(t, h, g, q, nil, func(func() error) error { return denied }); !errors.Is(err, denied) {
		t.Fatalf("denial=%v", err)
	}
	for _, bad := range []map[string]any{
		{"op": "gc_content", "private": false, "cutoff": q["cutoff"]},
		{"op": "gc_content", "private": true, "cutoff": "invalid"},
		{"op": "gc_content", "private": true, "cutoff": q["cutoff"], "referenced": []string{"../private"}},
	} {
		if _, err := run(t, h, g, bad, nil, func(f func() error) error { return f() }); err == nil {
			t.Fatal("accepted invalid GC")
		}
	}
	if _, err := run(t, h, g, openQuery(e), nil, nil); err != nil {
		t.Fatalf("GC changed retained bytes: %v", err)
	}
}

func TestMemoryScopesRangesRestartAndMissing(t *testing.T) {
	state := botfiles.NewMemoryState()
	h := botfiles.NewMemory(t, state)
	g := grant(h)
	data := bytes.Repeat([]byte("retained\x00"), 20000)
	entry := publish(t, h, g, data)
	// Restart only transport; the test-owned state persists and client is replaced.
	h = botfiles.NewMemory(t, state)
	q := openQuery(entry)
	q["offset"], q["length"] = 11, 200
	out, err := run(t, h, g, q, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, body, ok := bytes.Cut(out, []byte{'\n'})
	if !ok || !bytes.Equal(body, data[11:211]) {
		t.Fatal("range changed")
	}
	for _, change := range []string{"org", "owner", "scope", "resource", "generation", "namespace"} {
		t.Run(change, func(t *testing.T) {
			foreign := g
			switch change {
			case "org":
				foreign.Binding.OrgID = "foreign"
			case "owner":
				foreign.Binding.OwnerID = uuid.NewString()
			case "scope":
				foreign.Binding.ResourceScope = store.FileResourceTeam
			case "resource":
				foreign.Binding.ResourceID = uuid.NewString()
			case "generation":
				foreign.Binding.Generation = uuid.NewString()
			case "namespace":
				foreign.Namespace = sandbox.FileServiceIntake
			}
			ensure(t, h, foreign)
			if _, err := run(t, h, foreign, openQuery(entry), nil, nil); !errors.Is(err, store.ErrBotNotFound) {
				t.Fatalf("scope leaked: %v", err)
			}
		})
	}
	missing := entry
	missing.Path = "content-v1/document-1-" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = run(t, h, g, openQuery(missing), nil, nil); !errors.Is(err, store.ErrBotNotFound) {
		t.Fatal("missing", err)
	}
	q = openQuery(entry)
	q["sha256"] = strings.Repeat("0", 64)
	if _, err = run(t, h, g, q, nil, nil); !errors.Is(err, store.ErrBotConflict) {
		t.Fatal("digest", err)
	}
	q = openQuery(entry)
	q["offset"] = len(data) + 1
	if _, err = run(t, h, g, q, nil, nil); err == nil {
		t.Fatal("invalid range accepted")
	}
}

func TestMemoryBarrierAndReplayFailClosed(t *testing.T) {
	h := botfiles.NewMemory(t, nil)
	g := grant(h)
	original := publish(t, h, g, []byte("original"))
	for _, mode := range []string{"denied", "cancelled", "no-commit", "short"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			barrier := func(f func() error) error { return f() }
			size := 3
			switch mode {
			case "denied":
				barrier = func(func() error) error { return store.ErrBotForbidden }
			case "cancelled":
				barrier = func(f func() error) error { cancel(); return f() }
			case "no-commit":
				barrier = func(func() error) error { return nil }
			case "short":
				size = 4
			}
			// Short upload is sent with EOF, otherwise a deliberate incomplete body
			// would wait for this fixture's bounded read deadline.
			if mode == "short" {
				barrier = nil
			}
			token, raw := signed(t, h, g, map[string]any{"op": "put", "kind": "document", "revision": 1, "size": size})
			if _, err := h.Client.Do(ctx, token, raw, strings.NewReader("abc"), io.Discard, barrier); err == nil {
				t.Fatal("invalid barrier accepted")
			}
			if _, err := h.Client.Do(t.Context(), token, raw, strings.NewReader("abc"), io.Discard, func(f func() error) error { return f() }); !errors.Is(err, sandbox.ErrFileServiceReplay) {
				t.Fatal("replayed submission", err)
			}
		})
	}
	out, err := run(t, h, g, openQuery(original), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := bytes.Cut(out, []byte{'\n'})
	if string(body) != "original" {
		t.Fatal("failed barrier altered bytes")
	}
	// A new operation is not authority to publish into an uninitialized generation.
	g.Binding.Generation = uuid.NewString()
	if _, err = run(t, h, g, map[string]any{"op": "put", "kind": "document", "revision": 1, "size": 3}, strings.NewReader("abc"), func(f func() error) error { return f() }); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatal("missing ensure", err)
	}
}

func TestMemoryAuthenticationAndEndpoint(t *testing.T) {
	h := botfiles.NewMemory(t, nil)
	g := grant(h)
	token, raw := signed(t, h, g, map[string]any{"op": "ensure"})
	for _, mode := range []string{"signature", "expiry", "audience", "storage", "binding", "domain", "digest", "op", "unsupported", "scope"} {
		t.Run(mode, func(t *testing.T) {
			tok, q := token, raw
			switch mode {
			case "signature":
				tok = token + "x"
			case "expiry":
				// Preserve original HMAC, alter expiry: even syntactically valid stale grants fail.
				a, b, _ := strings.Cut(token, ".")
				encoded, _ := base64.RawURLEncoding.DecodeString(a)
				var v sandbox.FileServiceGrant
				_ = json.Unmarshal(encoded, &v)
				v.ExpiresAt = time.Now().Add(-time.Minute).Unix()
				encoded, _ = json.Marshal(v)
				tok = base64.RawURLEncoding.EncodeToString(encoded) + "." + b
			case "audience":
				v := g
				v.Audience = "foreign"
				tok, q = signed(t, h, v, map[string]any{"op": "ensure"})
			case "storage":
				v := g
				v.Binding.StorageInstanceID = "foreign"
				tok, q = signed(t, h, v, map[string]any{"op": "ensure"})
			case "binding":
				tok, q = signed(t, h, g, map[string]any{"op": "ensure", "binding": "{}"})
			case "domain":
				v := g
				v.Domain = sandbox.FileServicePublic
				tok, q = signed(t, h, v, map[string]any{"op": "ensure"})
			case "digest":
				q = []byte(`{"op":"open"}`)
			case "op":
				v := g
				v.Operation = "open"
				v.OperationID = uuid.NewString()
				v.RequestDigest = sandbox.FileServiceRequestDigest(raw)
				var err error
				tok, err = h.Sign(v)
				if err != nil {
					t.Fatal(err)
				}
			case "unsupported":
				tok, q = signed(t, h, g, map[string]any{"op": "list"})
			case "scope":
				s := store.BotContentScope{OrgID: "org", TeamID: "team", OwnerID: g.Binding.OwnerID, BotID: uuid.MustParse(g.Binding.ResourceID)}
				b, _ := json.Marshal(s)
				tok, q = signed(t, h, g, map[string]any{"op": "ensure", "binding": string(b)})
			}
			if _, err := h.Client.Do(t.Context(), tok, q, nil, io.Discard, nil); !errors.Is(err, sandbox.ErrFileServiceDenied) {
				t.Fatal("invalid authority accepted", err)
			}
		})
	}
	for _, endpoint := range []struct{ method, path string }{{"GET", "/v1/operation"}, {"POST", "/other"}, {"POST", "/v1/operation?x=1"}} {
		req, _ := http.NewRequest(endpoint.method, h.Client.URL+endpoint.path, nil)
		resp, err := h.Client.HTTP.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Fatal("unsupported endpoint accepted", resp.StatusCode)
		}
	}
}

func TestMemoryInstalledRealBotCreation(t *testing.T) {
	dir := t.TempDir() // SQLite only; private content never uses a host directory.
	_, db, err := entstore.NewPlatformServices(t.Context(), entstore.Config{DSN: filepath.Join(dir, "platform.db"), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	org := &store.Organization{ID: uuid.NewString(), Slug: "fixture-org", Name: "Fixture", Status: "active"}
	if err = db.Organizations().Create(t.Context(), org); err != nil {
		t.Fatal(err)
	}
	if err = db.ProvisionOrg(t.Context(), org.ID, org.Slug); err != nil {
		t.Fatal(err)
	}
	ods, err := db.ForOrg(org.Slug)
	if err != nil {
		t.Fatal(err)
	}
	team := &store.Team{ID: uuid.NewString(), Slug: "fixture-team", Name: "Fixture", SchemaName: "team_fixture-team"}
	if err = ods.Teams().CreateTeam(t.Context(), team); err != nil {
		t.Fatal(err)
	}
	owner := uuid.New()
	if err = db.Users().Create(t.Context(), &store.User{ID: owner.String(), Email: "fixture@example.test", DisplayName: "Fixture", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err = db.Organizations().AddMember(t.Context(), owner.String(), org.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err = ods.Teams().AddMember(t.Context(), &store.TeamMembership{UserID: owner.String(), TeamID: team.ID, Role: "member"}); err != nil {
		t.Fatal(err)
	}
	ctx, err := execution.WithPrincipal(t.Context(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner.String(), OrgSlug: org.Slug, TeamSlug: team.Slug, Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}
	repo := ods.ForTeam(team.Slug).Bots()
	v := store.DefaultBotVersion()
	v.Charter = "Observe only"
	q := store.BotCreateRequest{Name: "Fixture", OwnerID: owner, Version: v, IdempotencyKey: "fixture-installed"}
	if _, err = repo.Create(ctx, q); !errors.Is(err, store.ErrBotUnsupported) {
		t.Fatalf("missing private service must fail: %v", err)
	}
	h := botfiles.NewMemory(t, nil)
	if err = h.Install(db); err != nil {
		t.Fatal(err)
	}
	if err = h.Install(db); !errors.Is(err, store.ErrBotConflict) {
		t.Fatal("runtime replaced", err)
	}
	created, err := repo.Create(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if created.Home.ID != uuid.Nil || created.Status != store.BotActive {
		t.Fatal("unexpected execution provisioning", created)
	}
	stored, err := repo.GetVersion(ctx, created.ID, created.Version)
	if err != nil || stored.Charter != v.Charter {
		t.Fatal("real codec roundtrip", stored, err)
	}
	scope := store.BotContentScope{OrgID: org.Slug, TeamID: team.Slug, OwnerID: owner.String(), BotID: created.ID}
	staging, err := db.BotContentStaging(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	defer staging.Close()
	ref, err := staging.Put(ctx, store.BotContentDocument, 1, 3, strings.NewReader("abc"), func(f func() error) error { return f() })
	if err != nil {
		t.Fatal(err)
	}
	stream, err := staging.Open(ctx, *ref, store.BotFileRange{Offset: 1, Length: 1})
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(stream)
	closeErr := stream.Close()
	if err != nil || closeErr != nil || string(data) != "b" {
		t.Fatal("staging range", string(data), err, closeErr)
	}
	if ref, err = staging.Put(ctx, store.BotContentDocument, 1, 3, strings.NewReader("bad"), func(func() error) error { return store.ErrBotForbidden }); err == nil || ref != nil {
		t.Fatal("denied SQL barrier selected bytes", ref, err)
	}
}

// Inventory and purge exercise only the controlled HTTP transport, not filesystem durability.
func TestMemoryInventoryAndPurgeIsolation(t *testing.T) {
	state := botfiles.NewMemoryState()
	h := botfiles.NewMemory(t, state)
	g := grant(h)
	first := publish(t, h, g, []byte("first"))
	secondGrant := g
	secondGrant.Binding.Generation = uuid.NewString()
	second := publish(t, h, secondGrant, []byte("second"))
	var siblings []sandbox.FileServiceGrant
	var entries []store.BotFileEntry
	for _, field := range []string{"org", "owner", "scope", "resource", "namespace"} {
		sibling := g
		switch field {
		case "org":
			sibling.Binding.OrgID = "other-org"
		case "owner":
			sibling.Binding.OwnerID = uuid.NewString()
		case "scope":
			sibling.Binding.ResourceScope = store.FileResourceTeam
		case "resource":
			sibling.Binding.ResourceID = uuid.NewString()
		case "namespace":
			sibling.Namespace = sandbox.FileServiceIntake
		}
		siblings = append(siblings, sibling)
		entries = append(entries, publish(t, h, sibling, []byte(field)))
	}
	control := g
	control.Binding.Generation = uuid.NewSHA1(uuid.NameSpaceOID, []byte("stage-inventory:"+g.Binding.ResourceID)).String()
	ensure(t, h, control)
	type generation struct {
		Generation string `json:"generation"`
		Uncertain  bool   `json:"uncertain"`
		Deleted    bool   `json:"deleted"`
	}
	inventory := func() map[string]generation {
		t.Helper()
		out, err := run(t, h, control, map[string]any{"op": "stage_inventory"}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(bytes.NewReader(out))
		result := make(map[string]generation)
		for decoder.More() {
			var item generation
			if err := decoder.Decode(&item); err != nil {
				t.Fatal(err)
			}
			if _, exists := result[item.Generation]; exists {
				t.Fatal("duplicate generation")
			}
			result[item.Generation] = item
		}
		return result
	}
	items := inventory()
	if len(items) != 2 || items[g.Binding.Generation].Generation == "" || items[secondGrant.Binding.Generation].Generation == "" {
		t.Fatalf("inventory leaked or omitted generations: %+v", items)
	}
	archive := g
	archive.Domain = sandbox.FileServiceArchive
	for _, mode := range []string{"denied", "cancelled", "no-commit"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			barrier := func(commit func() error) error {
				if mode == "cancelled" {
					cancel()
				}
				if mode == "no-commit" {
					return nil
				}
				return store.ErrBotForbidden
			}
			token, raw := signed(t, h, archive, map[string]any{"op": "purge"})
			if _, err := h.Client.Do(ctx, token, raw, nil, io.Discard, barrier); err == nil {
				t.Fatal("purge accepted without commit")
			}
			if _, err := h.Client.Do(t.Context(), token, raw, nil, io.Discard, func(f func() error) error { return f() }); !errors.Is(err, sandbox.ErrFileServiceReplay) {
				t.Fatal("purge replay", err)
			}
			if _, err := run(t, h, g, openQuery(first), nil, nil); err != nil {
				t.Fatal("denied purge removed content", err)
			}
		})
	}
	token, raw := signed(t, h, archive, map[string]any{"op": "purge"})
	called := false
	receipt, err := h.Client.Do(t.Context(), token, raw, nil, io.Discard, func(commit func() error) error {
		called = true
		if _, err := run(t, h, g, openQuery(first), nil, nil); err != nil {
			t.Fatal("content removed before commit", err)
		}
		return commit()
	})
	if err != nil || !called || receipt.State != sandbox.FileServiceDurable {
		t.Fatalf("purge terminal/barrier: %+v %v", receipt, err)
	}
	if _, err := run(t, h, g, openQuery(first), nil, nil); !errors.Is(err, store.ErrBotNotFound) {
		t.Fatal("purged object", err)
	}
	// New exact purge is idempotent and preserves the tombstone across transport restart.
	if _, err := run(t, h, archive, map[string]any{"op": "purge"}, nil, func(f func() error) error { return f() }); err != nil {
		t.Fatal("purge retry", err)
	}
	h = botfiles.NewMemory(t, state)
	items = inventory()
	if len(items) != 2 || !items[g.Binding.Generation].Deleted || items[g.Binding.Generation].Uncertain || items[secondGrant.Binding.Generation].Deleted {
		t.Fatalf("lost tombstone: %+v", items)
	}
	if _, err := run(t, h, secondGrant, openQuery(second), nil, nil); err != nil {
		t.Fatal("sibling generation removed", err)
	}
	for i, sibling := range siblings {
		out, err := run(t, h, sibling, openQuery(entries[i]), nil, nil)
		_, body, _ := bytes.Cut(out, []byte{'\n'})
		if err != nil || len(body) == 0 {
			t.Fatalf("sibling removed: %d %v", i, err)
		}
	}
}

func TestMemoryCleanupOperationDomainDenial(t *testing.T) {
	h := botfiles.NewMemory(t, nil)
	g := grant(h)
	entry := publish(t, h, g, []byte("protected"))
	for _, mode := range []string{"content-purge", "archive-inventory", "archive-open", "intake-inventory", "templates-inventory"} {
		t.Run(mode, func(t *testing.T) {
			foreign := g
			q := map[string]any{"op": "stage_inventory"}
			switch mode {
			case "content-purge":
				q["op"] = "purge"
			case "archive-inventory":
				foreign.Domain = sandbox.FileServiceArchive
			case "archive-open":
				foreign.Domain = sandbox.FileServiceArchive
				q = openQuery(entry)
			case "intake-inventory":
				foreign.Namespace = sandbox.FileServiceIntake
			case "templates-inventory":
				foreign.Namespace = sandbox.FileServiceTemplates
			}
			if _, err := run(t, h, foreign, q, nil, nil); err == nil {
				t.Fatal("wrong domain/namespace accepted")
			}
		})
	}
	if _, err := run(t, h, g, openQuery(entry), nil, nil); err != nil {
		t.Fatal("denial changed content", err)
	}
}
