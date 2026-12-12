package docker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SAP/astonish/pkg/config"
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
