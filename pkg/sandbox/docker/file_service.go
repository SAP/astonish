package docker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/secretenv"
	"github.com/SAP/astonish/pkg/store"
)

const fileServiceOwnerLabel = "io.astonish.file-service"

var fileServiceManagerMu sync.Mutex

// EnsureFileService starts or adopts the exact singleton. It pulls only the
// sandbox image pinned to this release when missing (never another tag), and
// never replaces incompatible containers, removes storage, or mounts the
// Docker socket.
func EnsureFileService(ctx context.Context, c config.FileServiceDeploymentConfig, key []byte) (string, error) {
	fileServiceManagerMu.Lock()
	defer fileServiceManagerMu.Unlock()
	if !c.Enabled || !c.Docker.Managed || !store.ValidFileStorageIdentity(c.StorageInstanceID) || !store.ValidFileStorageIdentity(c.Audience) || len(key) < 32 {
		return "", errors.New("invalid managed file service configuration")
	}
	d := c.Docker
	if d.Binary == "" {
		d.Binary = "docker"
	}
	if d.ContainerName == "" {
		d.ContainerName = "astonish-files-" + c.StorageInstanceID
	}
	if d.Port == 0 {
		d.Port = 9394
	}
	if !store.ValidFileStorageIdentity(d.Volume) || !store.ValidFileStorageIdentity(d.ContainerName) || d.Image == "" || strings.HasPrefix(d.Image, "-") || (d.Entrypoint != "" && !strings.HasPrefix(d.Entrypoint, "/")) || d.Port < 1 || d.Port > 65535 {
		return "", errors.New("invalid file service image, volume, name or port")
	}
	image, err := runDocker(ctx, d.Binary, "image", "inspect", "--format={{.Id}}", d.Image)
	if err != nil && isImageNotFound(err) && sandboxImagePullable(d.Image) {
		// Only the image published with this exact release is fetched.
		db := &DockerBackend{cfg: Config{ContainerRuntimePath: d.Binary}}
		if perr := db.pullReleaseImage(ctx, d.Image); perr != nil {
			return "", fmt.Errorf("file service image %s is missing and could not be pulled: %w", d.Image, perr)
		}
		image, err = runDocker(ctx, d.Binary, "image", "inspect", "--format={{.Id}}", d.Image)
	}
	if err != nil {
		return "", fmt.Errorf("file service requires an existing image: %w", err)
	}
	imageID := strings.TrimSpace(string(image))
	if !strings.HasPrefix(imageID, "sha256:") {
		return "", errors.New("invalid image identity")
	}
	labels := map[string]string{fileServiceOwnerLabel: "v1", "io.astonish.storage-instance": c.StorageInstanceID, "io.astonish.file-audience": c.Audience}
	sum := sha256.Sum256(key)
	labels["io.astonish.file-key-digest"] = hex.EncodeToString(sum[:])
	out, err := runDocker(ctx, d.Binary, "volume", "inspect", d.Volume)
	if err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "no such volume") {
			return "", fmt.Errorf("inspect shared volume: %w", err)
		}
		args := []string{"volume", "create", "--driver=local"}
		for k, v := range labels {
			if k != "io.astonish.file-key-digest" {
				args = append(args, "--label="+k+"="+v)
			}
		}
		args = append(args, d.Volume)
		if _, err = runDocker(ctx, d.Binary, args...); err != nil {
			return "", err
		}
		out, err = runDocker(ctx, d.Binary, "volume", "inspect", d.Volume)
		if err != nil {
			return "", err
		}
	}
	var volumes []struct {
		Name, Driver    string
		Labels, Options map[string]string
	}
	if json.Unmarshal(out, &volumes) != nil || len(volumes) != 1 || volumes[0].Name != d.Volume || volumes[0].Driver != "local" || len(volumes[0].Options) != 0 {
		return "", errors.New("shared volume ownership/configuration mismatch")
	}
	for k, v := range labels {
		if k != "io.astonish.file-key-digest" && volumes[0].Labels[k] != v {
			return "", errors.New("shared volume label mismatch")
		}
	}
	out, err = runDocker(ctx, d.Binary, "container", "inspect", d.ContainerName)
	if err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "no such container") {
			return "", fmt.Errorf("inspect singleton file service: %w", err)
		}
		// The key travels through a short-lived 0600 env file, never argv, so it
		// is not visible in the host process list while the CLI runs. (Docker
		// socket holders can already read the shared volume directly, so the
		// container environment is not an additional trust boundary.)
		envFile, cleanup, err := writeFileServiceEnvFile(key)
		if err != nil {
			return "", err
		}
		defer cleanup()
		args := fileServiceCreateArgs(d, envFile)
		for k, v := range labels {
			args = append(args, "--label="+k+"="+v)
		}
		if d.Entrypoint != "" {
			args = append(args, "--entrypoint="+d.Entrypoint)
		}
		args = append(args, imageID, "file-service", "--root=/files", "--listen=0.0.0.0:9394", "--storage-instance="+c.StorageInstanceID, "--audience="+c.Audience)
		if _, err = runDocker(ctx, d.Binary, args...); err != nil {
			return "", errors.New("create singleton file service failed")
		}
		out, err = runDocker(ctx, d.Binary, "container", "inspect", d.ContainerName)
		if err != nil {
			return "", err
		}
	}
	id, running, err := validateFileServiceContainer(out, d, c, imageID, labels, key)
	if err != nil {
		return "", err
	}
	if !running {
		if _, err = runDocker(ctx, d.Binary, "container", "start", id); err != nil {
			return "", err
		}
	}
	endpoint := "http://127.0.0.1:" + strconv.Itoa(d.Port)
	if c.Endpoint != "" && strings.TrimRight(c.Endpoint, "/") != endpoint {
		return "", errors.New("managed file service endpoint conflicts with loopback publication")
	}
	return endpoint, nil
}

