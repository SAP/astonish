package openrouter

import (
	"testing"
	"time"
)

func TestBotKnownPriceCachedMetadataExactSnapshot(t *testing.T) {
	modelCacheMu.Lock()
	previous, previousTime := modelCache, modelCacheTime
	metadata := ModelMetadata{ID: "owner/exact"}
	metadata.Pricing.Prompt = "0.000001"
	metadata.Pricing.Completion = "0"
	modelCache = map[string]ModelMetadata{metadata.ID: metadata}
	modelCacheTime = time.Now()
	modelCacheMu.Unlock()
	t.Cleanup(func() {
		modelCacheMu.Lock()
		modelCache, modelCacheTime = previous, previousTime
		modelCacheMu.Unlock()
	})
	got, ok := CachedModelMetadata(metadata.ID)
	if !ok || got != metadata {
		t.Fatalf("snapshot=%+v exact=%v", got, ok)
	}
	got.Pricing.Prompt = "changed"
	if next, _ := CachedModelMetadata(metadata.ID); next.Pricing.Prompt != metadata.Pricing.Prompt {
		t.Fatal("returned live metadata")
	}
	for _, id := range []string{"exact", "owner/exact:free", "owner/exact ", ""} {
		if _, ok := CachedModelMetadata(id); ok {
			t.Fatalf("borrowed tariff for %q", id)
		}
	}
	modelCacheMu.Lock()
	modelCacheTime = time.Now().Add(-2 * modelCacheTTL)
	modelCacheMu.Unlock()
	if _, ok := CachedModelMetadata(metadata.ID); ok {
		t.Fatal("expired tariff accepted")
	}
	// No network-capable fetch is invoked for an empty cache either.
	modelCacheMu.Lock()
	modelCache = nil
	modelCacheMu.Unlock()
	if _, ok := CachedModelMetadata(metadata.ID); ok {
		t.Fatal("empty cache accepted")
	}
}
