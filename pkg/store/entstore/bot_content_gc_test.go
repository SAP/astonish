package entstore

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/SAP/astonish/pkg/backup"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestBotStagingGCCollectsOnlyOldOrphanDocuments(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, ctx, _, _, _, _ := botRunFixture(t, scope)
			draft, err := repo.Create(ctx, store.BotCreateRequest{Name: "GC", OwnerID: uuid.MustParse(repo.auth.userID), Version: permanentTestVersion(), IdempotencyKey: uuid.NewString()})
			if err != nil {
				t.Fatal(err)
			}
			disk := purgeTestDisk(t, repo, ctx, draft.ID)
			// Unknown layout in another Bot, tenant, template or intake namespace
			// must not be enumerated by this scoped preflight.
			for _, otherScope := range []store.BotContentScope{
				{OrgID: disk.scope.OrgID, TeamID: disk.scope.TeamID, OwnerID: disk.scope.OwnerID, BotID: uuid.New()},
				{OrgID: "other-org", TeamID: disk.scope.TeamID, OwnerID: disk.scope.OwnerID, BotID: draft.ID},
				{OrgID: disk.scope.OrgID, TeamID: disk.scope.TeamID},
				{OrgID: disk.scope.OrgID, TeamID: disk.scope.TeamID, OwnerID: disk.scope.OwnerID, IntakeID: uuid.New()},
			} {
				other := &botDiskContent{root: disk.root, scope: otherScope}
				otherRoot, err := other.scopeRoot(true)
				if err != nil {
					t.Fatal(err)
				}
				if err := otherRoot.Mkdir("foreign-unknown-layout", 0700); err != nil {
					t.Fatal(err)
				}
				_ = otherRoot.Close()
			}
			root, err := disk.scopeRoot(false)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			dir, err := root.Open(".")
			if err != nil {
				t.Fatal(err)
			}
			entries, err := dir.ReadDir(-1)
			_ = dir.Close()
			if err != nil {
				t.Fatal(err)
			}
			old := time.Now().Add(-72 * time.Hour)
			for _, entry := range entries {
				if err := root.Chtimes(entry.Name(), old, old); err != nil {
					t.Fatal(err)
				}
			}
			put := func(body string) *store.BotContentRef {
				ref, err := disk.Put(ctx, store.BotContentDocument, 1, int64(len(body)), strings.NewReader(body), func(commit func() error) error { return commit() })
				if err != nil {
					t.Fatal(err)
				}
				return ref
			}
			var orphan *store.BotContentRef
			rollback := errors.New("rollback after immutable publication")
			err = repo.db.Transaction(ctx, func(tx botDB) error {
				row, err := tx.GetBot(ctx, draft.ID)
				if err != nil {
					return err
				}
				if err := tx.AdvanceSequence(ctx, draft.ID, row.LastSequence); err != nil {
					return err
				}
				orphan = put("rolled-back revision")
				// The final immutable object is already published and Put's flock
				// released, but its selecting transaction has not yet committed.
				// Even beyond grace the root SQL fence must prevent reclamation.
				pendingName, _ := diskContentName(*orphan)
				if err := root.Chtimes(pendingName, old, old); err != nil {
					return err
				}
				blocked, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
				if _, err := repo.collectStagingOrphans(blocked, draft.ID, 24*time.Hour); err == nil {
					t.Fatal("collected during uncommitted SQL selection")
				}
				if _, err := root.Lstat(pendingName); err != nil {
					t.Fatal("lost uncommitted publication", err)
				}
				return rollback
			})
			if !errors.Is(err, rollback) {
				t.Fatalf("rollback: %v", err)
			}
			name, _ := diskContentName(*orphan)
			if err := root.Chtimes(name, old, old); err != nil {
				t.Fatal(err)
			}
			young := put("in-flight published object")
			temp := ".stage-" + uuid.NewString()
			f, err := root.OpenFile(temp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
			if err != nil {
				t.Fatal(err)
			}
			_ = f.Close()
			if err := root.Chtimes(temp, old, old); err != nil {
				t.Fatal(err)
			}
			before, err := repo.db.GetBot(ctx, draft.ID)
			if err != nil {
				t.Fatal(err)
			}
			report, err := repo.collectStagingOrphans(ctx, draft.ID, 24*time.Hour)
			if err != nil {
				t.Fatalf("collection: %v", err)
			}
			if report == nil || report.Referenced != len(entries) || report.OldUnclassified != 0 || report.Young != 1 || report.InFlight != 1 || report.Removed != 1 {
				t.Fatalf("report: %+v", report)
			}
			// Exercise a real Put paused just before atomic publication. This writer
			// is not under a root SQL fence: preflight must not mistake its temp for
			// garbage and must allow publication to complete after refusing GC.
			_, err = disk.Put(ctx, store.BotContentDocument, 1, 4, strings.NewReader("late"), func(commit func() error) error {
				// Simulate a stream/barrier stalled beyond grace, not merely a young
				// temporary. GC must fail busy without waiting for its SQL barrier.
				listing, err := root.Open(".")
				if err != nil {
					t.Fatal(err)
				}
				staged, err := listing.ReadDir(-1)
				_ = listing.Close()
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range staged {
					if strings.HasPrefix(entry.Name(), ".stage-") {
						if err := root.Chtimes(entry.Name(), old, old); err != nil {
							t.Fatal(err)
						}
					}
				}
				inFlight, err := repo.collectStagingOrphans(ctx, draft.ID, 24*time.Hour)
				if !errors.Is(err, store.ErrBotBusy) || inFlight != nil {
					t.Fatalf("paused publisher preflight: %+v %v", inFlight, err)
				}
				return commit()
			})
			if err != nil {
				t.Fatal("in-flight publication disrupted", err)
			}
			if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("orphan not removed: %v", err)
			}
			for _, ref := range []*store.BotContentRef{young} {
				stream, err := disk.Open(ctx, *ref, store.BotFileRange{})
				if err != nil {
					t.Fatal("lost object", err)
				}
				_ = stream.Close()
			}
			if _, err := root.Lstat(temp); err != nil {
				t.Fatal("lost in-flight temporary", err)
			}
			for _, entry := range entries {
				if _, err := root.Lstat(entry.Name()); err != nil {
					t.Fatal("lost referenced object", err)
				}
			}
			after, err := repo.db.GetBot(ctx, draft.ID)
			if err != nil {
				t.Fatal(err)
			}
			if before.Bot.Revision != after.Bot.Revision || before.LastSequence != after.LastSequence || before.Fence != after.Fence {
				t.Fatal("preflight changed coordination")
			}
			if _, err := repo.collectStagingOrphans(context.Background(), draft.ID, 24*time.Hour); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatalf("anonymous: %v", err)
			}
			if _, err := repo.collectStagingOrphans(ctx, draft.ID, 0); !errors.Is(err, store.ErrBotInvalid) {
				t.Fatalf("missing grace: %v", err)
			}
		})
	}
}

