package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestBotKnowledgeRetentionReviewedPolicy(t *testing.T) {
	id := BotKnowledgeEntryIdentity{Path: "procedures/derived.md", Digest: strings.Repeat("a", 64), ExtractionID: uuid.New(), Revision: 1}
	p := BotKnowledgeReviewedPolicy{Review: BotKnowledgeOwnerReview{ActorID: uuid.NewString(), Reason: "explicit derived note review", Action: BotKnowledgeRetentionMarkObsolete, PolicyRevision: 1}, ObsoleteDerivedNote: true}
	m := BotKnowledgeRetentionMetadata{Version: 1, Revision: 1, Policy: DefaultBotKnowledgeRetentionPolicy(), Entries: []BotKnowledgeRetentionEntry{{Identity: id, Protection: DefaultBotKnowledgeProtection(id.Path), ReviewedPolicy: &p}}}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	clone := m.Clone()
	clone.Entries[0].ReviewedPolicy.Review.Reason = "changed"
	if p.Review.Reason == "changed" {
		t.Fatal("review policy alias")
	}
	for _, path := range []string{"preferences/owner.md", "failures/safety.md", "knowledge/general.md"} {
		m.Entries[0].Identity.Path = path
		m.Entries[0].Protection = DefaultBotKnowledgeProtection(path)
		if m.Validate() == nil {
			t.Fatal("unsafe obsolete policy", path)
		}
	}
}

func rotationTestEntry(path, content string, sequence int64) BotKnowledgeRotationEntry {
	sum := sha256.Sum256([]byte(content))
	return BotKnowledgeRotationEntry{Identity: BotKnowledgeEntryIdentity{Path: path, Digest: hex.EncodeToString(sum[:]), ExtractionID: uuid.NewSHA1(uuid.Nil, []byte(path)), Revision: 1}, Content: content, Bytes: int64(len(content)), SourceSequence: sequence}
}

func rotationTestInput(active ...BotKnowledgeRotationEntry) BotKnowledgeRotationInput {
	in := BotKnowledgeRotationInput{Source: knowledgeTestInput().Source, Active: active, Metadata: BotKnowledgeRetentionMetadata{Version: 1, Revision: 1, Policy: DefaultBotKnowledgeRetentionPolicy()}}
	in.Source.Sequence = 100
	in.Metadata.Policy.MaxEntries = len(active)
	if len(active) == 0 {
		in.Metadata.Policy.MaxEntries = 1
	}
	for _, e := range active {
		in.Metadata.Entries = append(in.Metadata.Entries, BotKnowledgeRetentionEntry{Identity: e.Identity, Protection: DefaultBotKnowledgeProtection(e.Identity.Path)})
	}
	rotationTestIncoming(&in, rotationTestEntry("knowledge/new.md", "new lesson", 100))
	return in
}

func rotationTestIncoming(in *BotKnowledgeRotationInput, entries ...BotKnowledgeRotationEntry) {
	entries = append([]BotKnowledgeRotationEntry(nil), entries...)
	for n := range entries {
		entries[n].Identity.ExtractionID = uuid.NewSHA1(uuid.Nil, []byte("incoming-extraction"))
	}
	in.Incoming = entries
	in.Decision = BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: BotKnowledgeDecisionChanges, Reason: "lesson"}
	for _, e := range entries {
		kind := BotKnowledgeProposalKnowledge
		switch strings.SplitN(e.Identity.Path, "/", 2)[0] {
		case "preferences":
			kind = BotKnowledgeProposalPreference
		case "procedures":
			kind = BotKnowledgeProposalProcedure
		case "failures":
			kind = BotKnowledgeProposalFailure
		}
		p := BotKnowledgeProposal{Kind: kind, Path: e.Identity.Path, Content: e.Content}
		for _, old := range in.Active {
			if old.Identity.Path == p.Path {
				p.ExpectedDigest = old.Identity.Digest
			}
		}
		in.Decision.Proposals = append(in.Decision.Proposals, p)
	}
}

func rotationTestReview(old, replacement BotKnowledgeRotationEntry) BotKnowledgeReviewedChange {
	return BotKnowledgeReviewedChange{Kind: BotKnowledgeReviewedSupersession, Identity: old.Identity, Replacement: replacement.Identity, Relationship: BotKnowledgeReviewedSameTopic, Topic: "owner-reviewed topic", OwnerReviewed: true}
}

