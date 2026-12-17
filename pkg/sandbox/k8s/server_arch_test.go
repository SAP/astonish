package k8s

import (
	"runtime"
	"testing"
)

// TestK8sBackendServerArchitecture_MatchesProcessArch guards against the
// hard-coded "amd64" regression: on arm64 clusters the base-layer build
// downloaded kasmvncserver_bookworm_*_amd64.deb and apt failed with
// "Unable to correct problems, you have held broken packages".
func TestK8sBackendServerArchitecture_MatchesProcessArch(t *testing.T) {
	want := "amd64"
	if runtime.GOARCH == "arm64" {
		want = "arm64"
	}
	if got := (&K8sBackend{}).ServerArchitecture(); got != want {
		t.Fatalf("ServerArchitecture() = %q, want %q (runtime.GOARCH=%s)", got, want, runtime.GOARCH)
	}
}
