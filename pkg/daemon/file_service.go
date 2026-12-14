package daemon

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/sandbox"
	sboxdocker "github.com/SAP/astonish/pkg/sandbox/docker"
	"github.com/SAP/astonish/pkg/secretenv"
	"github.com/SAP/astonish/pkg/store"
)

// FileServiceRuntime is daemon-owned and shared by all resettable factories.
// Signing authority is private; callers supply already-authorized exact grants.
type FileServiceRuntime struct {
	Client            *sandbox.FileServiceClient
	StorageInstanceID string
	Audience          string
	key               []byte
}

func (r *FileServiceRuntime) Sign(g sandbox.FileServiceGrant) (string, error) {
	if r == nil || g.Binding.StorageInstanceID != r.StorageInstanceID || g.Audience != r.Audience {
		return "", sandbox.ErrFileServiceDenied
	}
	return sandbox.SignFileServiceGrant(r.key, g)
}

// Close drains idle connections only. Persistent service/storage outlive the API;
// shutdown must never stop a service shared by another API or delete its volume.
func (r *FileServiceRuntime) Close() {
	if r != nil && r.Client != nil && r.Client.HTTP != nil {
		r.Client.HTTP.CloseIdleConnections()
	}
}

// Local Docker defaults: the daemon manages one singleton file service on one
// named volume, using the sandbox image's host binary. No operator config is
// required for single-machine installations; Kubernetes stays operator-owned.
const (
	defaultLocalFileStorageInstance = "local-files"
	defaultLocalFileAudience        = "astonish-files"
	defaultLocalFileVolume          = "astonish-files"
	defaultLocalFileEntrypoint      = "/usr/local/bin/astonish-host"
	defaultLocalFileKeyName         = "file-service.key"
)

// DefaultLocalFileService returns the effective file-service configuration.
// An explicit file_service section always wins. Otherwise, when the sandbox
// is enabled on the Docker backend, a managed local service is configured with
// a persistent signing key stored in configDir (created with mode 0600).
func DefaultLocalFileService(cfg *config.AppConfig, configDir string) (config.FileServiceDeploymentConfig, error) {
	if cfg == nil {
		return config.FileServiceDeploymentConfig{}, nil
	}
	if cfg.FileService.Enabled || !sandbox.IsSandboxEnabled(&cfg.Sandbox) || cfg.Sandbox.BackendKind() != string(sandbox.BackendKindDocker) || configDir == "" {
		return cfg.FileService, nil
	}
	keyPath := filepath.Join(configDir, defaultLocalFileKeyName)
	if err := ensureLocalFileServiceKey(keyPath); err != nil {
		return config.FileServiceDeploymentConfig{}, err
	}
	image := os.Getenv("ASTONISH_SANDBOX_IMAGE")
	if image == "" {
		image = "ghcr.io/sap/astonish-sandbox-base:latest"
	}
	return config.FileServiceDeploymentConfig{
		Enabled:           true,
		StorageInstanceID: defaultLocalFileStorageInstance,
		Audience:          defaultLocalFileAudience,
		SigningKeyFile:    keyPath,
		Docker: config.FileServiceDockerConfig{
			Managed:    true,
			Image:      image,
			Volume:     defaultLocalFileVolume,
			Entrypoint: defaultLocalFileEntrypoint,
		},
	}, nil
}

// requireSandboxedToolsForFileService refuses a daemon that would hold the
// file-service signing key while agent tools (shell_command, process tools,
// stdio MCP) run on the daemon host with its UID. The key grants cross-tenant
// file authority, and a key file or scrubbed environment only protects it
// while agent code cannot run as the daemon user. Local Code mode never starts
// the daemon file service and is unaffected.
func requireSandboxedToolsForFileService(cfg *config.AppConfig) error {
	if cfg == nil || !cfg.FileService.Enabled || sandbox.IsSandboxEnabled(&cfg.Sandbox) {
		return nil
	}
	return errors.New("file_service.enabled requires sandbox.enabled: without a sandbox, agent tools run as the daemon user and could read the file-service signing key")
}

