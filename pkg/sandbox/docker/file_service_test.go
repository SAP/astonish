package docker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/sandbox"
)

func TestFileServiceSingletonInspection(t *testing.T) {
	d := config.FileServiceDockerConfig{Volume: "files", Port: 9394}
	c := config.FileServiceDeploymentConfig{StorageInstanceID: "instance", Audience: "audience"}
	labels := map[string]string{fileServiceOwnerLabel: "v1"}
	key := []byte("12345678901234567890123456789012")
	x := map[string]any{"ID": "immutable-id", "Image": "sha256:image", "State": map[string]any{"Running": true}, "Config": map[string]any{"Labels": labels, "Env": []string{"ASTONISH_FILE_SERVICE_KEY=" + string(key)}, "Cmd": []string{"file-service", "--root=/files", "--listen=0.0.0.0:9394", "--storage-instance=instance", "--audience=audience"}}, "Mounts": []any{map[string]any{"Type": "volume", "Name": "files", "Destination": "/files", "RW": true}}, "HostConfig": map[string]any{"ReadonlyRootfs": true, "CapDrop": []string{"ALL"}, "SecurityOpt": []string{"no-new-privileges"}, "PortBindings": map[string]any{"9394/tcp": []any{map[string]any{"HostIP": "127.0.0.1", "HostPort": "9394"}}}}}
	raw, _ := json.Marshal([]any{x})
	id, running, e := validateFileServiceContainer(raw, d, c, "sha256:image", labels, key)
	if e != nil || id != "immutable-id" || !running {
		t.Fatal(id, running, e)
	}
	x["Mounts"] = []any{map[string]any{"Type": "bind", "Name": "files", "Destination": "/files", "RW": true}}
	raw, _ = json.Marshal([]any{x})
	if _, _, e = validateFileServiceContainer(raw, d, c, "sha256:image", labels, key); e == nil {
		t.Fatal("adopted host bind")
	}
}
func TestFileServiceAuthProbe(t *testing.T) {
	for _, status := range []int{403, 200, 404} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/operation" || r.Method != "POST" {
					t.Error("wrong endpoint")
				}
				w.WriteHeader(status)
			}))
			defer s.Close()
			e := ProbeFileService(context.Background(), s.URL, s.Client())
			if (e == nil) != (status == 403) {
				t.Fatal(e)
			}
		})
	}
}

// Review item 1: the signing key must never appear on the docker CLI argv
// (visible in the host process list); it is staged in a private env file.
func TestFileServiceCreateArgsNeverCarryKey(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	envFile, cleanup, err := writeFileServiceEnvFile(key)
	if err != nil {
		t.Fatal(err)
	}
	args := fileServiceCreateArgs(config.FileServiceDockerConfig{ContainerName: "c", Volume: "v", Port: 9394}, envFile)
	for _, a := range args {
		if strings.Contains(a, string(key)) || strings.HasPrefix(a, "--env=") {
			t.Fatalf("argv carries the key: %q", a)
		}
	}
	if !slices.Contains(args, "--env-file="+envFile) {
		t.Fatalf("env file not passed: %v", args)
	}
	info, err := os.Stat(envFile)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("env file not private: %v %v", info, err)
	}
	raw, _ := os.ReadFile(envFile)
	if string(raw) != "ASTONISH_FILE_SERVICE_KEY="+string(key)+"\n" {
		t.Fatalf("env file content %q", raw)
	}
	cleanup()
	if _, err = os.Stat(envFile); !os.IsNotExist(err) {
		t.Fatal("env file not removed")
	}
	if _, _, err = writeFileServiceEnvFile([]byte("line\ninjected=1")); err == nil {
		t.Fatal("multi-line key accepted")
	}
}

// A missing release-pinned image is pulled before the file service starts;
// any other tag is never pulled.
func TestEnsureFileServicePullsOnlyReleaseImage(t *testing.T) {
	withReleaseVersion(t, "v9.9.9")
	for _, tc := range []struct {
		image    string
		wantPull bool
	}{
		{sandbox.SandboxImageRepository + ":v9.9.9", true},
		{sandbox.SandboxImageRepository + ":latest", false},
	} {
		dir := t.TempDir()
		log := filepath.Join(dir, "log")
		// image inspect fails (missing) until a pull marks it present; the
		// run stops at the volume step, which is enough to observe the pull.
		bin := writeDockerTestScript(t, log, `printf '%s\n' "$*" >> '`+log+`'
case "$1" in
image) [ -f '`+dir+`/pulled' ] && { echo sha256:abc; exit 0; }; echo 'Error: No such image: x' >&2; exit 1;;
pull) touch '`+dir+`/pulled'; exit 0;;
volume) echo 'volume failed' >&2; exit 1;;
esac; exit 0`)
		c := config.FileServiceDeploymentConfig{Enabled: true, StorageInstanceID: "local-files", Audience: "astonish-files", Docker: config.FileServiceDockerConfig{Managed: true, Binary: bin, Image: tc.image, Volume: "files-vol"}}
		_, err := EnsureFileService(t.Context(), c, make([]byte, 32))
		b, _ := os.ReadFile(log)
		pulled := strings.Contains(string(b), "pull "+tc.image)
		if pulled != tc.wantPull {
			t.Fatalf("%s: pulled=%v want %v\n%s", tc.image, pulled, tc.wantPull, b)
		}
		if !tc.wantPull && (err == nil || !strings.Contains(err.Error(), "requires an existing image")) {
			t.Fatalf("%s: err = %v", tc.image, err)
		}
	}
}
