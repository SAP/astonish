package sandbox

import (
	"errors"
	"testing"

	"github.com/SAP/astonish/pkg/store"
)

func TestDecodeBotHomeFileLine(t *testing.T) {
	for _, tc := range []struct {
		name, wire string
		want       error
		valid      bool
	}{
		{"missing", `{"error":{"code":"not_found"}}`, store.ErrBotNotFound, false},
		{"forbidden", `{"error":{"code":"forbidden"}}`, store.ErrBotForbidden, false},
		{"failed", `{"error":{"code":"failed"}}`, nil, false},
		{"conflict", `{"error":{"code":"conflict"}}`, store.ErrBotConflict, false},
		{"unknown", `{"error":{"code":"ENOENT"}}`, nil, false},
		{"null error", `{"error":null}`, nil, false},
		{"empty error", `{"error":{}}`, nil, false},
		{"mixed", `{"error":{"code":"not_found"},"path":"x"}`, nil, false},
		{"malformed", `{"error":`, nil, false},
		{"null", `null`, nil, false},
		{"array", `[]`, nil, false},
		{"entry", `{"path":"SOUL.md","size_bytes":2}`, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var entry store.BotFileEntry
			err := DecodeBotHomeFileLine([]byte(tc.wire), &entry)
			if tc.valid {
				if err != nil || entry.Path != "SOUL.md" {
					t.Fatalf("entry=%+v err=%v", entry, err)
				}
				return
			}
			if err == nil {
				t.Fatal("invalid/error response accepted")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
			if tc.want == nil && errors.Is(err, store.ErrBotNotFound) {
				t.Fatal("non-missing error misclassified")
			}
		})
	}
}

func TestBotHomeFileProtocolDefinitiveCapability(t *testing.T) {
	var capability interface{ HomePrerequisiteDefinitive() bool }
	var ready BotHomeFileCommitReady
	err := DecodeBotHomeFileLine([]byte(`{"ready":true}`), &ready)
	if !errors.As(errors.Join(errors.New("transport"), err), &capability) || !capability.HomePrerequisiteDefinitive() {
		t.Fatalf("typed protocol failure lost classification: %v", err)
	}
	capability = nil
	if errors.As(errors.New(ErrBotHomeFileProtocol.Error()), &capability) {
		t.Fatal("diagnostic string supplied definitive capability")
	}
}

func TestBotHomeFileCommitFrame(t *testing.T) {
	for _, wire := range []string{`{"ready":true}`, `{"path":"proof.txt"}`, `{}`, `{"commit":false}`, `{"commit":true,"path":"proof.txt"}`, `{"commit":null}`} {
		var ready BotHomeFileCommitReady
		if err := DecodeBotHomeFileLine([]byte(wire), &ready); !errors.Is(err, ErrBotHomeFileProtocol) {
			t.Fatalf("accepted unrelated frame %s: %v", wire, err)
		}
	}
	var ready BotHomeFileCommitReady
	if err := DecodeBotHomeFileLine([]byte(`{"commit":true}`), &ready); err != nil || !ready.Commit {
		t.Fatalf("valid commit rejected: %v", err)
	}
	if err := DecodeBotHomeFileLine([]byte(`{"error":{"code":"conflict"}}`), &ready); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("conflict lost: %v", err)
	}
}
