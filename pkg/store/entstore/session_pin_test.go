package entstore

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"

	teament "github.com/SAP/astonish/ent/team"
	"github.com/SAP/astonish/pkg/store"

	_ "modernc.org/sqlite"
)

func newTeamClient(t *testing.T) *teament.Client {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "team.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	// Match the production SQLite router: concurrent Bot work and lease
	// renewal queue on one connection instead of failing with SQLITE_BUSY.
	db.SetMaxOpenConns(1)

	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA foreign_keys=ON",
	} {
		if _, err := db.Exec(pragma); err != nil {
			t.Fatalf("pragma: %v", err)
		}
	}

	drv := entsql.OpenDB(dialect.SQLite, db)
	client := teament.NewClient(teament.Driver(drv))
	t.Cleanup(func() { client.Close() })

	if err := client.Schema.Create(context.Background()); err != nil {
		t.Fatalf("schema create: %v", err)
	}
	return client
}

func TestSessionPin_Personal_RoundTrip(t *testing.T) {
	// Given a personal store with a seeded session
	client := newPersonalClient(t)
	pds := &personalDataStore{client: client, userID: ""}
	ctx := context.Background()

	sessionID := "sess-personal-001"
	now := time.Now().UTC()
	if _, err := client.Session.Create().
		SetID(sessionID).
		SetCreatedAt(now).
		SetUpdatedAt(now).
		Save(ctx); err != nil {
		t.Fatalf("seed session: %v", err)
	}

	// When: initial read returns empty (unpinned)
	got, err := pds.SessionPin(ctx, sessionID)
	if err != nil {
		t.Fatalf("initial SessionPin: %v", err)
	}
	if got.Provider != "" || got.Model != "" {
		t.Errorf("initial pin = %+v, want zero-value", got)
	}

	// When: SetSessionPin with values
	if err := pds.SetSessionPin(ctx, sessionID, "anthropic", "claude-sonnet-4.5"); err != nil {
		t.Fatalf("SetSessionPin: %v", err)
	}

	// Then: read returns the pin
	got, err = pds.SessionPin(ctx, sessionID)
	if err != nil {
		t.Fatalf("SessionPin after set: %v", err)
	}
	if got.Provider != "anthropic" || got.Model != "claude-sonnet-4.5" {
		t.Errorf("after set = %+v, want {anthropic, claude-sonnet-4.5}", got)
	}

	// When: clear with empty strings
	if err := pds.SetSessionPin(ctx, sessionID, "", ""); err != nil {
		t.Fatalf("clear SetSessionPin: %v", err)
	}

	// Then: read returns empty again
	got, err = pds.SessionPin(ctx, sessionID)
	if err != nil {
		t.Fatalf("SessionPin after clear: %v", err)
	}
	if got.Provider != "" || got.Model != "" {
		t.Errorf("after clear = %+v, want zero-value", got)
	}
}

func TestSessionPin_Personal_NotFound(t *testing.T) {
	client := newPersonalClient(t)
	pds := &personalDataStore{client: client, userID: ""}
	ctx := context.Background()

	// Get on missing session
	if _, err := pds.SessionPin(ctx, "does-not-exist"); err == nil {
		t.Error("SessionPin on missing session: want error, got nil")
	}

	// Set on missing session
	if err := pds.SetSessionPin(ctx, "does-not-exist", "openai", "gpt-5"); err == nil {
		t.Error("SetSessionPin on missing session: want error, got nil")
	}
}

