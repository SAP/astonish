package store

import (
	"github.com/google/uuid"
	"strings"
	"testing"
	"time"
)

func TestBotArtifactRegistryValidation(t *testing.T) {
	id := uuid.New()
	run := uuid.New()
	ref := BotContentRef{Format: 1, Scope: BotContentScope{OrgID: "org", TeamID: "team", OwnerID: uuid.NewString(), BotID: id}, Kind: BotContentArtifact, Key: "content-v1/artifact-1-abc", SHA256: strings.Repeat("a", 64), SizeBytes: 20, Revision: 1}
	q := BotArtifactCommit{Lease: BotLease{BotID: id, RunID: run, Fence: 1, WorkerID: "worker"}, Artifact: BotArtifact{ID: uuid.New(), HomeID: uuid.New(), RelativePath: "outputs/image.png", MediaType: "image/png", Title: "Image", ContentRef: &ref, SizeBytes: 20, SHA256: ref.SHA256}, Producer: "browser", CallID: "call"}
	if err := q.Validate(); err != nil {
		t.Fatal(err)
	}
	a := BotArtifactRecord{SchemaVersion: 1, BotArtifact: q.Artifact, BotID: id, RunID: run, HomeSessionID: uuid.New(), Producer: q.Producer, CallID: q.CallID, ReadyAt: time.Now().UTC(), Sequence: 1, ReviewState: BotArtifactReviewPending, ReviewRevision: 1}
	if a.Validate() != nil || a.Ready().Validate() != nil {
		t.Fatal("valid record rejected")
	}
	for _, p := range []string{"../escape", "/absolute", "outputs/../hidden", "a\\b", "a\n"} {
		bad := q
		bad.Artifact.RelativePath = p
		if bad.Validate() == nil {
			t.Fatal("unsafe path", p)
		}
	}
	bad := q
	bad.Artifact.SizeBytes++
	if bad.Validate() == nil {
		t.Fatal("forged size")
	}
	if BotArtifactDedupKey(run, "ab", "c", 0) == BotArtifactDedupKey(run, "a", "bc", 0) {
		t.Fatal("ambiguous key")
	}
}
