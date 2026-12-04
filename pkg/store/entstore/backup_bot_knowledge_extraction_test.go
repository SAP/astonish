package entstore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/backup"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/store"
)

func TestBotKnowledgeExtractionRestoreQuiescence(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, input, _ := knowledgeStorageFixture(t, scope)
			rec, e := r.EnqueueBotKnowledgeExtraction(c, input)
			if e != nil {
				t.Fatal(e)
			}
			l, e := r.ClaimBotKnowledgeExtraction(c, input.Source, "worker", time.Minute)
			if e != nil {
				t.Fatal(e)
			}
			if _, _, e = r.BeginBotKnowledgeExtraction(c, l, rec.Revision); e != nil {
				t.Fatal(e)
			}
			env, e := r.db.(botKnowledgeDB).readKnowledge(c, input.Source.BotID, rec.ID)
			if e != nil {
				t.Fatal(e)
			}
			doc, e := botJSONMap(env)
			if e != nil {
				t.Fatal(e)
			}
			s := input.Source
			row := map[string]any{"id": rec.ID.String(), "bot_id": s.BotID.String(), "run_id": s.RunID.String(), "source_sequence": s.Sequence, "source_version": s.Version, "outcome_digest": s.OutcomeDigest, "revision": env.Record.Revision, "state": string(env.Record.State), "fence": l.Fence, "worker_id": l.WorkerID, "lease_expires_at": l.ExpiresAt, "data": doc}
			if e = quiesceRestoredBotRow("bot_knowledge_extractions", row); e != nil {
				t.Fatal(e)
			}
			restoredDoc, e := restoredBotDocument(row["data"])
			if e != nil {
				t.Fatal(e)
			}
			var out knowledgeEnvelope
			if e = botDecode(restoredDoc, &out); e != nil {
				t.Fatal(e)
			}
			if out.Record.State != store.BotKnowledgeExtractionHeld || out.Record.AttemptID != env.Record.AttemptID || out.Lease.Fence <= l.Fence || !out.Lease.ExpiresAt.IsZero() || row["lease_expires_at"] != nil {
				t.Fatalf("restore %+v %+v", out, row)
			}
			row["source_sequence"] = fmt.Sprint(s.Sequence + 1)
			if quiesceRestoredBotRow("bot_knowledge_extractions", row) == nil {
				t.Fatal("forged restore source")
			}
		})
	}
}

