package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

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
	if _, err = NewBotKnowledgeRecallProjection([]BotKnowledgeRecallFile{file("knowledge/huge.md", strings.Repeat("x", BotKnowledgeRecallMaxSnapshotBytes))}); err != ErrBotKnowledgeRecallTooLarge {
		t.Fatalf("snapshot bound %v", err)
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
