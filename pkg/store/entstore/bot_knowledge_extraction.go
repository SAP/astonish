package entstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	personalbotrun "github.com/SAP/astonish/ent/personal/botrun"
	teambotrun "github.com/SAP/astonish/ent/team/botrun"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

type botKnowledgeRetentionReviewDB interface {
	hasRetentionCapacityHold(context.Context, uuid.UUID) (bool, error)
	readRetentionJournals(context.Context, uuid.UUID, store.BotKnowledgeRetentionQuery) ([]store.BotKnowledgeExtraction, error)
}

func (r *botRepository) knowledgeRetentionAuthority(c context.Context, tx botDB, id uuid.UUID, edit bool) (*botStoredRecord, uuid.UUID, error) {
	if err := tx.(botKnowledgeDB).lockKnowledgeRoot(c, id); err != nil {
		return nil, uuid.Nil, err
	}
	root, err := tx.GetBot(c, id)
	if err != nil {
		return nil, uuid.Nil, err
	}
	actor, err := r.auth.authorize(c, root.Bot.OwnerID, edit)
	if err != nil {
		return nil, uuid.Nil, err
	}
	if edit && actor != root.Bot.OwnerID {
		return nil, uuid.Nil, store.ErrBotForbidden
	}
	if root.Metadata["restore_reconciliation_required"] == true && !trustedRestoredHomeAdmission(root) {
		return nil, uuid.Nil, store.ErrBotConflict
	}
	if root.Bot.Status != store.BotActive && root.Bot.Status != store.BotPaused {
		return nil, uuid.Nil, store.ErrBotConflict
	}
	return root, actor, nil
}

