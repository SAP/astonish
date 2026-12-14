package daemon

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

func TestFileServiceDisabledIndependentOfCompute(t *testing.T) {
	r, e := InitializeFileService(context.Background(), config.FileServiceDeploymentConfig{})
	if e != nil || r != nil {
		t.Fatal(r, e)
	}
}

// An omitted sandbox.backend means Docker; the session file binding must carry
// the normalized backend so it passes FileStorageBinding validation.
func TestSessionFilesBackendKindNormalizesDefault(t *testing.T) {
	for raw, want := range map[string]sandbox.BackendKind{"": sandbox.BackendKindDocker, "incus": sandbox.BackendKindDocker, "kubernetes": sandbox.BackendKindK8s, "docker": sandbox.BackendKindDocker} {
		cfg := &config.AppConfig{}
		cfg.Sandbox.Backend = raw
		if got := sessionFilesBackendKind(cfg); got != want {
			t.Fatalf("backend %q: got %q want %q", raw, got, want)
		}
		if !store.ValidFileStorageIdentity(string(sessionFilesBackendKind(cfg))) {
			t.Fatalf("backend %q yields invalid identity", raw)
		}
	}
}
func TestFileServiceConfigurationFailsClosed(t *testing.T) {
	t.Setenv("TEST_FILE_SERVICE_KEY", strings.Repeat("k", 32))
	base := config.FileServiceDeploymentConfig{Enabled: true, StorageInstanceID: "test-store", Audience: "test-files", SigningKeyEnv: "TEST_FILE_SERVICE_KEY", Endpoint: "http://files.default.svc:9394"}
	if _, e := InitializeFileService(context.Background(), base); e == nil {
		t.Fatal("accepted plaintext remote")
	}
	base.Endpoint = "https://user:secret@files.default.svc:9394"
	if _, e := InitializeFileService(context.Background(), base); e == nil {
		t.Fatal("accepted endpoint credentials")
	}
	base.SigningKeyFile = "/tmp/key"
	if _, e := InitializeFileService(context.Background(), base); e == nil {
		t.Fatal("accepted conflicting secret refs")
	}
}

// Review item 1: after initialization the daemon process no longer carries the
// signing key in its environment, whichever source was configured, so no child
// process (even one started with a nil Env) can inherit it.
func TestInitializeFileServiceRemovesKeyFromEnvironment(t *testing.T) {
	for _, name := range []string{"ASTONISH_FILE_SERVICE_KEY", "CUSTOM_FILES_SIGNING_KEY"} {
		t.Setenv(name, strings.Repeat("k", 32))
		c := config.FileServiceDeploymentConfig{Enabled: true, StorageInstanceID: "test-store", Audience: "test-files", SigningKeyEnv: name, Endpoint: "http://files.default.svc:9394"}
		_, _ = InitializeFileService(context.Background(), c) // endpoint rejected; key handling still applies
		if _, ok := os.LookupEnv(name); ok {
			t.Fatalf("%s still in daemon environment", name)
		}
	}
	t.Setenv("ASTONISH_FILE_SERVICE_KEY", strings.Repeat("k", 32))
	_, _ = InitializeFileService(context.Background(), config.FileServiceDeploymentConfig{Enabled: true, SigningKeyFile: "/nonexistent"})
	if _, ok := os.LookupEnv("ASTONISH_FILE_SERVICE_KEY"); ok {
		t.Fatal("conventional key env survived file-based configuration")
	}
}

// Review residual 2: the signing key must never be held by a daemon whose
// agent tools run unsandboxed with the daemon's UID.
func TestFileServiceRequiresSandboxedTools(t *testing.T) {
	off, on := false, true
	for _, tc := range []struct {
		name    string
		files   bool
		sandbox *bool
		wantErr bool
	}{
		{"files with sandbox off", true, &off, true},
		{"files with sandbox on", true, &on, false},
		{"files with sandbox default", true, nil, false},
		{"no files, sandbox off", false, &off, false},
	} {
		cfg := &config.AppConfig{FileService: config.FileServiceDeploymentConfig{Enabled: tc.files}, Sandbox: config.SandboxConfig{Enabled: tc.sandbox}}
		if err := requireSandboxedToolsForFileService(cfg); (err != nil) != tc.wantErr {
			t.Fatalf("%s: err=%v wantErr=%v", tc.name, err, tc.wantErr)
		}
	}
}

