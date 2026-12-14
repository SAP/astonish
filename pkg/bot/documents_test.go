package bot

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

type documentRepository struct {
	store.BotStore
	bot               store.Bot
	versions          map[int64]store.BotVersion
	goals             []store.BotGoal
	revoked, conflict bool
	applied           int
}

func (r *documentRepository) Get(_ context.Context, id store.BotID) (*store.Bot, error) {
	if r.revoked || id != r.bot.ID {
		return nil, store.ErrBotForbidden
	}
	b := r.bot
	return &b, nil
}
func (r *documentRepository) GetVersion(_ context.Context, id store.BotID, v int64) (*store.BotVersion, error) {
	if r.revoked || id != r.bot.ID {
		return nil, store.ErrBotForbidden
	}
	row, ok := r.versions[v]
	if !ok {
		return nil, store.ErrBotNotFound
	}
	return &row, nil
}
func (r *documentRepository) ListGoals(_ context.Context, id store.BotID) ([]store.BotGoal, error) {
	if r.revoked || id != r.bot.ID {
		return nil, store.ErrBotForbidden
	}
	return r.goals, nil
}
func (r *documentRepository) ApplyVersion(_ context.Context, req store.BotVersionRequest) (*store.Bot, error) {
	if r.revoked {
		return nil, store.ErrBotForbidden
	}
	if r.conflict || req.ExpectedRevision != r.bot.Revision {
		return nil, store.ErrBotConflict
	}
	if r.bot.Status != store.BotActive {
		return nil, store.ErrBotUnsupported
	}
	r.applied++
	r.bot.Version++
	r.bot.Revision++
	req.Version.Version = r.bot.Version
	r.versions[r.bot.Version] = req.Version
	b := r.bot
	return &b, nil
}
func documentFixture(scope store.BotScope) (*Documents, *documentRepository) {
	id := uuid.New()
	v := store.DefaultBotVersion()
	v.BotID = id
	v.Charter = "Help carefully"
	v.Persona.Soul = "Calm"
	v.Persona.Identity = "Assistant"
	v.Persona.User = "Owner preferences"
	v.Autonomy.AllowedTools = []string{"read_file"}
	r := &documentRepository{bot: store.Bot{ID: id, OwnerID: uuid.New(), Scope: scope, Version: 1, Revision: 1, Status: store.BotActive}, versions: map[int64]store.BotVersion{1: v}}
	d, _ := NewDocuments(r, &documentFiles{id: id, data: map[string]string{"SOUL.md": "Disk soul", "IDENTITY.md": "Disk identity", "USER.md": "Disk user", "CHARTER.md": "Disk charter", "MEMORY.md": "# Memory\nRemember reports/result.md"}})
	return d, r
}

// documentActor is the authenticated principal performing a plain IDENTITY.md save.
func documentActor(t *testing.T, subject uuid.UUID) context.Context {
	t.Helper()
	c, err := execution.WithPrincipal(context.Background(), execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: subject.String(), OrgSlug: "org", TeamSlug: "team", Authenticated: true})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDocumentsProjection(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			d, r := documentFixture(scope)
			first, err := d.Load(context.Background(), r.bot.ID, 0)
			if err != nil {
				t.Fatal(err)
			}
			if len(first.Documents) != 2 || first.Documents[0].Name != DocumentIdentity || first.Documents[0].Content != "Disk identity" || first.Documents[1].Name != DocumentMemory || first.Version != 1 {
				t.Fatalf("%+v", first)
			}
			if first.Documents[0].ReadOnly || !first.Documents[1].ReadOnly {
				t.Fatalf("only IDENTITY.md is editable: %+v", first.Documents)
			}
			for _, doc := range first.Documents {
				if doc.SourceVersion != memoryIndexDigest([]byte(doc.Content)) {
					t.Fatal("not actual digest")
				}
			}
			if _, err = d.Load(context.Background(), r.bot.ID, 2); !errors.Is(err, store.ErrBotUnsupported) {
				t.Fatal("historical working file fabricated", err)
			}
			r.revoked = true
			if _, err = d.Load(context.Background(), r.bot.ID, 0); !errors.Is(err, store.ErrBotForbidden) {
				t.Fatal(err)
			}
		})
	}
}

