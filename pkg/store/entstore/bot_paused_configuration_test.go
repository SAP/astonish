package entstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	botdomain "github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestBotPausedStoppedConfiguration(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopeTeam, store.BotScopePersonal} {
		t.Run(string(scope), func(t *testing.T) {
			for _, status := range []store.BotStatus{store.BotPaused, store.BotStopped} {
				t.Run(string(status), func(t *testing.T) {
					repo, ctx, worker, run, lease, _ := botRunFixture(t, scope)
					exerciseBotInactiveConfiguration(t, repo, ctx, worker, run, lease, status)
				})
			}
		})
	}
}

// inactiveConfigurationFiles supplies only the document-read capability exercised
// here. Files are seeded independently of reviewed configuration, not projected
// from SQL. All unrelated BotFiles methods remain intentionally unavailable.
type inactiveConfigurationFiles struct {
	store.BotFiles
	botID store.BotID
	paths map[string]string
	dir   string
}

// Write implements the CAS file save used by the Bot-owned IDENTITY.md.
func (f *inactiveConfigurationFiles) Write(ctx context.Context, id store.BotID, w store.BotFileWrite) (*store.BotFileEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if id != f.botID {
		return nil, store.ErrBotForbidden
	}
	path, exists := f.paths[w.Path]
	if exists {
		old, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(old)
		if w.CreateOnly || hex.EncodeToString(sum[:]) != w.ExpectedSHA256 {
			return nil, store.ErrBotConflict
		}
	} else if !w.CreateOnly {
		return nil, store.ErrBotConflict
	}
	data, err := io.ReadAll(w.Body)
	if err != nil {
		return nil, err
	}
	commit := func() error {
		if !exists {
			path = filepath.Join(f.dir, w.Path)
			f.paths[w.Path] = path
		}
		return os.WriteFile(path, data, 0600)
	}
	if w.BeforeCommit != nil {
		err = w.BeforeCommit(commit)
	} else {
		err = commit()
	}
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	return &store.BotFileEntry{Path: w.Path, Kind: store.BotFileRegular, SizeBytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}, nil
}

