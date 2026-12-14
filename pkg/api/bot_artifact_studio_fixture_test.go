package api

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// The browser fixture consumes the exact public Go DTO, never a parallel invented wire shape.
func TestBotArtifactStudioFixtureContract(t *testing.T) {
	repo, files := newReadyDelivery(t)
	repo.b.ID = uuid.MustParse("11111111-1111-4111-8111-111111111111")
	repo.b.Home.ID = uuid.MustParse("22222222-2222-4222-8222-222222222222")
	repo.b.HomeSessionID = uuid.MustParse("33333333-3333-4333-8333-333333333333")
	r := repo.record
	r.BotID, r.HomeID, r.HomeSessionID = repo.b.ID, repo.b.Home.ID, repo.b.HomeSessionID
	r.RunID = uuid.MustParse("44444444-4444-4444-8444-444444444444")
	r.ID = uuid.MustParse("55555555-5555-4555-8555-555555555555")
	r.RelativePath = "generated/run-one/capture.png"
	r.ContentRef = nil
	fixture := struct {
		EventType string                 `json:"event_type"`
		Ready     store.BotArtifactReady `json:"ready"`
		Page      store.BotArtifactPage  `json:"page"`
		Bytes     []byte                 `json:"bytes"`
	}{store.BotArtifactReadyKey, r.Ready(), store.BotArtifactPage{Artifacts: []store.BotArtifactRecord{r}}, files.immutable}
	raw, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if destination := os.Getenv("ASTONISH_ARTIFACT_STUDIO_FIXTURE"); destination != "" {
		if err := os.WriteFile(destination, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
}