func TestFileServicePublicConfigMasksSecretReferences(t *testing.T) {
	b, e := json.Marshal(config.FileServiceDeploymentConfig{SigningKeyEnv: "SECRET_ENV", SigningKeyFile: "SECRET_PATH"})
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(string(b), "SECRET_") {
		t.Fatal("secret reference exposed", string(b))
	}
}

func TestDefaultLocalFileServiceForDockerSandbox(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.AppConfig{}
	got, err := DefaultLocalFileService(cfg, dir)
	if err != nil || !got.Enabled || !got.Docker.Managed || got.Docker.Volume == "" || got.Docker.Entrypoint != "/usr/local/bin/astonish-host" || got.SigningKeyFile == "" {
		t.Fatalf("default local file service = %+v, %v", got, err)
	}
	info, err := os.Stat(got.SigningKeyFile)
	if err != nil || info.Mode().Perm() != 0o600 || info.Size() < 32 {
		t.Fatalf("signing key not persisted securely: %v %v", info, err)
	}
	first, _ := os.ReadFile(got.SigningKeyFile)
	if _, err = DefaultLocalFileService(cfg, dir); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(got.SigningKeyFile)
	if string(first) != string(second) {
		t.Fatal("signing key rotated across restarts")
	}
	explicit := &config.AppConfig{FileService: config.FileServiceDeploymentConfig{Enabled: true, StorageInstanceID: "ops"}}
	if got, _ = DefaultLocalFileService(explicit, dir); got.StorageInstanceID != "ops" {
		t.Fatal("explicit configuration overridden")
	}
	disabled := false
	off := &config.AppConfig{Sandbox: config.SandboxConfig{Enabled: &disabled}}
	if got, _ = DefaultLocalFileService(off, dir); got.Enabled {
		t.Fatal("enabled file service without sandbox")
	}
	k8s := &config.AppConfig{Sandbox: config.SandboxConfig{Backend: "k8s"}}
	if got, _ = DefaultLocalFileService(k8s, dir); got.Enabled {
		t.Fatal("kubernetes must stay operator-configured")
	}
}

type volumeCheckBackend struct {
	sandbox.Backend
	kind sandbox.BackendKind
	set  bool
}

func (b *volumeCheckBackend) Kind() sandbox.BackendKind { return b.kind }
func (b *volumeCheckBackend) SetFileService(*sandbox.FileServiceClient, string, string, string, []byte) {
	b.set = true
}

// An endpoint-only file_service serves files but would start every Bot sandbox
// with an empty shared-volume mount source. Startup must refuse it explicitly.
func TestInstallProductionBotStorageRequiresSharedVolume(t *testing.T) {
	runtime := &FileServiceRuntime{Client: &sandbox.FileServiceClient{URL: "http://127.0.0.1:9394"}, StorageInstanceID: "local-files", Audience: "astonish-files", key: []byte(strings.Repeat("k", 32))}
	for _, kind := range []sandbox.BackendKind{sandbox.BackendKindDocker, sandbox.BackendKindK8s} {
		b := &volumeCheckBackend{kind: kind}
		cfg := &config.AppConfig{FileService: config.FileServiceDeploymentConfig{Enabled: true, StorageInstanceID: "local-files", Audience: "astonish-files", Endpoint: "http://127.0.0.1:9394"}}
		err := installProductionBotStorage(nil, b, runtime, cfg)
		if err == nil || !strings.Contains(err.Error(), "is required when file_service is enabled") {
			t.Fatalf("%s: endpoint-only file_service accepted: %v", kind, err)
		}
		if b.set {
			t.Fatalf("%s: storage installed with empty volume", kind)
		}
	}
}