func (f *inactiveConfigurationFiles) Open(ctx context.Context, id store.BotID, name string, r store.BotFileRange) (*store.BotFileStream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if id != f.botID {
		return nil, store.ErrBotForbidden
	}
	if err := r.Validate(); err != nil {
		return nil, err
	}
	path, ok := f.paths[name]
	if !ok {
		return nil, store.ErrBotNotFound
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	size := int64(len(data))
	start := min(r.Offset, size)
	end := size
	if r.Length > 0 {
		end = min(start+r.Length, size)
	}
	return &store.BotFileStream{ReadCloser: io.NopCloser(bytes.NewReader(data[start:end])), Entry: store.BotFileEntry{Path: name, Kind: store.BotFileRegular, SizeBytes: size}}, nil
}

// Shared by SQLite and live PostgreSQL tests. Start with an executing Bot so the
// version edit also proves it cannot clear the lifecycle's shutdown barrier.
func exerciseBotInactiveConfiguration(t *testing.T, repo *botRepository, ctx, worker context.Context, run *store.BotRun, lease store.BotLease, status store.BotStatus) {
	t.Helper()
	b, err := repo.Get(ctx, run.BotID)
	if err != nil {
		t.Fatal(err)
	}
	original, err := repo.GetVersion(ctx, b.ID, b.Version)
	if err != nil {
		t.Fatal(err)
	}
	docs, err := botdomain.NewDocuments(repo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := docs.Load(ctx, b.ID, 0); !errors.Is(err, store.ErrBotUnsupported) {
		t.Fatalf("document read without files: %v", err)
	}
	files := &inactiveConfigurationFiles{botID: b.ID, paths: make(map[string]string), dir: t.TempDir()}
	for _, name := range []botdomain.DocumentName{botdomain.DocumentIdentity, botdomain.DocumentMemory} {
		path := filepath.Join(files.dir, string(name))
		if err := os.WriteFile(path, []byte("Retained file: "+string(name)), 0600); err != nil {
			t.Fatal(err)
		}
		files.paths[string(name)] = path
	}
	docs, err = botdomain.NewDocuments(repo, files)
	if err != nil {
		t.Fatal(err)
	}
	// Reviewed configuration edits still go through ApplyVersion and its run barrier.
	charterEdit := func(revision int64, apply func(*store.BotVersion)) (*store.Bot, error) {
		current, err := repo.Get(ctx, b.ID)
		if err != nil {
			return nil, err
		}
		v, err := repo.GetVersion(ctx, b.ID, current.Version)
		if err != nil {
			return nil, err
		}
		next := *v
		apply(&next)
		next.ChangeReason = "Owner correction"
		return repo.ApplyVersion(ctx, store.BotVersionRequest{BotID: b.ID, ExpectedRevision: revision, Version: next})
	}
	setCharter := func(v *store.BotVersion) { v.Charter = "Corrected charter while inactive" }
	if _, err := charterEdit(b.Revision, setCharter); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("executing Bot edit bypassed run barrier: %v", err)
	}
	action := execution.ActionDescriptor{Tool: "send", Effect: execution.EffectSend, Recipient: "alice", Arguments: []byte(`{"body":"review"}`)}
	digest, err := action.Digest()
	if err != nil {
		t.Fatal(err)
	}
	approval, err := repo.RequestApproval(worker, lease, store.BotApproval{BotID: b.ID, RunID: run.ID, Version: b.Version, Action: action, ActionDigest: digest, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	// A persisted schedule is deliberately enabled before lifecycle quiescence.
	var scheduleEnabled func() bool
	switch d := repo.db.(type) {
	case teamBotDB:
		job, err := d.client.ScheduledJob.Create().SetName("configuration").SetSchedule("0 9 * * *").SetMode("bot_trigger").SetStatus("active").SetPayload(map[string]any{"bot_id": b.ID.String()}).Save(ctx)
		if err != nil {
			t.Fatal(err)
		}
		scheduleEnabled = func() bool {
			row, err := d.client.ScheduledJob.Get(ctx, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			return row.Status == "active"
		}
	case personalBotDB:
		job, err := d.client.ScheduledJob.Create().SetName("configuration").SetSchedule("0 9 * * *").SetMode("bot_trigger").SetStatus("active").SetPayload(map[string]any{"bot_id": b.ID.String()}).Save(ctx)
		if err != nil {
			t.Fatal(err)
		}
		scheduleEnabled = func() bool {
			row, err := d.client.ScheduledJob.Get(ctx, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			return row.Status == "active"
		}
	}
	q := store.BotLifecycleRequest{BotID: b.ID, ExpectedRevision: b.Revision, ActorID: b.OwnerID, Reason: "Edit configuration safely"}
	if status == store.BotPaused {
		b, err = repo.Pause(ctx, q)
	} else {
		b, err = repo.Stop(ctx, q)
	}
	if err != nil {
		t.Fatal(err)
	}
	before, err := repo.db.GetBot(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if scheduleEnabled() {
		t.Fatal("lifecycle left schedule enabled")
	}
	if status == store.BotPaused {
		pending, err := repo.db.ReadApproval(ctx, b.ID, approval.ID)
		if err != nil || pending.Status != store.ApprovalPending {
			t.Fatalf("pause did not preserve undecided approval: %+v %v", pending, err)
		}
	}
	ackBot, err := charterEdit(b.Revision, setCharter)
	if err != nil {
		t.Fatal(err)
	}
	if ackBot.ID != b.ID || ackBot.Version != b.Version+1 || ackBot.Revision != b.Revision+1 {
		t.Fatalf("incorrect configuration result: %+v", ackBot)
	}
	after, err := repo.db.GetBot(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Bot.Status != status || after.Fence != before.Fence || !reflect.DeepEqual(after.ActiveRunID, before.ActiveRunID) || after.LastSequence != before.LastSequence+1 {
		t.Fatalf("edit changed lifecycle/barrier: before=%+v after=%+v", before, after)
	}
	projection, err := docs.Load(ctx, b.ID, 0)
	if err != nil || projection.Version != ackBot.Version || projection.Revision != ackBot.Revision || len(projection.Documents) != 2 {
		t.Fatalf("projection: %+v %v", projection, err)
	}
	for _, document := range projection.Documents {
		if document.Content != "Retained file: "+string(document.Name) || len(document.SourceVersion) != 64 {
			t.Fatalf("document was not read from retained file: %+v", document)
		}
	}
	saved, err := repo.GetVersion(ctx, b.ID, ackBot.Version)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Charter != "Corrected charter while inactive" || saved.CreatedBy != b.OwnerID || !reflect.DeepEqual(saved.Autonomy, original.Autonomy) || !reflect.DeepEqual(saved.Triggers, original.Triggers) {
		t.Fatalf("incorrect saved configuration: %+v", saved)
	}
	history, err := repo.GetVersion(ctx, b.ID, original.Version)
	if err != nil || !reflect.DeepEqual(history, original) {
		t.Fatalf("history modified: %+v %v", history, err)
	}
	activities, err := repo.ListActivity(ctx, b.ID, before.LastSequence, 10)
	if err != nil || len(activities) != 1 {
		t.Fatalf("configuration activity: %+v %v", activities, err)
	}
	var payload struct {
		Version int64     `json:"version"`
		Actor   uuid.UUID `json:"actor_id"`
	}
	if err := json.Unmarshal(activities[0].Payload, &payload); err != nil || payload.Version != ackBot.Version || payload.Actor != b.OwnerID {
		t.Fatalf("activity attribution: %+v %v", payload, err)
	}
	oldApproval, err := repo.db.ReadApproval(ctx, b.ID, approval.ID)
	if err != nil || oldApproval.Status != store.ApprovalRevoked {
		t.Fatalf("old approval not revoked: %+v %v", oldApproval, err)
	}
	if _, err := repo.DecideApproval(ctx, store.BotApprovalDecision{BotID: b.ID, ApprovalID: approval.ID, ActorID: b.OwnerID, ActionDigest: digest, Status: store.ApprovalApproved}); err == nil {
		t.Fatal("obsolete approval accepted")
	}
	if _, err := charterEdit(b.Revision, setCharter); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("stale version edit: %v", err)
	}
	mutations := []struct {
		name  string
		apply func(*store.BotVersion)
	}{
		{"authority", func(v *store.BotVersion) { v.Autonomy.CanPublish = !v.Autonomy.CanPublish }},
		{"trigger", func(v *store.BotVersion) {
			v.Triggers = []store.TriggerSpec{{ID: uuid.New(), Kind: store.TriggerCron, Enabled: true, Cron: "0 9 * * *"}}
		}},
	}
	for _, mutation := range mutations {
		next := *saved
		mutation.apply(&next)
		if _, err := repo.ApplyVersion(ctx, store.BotVersionRequest{BotID: b.ID, ExpectedRevision: ackBot.Revision, Version: next}); !errors.Is(err, store.ErrBotForbidden) {
			t.Fatalf("%s policy edit: %v", mutation.name, err)
		}
	}
	if scheduleEnabled() {
		t.Fatal("configuration edit re-enabled schedule")
	}
	if _, err := repo.RequestRun(ctx, store.BotRunRequest{BotID: b.ID, Version: ackBot.Version, Trigger: store.TriggerManual, IdempotencyKey: "after-edit", Instructions: "Do not execute"}); err == nil {
		t.Fatal("inactive Bot accepted run")
	}
	if err := repo.CommitRun(worker, store.BotRunCommit{Lease: lease, Status: store.RunSucceeded, Report: store.BotReport{Summary: "stale"}}); err == nil {
		t.Fatal("stale worker committed")
	}
	runs, err := repo.ListRuns(ctx, b.ID, store.BotPage{})
	if err != nil || len(runs) != 1 || runs[0].Status != store.RunInterrupted {
		t.Fatalf("edit executed work: %+v %v", runs, err)
	}
	// The Bot-owned IDENTITY.md is a plain CAS file save on an inactive Bot:
	// no configuration version, revision bump or schedule change.
	identity := projection.Documents[0]
	identityAck, err := docs.Edit(ctx, botdomain.DocumentEdit{BotID: b.ID, Name: botdomain.DocumentIdentity, Content: "Patient and precise", ExpectedSourceVersion: identity.SourceVersion})
	if err != nil {
		t.Fatal(err)
	}
	current, err := repo.Get(ctx, b.ID)
	if err != nil || current.Version != ackBot.Version || current.Revision != ackBot.Revision || identityAck.Document != botdomain.DocumentIdentity || len(identityAck.SourceVersion) != 64 {
		t.Fatalf("identity save changed configuration: %+v %+v %v", current, identityAck, err)
	}
	if data, err := os.ReadFile(files.paths[string(botdomain.DocumentIdentity)]); err != nil || string(data) != "Patient and precise" {
		t.Fatalf("identity bytes: %q %v", data, err)
	}
	if _, err := docs.Edit(ctx, botdomain.DocumentEdit{BotID: b.ID, Name: botdomain.DocumentIdentity, Content: "stale", ExpectedSourceVersion: identity.SourceVersion}); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("stale identity save: %v", err)
	}
	if scheduleEnabled() {
		t.Fatal("identity save re-enabled schedule")
	}
	if _, err := repo.BeginDelete(ctx, store.BotLifecycleRequest{BotID: b.ID, ExpectedRevision: ackBot.Revision, ActorID: b.OwnerID, Reason: "Done"}); err != nil {
		t.Fatal(err)
	}
	if _, err := docs.Edit(ctx, botdomain.DocumentEdit{BotID: b.ID, Name: botdomain.DocumentIdentity, Content: "after delete", ExpectedSourceVersion: identityAck.SourceVersion}); err == nil {
		t.Fatal("deleted Bot identity save accepted")
	}
}
