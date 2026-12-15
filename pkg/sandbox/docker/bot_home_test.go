package docker

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/google/uuid"
)

func testBotHome() *sandbox.BotHomeBinding {
	s := sandbox.BotHomeScope{OrgID: "org", TeamID: "team", UserID: "user", BotID: "bot"}
	return &sandbox.BotHomeBinding{Scope: s, Backend: sandbox.BackendKindDocker, Ref: botHomeVolume(s)}
}
func homeVolumeJSON(b *sandbox.BotHomeBinding, driver string, options map[string]string, owner string) string {
	raw, _ := json.Marshal([]any{map[string]any{"Name": b.Ref, "Driver": driver, "Options": options, "Labels": map[string]string{botHomeScopeLabel: owner, botHomeVersionLabel: "1"}}})
	return string(raw)
}

// Shared fixtures intentionally leave the legacy metadata helpers unchanged.
func sharedHomeTestConfig() (config.FileServiceDeploymentConfig, []byte) {
	return config.FileServiceDeploymentConfig{Enabled: true, StorageInstanceID: "home-instance", Audience: "home-audience", Docker: config.FileServiceDockerConfig{Managed: true, Volume: "home-files", ContainerName: "home-service", Image: "home-image", Port: 9394}}, []byte("12345678901234567890123456789012")
}
func sharedHomeTestScope() sandbox.BotHomeScope {
	return sandbox.BotHomeScope{OrgID: "org", TeamID: "11111111-1111-4111-8111-111111111111", UserID: "22222222-2222-4222-8222-222222222222", BotID: "33333333-3333-4333-8333-333333333333"}
}

const sharedHomeTestSession = "44444444-4444-4444-8444-444444444444"