func TestBotStagingGCRejectsUnknownBeforeDeletion(t *testing.T) {
	repo, ctx, _, _, _, _ := botRunFixture(t, store.BotScopePersonal)
	draft, err := repo.Create(ctx, store.BotCreateRequest{Name: "GC", OwnerID: uuid.MustParse(repo.auth.userID), Version: permanentTestVersion(), IdempotencyKey: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	disk := purgeTestDisk(t, repo, ctx, draft.ID)
	root, err := disk.scopeRoot(false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	orphan, err := disk.Put(ctx, store.BotContentDocument, 1, 6, strings.NewReader("orphan"), func(commit func() error) error { return commit() })
	if err != nil {
		t.Fatal(err)
	}
	name, _ := diskContentName(*orphan)
	old := time.Now().Add(-72 * time.Hour)
	if err := root.Chtimes(name, old, old); err != nil {
		t.Fatal(err)
	}
	if err := root.Mkdir("unknown-layout", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.collectStagingOrphans(ctx, draft.ID, 24*time.Hour); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("unknown layout: %v", err)
	}
	if _, err := root.Lstat(name); err != nil {
		t.Fatal("orphan removed before complete layout validation", err)
	}
	if _, err := CollectBotStagingOrphans(ctx, nil, draft.ID, 24*time.Hour); !errors.Is(err, store.ErrBotUnsupported) {
		t.Fatalf("unsupported store: %v", err)
	}
}

// A rewrite is a full immutable snapshot, not a historical root.
func TestBotMemoryRewriteRollbackReclamationAcceptance(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			fixtureRepo, ctx, _, _, _, _ := botRunFixture(t, scope)
			b, err := fixtureRepo.Create(ctx, store.BotCreateRequest{Name: "Memory GC", OwnerID: uuid.MustParse(fixtureRepo.auth.userID), Version: permanentTestVersion(), IdempotencyKey: uuid.NewString()})
			if err != nil {
				t.Fatal(err)
			}
			bots, generic := concreteBotMemoryStores(fixtureRepo)
			var repo *botRepository
			var role atomic.Value
			role.Store("member")
			check := func(context.Context, string) (string, error) { return role.Load().(string), nil }
			switch s := bots.(type) {
			case *personalBotStore:
				s.auth.check = check
				repo = s.repository()
			case *teamBotStore:
				s.auth.check = check
				repo = s.repository()
			}
			svc, err := store.NewBotMemoryService(bots, generic, b.ID, scope)
			if err != nil {
				t.Fatal(err)
			}
			if err = svc.Add(ctx, store.MemoryEntry{SessionID: b.HomeSessionID.String(), Content: "original"}); err != nil {
				t.Fatal(err)
			}
			rows, err := svc.List(ctx, "", 10, 0)
			if err != nil || len(rows) != 1 {
				t.Fatalf("seed %v %v", rows, err)
			}
			previous := rows[0]
			for _, body := range []string{"rewrite one", "selected current"} {
				if err = svc.Update(ctx, previous.ID, body, ""); err != nil {
					t.Fatal(err)
				}
			}
			diskMemory, err := bots.(store.BotMemoryStoreProvider).BotMemoryStore(b.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err = bots.(store.BotMemoryMutationStore).MutateBotMemory(ctx, diskMemory, b.ID, store.BotMemoryMutation{Kind: store.BotMemoryUpdate, Previous: previous, Entry: store.MemoryEntry{Content: "stale", SessionID: previous.SessionID}}); !errors.Is(err, store.ErrBotConflict) {
				t.Fatalf("CAS %v", err)
			}
			disk := purgeTestDisk(t, repo, ctx, b.ID)
			root, err := disk.scopeRoot(false)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			old := time.Now().Add(-72 * time.Hour)
			age := func() {
				t.Helper()
				dir, e := root.Open(".")
				if e != nil {
					t.Fatal(e)
				}
				entries, e := dir.ReadDir(-1)
				_ = dir.Close()
				if e != nil {
					t.Fatal(e)
				}
				for _, entry := range entries {
					if e = root.Chtimes(entry.Name(), old, old); e != nil {
						t.Fatal(e)
					}
				}
			}
			rollback := errors.New("rollback")
			err = repo.db.Transaction(ctx, func(tx botDB) error {
				cat, e := readBotDiskMemory(ctx, tx, b.ID)
				if e != nil {
					return e
				}
				cat.Entries[0].Row.Snippet = "rolled back"
				if e = writeBotDiskMemory(ctx, tx, cat); e != nil {
					return e
				}
				age()
				blocked, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
				if _, e = CollectBotStagingOrphans(blocked, bots, b.ID, 24*time.Hour); e == nil {
					t.Fatal("GC crossed outer transaction fence")
				}
				return rollback
			})
			if !errors.Is(err, rollback) {
				t.Fatal(err)
			}
			var gcCodec botContentCodec
			switch d := repo.db.(type) {
			case personalBotDB:
				gcCodec = *d.content
			case teamBotDB:
				gcCodec = *d.content
			}
			gcBots, _ := concreteBotMemoryStores(repo)
			switch s := gcBots.(type) {
			case *personalBotStore:
				s.content = &gcCodec
			case *teamBotStore:
				s.content = &gcCodec
			}
			entered, release := make(chan struct{}), make(chan struct{})
			blockBotMemoryStaging(t, bots, entered, release)
			done := make(chan error, 1)
			go func() { done <- svc.Update(ctx, previous.ID, "revoked staged", "") }()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("staging not reached")
			}
			age()
			blocked, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			_, err = CollectBotStagingOrphans(blocked, gcBots, b.ID, 24*time.Hour)
			cancel()
			if err == nil {
				close(release)
				<-done
				t.Fatal("GC crossed pre-staging writer fence")
			}
			role.Store("viewer")
			close(release)
			if err = <-done; !errors.Is(err, store.ErrBotForbidden) {
				t.Fatalf("revocation %v", err)
			}
			role.Store("member")
			age()
			report, err := CollectBotStagingOrphans(ctx, gcBots, b.ID, 24*time.Hour)
			if err != nil || report.Removed < 3 {
				t.Fatalf("memory orphans not reclaimed: %+v %v", report, err)
			}
			reopened, err := store.NewBotMemoryService(bots, nil, b.ID, scope)
			if err != nil {
				t.Fatal(err)
			}
			got, err := reopened.Get(ctx, previous.ID)
			if err != nil || got.Snippet != "selected current" {
				t.Fatalf("reopen %+v %v", got, err)
			}
			row, err := repo.db.GetBot(ctx, b.ID)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(row.Metadata[botMemoryHeadKey])
			var selected store.BotContentRef
			if err = json.Unmarshal(raw, &selected); err != nil {
				t.Fatal(err)
			}
			roots := []botBackupObject{{Ref: selected, Codec: botBackupMemory}}
			archive := filepath.Join(t.TempDir(), "memory.tar")
			err = exportBotFileContent(ctx, archive, botFileBackupExportOptions{Scopes: []store.BotContentScope{disk.scope}, Compression: backup.CompressionNone, Fence: func(_ context.Context, f func() error) error { return f() }, Collect: func(_ context.Context, inv *botBackupInventory) error { return inv.add(roots[0]) }, Open: func(c context.Context, r store.BotContentRef) (*store.BotFileStream, error) {
				return disk.Open(c, r, store.BotFileRange{})
			}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = backup.Verify(archive); err != nil {
				t.Fatal(err)
			}
			target, err := newBotDiskContent(t.TempDir(), disk.scope)
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()
			mapping, err := restoreBotFileContent(ctx, archive, botFileBackupRestoreOptions{SpoolDirectory: t.TempDir(), Scopes: []store.BotContentScope{disk.scope}, ExpectedRoots: roots, Targets: map[store.BotContentScope]*botDiskContent{disk.scope: target}})
			if err != nil {
				t.Fatal(err)
			}
			stream, err := target.Open(ctx, mapping[selected], store.BotFileRange{})
			if err != nil {
				t.Fatal(err)
			}
			restored, err := io.ReadAll(stream)
			_ = stream.Close()
			if err != nil || !strings.Contains(string(restored), "selected current") {
				t.Fatalf("restore %s %v", restored, err)
			}
			// Invalid selected closure must stop the entire sweep before any removal.
			cat, err := readBotDiskMemory(ctx, repo.db, b.ID)
			if err != nil {
				t.Fatal(err)
			}
			cat.Entries = append(cat.Entries, cat.Entries[0])
			err = repo.db.Transaction(ctx, func(tx botDB) error { return writeBotDiskMemory(ctx, tx, cat) })
			if err != nil {
				t.Fatal(err)
			}
			age()
			selectedName, _ := diskContentName(selected)
			if _, err = CollectBotStagingOrphans(ctx, gcBots, b.ID, 24*time.Hour); err == nil {
				t.Fatal("accepted malformed catalogue closure")
			}
			if _, err = root.Lstat(selectedName); err != nil {
				t.Fatal("removed bytes before complete closure validation", err)
			}
		})
	}
}

// A retained Home accumulates one immutable memory snapshot per rewrite, and
// only the selected head stays reachable. The explicit maintenance sweep must
// reclaim superseded snapshots inside the selected Home under the same root SQL
// write fence, publication lock and verified typed closure that protect
// staged-v1 — while never touching the head, a young object, a concurrent
// writer's stage, or a kind it is not authorized to collect.
func TestBotMemorySelectedHomeReclamationAcceptance(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, ctx, b, exact, backend := selectionFixture(t, scope)
			if err := r.selectHomeConfiguration(ctx, exact, backend); err != nil {
				t.Fatal(err)
			}
			head := func() store.BotContentRef {
				t.Helper()
				row, err := r.db.GetBot(ctx, b.ID)
				if err != nil {
					t.Fatal(err)
				}
				raw, _ := json.Marshal(row.Metadata[botMemoryHeadKey])
				var ref store.BotContentRef
				if err := json.Unmarshal(raw, &ref); err != nil {
					t.Fatal(err)
				}
				return ref
			}
			rewrite := func(snippet string) string {
				t.Helper()
				err := r.db.Transaction(ctx, func(tx botDB) error {
					cat, err := readBotDiskMemory(ctx, tx, b.ID)
					if err != nil {
						return err
					}
					cat.Entries = []botDiskMemoryEntry{{Row: store.MemorySearchResult{ID: uuid.NewString(), Snippet: snippet, SessionID: uuid.NewString(), CreatedAt: time.Now().UTC().Format(time.RFC3339)}}}
					return writeBotDiskMemory(ctx, tx, cat)
				})
				if err != nil {
					t.Fatal(err)
				}
				ref := head()
				if !strings.HasPrefix(ref.Key, sandbox.BotHomeContentPrefix) {
					t.Fatalf("memory rewrite bypassed the selected Home: %q", ref.Key)
				}
				return ref.Key
			}
			superseded := rewrite("generation one")
			selected := rewrite("generation two")
			if superseded == selected {
				t.Fatal("rewrite reused the immutable object")
			}
			old := time.Now().Add(-72 * time.Hour)
			backend.times = map[string]time.Time{}
			backend.inFlight = map[string]bool{}
			young := contentHomeTestKey(store.BotContentMemory, 11)
			backend.objects[young] = []byte("young unreachable snapshot")
			stage := contentHomeTestKey(store.BotContentMemory, 12)
			backend.objects[stage] = []byte("concurrent writer stage")
			backend.inFlight[stage] = true
			artifact := contentHomeTestKey(store.BotContentArtifact, 1)
			backend.objects[artifact] = []byte("retained artifact")
			backend.times[young] = time.Now()
			for _, key := range []string{superseded, stage, artifact} {
				backend.times[key] = old
			}
			// The Home sweep runs inside the same root SQL write fence as the
			// staged sweep, so an uncommitted outer selection blocks it entirely.
			fenced := errors.New("fenced")
			fenceErr := r.db.Transaction(ctx, func(botDB) error {
				blocked, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
				if _, e := r.collectStagingOrphans(blocked, b.ID, 24*time.Hour); e == nil {
					t.Fatal("collected during uncommitted SQL selection")
				}
				if _, ok := backend.objects[superseded]; !ok {
					t.Fatal("removed Home bytes across the SQL fence")
				}
				return fenced
			})
			if !errors.Is(fenceErr, fenced) {
				t.Fatal(fenceErr)
			}
			backend.gcCalls, backend.gcCommits = 0, 0
			// An unrecognized layout anywhere in the namespace stops the whole
			// sweep before a single object is removed.
			foreign := sandbox.BotHomeContentPrefix + "foreign-layout"
			backend.objects[foreign] = []byte("unknown")
			if _, err := r.collectStagingOrphans(ctx, b.ID, 24*time.Hour); err == nil {
				t.Fatal("accepted foreign Home content layout")
			}
			if _, ok := backend.objects[superseded]; !ok {
				t.Fatal("removed bytes before complete namespace validation")
			}
			delete(backend.objects, foreign)
			report, err := r.collectStagingOrphans(ctx, b.ID, 24*time.Hour)
			if err != nil {
				t.Fatalf("selected Home collection: %v", err)
			}
			// The failed sweep never reached the barrier; the successful one
			// crossed it exactly once, between validation and deletion.
			if backend.gcCalls != 2 || backend.gcCommits != 1 {
				t.Fatalf("barrier accounting: calls=%d commits=%d", backend.gcCalls, backend.gcCommits)
			}
			if report == nil || report.Removed < 1 {
				t.Fatalf("superseded snapshot not reclaimed: %+v", report)
			}
			for key, want := range map[string]bool{superseded: false, selected: true, young: true, stage: true, artifact: true} {
				if _, present := backend.objects[key]; present != want {
					t.Fatalf("object presence = %v, want %v (report %+v)", present, want, report)
				}
			}
			storage, err := r.db.(botHomeConfigurationDB).contentCodec().Open(ctx, b.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got := contentHomeRead(t, storage, head()); !strings.Contains(got, "generation two") {
				t.Fatalf("selected memory lost: %q", got)
			}
			if err := storage.Close(); err != nil {
				t.Fatal(err)
			}
			// A second sweep is idempotent: nothing reachable or protected moved.
			backend.gcCalls, backend.gcCommits = 0, 0
			again, err := r.collectStagingOrphans(ctx, b.ID, 24*time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			if again.Removed != 0 {
				t.Fatalf("second sweep removed %d objects: %+v", again.Removed, again)
			}
		})
	}
}