func TestSessionPin_Team_RoundTrip(t *testing.T) {
	client := newTeamClient(t)
	tds := &teamDataStore{client: client}
	ctx := context.Background()

	sessionID := "sess-team-001"
	now := time.Now().UTC()
	if _, err := client.Session.Create().
		SetID(sessionID).
		SetCreatedAt(now).
		SetUpdatedAt(now).
		Save(ctx); err != nil {
		t.Fatalf("seed session: %v", err)
	}

	// Initial: empty
	got, err := tds.SessionPin(ctx, sessionID)
	if err != nil {
		t.Fatalf("initial SessionPin: %v", err)
	}
	if got.Provider != "" || got.Model != "" {
		t.Errorf("initial pin = %+v, want zero-value", got)
	}

	// Set
	if err := tds.SetSessionPin(ctx, sessionID, "openai", "gpt-5"); err != nil {
		t.Fatalf("SetSessionPin: %v", err)
	}
	got, err = tds.SessionPin(ctx, sessionID)
	if err != nil {
		t.Fatalf("SessionPin after set: %v", err)
	}
	if got.Provider != "openai" || got.Model != "gpt-5" {
		t.Errorf("after set = %+v, want {openai, gpt-5}", got)
	}

	// Clear
	if err := tds.SetSessionPin(ctx, sessionID, "", ""); err != nil {
		t.Fatalf("clear SetSessionPin: %v", err)
	}
	got, err = tds.SessionPin(ctx, sessionID)
	if err != nil {
		t.Fatalf("SessionPin after clear: %v", err)
	}
	if got.Provider != "" || got.Model != "" {
		t.Errorf("after clear = %+v, want zero-value", got)
	}
}

func TestSessionPin_Team_NotFound(t *testing.T) {
	client := newTeamClient(t)
	tds := &teamDataStore{client: client}
	ctx := context.Background()

	if _, err := tds.SessionPin(ctx, "missing"); err == nil {
		t.Error("SessionPin missing: want error")
	}
	if err := tds.SetSessionPin(ctx, "missing", "x", "y"); err == nil {
		t.Error("SetSessionPin missing: want error")
	}
}

func TestAppPin_Personal_RoundTrip(t *testing.T) {
	client := newPersonalClient(t)
	pds := &personalDataStore{client: client, userID: ""}
	ctx := context.Background()

	// Seed a session first (App has SessionID FK)
	sessionID := "sess-for-app-p"
	now := time.Now().UTC()
	if _, err := client.Session.Create().
		SetID(sessionID).
		SetCreatedAt(now).
		SetUpdatedAt(now).
		Save(ctx); err != nil {
		t.Fatalf("seed session: %v", err)
	}

	slug := "my-app"
	if _, err := client.App.Create().
		SetSlug(slug).
		SetName("My App").
		SetDescription("d").
		SetCode("code").
		SetSessionID(sessionID).
		Save(ctx); err != nil {
		t.Fatalf("seed app: %v", err)
	}

	// Initial: empty
	got, err := pds.AppPin(ctx, slug)
	if err != nil {
		t.Fatalf("initial AppPin: %v", err)
	}
	if got.Provider != "" || got.Model != "" {
		t.Errorf("initial = %+v, want zero-value", got)
	}

	// Set
	if err := pds.SetAppPin(ctx, slug, "gemini", "gemini-2.5-pro"); err != nil {
		t.Fatalf("SetAppPin: %v", err)
	}
	got, err = pds.AppPin(ctx, slug)
	if err != nil {
		t.Fatalf("AppPin after set: %v", err)
	}
	if got.Provider != "gemini" || got.Model != "gemini-2.5-pro" {
		t.Errorf("after set = %+v, want {gemini, gemini-2.5-pro}", got)
	}

	// Clear
	if err := pds.SetAppPin(ctx, slug, "", ""); err != nil {
		t.Fatalf("clear SetAppPin: %v", err)
	}
	got, err = pds.AppPin(ctx, slug)
	if err != nil {
		t.Fatalf("AppPin after clear: %v", err)
	}
	if got.Provider != "" || got.Model != "" {
		t.Errorf("after clear = %+v, want zero-value", got)
	}
}

func TestAppPin_Personal_NotFound(t *testing.T) {
	client := newPersonalClient(t)
	pds := &personalDataStore{client: client, userID: ""}
	ctx := context.Background()

	if _, err := pds.AppPin(ctx, "no-such-app"); err == nil {
		t.Error("AppPin missing: want error")
	}
	if err := pds.SetAppPin(ctx, "no-such-app", "x", "y"); err == nil {
		t.Error("SetAppPin missing: want error")
	}
}

