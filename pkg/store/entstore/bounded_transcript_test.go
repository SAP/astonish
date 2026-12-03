package entstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	adksession "google.golang.org/adk/session"
)

type boundedTranscriptFixture struct {
	reader store.BoundedTranscriptReader
	append func(string, map[string]any) int64
}

func boundedFixture(t *testing.T, team bool) boundedTranscriptFixture {
	t.Helper()
	ctx := context.Background()
	owner := "11111111-1111-1111-1111-111111111111"
	if team {
		s := &teamSessionStore{client: newTeamClient(t)}
		for _, id := range []string{"history", "other", "empty"} {
			if _, err := s.Create(ctx, &adksession.CreateRequest{AppName: "astonish", UserID: owner, SessionID: id}); err != nil {
				t.Fatal(err)
			}
		}
		return boundedTranscriptFixture{s, func(id string, data map[string]any) int64 {
			row, err := s.client.SessionEvent.Create().SetSessionID(id).SetEventData(data).Save(ctx)
			if err != nil {
				t.Fatal(err)
			}
			return row.ID
		}}
	}
	s := &personalSessionStore{client: newPersonalClient(t)}
	for _, id := range []string{"history", "other", "empty"} {
		if _, err := s.Create(ctx, &adksession.CreateRequest{AppName: "astonish", UserID: owner, SessionID: id}); err != nil {
			t.Fatal(err)
		}
	}
	return boundedTranscriptFixture{s, func(id string, data map[string]any) int64 {
		row, err := s.client.SessionEvent.Create().SetSessionID(id).SetEventData(data).Save(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return int64(row.ID)
	}}
}

func boundedRead(t *testing.T, f boundedTranscriptFixture, id string, q store.TranscriptPageRequest) *store.TranscriptPage {
	t.Helper()
	p, err := f.reader.ReadTranscriptPage(context.Background(), "astonish", "11111111-1111-1111-1111-111111111111", id, q)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBoundedTranscriptSelectsBeforeDecode(t *testing.T) {
	for _, team := range []bool{false, true} {
		t.Run(fmt.Sprint(team), func(t *testing.T) {
			f := boundedFixture(t, team)
			// Corrupt history is not hydrated by recent selection; foreign rows excluded.
			for n := 0; n < 300; n++ {
				f.append("history", map[string]any{"id": []string{"corrupt"}})
			}
			first := f.append("history", map[string]any{"id": "first"})
			f.append("other", map[string]any{"id": []string{"foreign-corrupt"}})
			last := f.append("history", map[string]any{"id": "last"})
			q := store.TranscriptPageRequest{Direction: store.TranscriptDescending, Limit: 2, MaxBytes: 4096}
			p := boundedRead(t, f, "history", q)
			if !p.HasMore || p.ByteLimitReached || len(p.Events) != 2 || p.Events[0].Cursor != first || p.Events[1].Cursor != last || p.Next != first || p.Through != last {
				t.Fatalf("page %#v", p)
			}
			// In ascending mode a corrupt sentinel must likewise remain unhydrated.
			q.After = first - 1
			q.Limit = 2
			q.Direction = store.TranscriptAscending
			f.append("history", map[string]any{"id": []string{"sentinel"}})
			p = boundedRead(t, f, "history", q)
			if !p.HasMore || len(p.Events) != 2 {
				t.Fatalf("sentinel page %#v", p)
			}
		})
	}
}

func TestBoundedTranscriptFrozenCursor(t *testing.T) {
	for _, team := range []bool{false, true} {
		t.Run(fmt.Sprint(team), func(t *testing.T) {
			f := boundedFixture(t, team)
			one := f.append("history", map[string]any{"id": "one"})
			two := f.append("history", map[string]any{"id": "two"})
			q := store.TranscriptPageRequest{Direction: store.TranscriptAscending, Limit: 1, MaxBytes: 4096}
			p := boundedRead(t, f, "history", q)
			if p.Through != two || p.Next != one || !p.HasMore {
				t.Fatalf("first %#v", p)
			}
			f.append("history", map[string]any{"id": "late"})
			q.After = p.Next
			q.Through = &p.Through
			p = boundedRead(t, f, "history", q)
			if p.Through != two || p.Next != two || p.HasMore || len(p.Events) != 1 {
				t.Fatalf("frozen %#v", p)
			}
			q.After = 0
			q.Through = nil
			empty := boundedRead(t, f, "empty", q)
			f.append("empty", map[string]any{"id": "late-empty"})
			q.Through = &empty.Through
			if p := boundedRead(t, f, "empty", q); len(p.Events) != 0 || p.HasMore || p.Through != 0 {
				t.Fatalf("empty freeze %#v", p)
			}
		})
	}
}

func TestBoundedTranscriptByteLimitAndCorruptSelectedEvent(t *testing.T) {
	for _, team := range []bool{false, true} {
		t.Run(fmt.Sprint(team), func(t *testing.T) {
			f := boundedFixture(t, team)
			first := f.append("history", map[string]any{"id": "small"})
			f.append("history", map[string]any{"id": strings.Repeat("x", 10000)})
			q := store.TranscriptPageRequest{Direction: store.TranscriptAscending, Limit: 2, MaxBytes: 4096}
			p := boundedRead(t, f, "history", q)
			if len(p.Events) != 1 || !p.ByteLimitReached || !p.HasMore || p.Next != first {
				t.Fatalf("byte limit %#v", p)
			}
			q.After = first
			p = boundedRead(t, f, "history", q)
			if len(p.Events) != 0 || !p.ByteLimitReached || p.Next != first {
				t.Fatalf("oversize %#v", p)
			}
			bad := f.append("history", map[string]any{"id": []string{"bad"}})
			q.After = bad - 1
			if _, err := f.reader.ReadTranscriptPage(context.Background(), "astonish", "11111111-1111-1111-1111-111111111111", "history", q); err == nil {
				t.Fatal("corrupt selected row silently omitted")
			}
		})
	}
}

func TestBoundedTranscriptScopeAndValidation(t *testing.T) {
	for _, team := range []bool{false, true} {
		t.Run(fmt.Sprint(team), func(t *testing.T) {
			f := boundedFixture(t, team)
			f.append("history", map[string]any{"id": []string{"must-not-decode"}})
			q := store.TranscriptPageRequest{Direction: store.TranscriptAscending, Limit: 1, MaxBytes: 4096}
			for _, scope := range [][2]string{{"wrong", "11111111-1111-1111-1111-111111111111"}, {"astonish", ""}, {"astonish", "22222222-2222-2222-2222-222222222222"}} {
				_, err := f.reader.ReadTranscriptPage(context.Background(), scope[0], scope[1], "history", q)
				if !errors.Is(err, store.ErrBotForbidden) {
					t.Fatalf("scope %v: %v", scope, err)
				}
			}
			for _, mutate := range []func(*store.TranscriptPageRequest){func(q *store.TranscriptPageRequest) { q.Limit = 0 }, func(q *store.TranscriptPageRequest) { q.Limit = 201 }, func(q *store.TranscriptPageRequest) { q.After = -1 }, func(q *store.TranscriptPageRequest) { q.Direction = "unknown" }, func(q *store.TranscriptPageRequest) { q.MaxBytes = 0 }, func(q *store.TranscriptPageRequest) { q.MaxBytes = store.BotKnowledgeExtractionMaxInputBytes + 1 }, func(q *store.TranscriptPageRequest) { q.After = 1; zero := int64(0); q.Through = &zero }} {
				bad := q
				mutate(&bad)
				if _, err := f.reader.ReadTranscriptPage(context.Background(), "astonish", "11111111-1111-1111-1111-111111111111", "history", bad); !errors.Is(err, store.ErrBotInvalid) {
					t.Fatal("invalid request", err)
				}
			}
		})
	}
}