// These are the backup's SQL restore and immutable-file codecs, not live Home
// certification. Retired evidence stays rooted and never becomes a delete edge.
func TestBotKnowledgeRetentionBackupRestore(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			r, c, lease, prepared, physical := rotationPublicationFixture(t, scope, false)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			c = credentials.WithRedactor(c, credentials.NewRedactor())
			metadata, err := r.ReadBotKnowledgeRetention(c, lease.BotID)
			must(err)
			var pinned store.BotKnowledgeEntryIdentity
			for _, entry := range metadata.Entries {
				if entry.Identity.Path == "knowledge/000.md" {
					pinned = entry.Identity
				}
			}
			must(r.UpdateBotKnowledgeRetention(c, lease.BotID, store.BotKnowledgeRetentionUpdate{Identity: pinned, ExpectedPolicyRevision: metadata.Revision, Action: store.BotKnowledgeRetentionPin, Reason: "keep owner-reviewed guidance", Confirmed: true}))
			must((restoreTestPublisher{r, physical}).PublishCommitted(c, lease, prepared))
			before, err := r.ListBotKnowledgeRetention(c, lease.BotID, store.BotKnowledgeRetentionQuery{Limit: 100})
			must(err)
			if len(before.Metadata.Entries) != 64 || len(before.Retired) != 1 || before.Retired[0].Identity.Path != "knowledge/001.md" {
				t.Fatalf("unexpected rotation: %+v", before)
			}
			retired := before.Retired[0]
			root, err := r.db.GetBot(c, lease.BotID)
			must(err)
			rootRaw, err := json.Marshal(root.Metadata)
			must(err)
			rootRow := map[string]any{"data": string(rootRaw), "status": string(root.Bot.Status), "revision": root.Bot.Revision, "fence": root.Fence, "cleanup_complete": true}
			must(quiesceRestoredBotRow("bots", rootRow))
			restoredRoot, err := restoredBotDocument(rootRow["data"])
			must(err)
			root.Metadata = restoredRoot
			afterPolicy, err := decodeKnowledgeRetention(root)
			must(err)
			if !reflect.DeepEqual(*afterPolicy, before.Metadata) || rootRow["cleanup_complete"] != false || restoredRoot["restore_reconciliation_required"] != true || rootRow["lease_expires_at"] != nil {
				t.Fatal("restore changed policy or granted cleanup/execution authority")
			}
			if _, admitted := restoredRoot[botRestoredHomeAdmissionKey]; admitted {
				t.Fatal("restore retained destination admission authority")
			}
			pinnedFound := false
			for _, entry := range afterPolicy.Entries {
				if entry.Identity == pinned {
					pinnedFound = reflect.DeepEqual(entry.Protection, []store.BotKnowledgeProtectionReason{store.BotKnowledgeProtectionPinned}) && entry.OwnerReview != nil
				}
				if entry.Identity == retired.Identity {
					t.Fatal("retired identity remained active")
				}
			}
			if !pinnedFound {
				t.Fatal("protected owner policy lost")
			}

			rows := configurationRecords(t, r, c, lease.BotID)
			codec := r.db.(botHomeConfigurationDB).contentCodec()
			contentScope, err := codec.RuntimeScope(c, lease.BotID)
			must(err)
			scopes := []store.BotContentScope{contentScope}
			for _, row := range rows {
				_, ref, _, err := homeRecordEnvelope(row)
				must(err)
				if ref != nil {
					scopes = append(scopes, ref.Scope)
				}
			}
			inv, err := newBotBackupInventory(scopes)
			must(err)
			must(collectBotBackupRoots(c, r.db, lease.BotID, inv))
			knowledgeRows := map[string]botHomeConfigurationRecord{}
			for _, row := range rows {
				if row.kind != botHomeKnowledge {
					continue
				}
				knowledgeRows[row.id.String()] = row
				_, ref, _, err := homeRecordEnvelope(row)
				must(err)
				if ref == nil || inv.seen[botBackupIdentity(*ref)].Codec != botBackupKnowledge {
					t.Fatal("historical evidence not rooted")
				}
			}
			if len(knowledgeRows) != 4 || knowledgeRows[retired.Identity.ExtractionID.String()].id != retired.Identity.ExtractionID || knowledgeRows[retired.JournalID.String()].id != retired.JournalID {
				t.Fatal("retired source, owner-review or rotation journal missing from backup roots")
			}
			archive := filepath.Join(t.TempDir(), "retention.tar")
			var backupDB botDB
			must(exportBotFileContent(c, archive, botFileBackupExportOptions{
				Scopes: scopes, Compression: backup.CompressionNone,
				Fence: func(c context.Context, f func() error) error {
					return r.db.Transaction(c, func(tx botDB) error {
						backupDB = tx
						defer func() { backupDB = nil }()
						return f()
					})
				},
				Collect: func(c context.Context, inventory *botBackupInventory) error {
					return collectBotBackupRoots(c, backupDB, lease.BotID, inventory)
				},
				Open: func(c context.Context, ref store.BotContentRef) (*store.BotFileStream, error) {
					disk, err := backupDB.(botHomeConfigurationDB).contentCodec().Open(c, lease.BotID)
					if err != nil {
						return nil, err
					}
					stream, err := disk.Open(c, ref, store.BotFileRange{})
					if err != nil {
						_ = disk.Close()
						return nil, err
					}
					stream.ReadCloser = &botFileOwnedTestStream{ReadCloser: stream.ReadCloser, disk: disk}
					return stream, nil
				},
			}))
			must(validateBotFileContentArchive(c, archive, backup.ReaderOptions{}, scopes, inv.objects))
			destination := t.TempDir()
			targets := map[store.BotContentScope]*botDiskContent{}
			for _, s := range scopes {
				if targets[s] != nil {
					continue
				}
				target, err := newBotDiskContent(destination, s)
				must(err)
				targets[s] = target
			}
			mapping, err := restoreBotFileContent(c, archive, botFileBackupRestoreOptions{SpoolDirectory: t.TempDir(), Scopes: scopes, ExpectedRoots: inv.objects, Targets: targets})
			must(err)
			for _, target := range targets {
				must(target.Close())
			}
			if len(mapping) != len(inv.objects) {
				t.Fatal("restore omitted rooted content")
			}
			for _, row := range knowledgeRows {
				_, ref, _, err := homeRecordEnvelope(row)
				must(err)
				if mapping[*ref] != *ref {
					t.Fatal("immutable evidence identity changed")
				}
				source, err := codec.decodeKnowledge(c, lease.BotID, row.id, row.data)
				must(err)
				rowCodec := newBotContentCodec(destination, ref.Scope)
				restored, err := rowCodec.decodeKnowledge(c, lease.BotID, row.id, row.data)
				must(err)
				if !reflect.DeepEqual(source, restored) {
					t.Fatal("reopened destination changed source/decision/plan evidence")
				}
				if restored.Record.ID == retired.JournalID && (restored.Record.ValidateRotationPublication() != nil || len(restored.Record.PublicationPlan.Retirements) != 1 || restored.Record.PublicationPlan.Retirements[0].Identity != retired.Identity) {
					t.Fatal("retirement audit or immutable plan lost")
				}
			}
			heads, err := r.db.(botKnowledgeRecallDB).readKnowledgeRecallHeads(c, lease.BotID)
			must(err)
			if len(heads) != len(afterPolicy.Entries) {
				t.Fatal("head/policy count changed")
			}
			for _, head := range heads {
				identity := store.BotKnowledgeEntryIdentity{Path: head.Path, Digest: head.Digest, ExtractionID: head.ExtractionID, Revision: head.Revision}
				found := false
				for _, entry := range afterPolicy.Entries {
					found = found || entry.Identity == identity
				}
				if !found || identity == retired.Identity {
					t.Fatal("exact active head lost or retired head revived")
				}
				row := knowledgeRows[head.ExtractionID.String()]
				_, ref, _, err := homeRecordEnvelope(row)
				must(err)
				rowCodec := newBotContentCodec(destination, ref.Scope)
				restored, err := rowCodec.decodeKnowledge(c, lease.BotID, row.id, row.data)
				must(err)
				found = false
				for _, proposal := range restored.Record.Decision.Proposals {
					found = found || proposal.Path == head.Path && skillSHA(proposal.Content) == head.Digest
				}
				if !found {
					t.Fatal("exact active head content missing after restore")
				}
			}
			// Source evidence is still readable: export/import is not collection.
			for _, object := range inv.objects {
				disk, err := codec.Open(c, lease.BotID)
				must(err)
				stream, err := disk.Open(c, object.Ref, store.BotFileRange{})
				must(err)
				_, err = io.Copy(io.Discard, stream)
				must(err)
				must(stream.Close())
				must(disk.Close())
			}
		})
	}
}

