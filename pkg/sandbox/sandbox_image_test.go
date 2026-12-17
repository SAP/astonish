package sandbox

import (
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/version"
)

func TestDefaultSandboxImagePinsReleaseVersion(t *testing.T) {
	saved := version.Version
	t.Cleanup(func() { version.Version = saved })

	version.Version = "dev"
	if got := DefaultSandboxImage(); got != SandboxImageRepository+":latest" {
		t.Fatalf("dev default = %q", got)
	}
	if !strings.Contains(SandboxImageFix(DefaultSandboxImage()), "make docker-sandbox-base") {
		t.Fatal("dev fix should be a local build")
	}

	version.Version = "v3.10.0"
	if got := DefaultSandboxImage(); got != SandboxImageRepository+":v3.10.0" {
		t.Fatalf("release default = %q, want the exact release tag", got)
	}
	if !strings.Contains(SandboxImageFix(DefaultSandboxImage()), "docker pull "+SandboxImageRepository+":v3.10.0") {
		t.Fatal("release fix should pull the exact tag")
	}
}

func TestSandboxImageErrorIs(t *testing.T) {
	err := error(&SandboxImageError{Image: "x", Reason: "is missing", Fix: "build it"})
	if err.Error() != "sandbox image x is missing; build it" {
		t.Fatalf("msg = %q", err)
	}
}
