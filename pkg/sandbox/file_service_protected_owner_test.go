package sandbox

import "testing"

func TestParseFileServiceProtectedOwner(t *testing.T) {
	for in, want := range map[string]FileServiceProtectedOwner{"": {0, 0}, "0:0": {0, 0}, "65534:65534": {65534, 65534}, " 7:9 ": {7, 9}} {
		got, err := ParseFileServiceProtectedOwner(in)
		if err != nil || got != want {
			t.Fatalf("%q: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"65534", "a:b", "-1:0", "0:-1", "1000:1000", "1000:0", "0:1000", "1:2:3", ":"} {
		if _, err := ParseFileServiceProtectedOwner(in); err == nil {
			t.Fatalf("%q accepted", in)
		}
	}
}

func TestNewFileServiceRejectsInvalidProtectedOwner(t *testing.T) {
	_, err := NewFileService(FileServiceConfig{Root: t.TempDir(), StorageInstanceID: "s", Audience: "a", SigningKey: make([]byte, 32), ProtectedOwner: "1000:1000"})
	if err == nil {
		t.Fatal("workload identity accepted as protected owner")
	}
}