func TestBotKnowledgeRetentionBackupRejectsMalformedPlan(t *testing.T) {
	r, c, lease, prepared, physical := rotationPublicationFixture(t, store.BotScopePersonal, false)
	if err := (restoreTestPublisher{r, physical}).PublishCommitted(c, lease, prepared); err != nil {
		t.Fatal(err)
	}
	journal, err := r.ReadBotKnowledgeExtraction(c, prepared.Input.Source)
	if err != nil {
		t.Fatal(err)
	}
	body := botKnowledgeContent{Input: journal.Input, Decision: journal.Decision, PublicationPlan: journal.PublicationPlan, PublicationPlanDigest: journal.PublicationPlanDigest}
	scope := botFileTestScope()
	scope.BotID = lease.BotID
	for _, mode := range []string{"digest", "decision", "missing-plan", "missing-digest", "unknown-version"} {
		t.Run(mode, func(t *testing.T) {
			bad := body
			plan := body.PublicationPlan.Clone()
			bad.PublicationPlan = &plan
			switch mode {
			case "digest":
				bad.PublicationPlanDigest = skillSHA("forged")
			case "decision":
				plan.DecisionDigest = skillSHA("forged")
				bad.PublicationPlanDigest = store.BotKnowledgeDigest(plan)
			case "missing-plan":
				bad.PublicationPlan = nil
			case "missing-digest":
				bad.PublicationPlanDigest = ""
			case "unknown-version":
				plan.Version++
				bad.PublicationPlanDigest = store.BotKnowledgeDigest(plan)
			}
			raw, err := json.Marshal(bad)
			if err != nil {
				t.Fatal(err)
			}
			inv, err := newBotBackupInventory([]store.BotContentScope{scope})
			if err != nil {
				t.Fatal(err)
			}
			if inv.children(botBackupObject{Ref: botFileTestRef(scope, store.BotContentEvidence, raw, false), Codec: botBackupKnowledge}, bytes.NewReader(raw)) == nil {
				t.Fatal("backup accepted malformed immutable retention plan")
			}
		})
	}
}
