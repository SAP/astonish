package docker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

func TestBotHomeCleanupMissingHomeStillDeletesWorkspace(t *testing.T) {
	if runtime.GOOS != "linux" {
		// The production confined filesystem engine is Linux-only. Delegate this
		// exact root, without skips or synthetic HTTP responses, to the existing
		// isolated runner and require every physical subcase to run and pass.
		repo, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		for {
			if info, err := os.Stat(filepath.Join(repo, "go.mod")); err == nil && !info.IsDir() {
				break
			}
			parent := filepath.Dir(repo)
			if parent == repo {
				t.Fatal("BLOCKED: cannot locate repository go.mod for Linux purge fixture")
			}
			repo = parent
		}
		const harness = `import importlib.util, os, sys
from pathlib import Path
p = Path('tests/e2eboot/bots_acceptance_driver.py').resolve()
spec = importlib.util.spec_from_file_location('purge_driver', p)
d = importlib.util.module_from_spec(spec)
spec.loader.exec_module(d)
source = dict(os.environ)
env = {k: v for k, v in d.file_first_env(source).items() if not k.startswith('ASTONISH_')}
tier = 'docker-purge-fixture'
package = './pkg/sandbox/docker'
root = 'TestBotHomeCleanupMissingHomeStillDeletesWorkspace'
required = [root] + [root + '/' + case for case in (
    'absent-generation-denied', 'absent-public-denied', 'empty-public-purges-private')]
runner, issues = d.consolidation_linux_fixture_prerequisites(source, tier, env)
if issues:
    raise SystemExit('BLOCKED: ' + '; '.join(issues) + '; set ASTONISH_TEST_DOCKER=1 and ASTONISH_BOT_FILES_TEST_IMAGE to an existing local Linux image')
directory = Path(sys.argv[1])
with (directory / 'purge.jsonl').open('w') as log:
    evidence = d.ConsolidationEvidence(required, log, env)
    ok = d.consolidation_linux_fixture_run(tier, package, [root], runner, env, directory, evidence)
issues = d.consolidation_exact_errors(evidence, package, required)
print((directory / 'purge.jsonl').read_text(), flush=True)
print('PURGE_FIXTURE_RUNNER', runner, flush=True)
if not ok or issues:
    raise SystemExit('FAIL: ' + '; '.join(issues or ['subprocess failed']))
print('PURGE_FIXTURE_PASS', flush=True)
`
		cmd := exec.CommandContext(t.Context(), "python3", "-B", "-c", harness, t.TempDir())
		cmd.Dir = repo
		output, err := cmd.CombinedOutput()
		t.Logf("real Linux purge evidence:\n%s", output)
		if err != nil {
			t.Fatalf("BLOCKED or failed real Linux purge fixture: %v\n%s", err, output)
		}
		return
	}

	for _, mode := range []string{"absent-generation-denied", "absent-public-denied", "empty-public-purges-private"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			rootBefore, err := os.Stat(root)
			if err != nil {
				t.Fatal(err)
			}
			c, key := sharedHomeTestConfig()
			service, err := sandbox.NewFileService(sandbox.FileServiceConfig{Root: root, StorageInstanceID: c.StorageInstanceID, Audience: c.Audience, SigningKey: key})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := service.Close(); err != nil {
					t.Error(err)
				}
			})
			server := httptest.NewServer(service)
			t.Cleanup(server.Close)
			httpClient := server.Client()
			httpClient.Timeout = 10 * time.Second
			log := filepath.Join(t.TempDir(), "calls")
			if err := os.WriteFile(log, nil, 0600); err != nil {
				t.Fatal(err)
			}
			db := &DockerBackend{cfg: Config{ContainerRuntimePath: writeDockerTestScript(t, log, `printf '%s\n' "$*" >> '`+log+`'
exit 97
`)}}
			b := sharedHomeTestBinding(t, db, &sandbox.FileServiceClient{URL: server.URL, HTTP: httpClient})
			const siblingSession = "55555555-5555-4555-8555-555555555555"
			sibling, err := db.botStorage.NewSessionBinding(sharedHomeTestScope(), siblingSession, "")
			if err != nil {
				t.Fatal(err)
			}
			// Check the independently specified hierarchy and identity, not merely
			// two results from the same subpath helper. Private is beside public.
			paths := func(home *sandbox.BotHomeBinding, session string) (string, string, string) {
				t.Helper()
				binding, err := db.botStorage.Binding(home)
				if err != nil {
					t.Fatal(err)
				}
				scope := sharedHomeTestScope()
				if binding.StorageInstanceID != c.StorageInstanceID || binding.BackendID != string(sandbox.BackendKindDocker) || binding.OrgID != scope.OrgID || binding.ResourceScope != store.FileResourceTeam || binding.OwnerID != scope.TeamID || binding.ResourceID != session || binding.Generation == "" {
					t.Fatalf("wrong storage identity: %+v", binding)
				}
				want := filepath.Join("v1", "orgs", scope.OrgID, "teams", scope.TeamID, "sessions", session, binding.Generation, "public")
				got, err := db.botStorage.PublicSubpath(home)
				if err != nil || got != filepath.ToSlash(want) {
					t.Fatalf("wrong public hierarchy: %q, want %q: %v", got, want, err)
				}
				generation := filepath.Dir(filepath.Join(root, want))
				return generation, filepath.Join(generation, "public"), filepath.Join(generation, "private")
			}
			generation, public, private := paths(b, sharedHomeTestSession)
			siblingGeneration, siblingPublic, siblingPrivate := paths(sibling, siblingSession)
			if generation == siblingGeneration || filepath.Dir(filepath.Dir(generation)) != filepath.Dir(filepath.Dir(siblingGeneration)) {
				t.Fatal("target and sibling do not occupy distinct sessions under the same owner")
			}
			if err := db.botStorage.Ensure(t.Context(), sibling); err != nil {
				t.Fatalf("signed sibling Ensure: %v", err)
			}
			write := func(path, value string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
			}
			assertBytes := func(path, want string) {
				t.Helper()
				got, err := os.ReadFile(path)
				if err != nil || string(got) != want {
					t.Fatalf("physical bytes at %s: %q, want %q: %v", path, got, want, err)
				}
			}
			assertAbsent := func(path string) {
				t.Helper()
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("physical path must remain absent: %s: %v", path, err)
				}
			}
			assertEmpty := func(path string) {
				t.Helper()
				entries, err := os.ReadDir(path)
				if err != nil || len(entries) != 0 {
					t.Fatalf("physical root must exist and be empty: %s: %v (%v)", path, entries, err)
				}
			}
			write(filepath.Join(siblingPublic, "public-sentinel"), "sibling public bytes")
			write(filepath.Join(siblingPrivate, "private-sentinel"), "sibling private bytes")
			assertPreserved := func() {
				t.Helper()
				assertBytes(filepath.Join(siblingPublic, "public-sentinel"), "sibling public bytes")
				assertBytes(filepath.Join(siblingPrivate, "private-sentinel"), "sibling private bytes")
				rootAfter, err := os.Stat(root)
				if err != nil || !os.SameFile(rootBefore, rootAfter) {
					t.Fatalf("shared storage root inode changed: %v", err)
				}
				if db.botStorage.StorageInstanceID != c.StorageInstanceID || db.botStorage.Audience != c.Audience || db.botStorage.Volume != c.Docker.Volume {
					t.Fatal("configured shared storage identity changed")
				}
				data, err := os.ReadFile(log)
				if err != nil || len(data) != 0 {
					t.Fatalf("file cleanup invoked container runtime: %q: %v", data, err)
				}
			}
			if mode == "absent-generation-denied" {
				assertAbsent(generation)
				if err := db.DeleteBotHome(t.Context(), b); err == nil {
					t.Fatal("purge accepted a physically absent generation")
				}
				assertAbsent(generation)
				assertAbsent(public)
				assertAbsent(private)
			} else {
				if err := db.botStorage.Ensure(t.Context(), b); err != nil {
					t.Fatalf("signed target Ensure: %v", err)
				}
				assertEmpty(public)
				privateSentinel := filepath.Join(private, "private-sentinel")
				write(privateSentinel, "target private bytes")
				if mode == "absent-public-denied" {
					if err := os.Remove(public); err != nil {
						t.Fatal(err)
					}
					assertAbsent(public)
					if err := db.DeleteBotHome(t.Context(), b); err == nil {
						t.Fatal("purge accepted a physically absent public root")
					}
					assertAbsent(public)
					assertBytes(privateSentinel, "target private bytes")
				} else {
					for attempt := 0; attempt < 2; attempt++ {
						if err := db.DeleteBotHome(t.Context(), b); err != nil {
							t.Fatalf("signed purge attempt %d: %v", attempt+1, err)
						}
						assertAbsent(privateSentinel)
						assertEmpty(public)
						assertEmpty(private)
						info, err := os.Stat(generation)
						if err != nil || !info.IsDir() {
							t.Fatalf("generation lost after purge: %v", err)
						}
						marker, err := os.Lstat(filepath.Join(generation, "control", "deleted"))
						if err != nil || !marker.Mode().IsRegular() {
							t.Fatalf("purge tombstone missing: %v", err)
						}
						assertPreserved()
					}
				}
			}
			assertPreserved()
		})
	}
}

