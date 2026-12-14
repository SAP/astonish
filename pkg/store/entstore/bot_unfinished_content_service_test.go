package entstore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/SAP/astonish/internal/testutil/botfiles"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestBotIntakeContentServiceExactScope(t *testing.T) {
	for _, mode := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(mode), func(t *testing.T) {
			ctx := context.Background()
			h := botfiles.NewMemory(t, nil)
			owner, id := uuid.New(), uuid.New()
			exact := botIntakeScope("org", "team", id, owner, mode)
			var grants []sandbox.FileServiceGrant
			codec := &botContentCodec{OpenIntake: func(ctx context.Context, gotID, gotOwner uuid.UUID, gotMode store.BotScope) (store.BotContentStaging, error) {
				if gotID != id || gotOwner != owner || gotMode != mode {
					t.Fatal("opener did not receive exact intake authority")
				}
				return newBotServiceContent(ctx, exact, h.Client, h.Instance, h.Audience, func(g sandbox.FileServiceGrant) (string, error) {
					grants = append(grants, g)
					return h.Sign(g)
				})
			}}
			body := &store.BotUnfinishedContent{Mode: store.BotIntakeBlank, Name: "owner-bound intake", Charter: "exact bytes", OwnerPreferences: "private"}
			intake := &store.BotUnfinishedIntake{ID: id, OwnerID: owner, Scope: mode, Revision: 1, Content: body}
			raw, err := codec.encodeIntake(ctx, intake)
			if err != nil {
				t.Fatal(err)
			}
			var envelope map[string]any
			if err := json.Unmarshal(raw, &envelope); err != nil {
				t.Fatal(err)
			}
			var record botIndependentRecord
			if err := decodeBotRecord(envelope, &record); err != nil {
				t.Fatal(err)
			}
			if record.ID != id || record.Content.Scope != exact || record.Content.Kind != store.BotContentIntake || record.Content.Validate() != nil {
				t.Fatalf("incorrect logical intake reference: %+v", record)
			}
			decoded := *intake
			decoded.Content = nil
			if err := codec.decodeIntake(ctx, &decoded, raw); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(decoded.Content, body) {
				t.Fatalf("roundtrip changed body: %+v", decoded.Content)
			}
			if len(grants) != 3 {
				t.Fatalf("want ensure/put/open grants, got %d", len(grants))
			}
			for i, op := range []string{"ensure", "put", "open"} {
				g := grants[i]
				wantOwner, wantScope := "team", store.FileResourceTeam
				if mode == store.BotScopePersonal {
					wantOwner, wantScope = owner.String(), store.FileResourceUser
				}
				if g.Namespace != sandbox.FileServiceIntake || g.Domain != sandbox.FileServiceContent || g.Operation != op || g.Binding.OrgID != "org" || g.Binding.OwnerID != wantOwner || g.Binding.ResourceScope != wantScope || g.Binding.ResourceID != id.String() || g.Binding.Generation != grants[0].Binding.Generation {
					t.Fatalf("incorrect exact service namespace: %+v", g)
				}
			}
			// Personal namespace remains owner-bound even when the active team changes.
			if mode == store.BotScopePersonal && botIntakeScope("org", "other-active-team", id, owner, mode) != exact {
				t.Fatal("personal namespace depends on active team")
			}
			for _, field := range []string{"owner", "intake", "team"} {
				t.Run("forged_"+field, func(t *testing.T) {
					forged := record
					switch field {
					case "owner":
						forged.Content.Scope.OwnerID = uuid.NewString()
					case "intake":
						forged.Content.Scope.IntakeID = uuid.New()
					case "team":
						forged.Content.Scope.TeamID = "foreign-team"
					}
					encoded, err := json.Marshal(forged)
					if err != nil {
						t.Fatal(err)
					}
					badRaw, err := json.Marshal(map[string]any{"bot_record_v2": string(encoded)})
					if err != nil {
						t.Fatal(err)
					}
					if err := codec.decodeIntake(ctx, &decoded, badRaw); !errors.Is(err, store.ErrBotInvalid) {
						t.Fatalf("forged reference accepted: %v", err)
					}
					if len(grants) != 3 {
						t.Fatal("forged reference reached transport")
					}
				})
			}
			t.Run("cancelled", func(t *testing.T) {
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				if _, err := codec.encodeIntake(cancelled, intake); !errors.Is(err, context.Canceled) {
					t.Fatalf("cancelled encode: %v", err)
				}
				if err := codec.decodeIntake(cancelled, &decoded, raw); !errors.Is(err, context.Canceled) {
					t.Fatalf("cancelled decode: %v", err)
				}
				if len(grants) != 3 {
					t.Fatal("cancelled operation reached transport")
				}
			})
		})
	}
	// A trusted adapter is still required to match the requested aggregate.
	t.Run("invalid_server_scope", func(t *testing.T) {
		owner, id := uuid.New(), uuid.New()
		intake := &store.BotUnfinishedIntake{ID: id, OwnerID: owner, Scope: store.BotScopePersonal}
		exact := botIntakeScope("org", "team", id, owner, intake.Scope)
		for _, field := range []string{"owner", "intake", "bot", "namespace", "mode", "invalid"} {
			t.Run(field, func(t *testing.T) {
				scope := exact
				b := *intake
				switch field {
				case "owner":
					scope.OwnerID = uuid.NewString()
				case "intake":
					scope.IntakeID = uuid.New()
				case "bot":
					scope.BotID = uuid.New()
				case "namespace":
					scope.TeamID = "team"
				case "mode":
					b.Scope = store.BotScope("unknown")
				case "invalid":
					scope.OrgID = ""
				}
				codec := &botContentCodec{OpenIntake: func(context.Context, uuid.UUID, uuid.UUID, store.BotScope) (store.BotContentStaging, error) {
					return &botServiceContent{scope: scope}, nil
				}}
				if _, err := codec.intakeContent(context.Background(), &b); !errors.Is(err, store.ErrBotInvalid) {
					t.Fatalf("invalid server scope accepted: %v", err)
				}
			})
		}
	})
}

type unknownIntakeAdapter struct {
	store.BotContentStaging
	closed   int
	closeErr error
}

func (a *unknownIntakeAdapter) Close() error {
	a.closed++
	return a.closeErr
}

func TestBotIntakeContentRejectsUnknownAdapter(t *testing.T) {
	openErr, closeErr := errors.New("open failed"), errors.New("close failed")
	for _, tc := range []struct {
		name                    string
		openErr, closeErr, want error
	}{
		{"unknown", nil, nil, store.ErrBotUnsupported},
		{"unknown_close_error", nil, closeErr, store.ErrBotUnsupported},
		{"open_error", openErr, nil, openErr},
		{"open_and_close_error", openErr, closeErr, openErr},
		{"cancelled", context.Canceled, nil, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &unknownIntakeAdapter{closeErr: tc.closeErr}
			codec := &botContentCodec{OpenIntake: func(context.Context, uuid.UUID, uuid.UUID, store.BotScope) (store.BotContentStaging, error) {
				return probe, tc.openErr
			}}
			b := &store.BotUnfinishedIntake{ID: uuid.New(), OwnerID: uuid.New(), Scope: store.BotScopePersonal}
			if _, err := codec.intakeContent(context.Background(), b); !errors.Is(err, tc.want) || (tc.closeErr != nil && !errors.Is(err, tc.closeErr)) {
				t.Fatalf("wrong adapter error: %v", err)
			}
			if probe.closed != 1 {
				t.Fatalf("probe closed %d times", probe.closed)
			}
		})
	}
}