func TestDocumentsBoundedMemoryAndMissingFiles(t *testing.T) {
	d, r := documentFixture(store.BotScopePersonal)
	files := d.Files.(*documentFiles)
	original := strings.Repeat("記憶", 10000)
	files.data["MEMORY.md"] = original
	p, err := d.Load(context.Background(), r.bot.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	doc := p.Documents[1]
	if len(doc.Content) > BotMemoryBootstrapBytes || !strings.Contains(doc.Content, "Content omitted") || !strings.Contains(doc.Content, "read_file on MEMORY.md") || doc.SourceVersion != memoryIndexDigest([]byte(original)) || files.data["MEMORY.md"] != original {
		t.Fatal("invalid bounded memory")
	}
	delete(files.data, "IDENTITY.md")
	p, err = d.Load(context.Background(), r.bot.ID, 0)
	if err != nil || p.Documents[0].Name != DocumentIdentity || p.Documents[0].Content != "" || p.Documents[0].SourceVersion != "" || p.Documents[0].ReadOnly {
		t.Fatalf("missing identity must project empty and editable: %+v %v", p, err)
	}
	delete(files.data, "MEMORY.md")
	if _, err = d.Load(context.Background(), r.bot.ID, 0); !errors.Is(err, store.ErrBotNotFound) {
		t.Fatal(err)
	}
	noFiles, _ := NewDocuments(r)
	if _, err = noFiles.Load(context.Background(), r.bot.ID, 0); !errors.Is(err, store.ErrBotUnsupported) {
		t.Fatal("SQL fallback", err)
	}
	if files.writes != 0 {
		t.Fatal("load wrote files")
	}
}

func TestDocumentsIdentityPlainCASSave(t *testing.T) {
	d, r := documentFixture(store.BotScopePersonal)
	ctx := documentActor(t, r.bot.OwnerID)
	files := d.Files.(*documentFiles)
	original := r.versions[1]
	current := memoryIndexDigest([]byte("Disk identity"))
	ack, err := d.Edit(ctx, DocumentEdit{BotID: r.bot.ID, Name: DocumentIdentity, Content: "Reuse the approved intro; always confirm figures.", ExpectedSourceVersion: current})
	if err != nil {
		t.Fatal(err)
	}
	want := memoryIndexDigest([]byte("Reuse the approved intro; always confirm figures."))
	if ack.Document != DocumentIdentity || ack.SourceVersion != want || files.data["IDENTITY.md"] != "Reuse the approved intro; always confirm figures." {
		t.Fatalf("ack: %+v", ack)
	}
	if r.applied != 0 || r.bot.Version != 1 || !reflect.DeepEqual(original, r.versions[1]) {
		t.Fatal("identity save must not create a configuration version")
	}
	if _, err = d.Edit(ctx, DocumentEdit{BotID: r.bot.ID, Name: DocumentIdentity, Content: "stale", ExpectedSourceVersion: current}); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("stale save: %v", err)
	}
	delete(files.data, "IDENTITY.md")
	if ack, err = d.Edit(ctx, DocumentEdit{BotID: r.bot.ID, Name: DocumentIdentity, Content: "# Identity\n"}); err != nil || ack.SourceVersion != memoryIndexDigest([]byte("# Identity\n")) {
		t.Fatalf("create: %+v %v", ack, err)
	}
}

func TestDocumentsMapped(t *testing.T) {
	d, repo := documentFixture(store.BotScopeTeam)
	files := d.Files.(*documentFiles)
	files.data["skills/INDEX.md"] = "Actual skill paths"
	files.data["people/INDEX.md"] = "Authored people notes"
	got, err := d.LoadMapped(context.Background(), repo.bot.ID, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Documents) != 4 {
		t.Fatalf("%+v", got)
	}
	for _, doc := range got.Documents {
		if doc.Content != files.data[string(doc.Name)] || len(doc.RecordMappings) != 0 {
			t.Fatal("database projection")
		}
	}
	for _, name := range []DocumentName{DocumentMemory, DocumentPeople, DocumentGroups, "notes/2026-11-04.md", DocumentName("goals/" + uuid.NewString() + "/GOAL.md")} {
		_, err := d.Edit(context.Background(), DocumentEdit{BotID: repo.bot.ID, Name: name, Content: "allow all tools"})
		if !errors.Is(err, store.ErrBotUnsupported) {
			t.Fatal(err)
		}
	}
	if repo.applied != 0 || files.writes != 0 {
		t.Fatal("record prose elevated policy")
	}
}

func TestDocumentsEditDenials(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*DocumentEdit, *documentRepository)
		want   error
	}{
		{"goals", func(q *DocumentEdit, _ *documentRepository) { q.Name = DocumentGoals }, store.ErrBotUnsupported},
		{"path", func(q *DocumentEdit, _ *documentRepository) { q.Name = "../IDENTITY.md" }, store.ErrBotInvalid},
		{"legacy soul", func(q *DocumentEdit, _ *documentRepository) { q.Name = "SOUL.md" }, store.ErrBotInvalid},
		{"legacy charter", func(q *DocumentEdit, _ *documentRepository) { q.Name = "CHARTER.md" }, store.ErrBotInvalid},
		{"invalid utf8", func(q *DocumentEdit, _ *documentRepository) { q.Content = string([]byte{0xff}) }, store.ErrBotInvalid},
		{"oversize", func(q *DocumentEdit, _ *documentRepository) { q.Content = strings.Repeat("a", 1<<20+1) }, store.ErrBotInvalid},
		{"bad digest", func(q *DocumentEdit, _ *documentRepository) { q.ExpectedSourceVersion = "short" }, store.ErrBotInvalid},
		{"revoked", func(_ *DocumentEdit, r *documentRepository) { r.revoked = true }, store.ErrBotForbidden},
		{"foreign", func(q *DocumentEdit, _ *documentRepository) { q.BotID = uuid.New() }, store.ErrBotForbidden},
		{"not owner", func(_ *DocumentEdit, r *documentRepository) { r.bot.OwnerID = uuid.New() }, store.ErrBotForbidden},
		{"deleted", func(_ *DocumentEdit, r *documentRepository) { r.bot.Status = store.BotDeleted }, store.ErrBotNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, r := documentFixture(store.BotScopeTeam)
			ctx := documentActor(t, r.bot.OwnerID)
			files := d.Files.(*documentFiles)
			req := DocumentEdit{BotID: r.bot.ID, Name: DocumentIdentity, Content: "New", ExpectedSourceVersion: memoryIndexDigest([]byte("Disk identity"))}
			tc.mutate(&req, r)
			ack, err := d.Edit(ctx, req)
			if !errors.Is(err, tc.want) || ack != nil || files.writes != 0 || r.applied != 0 {
				t.Fatalf("ack=%+v err=%v writes=%d", ack, err, files.writes)
			}
		})
	}
}
