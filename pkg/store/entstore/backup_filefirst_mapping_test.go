package entstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/backup"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	adksession "google.golang.org/adk/session"
)

func TestBackupFileFirstMappingArtifactRegistry(t *testing.T) {
	r, owner, worker, q := artifactFixture(t, store.BotScopePersonal)
	a, err := r.CommitArtifact(worker, q)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := r.db.GetBot(owner, a.BotID)
	if err != nil {
		t.Fatal(err)
	}
	next := *a.ContentRef
	next.Scope.OrgID = "destination"
	next.Scope.OwnerID = uuid.NewString()
	state := &fileFirstRestoreState{mapping: newFileFirstMapping(), homes: map[store.BotID]fileFirstBot{a.BotID: {Bot: store.Bot{Home: store.BotHomeBinding{ID: uuid.New()}, HomeSessionID: uuid.New()}}}}
	state.mapping.refs[*a.ContentRef] = next
	row := map[string]any{"id": a.BotID.String(), "data": rec.Metadata}
	if err = mapFileFirstRow("bots", row, state); err != nil {
		t.Fatal(err)
	}
	data, err := backupDocument(row, "data")
	if err != nil {
		t.Fatal(err)
	}
	registry, err := readBotArtifacts(a.BotID, data)
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range registry.Entries {
		if *got.ContentRef != next || got.HomeID != state.homes[a.BotID].Bot.Home.ID || got.ReviewState != store.BotArtifactReviewUnverified {
			t.Fatal("restore did not remap data-only artifact")
		}
	}
	if data["create_hash"] != rec.Metadata["create_hash"] {
		t.Fatal("unrelated metadata lost")
	}
	payload, err := json.Marshal(a.Ready())
	if err != nil {
		t.Fatal(err)
	}
	body := botActivityContent{Activity: store.BotActivity{BotID: a.BotID, Kind: store.BotActivityReport, Payload: payload}}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	mapped, err := mapFileFirstBody(botBackupObject{Codec: botBackupActivity}, raw, state.mapping.refs)
	if err != nil {
		t.Fatal(err)
	}
	mapped, err = remapReadyBody(botBackupActivity, mapped, state.homes)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(mapped, &body); err != nil {
		t.Fatal(err)
	}
	var ready store.BotArtifactReady
	if err = json.Unmarshal(body.Activity.Payload, &ready); err != nil {
		t.Fatal(err)
	}
	if ready.Validate() != nil || ready.HomeID != state.homes[a.BotID].Bot.Home.ID || ready.HomeSessionID != state.homes[a.BotID].Bot.HomeSessionID || *ready.Artifact.ContentRef != next || ready.ReviewState != store.BotArtifactReviewUnverified {
		t.Fatal("ready projection not remapped")
	}
	sessionBody := botSessionEventContent{BotID: a.BotID, Event: &adksession.Event{ID: a.Ready().EventID}}
	sessionBody.Event.Actions.StateDelta = map[string]any{store.BotArtifactReadyKey: a.Ready()}
	raw, err = json.Marshal(sessionBody)
	if err != nil {
		t.Fatal(err)
	}
	mapped, err = mapFileFirstBody(botBackupObject{Codec: botBackupSession}, raw, state.mapping.refs)
	if err != nil {
		t.Fatal(err)
	}
	mapped, err = remapReadyBody(botBackupSession, mapped, state.homes)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(mapped, &sessionBody); err != nil {
		t.Fatal(err)
	}
	if err = botBackupDecodeValue(sessionBody.Event.Actions.StateDelta[store.BotArtifactReadyKey], &ready); err != nil {
		t.Fatal(err)
	}
	if ready.Validate() != nil || ready.HomeID != state.homes[a.BotID].Bot.Home.ID || *ready.Artifact.ContentRef != next {
		t.Fatal("session ready projection not remapped")
	}
	// SQL runtime bodies are Chat maps, not the retained container above.
	eventMap, err := adkEventToMap(&adksession.Event{ID: a.Ready().EventID})
	if err != nil {
		t.Fatal(err)
	}
	eventMap["Actions"] = map[string]any{"StateDelta": map[string]any{store.BotArtifactReadyKey: a.Ready(), "private": "retained"}}
	raw, err = json.Marshal(eventMap)
	if err != nil {
		t.Fatal(err)
	}
	inline := &botSessionEventRecord{BotID: a.BotID, botRuntimeInline: runtimeInline(raw)}
	inline.Scope = a.ContentRef.Scope
	state.mapping.scopes[inline.Scope] = next.Scope
	if err = mapFileFirstInline(inline, state.mapping); err != nil {
		t.Fatal(err)
	}
	if err = remapReadyHome(inline, state); err != nil {
		t.Fatal(err)
	}
	if err = validateRuntimePayload(inline.botRuntimeInline); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(inline.Inline, &eventMap); err != nil {
		t.Fatal(err)
	}
	decodedEvent, err := eventDataToADKEvent(eventMap)
	if err != nil {
		t.Fatal(err)
	}
	if err = botBackupDecodeValue(decodedEvent.Actions.StateDelta[store.BotArtifactReadyKey], &ready); err != nil {
		t.Fatal(err)
	}
	if ready.Validate() != nil || ready.HomeID != state.homes[a.BotID].Bot.Home.ID || *ready.Artifact.ContentRef != next || decodedEvent.Actions.StateDelta["private"] != "retained" || inline.Scope != next.Scope {
		t.Fatal("inline ready projection or opaque Chat state not preserved")
	}
}