func (r *botRepository) ListBotKnowledgeRetention(c context.Context, id store.BotID, q store.BotKnowledgeRetentionQuery) (*store.BotKnowledgeRetentionPage, error) {
	if q.Validate() != nil {
		return nil, store.ErrBotInvalid
	}
	metadata, err := r.readBotKnowledgeRetention(c, id, false)
	if err != nil {
		return nil, err
	}
	out := &store.BotKnowledgeRetentionPage{Metadata: metadata.Clone(), Retired: []store.BotKnowledgeRetirement{}}
	err = r.db.Transaction(c, func(tx botDB) error {
		root, _, err := r.knowledgeRetentionAuthority(c, tx, id, false)
		if err != nil {
			return err
		}
		current, err := decodeKnowledgeRetention(root)
		if err != nil {
			return err
		}
		if current.Revision != metadata.Revision {
			return store.ErrBotConflict
		}
		heads, err := tx.(botKnowledgeRecallDB).readKnowledgeRecallHeads(c, id)
		if err != nil {
			return err
		}
		if len(heads) != len(metadata.Entries) {
			return store.ErrBotConflict
		}
		for i, h := range heads {
			if metadata.Entries[i].Identity != (store.BotKnowledgeEntryIdentity{Path: h.Path, Digest: h.Digest, ExtractionID: h.ExtractionID, Revision: h.Revision}) {
				return store.ErrBotConflict
			}
		}
		out.NeedsReview, err = tx.(botKnowledgeRetentionReviewDB).hasRetentionCapacityHold(c, id)
		if err != nil {
			return err
		}
		journals, err := tx.(botKnowledgeRetentionReviewDB).readRetentionJournals(c, id, q)
		if err != nil {
			return err
		}
		if len(journals) > q.Limit {
			journals = journals[:q.Limit]
			last := journals[len(journals)-1]
			next := store.BotKnowledgeRetentionQuery{Limit: q.Limit, AfterSequence: last.Input.Source.Sequence, AfterID: last.ID}
			out.Next = &next
		}
		for _, j := range journals {
			audit, err := j.OwnerPolicyActionAudit()
			if err != nil {
				return err
			}
			if audit != nil {
				if audit.Review.ActorID != root.Bot.OwnerID.String() {
					return store.ErrBotInvalid
				}
				out.OwnerActions = append(out.OwnerActions, *audit)
				continue
			}
			if j.State == store.BotKnowledgeExtractionHeld && (j.HoldReason == string(store.BotKnowledgeCapacityNoSafeRotation) || j.HoldReason == string(store.BotKnowledgeCapacityQuota) || j.HoldReason == string(store.BotKnowledgeCapacityOversizedIncoming)) {
				out.NeedsReview = true
			}
			if j.State != store.BotKnowledgeExtractionCommitted || j.PublicationPlan == nil {
				continue
			}
			if err := j.ValidatePublicationPlan(); err != nil {
				return err
			}
			for _, retired := range j.PublicationPlan.Retirements {
				out.Retired = append(out.Retired, store.BotKnowledgeRetirement{BotKnowledgePlannedRetirement: retired, JournalID: j.ID, SourceSequence: j.Input.Source.Sequence, PolicyRevision: j.PublicationPlan.PolicyRevision})
			}
		}
		_, err = r.auth.authorize(c, root.Bot.OwnerID, false)
		if err != nil {
			return err
		}
		return c.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
func (r *botRepository) UpdateBotKnowledgeRetention(c context.Context, id store.BotID, q store.BotKnowledgeRetentionUpdate) error {
	if q.Validate() != nil {
		return store.ErrBotInvalid
	}
	redactor := credentials.RedactorFromContext(c)
	if redactor == nil {
		return store.ErrBotUnsupported
	}
	if redactor.Redact(q.Reason) != q.Reason {
		return store.ErrBotForbidden
	}
	metadata, err := r.ReadBotKnowledgeRetention(c, id)
	if err != nil {
		return err
	}
	if metadata.Revision != q.ExpectedPolicyRevision {
		return store.ErrBotConflict
	}
	var actor string
	err = r.db.Transaction(c, func(tx botDB) error {
		_, a, e := r.knowledgeRetentionAuthority(c, tx, id, true)
		actor = a.String()
		return e
	})
	if err != nil {
		return err
	}
	found := false
	for i := range metadata.Entries {
		entry := &metadata.Entries[i]
		if entry.Identity != q.Identity {
			continue
		}
		found = true
		protection := make([]store.BotKnowledgeProtectionReason, 0, len(entry.Protection)+1)
		ambiguous := false
		for _, p := range entry.Protection {
			if p == store.BotKnowledgeProtectionAmbiguous {
				ambiguous = true
			}
			if q.Action == store.BotKnowledgeRetentionUnpin && p == store.BotKnowledgeProtectionPinned || q.Action == store.BotKnowledgeRetentionReviewConflict && p == store.BotKnowledgeProtectionAmbiguous {
				continue
			}
			protection = append(protection, p)
		}
		if q.Action == store.BotKnowledgeRetentionPin {
			pinned := false
			for _, p := range protection {
				pinned = pinned || p == store.BotKnowledgeProtectionPinned
			}
			if !pinned {
				protection = append(protection, store.BotKnowledgeProtectionPinned)
			}
		}
		if q.Action == store.BotKnowledgeRetentionReviewConflict && !ambiguous {
			return store.ErrBotConflict
		}
		entry.Protection = protection
		entry.OwnerReview = &store.BotKnowledgeOwnerReview{ActorID: actor, Reason: q.Reason, Action: q.Action, PolicyRevision: metadata.Revision + 1}
		if q.Action == store.BotKnowledgeRetentionMarkObsolete || q.Action == store.BotKnowledgeRetentionReviewConflict {
			entry.ReviewedPolicy = &store.BotKnowledgeReviewedPolicy{Review: *entry.OwnerReview, ObsoleteDerivedNote: q.Action == store.BotKnowledgeRetentionMarkObsolete, ConflictReviewed: q.Action == store.BotKnowledgeRetentionReviewConflict}
		}
	}
	if !found {
		return store.ErrBotConflict
	}
	metadata.Revision++
	return r.setBotKnowledgeRetention(c, id, q.ExpectedPolicyRevision, *metadata, &q)
}

func (r *botRepository) RestoreBotKnowledgeRetirement(c context.Context, id store.BotID, q store.BotKnowledgeRetirementRestore, publisher store.BotKnowledgeCommittedPublisher) (*store.BotKnowledgeRestoreResult, error) {
	if id == uuid.Nil || q.Validate() != nil {
		return nil, store.ErrBotInvalid
	}
	if publisher == nil {
		return nil, store.ErrBotUnsupported
	}
	redactor := credentials.RedactorFromContext(c)
	if redactor == nil {
		return nil, store.ErrBotUnsupported
	}
	var prepared store.BotKnowledgeExtraction
	var lease store.BotKnowledgeExtractionLease
	err := r.db.Transaction(c, func(tx botDB) error {
		root, actor, err := r.knowledgeRetentionAuthority(c, tx, id, true)
		if err != nil {
			return err
		}
		metadata, err := decodeKnowledgeRetention(root)
		if err != nil {
			return err
		}
		if metadata.Revision != q.ExpectedPolicyRevision || root.ActiveRunID != nil {
			return store.ErrBotConflict
		}
		retryKey, _ := json.Marshal(struct {
			Review store.BotKnowledgeRetirementRestore
			Actor  uuid.UUID
		}{q, actor})
		restoreID := uuid.NewSHA1(id, retryKey)
		if pending, err := unsettledKnowledgePublication(c, tx, id); err != nil {
			return err
		} else if pending {
			// Exact root-scoped primary-key lookup, independent of history length.
			saved, err := tx.(botKnowledgeDB).readKnowledge(c, id, restoreID)
			if err != nil {
				return store.ErrBotConflict
			}
			journal := saved.Record
			if journal.Input.Outcome.Status != "owner_restore" || (journal.State != store.BotKnowledgeExtractionPrepared && journal.State != store.BotKnowledgeExtractionFilesReady) {
				return store.ErrBotConflict
			}
			var action struct {
				Review store.BotKnowledgeRetirementRestore `json:"review"`
				Actor  uuid.UUID                           `json:"actor"`
			}
			if json.Unmarshal([]byte(journal.Input.Outcome.Answer), &action) != nil || action.Actor != actor || !reflect.DeepEqual(action.Review, q) || saved.ActorID != actor || saved.RootFence != root.Fence || !validKnowledgeDecisionDigest(journal) || !saved.Lease.ExpiresAt.After(r.clock()) {
				return store.ErrBotConflict
			}
			if journal.Decision == nil || redactor.Redact(q.Reason) != q.Reason {
				return store.ErrBotForbidden
			}
			for _, proposal := range journal.Decision.Proposals {
				if redactor.Redact(proposal.Content) != proposal.Content || redactor.Redact(proposal.Path) != proposal.Path {
					return store.ErrBotForbidden
				}
			}
			prepared, lease = journal.Clone(), saved.Lease
			return nil
		}
		db := tx.(botKnowledgeDB)
		audit, err := db.readKnowledge(c, id, q.JournalID)
		if err != nil {
			return err
		}
		if audit.ActorID != actor || audit.Record.State != store.BotKnowledgeExtractionCommitted || audit.Record.PublicationPlan == nil || audit.Record.ValidateRotationPublication() != nil {
			return store.ErrBotConflict
		}
		found := false
		for _, retirement := range audit.Record.PublicationPlan.Retirements {
			if retirement.Identity == q.Identity {
				found = true
			}
		}
		if !found {
			return store.ErrBotConflict
		}
		history, err := db.readKnowledge(c, id, q.Identity.ExtractionID)
		if err != nil {
			return err
		}
		if history.ActorID != actor || history.Record.State != store.BotKnowledgeExtractionCommitted || !validKnowledgeDecisionDigest(history.Record) || history.Record.Decision == nil {
			return store.ErrBotConflict
		}
		var proposal *store.BotKnowledgeProposal
		for _, p := range history.Record.Decision.Proposals {
			if p.Path == q.Identity.Path && skillSHA(p.Content) == q.Identity.Digest {
				v := p
				proposal = &v
			}
		}
		if proposal == nil {
			return store.ErrBotConflict
		}
		for _, text := range []string{proposal.Content, proposal.Path, q.Reason} {
			if redactor.Redact(text) != text {
				return store.ErrBotForbidden
			}
		}
		for _, forbidden := range []string{"```", "~~~", "<script", "<iframe", "javascript:", "data:", "{{credential:", "<<<", "-----begin ", "authorization:", "bearer ", "client_secret", "api_key=", "password="} {
			if strings.Contains(strings.ToLower(proposal.Content), forbidden) {
				return store.ErrBotForbidden
			}
		}
		heads, err := tx.(botKnowledgeRecallDB).readKnowledgeRecallHeads(c, id)
		if err != nil {
			return err
		}
		var current *store.BotKnowledgeEntryIdentity
		for _, h := range heads {
			if h.Path == q.Identity.Path {
				identity := store.BotKnowledgeEntryIdentity{Path: h.Path, Digest: h.Digest, ExtractionID: h.ExtractionID, Revision: h.Revision}
				current = &identity
			}
		}
		if !reflect.DeepEqual(current, q.ExpectedHead) {
			return store.ErrBotConflict
		}
		proposal.ExpectedDigest = ""
		if current != nil {
			proposal.ExpectedDigest = current.Digest
		}
		proposal.EvidenceIDs = nil
		// A fresh issuer-written owner action, not a replay or mutation of paid evidence.
		action, _ := json.Marshal(struct {
			Review   store.BotKnowledgeRetirementRestore `json:"review"`
			Actor    uuid.UUID                           `json:"actor"`
			Original store.BotKnowledgeExtractionSource  `json:"original_source"`
		}{q, actor, history.Record.Input.Source})
		outcome := store.BotKnowledgeOutcome{Status: "owner_restore", Answer: string(action)}
		input := store.BotKnowledgeExtractionInput{SchemaVersion: store.BotKnowledgeExtractionSchemaVersion, Complete: true, OwnerMessage: q.Reason, Outcome: outcome, Source: store.BotKnowledgeExtractionSource{BotID: id, RunID: history.Record.Input.Source.RunID, OutcomeDigest: store.BotKnowledgeDigest(outcome), Sequence: root.LastSequence, Version: root.Bot.Version}}
		if input.Validate() != nil {
			return store.ErrBotInvalid
		}
		decision := store.BotKnowledgeExtractionDecision{SchemaVersion: store.BotKnowledgeExtractionSchemaVersion, Kind: store.BotKnowledgeDecisionChanges, Reason: q.Reason, Proposals: []store.BotKnowledgeProposal{*proposal}}
		prepared = store.BotKnowledgeExtraction{ID: restoreID, Input: input, State: store.BotKnowledgeExtractionPrepared, Revision: 1, AttemptID: uuid.New(), Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)}
		if blocked, err := db.earlierKnowledgeUnsettled(c, prepared); err != nil {
			return err
		} else if blocked {
			return store.ErrBotConflict
		}
		lease = store.BotKnowledgeExtractionLease{BotID: id, ExtractionID: prepared.ID, WorkerID: "owner-restore", Fence: 1, ExpiresAt: r.clock().Add(5 * time.Minute).UTC().Truncate(time.Microsecond)}
		return db.saveKnowledge(c, knowledgeEnvelope{Record: prepared, ActorID: actor, RootFence: root.Fence, Lease: lease}, 0)
	})
	if err != nil {
		return nil, err
	}
	// Publication starts only after the preparation transaction is closed.
	err = publisher.PublishCommitted(c, lease, prepared)
	saved, readErr := r.ReadBotKnowledgeExtraction(c, prepared.Input.Source)
	if readErr != nil {
		return nil, errors.Join(err, readErr)
	}
	result := &store.BotKnowledgeRestoreResult{ExtractionID: saved.ID, State: saved.State, NeedsReview: saved.State == store.BotKnowledgeExtractionHeld}
	if result.NeedsReview && (errors.Is(err, store.ErrBotKnowledgeNoSafeRotation) || errors.Is(err, store.ErrBotKnowledgeOversizedIncoming) || errors.Is(err, store.ErrBotKnowledgeQuota)) {
		return result, nil
	}
	return result, err
}

const botKnowledgeRetrievalRunKey = "knowledge_retrieval_run_v1"

type botKnowledgeRetrievalRun struct {
	Version int                               `json:"version,omitempty"`
	RunID   uuid.UUID                         `json:"run_id"`
	Heads   []store.BotKnowledgeEntryIdentity `json:"heads"`
}

func decodeKnowledgeRetrievalRun(root *botStoredRecord) (botKnowledgeRetrievalRun, error) {
	var refs botKnowledgeRetrievalRun
	raw, exists := root.Metadata[botKnowledgeRetrievalRunKey]
	if !exists {
		return refs, nil
	}
	text, ok := raw.(string)
	if !ok || len(text) > 32*1024 {
		return refs, store.ErrBotInvalid
	}
	decoder := json.NewDecoder(bytes.NewBufferString(text))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&refs) != nil || decoder.Decode(new(any)) != io.EOF || refs.RunID == uuid.Nil || len(refs.Heads) == 0 || len(refs.Heads) > store.BotKnowledgeRetentionMaxEntries {
		return refs, store.ErrBotInvalid
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &fields) != nil {
		return refs, store.ErrBotInvalid
	}
	if _, versioned := fields["version"]; versioned {
		if refs.Version != 1 {
			return refs, store.ErrBotInvalid
		}
	} else {
		// Explicit compatibility path for the original versionless run_id/heads shape.
		// All fields and identities still undergo the same strict validation.
		refs.Version = 1
	}
	seen := map[string]bool{}
	for _, h := range refs.Heads {
		key := h.Path + ":" + h.Digest
		if h.Validate() != nil || seen[key] {
			return refs, store.ErrBotInvalid
		}
		seen[key] = true
	}
	return refs, nil
}

// RecordBotKnowledgeRetrieval runs AFTER recall's read transaction has closed.
// The scoped root lock fences exact head checks and durable per-run deduplication.
func RecordBotKnowledgeRetrieval(c context.Context, s store.BotStore, lease store.BotLease, file store.BotKnowledgeRecallFile) error {
	r, err := knowledgeRepository(s)
	if err != nil {
		return err
	}
	identity := store.BotKnowledgeEntryIdentity{Path: file.Path, Digest: file.Digest, ExtractionID: file.ExtractionID, Revision: file.Revision}
	if identity.Validate() != nil {
		return store.ErrBotInvalid
	}
	return r.db.Transaction(c, func(tx botDB) error {
		root, actor, err := r.knowledgeAuthority(c, tx, lease.BotID)
		if err != nil {
			return err
		}
		if _, err = r.checkLease(c, tx, lease, r.clock()); err != nil {
			return err
		}
		heads, err := tx.(botKnowledgeRecallDB).readKnowledgeRecallHeads(c, lease.BotID)
		if err != nil {
			return err
		}
		found := false
		for _, h := range heads {
			if h.Path == identity.Path && h.Digest == identity.Digest && h.ExtractionID == identity.ExtractionID && h.Revision == identity.Revision {
				found = true
			}
		}
		if !found {
			return store.ErrBotKnowledgeRecallInconsistent
		}
		// Exact references are private root metadata, not model evidence or shared contract fields.
		uses, err := decodeKnowledgeRetrievalRun(root)
		if err != nil {
			return err
		}
		const key = botKnowledgeRetrievalRunKey
		if uses.RunID != uuid.Nil && uses.RunID != lease.RunID {
			prior, err := tx.ReadRun(c, lease.BotID, uses.RunID)
			if err != nil {
				return err
			}
			if !prior.Run.Status.Terminal() || prior.Run.Lease.Fence < 1 || prior.TeardownConfirmedFence != prior.Run.Lease.Fence {
				return store.ErrBotConflict
			}
			uses.Heads = nil
		}
		uses.Version = 1
		uses.RunID = lease.RunID
		for _, h := range uses.Heads {
			if h.Path == identity.Path && h.Digest == identity.Digest {
				return nil
			}
		}
		if len(uses.Heads) >= store.BotKnowledgeRetentionMaxEntries {
			return store.ErrBotKnowledgeRecallTooLarge
		}
		m, err := decodeKnowledgeRetention(root)
		if err != nil {
			return err
		}
		if m.Revision == math.MaxInt64 {
			return store.ErrBotConflict
		}
		entries := map[store.BotKnowledgeEntryIdentity]store.BotKnowledgeRetentionEntry{}
		for _, e := range m.Entries {
			entries[e.Identity] = e
		}
		m.Entries = nil
		for _, h := range heads {
			i := store.BotKnowledgeEntryIdentity{Path: h.Path, Digest: h.Digest, ExtractionID: h.ExtractionID, Revision: h.Revision}
			e, ok := entries[i]
			if !ok {
				e = store.BotKnowledgeRetentionEntry{Identity: i, Protection: store.DefaultBotKnowledgeProtection(h.Path)}
			}
			if i == identity {
				if e.SuccessfulUses < store.BotKnowledgeRetentionMaxCounter {
					e.SuccessfulUses++
				}
				e.LastUsedSequence = min(root.LastSequence, store.BotKnowledgeRetentionMaxCounter)
			}
			m.Entries = append(m.Entries, e)
		}
		m.Revision++
		if m.Validate() != nil {
			return store.ErrBotInvalid
		}
		uses.Heads = append(uses.Heads, identity)
		raw, _ := json.Marshal(m)
		refs, _ := json.Marshal(uses)
		if len(raw) > 64*1024 || len(refs) > 32*1024 {
			return store.ErrBotInvalid
		}
		data := make(map[string]any, len(root.Metadata)+2)
		for k, v := range root.Metadata {
			data[k] = v
		}
		data[botKnowledgeRetentionMetadataKey], data[key] = string(raw), string(refs)
		if _, err := r.auth.authorize(c, actor, true); err != nil {
			return err
		}
		if err := c.Err(); err != nil {
			return err
		}
		return tx.(botKnowledgeRetentionDB).writeKnowledgeRetention(c, *root, data)
	})
}

const botKnowledgeRetentionMetadataKey = "knowledge_retention_v1"

type botKnowledgePublicationPendingDB interface {
	unsettledKnowledgePublication(context.Context, uuid.UUID) (bool, error)
}

// Called only while scoped root authority is locked. A persisted plan can have
// physical effects even when its SQL head transaction did not commit.
func unsettledKnowledgePublication(c context.Context, tx botDB, id uuid.UUID) (bool, error) {
	d, ok := tx.(botKnowledgePublicationPendingDB)
	if !ok {
		return false, store.ErrBotUnsupported
	}
	return d.unsettledKnowledgePublication(c, id)
}

// Carry path protection across an authorized replacement, but never exact-identity
// retrieval counters. Persist only active heads; policy revision is unchanged.
func carryKnowledgeHeadProtection(c context.Context, tx botDB, id uuid.UUID) error {
	root, err := tx.GetBot(c, id)
	if err != nil {
		return err
	}
	metadata, err := decodeKnowledgeRetention(root)
	if err != nil {
		return err
	}
	saved := map[string]store.BotKnowledgeRetentionEntry{}
	for _, entry := range metadata.Entries {
		saved[entry.Identity.Path] = entry
	}
	heads, err := tx.(botKnowledgeRecallDB).readKnowledgeRecallHeads(c, id)
	if err != nil {
		return err
	}
	metadata.Entries = nil
	for _, head := range heads {
		identity := store.BotKnowledgeEntryIdentity{Path: head.Path, Digest: head.Digest, ExtractionID: head.ExtractionID, Revision: head.Revision}
		entry, exists := saved[head.Path]
		newIdentity := !exists || entry.Identity != identity
		if !exists {
			entry = store.BotKnowledgeRetentionEntry{Identity: identity, Protection: store.DefaultBotKnowledgeProtection(head.Path)}
		} else if entry.Identity != identity {
			entry = store.BotKnowledgeRetentionEntry{Identity: identity, Protection: entry.Protection}
		}
		journal, err := tx.(botKnowledgeDB).readKnowledge(c, id, head.ExtractionID)
		if err != nil {
			return err
		}
		if newIdentity && journal.Record.Input.Outcome.Status == "owner_restore" {
			pinned := false
			for _, p := range entry.Protection {
				if p == store.BotKnowledgeProtectionPinned {
					pinned = true
				}
			}
			if !pinned {
				entry.Protection = append(entry.Protection, store.BotKnowledgeProtectionPinned)
			}
		}
		metadata.Entries = append(metadata.Entries, entry)
	}
	if err := metadata.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(metadata)
	if err != nil || len(raw) > 64*1024 {
		return store.ErrBotInvalid
	}
	data := make(map[string]any, len(root.Metadata))
	for k, v := range root.Metadata {
		data[k] = v
	}
	data[botKnowledgeRetentionMetadataKey] = string(raw)
	return tx.(botKnowledgeRetentionDB).writeKnowledgeRetention(c, *root, data)
}

type botKnowledgeRetentionDB interface {
	writeKnowledgeRetention(context.Context, botStoredRecord, map[string]any) error
}

func decodeKnowledgeRetention(root *botStoredRecord) (*store.BotKnowledgeRetentionMetadata, error) {
	var m store.BotKnowledgeRetentionMetadata
	v, exists := root.Metadata[botKnowledgeRetentionMetadataKey]
	if !exists {
		m = store.BotKnowledgeRetentionMetadata{Version: store.BotKnowledgeRetentionVersion, Revision: 1, Policy: store.DefaultBotKnowledgeRetentionPolicy()}
		return &m, nil
	}
	text, ok := v.(string)
	if !ok || len(text) > 64*1024 {
		return nil, store.ErrBotInvalid
	}
	decoder := json.NewDecoder(bytes.NewBufferString(text))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&m) != nil || decoder.Decode(new(any)) != io.EOF || m.Validate() != nil {
		return nil, store.ErrBotInvalid
	}
	return &m, nil
}