func TestBotKnowledgeRotationRanking(t *testing.T) {
	for _, tc := range []struct {
		name                                         string
		usesA, usesB, lastA, lastB, sourceA, sourceB int64
		want                                         string
	}{
		{"usage", 0, 1, 0, 9, 1, 1, "knowledge/a.md"},
		{"last_used", 1, 1, 7, 6, 1, 1, "knowledge/b.md"},
		{"source", 0, 0, 0, 0, 3, 2, "knowledge/b.md"},
		{"stable_path", 0, 0, 0, 0, 1, 1, "knowledge/a.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := rotationTestInput(rotationTestEntry("knowledge/a.md", "a", tc.sourceA), rotationTestEntry("knowledge/b.md", "b", tc.sourceB))
			in.Metadata.Entries[0].SuccessfulUses, in.Metadata.Entries[1].SuccessfulUses = tc.usesA, tc.usesB
			in.Metadata.Entries[0].LastUsedSequence, in.Metadata.Entries[1].LastUsedSequence = tc.lastA, tc.lastB
			got, err := PlanBotKnowledgeRotation(in)
			if err != nil || len(got.Plan.Retirements) != 1 || got.Plan.Retirements[0].Identity.Path != tc.want {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
	t.Run("supersession_before_duplicate_before_lower_value", func(t *testing.T) {
		a, b, c, d := rotationTestEntry("knowledge/a.md", "a", 1), rotationTestEntry("knowledge/b.md", "copy", 2), rotationTestEntry("knowledge/c.md", "copy", 2), rotationTestEntry("knowledge/d.md", "d", 1)
		in := rotationTestInput(a, b, c, d)
		in.Metadata.Policy.MaxEntries = 2
		in.Reviewed = []BotKnowledgeReviewedChange{rotationTestReview(d, in.Incoming[0])}
		in.Metadata.Entries[3].SuccessfulUses, in.Metadata.Entries[3].LastUsedSequence = 100, 99
		got, err := PlanBotKnowledgeRotation(in)
		want := []BotKnowledgePlannedRetirement{{Identity: d.Identity, Reason: BotKnowledgeRotationSuperseded}, {Identity: b.Identity, Reason: BotKnowledgeRotationDuplicate}, {Identity: a.Identity, Reason: BotKnowledgeRotationLowerValue}}
		if err != nil || !reflect.DeepEqual(got.Plan.Retirements, want) {
			t.Fatalf("%+v %v", got, err)
		}
	})
}

func TestBotKnowledgeRetentionPersistedObsoletePlanner(t *testing.T) {
	a := rotationTestEntry("procedures/derived.md", "old note", 1)
	in := rotationTestInput(a)
	in.Metadata.Entries[0].ReviewedPolicy = &BotKnowledgeReviewedPolicy{Review: BotKnowledgeOwnerReview{ActorID: uuid.NewString(), Reason: "derived note explicitly obsolete", Action: BotKnowledgeRetentionMarkObsolete, PolicyRevision: 1}, ObsoleteDerivedNote: true}
	got, err := PlanBotKnowledgeRotation(in)
	if err != nil || len(got.Plan.Retirements) != 1 {
		t.Fatal(got, err)
	}
	in.Metadata.Entries[0].Protection = append(in.Metadata.Entries[0].Protection, BotKnowledgeProtectionPinned)
	if _, err := PlanBotKnowledgeRotation(in); !errors.Is(err, ErrBotKnowledgeNoSafeRotation) {
		t.Fatal("obsolete released pin", err)
	}
}

func TestBotKnowledgeRotationProtectedEntries(t *testing.T) {
	for _, tc := range []struct {
		name, path        string
		reason            BotKnowledgeProtectionReason
		reference, review bool
	}{
		{"preference", "preferences/owner.md", "", false, false},
		{"procedure", "procedures/how.md", "", false, false},
		{"failure", "failures/safety.md", "", false, false},
		{"pin", "knowledge/pin.md", BotKnowledgeProtectionPinned, false, false},
		{"reference_metadata", "knowledge/ref.md", BotKnowledgeProtectionReferenced, false, false},
		{"conflict", "knowledge/conflict.md", BotKnowledgeProtectionAmbiguous, false, false},
		{"reference_input", "knowledge/ref.md", "", true, false},
		{"review_does_not_release_procedure_metadata", "knowledge/procedure.md", BotKnowledgeProtectionProcedure, false, true},
		{"review_does_not_release_failure_metadata", "knowledge/safety.md", BotKnowledgeProtectionFailure, false, true},
		{"review_does_not_release_pin", "knowledge/pin.md", BotKnowledgeProtectionPinned, false, true},
		{"review_does_not_release_conflict", "knowledge/conflict.md", BotKnowledgeProtectionAmbiguous, false, true},
		{"review_does_not_release_reference", "knowledge/ref.md", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := rotationTestEntry(tc.path, "protected", 1)
			in := rotationTestInput(a, rotationTestEntry("knowledge/safe.md", "safe", 2))
			if tc.reason != "" {
				in.Metadata.Entries[0].Protection = append(in.Metadata.Entries[0].Protection, tc.reason)
			}
			if tc.reference {
				in.References = []BotKnowledgeEntryIdentity{a.Identity}
			}
			if tc.review {
				in.Reviewed = []BotKnowledgeReviewedChange{rotationTestReview(a, in.Incoming[0])}
			}
			got, err := PlanBotKnowledgeRotation(in)
			if err != nil || len(got.Plan.Retirements) != 1 || got.Plan.Retirements[0].Identity.Path != "knowledge/safe.md" {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
	for _, path := range []string{"procedures/derived.md", "failures/derived.md", "preferences/owner.md"} {
		t.Run("reviewed_"+path, func(t *testing.T) {
			a := rotationTestEntry(path, "old", 1)
			in := rotationTestInput(a)
			if strings.HasPrefix(path, "preferences/") {
				rotationTestIncoming(&in, rotationTestEntry("preferences/new.md", "new", 100))
				in.Reviewed = []BotKnowledgeReviewedChange{rotationTestReview(a, in.Incoming[0])}
			} else {
				in.Reviewed = []BotKnowledgeReviewedChange{{Kind: BotKnowledgeReviewedObsolete, Identity: a.Identity, OwnerReviewed: true, DerivedNote: true}}
			}
			if in.Metadata.Validate() != nil {
				t.Fatal("default protections weakened")
			}
			got, err := PlanBotKnowledgeRotation(in)
			if err != nil || len(got.Plan.Retirements) != 1 || got.Plan.Retirements[0].Reason != BotKnowledgeRotationSuperseded {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
	for _, mode := range []string{"live_lease", "resumable"} {
		t.Run(mode, func(t *testing.T) {
			in := rotationTestInput(rotationTestEntry("knowledge/a.md", "a", 1))
			in.LiveLease, in.ResumableWork = mode == "live_lease", mode == "resumable"
			got, err := PlanBotKnowledgeRotation(in)
			var deferred *BotKnowledgeRotationDeferredError
			if !errors.As(err, &deferred) || !deferred.Retryable() || !errors.Is(err, ErrBotKnowledgeRotationDeferred) || !reflect.DeepEqual(got, BotKnowledgeRotationResult{}) {
				t.Fatalf("%+v %v", got, err)
			}
			in.Metadata.Policy.MaxEntries = 2
			if got, err = PlanBotKnowledgeRotation(in); err != nil || len(got.Plan.Retirements) != 0 {
				t.Fatalf("fitting addition deferred: %v", err)
			}
		})
	}
}

func TestBotKnowledgeRotationFileAndByteLimits(t *testing.T) {
	t.Run("64_files_exact_and_over", func(t *testing.T) {
		var entries []BotKnowledgeRotationEntry
		for n := 0; n < 64; n++ {
			entries = append(entries, rotationTestEntry(fmt.Sprintf("knowledge/%02d.md", n), fmt.Sprint(n), 1))
		}
		in := rotationTestInput(entries...)
		got, err := PlanBotKnowledgeRotation(in)
		if err != nil || len(got.Projected) != 64 || len(got.Plan.Retirements) != 1 {
			t.Fatalf("%+v %v", got, err)
		}
		in.Active = in.Active[:63]
		in.Metadata.Entries = in.Metadata.Entries[:63]
		got, err = PlanBotKnowledgeRotation(in)
		if err != nil || len(got.Plan.Retirements) != 0 {
			t.Fatalf("exact boundary %v", err)
		}
	})
	t.Run("raw_UTF8_not_JSON_bytes", func(t *testing.T) {
		in := rotationTestInput(rotationTestEntry("knowledge/a.md", "中", 1), rotationTestEntry("knowledge/b.md", "€", 2))
		rotationTestIncoming(&in, rotationTestEntry("knowledge/new.md", "\"\\\n", 100))
		in.Metadata.Policy.MaxEntries = 3
		in.Metadata.Policy.MaxBytes = 9
		got, err := PlanBotKnowledgeRotation(in)
		if err != nil || got.ProjectedBytes != 9 || len(got.Plan.Retirements) != 0 {
			t.Fatalf("%+v %v", got, err)
		}
		in.Metadata.Policy.MaxBytes = 8
		got, err = PlanBotKnowledgeRotation(in)
		if err != nil || got.ProjectedBytes != 6 || len(got.Plan.Retirements) != 1 {
			t.Fatalf("%+v %v", got, err)
		}
	})
	t.Run("one_MiB_boundary", func(t *testing.T) {
		in := rotationTestInput(rotationTestEntry("knowledge/large.md", strings.Repeat("x", BotKnowledgeRetentionMaxBytes-10), 1))
		in.Metadata.Policy.MaxEntries = 2
		got, err := PlanBotKnowledgeRotation(in)
		if err != nil || got.ProjectedBytes != BotKnowledgeRetentionMaxBytes || len(got.Plan.Retirements) != 0 {
			t.Fatalf("boundary %v", err)
		}
		in.Active[0] = rotationTestEntry("knowledge/large.md", strings.Repeat("x", BotKnowledgeRetentionMaxBytes-9), 1)
		in.Metadata.Entries[0].Identity = in.Active[0].Identity
		got, err = PlanBotKnowledgeRotation(in)
		if err != nil || got.ProjectedBytes != 10 || len(got.Plan.Retirements) != 1 {
			t.Fatalf("over boundary %v", err)
		}
	})
	t.Run("replacement_byte_delta_only", func(t *testing.T) {
		for _, size := range []int{1, 5, 6} {
			a := rotationTestEntry("knowledge/a.md", "12345", 1)
			in := rotationTestInput(a, rotationTestEntry("knowledge/b.md", "other", 2))
			in.Metadata.Policy.MaxBytes = 10
			replacement := rotationTestEntry(a.Identity.Path, strings.Repeat("x", size), 100)
			replacement.Identity.Revision = 2
			rotationTestIncoming(&in, replacement)
			got, err := PlanBotKnowledgeRotation(in)
			wantRetired, wantBytes := 0, int64(size+5)
			if size == 6 {
				wantRetired, wantBytes = 1, 6
			}
			if err != nil || len(got.Plan.Retirements) != wantRetired || got.ProjectedBytes != wantBytes {
				t.Fatalf("size %d: %+v %v", size, got, err)
			}
		}
	})
	t.Run("replacement_growth_and_shrink", func(t *testing.T) {
		for _, size := range []int{1, 10, 11} {
			a := rotationTestEntry("knowledge/a.md", "12345", 1)
			in := rotationTestInput(a, rotationTestEntry("knowledge/b.md", "12345", 2))
			in.Metadata.Policy.MaxBytes = 25
			replacement := rotationTestEntry(a.Identity.Path, strings.Repeat("x", size), 100)
			replacement.Identity.Revision = 2
			rotationTestIncoming(&in, replacement, in.Incoming[0])
			got, err := PlanBotKnowledgeRotation(in)
			if err != nil || got.ProjectedBytes != int64(size+10) || len(got.Plan.Retirements) != 1 || got.Plan.Retirements[0].Identity.Path == a.Identity.Path {
				t.Fatalf("size %d: %+v %v", size, got, err)
			}
		}
	})
}

func TestBotKnowledgeRotationDuplicatesAndConflicts(t *testing.T) {
	t.Run("multiple_duplicates_leave_survivor", func(t *testing.T) {
		in := rotationTestInput(rotationTestEntry("knowledge/a.md", "copy", 1), rotationTestEntry("knowledge/b.md", "copy", 1), rotationTestEntry("knowledge/c.md", "copy", 1))
		in.Metadata.Policy.MaxEntries = 2
		got, err := PlanBotKnowledgeRotation(in)
		if err != nil || len(got.Plan.Retirements) != 2 || got.Projected[0].Path != "knowledge/c.md" {
			t.Fatalf("%+v %v", got, err)
		}
		in.Metadata.Policy.MaxEntries = 1
		if got, err = PlanBotKnowledgeRotation(in); !errors.Is(err, ErrBotKnowledgeNoSafeRotation) || !reflect.DeepEqual(got, BotKnowledgeRotationResult{}) {
			t.Fatalf("lost survivor: %+v %v", got, err)
		}
	})
	t.Run("supersession_cannot_remove_last_duplicate", func(t *testing.T) {
		in := rotationTestInput(rotationTestEntry("knowledge/a.md", "copy", 1), rotationTestEntry("knowledge/b.md", "copy", 1))
		in.Metadata.Policy.MaxEntries = 1
		in.Reviewed = []BotKnowledgeReviewedChange{rotationTestReview(in.Active[0], in.Incoming[0]), rotationTestReview(in.Active[1], in.Incoming[0])}
		if _, err := PlanBotKnowledgeRotation(in); !errors.Is(err, ErrBotKnowledgeNoSafeRotation) {
			t.Fatalf("lost duplicate group: %v", err)
		}
	})
	t.Run("incoming_duplicate_is_survivor", func(t *testing.T) {
		in := rotationTestInput(rotationTestEntry("knowledge/a.md", "copy", 1), rotationTestEntry("knowledge/b.md", "copy", 1))
		in.Metadata.Policy.MaxEntries = 1
		rotationTestIncoming(&in, rotationTestEntry("knowledge/new.md", "copy", 100))
		got, err := PlanBotKnowledgeRotation(in)
		if err != nil || len(got.Plan.Retirements) != 2 || len(got.Projected) != 1 || got.Projected[0] != in.Incoming[0].Identity {
			t.Fatalf("%+v %v", got, err)
		}
	})
	t.Run("both_pinned_and_conflicts_retained", func(t *testing.T) {
		in := rotationTestInput(rotationTestEntry("knowledge/a.md", "copy", 1), rotationTestEntry("knowledge/b.md", "copy", 1), rotationTestEntry("knowledge/c.md", "conflict", 1), rotationTestEntry("knowledge/d.md", "other conflict", 1), rotationTestEntry("knowledge/safe.md", "safe", 1))
		for n := 0; n < 2; n++ {
			in.Metadata.Entries[n].Protection = []BotKnowledgeProtectionReason{BotKnowledgeProtectionPinned}
		}
		for n := 2; n < 4; n++ {
			in.Metadata.Entries[n].Protection = []BotKnowledgeProtectionReason{BotKnowledgeProtectionAmbiguous}
		}
		got, err := PlanBotKnowledgeRotation(in)
		if err != nil || len(got.NeedsReview) != 2 || len(got.Plan.Retirements) != 1 || got.Plan.Retirements[0].Identity.Path != "knowledge/safe.md" {
			t.Fatalf("%+v %v", got, err)
		}
	})
}

func TestBotKnowledgeRotationNoSafeCandidate(t *testing.T) {
	for _, path := range []string{"preferences/owner.md", "procedures/active.md", "failures/safety.md"} {
		in := rotationTestInput(rotationTestEntry(path, "protected", 1))
		got, err := PlanBotKnowledgeRotation(in)
		if !errors.Is(err, ErrBotKnowledgeNoSafeRotation) || !reflect.DeepEqual(got, BotKnowledgeRotationResult{}) {
			t.Fatalf("%s: %+v %v", path, got, err)
		}
	}
	t.Run("protected_byte_capacity", func(t *testing.T) {
		in := rotationTestInput(rotationTestEntry("preferences/owner.md", "protected", 1))
		in.Metadata.Policy.MaxEntries = 2
		in.Metadata.Policy.MaxBytes = 10
		if got, err := PlanBotKnowledgeRotation(in); !errors.Is(err, ErrBotKnowledgeNoSafeRotation) || !reflect.DeepEqual(got, BotKnowledgeRotationResult{}) {
			t.Fatalf("%+v %v", got, err)
		}
	})
	for _, mode := range []string{"bytes", "files"} {
		in := rotationTestInput()
		if mode == "bytes" {
			in.Metadata.Policy.MaxBytes = 9
		} else {
			rotationTestIncoming(&in, in.Incoming[0], rotationTestEntry("knowledge/two.md", "two", 100))
		}
		if _, err := PlanBotKnowledgeRotation(in); !errors.Is(err, ErrBotKnowledgeOversizedIncoming) {
			t.Fatalf("%s: %v", mode, err)
		}
	}
}

func TestBotKnowledgeRotationReorderDeterminismAndIsolation(t *testing.T) {
	in := rotationTestInput(rotationTestEntry("knowledge/b.md", "copy", 1), rotationTestEntry("knowledge/a.md", "copy", 1), rotationTestEntry("knowledge/c.md", "c", 2), rotationTestEntry("knowledge/d.md", "d", 2))
	rotationTestIncoming(&in, in.Incoming[0], rotationTestEntry("knowledge/next.md", "next", 100))
	in.References = []BotKnowledgeEntryIdentity{in.Active[2].Identity, in.Incoming[0].Identity}
	in.Reviewed = []BotKnowledgeReviewedChange{rotationTestReview(in.Active[3], in.Incoming[0]), rotationTestReview(in.Active[0], in.Incoming[1])}
	before := BotKnowledgeDigest(in)
	want, err := PlanBotKnowledgeRotation(in)
	if err != nil || want.Plan.Validate() != nil || BotKnowledgeDigest(in) != before {
		t.Fatalf("mutated/invalid: %v", err)
	}
	for n := 0; n < 20; n++ {
		for _, slice := range [][]BotKnowledgeRotationEntry{in.Active, in.Incoming} {
			for i, j := 0, len(slice)-1; i < j; i, j = i+1, j-1 {
				slice[i], slice[j] = slice[j], slice[i]
			}
		}
		in.Metadata.Entries[0], in.Metadata.Entries[1] = in.Metadata.Entries[1], in.Metadata.Entries[0]
		in.Decision.Proposals[0], in.Decision.Proposals[1] = in.Decision.Proposals[1], in.Decision.Proposals[0]
		in.References[0], in.References[1] = in.References[1], in.References[0]
		in.Reviewed[0], in.Reviewed[1] = in.Reviewed[1], in.Reviewed[0]
		got, err := PlanBotKnowledgeRotation(in)
		// Decision order is intentionally digest-significant; selection is not.
		got.Plan.DecisionDigest = want.Plan.DecisionDigest
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("n=%d: %+v %v", n, got, err)
		}
	}
	before = BotKnowledgeDigest(in)
	want.Plan.Retirements[0].Identity.Path = "knowledge/mutated.md"
	want.Projected[0].Path = "knowledge/mutated.md"
	if BotKnowledgeDigest(in) != before {
		t.Fatal("output aliases input")
	}
}

func TestBotKnowledgeRotationMalformedSignalsAndBoundaries(t *testing.T) {
	for name, mutate := range map[string]func(*BotKnowledgeRotationInput){
		"no_change": func(in *BotKnowledgeRotationInput) {
			in.Decision.Kind = BotKnowledgeDecisionNoChange
			in.Decision.Proposals = nil
			in.Incoming = nil
			in.Reviewed = nil
		},
		"invalid_policy":   func(in *BotKnowledgeRotationInput) { in.Metadata.Policy.MaxEntries = 65 },
		"unbounded_active": func(in *BotKnowledgeRotationInput) { in.Active = make([]BotKnowledgeRotationEntry, 65) },
		"mixed_incoming_extractions": func(in *BotKnowledgeRotationInput) {
			rotationTestIncoming(in, in.Incoming[0], rotationTestEntry("knowledge/two.md", "two", 100))
			in.Incoming[1].Identity.ExtractionID = uuid.New()
		},
		"cross_category_review": func(in *BotKnowledgeRotationInput) {
			rotationTestIncoming(in, rotationTestEntry("preferences/new.md", "new", 100))
			in.Reviewed[0].Replacement = in.Incoming[0].Identity
		},
		"supersession_derived_flag": func(in *BotKnowledgeRotationInput) { in.Reviewed[0].DerivedNote = true },
		"topic_UTF8":                func(in *BotKnowledgeRotationInput) { in.Reviewed[0].Topic = "\xff" },
		"self_supersession":         func(in *BotKnowledgeRotationInput) { in.Reviewed[0].Replacement = in.Active[0].Identity },
		"raw_digest":                func(in *BotKnowledgeRotationInput) { in.Active[0].Identity.Digest = strings.Repeat("a", 64) },
		"UTF8":                      func(in *BotKnowledgeRotationInput) { in.Active[0].Content = "\xff" },
		"UTF8_incoming": func(in *BotKnowledgeRotationInput) {
			in.Incoming[0].Content = "\xff"
			in.Decision.Proposals[0].Content = "\xff"
		},
		"byte_count": func(in *BotKnowledgeRotationInput) { in.Active[0].Bytes++ },
		"empty":      func(in *BotKnowledgeRotationInput) { in.Active[0] = rotationTestEntry("knowledge/a.md", "", 1) },
		"too_large": func(in *BotKnowledgeRotationInput) {
			in.Active[0] = rotationTestEntry("knowledge/a.md", strings.Repeat("x", BotKnowledgeRetentionMaxBytes+1), 1)
		},
		"source_zero":          func(in *BotKnowledgeRotationInput) { in.Active[0].SourceSequence = 0 },
		"source_future":        func(in *BotKnowledgeRotationInput) { in.Active[0].SourceSequence = 101 },
		"metadata_missing":     func(in *BotKnowledgeRotationInput) { in.Metadata.Entries = nil },
		"metadata_identity":    func(in *BotKnowledgeRotationInput) { in.Metadata.Entries[0].Identity.Revision++ },
		"counter_future":       func(in *BotKnowledgeRotationInput) { in.Metadata.Entries[0].LastUsedSequence = 101 },
		"counter_inconsistent": func(in *BotKnowledgeRotationInput) { in.Metadata.Entries[0].LastUsedSequence = 1 },
		"used_before_source": func(in *BotKnowledgeRotationInput) {
			in.Metadata.Entries[0].SuccessfulUses = 1
			in.Active[0].SourceSequence = 2
			in.Metadata.Entries[0].LastUsedSequence = 1
		},
		"duplicate_active":   func(in *BotKnowledgeRotationInput) { in.Active = append(in.Active, in.Active[0]) },
		"incoming_identity":  func(in *BotKnowledgeRotationInput) { in.Incoming[0].Identity.Revision = 2 },
		"incoming_content":   func(in *BotKnowledgeRotationInput) { in.Decision.Proposals[0].Content = "mismatch" },
		"incoming_source":    func(in *BotKnowledgeRotationInput) { in.Incoming[0].SourceSequence = 99 },
		"duplicate_incoming": func(in *BotKnowledgeRotationInput) { in.Incoming = append(in.Incoming, in.Incoming[0]) },
		"foreign_ref": func(in *BotKnowledgeRotationInput) {
			in.References = []BotKnowledgeEntryIdentity{rotationTestEntry("knowledge/foreign.md", "x", 1).Identity}
		},
		"stale_ref": func(in *BotKnowledgeRotationInput) {
			r := in.Active[0].Identity
			r.Revision++
			in.References = []BotKnowledgeEntryIdentity{r}
		},
		"duplicate_ref": func(in *BotKnowledgeRotationInput) {
			in.References = []BotKnowledgeEntryIdentity{in.Active[0].Identity, in.Active[0].Identity}
		},
		"unbounded_ref":        func(in *BotKnowledgeRotationInput) { in.References = make([]BotKnowledgeEntryIdentity, 129) },
		"unbounded_review":     func(in *BotKnowledgeRotationInput) { in.Reviewed = make([]BotKnowledgeReviewedChange, 65) },
		"unreviewed":           func(in *BotKnowledgeRotationInput) { in.Reviewed[0].OwnerReviewed = false },
		"unknown_kind":         func(in *BotKnowledgeRotationInput) { in.Reviewed[0].Kind = "inferred" },
		"unknown_relationship": func(in *BotKnowledgeRotationInput) { in.Reviewed[0].Relationship = "newer_prose" },
		"missing_topic":        func(in *BotKnowledgeRotationInput) { in.Reviewed[0].Topic = " " },
		"long_topic":           func(in *BotKnowledgeRotationInput) { in.Reviewed[0].Topic = strings.Repeat("x", 241) },
		"stale_review":         func(in *BotKnowledgeRotationInput) { in.Reviewed[0].Identity.Revision++ },
		"stale_replacement":    func(in *BotKnowledgeRotationInput) { in.Reviewed[0].Replacement.Revision++ },
		"same_path_mismatch": func(in *BotKnowledgeRotationInput) {
			in.Reviewed[0].Relationship = BotKnowledgeReviewedSamePath
			in.Reviewed[0].Topic = ""
		},
		"duplicate_review": func(in *BotKnowledgeRotationInput) { in.Reviewed = append(in.Reviewed, in.Reviewed[0]) },
		"obsolete_general": func(in *BotKnowledgeRotationInput) {
			in.Reviewed[0] = BotKnowledgeReviewedChange{Kind: BotKnowledgeReviewedObsolete, Identity: in.Active[0].Identity, OwnerReviewed: true, DerivedNote: true}
		},
		"skills_never_candidates": func(in *BotKnowledgeRotationInput) { in.Active[0].Identity.Path = "skills/version.md" },
		"hidden_receipt":          func(in *BotKnowledgeRotationInput) { in.Active[0].Identity.Path = "knowledge/.receipt.md" },
	} {
		t.Run(name, func(t *testing.T) {
			in := rotationTestInput(rotationTestEntry("knowledge/a.md", "a", 1))
			in.Reviewed = []BotKnowledgeReviewedChange{rotationTestReview(in.Active[0], in.Incoming[0])}
			mutate(&in)
			if got, err := PlanBotKnowledgeRotation(in); !errors.Is(err, ErrBotInvalid) || !reflect.DeepEqual(got, BotKnowledgeRotationResult{}) {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
	for _, path := range []string{"procedures/derived.md", "failures/derived.md"} {
		in := rotationTestInput(rotationTestEntry(path, "old", 1))
		in.Reviewed = []BotKnowledgeReviewedChange{{Kind: BotKnowledgeReviewedObsolete, Identity: in.Active[0].Identity, OwnerReviewed: true}}
		if _, err := PlanBotKnowledgeRotation(in); err != ErrBotInvalid {
			t.Fatal("actual material marked obsolete", err)
		}
	}
	in := rotationTestInput(rotationTestEntry("knowledge/a.md", "a", 1))
	in.Decision.Proposals[0].ExpectedDigest = strings.Repeat("a", 64)
	if _, err := PlanBotKnowledgeRotation(in); !errors.Is(err, ErrBotKnowledgeStaleCAS) {
		t.Fatal("create CAS", err)
	}
	old := in.Active[0]
	replacement := rotationTestEntry(old.Identity.Path, "replacement", 100)
	replacement.Identity.Revision = 2
	rotationTestIncoming(&in, replacement)
	in.Reviewed = []BotKnowledgeReviewedChange{{Kind: BotKnowledgeReviewedSupersession, Identity: old.Identity, Replacement: in.Incoming[0].Identity, Relationship: BotKnowledgeReviewedSamePath, OwnerReviewed: true}}
	got, err := PlanBotKnowledgeRotation(in)
	if err != nil || len(got.Plan.Retirements) != 0 {
		t.Fatalf("same-path replacement retired: %+v %v", got, err)
	}
	in.Decision.Proposals[0].ExpectedDigest = ""
	if _, err := PlanBotKnowledgeRotation(in); !errors.Is(err, ErrBotKnowledgeStaleCAS) {
		t.Fatal("replacement CAS", err)
	}
}

func TestBotKnowledgeRetentionCloneValidation(t *testing.T) {
	identity := BotKnowledgeEntryIdentity{Path: "knowledge/old.md", Digest: strings.Repeat("a", 64), ExtractionID: uuid.New(), Revision: 1}
	d := BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: BotKnowledgeDecisionChanges, Reason: "lesson", Proposals: []BotKnowledgeProposal{{Kind: BotKnowledgeProposalKnowledge, Path: "knowledge/new.md", Content: "new"}}}
	p := BotKnowledgePublicationPlan{Version: 1, Policy: DefaultBotKnowledgeRetentionPolicy(), DecisionDigest: BotKnowledgeDigest(d), Retirements: []BotKnowledgePlannedRetirement{{Identity: identity, Reason: BotKnowledgeRotationLowerValue}}}
	r := BotKnowledgeExtraction{Input: knowledgeTestInput(), Decision: &d, DecisionDigest: BotKnowledgeDigest(d), PublicationPlan: &p, PublicationPlanDigest: BotKnowledgeDigest(p)}
	for _, retirements := range [][]BotKnowledgePlannedRetirement{nil, {}} {
		plan := p.Clone()
		plan.Retirements = retirements
		if !reflect.DeepEqual(plan, plan.Clone()) || BotKnowledgeDigest(plan) != BotKnowledgeDigest(plan.Clone()) {
			t.Fatal("plan nil/empty digest changed")
		}
	}
	if err := r.ValidatePublicationPlan(); err != nil {
		t.Fatal(err)
	}
	beforeInput, beforeDecision := BotKnowledgeDigest(r.Input), r.DecisionDigest
	clone := r.Clone()
	clone.PublicationPlan.Retirements[0].Identity.Path = "knowledge/changed.md"
	if r.PublicationPlan.Retirements[0].Identity.Path != identity.Path || clone.ValidatePublicationPlan() == nil {
		t.Fatal("plan alias or unbound mutation")
	}
	if BotKnowledgeDigest(r.Input) != beforeInput || BotKnowledgeDigest(*r.Decision) != beforeDecision {
		t.Fatal("retention changed evidence digests")
	}
	for name, mutate := range map[string]func(*BotKnowledgePublicationPlan){
		"version":          func(p *BotKnowledgePublicationPlan) { p.Version++ },
		"policy":           func(p *BotKnowledgePublicationPlan) { p.Policy.Version++ },
		"hidden_file":      func(p *BotKnowledgePublicationPlan) { p.Retirements[0].Identity.Path = "knowledge/.hidden.md" },
		"hidden_directory": func(p *BotKnowledgePublicationPlan) { p.Retirements[0].Identity.Path = "knowledge/.hidden/lesson.md" },
		"identity":         func(p *BotKnowledgePublicationPlan) { p.Retirements[0].Identity.ExtractionID = uuid.Nil },
		"digest":           func(p *BotKnowledgePublicationPlan) { p.Retirements[0].Identity.Digest = "bad" },
		"revision":         func(p *BotKnowledgePublicationPlan) { p.Retirements[0].Identity.Revision = 0 },
		"reason":           func(p *BotKnowledgePublicationPlan) { p.Retirements[0].Reason = "guess" },
		"duplicate":        func(p *BotKnowledgePublicationPlan) { p.Retirements = append(p.Retirements, p.Retirements[0]) },
		"proposal":         func(p *BotKnowledgePublicationPlan) { p.Retirements[0].Identity.Path = d.Proposals[0].Path },
		"binding":          func(p *BotKnowledgePublicationPlan) { p.DecisionDigest = strings.Repeat("b", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := r.Clone()
			mutate(bad.PublicationPlan)
			bad.PublicationPlanDigest = BotKnowledgeDigest(*bad.PublicationPlan)
			if bad.ValidatePublicationPlan() == nil {
				t.Fatal("invalid plan accepted")
			}
		})
	}
	if err := (BotKnowledgeExtractionTransition{}).Validate(r, time.Now()); err != ErrBotUnsupported {
		t.Fatal("legacy transition ignored plan", err)
	}
	m := BotKnowledgeRetentionMetadata{Version: 1, Revision: 1, Policy: DefaultBotKnowledgeRetentionPolicy(), Entries: []BotKnowledgeRetentionEntry{{Identity: identity}}}
	if m.Validate() != nil {
		t.Fatal("general knowledge not eligible")
	}
	m.Entries[0].Identity.Path = "preferences/owner.md"
	if m.Validate() == nil {
		t.Fatal("unprotected preference accepted")
	}
	m.Entries[0].Protection = DefaultBotKnowledgeProtection(m.Entries[0].Identity.Path)
	if m.Validate() != nil {
		t.Fatal("protected preference rejected")
	}
	mc := m.Clone()
	mc.Entries[0].Protection[0] = BotKnowledgeProtectionPinned
	if m.Entries[0].Protection[0] != BotKnowledgeProtectionPreference {
		t.Fatal("protection alias")
	}
	m.Entries[0].SuccessfulUses = BotKnowledgeRetentionMaxCounter + 1
	if m.Validate() == nil {
		t.Fatal("unbounded counter")
	}
	m.Entries[0].SuccessfulUses = 0
	m.Entries = make([]BotKnowledgeRetentionEntry, 65)
	if m.Validate() == nil {
		t.Fatal("unbounded root")
	}
	for _, path := range []string{"procedures/how.md", "failures/safety.md"} {
		if len(DefaultBotKnowledgeProtection(path)) != 1 {
			t.Fatal("missing default", path)
		}
	}
}

func TestBotKnowledgeRecallPagedEnvelope(t *testing.T) {
	text := strings.Repeat("€中\"\\\n\x01", 5000)
	sum := sha256.Sum256([]byte(text))
	f := BotKnowledgeRecallFile{Path: "knowledge/large.md", Digest: hex.EncodeToString(sum[:]), Content: text, ExtractionID: uuid.New(), Revision: 2}
	p := BotKnowledgeRecallProjection{Files: []BotKnowledgeRecallFile{f}}
	var cursor *BotKnowledgeRecallCursor
	full := ""
	pages := 0
	for {
		page, err := p.GetPage(f.Path, f.Digest, cursor, nil)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(map[string]any{"status": "ok", "advisory": true, "result": page})
		if len(raw) > 16384 {
			t.Fatalf("envelope %d", len(raw))
		}
		full += page.Content
		pages++
		if page.Complete {
			break
		}
		if page.Next == nil {
			t.Fatal("missing continuation")
		}
		cursor = page.Next
		for name, mutate := range map[string]func(*BotKnowledgeRecallCursor){
			"version":      func(c *BotKnowledgeRecallCursor) { c.Version++ },
			"path":         func(c *BotKnowledgeRecallCursor) { c.Path = "knowledge/foreign.md" },
			"digest":       func(c *BotKnowledgeRecallCursor) { c.Digest = strings.Repeat("b", 64) },
			"extraction":   func(c *BotKnowledgeRecallCursor) { c.ExtractionID = uuid.NewString() },
			"source":       func(c *BotKnowledgeRecallCursor) { c.SourceDigest = strings.Repeat("b", 64) },
			"presentation": func(c *BotKnowledgeRecallCursor) { c.PresentationDigest = strings.Repeat("b", 64) },
			"offset":       func(c *BotKnowledgeRecallCursor) { c.RuneOffset = -1 },
		} {
			bad := *cursor
			mutate(&bad)
			if _, err := p.GetPage(f.Path, f.Digest, &bad, nil); err != ErrBotKnowledgeRecallCursor {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if _, err := (BotKnowledgeRecallProjection{}).GetPage(f.Path, f.Digest, cursor, nil); err != ErrBotKnowledgeRecallCursor {
			t.Fatalf("removed/foreign head: %v", err)
		}
		if _, err := p.GetPage(f.Path, f.Digest, cursor, func(s string) string { return s + "changed" }); err != ErrBotKnowledgeRecallCursor {
			t.Fatalf("changed presentation: %v", err)
		}
		changed := p
		changed.Files = append([]BotKnowledgeRecallFile{}, p.Files...)
		changed.Files[0].Revision++
		if _, err := changed.GetPage(f.Path, f.Digest, cursor, nil); err != ErrBotKnowledgeRecallCursor {
			t.Fatalf("changed head: %v", err)
		}
	}
	if full != text || pages < 2 {
		t.Fatal("not complete")
	}
}

func TestBotKnowledgeRecallBounds(t *testing.T) {
	source := BotKnowledgeExtractionSource{BotID: uuid.New(), RunID: uuid.New(), OutcomeDigest: strings.Repeat("a", 64), Sequence: 1, Version: 1}
	file := func(path, content string) BotKnowledgeRecallFile {
		h := sha256.Sum256([]byte(content))
		return BotKnowledgeRecallFile{Path: path, Content: content, Digest: hex.EncodeToString(h[:]), Source: source, ExtractionID: uuid.New(), Revision: 1}
	}
	f := file("preferences/currency.md", "Prefer EUR")
	p, err := NewBotKnowledgeRecallProjection([]BotKnowledgeRecallFile{f})
	if err != nil || !strings.Contains(p.Index, f.Path) || !strings.Contains(p.HotContext, f.Content) {
		t.Fatalf("projection %+v %v", p, err)
	}
	if _, err = p.Get(f.Path, strings.Repeat("0", 64)); err != ErrBotNotFound {
		t.Fatalf("unpinned get %v", err)
	}
	large := file("knowledge/large.md", strings.Repeat("x", BotKnowledgeRecallMaxHotBytes+1))
	p, err = NewBotKnowledgeRecallProjection([]BotKnowledgeRecallFile{large})
	if err != nil || p.HotOmitted != 1 || p.HotContext != "" || p.Files[0].Content != large.Content {
		t.Fatalf("oversize truncation %+v %v", p, err)
	}
	if _, err = p.Get(large.Path, large.Digest); err != ErrBotKnowledgeRecallTooLarge {
		t.Fatalf("oversized get %v", err)
	}
	files := []BotKnowledgeRecallFile{}
	for i := 0; i < BotKnowledgeRecallMaxFiles; i++ {
		files = append(files, file("knowledge/"+strings.Repeat("p", 150)+fmt.Sprint(i)+".md", "fact"))
	}
	p, err = NewBotKnowledgeRecallProjection(files)
	if err != nil || len(p.Index) > BotKnowledgeRecallMaxIndexBytes || p.IndexOmitted == 0 {
		t.Fatalf("index bound %d omitted=%d err=%v", len(p.Index), p.IndexOmitted, err)
	}
	if _, err = NewBotKnowledgeRecallProjection(append(files, f)); err != ErrBotKnowledgeRecallTooLarge {
		t.Fatalf("file bound %v", err)
	}
	boundary := file("knowledge/huge.md", strings.Repeat("x", BotKnowledgeRecallMaxSnapshotBytes))
	p, err = NewBotKnowledgeRecallProjection([]BotKnowledgeRecallFile{boundary})
	if err != nil || len(p.Files) != 1 || p.Files[0].Content != boundary.Content {
		t.Fatalf("exact content boundary rejected: %v", err)
	}
	if _, err = NewBotKnowledgeRecallProjection([]BotKnowledgeRecallFile{file("knowledge/huge.md", strings.Repeat("x", BotKnowledgeRecallMaxSnapshotBytes+1))}); err != ErrBotKnowledgeRecallTooLarge {
		t.Fatalf("snapshot bound %v", err)
	}
	// Maximal valid metadata must not consume any of the content capacity.
	files = nil
	for i := 0; i < BotKnowledgeRecallMaxFiles; i++ {
		path := fmt.Sprintf("knowledge/%s%02d.md", strings.Repeat("p", 225), i)
		files = append(files, file(path, strings.Repeat("x", BotKnowledgeRecallMaxSnapshotBytes/BotKnowledgeRecallMaxFiles)))
	}
	p, err = NewBotKnowledgeRecallProjection(files)
	if err != nil || len(p.Files) != BotKnowledgeRecallMaxFiles {
		t.Fatalf("exact content and metadata boundary rejected: %v", err)
	}
	files[0] = file(files[0].Path, files[0].Content+"x")
	if _, err = NewBotKnowledgeRecallProjection(files); err != ErrBotKnowledgeRecallTooLarge {
		t.Fatalf("aggregate content +1 accepted: %v", err)
	}
	if _, err = NewBotKnowledgeRecallProjection([]BotKnowledgeRecallFile{file(".receipts/private.md", "secret")}); err != ErrBotKnowledgeRecallInconsistent {
		t.Fatalf("receipt %v", err)
	}
}

func TestBotKnowledgeStaleCASCannotRebase(t *testing.T) {
	now := time.Now()
	id := uuid.New()
	input := knowledgeTestInput()
	decision := BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: BotKnowledgeDecisionChanges, Reason: "correction", Proposals: []BotKnowledgeProposal{{Kind: BotKnowledgeProposalKnowledge, Path: "knowledge/x.md", Content: "x"}}}
	current := BotKnowledgeExtraction{ID: id, Input: input, Revision: 4, State: BotKnowledgeExtractionHeld, HoldReason: BotKnowledgeHoldStaleCAS, Decision: &decision, DecisionDigest: BotKnowledgeDigest(decision)}
	lease := BotKnowledgeExtractionLease{BotID: input.Source.BotID, ExtractionID: id, WorkerID: "worker", Fence: 1, ExpiresAt: now.Add(time.Minute)}
	q := BotKnowledgeExtractionTransition{Lease: lease, ExpectedRevision: 4, From: current.State, To: BotKnowledgeExtractionPrepared}
	if q.Validate(current, now) == nil {
		t.Fatal("stale decision replayed")
	}
	q.To = BotKnowledgeExtractionAborted
	if e := q.Validate(current, now); e != nil {
		t.Fatal(e)
	}
}

func knowledgeSelectedTestInput() BotKnowledgeExtractionInput {
	i := knowledgeTestInput()
	i.Selection = &BotKnowledgeInputSelection{Policy: BotKnowledgeSelectionCurrentRunRecentHomeV1, Version: 1,
		CurrentRun: BotKnowledgeTranscriptSelection{SessionID: "run", Through: 4, First: 1, Last: 4, Count: 4, Complete: true},
		RecentHome: BotKnowledgeTranscriptSelection{SessionID: "home", Through: 100, First: 99, Last: 100, Count: 2, Complete: true, OmittedBefore: true},
		PriorFiles: BotKnowledgePriorFileSelection{Complete: true, FullContentPaths: []string{i.PriorFiles[0].Path}, ExcerptPaths: []string{}}}
	return i
}

func TestBotKnowledgeSelectionLegacyDigestStable(t *testing.T) {
	i := knowledgeTestInput()
	// Marshal the pre-selection shape explicitly, fixing the legacy contract.
	legacy := struct {
		SchemaVersion int                          `json:"schema_version"`
		Source        BotKnowledgeExtractionSource `json:"source"`
		Complete      bool                         `json:"complete"`
		OwnerMessage  string                       `json:"owner_message"`
		Conversation  string                       `json:"conversation"`
		Outcome       BotKnowledgeOutcome          `json:"outcome"`
		PriorFiles    []BotKnowledgeFileSummary    `json:"prior_files"`
	}{i.SchemaVersion, i.Source, i.Complete, i.OwnerMessage, i.Conversation, i.Outcome, i.PriorFiles}
	if BotKnowledgeDigest(legacy) != BotKnowledgeDigest(i) {
		t.Fatal("legacy digest changed")
	}
	raw, _ := json.Marshal(legacy)
	var decoded BotKnowledgeExtractionInput
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded.Selection != nil || decoded.Validate() != nil || BotKnowledgeDigest(decoded) != BotKnowledgeDigest(i) {
		t.Fatal("legacy read changed", err)
	}
}

func TestBotKnowledgeSelectionValidation(t *testing.T) {
	i := knowledgeSelectedTestInput()
	if err := i.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*BotKnowledgeInputSelection){
		func(s *BotKnowledgeInputSelection) { s.Policy = "unknown" },
		func(s *BotKnowledgeInputSelection) { s.Version = 2 },
		func(s *BotKnowledgeInputSelection) { s.CurrentRun.Complete = false },
		func(s *BotKnowledgeInputSelection) { s.CurrentRun.OmittedBefore = true },
		func(s *BotKnowledgeInputSelection) { s.CurrentRun.After = 1 },
		func(s *BotKnowledgeInputSelection) { s.RecentHome.Through = 98 },
		func(s *BotKnowledgeInputSelection) { s.RecentHome.Count = -1 },
		func(s *BotKnowledgeInputSelection) { s.RecentHome.Count = 0 },
		func(s *BotKnowledgeInputSelection) { s.RecentHome.SessionID = "" },
		func(s *BotKnowledgeInputSelection) { s.PriorFiles.Complete = false },
		func(s *BotKnowledgeInputSelection) {
			s.PriorFiles.ExcerptPaths = append(s.PriorFiles.ExcerptPaths, s.PriorFiles.FullContentPaths[0])
		},
		func(s *BotKnowledgeInputSelection) {
			s.PriorFiles.FullContentPaths = append(s.PriorFiles.FullContentPaths, s.PriorFiles.FullContentPaths[0])
		},
		func(s *BotKnowledgeInputSelection) { s.PriorFiles.FullContentPaths = nil },
		func(s *BotKnowledgeInputSelection) { s.PriorFiles.ExcerptPaths = []string{"unknown.md"} },
	} {
		c := i.Clone()
		mutate(c.Selection)
		if c.Validate() == nil {
			t.Fatal("invalid selection accepted", c.Selection)
		}
	}
}

func TestBotKnowledgeSelectionClone(t *testing.T) {
	i := knowledgeSelectedTestInput()
	digest := BotKnowledgeDigest(i)
	c := i.Clone()
	if !reflect.DeepEqual(i, c) || BotKnowledgeDigest(c) != digest {
		t.Fatal("clone changed shape/digest")
	}
	c.Selection.CurrentRun.Count = 0
	c.Selection.PriorFiles.FullContentPaths[0] = "changed"
	c.Selection.PriorFiles.ExcerptPaths = append(c.Selection.PriorFiles.ExcerptPaths, "changed")
	if BotKnowledgeDigest(i) != digest {
		t.Fatal("clone alias")
	}
	for _, empty := range []bool{false, true} {
		c := knowledgeTestInput()
		if empty {
			c.Outcome.Tools = []BotKnowledgeToolEvidence{}
			c.PriorFiles = []BotKnowledgeFileSummary{}
		} else {
			c.Outcome.Tools = nil
			c.PriorFiles = nil
		}
		if BotKnowledgeDigest(c) != BotKnowledgeDigest(c.Clone()) {
			t.Fatal("nil/empty shape changed")
		}
	}
}

func TestBotKnowledgeExtractionTransitions(t *testing.T) {
	states := []BotKnowledgeExtractionState{BotKnowledgeExtractionPending, BotKnowledgeExtractionExtracting, BotKnowledgeExtractionPrepared, BotKnowledgeExtractionFilesReady, BotKnowledgeExtractionCommitted, BotKnowledgeExtractionNoChange, BotKnowledgeExtractionHeld, BotKnowledgeExtractionAborted, "unknown"}
	allowed := map[[2]BotKnowledgeExtractionState]bool{
		{BotKnowledgeExtractionPending, BotKnowledgeExtractionExtracting}: true, {BotKnowledgeExtractionPending, BotKnowledgeExtractionHeld}: true, {BotKnowledgeExtractionPending, BotKnowledgeExtractionAborted}: true,
		{BotKnowledgeExtractionExtracting, BotKnowledgeExtractionPrepared}: true, {BotKnowledgeExtractionExtracting, BotKnowledgeExtractionNoChange}: true, {BotKnowledgeExtractionExtracting, BotKnowledgeExtractionHeld}: true,
		{BotKnowledgeExtractionPrepared, BotKnowledgeExtractionFilesReady}: true, {BotKnowledgeExtractionPrepared, BotKnowledgeExtractionHeld}: true, {BotKnowledgeExtractionPrepared, BotKnowledgeExtractionAborted}: true,
		{BotKnowledgeExtractionFilesReady, BotKnowledgeExtractionCommitted}: true, {BotKnowledgeExtractionFilesReady, BotKnowledgeExtractionHeld}: true, {BotKnowledgeExtractionFilesReady, BotKnowledgeExtractionAborted}: true,
		{BotKnowledgeExtractionHeld, BotKnowledgeExtractionAborted}: true,
	}
	for _, from := range states {
		for _, to := range states {
			if (ValidateBotKnowledgeExtractionTransition(from, to, false) == nil) != allowed[[2]BotKnowledgeExtractionState{from, to}] {
				t.Fatalf("%s -> %s", from, to)
			}
		}
	}
	if ValidateBotKnowledgeExtractionTransition(BotKnowledgeExtractionHeld, BotKnowledgeExtractionPrepared, true) != nil {
		t.Fatal("prepared retry denied")
	}
}
func knowledgeTestInput() BotKnowledgeExtractionInput {
	o := BotKnowledgeOutcome{Status: "failed", Failure: "search failed", Tools: []BotKnowledgeToolEvidence{{ID: "x", Name: "search", Failure: "timeout"}}}
	return BotKnowledgeExtractionInput{SchemaVersion: 1, Complete: true, OwnerMessage: "EUR", Source: BotKnowledgeExtractionSource{BotID: uuid.New(), RunID: uuid.New(), Version: 1, Sequence: 1, OutcomeDigest: BotKnowledgeDigest(o)}, Outcome: o, PriorFiles: []BotKnowledgeFileSummary{{Path: "preferences/currency.md", Digest: BotKnowledgeDigest("EUR"), Summary: "EUR"}}}
}
func TestBotKnowledgeSelectionSharedHomeRange(t *testing.T) {
	s := BotKnowledgeInputSelection{Policy: BotKnowledgeSelectionCurrentRunRecentHomeV1, Version: 1, CurrentRun: BotKnowledgeTranscriptSelection{SessionID: "home", After: 98, Through: 100, First: 99, Last: 100, Count: 2, Complete: true}, RecentHome: BotKnowledgeTranscriptSelection{SessionID: "home", Through: 98, Complete: true, OmittedBefore: true}, PriorFiles: BotKnowledgePriorFileSelection{Complete: true}}
	if err := s.Validate(nil); err != nil {
		t.Fatal("admitted Home range rejected", err)
	}
	s.RecentHome.Through = 99
	if s.Validate(nil) == nil {
		t.Fatal("overlapping history accepted")
	}
	s.RecentHome.Through = 98
	s.CurrentRun.SessionID = "run"
	if s.Validate(nil) == nil {
		t.Fatal("unproven run prefix omission accepted")
	}
}

func TestBotKnowledgeExtractionInputBoundsAndClone(t *testing.T) {
	i := knowledgeTestInput()
	if i.Validate() != nil {
		t.Fatal("valid rejected")
	}
	c := i.Clone()
	c.Outcome.Tools[0].Failure = "changed"
	c.PriorFiles[0].Summary = "changed"
	if i.Outcome.Tools[0].Failure != "timeout" || i.PriorFiles[0].Summary != "EUR" {
		t.Fatal("clone alias")
	}
	for _, mutate := range []func(*BotKnowledgeExtractionInput){func(i *BotKnowledgeExtractionInput) { i.SchemaVersion = 2 }, func(i *BotKnowledgeExtractionInput) { i.Complete = false }, func(i *BotKnowledgeExtractionInput) {
		i.Conversation = strings.Repeat("x", BotKnowledgeExtractionMaxInputBytes)
	}, func(i *BotKnowledgeExtractionInput) { i.Source.Sequence = 0 }, func(i *BotKnowledgeExtractionInput) { i.Outcome.Failure = "drift" }, func(i *BotKnowledgeExtractionInput) { i.PriorFiles = append(i.PriorFiles, i.PriorFiles[0]) }} {
		c := i.Clone()
		mutate(&c)
		if c.Validate() == nil {
			t.Fatal("invalid accepted")
		}
	}
	c = i.Clone()
	c.PriorFiles[0].Path = "tasks/daily/scripts/helper.py"
	if c.Validate() != nil {
		t.Fatal("prior supporting file summary rejected")
	}
	c.PriorFiles[0].Path = "../secret"
	if c.Validate() == nil {
		t.Fatal("outside summary accepted")
	}
}
func TestBotKnowledgeExtractionProposalClosedSchema(t *testing.T) {
	d := BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: BotKnowledgeDecisionChanges, Reason: "correction", Proposals: []BotKnowledgeProposal{{Kind: BotKnowledgeProposalPreference, Path: "preferences/currency.md", Content: "EUR", EvidenceIDs: []string{"x"}}}}
	if d.Validate() != nil {
		t.Fatal("valid rejected")
	}
	for _, p := range []string{"../secret.md", "preferences/../secrets.md", "preferences//x.md", "procedures/run.py", "goals/GOAL.md", "tasks/TASK.md", "/preferences/x.md", "preferences/x\\y.md"} {
		c := d.Clone()
		c.Proposals[0].Path = p
		if c.Validate() == nil {
			t.Fatalf("unsafe path %s", p)
		}
	}
	c := d.Clone()
	c.Proposals[0].Kind = "script"
	if c.Validate() == nil {
		t.Fatal("script promotion accepted")
	}
	c = d.Clone()
	c.Proposals = append(c.Proposals, c.Proposals[0])
	if c.Validate() == nil {
		t.Fatal("duplicate path")
	}
	c = d.Clone()
	c.Kind = BotKnowledgeDecisionNoChange
	if c.Validate() == nil {
		t.Fatal("no-change with edits")
	}
	c = d.Clone()
	c.Proposals[0].EvidenceIDs[0] = "mutated"
	if d.Proposals[0].EvidenceIDs[0] != "x" {
		t.Fatal("clone alias")
	}
}
func TestBotKnowledgeExtractionDecisionClonePreservesDigest(t *testing.T) {
	for _, tc := range []struct {
		name      string
		proposals []BotKnowledgeProposal
	}{
		{name: "nil"},
		{name: "empty", proposals: []BotKnowledgeProposal{}},
		{name: "nonempty_nil_evidence", proposals: []BotKnowledgeProposal{{Kind: BotKnowledgeProposalPreference, Path: "preferences/currency.md", Content: "EUR"}}},
		{name: "nonempty_empty_evidence", proposals: []BotKnowledgeProposal{{Kind: BotKnowledgeProposalPreference, Path: "preferences/currency.md", Content: "EUR", EvidenceIDs: []string{}}}},
		{name: "nonempty_evidence", proposals: []BotKnowledgeProposal{{Kind: BotKnowledgeProposalPreference, Path: "preferences/currency.md", Content: "EUR", EvidenceIDs: []string{"x"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := BotKnowledgeExtractionDecision{SchemaVersion: BotKnowledgeExtractionSchemaVersion, Kind: BotKnowledgeDecisionNoChange, Reason: "preference", Proposals: tc.proposals}
			if len(d.Proposals) > 0 {
				d.Kind = BotKnowledgeDecisionChanges
			}
			if err := d.Validate(); err != nil {
				t.Fatal(err)
			}
			before := BotKnowledgeDigest(d)
			clone := d.Clone()
			if !reflect.DeepEqual(d, clone) {
				t.Errorf("clone changed decision shape: original %#v; clone %#v", d, clone)
			}
			if got := BotKnowledgeDigest(clone); got != before {
				t.Errorf("clone changed digest: got %s, want %s", got, before)
			}
			if len(clone.Proposals) > 0 {
				clone.Proposals[0].Content = "changed"
				if len(clone.Proposals[0].EvidenceIDs) > 0 {
					clone.Proposals[0].EvidenceIDs[0] = "changed"
				}
				clone.Proposals[0].EvidenceIDs = append(clone.Proposals[0].EvidenceIDs, "new")
			}
			clone.Proposals = append(clone.Proposals, BotKnowledgeProposal{Content: "new"})
			if got := BotKnowledgeDigest(d); got != before {
				t.Errorf("mutating clone changed original digest: got %s, want %s", got, before)
			}
		})
	}
}

func TestBotKnowledgeExtractionLeaseFreshAuthority(t *testing.T) {
	now := time.Now()
	l := BotKnowledgeExtractionLease{BotID: uuid.New(), ExtractionID: uuid.New(), WorkerID: "worker", Fence: 1, ExpiresAt: now.Add(time.Minute)}
	if l.Validate(now) != nil {
		t.Fatal("valid lease")
	}
	if l.Validate(l.ExpiresAt) == nil {
		t.Fatal("expired lease accepted")
	}
	l.Fence = 0
	if l.Validate(now) == nil {
		t.Fatal("zero fence")
	}
}
func TestBotKnowledgeExtractionPublicationReadbackCAS(t *testing.T) {
	now := time.Now()
	d := BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: BotKnowledgeDecisionChanges, Reason: "preference", Proposals: []BotKnowledgeProposal{{Kind: BotKnowledgeProposalPreference, Path: "preferences/currency.md", Content: "EUR"}}}
	r := BotKnowledgeExtraction{ID: uuid.New(), Input: knowledgeTestInput(), State: BotKnowledgeExtractionPrepared, Revision: 3, AttemptID: uuid.New(), Decision: &d, DecisionDigest: BotKnowledgeDigest(d)}
	l := BotKnowledgeExtractionLease{BotID: r.Input.Source.BotID, ExtractionID: r.ID, WorkerID: "w", Fence: 2, ExpiresAt: now.Add(time.Minute)}
	sum := sha256.Sum256([]byte("EUR"))
	q := BotKnowledgeExtractionTransition{Lease: l, ExpectedRevision: 3, From: r.State, To: BotKnowledgeExtractionFilesReady, Readback: []BotKnowledgeFileReadback{{Path: d.Proposals[0].Path, Digest: hex.EncodeToString(sum[:])}}}
	if q.Validate(r, now) != nil {
		t.Fatal("valid readback rejected")
	}
	bad := q
	bad.Readback = nil
	if bad.Validate(r, now) == nil {
		t.Fatal("missing readback")
	}
	bad = q
	bad.ExpectedRevision--
	if bad.Validate(r, now) == nil {
		t.Fatal("stale revision")
	}
	bad = q
	changed := d.Clone()
	changed.Proposals[0].Content = "USD"
	bad.Decision = &changed
	bad.DecisionDigest = BotKnowledgeDigest(changed)
	if bad.Validate(r, now) == nil {
		t.Fatal("prepared decision replaced")
	}
	bad = q
	bad.Readback = append(bad.Readback, bad.Readback[0])
	if bad.Validate(r, now) == nil {
		t.Fatal("duplicate readback")
	}
	r.State = BotKnowledgeExtractionHeld
	q.From = r.State
	q.To = BotKnowledgeExtractionPrepared
	q.Readback = nil
	if q.Validate(r, now) != nil {
		t.Fatal("fresh prepared retry rejected")
	}
	r.Decision = nil
	if q.Validate(r, now) == nil {
		t.Fatal("uncertain replay permitted")
	}
}