func validateFileServiceContainer(raw []byte, d config.FileServiceDockerConfig, c config.FileServiceDeploymentConfig, imageID string, labels map[string]string, key []byte) (string, bool, error) {
	var containers []struct {
		ID, Image string
		State     struct{ Running bool }
		Config    struct {
			Labels               map[string]string
			Env, Cmd, Entrypoint []string
		}
		Mounts []struct {
			Type, Name, Destination string
			RW                      bool
		}
		HostConfig struct {
			ReadonlyRootfs, Privileged   bool
			NetworkMode                  string
			CapDrop, CapAdd, SecurityOpt []string
			PortBindings                 map[string][]struct{ HostIP, HostPort string }
		}
	}
	if json.Unmarshal(raw, &containers) != nil || len(containers) != 1 {
		return "", false, errors.New("invalid singleton inspection")
	}
	x := containers[0]
	deny := func() (string, bool, error) {
		return "", false, errors.New("singleton file service ownership/security mismatch; operator intervention required")
	}
	if x.ID == "" || x.Image != imageID || x.HostConfig.Privileged || !x.HostConfig.ReadonlyRootfs || x.HostConfig.NetworkMode == "host" || len(x.HostConfig.CapAdd) != 0 {
		return deny()
	}
	for k, v := range labels {
		if x.Config.Labels[k] != v {
			return deny()
		}
	}
	if !containsFileServiceString(x.HostConfig.CapDrop, "ALL") || !containsFileServiceString(x.HostConfig.SecurityOpt, "no-new-privileges") {
		return deny()
	}
	if d.Entrypoint != "" && strings.Join(x.Config.Entrypoint, "\x00") != d.Entrypoint {
		return deny()
	}
	expected := []string{"file-service", "--root=/files", "--listen=0.0.0.0:9394", "--storage-instance=" + c.StorageInstanceID, "--audience=" + c.Audience}
	if strings.Join(x.Config.Cmd, "\x00") != strings.Join(expected, "\x00") || !containsFileServiceString(x.Config.Env, "ASTONISH_FILE_SERVICE_KEY="+string(key)) {
		return deny()
	}
	volumeCount := 0
	for _, mount := range x.Mounts {
		if mount.Type == "tmpfs" && mount.Destination == "/tmp" {
			continue
		}
		if mount.Type != "volume" || mount.Name != d.Volume || mount.Destination != "/files" || !mount.RW {
			return deny()
		}
		volumeCount++
	}
	if volumeCount != 1 {
		return deny()
	}
	ports := x.HostConfig.PortBindings["9394/tcp"]
	if len(x.HostConfig.PortBindings) != 1 || len(ports) != 1 || ports[0].HostIP != "127.0.0.1" || ports[0].HostPort != strconv.Itoa(d.Port) {
		return deny()
	}
	return x.ID, x.State.Running, nil
}

// fileServiceCreateArgs never carries the signing key itself.
func fileServiceCreateArgs(d config.FileServiceDockerConfig, envFile string) []string {
	return []string{"container", "create", "--name=" + d.ContainerName, "--restart=unless-stopped", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=128", "--memory=512m", "--cpus=1", "--tmpfs=/tmp:rw,noexec,nosuid,size=64m", "--publish=127.0.0.1:" + strconv.Itoa(d.Port) + ":9394", "--mount=type=volume,src=" + d.Volume + ",dst=/files", "--env-file=" + envFile}
}

// writeFileServiceEnvFile stages the signing key for `docker container create
// --env-file`. The file is private to this user and removed after create.
func writeFileServiceEnvFile(key []byte) (string, func(), error) {
	if bytes.ContainsAny(key, "\r\n\x00") {
		return "", nil, errors.New("file service signing key must be a single line")
	}
	dir, err := os.MkdirTemp("", "astonish-files-env-")
	if err != nil {
		return "", nil, errors.New("stage file service key failed")
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	p := filepath.Join(dir, "env")
	if err = os.WriteFile(p, append([]byte(secretenv.FileServiceKey+"="), append(append([]byte(nil), key...), '\n')...), 0o600); err != nil {
		cleanup()
		return "", nil, errors.New("stage file service key failed")
	}
	return p, cleanup, nil
}

func containsFileServiceString(values []string, want string) bool {
	for _, s := range values {
		if s == want {
			return true
		}
	}
	return false
}

// ProbeFileService verifies that the operation endpoint rejects unsigned traffic.
// Admission of an authenticated operation is checked by the caller after binding.
func ProbeFileService(ctx context.Context, endpoint string, client *http.Client) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return errors.New("invalid file service endpoint")
	}
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(endpoint, "/")+"/v1/operation", strings.NewReader("{\"capability\":\"invalid\",\"request\":{}}\n"))
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("file service unavailable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		return fmt.Errorf("file service auth probe failed: status %d", resp.StatusCode)
	}
	return nil
}