func TestAppPin_Team_RoundTrip(t *testing.T) {
	client := newTeamClient(t)
	tds := &teamDataStore{client: client}
	ctx := context.Background()

	sessionID := "sess-for-app-t"
	now := time.Now().UTC()
	if _, err := client.Session.Create().
		SetID(sessionID).
		SetCreatedAt(now).
		SetUpdatedAt(now).
		Save(ctx); err != nil {
		t.Fatalf("seed session: %v", err)
	}

	slug := "team-app"
	if _, err := client.App.Create().
		SetSlug(slug).
		SetName("Team App").
		SetDescription("d").
		SetCode("code").
		SetSessionID(sessionID).
		Save(ctx); err != nil {
		t.Fatalf("seed app: %v", err)
	}

	// Set & read
	if err := tds.SetAppPin(ctx, slug, "openai", "gpt-5"); err != nil {
		t.Fatalf("SetAppPin: %v", err)
	}
	got, err := tds.AppPin(ctx, slug)
	if err != nil {
		t.Fatalf("AppPin: %v", err)
	}
	if got.Provider != "openai" || got.Model != "gpt-5" {
		t.Errorf("after set = %+v, want {openai, gpt-5}", got)
	}

	// Clear
	if err := tds.SetAppPin(ctx, slug, "", ""); err != nil {
		t.Fatalf("clear SetAppPin: %v", err)
	}
	got, err = tds.AppPin(ctx, slug)
	if err != nil {
		t.Fatalf("AppPin after clear: %v", err)
	}
	if got.Provider != "" || got.Model != "" {
		t.Errorf("after clear = %+v, want zero-value", got)
	}
}

func TestAppPin_Team_NotFound(t *testing.T) {
	client := newTeamClient(t)
	tds := &teamDataStore{client: client}
	ctx := context.Background()

	if _, err := tds.AppPin(ctx, "missing"); err == nil {
		t.Error("AppPin missing: want error")
	}
	if err := tds.SetAppPin(ctx, "missing", "x", "y"); err == nil {
		t.Error("SetAppPin missing: want error")
	}
}

// modePinStore is the per-mode pin surface shared by the team and personal
// data stores.
type modePinStore interface {
	SessionPin(ctx context.Context, sessionID string) (*store.SessionPin, error)
	SessionModePins(ctx context.Context, sessionID string) (map[store.ModelMode]store.SessionPin, error)
	SetSessionModePin(ctx context.Context, sessionID string, mode store.ModelMode, provider, model string) error
}

