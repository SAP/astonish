package api

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestEmployeePaginatedCorrectionInspectionAcceptance(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	ref := store.BotContentRef{Format: store.BotContentFormatVersion, Scope: store.BotContentScope{BotID: req.Bot.ID, OwnerID: req.Bot.OwnerID.String()}, Kind: store.BotContentArtifact, Key: "content-v1/paged", Revision: 1, SizeBytes: 20 << 10, SHA256: strings.Repeat("b", 64)}
	a := store.BotArtifact{ID: uuid.New(), HomeID: req.Bot.Home.ID, RelativePath: "outputs/corrected.txt", MediaType: "text/plain", SizeBytes: ref.SizeBytes, SHA256: ref.SHA256, ContentRef: &ref}
	resources := &BotChatResources{PublishedFiles: func() []store.BotArtifact { return []store.BotArtifact{a} }}
	s := &botEmployeeChatService{req: req, resources: resources}
	ctx = bot.WithEmployeeWorkerControlService(ctx, s)
	marker := "employee-inspection:" + a.ID.String()
	original := a
	original.ID = uuid.New()
	original.SHA256 = strings.Repeat("a", 64)
	originalRef := ref
	originalRef.SHA256 = original.SHA256
	original.ContentRef = &originalRef
	resources.PublishedFiles = func() []store.BotArtifact { return []store.BotArtifact{original, a} }
	raw, _ := json.Marshal(a)
	s.completion.reportBodies = map[string]string{"employee-correction:correction": original.ID.String() + ":" + original.SHA256, "employee-correction-result:correction": string(raw)}
	accept := func() *store.BotWorkState {
		old := store.NewBotAgentWorkState(store.BotWorkContract{BotID: req.Bot.ID, RunID: req.Run.ID, Version: 1, Instructions: req.Instructions})
		draft := old.Clone()
		draft.Phase = store.BotWorkFinished
		draft.AgentWork.Disposition = store.AgentWorkAnswered
		draft.Candidate = &store.BotWorkCandidate{Revision: 1, EventID: "final", Text: "Corrected result", Bodies: map[string]string{}, Artifacts: []store.BotArtifact{original, a}}
		if !employeeInspectedResultReview(ctx, resources, old, draft, ChatCompletion{FinalEventID: "final"}, store.BotReport{EffectState: store.BotReportEffectsConfirmed}) {
			return nil
		}
		return draft
	}
	// The actual two returned pages were previously discarded as incomplete.
	for _, r := range [][2]int{{0, 16384}, {0, 16384}, {18000, 20480}} {
		if err := RecordEmployeeArtifactInspectionRange(ctx, a, r[0], r[1]); err != nil {
			t.Fatal(err)
		}
		if s.completion.reportBodies[marker] != "" || accept() != nil {
			t.Fatal("duplicate/gapped pages certified full inspection or final acceptance")
		}
	}
	if err := RecordEmployeeArtifactInspectionRange(ctx, a, 16384, 18000); err != nil {
		t.Fatal(err)
	}
	if s.completion.reportBodies[marker] == "" {
		t.Fatal("fully consumed paginated correction has no inspection marker")
	}
	if s.completion.reportBodies[marker] != string(raw) {
		t.Fatal("marker lost exact immutable identity")
	}
	draft := accept()
	if draft == nil || draft.Review == nil || draft.Review.CandidateDigest != draft.Candidate.ContentDigest() || len(draft.Candidate.Artifacts) != 1 || draft.Candidate.Artifacts[0].ID != a.ID || draft.Candidate.Bodies[marker] != string(raw) {
		t.Fatal("complete correction was not accepted with its exact inspection marker")
	}
	stale := a
	stale.SHA256 = strings.Repeat("c", 64)
	staleRef := ref
	staleRef.SHA256 = stale.SHA256
	stale.ContentRef = &staleRef
	resources.PublishedFiles = func() []store.BotArtifact { return []store.BotArtifact{stale} }
	if err := RecordEmployeeArtifactInspectionRange(ctx, stale, 0, int(stale.SizeBytes)); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatal("changed digest borrowed prior coverage", err)
	}
	if err := RecordEmployeeArtifactInspectionRange(ctx, a, -1, 1); !errors.Is(err, store.ErrBotInvalid) {
		t.Fatal("negative range accepted", err)
	}
	if err := RecordEmployeeArtifactInspectionRange(ctx, a, 0, int(a.SizeBytes)+1); !errors.Is(err, store.ErrBotInvalid) {
		t.Fatal("oversized range accepted", err)
	}
}