func TestBackupFileFirstMappingAdmissionScrubAndRerestore(t *testing.T) {
	r, owner, worker, lease, home := executorFixture(t, store.BotScopeTeam)
	if _, err := r.ReserveBotRunExecutor(worker, lease, home); err != nil {
		t.Fatal(err)
	}
	rec, _, err := r.db.(botExecutorDB).readExecutorRecord(owner, lease.BotID, lease.RunID)
	if err != nil {
		t.Fatal(err)
	}
	target := home
	target.StorageKey = "first-destination"
	target.Revision++
	a := botRestoredHomeAdmission{Version: 1, Source: home, Target: target}
	if err := holdRestoredBotExecutors(&rec.Control); err != nil {
		t.Fatal(err)
	}
	rec.Control.RestoredExecutorAdmissions = map[int64]botRestoredHomeAdmission{lease.Fence: a}
	encoded, err := encodeRuntimeRecord(rec)
	if err != nil {
		t.Fatal(err)
	}
	row := map[string]any{"id": lease.RunID.String(), "bot_id": lease.BotID.String(), "fence": lease.Fence, "data": encoded}
	next := target
	next.StorageKey = "second-destination"
	next.Revision++
	state := &fileFirstRestoreState{mapping: newFileFirstMapping(), admissions: map[store.BotID]botRestoredHomeAdmission{lease.BotID: {Version: 1, Source: target, Target: next}}}
	if err := quiesceFileFirstRestoreRow("bot_runs", row, state); err != nil {
		t.Fatal(err)
	}
	data, err := restoredBotDocument(row["data"])
	if err != nil {
		t.Fatal(err)
	}
	restored, _, err := decodeExecutorRecord(data)
	if err != nil {
		t.Fatal(err)
	}
	admission := restored.Control.RestoredExecutorAdmissions[lease.Fence]
	if admission.Source != home || admission.Target != next || restored.Control.Executors[lease.Fence].Reservation.Home != home {
		t.Fatal("re-restore rewrote source or reused destination")
	}
	if err := holdRestoredExecutorRow(row); err != nil {
		t.Fatal(err)
	}
	data, _ = restoredBotDocument(row["data"])
	restored, _, err = decodeExecutorRecord(data)
	if err != nil || len(restored.Control.RestoredExecutorAdmissions) != 0 {
		t.Fatal("legacy hold kept imported admissions", err)
	}
	for _, legacy := range []bool{false, true} {
		root := map[string]any{"fence": int64(1), "revision": int64(1), "status": string(store.BotPaused), "data": map[string]any{botRestoredHomeAdmissionKey: a, "preserved": "yes"}}
		if legacy {
			err = quiesceRestoredBotRow("bots", root)
		} else {
			err = mapFileFirstRow("bots", root, state)
		}
		if err != nil {
			t.Fatal(err)
		}
		metadata, _ := restoredBotDocument(root["data"])
		if _, ok := metadata[botRestoredHomeAdmissionKey]; ok {
			t.Fatal("import retained forged root admission")
		}
		if metadata["preserved"] != "yes" {
			t.Fatal("scrub dropped unrelated metadata")
		}
	}
	for _, imported := range []any{a, nil, "malformed", botRestoredHomeAdmission{Version: 99, Source: home, Target: target}} {
		for _, trusted := range []bool{false, true} {
			root := map[string]any{"id": lease.BotID.String(), "fence": int64(1), "revision": int64(1), "data": map[string]any{botRestoredHomeAdmissionKey: imported}}
			fresh := botRestoredHomeAdmission{Version: 1, Source: target, Target: next}
			destination := &fileFirstRestoreState{
				mapping:    newFileFirstMapping(),
				homes:      map[store.BotID]fileFirstBot{lease.BotID: {Bot: store.Bot{ID: lease.BotID, Home: next}, Selection: botContentHomeSelection{Home: next}}},
				admissions: map[store.BotID]botRestoredHomeAdmission{},
			}
			if trusted {
				destination.admissions[lease.BotID] = fresh
			}
			if err := mapFileFirstRow("bots", root, destination); err != nil {
				t.Fatal(err)
			}
			if err := quiesceFileFirstRestoreRow("bots", root, destination); err != nil {
				t.Fatal(err)
			}
			metadata, err := backupDocument(root, "data")
			if err != nil {
				t.Fatal(err)
			}
			if err := validateFileFirstRootMetadata(metadata); err != nil {
				t.Fatal("re-restored metadata cannot be re-exported", err)
			}
			value, ok := metadata[botRestoredHomeAdmissionKey]
			if ok != trusted {
				t.Fatal("imported root admission conferred authority")
			}
			if trusted {
				var got botRestoredHomeAdmission
				if err := botBackupDecodeValue(value, &got); err != nil || got != fresh {
					t.Fatal("re-restore retained source archive authority instead of current destination", err)
				}
				if !trustedRestoredHomeAdmission(&botStoredRecord{Bot: store.Bot{Home: next}, Metadata: metadata}) {
					t.Fatal("fresh destination evidence is not trusted")
				}
			}
		}
	}
}