// sessionFilesBackendKind returns the normalized sandbox backend recorded in
// session file bindings. The raw config value may be empty (default Docker),
// which would produce an invalid binding identity.
func sessionFilesBackendKind(cfg *config.AppConfig) sandbox.BackendKind {
	if cfg == nil {
		return sandbox.BackendKindDocker
	}
	return sandbox.BackendKind(cfg.Sandbox.BackendKind())
}

func ensureLocalFileServiceKey(path string) error {
	if info, err := os.Stat(path); err == nil {
		if !info.Mode().IsRegular() || info.Size() < 32 {
			return errors.New("local file service signing key is invalid")
		}
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return errors.New("inspect local file service signing key failed")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return errors.New("create configuration directory failed")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return errors.New("generate file service signing key failed")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil
		}
		return errors.New("create file service signing key failed")
	}
	if _, err = f.WriteString(hex.EncodeToString(raw)); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return errors.New("write file service signing key failed")
	}
	return f.Close()
}

func InitializeFileService(ctx context.Context, c config.FileServiceDeploymentConfig) (*FileServiceRuntime, error) {
	// Whatever the configured source, the signing key never stays in this
	// process environment: children started with a nil Env inherit it.
	secretenv.Register(c.SigningKeyEnv)
	defer secretenv.UnsetAll()
	if !c.Enabled {
		return nil, nil
	}
	if !store.ValidFileStorageIdentity(c.StorageInstanceID) || !store.ValidFileStorageIdentity(c.Audience) || c.TimeoutSeconds < 0 {
		return nil, errors.New("invalid file service identity or timeout")
	}
	if (c.SigningKeyEnv == "") == (c.SigningKeyFile == "") {
		return nil, errors.New("file service requires exactly one persistent signing key reference")
	}
	var key []byte
	if c.SigningKeyEnv != "" {
		// Remove the key from this process environment so no child process
		// (agent shell, git, gh) can inherit cross-tenant signing authority.
		key = []byte(secretenv.Consume(c.SigningKeyEnv))
	} else {
		var err error
		key, err = os.ReadFile(c.SigningKeyFile)
		if err != nil {
			return nil, errors.New("read file service signing key failed")
		}
	}
	if len(key) < 32 {
		return nil, errors.New("file service signing key must contain at least 32 bytes")
	}
	endpoint := c.Endpoint
	if c.Docker.Managed {
		var err error
		endpoint, err = sboxdocker.EnsureFileService(ctx, c, key)
		if err != nil {
			return nil, err
		}
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("invalid internal file service endpoint")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")) {
		return nil, errors.New("file service requires TLS except on loopback")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// HTTP/1.1 supports the service's synchronous full-duplex commit handshake.
	transport.ForceAttemptHTTP2 = false
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: c.TLSServerName}
	if c.CAFile != "" {
		pem, e := os.ReadFile(c.CAFile)
		if e != nil {
			return nil, errors.New("read file service CA failed")
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("invalid file service CA")
		}
		transport.TLSClientConfig.RootCAs = pool
	}
	timeout := time.Duration(c.TimeoutSeconds) * time.Second
	if timeout == 0 {
		timeout = 5 * time.Minute
	}
	client := &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		err = sboxdocker.ProbeFileService(probeCtx, endpoint, client)
		if err == nil {
			break
		}
		select {
		case <-probeCtx.Done():
			transport.CloseIdleConnections()
			return nil, err
		case <-time.After(100 * time.Millisecond):
		}
	}
	return &FileServiceRuntime{Client: &sandbox.FileServiceClient{URL: strings.TrimRight(endpoint, "/"), HTTP: client}, StorageInstanceID: c.StorageInstanceID, Audience: c.Audience, key: key}, nil
}