func TestModeModelPinRoundTrip(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	const sessionID = "sess-mode-001"

	personal := newPersonalClient(t)
	if _, err := personal.Session.Create().SetID(sessionID).SetCreatedAt(now).SetUpdatedAt(now).Save(ctx); err != nil {
		t.Fatalf("seed personal session: %v", err)
	}
	team := newTeamClient(t)
	if _, err := team.Session.Create().SetID(sessionID).SetCreatedAt(now).SetUpdatedAt(now).Save(ctx); err != nil {
		t.Fatalf("seed team session: %v", err)
	}

	for name, s := range map[string]modePinStore{
		"personal": &personalDataStore{client: personal},
		"team":     &teamDataStore{client: team},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a session pinned to A in Normal mode
			if err := s.SetSessionModePin(ctx, sessionID, store.ModelModeNormal, "anthropic", "claude-a"); err != nil {
				t.Fatalf("set normal: %v", err)
			}
			// When Plan and Factory get their own models
			if err := s.SetSessionModePin(ctx, sessionID, store.ModelModePlan, "openai", "gpt-plan"); err != nil {
				t.Fatalf("set plan: %v", err)
			}
			if err := s.SetSessionModePin(ctx, sessionID, store.ModelModeFactory, "openai", "gpt-factory"); err != nil {
				t.Fatalf("set factory: %v", err)
			}
			// Then every mode reads back and Normal is unaffected
			pins, err := s.SessionModePins(ctx, sessionID)
			if err != nil {
				t.Fatalf("SessionModePins: %v", err)
			}
			want := map[store.ModelMode]store.SessionPin{
				store.ModelModeNormal:  {Provider: "anthropic", Model: "claude-a"},
				store.ModelModePlan:    {Provider: "openai", Model: "gpt-plan"},
				store.ModelModeFactory: {Provider: "openai", Model: "gpt-factory"},
			}
			if len(pins) != len(want) {
				t.Fatalf("pins = %+v, want %+v", pins, want)
			}
			for m, p := range want {
				if pins[m] != p {
					t.Errorf("pins[%s] = %+v, want %+v", m, pins[m], p)
				}
			}
			if pin, err := s.SessionPin(ctx, sessionID); err != nil || pin.Provider != "anthropic" || pin.Model != "claude-a" {
				t.Errorf("SessionPin = %+v, %v; want anthropic/claude-a", pin, err)
			}

			// When Plan is cleared
			if err := s.SetSessionModePin(ctx, sessionID, store.ModelModePlan, "", ""); err != nil {
				t.Fatalf("clear plan: %v", err)
			}
			pins, _ = s.SessionModePins(ctx, sessionID)
			if _, ok := pins[store.ModelModePlan]; ok {
				t.Errorf("plan still pinned after clear: %+v", pins)
			}
			if pins[store.ModelModeFactory].Model != "gpt-factory" || pins[store.ModelModeNormal].Model != "claude-a" {
				t.Errorf("clearing plan changed other modes: %+v", pins)
			}

			// When everything is cleared the map is empty
			for _, m := range []store.ModelMode{store.ModelModeNormal, store.ModelModeFactory} {
				if err := s.SetSessionModePin(ctx, sessionID, m, "", ""); err != nil {
					t.Fatalf("clear %s: %v", m, err)
				}
			}
			if pins, _ = s.SessionModePins(ctx, sessionID); len(pins) != 0 {
				t.Errorf("pins after full clear = %+v, want empty", pins)
			}
			if err := s.SetSessionModePin(ctx, "missing", store.ModelModePlan, "openai", "x"); err == nil {
				t.Error("SetSessionModePin on a missing session: want error")
			}
		})
	}
}

func TestParseModelMode(t *testing.T) {
	for in, want := range map[string]store.ModelMode{"": store.ModelModeNormal, "normal": store.ModelModeNormal, "plan": store.ModelModePlan, "factory": store.ModelModeFactory, "bogus": store.ModelModeNormal} {
		if got := store.ParseModelMode(in); got != want {
			t.Errorf("ParseModelMode(%q) = %q, want %q", in, got, want)
		}
	}
}

// Concurrent Plan and Factory writes on one session both survive (the JSON
// column is read and written in one locking transaction).
func TestModeModelPinConcurrentWrites(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	const sessionID = "sess-mode-race"
	team := newTeamClient(t)
	if _, err := team.Session.Create().SetID(sessionID).SetCreatedAt(now).SetUpdatedAt(now).Save(ctx); err != nil {
		t.Fatalf("seed team session: %v", err)
	}
	s := &teamDataStore{client: team}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, m := range []store.ModelMode{store.ModelModePlan, store.ModelModeFactory} {
		wg.Add(1)
		go func(m store.ModelMode) {
			defer wg.Done()
			errs <- s.SetSessionModePin(ctx, sessionID, m, "openai", "gpt-"+string(m))
		}(m)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	pins, err := s.SessionModePins(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if pins[store.ModelModePlan].Model != "gpt-plan" || pins[store.ModelModeFactory].Model != "gpt-factory" {
		t.Fatalf("pins = %+v", pins)
	}
}
