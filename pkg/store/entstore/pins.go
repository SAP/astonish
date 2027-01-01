package entstore

import (
	"context"
	"fmt"
	"time"

	personalent "github.com/SAP/astonish/ent/personal"
	personalapp "github.com/SAP/astonish/ent/personal/app"
	teament "github.com/SAP/astonish/ent/team"
	teamapp "github.com/SAP/astonish/ent/team/app"
	"github.com/SAP/astonish/pkg/store"
)

func derefOrEmpty(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func getSessionPinPersonal(ctx context.Context, client *personalent.Client, sessionID string) (*store.SessionPin, error) {
	ent, err := client.Session.Get(ctx, sessionID)
	if err != nil {
		if personalent.IsNotFound(err) {
			return nil, fmt.Errorf("session pin: session %q not found: %w", sessionID, err)
		}
		return nil, fmt.Errorf("get session pin: %w", err)
	}
	return &store.SessionPin{
		Provider: derefOrEmpty(ent.ProviderName),
		Model:    derefOrEmpty(ent.ModelName),
	}, nil
}

func setSessionPinPersonal(ctx context.Context, client *personalent.Client, sessionID, provider, model string) error {
	upd := client.Session.UpdateOneID(sessionID)
	if provider == "" {
		upd = upd.ClearProviderName()
	} else {
		upd = upd.SetProviderName(provider)
	}
	if model == "" {
		upd = upd.ClearModelName()
	} else {
		upd = upd.SetModelName(model)
	}
	if err := upd.Exec(ctx); err != nil {
		if personalent.IsNotFound(err) {
			return fmt.Errorf("set session pin: session %q not found: %w", sessionID, err)
		}
		return fmt.Errorf("set session pin: %w", err)
	}
	return nil
}

func getSessionPinTeam(ctx context.Context, client *teament.Client, sessionID string) (*store.SessionPin, error) {
	ent, err := client.Session.Get(ctx, sessionID)
	if err != nil {
		if teament.IsNotFound(err) {
			return nil, fmt.Errorf("session pin: session %q not found: %w", sessionID, err)
		}
		return nil, fmt.Errorf("get session pin: %w", err)
	}
	return &store.SessionPin{
		Provider: derefOrEmpty(ent.ProviderName),
		Model:    derefOrEmpty(ent.ModelName),
	}, nil
}

func setSessionPinTeam(ctx context.Context, client *teament.Client, sessionID, provider, model string) error {
	upd := client.Session.UpdateOneID(sessionID)
	if provider == "" {
		upd = upd.ClearProviderName()
	} else {
		upd = upd.SetProviderName(provider)
	}
	if model == "" {
		upd = upd.ClearModelName()
	} else {
		upd = upd.SetModelName(model)
	}
	if err := upd.Exec(ctx); err != nil {
		if teament.IsNotFound(err) {
			return fmt.Errorf("set session pin: session %q not found: %w", sessionID, err)
		}
		return fmt.Errorf("set session pin: %w", err)
	}
	return nil
}

func getAppPinPersonal(ctx context.Context, client *personalent.Client, slug string) (*store.AppPin, error) {
	ent, err := client.App.Query().Where(personalapp.SlugEQ(slug)).Only(ctx)
	if err != nil {
		if personalent.IsNotFound(err) {
			return nil, fmt.Errorf("app pin: app %q not found: %w", slug, err)
		}
		return nil, fmt.Errorf("get app pin: %w", err)
	}
	return &store.AppPin{
		Provider: derefOrEmpty(ent.ProviderName),
		Model:    derefOrEmpty(ent.ModelName),
	}, nil
}

func setAppPinPersonal(ctx context.Context, client *personalent.Client, slug, provider, model string) error {
	ent, err := client.App.Query().Where(personalapp.SlugEQ(slug)).Only(ctx)
	if err != nil {
		if personalent.IsNotFound(err) {
			return fmt.Errorf("set app pin: app %q not found: %w", slug, err)
		}
		return fmt.Errorf("set app pin: query: %w", err)
	}
	upd := ent.Update()
	if provider == "" {
		upd = upd.ClearProviderName()
	} else {
		upd = upd.SetProviderName(provider)
	}
	if model == "" {
		upd = upd.ClearModelName()
	} else {
		upd = upd.SetModelName(model)
	}
	if err := upd.Exec(ctx); err != nil {
		return fmt.Errorf("set app pin: %w", err)
	}
	return nil
}

func getAppPinTeam(ctx context.Context, client *teament.Client, slug string) (*store.AppPin, error) {
	ent, err := client.App.Query().Where(teamapp.SlugEQ(slug)).Only(ctx)
	if err != nil {
		if teament.IsNotFound(err) {
			return nil, fmt.Errorf("app pin: app %q not found: %w", slug, err)
		}
		return nil, fmt.Errorf("get app pin: %w", err)
	}
	return &store.AppPin{
		Provider: derefOrEmpty(ent.ProviderName),
		Model:    derefOrEmpty(ent.ModelName),
	}, nil
}

func setAppPinTeam(ctx context.Context, client *teament.Client, slug, provider, model string) error {
	ent, err := client.App.Query().Where(teamapp.SlugEQ(slug)).Only(ctx)
	if err != nil {
		if teament.IsNotFound(err) {
			return fmt.Errorf("set app pin: app %q not found: %w", slug, err)
		}
		return fmt.Errorf("set app pin: query: %w", err)
	}
	upd := ent.Update()
	if provider == "" {
		upd = upd.ClearProviderName()
	} else {
		upd = upd.SetProviderName(provider)
	}
	if model == "" {
		upd = upd.ClearModelName()
	} else {
		upd = upd.SetModelName(model)
	}
	if err := upd.Exec(ctx); err != nil {
		return fmt.Errorf("set app pin: %w", err)
	}
	return nil
}

// modePinsFromColumns builds the per-mode pin map from the normal pin columns
// and the mode_model_pins JSON column. Empty pins are omitted.
func modePinsFromColumns(provider, model *string, extra map[string]map[string]string) map[store.ModelMode]store.SessionPin {
	out := map[store.ModelMode]store.SessionPin{}
	if p, m := derefOrEmpty(provider), derefOrEmpty(model); p != "" || m != "" {
		out[store.ModelModeNormal] = store.SessionPin{Provider: p, Model: m}
	}
	for k, v := range extra {
		mode := store.ModelMode(k)
		if mode != store.ModelModePlan && mode != store.ModelModeFactory {
			continue
		}
		pin := store.SessionPin{Provider: v["provider"], Model: v["model"]}
		if pin.Provider == "" && pin.Model == "" {
			continue
		}
		out[mode] = pin
	}
	return out
}

// withModePin returns a copy of extra with mode set (or removed when the pin
// is empty). A nil result means the column should be cleared.
func withModePin(extra map[string]map[string]string, mode store.ModelMode, provider, model string) map[string]map[string]string {
	next := map[string]map[string]string{}
	for k, v := range extra {
		next[k] = v
	}
	if provider == "" && model == "" {
		delete(next, string(mode))
	} else {
		next[string(mode)] = map[string]string{"provider": provider, "model": model}
	}
	if len(next) == 0 {
		return nil
	}
	return next
}

func getSessionModePinsPersonal(ctx context.Context, client *personalent.Client, sessionID string) (map[store.ModelMode]store.SessionPin, error) {
	ent, err := client.Session.Get(ctx, sessionID)
	if err != nil {
		if personalent.IsNotFound(err) {
			return nil, fmt.Errorf("session mode pins: session %q not found: %w", sessionID, err)
		}
		return nil, fmt.Errorf("get session mode pins: %w", err)
	}
	return modePinsFromColumns(ent.ProviderName, ent.ModelName, ent.ModeModelPins), nil
}

func setSessionModePinPersonal(ctx context.Context, client *personalent.Client, sessionID string, mode store.ModelMode, provider, model string) (err error) {
	mode = store.ParseModelMode(string(mode))
	if mode == store.ModelModeNormal {
		return setSessionPinPersonal(ctx, client, sessionID, provider, model)
	}
	// Plan and Factory share one JSON column. Read and write it in one
	// transaction that first touches the row: the write takes the row lock
	// (PostgreSQL) or the database write lock (SQLite) before the read, so a
	// concurrent write of another mode waits instead of being lost.
	tx, err := client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("set session mode pin: begin: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if err := tx.Session.UpdateOneID(sessionID).SetUpdatedAt(time.Now()).Exec(ctx); err != nil {
		if personalent.IsNotFound(err) {
			return fmt.Errorf("set session mode pin: session %q not found: %w", sessionID, err)
		}
		return fmt.Errorf("set session mode pin: %w", err)
	}
	ent, err := tx.Session.Get(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("set session mode pin: %w", err)
	}
	upd := tx.Session.UpdateOneID(sessionID)
	if next := withModePin(ent.ModeModelPins, mode, provider, model); next == nil {
		upd = upd.ClearModeModelPins()
	} else {
		upd = upd.SetModeModelPins(next)
	}
	if err := upd.Exec(ctx); err != nil {
		return fmt.Errorf("set session mode pin: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("set session mode pin: commit: %w", err)
	}
	return nil
}

func getSessionModePinsTeam(ctx context.Context, client *teament.Client, sessionID string) (map[store.ModelMode]store.SessionPin, error) {
	ent, err := client.Session.Get(ctx, sessionID)
	if err != nil {
		if teament.IsNotFound(err) {
			return nil, fmt.Errorf("session mode pins: session %q not found: %w", sessionID, err)
		}
		return nil, fmt.Errorf("get session mode pins: %w", err)
	}
	return modePinsFromColumns(ent.ProviderName, ent.ModelName, ent.ModeModelPins), nil
}

func setSessionModePinTeam(ctx context.Context, client *teament.Client, sessionID string, mode store.ModelMode, provider, model string) (err error) {
	mode = store.ParseModelMode(string(mode))
	if mode == store.ModelModeNormal {
		return setSessionPinTeam(ctx, client, sessionID, provider, model)
	}
	// Plan and Factory share one JSON column. Read and write it in one
	// transaction that first touches the row: the write takes the row lock
	// (PostgreSQL) or the database write lock (SQLite) before the read, so a
	// concurrent write of another mode waits instead of being lost.
	tx, err := client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("set session mode pin: begin: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if err := tx.Session.UpdateOneID(sessionID).SetUpdatedAt(time.Now()).Exec(ctx); err != nil {
		if teament.IsNotFound(err) {
			return fmt.Errorf("set session mode pin: session %q not found: %w", sessionID, err)
		}
		return fmt.Errorf("set session mode pin: %w", err)
	}
	ent, err := tx.Session.Get(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("set session mode pin: %w", err)
	}
	upd := tx.Session.UpdateOneID(sessionID)
	if next := withModePin(ent.ModeModelPins, mode, provider, model); next == nil {
		upd = upd.ClearModeModelPins()
	} else {
		upd = upd.SetModeModelPins(next)
	}
	if err := upd.Exec(ctx); err != nil {
		return fmt.Errorf("set session mode pin: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("set session mode pin: commit: %w", err)
	}
	return nil
}