func (r *botRepository) ReadBotKnowledgeRetention(c context.Context, id store.BotID) (*store.BotKnowledgeRetentionMetadata, error) {
	return r.readBotKnowledgeRetention(c, id, true)
}

func (r *botRepository) readBotKnowledgeRetention(c context.Context, id store.BotID, edit bool) (out *store.BotKnowledgeRetentionMetadata, err error) {
	if id == uuid.Nil {
		return nil, store.ErrBotInvalid
	}
	err = r.db.Transaction(c, func(tx botDB) error {
		root, _, e := r.knowledgeRetentionAuthority(c, tx, id, edit)
		if e != nil {
			return e
		}
		out, e = decodeKnowledgeRetention(root)
		if e != nil {
			return e
		}
		heads, e := tx.(botKnowledgeRecallDB).readKnowledgeRecallHeads(c, id)
		if e != nil {
			return e
		}
		if len(heads) > store.BotKnowledgeRetentionMaxEntries {
			return store.ErrBotKnowledgeQuota
		}
		saved := map[store.BotKnowledgeEntryIdentity]store.BotKnowledgeRetentionEntry{}
		for _, entry := range out.Entries {
			saved[entry.Identity] = entry
		}
		out.Entries = make([]store.BotKnowledgeRetentionEntry, 0, len(heads))
		for _, head := range heads {
			journal, err := tx.(botKnowledgeDB).readKnowledge(c, id, head.ExtractionID)
			if err != nil {
				return err
			}
			if journal.Record.State != store.BotKnowledgeExtractionCommitted || journal.ActorID != root.Bot.OwnerID {
				return store.ErrBotConflict
			}
			found := false
			if journal.Record.Decision != nil {
				for _, p := range journal.Record.Decision.Proposals {
					if p.Path == head.Path && skillSHA(p.Content) == head.Digest {
						found = true
					}
				}
			}
			if !found {
				return store.ErrBotConflict
			}
			identity := store.BotKnowledgeEntryIdentity{Path: head.Path, Digest: head.Digest, ExtractionID: head.ExtractionID, Revision: head.Revision}
			entry, ok := saved[identity]
			if !ok {
				entry = store.BotKnowledgeRetentionEntry{Identity: identity, Protection: store.DefaultBotKnowledgeProtection(head.Path)}
			}
			out.Entries = append(out.Entries, entry)
		}
		if _, e := r.auth.authorize(c, root.Bot.OwnerID, edit); e != nil {
			return e
		}
		if e := c.Err(); e != nil {
			return e
		}
		return out.Validate()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Explicit metadata-only CAS, no filesystem reads, publication or retirement.
// Identities must match scoped committed heads; caller IDs are never authority.
func (r *botRepository) SetBotKnowledgeRetention(c context.Context, id store.BotID, expected int64, metadata store.BotKnowledgeRetentionMetadata) error {
	return r.setBotKnowledgeRetention(c, id, expected, metadata, nil)
}

func (r *botRepository) setBotKnowledgeRetention(c context.Context, id store.BotID, expected int64, metadata store.BotKnowledgeRetentionMetadata, review *store.BotKnowledgeRetentionUpdate) error {
	m := metadata.Clone()
	if id == uuid.Nil || expected < 1 || expected == math.MaxInt64 || m.Revision != expected+1 || m.Validate() != nil {
		return store.ErrBotInvalid
	}
	return r.db.Transaction(c, func(tx botDB) error {
		root, actor, err := r.knowledgeAuthority(c, tx, id)
		if err != nil {
			return err
		}
		if pending, err := unsettledKnowledgePublication(c, tx, id); err != nil {
			return err
		} else if pending {
			return store.ErrBotConflict
		}
		old, err := decodeKnowledgeRetention(root)
		if err != nil {
			return err
		}
		if old.Revision != expected {
			return store.ErrBotConflict
		}
		headDB, ok := tx.(botKnowledgeRecallDB)
		if !ok {
			return store.ErrBotUnsupported
		}
		heads, err := headDB.readKnowledgeRecallHeads(c, id)
		if err != nil {
			return err
		}
		if len(heads) > store.BotKnowledgeRetentionMaxEntries || len(heads) != len(m.Entries) {
			return store.ErrBotConflict
		}
		byPath := map[string]knowledgeRecallHead{}
		for _, h := range heads {
			byPath[h.Path] = h
		}
		for _, entry := range m.Entries {
			h, ok := byPath[entry.Identity.Path]
			if !ok || h.Digest != entry.Identity.Digest || h.ExtractionID != entry.Identity.ExtractionID || h.Revision != entry.Identity.Revision {
				return store.ErrBotConflict
			}
			journal, err := tx.(botKnowledgeDB).readKnowledge(c, id, h.ExtractionID)
			if err != nil {
				return err
			}
			if journal.ActorID != actor || journal.Record.State != store.BotKnowledgeExtractionCommitted {
				return store.ErrBotConflict
			}
			found := false
			if journal.Record.Decision != nil {
				for _, p := range journal.Record.Decision.Proposals {
					if p.Path == h.Path && skillSHA(p.Content) == h.Digest {
						found = true
					}
				}
			}
			if !found {
				return store.ErrBotConflict
			}
		}
		raw, err := json.Marshal(m)
		if err != nil || len(raw) > 64*1024 {
			return store.ErrBotInvalid
		}
		data := make(map[string]any, len(root.Metadata)+1)
		for k, v := range root.Metadata {
			data[k] = v
		}
		data[botKnowledgeRetentionMetadataKey] = string(raw)
		writer, ok := tx.(botKnowledgeRetentionDB)
		if !ok {
			return store.ErrBotUnsupported
		}
		if _, err = r.auth.authorize(c, actor, true); err != nil {
			return err
		}
		if err = c.Err(); err != nil {
			return err
		}
		if review != nil {
			history, err := tx.(botKnowledgeDB).readKnowledge(c, id, review.Identity.ExtractionID)
			if err != nil {
				return err
			}
			audit := store.BotKnowledgeOwnerActionAudit{Identity: review.Identity, Review: store.BotKnowledgeOwnerReview{ActorID: actor.String(), Reason: review.Reason, Action: review.Action, PolicyRevision: m.Revision}}
			raw, _ := json.Marshal(audit)
			actionID := uuid.NewSHA1(id, raw)
			outcome := store.BotKnowledgeOutcome{Status: store.BotKnowledgeOwnerPolicyActionStatus, Answer: string(raw)}
			input := store.BotKnowledgeExtractionInput{SchemaVersion: store.BotKnowledgeExtractionSchemaVersion, Complete: true, OwnerMessage: review.Reason, Outcome: outcome, Source: store.BotKnowledgeExtractionSource{BotID: id, RunID: history.Record.Input.Source.RunID, Sequence: root.LastSequence, Version: root.Bot.Version, OutcomeDigest: store.BotKnowledgeDigest(outcome)}}
			decision := store.BotKnowledgeExtractionDecision{SchemaVersion: store.BotKnowledgeExtractionSchemaVersion, Kind: store.BotKnowledgeDecisionNoChange, Reason: "owner retention policy action"}
			journal := store.BotKnowledgeExtraction{ID: actionID, Input: input, State: store.BotKnowledgeExtractionCommitted, Revision: 1, Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)}
			if _, err := journal.OwnerPolicyActionAudit(); err != nil {
				return err
			}
			if err := tx.(botKnowledgeDB).saveKnowledge(c, knowledgeEnvelope{Record: journal, ActorID: actor, RootFence: root.Fence}, 0); err != nil {
				return err
			}
		}
		return writer.writeKnowledgeRetention(c, *root, data)
	})
}

type knowledgeInputSanitizerKey struct{}
type knowledgeInputSanitizer func(context.Context, store.BotKnowledgeExtractionInput) (store.BotKnowledgeExtractionInput, string, error)

func WithBotKnowledgeInputSanitizer(c context.Context, f func(context.Context, store.BotKnowledgeExtractionInput) (store.BotKnowledgeExtractionInput, string, error)) context.Context {
	return context.WithValue(c, knowledgeInputSanitizerKey{}, knowledgeInputSanitizer(f))
}

func knowledgeRepository(s store.BotStore) (*botRepository, error) {
	switch x := s.(type) {
	case *botRepository:
		return x, nil
	case *personalBotStore:
		return x.repository(), nil
	case *teamBotStore:
		return x.repository(), nil
	}
	return nil, store.ErrBotUnsupported
}

// ReadCommittedBotKnowledge holds the same SQL root lock as publication across
// head resolution and the physical snapshot. Resolve the saved Home before this
// call; snapshot must use that binding without nested SQL transactions.
func ReadCommittedBotKnowledge(c context.Context, s store.BotStore, id store.BotID, snapshot store.BotKnowledgeRecallSnapshot) (store.BotKnowledgeRecallProjection, error) {
	r, err := knowledgeRepository(s)
	if err != nil {
		return store.BotKnowledgeRecallProjection{}, err
	}
	return r.ReadCommittedBotKnowledge(c, id, snapshot)
}

type knowledgeRecallHead struct {
	Path, Digest string
	ExtractionID uuid.UUID
	Revision     int64
}
type botKnowledgeRecallDB interface {
	readKnowledgeRecallHeads(context.Context, uuid.UUID) ([]knowledgeRecallHead, error)
}

func (r *botRepository) ReadCommittedBotKnowledge(c context.Context, id store.BotID, snapshot store.BotKnowledgeRecallSnapshot) (store.BotKnowledgeRecallProjection, error) {
	out := store.BotKnowledgeRecallProjection{}
	if id == uuid.Nil {
		return out, store.ErrBotInvalid
	}
	err := r.db.Transaction(c, func(tx botDB) error {
		_, actor, err := r.knowledgeAuthority(c, tx, id)
		if err != nil {
			return err
		}
		d, ok := tx.(botKnowledgeRecallDB)
		if !ok {
			return store.ErrBotUnsupported
		}
		heads, err := d.readKnowledgeRecallHeads(c, id)
		if err != nil {
			return err
		}
		if len(heads) > store.BotKnowledgeRecallMaxFiles {
			return store.ErrBotKnowledgeRecallTooLarge
		}
		pending, err := unsettledKnowledgePublication(c, tx, id)
		if err != nil {
			return err
		}
		if len(heads) == 0 && !pending {
			return nil
		}
		files := make([]store.BotKnowledgeRecallFile, 0, len(heads))
		for _, head := range heads {
			v, e := tx.(botKnowledgeDB).readKnowledge(c, id, head.ExtractionID)
			if e != nil {
				if errors.Is(e, store.ErrBotNotFound) || errors.Is(e, store.ErrBotInvalid) {
					return store.ErrBotKnowledgeRecallInconsistent
				}
				return e
			}
			record := v.Record
			if v.ActorID != actor {
				return store.ErrBotForbidden
			}
			if record.State != store.BotKnowledgeExtractionCommitted || record.ID != head.ExtractionID || record.Input.Source.BotID != id || record.Input.Validate() != nil || record.Decision == nil || record.Decision.Validate() != nil || record.Decision.Kind != store.BotKnowledgeDecisionChanges || record.DecisionDigest != store.BotKnowledgeDigest(*record.Decision) || head.Revision < 1 {
				return store.ErrBotKnowledgeRecallInconsistent
			}
			found := false
			for _, proposal := range record.Decision.Proposals {
				if proposal.Path == head.Path && skillSHA(proposal.Content) == head.Digest {
					found = true
					break
				}
			}
			if !found {
				return store.ErrBotKnowledgeRecallInconsistent
			}
			files = append(files, store.BotKnowledgeRecallFile{Path: head.Path, Digest: head.Digest, ExtractionID: head.ExtractionID, Revision: head.Revision, Source: record.Input.Source})
		}
		if snapshot == nil {
			return store.ErrBotUnsupported
		}
		physical, err := snapshot(c)
		if err != nil {
			return err
		}
		if len(physical) > store.BotKnowledgeRecallMaxFiles {
			return store.ErrBotKnowledgeRecallTooLarge
		}
		byPath := map[string]store.BotKnowledgeFileSummary{}
		bytes, contentBytes := 0, 0
		for _, f := range physical {
			contentBytes += len(f.Summary)
			bytes += len(f.Path) + len(f.Digest) + len(f.Summary)
			if contentBytes > store.BotKnowledgeRecallMaxSnapshotBytes || bytes > store.BotKnowledgeRecallMaxEnvelopeBytes {
				return store.ErrBotKnowledgeRecallTooLarge
			}
			if _, exists := byPath[f.Path]; exists {
				return store.ErrBotKnowledgeRecallInconsistent
			}
			byPath[f.Path] = f
		}
		if pending && len(byPath) != len(heads) {
			return store.ErrBotKnowledgeRecallInconsistent
		}
		for i := range files {
			f, exists := byPath[files[i].Path]
			if !exists || f.Digest != files[i].Digest || skillSHA(f.Summary) != files[i].Digest {
				return store.ErrBotKnowledgeRecallInconsistent
			}
			files[i].Content = f.Summary
		}
		// Fresh authority after IO: revoked readers receive no partial projection.
		if _, err = r.auth.authorize(c, actor, true); err != nil {
			return err
		}
		if err = c.Err(); err != nil {
			return err
		}
		out, err = store.NewBotKnowledgeRecallProjection(files)
		return err
	})
	if err != nil {
		return store.BotKnowledgeRecallProjection{}, err
	}
	return out, nil
}

// ReadBotKnowledgeTurnInput reads issuer-owned evidence for a running turn;
// LoadRunInput is deliberately admission-only and must not be reused after claim.
func ReadBotKnowledgeTurnInput(c context.Context, s store.BotStore, lease store.BotLease) (*store.BotRunInput, error) {
	r, err := knowledgeRepository(s)
	if err != nil {
		return nil, err
	}
	var out store.BotRunInput
	err = r.db.Transaction(c, func(tx botDB) error {
		root, err := tx.GetBot(c, lease.BotID)
		if err != nil {
			return err
		}
		saved, err := tx.ReadRun(c, lease.BotID, lease.RunID)
		if err != nil {
			return err
		}
		if err = r.authorizeWorker(c, lease.BotID, lease.RunID, saved.Run.Version, root.Bot.OwnerID); err != nil {
			return err
		}
		// Commit retries may read terminal evidence, but cannot mint extraction authority.
		if !sameBotLease(saved.Run.Lease, lease) {
			return store.ErrBotConflict
		}
		out = store.BotRunInput{Bot: root.Bot, Run: saved.Run, Work: saved.Work.Clone(), Instructions: saved.Instructions, Attachments: saved.Attachments}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// WithBotKnowledgeRotationSnapshot installs trusted complete raw Home readback.
// It is invoked only under scoped SQL root authority, never from model input.
func WithBotKnowledgeRotationSnapshot(c context.Context, snapshot func(context.Context) ([]store.BotKnowledgeFileSummary, error)) context.Context {
	return context.WithValue(c, knowledgeRotationSnapshotKey{}, snapshot)
}

type knowledgeRotationSnapshotKey struct{}

func (r *botRepository) knowledgeRotationInput(c context.Context, tx botDB, v *knowledgeEnvelope, snapshot func(context.Context) ([]store.BotKnowledgeFileSummary, error)) (store.BotKnowledgeRotationInput, error) {
	zero := store.BotKnowledgeRotationInput{}
	root, actor, err := r.knowledgeAuthority(c, tx, v.Record.Input.Source.BotID)
	if err != nil {
		return zero, err
	}
	if root.ActiveRunID != nil {
		return zero, store.ErrBotConflict
	}
	refs, err := decodeKnowledgeRetrievalRun(root)
	if err != nil {
		return zero, err
	}
	if refs.RunID != uuid.Nil {
		prior, err := tx.ReadRun(c, root.Bot.ID, refs.RunID)
		if err != nil {
			return zero, err
		}
		if !prior.Run.Status.Terminal() || prior.Run.Lease.Fence < 1 || prior.TeardownConfirmedFence != prior.Run.Lease.Fence {
			return zero, store.ErrBotConflict
		}
	}
	if err := tx.(botExecutorDB).executorPredecessors(c, root.Bot.ID, uuid.Nil, 0); err != nil {
		return zero, err
	}
	metadata, err := decodeKnowledgeRetention(root)
	if err != nil {
		return zero, err
	}
	heads, err := tx.(botKnowledgeRecallDB).readKnowledgeRecallHeads(c, root.Bot.ID)
	if err != nil {
		return zero, err
	}
	if len(heads) > store.BotKnowledgeRetentionMaxEntries {
		return zero, store.ErrBotKnowledgeQuota
	}
	saved := map[store.BotKnowledgeEntryIdentity]store.BotKnowledgeRetentionEntry{}
	for _, entry := range metadata.Entries {
		saved[entry.Identity] = entry
	}
	in := store.BotKnowledgeRotationInput{Source: v.Record.Input.Source, Decision: *v.Record.Decision, Metadata: *metadata}
	in.Metadata.Entries = []store.BotKnowledgeRetentionEntry{}
	byPath := map[string]store.BotKnowledgeRotationEntry{}
	for _, head := range heads {
		journal, err := tx.(botKnowledgeDB).readKnowledge(c, root.Bot.ID, head.ExtractionID)
		if err != nil {
			return zero, err
		}
		if journal.ActorID != actor || journal.Record.State != store.BotKnowledgeExtractionCommitted || journal.Record.Decision == nil || journal.Record.Input.Source.Sequence > in.Source.Sequence {
			return zero, store.ErrBotKnowledgeRecallInconsistent
		}
		identity := store.BotKnowledgeEntryIdentity{Path: head.Path, Digest: head.Digest, ExtractionID: head.ExtractionID, Revision: head.Revision}
		found := false
		for _, proposal := range journal.Record.Decision.Proposals {
			if proposal.Path == head.Path && skillSHA(proposal.Content) == head.Digest {
				entry := store.BotKnowledgeRotationEntry{Identity: identity, Content: proposal.Content, Bytes: int64(len(proposal.Content)), SourceSequence: journal.Record.Input.Source.Sequence}
				byPath[head.Path] = entry
				in.Active = append(in.Active, entry)
				found = true
			}
		}
		if !found {
			return zero, store.ErrBotKnowledgeRecallInconsistent
		}
		entry, exists := saved[identity]
		if !exists {
			entry = store.BotKnowledgeRetentionEntry{Identity: identity, Protection: store.DefaultBotKnowledgeProtection(identity.Path)}
		}
		in.Metadata.Entries = append(in.Metadata.Entries, entry)
	}
	physical, err := snapshot(c)
	if err != nil {
		return zero, err
	}
	if len(physical) != len(heads) {
		return zero, store.ErrBotKnowledgeRecallInconsistent
	}
	seen := map[string]bool{}
	for _, file := range physical {
		entry, exists := byPath[file.Path]
		if !exists || seen[file.Path] || file.Digest != entry.Identity.Digest || file.Summary != entry.Content || skillSHA(file.Summary) != file.Digest {
			return zero, store.ErrBotKnowledgeRecallInconsistent
		}
		seen[file.Path] = true
	}
	for _, proposal := range in.Decision.Proposals {
		revision := int64(1)
		if old, exists := byPath[proposal.Path]; exists {
			if old.Identity.Revision == math.MaxInt64 {
				return zero, store.ErrBotInvalid
			}
			revision = old.Identity.Revision + 1
		}
		in.Incoming = append(in.Incoming, store.BotKnowledgeRotationEntry{Identity: store.BotKnowledgeEntryIdentity{Path: proposal.Path, Digest: skillSHA(proposal.Content), ExtractionID: v.Record.ID, Revision: revision}, Content: proposal.Content, Bytes: int64(len(proposal.Content)), SourceSequence: in.Source.Sequence})
	}
	// Inventory is context, not a reference. Only literal current paths in
	// immutable evidence or the decision protect an entry; never infer semantic
	// obsolescence. Scan both durable source and selected evidence so omitted
	// history cannot release a source reference. Inputs/decisions and active
	// entries are already size-bounded by their validation contracts.
	texts := []string{in.Decision.Reason}
	addEvidence := func(input store.BotKnowledgeExtractionInput) {
		texts = append(texts, input.OwnerMessage, input.Conversation,
			input.Outcome.Status, input.Outcome.Answer, input.Outcome.Failure, input.Outcome.Review)
		for _, tool := range input.Outcome.Tools {
			texts = append(texts, tool.ID, tool.Name, tool.Arguments, tool.Result, tool.Failure)
		}
	}
	addEvidence(v.Record.Input)
	if v.Record.PreparedInput != nil {
		addEvidence(*v.Record.PreparedInput)
	}
	for _, proposal := range in.Decision.Proposals {
		texts = append(texts, proposal.Content)
	}
	// Substring matching is deliberately conservative around prose/JSON
	// delimiters: an exact literal path also protects when embedded in a larger
	// token. No case folding, basename matching or semantic interpretation.
	for _, entry := range in.Active {
		for _, text := range texts {
			if strings.Contains(text, entry.Identity.Path) {
				in.References = append(in.References, entry.Identity)
				break
			}
		}
	}
	if _, err := r.auth.authorize(c, actor, true); err != nil {
		return zero, err
	}
	return in, c.Err()
}

func (r *botRepository) prepareKnowledgeRotation(c context.Context, l store.BotKnowledgeExtractionLease, revision int64, snapshot func(context.Context) ([]store.BotKnowledgeFileSummary, error)) (int64, error) {
	var refusal error
	err := r.db.Transaction(c, func(tx botDB) error {
		v, err := r.knowledgeLease(c, tx, l)
		if err != nil {
			return err
		}
		if v.Record.Revision != revision || (v.Record.State != store.BotKnowledgeExtractionPrepared && v.Record.State != store.BotKnowledgeExtractionFilesReady) {
			return store.ErrBotConflict
		}
		if v.Record.PublicationPlan != nil || v.Record.PublicationPlanDigest != "" {
			return v.Record.ValidateRotationPublication()
		}
		if blocked, err := tx.(botKnowledgeDB).earlierKnowledgeUnsettled(c, v.Record); err != nil {
			return err
		} else if blocked {
			return store.ErrBotConflict
		}
		if err := tx.(botKnowledgeDB).validateKnowledgeHeads(c, v.Record); err != nil {
			if errors.Is(err, store.ErrBotKnowledgeStaleCAS) {
				refusal = err
				return r.holdKnowledgeStaleCAS(c, tx, v, l, revision)
			}
			return err
		}
		in, err := r.knowledgeRotationInput(c, tx, v, snapshot)
		if err != nil {
			return err
		}
		planned, err := store.PlanBotKnowledgeRotation(in)
		if err != nil {
			if !errors.Is(err, store.ErrBotKnowledgeNoSafeRotation) && !errors.Is(err, store.ErrBotKnowledgeOversizedIncoming) {
				return err
			}
			refusal = err
			v.Record.State = store.BotKnowledgeExtractionHeld
			if errors.Is(err, store.ErrBotKnowledgeNoSafeRotation) {
				v.Record.HoldReason = string(store.BotKnowledgeCapacityNoSafeRotation)
			} else {
				v.Record.HoldReason = string(store.BotKnowledgeCapacityOversizedIncoming)
			}
			v.Record.Revision++
			v.Lease.ExpiresAt = r.clock().UTC().Truncate(time.Microsecond)
			return tx.(botKnowledgeDB).saveKnowledge(c, *v, revision)
		}
		v.Record.PublicationPlan = &planned.Plan
		v.Record.PublicationPlanDigest = store.BotKnowledgeDigest(planned.Plan)
		if err := v.Record.ValidateRotationPublication(); err != nil {
			return err
		}
		v.Record.Revision++
		if err := tx.(botKnowledgeDB).saveKnowledge(c, *v, revision); err != nil {
			return err
		}
		revision = v.Record.Revision
		return c.Err()
	})
	if err == nil && refusal != nil {
		err = refusal
	}
	return revision, err
}

// PublishBotKnowledgeExtraction serializes fresh authority, physical CAS and
// receipt transitions under the repository root lock. No terminal run lease is used.
func PublishBotKnowledgeExtraction(c context.Context, s store.BotStore, l store.BotKnowledgeExtractionLease, revision int64, publish func(context.Context, store.BotKnowledgeExtraction, func(context.Context) error) ([]store.BotKnowledgeFileReadback, error), verify func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error) error {
	r, err := knowledgeRepository(s)
	if err != nil {
		return err
	}
	if publish == nil || verify == nil {
		return store.ErrBotUnsupported
	}
	if snapshot, ok := c.Value(knowledgeRotationSnapshotKey{}).(func(context.Context) ([]store.BotKnowledgeFileSummary, error)); ok && snapshot != nil {
		revision, err = r.prepareKnowledgeRotation(c, l, revision, snapshot)
		if err != nil {
			return err
		}
	}
	stale := false
	physicalStale := false
	physicalQuota := false
	err = r.db.Transaction(c, func(tx botDB) error {
		v, err := r.knowledgeLease(c, tx, l)
		if err != nil {
			return err
		}
		if v.Record.PublicationPlan != nil || v.Record.PublicationPlanDigest != "" {
			if err := v.Record.ValidateRotationPublication(); err != nil {
				return err
			}
			root, err := tx.GetBot(c, l.BotID)
			if err != nil {
				return err
			}
			metadata, err := decodeKnowledgeRetention(root)
			if err != nil {
				return err
			}
			if metadata.Revision != v.Record.PublicationPlan.PolicyRevision || metadata.Policy != v.Record.PublicationPlan.Policy {
				return store.ErrBotConflict
			}
			if root.ActiveRunID != nil {
				return store.ErrBotConflict
			}
			if err := tx.(botExecutorDB).executorPredecessors(c, l.BotID, uuid.Nil, 0); err != nil {
				return err
			}
		}
		if v.Record.Revision != revision || (v.Record.State != store.BotKnowledgeExtractionPrepared && v.Record.State != store.BotKnowledgeExtractionFilesReady) {
			return store.ErrBotConflict
		}
		if blocked, e := tx.(botKnowledgeDB).earlierKnowledgeUnsettled(c, v.Record); e != nil {
			return e
		} else if blocked {
			return store.ErrBotConflict
		}
		if e := tx.(botKnowledgeDB).validateKnowledgeHeads(c, v.Record); e != nil {
			if !errors.Is(e, store.ErrBotKnowledgeStaleCAS) {
				return e
			}
			stale = true
			return r.holdKnowledgeStaleCAS(c, tx, v, l, revision)
		}
		check := func(ctx context.Context) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if l.Validate(r.clock()) != nil {
				return store.ErrBotExpired
			}
			_, err := r.auth.authorize(ctx, v.ActorID, true)
			return err
		}
		readback, err := publish(c, v.Record.Clone(), check)
		if err != nil {
			physicalStale = errors.Is(err, store.ErrBotKnowledgeStaleCAS)
			physicalQuota = errors.Is(err, store.ErrBotKnowledgeQuota)
			return err
		}
		if err := check(c); err != nil {
			return err
		}
		if err := verify(c, l, v.Record.Clone(), readback); err != nil {
			return err
		}
		for _, to := range []store.BotKnowledgeExtractionState{store.BotKnowledgeExtractionFilesReady, store.BotKnowledgeExtractionCommitted} {
			if v.Record.State == to {
				continue
			}
			old := v.Record.Revision
			q := store.BotKnowledgeExtractionTransition{Lease: l, ExpectedRevision: old, From: v.Record.State, To: to, Readback: readback}
			validationRecord := v.Record.Clone()
			validationRecord.PublicationPlan, validationRecord.PublicationPlanDigest = nil, ""
			if err := q.Validate(validationRecord, r.clock()); err != nil {
				return err
			}
			if to == store.BotKnowledgeExtractionCommitted {
				if err := tx.(botKnowledgeDB).commitKnowledgeHeads(c, v.Record); err != nil {
					return err
				}
			}
			v.Record.State = to
			v.Record.Revision++
			if to == store.BotKnowledgeExtractionCommitted {
				v.Lease.ExpiresAt = r.clock().UTC().Truncate(time.Microsecond)
			}
			if err := tx.(botKnowledgeDB).saveKnowledge(c, *v, old); err != nil {
				return err
			}
		}
		return c.Err()
	})
	if physicalQuota {
		err = r.db.Transaction(c, func(tx botDB) error {
			v, err := r.knowledgeLease(c, tx, l)
			if err != nil {
				return err
			}
			if v.Record.Revision != revision || (v.Record.State != store.BotKnowledgeExtractionPrepared && v.Record.State != store.BotKnowledgeExtractionFilesReady) {
				return store.ErrBotConflict
			}
			if err := tx.(botKnowledgeDB).validateKnowledgeHeads(c, v.Record); err != nil {
				return err
			}
			if v.Record.PublicationPlan != nil {
				root, err := tx.GetBot(c, l.BotID)
				if err != nil {
					return err
				}
				metadata, err := decodeKnowledgeRetention(root)
				if err != nil {
					return err
				}
				if metadata.Revision != v.Record.PublicationPlan.PolicyRevision || root.ActiveRunID != nil {
					return store.ErrBotConflict
				}
			}
			v.Record.State = store.BotKnowledgeExtractionHeld
			v.Record.HoldReason = string(store.BotKnowledgeCapacityQuota)
			v.Record.Revision++
			v.Lease.ExpiresAt = r.clock().UTC().Truncate(time.Microsecond)
			return tx.(botKnowledgeDB).saveKnowledge(c, *v, revision)
		})
		if err == nil {
			return store.ErrBotKnowledgeQuota
		}
	}
	if physicalStale {
		// The physical transaction rolled back. Reacquire root authority and
		// recheck revision + lease before committing the terminal classification.
		err = r.db.Transaction(c, func(tx botDB) error {
			v, e := r.knowledgeLease(c, tx, l)
			if e != nil {
				return e
			}
			if e = tx.(botKnowledgeDB).validateKnowledgeHeads(c, v.Record); e != nil && !errors.Is(e, store.ErrBotKnowledgeStaleCAS) {
				return e
			}
			return r.holdKnowledgeStaleCAS(c, tx, v, l, revision)
		})
		stale = err == nil
	}
	if err == nil && stale {
		return store.ErrBotKnowledgeStaleCAS
	}
	return err
}

func (r *botRepository) holdKnowledgeStaleCAS(c context.Context, tx botDB, v *knowledgeEnvelope, l store.BotKnowledgeExtractionLease, revision int64) error {
	q := store.BotKnowledgeExtractionTransition{Lease: l, ExpectedRevision: revision, From: v.Record.State, To: store.BotKnowledgeExtractionHeld, Reason: store.BotKnowledgeHoldStaleCAS}
	validationRecord := v.Record.Clone()
	if validationRecord.PublicationPlan != nil {
		if err := validationRecord.ValidateRotationPublication(); err != nil {
			return err
		}
	}
	validationRecord.PublicationPlan, validationRecord.PublicationPlanDigest = nil, ""
	if e := q.Validate(validationRecord, r.clock()); e != nil {
		return e
	}
	v.Record.State = q.To
	v.Record.HoldReason = q.Reason
	v.Record.Revision++
	v.Lease.ExpiresAt = r.clock().UTC().Truncate(time.Microsecond)
	return tx.(botKnowledgeDB).saveKnowledge(c, *v, revision)
}

// RecordBotKnowledgeUsage persists the cumulative shared meter without modifying
// the terminal lease. Record outstanding holds BEFORE generation, never refund a crash.
func RecordBotKnowledgeUsage(c context.Context, s store.BotStore, source store.BotKnowledgeExtractionSource, lease store.BotKnowledgeExtractionLease, usage store.BotUsage) error {
	r, err := knowledgeRepository(s)
	if err != nil {
		return err
	}
	return r.db.Transaction(c, func(tx botDB) error {
		v, err := r.knowledgeLease(c, tx, lease)
		if err != nil {
			return err
		}
		if v.Record.Input.Source != source {
			return store.ErrBotConflict
		}
		if v.Record.State != store.BotKnowledgeExtractionExtracting {
			return store.ErrBotConflict
		}
		saved, err := tx.ReadRun(c, source.BotID, source.RunID)
		if err != nil {
			return err
		}
		old := saved.Run.Usage
		if v.UsageBase == nil {
			base := old
			v.UsageBase = &base
			if err := tx.(botKnowledgeDB).saveKnowledge(c, *v, v.Record.Revision); err != nil {
				return err
			}
		}
		base := *v.UsageBase
		for _, pair := range [][2]int64{{usage.InputTokens, base.InputTokens}, {usage.OutputTokens, base.OutputTokens}, {usage.ToolCalls, base.ToolCalls}, {usage.RuntimeNanos, base.RuntimeNanos}} {
			if pair[0] < 0 || pair[1] < 0 || pair[0] > math.MaxInt64-pair[1] {
				return store.ErrBotInvalid
			}
		}
		if usage.CostMicros != nil && (*usage.CostMicros < 0 || (base.CostMicros != nil && (*base.CostMicros < 0 || *usage.CostMicros > math.MaxInt64-*base.CostMicros))) {
			return store.ErrBotInvalid
		}
		usage.InputTokens += base.InputTokens
		usage.OutputTokens += base.OutputTokens
		usage.ToolCalls += base.ToolCalls
		usage.RuntimeNanos += base.RuntimeNanos
		if usage.CostMicros != nil && base.CostMicros != nil {
			cost := *usage.CostMicros + *base.CostMicros
			usage.CostMicros = &cost
		} else {
			usage.CostMicros = nil
		}
		if !saved.Run.Status.Terminal() || usage.InputTokens < base.InputTokens || usage.OutputTokens < base.OutputTokens || usage.ToolCalls < base.ToolCalls || usage.RuntimeNanos < base.RuntimeNanos {
			return store.ErrBotConflict
		}
		saved.Run.Usage = usage
		var codec *botContentCodec
		switch d := tx.(type) {
		case personalBotDB:
			codec = d.contentCodec()
		case teamBotDB:
			codec = d.contentCodec()
		default:
			return store.ErrBotUnsupported
		}
		data, err := codec.encodeRun(c, *saved)
		if err != nil {
			return err
		}
		var n int
		switch d := tx.(type) {
		case personalBotDB:
			n, err = d.client.BotRun.Update().Where(personalbotrun.IDEQ(source.RunID), personalbotrun.BotIDEQ(source.BotID)).SetData(data).Save(c)
		case teamBotDB:
			n, err = d.client.BotRun.Update().Where(teambotrun.IDEQ(source.RunID), teambotrun.BotIDEQ(source.BotID)).SetData(data).Save(c)
		default:
			return store.ErrBotUnsupported
		}
		if err != nil {
			return err
		}
		if n != 1 {
			return store.ErrBotConflict
		}
		return c.Err()
	})
}

type knowledgeEnvelope struct {
	UsageBase *store.BotUsage                   `json:"usage_base,omitempty"`
	Record    store.BotKnowledgeExtraction      `json:"record"`
	Lease     store.BotKnowledgeExtractionLease `json:"lease"`
	ActorID   uuid.UUID                         `json:"actor_id"`
	RootFence int64                             `json:"root_fence"`
}
type botKnowledgePendingDB interface {
	readPendingKnowledge(context.Context, uuid.UUID, store.BotKnowledgeExtractionPendingQuery, int, uuid.UUID) ([]store.BotKnowledgeExtraction, error)
}

func (r *botRepository) ListPendingBotKnowledgeExtractions(c context.Context, id store.BotID, q store.BotKnowledgeExtractionPendingQuery) ([]store.BotKnowledgeExtraction, error) {
	if _, e := r.Get(c, id); e != nil {
		return nil, e
	}
	if q.Now.IsZero() || strings.TrimSpace(q.WorkerID) == "" {
		return nil, store.ErrBotInvalid
	}
	if strings.HasPrefix(q.Page.After, "knowledge-v1:") {
		parts := strings.Split(q.Page.After, ":")
		if len(parts) != 3 {
			return nil, store.ErrBotInvalid
		}
		seq, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || seq < 1 {
			return nil, store.ErrBotInvalid
		}
		q.AfterSequence, q.Page.After = seq, parts[2]
	}
	limit, after, e := botPage(q.Page)
	if e != nil {
		return nil, e
	}
	d, ok := r.db.(botKnowledgePendingDB)
	if !ok {
		return nil, store.ErrBotUnsupported
	}
	// Typed SQLite timestamps are stored in UTC; use the same representation for
	// lease comparisons (PostgreSQL compares the equivalent instant directly).
	q.Now = q.Now.UTC()
	return d.readPendingKnowledge(c, id, q, limit, after)
}

type botKnowledgeDB interface {
	earlierKnowledgeUnsettled(context.Context, store.BotKnowledgeExtraction) (bool, error)
	lockKnowledgeRoot(context.Context, uuid.UUID) error
	readKnowledge(context.Context, uuid.UUID, uuid.UUID) (*knowledgeEnvelope, error)
	findKnowledge(context.Context, store.BotKnowledgeExtractionSource) (*knowledgeEnvelope, error)
	saveKnowledge(context.Context, knowledgeEnvelope, int64) error
	validateKnowledgeHeads(context.Context, store.BotKnowledgeExtraction) error
	commitKnowledgeHeads(context.Context, store.BotKnowledgeExtraction) error
}

// WithBotKnowledgePublicationVerifier is trusted composition wiring. The verifier
// must resolve actual retained bytes and original expected file digests at this
// exact extraction fence; HTTP/model supplied readback is never a receipt.
func WithBotKnowledgePublicationVerifier(ctx context.Context, verify func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error) context.Context {
	return context.WithValue(ctx, knowledgeVerifierKey{}, verify)
}

type knowledgeVerifierKey struct{}
type knowledgeSourceVerifierKey struct{}

// WithBotKnowledgeSourceVerifier binds the complete redacted history, tools,
// review and prior-file snapshot to issuer-owned durable evidence. The callback
// must never accept model/caller claims as canonical evidence.
func WithBotKnowledgeSourceVerifier(ctx context.Context, verify func(context.Context, store.BotKnowledgeExtractionInput) error) context.Context {
	return context.WithValue(ctx, knowledgeSourceVerifierKey{}, verify)
}

func (r *botRepository) knowledgeAuthority(c context.Context, tx botDB, b uuid.UUID) (*botStoredRecord, uuid.UUID, error) {
	if err := c.Err(); err != nil {
		return nil, uuid.Nil, err
	}
	d, ok := tx.(botKnowledgeDB)
	if !ok {
		return nil, uuid.Nil, store.ErrBotUnsupported
	}
	if err := d.lockKnowledgeRoot(c, b); err != nil {
		return nil, uuid.Nil, err
	}
	root, err := tx.GetBot(c, b)
	if err != nil {
		return nil, uuid.Nil, err
	}
	actor, err := r.auth.authorize(c, root.Bot.OwnerID, true)
	if err != nil {
		return nil, uuid.Nil, err
	}
	if root.Metadata["restore_reconciliation_required"] == true && !trustedRestoredHomeAdmission(root) {
		return nil, uuid.Nil, store.ErrBotConflict
	}
	// Draft Bots can execute owner-admitted interactive turns. Learning those
	// turns does not activate the Bot or authorize scheduled work.
	if root.Bot.Status != store.BotActive && root.Bot.Status != store.BotPaused {
		return nil, uuid.Nil, store.ErrBotConflict
	}
	return root, actor, nil
}

// enqueueBotKnowledgeExtractionTx is the atomic CommitRun hook. Call after the
// canonical result activity has been inserted, using the redacted complete turn.
// It never claims a run lease or calls a model.
func (r *botRepository) enqueueBotKnowledgeExtractionTx(c context.Context, tx botDB, input store.BotKnowledgeExtractionInput) (*store.BotKnowledgeExtraction, error) {
	if input.Source.Validate() != nil {
		return nil, store.ErrBotInvalid
	}
	root, actor, err := r.knowledgeAuthority(c, tx, input.Source.BotID)
	if err != nil {
		return nil, err
	}
	db := tx.(botKnowledgeDB)
	if existing, e := db.findKnowledge(c, input.Source); e == nil {
		if !reflect.DeepEqual(existing.Record.Input, input) {
			return nil, store.ErrBotConflict
		}
		out := existing.Record.Clone()
		return &out, nil
	} else if !errors.Is(e, store.ErrBotNotFound) {
		return nil, e
	}
	run, err := tx.ReadRun(c, input.Source.BotID, input.Source.RunID)
	if err != nil {
		return nil, err
	}
	if !run.Run.Status.Terminal() || run.Run.FinishedAt == nil || run.CommitHash == "" || run.Run.Version != input.Source.Version || string(run.Run.Status) != input.Outcome.Status || run.Instructions != input.OwnerMessage || run.Run.Report.Summary != input.Outcome.Answer {
		return nil, fmt.Errorf("knowledge canonical run terminal=%v finished=%v commit=%v version=%v status=%v instructions=%v answer=%v: %w", run.Run.Status.Terminal(), run.Run.FinishedAt != nil, run.CommitHash != "", run.Run.Version == input.Source.Version, string(run.Run.Status) == input.Outcome.Status, run.Instructions == input.OwnerMessage, run.Run.Report.Summary == input.Outcome.Answer, store.ErrBotConflict)
	}
	activity, err := tx.FindActivity(c, input.Source.BotID, "result:"+run.Run.ID.String()+":"+knowledgeFenceString(run.Run.Lease.Fence))
	if err != nil {
		return nil, err
	}
	if activity.Sequence != input.Source.Sequence || activity.RunID == nil || *activity.RunID != input.Source.RunID || activity.Kind != store.BotActivityReport {
		return nil, fmt.Errorf("knowledge activity sequence=%v run=%v kind=%v: %w", activity.Sequence == input.Source.Sequence, activity.RunID != nil && *activity.RunID == input.Source.RunID, activity.Kind == store.BotActivityReport, store.ErrBotConflict)
	}
	if input.Source.OutcomeDigest != store.BotKnowledgeDigest(input.Outcome) {
		return nil, store.ErrBotConflict
	}
	// Validate issuer evidence before applying the trusted retention policy.
	verify, ok := c.Value(knowledgeSourceVerifierKey{}).(func(context.Context, store.BotKnowledgeExtractionInput) error)
	if !ok || verify == nil {
		return nil, store.ErrBotUnsupported
	}
	if err = verify(c, input.Clone()); err != nil {
		return nil, err
	}
	reason := ""
	if sanitize, ok := c.Value(knowledgeInputSanitizerKey{}).(knowledgeInputSanitizer); ok {
		input, reason, err = sanitize(c, input.Clone())
		if err != nil {
			return nil, err
		}
	}
	if reason == "" {
		if err := input.Validate(); err != nil {
			return nil, err
		}
	}
	d := tx.(botKnowledgeDB)
	old, err := d.findKnowledge(c, input.Source)
	if err == nil {
		if !reflect.DeepEqual(old.Record.Input, input) {
			return nil, store.ErrBotConflict
		}
		v := old.Record.Clone()
		return &v, nil
	}
	if !errors.Is(err, store.ErrBotNotFound) {
		return nil, err
	}
	v := knowledgeEnvelope{Record: store.BotKnowledgeExtraction{ID: uuid.New(), Input: input.Clone(), State: store.BotKnowledgeExtractionPending, Revision: 1}, ActorID: actor, RootFence: root.Fence}
	if reason != "" {
		v.Record.State = store.BotKnowledgeExtractionHeld
		v.Record.HoldReason = reason
	}
	if err = d.saveKnowledge(c, v, 0); err != nil {
		return nil, err
	}
	out := v.Record.Clone()
	return &out, nil
}
func (r *botRepository) EnqueueBotKnowledgeExtraction(c context.Context, input store.BotKnowledgeExtractionInput) (out *store.BotKnowledgeExtraction, err error) {
	err = r.db.Transaction(c, func(tx botDB) error {
		var e error
		out, e = r.enqueueBotKnowledgeExtractionTx(c, tx, input)
		return e
	})
	return
}
func (r *botRepository) ReadBotKnowledgeExtraction(c context.Context, s store.BotKnowledgeExtractionSource) (*store.BotKnowledgeExtraction, error) {
	if s.Validate() != nil {
		return nil, store.ErrBotInvalid
	}
	if _, e := r.Get(c, s.BotID); e != nil {
		return nil, e
	}
	d, ok := r.db.(botKnowledgeDB)
	if !ok {
		return nil, store.ErrBotUnsupported
	}
	v, e := d.findKnowledge(c, s)
	if e != nil {
		return nil, e
	}
	out := v.Record.Clone()
	return &out, nil
}
func (r *botRepository) ClaimBotKnowledgeExtraction(c context.Context, s store.BotKnowledgeExtractionSource, worker string, ttl time.Duration) (lease store.BotKnowledgeExtractionLease, err error) {
	if s.Validate() != nil || strings.TrimSpace(worker) == "" || ttl <= 0 || ttl > 5*time.Minute {
		return lease, store.ErrBotInvalid
	}
	uncertain := false
	err = r.db.Transaction(c, func(tx botDB) error {
		root, actor, e := r.knowledgeAuthority(c, tx, s.BotID)
		if e != nil {
			return e
		}
		d := tx.(botKnowledgeDB)
		v, e := d.findKnowledge(c, s)
		if e != nil {
			return e
		}
		if actor != v.ActorID {
			return store.ErrBotForbidden
		}
		now := r.clock()
		if v.Lease.Fence > 0 && now.Before(v.Lease.ExpiresAt) && !(v.Lease.WorkerID == worker && (v.Record.State == store.BotKnowledgeExtractionPrepared || v.Record.State == store.BotKnowledgeExtractionFilesReady)) {
			return store.ErrBotConflict
		}
		if v.Record.State == store.BotKnowledgeExtractionExtracting {
			old := v.Record.Revision
			v.Record.State = store.BotKnowledgeExtractionHeld
			v.Record.HoldReason = "model_uncertain"
			v.Record.Revision++
			v.Lease.ExpiresAt = now.UTC().Truncate(time.Microsecond)
			uncertain = true
			return d.saveKnowledge(c, *v, old)
		}
		switch v.Record.State {
		case store.BotKnowledgeExtractionPending, store.BotKnowledgeExtractionPrepared, store.BotKnowledgeExtractionFilesReady, store.BotKnowledgeExtractionHeld:
		default:
			return store.ErrBotConflict
		}
		if v.Record.State == store.BotKnowledgeExtractionPending || v.Record.State == store.BotKnowledgeExtractionPrepared || v.Record.State == store.BotKnowledgeExtractionFilesReady {
			if blocked, e := d.earlierKnowledgeUnsettled(c, v.Record); e != nil {
				return e
			} else if blocked {
				return store.ErrBotConflict
			}
		}
		// Canonicalize before storing typed timestamps and JSON: PostgreSQL
		// retains microseconds, while exact lease comparisons protect fences.
		// Uncertain Held may only be claimed to abort, never to regenerate.
		lease = store.BotKnowledgeExtractionLease{BotID: s.BotID, ExtractionID: v.Record.ID, WorkerID: worker, Fence: v.Lease.Fence + 1, ExpiresAt: now.Add(ttl).UTC().Truncate(time.Microsecond)}
		v.Lease = lease
		v.RootFence = root.Fence
		return d.saveKnowledge(c, *v, v.Record.Revision)
	})
	if err == nil && uncertain {
		err = store.ErrBotConflict
	}
	return
}
func (r *botRepository) knowledgeLease(c context.Context, tx botDB, l store.BotKnowledgeExtractionLease) (*knowledgeEnvelope, error) {
	root, actor, e := r.knowledgeAuthority(c, tx, l.BotID)
	if e != nil {
		return nil, e
	}
	v, e := tx.(botKnowledgeDB).readKnowledge(c, l.BotID, l.ExtractionID)
	if e != nil {
		return nil, e
	}
	if actor != v.ActorID {
		return nil, store.ErrBotForbidden
	}
	if l.Validate(r.clock()) != nil {
		return nil, store.ErrBotExpired
	}
	if v.Lease.BotID != l.BotID || v.Lease.ExtractionID != l.ExtractionID || v.Lease.WorkerID != l.WorkerID || v.Lease.Fence != l.Fence || !v.Lease.ExpiresAt.Equal(l.ExpiresAt) || root.Fence != v.RootFence {
		return nil, store.ErrBotConflict
	}
	return v, nil
}
func (r *botRepository) PrepareBotKnowledgeExtraction(c context.Context, l store.BotKnowledgeExtractionLease, revision int64, input store.BotKnowledgeExtractionInput) (out *store.BotKnowledgeExtraction, err error) {
	err = r.db.Transaction(c, func(tx botDB) error {
		v, e := r.knowledgeLease(c, tx, l)
		if e != nil {
			return e
		}
		if v.Record.State != store.BotKnowledgeExtractionPending || v.Record.Revision != revision {
			return store.ErrBotConflict
		}
		if blocked, e := tx.(botKnowledgeDB).earlierKnowledgeUnsettled(c, v.Record); e != nil {
			return e
		} else if blocked {
			return store.ErrBotConflict
		}
		if v.Record.PreparedInput != nil {
			out = &v.Record
			return nil
		}
		i := input.Clone()
		v.Record.PreparedInput = &i
		v.Record.PreparedInputDigest = store.BotKnowledgeDigest(i)
		if e := v.Record.ValidatePreparedInput(); e != nil {
			return e
		}
		v.Record.Revision++
		if e := tx.(botKnowledgeDB).saveKnowledge(c, *v, revision); e != nil {
			return e
		}
		out = &v.Record
		return nil
	})
	return
}

func (r *botRepository) BeginBotKnowledgeExtraction(c context.Context, l store.BotKnowledgeExtractionLease, revision int64) (out *store.BotKnowledgeExtraction, started bool, err error) {
	err = r.db.Transaction(c, func(tx botDB) error {
		v, e := r.knowledgeLease(c, tx, l)
		if e != nil {
			return e
		}
		if v.Record.State != store.BotKnowledgeExtractionPending {
			out = &v.Record
			return nil
		}
		if v.Record.Revision != revision {
			return store.ErrBotConflict
		}
		if blocked, e := tx.(botKnowledgeDB).earlierKnowledgeUnsettled(c, v.Record); e != nil {
			return e
		} else if blocked {
			return store.ErrBotConflict
		}
		v.Record.AttemptID = uuid.New()
		v.Record.State = store.BotKnowledgeExtractionExtracting
		v.Record.Revision++
		if e = tx.(botKnowledgeDB).saveKnowledge(c, *v, revision); e != nil {
			return e
		}
		out = &v.Record
		started = true
		return nil
	})
	return
}
func (r *botRepository) TransitionBotKnowledgeExtraction(c context.Context, q store.BotKnowledgeExtractionTransition) (out *store.BotKnowledgeExtraction, err error) {
	stale := false
	err = r.db.Transaction(c, func(tx botDB) error {
		v, e := r.knowledgeLease(c, tx, q.Lease)
		if e != nil {
			return e
		}
		if e = q.Validate(v.Record, r.clock()); e != nil {
			return e
		}
		if q.To == store.BotKnowledgeExtractionFilesReady || q.To == store.BotKnowledgeExtractionCommitted {
			if e = tx.(botKnowledgeDB).validateKnowledgeHeads(c, v.Record); e != nil {
				if !errors.Is(e, store.ErrBotKnowledgeStaleCAS) {
					return e
				}
				stale = true
				return r.holdKnowledgeStaleCAS(c, tx, v, q.Lease, q.ExpectedRevision)
			}
			verify, ok := c.Value(knowledgeVerifierKey{}).(func(context.Context, store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction, []store.BotKnowledgeFileReadback) error)
			if !ok || verify == nil {
				return store.ErrBotUnsupported
			}
			if e = verify(c, q.Lease, v.Record.Clone(), q.Readback); e != nil {
				return e
			}
		}
		if q.Decision != nil {
			decision := q.Decision.Clone()
			v.Record.Decision = &decision
			v.Record.DecisionDigest = q.DecisionDigest
		}
		if q.To == store.BotKnowledgeExtractionCommitted {
			if e = tx.(botKnowledgeDB).commitKnowledgeHeads(c, v.Record); e != nil {
				return e
			}
		}
		v.Record.State = q.To
		v.Record.Revision++
		v.Record.HoldReason = q.Reason
		if q.To == store.BotKnowledgeExtractionCommitted || q.To == store.BotKnowledgeExtractionNoChange || q.To == store.BotKnowledgeExtractionHeld || q.To == store.BotKnowledgeExtractionAborted {
			v.Lease.ExpiresAt = r.clock().UTC().Truncate(time.Microsecond)
		}
		if e = tx.(botKnowledgeDB).saveKnowledge(c, *v, q.ExpectedRevision); e != nil {
			return e
		}
		out = &v.Record
		return c.Err()
	})
	if err == nil && stale {
		err = store.ErrBotKnowledgeStaleCAS
	}
	return
}

// sameBotLease compares leases by value. ExpiresAt is compared as an instant:
// a timestamp read back from PostgreSQL carries a different *time.Location than
// the one the worker holds, so struct equality would never match.
func sameBotLease(a, b store.BotLease) bool {
	return a.BotID == b.BotID && a.RunID == b.RunID && a.WorkerID == b.WorkerID && a.Fence == b.Fence && a.ExpiresAt.Equal(b.ExpiresAt)
}