func TestBackupFileFirstMappingIdentityPreservesSQLBytes(t *testing.T) {
	_, _, db, _ := fileFirstExportFixture(t, "personal")
	var definition string
	if err := db.QueryRow("SELECT definition FROM bot_versions").Scan(&definition); err != nil {
		t.Fatal(err)
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, []byte(definition), "", "  "); err != nil {
		t.Fatal(err)
	}
	data, err := backupDocument(map[string]any{"definition": definition}, "definition")
	if err != nil {
		t.Fatal(err)
	}
	_, ref, _, err := homeRecordEnvelope(botHomeConfigurationRecord{kind: botHomeVersion, data: data})
	if err != nil || ref == nil {
		t.Fatal("missing content reference", err)
	}
	state := &fileFirstRestoreState{mapping: newFileFirstMapping()}
	state.mapping.refs[*ref] = *ref
	row := map[string]any{"definition": pretty.String(), "content_hash": "unchanged"}
	if err := mapFileFirstRow("bot_versions", row, state); err != nil {
		t.Fatal(err)
	}
	if row["definition"] != pretty.String() || row["content_hash"] != "unchanged" {
		t.Fatal("identity mapping rewrote immutable SQL bytes")
	}
}

func TestBackupFileFirstMappingClosure(t *testing.T) {
	archive, _, refs := botRestoreFixture(t) // source has already been closed and removed
	old := refs[0].Scope
	next := old
	next.OrgID, next.TeamID, next.OwnerID = "mapped-org", "mapped-team", uuid.NewString()
	state := &fileFirstRestoreState{mapping: &fileFirstMapping{scopes: map[store.BotContentScope]store.BotContentScope{old: next}, refs: map[store.BotContentRef]store.BotContentRef{}, paths: map[store.BotContentRef]string{}}}
	root := t.TempDir()
	if err := mapFileFirstContent(t.Context(), archive, root, t.TempDir(), state, nil, backup.Scope{Kind: "team", OrgSlug: old.OrgID, TeamSlug: old.TeamID}, PlatformRestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	disk, err := newBotDiskContent(root, next)
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	for n, ref := range refs {
		mapped, ok := state.mapping.refs[ref]
		if !ok || mapped.Scope != next || mapped.Key != ref.Key {
			t.Fatal("lost mapped identity")
		}
		stream, err := disk.Open(t.Context(), mapped, store.BotFileRange{})
		if err != nil {
			t.Fatal(err)
		}
		inv, err := newBotBackupInventory([]store.BotContentScope{next})
		if err != nil {
			t.Fatal(err)
		}
		codec := botBackupLeaf
		if n == 0 {
			codec = botBackupRun
		}
		if n == 1 {
			codec = botBackupActivity
		}
		if err = inv.children(botBackupObject{Ref: mapped, Codec: codec}, stream); err != nil {
			t.Fatal(err)
		}
		if _, err = io.Copy(io.Discard, stream); err != nil {
			t.Fatal(err)
		}
		if err = stream.Close(); err != nil {
			t.Fatal(err)
		}
		if n < 2 {
			if mapped.SHA256 == ref.SHA256 || len(inv.objects) != 1 || inv.objects[0].Ref != state.mapping.refs[refs[3]] {
				t.Fatal("parent was not rehashed around mapped child")
			}
		} else if mapped.SHA256 != ref.SHA256 || mapped.SizeBytes != ref.SizeBytes {
			t.Fatal("leaf bytes changed")
		}
	}
}

func TestBackupFileFirstMappingRunAuthorityAndOpaqueContent(t *testing.T) {
	old := botFileTestScope()
	root := t.TempDir()
	codec := newBotContentCodec(root, old)
	owner := uuid.New()
	v := botStoredRun{Run: store.BotRun{ID: uuid.New(), BotID: old.BotID, Version: 1, Status: store.RunPartial, Lease: store.BotLease{WorkerID: "old-worker", ExpiresAt: time.Now().Add(time.Hour)}, Checkpoint: json.RawMessage(`{ "target": "org", "arguments": {"owner": "team"} }`)}, ExternalAdmissionValidated: true, SkillAdmissionOwner: &owner}
	v.Run.MandateRef = &store.BotMandateRef{}
	v.Run.CallerCeiling = &execution.BotCallerCeiling{}
	v.ProgressOwnerContinuation = &botProgressOwnerContinuation{BotRevision: 3, CheckpointRevision: 2}
	v.ProgressQuota = &mandateRunUsage{Tools: 9}
	row, err := codec.encodeRun(t.Context(), v)
	if err != nil {
		t.Fatal(err)
	}
	var original botRunRecord
	if err = decodeBotRecord(row, &original); err != nil {
		t.Fatal(err)
	}
	nextScope := old
	nextScope.OrgID = "mapped"
	state := &fileFirstRestoreState{mapping: newFileFirstMapping()}
	state.mapping.scopes[old] = nextScope
	sqlRow := map[string]any{"data": row}
	if err = mapFileFirstRow("bot_runs", sqlRow, state); err != nil {
		t.Fatal(err)
	}
	data, err := backupDocument(sqlRow, "data")
	if err != nil {
		t.Fatal(err)
	}
	var mapped botRunRecord
	if err = decodeBotRecord(data, &mapped); err != nil {
		t.Fatal(err)
	}
	if mapped.Control.ExternalAdmissionValidated || mapped.Control.SkillAdmissionOwner != nil || mapped.Control.MandateRef != nil || mapped.Control.CallerCeiling != nil || mapped.Control.ProgressOwnerContinuation != nil || mapped.Control.ProgressQuota != nil || mapped.Control.Lease.WorkerID != "" || !mapped.Control.Lease.ExpiresAt.IsZero() {
		t.Fatal("restored live authority")
	}
	hydrated, err := newBotContentCodec(t.TempDir(), nextScope).decodeRun(context.Background(), old.BotID, data)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(hydrated.Run.Checkpoint, v.Run.Checkpoint) {
		t.Fatal("action/checkpoint JSON rewritten")
	}
}

func TestBackupFileFirstMappingOpaquePayload(t *testing.T) {
	old := botFileTestScope()
	ref := store.BotContentRef{Scope: old}
	next := ref
	next.Scope.OrgID = "mapped"
	checkpoint := []byte(`{ "scope": "org", "arguments":{"owner":"team"} }`)
	body := botRunContent{Format: botDiskRecordFormat, Checkpoint: checkpoint, Stored: botStoredRun{Run: store.BotRun{BotID: old.BotID, Report: store.BotReport{Summary: "org/team", Artifacts: []store.BotArtifact{{ContentRef: &ref}}}}}}
	raw, _ := json.Marshal(body)
	updated, err := mapFileFirstBody(botBackupObject{Codec: botBackupRun}, raw, map[store.BotContentRef]store.BotContentRef{ref: next})
	if err != nil {
		t.Fatal(err)
	}
	var got botRunContent
	if err = json.Unmarshal(updated, &got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Checkpoint, checkpoint) || got.Stored.Run.Report.Summary != "org/team" || *got.Stored.Run.Report.Artifacts[0].ContentRef != next {
		t.Fatal("opaque content changed or typed edge not mapped")
	}
	if _, err = mapFileFirstBody(botBackupObject{Codec: botBackupRun}, raw, nil); err == nil {
		t.Fatal("missing closure accepted")
	}
}

func TestBackupFileFirstMappingRetainedParent(t *testing.T) {
	old := botFileTestScope()
	next := old
	next.OrgID = "mapped"
	next.TeamID = "mapped-team"
	next.OwnerID = uuid.NewString()
	stage := old
	stage.TeamID = personalSchemaName(old.OwnerID)
	mappedStage := next
	mappedStage.TeamID = personalSchemaName(next.OwnerID)
	disk, err := newBotDiskContent(t.TempDir(), stage)
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	leaf, err := disk.Put(t.Context(), store.BotContentArtifact, 1, 4, strings.NewReader("leaf"), contentHomeCommit)
	if err != nil {
		t.Fatal(err)
	}
	body := botRunContent{Format: botRuntimeRecordFormat, Stored: botStoredRun{Run: store.BotRun{BotID: old.BotID, Report: store.BotReport{Artifacts: []store.BotArtifact{{ContentRef: leaf, SHA256: leaf.SHA256, SizeBytes: leaf.SizeBytes}}}}}}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	parent := store.BotContentRef{Format: store.BotContentFormatVersion, Scope: old, Kind: store.BotContentCheckpoint, Revision: 1, Key: fmt.Sprintf("content-v1/checkpoint-1-%s", strings.ReplaceAll(uuid.NewString(), "-", "")), SizeBytes: int64(len(raw)), SHA256: hex.EncodeToString(sum[:])}
	archive := filepath.Join(t.TempDir(), "content")
	err = exportBotFileContent(t.Context(), archive, botFileBackupExportOptions{Scopes: []store.BotContentScope{old, stage}, Compression: backup.CompressionNone, Fence: func(_ context.Context, f func() error) error { return f() }, Collect: func(_ context.Context, i *botBackupInventory) error {
		return i.add(botBackupObject{Ref: parent, Codec: botBackupRun})
	}, Open: func(ctx context.Context, r store.BotContentRef) (*store.BotFileStream, error) {
		if r == parent {
			return &store.BotFileStream{ReadCloser: io.NopCloser(bytes.NewReader(raw))}, nil
		}
		return disk.Open(ctx, r, store.BotFileRange{})
	}})
	if err != nil {
		t.Fatal(err)
	}
	backend := &fileFirstRestoreTestBackend{fileFirstTestBackend: &fileFirstTestBackend{contentHomeBackend: &contentHomeBackend{objects: map[string][]byte{parent.Key: raw}}}}
	binding := sandbox.BotHomeBinding{Scope: sandbox.BotHomeScope{OrgID: next.OrgID, TeamID: next.TeamID, UserID: next.OwnerID, BotID: next.BotID.String()}, Backend: sandbox.BackendKindDocker, Ref: "fresh"}
	state := &fileFirstRestoreState{homes: map[store.BotID]fileFirstBot{old.BotID: {Selection: botContentHomeSelection{Binding: binding}}}, mapping: &fileFirstMapping{scopes: map[store.BotContentScope]store.BotContentScope{old: next, stage: mappedStage}, refs: map[store.BotContentRef]store.BotContentRef{}, paths: map[store.BotContentRef]string{}}}
	if err = mapFileFirstContent(t.Context(), archive, t.TempDir(), t.TempDir(), state, backend, backup.Scope{Kind: "personal", OrgSlug: old.OrgID, UserID: old.OwnerID}, PlatformRestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	mapped := state.mapping.refs[parent]
	if mapped.Scope != next || mapped.Key == parent.Key || mapped.SHA256 == parent.SHA256 {
		t.Fatal("retained parent not republished")
	}
	var got botRunContent
	if err = json.Unmarshal(backend.objects[mapped.Key], &got); err != nil {
		t.Fatal(err)
	}
	if *got.Stored.Run.Report.Artifacts[0].ContentRef != state.mapping.refs[*leaf] {
		t.Fatal("staged child edge not mapped")
	}
}

func TestBackupFileFirstMappingIndependentOwnership(t *testing.T) {
	owner := uuid.NewString()
	for _, personal := range []bool{false, true} {
		scope := backup.Scope{Kind: "team", OrgSlug: "source", TeamSlug: "team"}
		content := store.BotContentScope{OrgID: scope.OrgSlug, TeamID: scope.TeamSlug}
		kind := store.BotContentTemplate
		if personal {
			scope = backup.Scope{Kind: "personal", OrgSlug: "source", UserID: owner}
			content.TeamID, content.OwnerID, content.IntakeID = personalSchemaName(owner), owner, uuid.New()
			kind = store.BotContentIntake
		}
		disk, err := newBotDiskContent(t.TempDir(), content)
		if err != nil {
			t.Fatal(err)
		}
		defer disk.Close()
		ref, err := disk.Put(t.Context(), kind, 1, 4, strings.NewReader("body"), contentHomeCommit)
		if err != nil {
			t.Fatal(err)
		}
		archive := filepath.Join(t.TempDir(), "independent")
		err = exportBotFileContent(t.Context(), archive, botFileBackupExportOptions{
			Scopes: []store.BotContentScope{content}, Compression: backup.CompressionNone,
			Fence: func(_ context.Context, f func() error) error { return f() },
			Collect: func(_ context.Context, i *botBackupInventory) error {
				return i.add(botBackupObject{Ref: *ref, Codec: botBackupLeaf})
			},
			Open: func(ctx context.Context, r store.BotContentRef) (*store.BotFileStream, error) {
				return disk.Open(ctx, r, store.BotFileRange{})
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		mismatches := []string{"", "org", "kind", "team"}
		if personal {
			mismatches = []string{"", "org", "kind", "owner"}
		}
		for _, mismatch := range mismatches {
			t.Run(fmt.Sprintf("%s/%s", scope.Kind, mismatch), func(t *testing.T) {
				source := scope
				switch mismatch {
				case "org":
					source.OrgSlug = "foreign"
				case "team":
					source.TeamSlug = "foreign"
				case "owner":
					source.UserID = uuid.NewString()
				case "kind":
					source.Kind = "unknown"
				}
				state := &fileFirstRestoreState{mapping: &fileFirstMapping{scopes: map[store.BotContentScope]store.BotContentScope{}, refs: map[store.BotContentRef]store.BotContentRef{}, paths: map[store.BotContentRef]string{}}}
				err := mapFileFirstContent(t.Context(), archive, t.TempDir(), t.TempDir(), state, nil, source, PlatformRestoreOptions{MapOrg: map[string]string{"source": "mapped"}})
				if mismatch != "" {
					if err == nil || len(state.mapping.refs) != 0 {
						t.Fatal("foreign independent namespace accepted")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				got := state.mapping.refs[*ref]
				if got.Scope.OrgID != "mapped" || got.Scope.TeamID != content.TeamID || got.Scope.OwnerID != content.OwnerID || got.Scope.IntakeID != content.IntakeID || got.SHA256 != ref.SHA256 {
					t.Fatal("independent ownership changed")
				}
			})
		}
	}
}

func TestBackupFileFirstMappingUnknownBotScope(t *testing.T) {
	archive, _, refs := botRestoreFixture(t)
	state := &fileFirstRestoreState{mapping: &fileFirstMapping{scopes: map[store.BotContentScope]store.BotContentScope{}, refs: map[store.BotContentRef]store.BotContentRef{}, paths: map[store.BotContentRef]string{}}}
	err := mapFileFirstContent(t.Context(), archive, t.TempDir(), t.TempDir(), state, nil, backup.Scope{Kind: "team", OrgSlug: refs[0].Scope.OrgID, TeamSlug: refs[0].Scope.TeamID}, PlatformRestoreOptions{})
	if err == nil || len(state.mapping.refs) != 0 {
		t.Fatal("unknown Bot scope accepted")
	}
}

func TestBackupFileFirstReconciliationPreservesQuiescence(t *testing.T) {
	id := uuid.New()
	state := &fileFirstRestoreState{homes: map[store.BotID]fileFirstBot{id: {}}}
	row := map[string]any{"id": id.String(), "status": string(store.BotActive), "active_run_id": uuid.NewString(), "lease_expires_at": time.Now(), "fence": int64(4), "revision": int64(7), "data": map[string]any{"restore_reconciliation_required": true}}
	if err := quiesceFileFirstRestoreRow("bots", row, state); err != nil {
		t.Fatal(err)
	}
	metadata, err := backupDocument(row, "data")
	if err != nil {
		t.Fatal(err)
	}
	if row["status"] != string(store.BotPaused) || row["active_run_id"] != nil || row["lease_expires_at"] != nil || backupInt(row, "fence") != 5 || backupInt(row, "revision") != 8 || metadata["restore_reconciliation_required"] != true {
		t.Fatal("restore marker reactivated Bot")
	}
	if err := validateFileFirstRootMetadata(metadata); err != nil {
		t.Fatal(err)
	}
	outbox := map[string]any{"delivered_at": nil}
	if err := quiesceFileFirstRestoreRow("bot_outbox", outbox, state); err != nil || outbox["delivered_at"] == nil {
		t.Fatal("restore left pending replay")
	}
	job := map[string]any{"mode": "bot_trigger", "status": "active"}
	if err := quiesceFileFirstRestoreRow("scheduled_jobs", job, state); err != nil || job["status"] != "paused" {
		t.Fatal("restore reactivated schedule")
	}
}

func TestBackupFileFirstReconciliationMarker(t *testing.T) {
	if err := validateFileFirstRootMetadata(map[string]any{"restore_reconciliation_required": true}); err != nil {
		t.Fatal(err)
	}
	for _, value := range []any{false, "true", 1, map[string]any{"body": "not coordination"}, nil} {
		if err := validateFileFirstRootMetadata(map[string]any{"restore_reconciliation_required": value}); err == nil {
			t.Fatalf("invalid marker accepted: %v", value)
		}
	}
}
