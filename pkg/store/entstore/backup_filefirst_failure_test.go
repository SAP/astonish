package entstore

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestBackupFileFirstFailureReleasesFence(t *testing.T) {
	for _, mode := range []string{"cancel", "unknown-root", "cleanup", "lease", "missing-stage"} {
		t.Run(mode, func(t *testing.T) {
			s, _, db, backend := fileFirstExportFixture(t, "personal")
			archive := filepath.Join(t.TempDir(), "backup.archive")
			prior := []byte("last-good-backup")
			if err := os.WriteFile(archive, prior, 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch mode {
			case "cancel":
				backend.check = cancel
			case "unknown-root":
				if _, err := db.Exec(`UPDATE bots SET data=json_set(data,'$.unknown_pending_operation','pending')`); err != nil {
					t.Fatal(err)
				}
			case "cleanup":
				if _, err := db.Exec(`UPDATE bots SET data=json_set(data,'$.home_cleanup_claim','claimed')`); err != nil {
					t.Fatal(err)
				}
			case "lease":
				if _, err := db.Exec(`UPDATE bots SET lease_expires_at=CURRENT_TIMESTAMP`); err != nil {
					t.Fatal(err)
				}
			case "missing-stage":
				if err := os.RemoveAll(filepath.Join(s.dataDir, "bot-content")); err != nil {
					t.Fatal(err)
				}
			}
			err := s.ExportPlatformBackup(ctx, archive, PlatformBackupExportOptions{FileBackend: func(context.Context) (BotBackupBackend, error) { return backend, nil }})
			if err == nil {
				t.Fatal("unsafe export succeeded")
			}
			if _, err := db.Exec(`UPDATE bots SET revision=revision+1`); err != nil {
				t.Fatalf("writer fence leaked: %v", err)
			}
			after, err := os.ReadFile(archive)
			if err != nil || !bytes.Equal(prior, after) {
				t.Fatalf("prior archive changed: %v", err)
			}
		})
	}
}

func TestBackupFileFirstIndependentTemplate(t *testing.T) {
	s, _, db, backend := fileFirstExportFixture(t, "team")
	id := uuid.New()
	def := store.BotTemplateDefinition{SchemaVersion: store.BotSchemaVersion, Name: "Independent", Charter: "independent-template-file-sentinel"}
	data, err := newBotTemplateContent(filepath.Join(s.dataDir, "bot-content"), "archive", "original").encode(t.Context(), id, store.BotContentTemplate, 1, def)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO bot_templates (id,name,revision,definition,published_by,published_at) VALUES (?,?,1,?,?,CURRENT_TIMESTAMP)`, id.String(), def.Name, string(raw), uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	detail, err := json.Marshal(map[string]any{"revision": "1", "definition": data})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO team_audit_log (timestamp,user_id,action,resource,detail) VALUES (CURRENT_TIMESTAMP,?,'bot_template.publish',?,?)`, uuid.NewString(), id.String(), string(detail)); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "backup.archive")
	opts := PlatformBackupExportOptions{FileBackend: func(context.Context) (BotBackupBackend, error) { return backend, nil }}
	if err = s.ExportPlatformBackup(t.Context(), archive, opts); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE bot_templates SET name='mismatched-name'`); err != nil {
		t.Fatal(err)
	}
	if err = s.ExportPlatformBackup(t.Context(), archive, opts); err == nil {
		t.Fatal("template logical identity was not validated")
	}
}

func TestBackupFileFirstRestoredHomeAdmission(t *testing.T) {
	for _, kind := range []string{"personal", "team"} {
		for _, mode := range []string{"valid", "malformed", "unknown-field", "unknown-version", "source-id", "source-bot", "source-scope", "source-backend", "source-storage", "source-revision", "target-home"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				s, _, db, backend := fileFirstExportFixture(t, kind)
				var rawHome string
				if err := db.QueryRow(`SELECT home_binding FROM bots`).Scan(&rawHome); err != nil {
					t.Fatal(err)
				}
				var home store.BotHomeBinding
				if err := json.Unmarshal([]byte(rawHome), &home); err != nil {
					t.Fatal(err)
				}
				// Simulate a current restored Home without changing its independently
				// registered SQL binding/selection or any content reference.
				source := home
				source.StorageKey = "prior-source-home"
				source.Revision = home.Revision - 1
				if source.Revision < 1 {
					home.Revision = 2
					source.Revision = 1
					var rawData string
					if err := db.QueryRow(`SELECT data FROM bots`).Scan(&rawData); err != nil {
						t.Fatal(err)
					}
					metadata, err := restoredBotDocument(rawData)
					if err != nil {
						t.Fatal(err)
					}
					var selection botContentHomeSelection
					if err := botBackupDecodeValue(metadata[botContentHomeSelectionKey], &selection); err != nil {
						t.Fatal(err)
					}
					selection.Home = home
					metadata[botContentHomeSelectionKey] = selection
					data, _ := json.Marshal(metadata)
					binding, _ := json.Marshal(home)
					if _, err := db.Exec(`UPDATE bots SET data=?,home_binding=?`, string(data), string(binding)); err != nil {
						t.Fatal(err)
					}
				}
				a := botRestoredHomeAdmission{Version: 1, Source: source, Target: home}
				switch mode {
				case "unknown-version":
					a.Version++
				case "source-id":
					a.Source.ID = uuid.New()
				case "source-bot":
					a.Source.BotID = uuid.New()
				case "source-scope":
					a.Source.Scope = store.BotScope("foreign")
				case "source-backend":
					a.Source.Backend = "foreign"
				case "source-storage":
					a.Source.StorageKey = a.Target.StorageKey
				case "source-revision":
					a.Source.Revision = a.Target.Revision
				case "target-home":
					a.Target.StorageKey = "other-destination"
				}
				var value any = a
				if mode == "malformed" {
					value = map[string]any{"Version": "one", "Source": source, "Target": home}
				} else if mode == "unknown-field" {
					value = map[string]any{"Version": 1, "Source": source, "Target": home, "cleanup_authorized": true}
				}
				metadata := map[string]any{botRestoredHomeAdmissionKey: value}
				err := validateFileFirstRootMetadata(metadata)
				if mode == "valid" || mode == "target-home" {
					if err != nil {
						t.Fatal("valid typed evidence rejected before Home binding", err)
					}
				} else if err == nil {
					t.Fatal("unsafe typed evidence accepted")
				}
				raw, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(`UPDATE bots SET data=json_set(data,'$.bot_restored_home_admission',json(?))`, string(raw)); err != nil {
					t.Fatal(err)
				}
				err = s.ExportPlatformBackup(t.Context(), filepath.Join(t.TempDir(), "backup.archive"), PlatformBackupExportOptions{FileBackend: func(context.Context) (BotBackupBackend, error) { return backend, nil }})
				if mode == "valid" {
					if err != nil {
						t.Fatal("restored Home could not be re-exported", err)
					}
				} else if err == nil {
					t.Fatal("unsafe restored Home exported")
				}
			})
		}
	}
}

func TestBackupFileFirstRootMetadata(t *testing.T) {
	for _, data := range []map[string]any{
		{"charter": "inline"}, {"operation_cleanup:unknown": "pending"},
		{"permanent_delete": true}, {"read_cursors": map[string]string{"invalid": "1"}},
		{"create_hash": "body"}, {"previous_status": "unknown"},
	} {
		if err := validateFileFirstRootMetadata(data); err == nil {
			t.Fatalf("accepted %#v", data)
		}
	}
	if err := validateFileFirstRootMetadata(map[string]any{"previous_status": string(store.BotActive), "permanent_delete": false}); err != nil {
		t.Fatal(err)
	}
}