func sharedHomeTestBinding(t *testing.T, db *DockerBackend, client *sandbox.FileServiceClient) *sandbox.BotHomeBinding {
	t.Helper()
	c, key := sharedHomeTestConfig()
	db.SetFileService(client, c.StorageInstanceID, c.Audience, c.Docker.Volume, key)
	b, err := db.botStorage.NewSessionBinding(sharedHomeTestScope(), sharedHomeTestSession, "")
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func sharedHomeTestLabels(c config.FileServiceDeploymentConfig, key []byte, container bool) map[string]string {
	labels := map[string]string{fileServiceOwnerLabel: "v1", "io.astonish.storage-instance": c.StorageInstanceID, "io.astonish.file-audience": c.Audience}
	if container {
		sum := sha256.Sum256(key)
		labels["io.astonish.file-key-digest"] = hex.EncodeToString(sum[:])
	}
	return labels
}
func sharedHomeTestJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
func sharedHomeTestVolume(c config.FileServiceDeploymentConfig, key []byte) map[string]any {
	return map[string]any{"Name": c.Docker.Volume, "Driver": "local", "Options": map[string]string{}, "Labels": sharedHomeTestLabels(c, key, false)}
}
func sharedHomeTestContainer(c config.FileServiceDeploymentConfig, key []byte) map[string]any {
	return map[string]any{"ID": "immutable-home-service", "Image": "sha256:home-image", "State": map[string]any{"Running": true},
		"Config":     map[string]any{"Labels": sharedHomeTestLabels(c, key, true), "Env": []string{"ASTONISH_FILE_SERVICE_KEY=" + string(key)}, "Cmd": []string{"file-service", "--root=/files", "--listen=0.0.0.0:9394", "--storage-instance=" + c.StorageInstanceID, "--audience=" + c.Audience}},
		"Mounts":     []any{map[string]any{"Type": "volume", "Name": c.Docker.Volume, "Destination": "/files", "RW": true}},
		"HostConfig": map[string]any{"ReadonlyRootfs": true, "CapDrop": []string{"ALL"}, "SecurityOpt": []string{"no-new-privileges"}, "PortBindings": map[string]any{"9394/tcp": []any{map[string]any{"HostIP": "127.0.0.1", "HostPort": strconv.Itoa(c.Docker.Port)}}}}}
}
func sharedHomeTestLog(t *testing.T, log string) string {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
func TestBotHomeVolumeOwnership(t *testing.T) {
	cases := []struct {
		name, field, value, label, raw string
		ok                             bool
	}{
		{name: "owned", ok: true}, {name: "remote", field: "Driver", value: "nfs"}, {name: "host-bind", field: "Options"}, {name: "wrong-name", field: "Name", value: "other"},
		{name: "malformed", raw: "{"}, {name: "missing", raw: "[]"}, {name: "duplicate"}, {name: "missing-labels", field: "Labels"},
	}
	for _, label := range []string{fileServiceOwnerLabel, "io.astonish.storage-instance", "io.astonish.file-audience"} {
		cases = append(cases, struct {
			name, field, value, label, raw string
			ok                             bool
		}{name: "foreign-" + label, label: label, value: "foreign"}, struct {
			name, field, value, label, raw string
			ok                             bool
		}{name: "missing-" + label, label: label})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, key := sharedHomeTestConfig()
			v := sharedHomeTestVolume(c, key)
			switch tc.field {
			case "Options":
				v[tc.field] = map[string]string{"device": "/", "o": "bind"}
			case "Labels":
				delete(v, "Labels")
			case "Driver", "Name":
				v[tc.field] = tc.value
			}
			if tc.label != "" {
				labels := v["Labels"].(map[string]string)
				if tc.value == "" {
					delete(labels, tc.label)
				} else {
					labels[tc.label] = tc.value
				}
			}
			raw := sharedHomeTestJSON(t, []any{v})
			if tc.raw != "" {
				raw = tc.raw
			}
			if tc.name == "duplicate" {
				raw = sharedHomeTestJSON(t, []any{v, v})
			}
			log := filepath.Join(t.TempDir(), "log")
			t.Setenv("DOCKER_TEST_LOG", log)
			c.Docker.Binary = writeDockerTestScript(t, log, `printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"
case "$1 $2" in
'image inspect') echo sha256:home-image ;;
'volume inspect') printf '%s\n' '`+raw+`' ;;
'container inspect') printf '%s\n' '`+sharedHomeTestJSON(t, []any{sharedHomeTestContainer(c, key)})+`' ;;
*) exit 91 ;;
esac`)
			endpoint, err := EnsureFileService(t.Context(), c, key)
			if (err == nil) != tc.ok {
				t.Fatalf("EnsureFileService = %q, %v", endpoint, err)
			}
			commands := sharedHomeTestLog(t, log)
			if !strings.Contains(commands, "volume inspect "+c.Docker.Volume+"\n") {
				t.Fatalf("wrong volume: %s", commands)
			}
			if tc.ok && endpoint != "http://127.0.0.1:9394" {
				t.Fatalf("wrong endpoint: %q", endpoint)
			}
			if !tc.ok && strings.Contains(commands, "container ") {
				t.Fatalf("rejected volume reached container: %s", commands)
			}
			for _, denied := range []string{"create", "start", " rm", "exec", "pull"} {
				if strings.Contains(commands, denied) {
					t.Fatalf("unexpected %q: %s", denied, commands)
				}
			}
		})
	}
	db := &DockerBackend{}
	b := sharedHomeTestBinding(t, db, &sandbox.FileServiceClient{})
	subpath, err := db.botStorage.PublicSubpath(b)
	if err != nil {
		t.Fatal(err)
	}
	mount := func() map[string]any {
		return map[string]any{"Type": "volume", "Source": db.botStorage.Volume, "Target": botHomeMount, "ReadOnly": false, "VolumeOptions": map[string]string{"Subpath": subpath}}
	}
	for _, name := range []string{"owned", "missing", "duplicate", "foreign", "host-bind", "readonly", "absent-options", "absent-subpath", "empty-subpath", "wrong-subpath", "sibling-subpath", "private-subpath", "private-mount", "root-alias", "public-alias"} {
		t.Run("mount-"+name, func(t *testing.T) {
			m := mount()
			mounts := []any{m}
			switch name {
			case "missing":
				mounts = []any{}
			case "duplicate":
				mounts = append(mounts, mount())
			case "foreign":
				m["Source"] = "other"
			case "host-bind":
				m["Type"] = "bind"
			case "readonly":
				m["ReadOnly"] = true
			case "absent-options":
				delete(m, "VolumeOptions")
			case "absent-subpath":
				m["VolumeOptions"] = map[string]string{}
			case "empty-subpath":
				m["VolumeOptions"] = map[string]string{"Subpath": ""}
			case "wrong-subpath":
				m["VolumeOptions"] = map[string]string{"Subpath": "v1/other/public"}
			case "sibling-subpath":
				m["VolumeOptions"] = map[string]string{"Subpath": strings.Replace(subpath, sharedHomeTestSession, "55555555-5555-4555-8555-555555555555", 1)}
			case "private-subpath":
				m["VolumeOptions"] = map[string]string{"Subpath": strings.TrimSuffix(subpath, "public") + "private"}
			case "private-mount":
				mounts = append(mounts, map[string]any{"Type": "volume", "Source": "other", "Target": botPrivateMount})
			case "root-alias":
				mounts = append(mounts, map[string]any{"Type": "volume", "Source": db.botStorage.Volume, "Target": "/files"})
			case "public-alias":
				alias := mount()
				alias["Target"] = "/alias"
				mounts = append(mounts, alias)
			}
			log := filepath.Join(t.TempDir(), "log")
			t.Setenv("DOCKER_TEST_LOG", log)
			local := &DockerBackend{cfg: Config{ContainerRuntimePath: writeDockerTestScript(t, log, `printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"
printf '%s\n' '`+sharedHomeTestJSON(t, mounts)+`'`)}}
			sharedHomeTestBinding(t, local, &sandbox.FileServiceClient{})
			if err := local.validateBotHomeContainer(t.Context(), "run", b); (err == nil) != (name == "owned") {
				t.Fatalf("mount validation = %v", err)
			}
			if got := sharedHomeTestLog(t, log); got != "inspect --format {{json .HostConfig.Mounts}} "+containerName("run")+"\n" {
				t.Fatalf("wrong inspection: %q", got)
			}
		})
	}
}
func TestBotHomeCreateVolumeAndRejectArbitraryReference(t *testing.T) {
	c, key := sharedHomeTestConfig()
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	t.Setenv("DOCKER_TEST_LOG", log)
	t.Setenv("HOME_CREATED", filepath.Join(dir, "created"))
	c.Docker.Binary = writeDockerTestScript(t, log, `printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"
case "$1 $2" in
'image inspect') echo sha256:home-image ;;
'volume create') touch "$HOME_CREATED" ;;
'volume inspect')
 if [ ! -f "$HOME_CREATED" ]; then echo 'No such volume' >&2; exit 1; fi
 printf '%s\n' '`+sharedHomeTestJSON(t, []any{sharedHomeTestVolume(c, key)})+`' ;;
'container inspect') printf '%s\n' '`+sharedHomeTestJSON(t, []any{sharedHomeTestContainer(c, key)})+`' ;;
*) exit 91 ;;
esac`)
	for i := 0; i < 2; i++ {
		if _, err := EnsureFileService(t.Context(), c, key); err != nil {
			t.Fatal(err)
		}
	}
	deploymentLog := sharedHomeTestLog(t, log)
	if strings.Count(deploymentLog, "volume inspect "+c.Docker.Volume+"\n") != 3 {
		t.Fatalf("missing reinspection: %s", deploymentLog)
	}
	var creates []string
	for _, line := range strings.Split(strings.TrimSpace(deploymentLog), "\n") {
		if strings.HasPrefix(line, "volume create ") {
			creates = append(creates, line)
		}
	}
	if len(creates) != 1 {
		t.Fatalf("not singleton create: %s", deploymentLog)
	}
	got := strings.Fields(creates[0])
	want := []string{"volume", "create", "--driver=local", "--label=" + fileServiceOwnerLabel + "=v1", "--label=io.astonish.storage-instance=" + c.StorageInstanceID, "--label=io.astonish.file-audience=" + c.Audience, c.Docker.Volume}
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("wrong flags: %v", got)
	}
	var mu sync.Mutex
	var grants []sandbox.FileServiceGrant
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		var req sandbox.FileServiceRequest
		if r.Method != http.MethodPost || r.URL.Path != "/v1/operation" || json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("wrong request")
			w.WriteHeader(403)
			return
		}
		part, _, _ := strings.Cut(req.Capability, ".")
		raw, err := base64.RawURLEncoding.DecodeString(part)
		var g sandbox.FileServiceGrant
		if err != nil || json.Unmarshal(raw, &g) != nil {
			t.Error("malformed grant")
			w.WriteHeader(403)
			return
		}
		signed, err := sandbox.SignFileServiceGrant(key, g)
		var q map[string]any
		if err != nil || !hmac.Equal([]byte(signed), []byte(req.Capability)) || g.Audience != c.Audience || g.Binding.StorageInstanceID != c.StorageInstanceID || g.Operation != "ensure" || g.Domain != sandbox.FileServicePublic || g.Namespace != sandbox.FileServiceSessions || g.RequestDigest != sandbox.FileServiceRequestDigest(req.Request) || json.Unmarshal(req.Request, &q) != nil || q["op"] != "ensure" || q["binding"] != sharedHomeTestScope().Key() {
			t.Error("invalid signed ensure")
			w.WriteHeader(403)
			return
		}
		mu.Lock()
		grants = append(grants, g)
		mu.Unlock()
		receipt, _ := json.Marshal(sandbox.FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: sandbox.FileServiceDurable})
		var header [5]byte
		header[0] = 3 // production terminal frame
		binary.BigEndian.PutUint32(header[1:], uint32(len(receipt)))
		if _, err := w.Write(header[:]); err != nil {
			t.Error(err)
			return
		}
		if _, err := w.Write(receipt); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	db := &DockerBackend{cfg: Config{ContainerRuntimePath: c.Docker.Binary}}
	expected := sharedHomeTestBinding(t, db, &sandbox.FileServiceClient{URL: server.URL, HTTP: server.Client()})
	siblingScope := expected.Scope
	siblingScope.BotID = "55555555-5555-4555-8555-555555555555"
	sibling, err := db.botStorage.NewSessionBinding(siblingScope, "66666666-6666-4666-8666-666666666666", "")
	if err != nil || sibling.Equal(expected) {
		t.Fatalf("independent Bot binding: %+v %v", sibling, err)
	}
	expectedPath, err := db.botStorage.PublicSubpath(expected)
	if err != nil {
		t.Fatal(err)
	}
	siblingPath, err := db.botStorage.PublicSubpath(sibling)
	if err != nil || siblingPath == expectedPath {
		t.Fatalf("sibling not isolated: %q %v", siblingPath, err)
	}
	for i := 0; i < 2; i++ {
		b, err := db.EnsureBotHomeSession(t.Context(), expected.Scope, sharedHomeTestSession)
		if err != nil || !b.Equal(expected) {
			t.Fatalf("unstable ensure: %+v %v", b, err)
		}
	}
	storage, err := db.botStorage.Binding(expected)
	if err != nil {
		t.Fatal(err)
	}
	generation := uuid.NewSHA1(uuid.NameSpaceOID, []byte(c.StorageInstanceID+"\x00"+expected.Scope.Key()+"\x00"+sharedHomeTestSession)).String()
	if storage.ResourceID != sharedHomeTestSession || storage.OwnerID != expected.Scope.TeamID || storage.OrgID != expected.Scope.OrgID || storage.Generation != generation || storage.BackendID != string(sandbox.BackendKindDocker) {
		t.Fatalf("wrong storage: %+v", storage)
	}
	mu.Lock()
	if len(grants) != 2 || grants[0].Binding != *storage || grants[1].Binding != *storage || grants[0].OperationID == grants[1].OperationID {
		t.Errorf("wrong grants: %+v", grants)
	}
	mu.Unlock()
	for _, name := range []string{"host-path", "legacy-volume", "malformed-shared", "changed-scope", "changed-backend", "changed-storage-instance"} {
		t.Run(name, func(t *testing.T) {
			b := expected.Clone()
			switch name {
			case "host-path":
				b.Ref = "/tmp/user-supplied"
			case "legacy-volume":
				b.Ref = botHomeVolume(b.Scope)
			case "malformed-shared":
				b.Ref = "shared-files-v1:!"
			case "changed-scope":
				b.Scope.UserID = "55555555-5555-4555-8555-555555555555"
			case "changed-backend":
				b.Backend = sandbox.BackendKindK8s
			case "changed-storage-instance":
				foreign := *db.botStorage
				foreign.StorageInstanceID = "foreign-instance"
				other, err := foreign.NewSessionBinding(b.Scope, sharedHomeTestSession, storage.Generation)
				if err != nil {
					t.Fatal(err)
				}
				b = other
			}
			if db.validateBotHome(t.Context(), b) == nil {
				t.Fatal("accepted arbitrary reference")
			}
			if db.botStorage.Ensure(t.Context(), b) == nil {
				t.Fatal("transport accepted arbitrary reference")
			}
			mu.Lock()
			count := requests
			mu.Unlock()
			if count != 2 {
				t.Fatalf("rejection sent request: %d", count)
			}
			if got := sharedHomeTestLog(t, log); got != deploymentLog {
				t.Fatalf("rejection invoked Docker: %s", got)
			}
		})
	}
	if got := sharedHomeTestLog(t, log); got != deploymentLog {
		t.Fatalf("Bot ensure invoked Docker: %s", got)
	}
}
func TestBotHomeMountOutsideOverlayAndOrdinaryUnchanged(t *testing.T) {
	db := &DockerBackend{cfg: Config{LayersDir: "/layers", SandboxImage: "image"}}
	b := sharedHomeTestBinding(t, db, &sandbox.FileServiceClient{})
	subpath, err := db.botStorage.PublicSubpath(b)
	if err != nil {
		t.Fatal(err)
	}
	spec := sandbox.SessionSpec{SessionID: "run", BotHome: b}
	runArgs := db.dockerRunArgs(spec, "container", "base", "/uppers")
	args := strings.Join(runArgs, " ")
	wantMount := "--mount=type=volume,source=" + db.botStorage.Volume + ",target=" + botHomeMount + ",volume-subpath=" + subpath + ",volume-nocopy"
	publicMounts, homeEnv := 0, 0
	for _, arg := range runArgs {
		if strings.Contains(arg, botPrivateMount) {
			t.Fatalf("private mount in args: %s", args)
		}
		if strings.HasPrefix(arg, "--mount=") && (strings.Contains(arg, db.botStorage.Volume) || strings.Contains(arg, botHomeMount)) {
			publicMounts++
			if arg != wantMount {
				t.Fatalf("shared root/alias or wrong public mount: %q", arg)
			}
		}
		if arg == "--env=HOME=/root" {
			homeEnv++
		}
		if arg == "--env=ASTONISH_BOT_HOME=1" {
			homeEnv++
		}
	}
	if publicMounts != 1 || homeEnv != 2 {
		t.Fatalf("wrong home args: %s", args)
	}
	spec.BotHome = nil
	ordinary := strings.Join(db.dockerRunArgs(spec, "container", "base", "/uppers"), " ")
	if strings.Contains(ordinary, "bot-home") || strings.Contains(ordinary, "HOME=") {
		t.Fatalf("ordinary changed: %s", ordinary)
	}
	script := botHomeMountScript()
	for _, s := range []string{"mountpoint -q /sandbox/rootfs", "test ! -L /sandbox/rootfs/workspace", "mount --bind " + botHomeMount + " /sandbox/rootfs/workspace", "stat -c '%d:%i'", "chmod 0700"} {
		if !strings.Contains(script, s) {
			t.Errorf("missing guard %q", s)
		}
	}
	if strings.Contains(script, "/sandbox/rootfs/root") {
		t.Fatal("Bot files must be presented at /workspace, not bound over /root")
	}
	if strings.Contains(persistUpperScript(), botHomeMount) {
		t.Fatal("home included in capture")
	}
}
func TestBotHomeRecoveryConflictAndRetention(t *testing.T) {
	b := testBotHome()
	spec := sandbox.SessionSpec{SessionID: "run", Type: sandbox.SessionTypeChat, TemplateID: "base", LayerChain: []string{"base"}, Image: "image", BotHome: b}
	db := &DockerBackend{cfg: Config{UppersDir: t.TempDir()}}
	m := newDockerSessionMetadata(spec)
	if err := db.writeSessionMetadata(m); err != nil {
		t.Fatal(err)
	}
	m, err := db.readSessionMetadata("run")
	if err != nil || !m.BotHome.Equal(b) {
		t.Fatalf("metadata home lost: %+v %v", m, err)
	}
	restored, err := db.recoverySpec(m, sandbox.SessionSpec{SessionID: "run"}, true)
	if err != nil || !restored.BotHome.Equal(b) {
		t.Fatalf("recovery lost home: %+v %v", restored, err)
	}
	conflict := spec
	conflict.BotHome = b.Clone()
	conflict.BotHome.Scope.UserID = "foreign"
	if _, err := db.recoverySpec(m, conflict, false); err == nil {
		t.Fatal("conflicting recovery accepted")
	}
	if _, err := db.adoptContainerMetadata(t.Context(), spec, "container"); err == nil {
		t.Fatal("legacy adoption accepted home")
	}
	log := filepath.Join(t.TempDir(), "log")
	t.Setenv("DOCKER_TEST_LOG", log)
	db.cfg.ContainerRuntimePath = writeDockerTestScript(t, log, `printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"`)
	if err := db.DestroySession(t.Context(), "run"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(log)
	if strings.Contains(string(data), b.Ref) || !strings.Contains(string(data), "volume rm "+overlayVolumeName("run")) {
		t.Fatalf("destroy touched home or missed run: %s", data)
	}
}
func TestBotHomeOrdinaryExecPreparationDoesNotCallDocker(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	t.Setenv("DOCKER_TEST_LOG", log)
	db := &DockerBackend{cfg: Config{UppersDir: t.TempDir(), ContainerRuntimePath: writeDockerTestScript(t, log, `printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"; exit 1`)}}
	for _, id := range []string{"legacy", "ordinary"} {
		if id == "ordinary" {
			if err := db.writeSessionMetadata(newDockerSessionMetadata(sandbox.SessionSpec{SessionID: id, TemplateID: "base", LayerChain: []string{"base"}, Image: "image"})); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.prepareBotHomeExec(t.Context(), id); err != nil {
			t.Fatalf("ordinary prepare %s: %v", id, err)
		}
	}
	if data, _ := os.ReadFile(log); len(data) != 0 {
		t.Fatalf("ordinary prepare invoked Docker: %s", data)
	}
}

func TestBotHomeExecFailsClosedBeforeDispatch(t *testing.T) {
	b := testBotHome()
	log := filepath.Join(t.TempDir(), "log")
	t.Setenv("DOCKER_TEST_LOG", log)
	db := &DockerBackend{cfg: Config{UppersDir: t.TempDir(), ContainerRuntimePath: writeDockerTestScript(t, log, `printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"
if [ "$1" = volume ]; then printf '%s\n' '`+homeVolumeJSON(b, "local", nil, b.Scope.Key())+`'; exit; fi
printf '%s\n' '[]'`)}}
	spec := sandbox.SessionSpec{SessionID: "run", TemplateID: "base", LayerChain: []string{"base"}, Image: "image", BotHome: b}
	if err := db.writeSessionMetadata(newDockerSessionMetadata(spec)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		exec func() error
	}{
		{"buffered", func() error {
			_, err := db.Exec(t.Context(), "run", sandbox.ExecSpec{Command: []string{"must-not-execute"}})
			return err
		}},
		{"interactive", func() error {
			_, err := db.ExecInteractive(t.Context(), "run", sandbox.PTYSpec{Command: []string{"must-not-execute"}})
			return err
		}},
		{"streaming", func() error {
			_, err := db.ExecStreaming(t.Context(), "run", sandbox.ExecStreamSpec{Command: []string{"must-not-execute"}})
			return err
		}},
		{"push", func() error {
			return db.PushFile(t.Context(), "run", "/root/must-not-execute", strings.NewReader("data"), 0600)
		}},
		{"pull", func() error { _, err := db.PullFile(t.Context(), "run", "/root/must-not-execute"); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.exec(); err == nil {
				t.Fatal("operation fell back without mounted home")
			}
		})
	}
	data, _ := os.ReadFile(log)
	if strings.Contains(string(data), "must-not-execute") {
		t.Fatalf("dispatch before mount: %s", data)
	}
}