type botCleanupDeleteFailureStore struct {
	store.SandboxSessionStore
	commit bool
}

func (s *botCleanupDeleteFailureStore) Delete(ctx context.Context, id string) error {
	if s.commit {
		if err := s.SandboxSessionStore.Delete(ctx, id); err != nil {
			return err
		}
	}
	return errors.New("injected interruption at registry deletion")
}

func TestBotHomeCleanupExactOwnershipAndRetry(t *testing.T) {
	for _, mode := range []string{"owned", "owned-private", "owned-restored-private", "foreign-private", "wrong-generation-private", "bind-private", "readonly-private", "duplicate-private", "unexpected-mount", "unexpected-private-mount", "missing-container", "foreign-owner", "foreign-label", "foreign-name", "foreign-mount", "revoked", "overlay-failure", "registry-failure", "registry-committed-crash", "unregistered", "wrong-generation-public"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedCleanupFixture(t)
			db, b, id, root := f.db, f.binding, f.id, f.root
			reg := db.cfg.Sessions
			payload := filepath.Join(db.upperPath(id), "private-payload")
			sharedCleanupWrite(t, payload, []byte("owned data"))
			// Reconstruction must retain the same external codec authority, not
			// merely copy cfg (which does not contain botStorage).
			c, key := sharedHomeTestConfig()
			client := &sandbox.FileServiceClient{}
			db.SetFileService(client, c.StorageInstanceID, c.Audience, c.Docker.Volume, key)
			sourcePublic := f.public
			if mode == "owned-restored-private" || mode == "wrong-generation-private" || mode == "wrong-generation-public" {
				var err error
				b, err = db.botStorage.NewRestoreBinding(b)
				if err != nil {
					t.Fatal(err)
				}
				f.binding = b
				f.public, err = db.botStorage.PublicSubpath(b)
				if err != nil {
					t.Fatal(err)
				}
				if f.public == sourcePublic {
					t.Fatal("restore did not change generation")
				}
				f.target = f.record(id, f.physical, f.public, b)
			}
			spec := sandbox.SessionSpec{SessionID: id, UserID: b.Scope.UserID, OrgSlug: b.Scope.OrgID, TeamSlug: b.Scope.TeamID, BotHome: b, TemplateID: "base", LayerChain: []string{"base"}, Image: "image"}
			if err := db.writeSessionMetadata(newDockerSessionMetadata(spec)); err != nil {
				t.Fatal(err)
			}
			registryFailure := mode == "registry-failure" || mode == "registry-committed-crash"
			if registryFailure {
				reg = sandbox.NewSessionRegistryFromStore(&botCleanupDeleteFailureStore{SandboxSessionStore: f.store, commit: mode == "registry-committed-crash"})
				db.cfg.Sessions = reg
			}
			if mode == "foreign-owner" {
				rec, err := reg.GetSession(id)
				if err != nil || rec == nil {
					t.Fatalf("target registry: %+v %v", rec, err)
				}
				rec.CreatedBy = "foreign"
				if err := reg.PutSession(rec); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "unregistered" {
				if err := reg.Remove(id); err != nil {
					t.Fatal(err)
				}
			}
			actual := f.target["Mounts"].([]any)
			requests := f.target["HostConfig"].(map[string]any)["Mounts"].([]any)
			switch mode {
			case "foreign-label":
				f.target["Config"].(map[string]any)["Labels"].(map[string]string)[botHomeScopeLabel] = "foreign"
			case "foreign-name":
				f.target["Name"] = "/foreign-forged-session-label"
			case "foreign-mount":
				actual[0].(map[string]any)["Name"] = "foreign"
				actual[0].(map[string]any)["Source"] = "/engine/foreign"
				requests[0].(map[string]any)["Source"] = "foreign"
			case "wrong-generation-public":
				requests[0].(map[string]any)["VolumeOptions"] = map[string]any{"Subpath": sourcePublic}
			}
			if strings.Contains(mode, "private") {
				private := map[string]any{"Type": "volume", "Name": "home-files", "Source": "/engine/home-files", "Destination": botPrivateMount, "RW": true}
				request := map[string]any{"Type": "volume", "Source": "home-files", "Target": botPrivateMount, "ReadOnly": false, "VolumeOptions": map[string]any{"Subpath": strings.TrimSuffix(f.public, "/public") + "/private"}}
				switch mode {
				case "foreign-private":
					private["Name"], private["Source"], request["Source"] = "foreign", "/engine/foreign", "foreign"
				case "wrong-generation-private":
					request["VolumeOptions"] = map[string]any{"Subpath": strings.TrimSuffix(sourcePublic, "/public") + "/private"}
				case "bind-private":
					private["Type"], request["Type"] = "bind", "bind"
					private["Source"], request["Source"] = filepath.Join(root, "private"), filepath.Join(root, "private")
					delete(private, "Name")
					delete(request, "VolumeOptions")
				case "readonly-private":
					private["RW"], request["ReadOnly"] = false, true
				case "duplicate-private":
					actual, requests = append(actual, private), append(requests, request)
				}
				actual, requests = append(actual, private), append(requests, request)
			}
			if mode == "unexpected-mount" || mode == "unexpected-private-mount" {
				actual = append(actual, map[string]any{"Type": "bind", "Source": "/foreign", "Destination": "/external", "RW": true})
				requests = append(requests, map[string]any{"Type": "bind", "Source": "/foreign", "Target": "/external", "ReadOnly": false})
			}
			f.target["Mounts"] = actual
			f.target["HostConfig"].(map[string]any)["Mounts"] = requests
			f.saveRecords()
			if mode == "missing-container" {
				f.mark("gone")
			}
			if mode == "overlay-failure" {
				f.mark("overlay-failure")
			}
			metadataPath := filepath.Join(db.upperPath(id), dockerSessionMetadataFile)
			beforeMetadata, err := os.ReadFile(metadataPath)
			if err != nil {
				t.Fatal(err)
			}
			beforeRegistry, err := reg.GetSession(id)
			if err != nil {
				t.Fatal(err)
			}
			beforeRegistryJSON, err := json.Marshal(beforeRegistry)
			if err != nil {
				t.Fatal(err)
			}
			siblingMetadataPath := filepath.Join(db.upperPath(f.sibling), dockerSessionMetadataFile)
			siblingMetadata, err := os.ReadFile(siblingMetadataPath)
			if err != nil {
				t.Fatal(err)
			}
			assertSiblings := func() {
				t.Helper()
				f.assertSiblings()
				after, err := os.ReadFile(siblingMetadataPath)
				if err != nil || string(after) != string(siblingMetadata) {
					t.Fatalf("sibling sidecar changed: %v", err)
				}
			}
			calls := 0
			authorize := func(context.Context) error {
				calls++
				if mode == "revoked" && calls > 1 {
					return errors.New("revoked")
				}
				return nil
			}
			err = db.ReconcileBotHomeSessions(t.Context(), b, authorize)
			owned := mode == "owned"
			success := owned || mode == "missing-container"
			if (err == nil) != success {
				t.Fatalf("reconcile %v", err)
			}
			if (success || mode == "revoked" || mode == "overlay-failure" || registryFailure) && calls < 2 {
				t.Fatalf("missing under-lock authorization callback: %d", calls)
			}
			data := f.calls()
			removed := strings.Contains(data, "rm -f -v "+f.physical+"\n")
			if removed != (owned || mode == "overlay-failure" || registryFailure) {
				t.Fatalf("unsafe/missing destruction: %s", data)
			}
			if strings.Contains(data, "volume rm -f") || strings.Contains(data, "rm -f -v "+containerName(id)) {
				t.Fatal("forced volume or name-based compute removal")
			}
			rec, err := reg.GetSession(id)
			if err != nil {
				t.Fatal(err)
			}
			if success {
				if rec != nil {
					t.Fatal("registry retained after success")
				}
				if _, err := os.Stat(db.upperPath(id)); !os.IsNotExist(err) {
					t.Fatalf("successful upper cleanup: %v", err)
				}
				if !strings.Contains(data, "volume rm "+overlayVolumeName(id)+"\n") {
					t.Fatal("target overlay retained after success")
				}
			}
			if !success && !registryFailure {
				if mode != "overlay-failure" && strings.Contains(data, "rm ") {
					t.Fatalf("denial destroyed resources: %s", data)
				}
				afterMetadata, err := os.ReadFile(metadataPath)
				if err != nil || string(afterMetadata) != string(beforeMetadata) {
					t.Fatalf("denial lost/changed sidecar: %v", err)
				}
				bytes, err := os.ReadFile(payload)
				if err != nil || string(bytes) != "owned data" {
					t.Fatalf("denial lost payload: %v", err)
				}
				afterRegistryJSON, err := json.Marshal(rec)
				if err != nil || string(afterRegistryJSON) != string(beforeRegistryJSON) {
					t.Fatalf("denial changed retry authority: %v", err)
				}
				if mode == "overlay-failure" {
					if rec == nil {
						t.Fatal("failure discarded retry authority")
					}
					if _, err := os.Stat(filepath.Join(root, "overlay-gone")); !os.IsNotExist(err) {
						t.Fatalf("overlay failure lost overlay: %v", err)
					}
				}
			}
			if registryFailure {
				if _, err := os.Stat(payload); !os.IsNotExist(err) {
					t.Fatalf("private payload survived registry deletion attempt: %v", err)
				}
				if _, err := os.Stat(filepath.Join(root, "gone")); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(root, "overlay-gone")); err != nil {
					t.Fatal(err)
				}
				if (rec == nil) != (mode == "registry-committed-crash") {
					t.Fatal("registry interruption did not preserve its commit premise")
				}
				m, err := db.readSessionMetadata(id)
				if err != nil || m == nil || !m.CleanupPending {
					t.Fatalf("registry interruption discarded discoverable recovery evidence: %+v %v", m, err)
				}
				if _, err := db.recoverySpec(m, spec, true); err == nil {
					t.Fatal("cleanup receipt permitted session recreation")
				}
			}
			assertSiblings()
			if mode == "overlay-failure" || registryFailure {
				// Resume with a fresh durable store and backend, retaining the same
				// passive runtime and persistent absence/replacement markers.
				st, err := sandbox.NewLocalSessionStore(filepath.Join(root, "registry"))
				if err != nil {
					t.Fatal(err)
				}
				cfg := db.cfg
				cfg.Sessions = sandbox.NewSessionRegistryFromStore(st)
				restarted := &DockerBackend{cfg: cfg}
				restarted.SetFileService(client, c.StorageInstanceID, c.Audience, c.Docker.Volume, key)
				if mode == "overlay-failure" {
					f.unmark("overlay-failure")
				}
				if mode == "registry-committed-crash" {
					// An unregistered receipt must not authorize a replacement
					// container or overlay under the original logical name.
					for _, replacement := range []string{"container", "overlay"} {
						marker := "overlay-replacement"
						if replacement == "container" {
							sharedCleanupJSON(t, filepath.Join(root, "replacement.json"), f.record(id, strings.Repeat("f", 64), f.public, b))
							marker = "replacement"
						}
						f.mark(marker)
						before := f.calls()
						if err := restarted.ReconcileBotHomeSessions(t.Context(), b, authorize); err == nil {
							t.Fatalf("accepted replacement %s", replacement)
						}
						after := f.calls()
						if strings.Contains(after[len(before):], "rm ") {
							t.Fatalf("removed replacement %s", replacement)
						}
						assertSiblings()
						f.unmark(marker)
					}
				}
				if err := restarted.ReconcileBotHomeSessions(t.Context(), b, authorize); err != nil {
					t.Fatalf("restart retry: %v", err)
				}
				if rec, err := cfg.Sessions.GetSession(id); err != nil || rec != nil {
					t.Fatalf("restart registry: %+v %v", rec, err)
				}
				if _, err := os.Stat(db.upperPath(id)); !os.IsNotExist(err) {
					t.Fatalf("restart upper cleanup: %v", err)
				}
				assertSiblings()
			}
			if success {
				before := f.calls()
				if err := db.ReconcileBotHomeSessions(t.Context(), b, authorize); err != nil {
					t.Fatalf("idempotent retry: %v", err)
				}
				if strings.Contains(f.calls()[len(before):], "rm ") {
					t.Fatal("idempotent retry repeated destruction")
				}
				assertSiblings()
			}
		})
	}
}
