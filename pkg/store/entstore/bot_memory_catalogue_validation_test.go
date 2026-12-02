package entstore

import (
	"encoding/json"
	"errors"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"os"
	"strings"
	"testing"
	"time"
)

// Reads and backup/GC use exactly the same catalogue authority checks.
func TestBotDiskMemoryCatalogueValidation(t *testing.T) {
	id := uuid.New()
	valid := func() *botDiskMemoryCatalogue {
		return &botDiskMemoryCatalogue{Format: 1, BotID: id, Entries: []botDiskMemoryEntry{{Row: store.MemorySearchResult{ID: uuid.NewString()}}}}
	}
	for _, tc := range []struct {
		name     string
		alter    func(*botDiskMemoryCatalogue)
		expected error
	}{
		{"format", func(c *botDiskMemoryCatalogue) { c.Format = 2 }, store.ErrBotConflict},
		{"foreign-bot", func(c *botDiskMemoryCatalogue) { c.BotID = uuid.New() }, store.ErrBotConflict},
		{"empty-id", func(c *botDiskMemoryCatalogue) { c.Entries[0].Row.ID = "" }, store.ErrBotInvalid},
		{"zero-id", func(c *botDiskMemoryCatalogue) { c.Entries[0].Row.ID = uuid.Nil.String() }, store.ErrBotInvalid},
		{"noncanonical-id", func(c *botDiskMemoryCatalogue) {
			c.Entries[0].Row.ID = strings.ReplaceAll(c.Entries[0].Row.ID, "-", "")
		}, store.ErrBotInvalid},
		{"duplicate-id", func(c *botDiskMemoryCatalogue) { c.Entries = append(c.Entries, c.Entries[0]) }, store.ErrBotInvalid},
		{"foreign-row-attribution", func(c *botDiskMemoryCatalogue) {
			c.Entries[0].Row.Attribution = &store.MemoryAttribution{BotID: uuid.New()}
		}, store.ErrBotForbidden},
		{"foreign-metadata-attribution", func(c *botDiskMemoryCatalogue) {
			metadata, err := store.EncodeMemoryAttribution(nil, &store.MemoryAttribution{BotID: uuid.New(), Source: "observation", ObservedAt: time.Now(), Status: store.MemoryKnowledgeInferred})
			if err != nil {
				t.Fatal(err)
			}
			c.Entries[0].Metadata = metadata
		}, store.ErrBotForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cat := valid()
			tc.alter(cat)
			if err := validateBotDiskMemoryCatalogue(cat, id); !errors.Is(err, tc.expected) {
				t.Fatalf("read validation: %v", err)
			}
			raw, err := json.Marshal(cat)
			if err != nil {
				t.Fatal(err)
			}
			inv, err := newBotBackupInventory([]store.BotContentScope{{OrgID: "org", TeamID: "team", OwnerID: uuid.NewString(), BotID: id}})
			if err != nil {
				t.Fatal(err)
			}
			scope := store.BotContentScope{BotID: id}
			if err := inv.children(botBackupObject{Ref: store.BotContentRef{Scope: scope}, Codec: botBackupMemory}, strings.NewReader(string(raw))); !errors.Is(err, tc.expected) {
				t.Fatalf("backup/GC validation: %v", err)
			}
		})
	}
	if err := validateBotDiskMemoryCatalogue(&botDiskMemoryCatalogue{Format: 1}, uuid.Nil); err == nil {
		t.Fatal("accepted catalogue with no Bot identity")
	}
}

// Staging is bounded by the same typed budget that backup and GC closure
// validation enforce, so an oversized snapshot can never be written and then
// selected as the durable memory head.
func TestBotMemoryCatalogueValidationRejectsOversizedStaging(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			repo, ctx, _, _, _, _ := botRunFixture(t, scope)
			b, err := repo.Create(ctx, store.BotCreateRequest{Name: "Memory Bound", OwnerID: uuid.MustParse(repo.auth.userID), Version: permanentTestVersion(), IdempotencyKey: uuid.NewString()})
			if err != nil {
				t.Fatal(err)
			}
			disk := purgeTestDisk(t, repo, ctx, b.ID)
			root, err := disk.scopeRoot(false)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			staged := func() int {
				t.Helper()
				dir, e := root.Open(".")
				if e != nil {
					if errors.Is(e, os.ErrNotExist) {
						return 0
					}
					t.Fatal(e)
				}
				entries, e := dir.ReadDir(-1)
				_ = dir.Close()
				if e != nil {
					t.Fatal(e)
				}
				return len(entries)
			}
			seed := &botDiskMemoryCatalogue{Format: 1, BotID: b.ID, Entries: []botDiskMemoryEntry{{Row: store.MemorySearchResult{ID: uuid.NewString(), Snippet: "seed", SessionID: uuid.NewString()}}}}
			if err := repo.db.Transaction(ctx, func(tx botDB) error { return writeBotDiskMemory(ctx, tx, seed) }); err != nil {
				t.Fatal(err)
			}
			before := staged()
			oversized := &botDiskMemoryCatalogue{Format: 1, BotID: b.ID, Entries: []botDiskMemoryEntry{{Row: store.MemorySearchResult{ID: uuid.NewString(), Snippet: strings.Repeat("a", int(botBackupMaxTypedBytes)+1), SessionID: uuid.NewString()}}}}
			if err = repo.db.Transaction(ctx, func(tx botDB) error { return writeBotDiskMemory(ctx, tx, oversized) }); !errors.Is(err, store.ErrBotInvalid) {
				t.Fatalf("oversized catalogue staged: %v", err)
			}
			if got := staged(); got != before {
				t.Fatalf("oversized catalogue wrote %d objects", got-before)
			}
			row, err := repo.db.GetBot(ctx, b.ID)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(row.Metadata[botMemoryHeadKey])
			var head store.BotContentRef
			if err = json.Unmarshal(raw, &head); err != nil {
				t.Fatal(err)
			}
			cat, err := readBotDiskMemory(ctx, repo.db, b.ID)
			if err != nil || head.Kind != store.BotContentMemory || len(cat.Entries) != 1 || cat.Entries[0].Row.Snippet != "seed" {
				t.Fatalf("memory head moved: %+v %v", cat, err)
			}
		})
	}
}
