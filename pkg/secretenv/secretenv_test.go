package secretenv

import (
	"os"
	"slices"
	"testing"
)

func TestScrubRemovesRegisteredSecrets(t *testing.T) {
	Register("ASTONISH_TEST_CUSTOM_KEY")
	got := Scrub([]string{"PATH=/bin", FileServiceKey + "=k", "ASTONISH_TEST_CUSTOM_KEY=v", "ASTONISH_FILE_SERVICE_KEY_HINT=ok"})
	want := []string{"PATH=/bin", "ASTONISH_FILE_SERVICE_KEY_HINT=ok"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestConsumeUnsetsAndScrubs(t *testing.T) {
	t.Setenv("ASTONISH_TEST_CONSUMED", "secret-value")
	if v := Consume("ASTONISH_TEST_CONSUMED"); v != "secret-value" {
		t.Fatalf("value %q", v)
	}
	if _, ok := os.LookupEnv("ASTONISH_TEST_CONSUMED"); ok {
		t.Fatal("secret still in process environment")
	}
	t.Setenv("ASTONISH_TEST_CONSUMED", "reintroduced")
	for _, kv := range Environ() {
		if kv == "ASTONISH_TEST_CONSUMED=reintroduced" {
			t.Fatal("registered secret reached child environment")
		}
	}
}
