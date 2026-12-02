package entstore

import (
	"encoding/json"
	"errors"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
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
