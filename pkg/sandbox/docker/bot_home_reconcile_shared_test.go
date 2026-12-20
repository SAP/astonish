package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// This runtime is a passive, exact-argv fixture. It cannot invoke Docker or the
// file service; all inspect records and persistent state are test-owned files.
type sharedCleanupFixture struct {
	t                                                           *testing.T
	db                                                          *DockerBackend
	binding                                                     *sandbox.BotHomeBinding
	root, trace, id, physical, sibling, siblingPhysical, public string
	store                                                       store.SandboxSessionStore
	target, siblingRecord                                       map[string]any
}

func sharedCleanupWrite(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.WriteFile(p, b, 0600); err != nil {
		t.Fatal(err)
	}
}
func sharedCleanupJSON(t *testing.T, p string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	sharedCleanupWrite(t, p, b)
}
func newSharedCleanupFixture(t *testing.T) *sharedCleanupFixture {
	t.Helper()
	f := &sharedCleanupFixture{t: t, root: t.TempDir(), id: uuid.NewString(), physical: strings.Repeat("a", 64), sibling: uuid.NewString(), siblingPhysical: strings.Repeat("b", 64)}
	st, err := sandbox.NewLocalSessionStore(filepath.Join(f.root, "registry"))
	if err != nil {
		t.Fatal(err)
	}
	f.store = st
	f.db = &DockerBackend{cfg: Config{Sessions: sandbox.NewSessionRegistryFromStore(st), UppersDir: filepath.Join(f.root, "uppers"), LayersDir: filepath.Join(f.root, "layers")}}
	c, key := sharedHomeTestConfig()
	f.db.SetFileService(&sandbox.FileServiceClient{}, c.StorageInstanceID, c.Audience, c.Docker.Volume, key)
	generation := uuid.NewString()
	f.binding, err = f.db.botStorage.NewSessionBinding(sharedHomeTestScope(), sharedHomeTestSession, generation)
	if err != nil {
		t.Fatal(err)
	}
	// Independent hierarchy assertion, rather than deriving the oracle from the verifier.
	f.public = "v1/orgs/org/teams/" + f.binding.Scope.TeamID + "/sessions/" + sharedHomeTestSession + "/" + generation + "/public"
	siblingBinding, err := f.db.botStorage.NewSessionBinding(f.binding.Scope, uuid.NewString(), uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	siblingPublic, err := f.db.botStorage.PublicSubpath(siblingBinding)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		id string
		b  *sandbox.BotHomeBinding
	}{{f.id, f.binding}, {f.sibling, siblingBinding}} {
		spec := sandbox.SessionSpec{SessionID: item.id, UserID: item.b.Scope.UserID, OrgSlug: item.b.Scope.OrgID, TeamSlug: item.b.Scope.TeamID, BotHome: item.b, TemplateID: "base", LayerChain: []string{"base"}, Image: "image"}
		if err := f.db.writeSessionMetadata(newDockerSessionMetadata(spec)); err != nil {
			t.Fatal(err)
		}
		sharedCleanupWrite(t, filepath.Join(f.db.upperPath(item.id), "private-payload"), []byte("retained bytes"))
		if err := f.db.cfg.Sessions.PutSession(&store.SandboxSession{SessionID: item.id, CreatedBy: item.b.Scope.UserID, Backend: "docker", ContainerName: containerName(item.id)}); err != nil {
			t.Fatal(err)
		}
	}
	f.target = f.record(f.id, f.physical, f.public, f.binding)
	f.siblingRecord = f.record(f.sibling, f.siblingPhysical, siblingPublic, siblingBinding)
	f.saveRecords()
	sharedCleanupWrite(t, filepath.Join(f.root, "shared-files-sentinel"), []byte("public and private files unchanged"))
	f.trace = filepath.Join(f.root, "calls")
	sharedCleanupWrite(t, f.trace, nil)
	// Every accepted command includes its full flags and immutable reference.
	script := fmt.Sprintf(`set -eu
printf '%%s\n' "$*" >> '%[1]s/calls'
case "$*" in
 'ps -aq --no-trunc --filter=volume=home-files --filter=label=astonish.bot-home.scope=%[2]s')
   if [ ! -f '%[1]s/gone' ]; then echo '%[3]s'; fi
   if [ ! -f '%[1]s/exclude-sibling' ]; then echo '%[4]s'; fi
   if [ -f '%[1]s/late-target' ] && [ -f '%[1]s/gone' ]; then echo '%[3]s'; fi;;
 'inspect --format {{json .}} %[3]s') cat '%[1]s/target.json';;
 'inspect --format {{json .}} %[4]s') cat '%[1]s/sibling.json';;
 'inspect --format {{json .}} %[5]s')
   if [ -f '%[1]s/gone' ] && [ ! -f '%[1]s/replacement' ]; then
     if [ -f '%[1]s/replace-after-absence' ]; then
       count=0
       if [ -f '%[1]s/absent-inspects' ]; then count=$(cat '%[1]s/absent-inspects'); fi
       count=$((count + 1)); printf '%%s' "$count" > '%[1]s/absent-inspects'
       if [ "$count" -eq 3 ]; then touch '%[1]s/replacement'; fi
     fi
     echo 'No such object' >&2; exit 1
   fi
   if [ -f '%[1]s/replacement' ]; then cat '%[1]s/replacement.json'; else cat '%[1]s/target.json'; fi;;
 'inspect --format {{.Id}} %[3]s')
   if [ -f '%[1]s/absence-failure' ]; then echo '%[3]s'; exit 0; fi
   if [ -f '%[1]s/gone' ]; then echo 'No such object' >&2; exit 1; fi
   echo '%[3]s';;
 'rm -f -v %[3]s')
   if [ -f '%[1]s/rm-failure' ]; then echo 'remove failed' >&2; exit 1; fi
   touch '%[1]s/gone';;
 'volume rm %[6]s')
   if [ -f '%[1]s/overlay-failure' ]; then echo 'volume busy' >&2; exit 1; fi
   touch '%[1]s/overlay-gone';;
 'volume rm %[7]s') ;;
 'volume inspect %[6]s')
   if [ -f '%[1]s/overlay-replacement' ]; then echo '[]'; exit 0; fi
   if [ -f '%[1]s/overlay-gone' ]; then echo 'No such volume' >&2; exit 1; fi
   echo '[]';;
 *) echo "unexpected argv: $*" >&2; exit 97;;
esac
`, f.root, f.binding.Scope.Key(), f.physical, f.siblingPhysical, containerName(f.id), overlayVolumeName(f.id), dockerVolumeName(f.id))
	f.db.cfg.ContainerRuntimePath = writeDockerTestScript(t, f.trace, script)
	return f
}
func (f *sharedCleanupFixture) record(id, physical, public string, b *sandbox.BotHomeBinding) map[string]any {
	mounts := []any{
		map[string]any{"Type": "volume", "Name": "home-files", "Source": "/engine/home-files", "Destination": botHomeMount, "RW": true},
		map[string]any{"Type": "volume", "Name": overlayVolumeName(id), "Source": "/engine/overlay", "Destination": mountOverlay, "RW": true},
		map[string]any{"Type": "bind", "Source": f.db.upperPath(id), "Destination": mountUppers, "RW": true},
		map[string]any{"Type": "bind", "Source": f.db.cfg.LayersDir, "Destination": mountLayers, "RW": false},
	}
	requests := []any{
		map[string]any{"Type": "volume", "Source": "home-files", "Target": botHomeMount, "ReadOnly": false, "VolumeOptions": map[string]any{"Subpath": public}},
		map[string]any{"Type": "volume", "Source": overlayVolumeName(id), "Target": mountOverlay, "ReadOnly": false},
		map[string]any{"Type": "bind", "Source": f.db.upperPath(id), "Target": mountUppers, "ReadOnly": false},
		map[string]any{"Type": "bind", "Source": f.db.cfg.LayersDir, "Target": mountLayers, "ReadOnly": true},
	}
	return map[string]any{"ID": physical, "Name": "/" + containerName(id), "Config": map[string]any{"Labels": map[string]string{"astonish.session_id": id, botHomeScopeLabel: b.Scope.Key(), "astonish.org": b.Scope.OrgID, "astonish.team": b.Scope.TeamID}}, "Mounts": mounts, "HostConfig": map[string]any{"Mounts": requests}}
}
func (f *sharedCleanupFixture) saveRecords() {
	f.t.Helper()
	sharedCleanupJSON(f.t, filepath.Join(f.root, "target.json"), f.target)
	sharedCleanupJSON(f.t, filepath.Join(f.root, "sibling.json"), f.siblingRecord)
}
func (f *sharedCleanupFixture) mark(name string) {
	f.t.Helper()
	sharedCleanupWrite(f.t, filepath.Join(f.root, name), nil)
}
func (f *sharedCleanupFixture) unmark(name string) {
	f.t.Helper()
	if err := os.Remove(filepath.Join(f.root, name)); err != nil {
		f.t.Fatal(err)
	}
}
func (f *sharedCleanupFixture) calls() string {
	f.t.Helper()
	b, err := os.ReadFile(f.trace)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(b)
}
func (f *sharedCleanupFixture) assertRetained() {
	f.t.Helper()
	r, err := f.db.cfg.Sessions.GetSession(f.id)
	if err != nil || r == nil {
		f.t.Fatalf("target registry lost: %v", err)
	}
	for _, p := range []string{dockerSessionMetadataFile, "private-payload"} {
		if _, err := os.Stat(filepath.Join(f.db.upperPath(f.id), p)); err != nil {
			f.t.Fatal(err)
		}
	}
	if strings.Contains(f.calls(), "rm ") {
		f.t.Fatalf("denial destroyed resources: %s", f.calls())
	}
}
func (f *sharedCleanupFixture) assertSuccess() {
	f.t.Helper()
	r, err := f.db.cfg.Sessions.GetSession(f.id)
	if err != nil || r != nil {
		f.t.Fatalf("registry not removed: %+v %v", r, err)
	}
	if _, err := os.Stat(f.db.upperPath(f.id)); !os.IsNotExist(err) {
		f.t.Fatalf("upper not removed: %v", err)
	}
	calls := f.calls()
	if !strings.Contains(calls, "rm -f -v "+f.physical+"\n") || !strings.Contains(calls, "volume rm "+overlayVolumeName(f.id)+"\n") {
		f.t.Fatalf("exact target retirement missing: %s", calls)
	}
	f.assertSiblings()
}
func (f *sharedCleanupFixture) assertSiblings() {
	f.t.Helper()
	for _, p := range []string{dockerSessionMetadataFile, "private-payload"} {
		b, err := os.ReadFile(filepath.Join(f.db.upperPath(f.sibling), p))
		if err != nil || len(b) == 0 {
			f.t.Fatalf("sibling bytes lost: %v", err)
		}
		if p == "private-payload" && string(b) != "retained bytes" {
			f.t.Fatal("sibling payload changed")
		}
	}
	r, err := f.db.cfg.Sessions.GetSession(f.sibling)
	if err != nil || r == nil {
		f.t.Fatal("sibling registry lost")
	}
	b, err := os.ReadFile(filepath.Join(f.root, "shared-files-sentinel"))
	if err != nil || string(b) != "public and private files unchanged" {
		f.t.Fatal("shared files changed")
	}
	for _, bad := range []string{"rm -f -v " + f.siblingPhysical, "volume rm home-files", "create", "start", "exec", "helper"} {
		if strings.Contains(f.calls(), bad) {
			f.t.Fatalf("forbidden operation %q: %s", bad, f.calls())
		}
	}
}
func TestBotHomeReconcileCanonicalSharedBinding(t *testing.T) {
	f := newSharedCleanupFixture(t)
	before, err := os.ReadFile(filepath.Join(f.db.upperPath(f.sibling), dockerSessionMetadataFile))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	if err := f.db.ReconcileBotHomeSessions(t.Context(), f.binding, func(context.Context) error { calls++; return nil }); err != nil {
		t.Fatalf("canonical shared target must retire while sibling remains: %v", err)
	}
	if calls < 2 {
		t.Fatalf("missing under-lock reauthorization: %d", calls)
	}
	f.assertSuccess()
	after, err := os.ReadFile(filepath.Join(f.db.upperPath(f.sibling), dockerSessionMetadataFile))
	if err != nil || string(before) != string(after) {
		t.Fatal("sibling sidecar changed")
	}
	if err := f.db.ReconcileBotHomeSessions(t.Context(), f.binding, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("idempotent scoped cleanup: %v", err)
	}
}
func TestBotHomeReconcileSharedSiblingExclusion(t *testing.T) {
	for _, mode := range []string{"other-bot", "same-bot-resource", "same-resource-generation", "chat", "file-service", "invalid-sibling-registry", "late-target"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedCleanupFixture(t)
			if mode == "chat" || mode == "file-service" || mode == "other-bot" {
				// These realistic shared-volume records do not match the exact Bot
				// scope hint, so the fake ps excludes them, like Docker's AND filter.
				labels := f.siblingRecord["Config"].(map[string]any)["Labels"].(map[string]string)
				delete(labels, botHomeScopeLabel)
				if mode == "other-bot" {
					labels[botHomeScopeLabel] = "other-bot-scope"
				}
				if mode == "file-service" {
					f.siblingRecord["Name"] = "/home-service"
					f.siblingRecord["Mounts"] = []any{map[string]any{"Type": "volume", "Name": "home-files", "Destination": "/srv/files", "RW": true}}
					f.siblingRecord["HostConfig"] = map[string]any{"Mounts": []any{map[string]any{"Type": "volume", "Source": "home-files", "Target": "/srv/files"}}}
				}
				f.saveRecords()
				f.mark("exclude-sibling")
			}
			if mode == "same-resource-generation" {
				b, err := f.db.botStorage.NewSessionBinding(f.binding.Scope, sharedHomeTestSession, uuid.NewString())
				if err != nil {
					t.Fatal(err)
				}
				p, err := f.db.botStorage.PublicSubpath(b)
				if err != nil {
					t.Fatal(err)
				}
				f.siblingRecord = f.record(f.sibling, f.siblingPhysical, p, b)
				f.saveRecords()
			}
			if mode == "invalid-sibling-registry" {
				if err := f.db.cfg.Sessions.Remove(f.sibling); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "late-target" {
				f.mark("late-target")
			}
			err := f.db.ReconcileBotHomeSessions(t.Context(), f.binding, func(context.Context) error { return nil })
			if mode == "late-target" {
				if err == nil {
					t.Fatal("new target after removal accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode == "invalid-sibling-registry" {
				for _, forbidden := range []string{"rm -f -v " + f.siblingPhysical, "volume rm " + overlayVolumeName(f.sibling), "volume rm home-files"} {
					if strings.Contains(f.calls(), forbidden) {
						t.Fatalf("sibling/shared resource removed: %s", f.calls())
					}
				}
				if _, err := os.Stat(filepath.Join(f.db.upperPath(f.sibling), "private-payload")); err != nil {
					t.Fatal(err)
				}
			} else {
				f.assertSuccess()
			}
		})
	}
}
func TestBotHomeReconcileSharedMountDenials(t *testing.T) {
	for _, mode := range []string{"root", "alias", "private", "actual-disagreement", "request-disagreement", "missing-hostconfig", "missing-options", "missing-subpath", "readonly", "duplicate-request", "duplicate-actual", "generation", "unattested-target", "missing-sidecar", "missing-registry", "foreign-owner", "foreign-label", "foreign-name", "upper", "layers", "overlay", "sibling-root", "sibling-alias", "sibling-private", "sibling-actual-private", "sibling-ancestor", "sibling-descendant", "sibling-missing-proof"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedCleanupFixture(t)
			requests := f.target["HostConfig"].(map[string]any)["Mounts"].([]any)
			actual := f.target["Mounts"].([]any)
			p := requests[0].(map[string]any)
			switch mode {
			case "root":
				p["VolumeOptions"] = map[string]any{"Subpath": ""}
			case "alias":
				p["VolumeOptions"] = map[string]any{"Subpath": f.public + "/../public"}
			case "private":
				actual = append(actual, map[string]any{"Type": "volume", "Name": "home-files", "Destination": botPrivateMount, "RW": true})
				f.target["Mounts"] = actual
			case "actual-disagreement":
				actual[0].(map[string]any)["Name"] = "foreign"
			case "request-disagreement":
				p["Source"] = "foreign"
			case "missing-hostconfig":
				delete(f.target, "HostConfig")
			case "missing-options":
				delete(p, "VolumeOptions")
			case "missing-subpath":
				p["VolumeOptions"] = map[string]any{}
			case "readonly":
				p["ReadOnly"] = true
			case "duplicate-request":
				requests[1] = p
			case "duplicate-actual":
				actual[1] = actual[0]
			case "generation":
				p["VolumeOptions"] = map[string]any{"Subpath": strings.Replace(f.public, strings.Split(f.public, "/")[7], uuid.NewString(), 1)}
			case "unattested-target", "missing-sidecar":
				if err := os.Remove(filepath.Join(f.db.upperPath(f.id), dockerSessionMetadataFile)); err != nil {
					t.Fatal(err)
				}
			case "missing-registry":
				if err := f.db.cfg.Sessions.Remove(f.id); err != nil {
					t.Fatal(err)
				}
			case "foreign-owner":
				r, err := f.db.cfg.Sessions.GetSession(f.id)
				if err != nil {
					t.Fatal(err)
				}
				r.CreatedBy = "foreign"
				if err := f.db.cfg.Sessions.PutSession(r); err != nil {
					t.Fatal(err)
				}
			case "foreign-label":
				f.target["Config"].(map[string]any)["Labels"].(map[string]string)[botHomeScopeLabel] = "foreign"
			case "foreign-name":
				f.target["Name"] = "/foreign"
			case "upper":
				requests[2].(map[string]any)["Source"] = "/foreign"
			case "layers":
				actual[3].(map[string]any)["RW"] = true
			case "overlay":
				requests[1].(map[string]any)["VolumeOptions"] = map[string]any{"Subpath": "private"}
			case "sibling-root", "sibling-alias", "sibling-private", "sibling-actual-private", "sibling-ancestor", "sibling-descendant", "sibling-missing-proof":
				request := f.siblingRecord["HostConfig"].(map[string]any)["Mounts"].([]any)[0].(map[string]any)
				switch mode {
				case "sibling-root":
					request["VolumeOptions"] = map[string]any{"Subpath": ""}
				case "sibling-alias":
					request["VolumeOptions"] = map[string]any{"Subpath": "v1/orgs/../teams/" + f.binding.Scope.TeamID + "/sessions/" + uuid.NewString() + "/" + uuid.NewString() + "/public"}
				case "sibling-private":
					request["Target"] = botPrivateMount
				case "sibling-actual-private":
					f.siblingRecord["Mounts"].([]any)[0].(map[string]any)["Destination"] = botPrivateMount
				case "sibling-ancestor":
					request["VolumeOptions"] = map[string]any{"Subpath": strings.TrimSuffix(f.public, "/public")}
				case "sibling-descendant":
					request["VolumeOptions"] = map[string]any{"Subpath": f.public + "/nested"}
				case "sibling-missing-proof":
					delete(request, "VolumeOptions")
				}
			}
			f.saveRecords()
			if err := f.db.ReconcileBotHomeSessions(t.Context(), f.binding, func(context.Context) error { return nil }); err == nil {
				t.Fatal("unsafe target admitted")
			}
			if strings.Contains(f.calls(), "rm ") {
				t.Fatalf("denial mutated resources: %s", f.calls())
			}
			b, err := os.ReadFile(filepath.Join(f.db.upperPath(f.id), "private-payload"))
			if err != nil || string(b) != "retained bytes" {
				t.Fatal("denial lost bytes")
			}
			if mode != "missing-registry" {
				r, err := f.db.cfg.Sessions.GetSession(f.id)
				if err != nil || r == nil {
					t.Fatal("denial lost registry")
				}
			}
		})
	}
}
func (f *sharedCleanupFixture) managed() *dockerComputeRun {
	f.t.Helper()
	token := dockerRunTokenFixture()
	scope, err := sandbox.NewComputeRunScope(context.Background(), token)
	if err != nil {
		f.t.Fatal(err)
	}
	r := &dockerComputeRun{token: token, physicalID: f.physical, scope: scope, admitted: true, env: map[string]string{"SECRET": "one-run"}}
	dockerComputeRuns.Store(sessionEnvKey{f.db, f.id}, r)
	f.t.Cleanup(func() { dockerComputeRuns.Delete(sessionEnvKey{f.db, f.id}) })
	return r
}
func TestBotHomeReconcileSharedIdentityCAS(t *testing.T) {
	for _, mode := range []string{"physical", "epoch", "run-id", "incarnation", "pointer", "appearing", "disappearing", "managed-physical", "revoked", "sealed-joined-tombstone"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedCleanupFixture(t)
			var r *dockerComputeRun
			if mode != "appearing" {
				r = f.managed()
			}
			count := 0
			err := f.db.ReconcileBotHomeSessions(t.Context(), f.binding, func(context.Context) error {
				count++
				if count != 2 {
					return nil
				}
				switch mode {
				case "physical":
					replacement := f.record(f.id, strings.Repeat("c", 64), f.public, f.binding)
					sharedCleanupJSON(t, filepath.Join(f.root, "replacement.json"), replacement)
					f.mark("replacement")
				case "epoch", "run-id", "incarnation", "managed-physical":
					r.mu.Lock()
					switch mode {
					case "epoch":
						r.token.Epoch++
					case "run-id":
						r.token.RunID = uuid.New()
					case "incarnation":
						r.token.Incarnation = sandbox.ComputeIncarnation(uuid.New())
					case "managed-physical":
						r.physicalID = strings.Repeat("d", 64)
					}
					r.mu.Unlock()
				case "pointer":
					dockerComputeRuns.Store(sessionEnvKey{f.db, f.id}, &dockerComputeRun{token: r.token, physicalID: r.physicalID})
				case "appearing":
					r = f.managed()
				case "disappearing":
					dockerComputeRuns.Delete(sessionEnvKey{f.db, f.id})
				case "revoked":
					return fmt.Errorf("revoked")
				}
				return nil
			})
			if mode != "sealed-joined-tombstone" {
				if err == nil {
					t.Fatal("changed authority accepted")
				}
				f.assertRetained()
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			f.assertSuccess()
			r.mu.Lock()
			bad := r.admitted || !r.destroyed || r.terminated || r.env != nil || r.receipt != nil
			r.mu.Unlock()
			if bad || f.db.computeRun(f.id) != r {
				t.Fatal("permanent tombstone not retained")
			}
			if _, _, err := r.scope.BeginOperation(t.Context(), r.token); err != sandbox.ErrComputeScopeSealed {
				t.Fatalf("late operation admitted: %v", err)
			}
		})
	}
	// Direct discovery/preflight barrier proves changes before locks (not just
	// the later authorization callback) invalidate the frozen snapshot.
	for _, mode := range []string{"physical", "epoch", "pointer", "appearing"} {
		t.Run("preflight-"+mode, func(t *testing.T) {
			f := newSharedCleanupFixture(t)
			var r *dockerComputeRun
			if mode != "appearing" {
				r = f.managed()
			}
			candidates, err := f.db.discoverBotCleanupCandidates(t.Context(), f.binding, f.public)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "epoch":
				r.mu.Lock()
				r.token.Epoch++
				r.mu.Unlock()
			case "pointer":
				dockerComputeRuns.Store(sessionEnvKey{f.db, f.id}, &dockerComputeRun{token: r.token, physicalID: r.physicalID})
			case "appearing":
				f.managed()
			case "physical":
				f.target["ID"] = strings.Repeat("e", 64)
				f.saveRecords()
			}
			unlock, err := f.db.lockSession(t.Context(), f.id)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			if err := f.db.checkBotCleanupIdentity(t.Context(), f.binding, f.id, candidates[f.id]); err == nil {
				t.Fatal("preflight accepted changed snapshot")
			}
			f.assertRetained()
		})
	}
}

type sharedCleanupJoinScope struct {
	sandbox.ComputeRunScope
	fail      bool
	joined    bool
	afterJoin func()
}

func (s *sharedCleanupJoinScope) CancelAndJoin(ctx context.Context, token sandbox.ComputeRunToken) error {
	if s.fail {
		return fmt.Errorf("join failed")
	}
	if err := s.ComputeRunScope.CancelAndJoin(ctx, token); err != nil {
		return err
	}
	s.joined = true
	if s.afterJoin != nil {
		s.afterJoin()
	}
	return nil
}

func TestBotHomeReconcileSharedPostAbsenceFence(t *testing.T) {
	for _, mode := range []string{"join-successor", "absent-successor", "join-epoch", "join-run-id", "join-incarnation", "join-pointer", "join-physical"} {
		t.Run(mode, func(t *testing.T) {
			f := newSharedCleanupFixture(t)
			replacementID := strings.Repeat("c", 64)
			sharedCleanupJSON(t, filepath.Join(f.root, "replacement.json"), f.record(f.id, replacementID, f.public, f.binding))
			beforeMetadata, err := os.ReadFile(filepath.Join(f.db.upperPath(f.id), dockerSessionMetadataFile))
			if err != nil {
				t.Fatal(err)
			}
			beforeRegistry, err := f.db.cfg.Sessions.GetSession(f.id)
			if err != nil {
				t.Fatal(err)
			}
			var r *dockerComputeRun
			var scope *sharedCleanupJoinScope
			if mode == "absent-successor" {
				f.mark("gone")
				// Discovery, preflight, then recheck: the third absent response
				// publishes B only after returning the old absence observation.
				f.mark("replace-after-absence")
			} else {
				r = f.managed()
				scope = &sharedCleanupJoinScope{ComputeRunScope: r.scope, afterJoin: func() {
					if _, err := os.Stat(filepath.Join(f.root, "gone")); err != nil {
						t.Fatal("join ran before exact removal")
					}
					switch mode {
					case "join-successor":
						f.mark("replacement")
					case "join-pointer":
						dockerComputeRuns.Store(sessionEnvKey{f.db, f.id}, &dockerComputeRun{token: r.token, physicalID: r.physicalID})
					default:
						r.mu.Lock()
						switch mode {
						case "join-epoch":
							r.token.Epoch++
						case "join-run-id":
							r.token.RunID = uuid.New()
						case "join-incarnation":
							r.token.Incarnation = sandbox.ComputeIncarnation(uuid.New())
						case "join-physical":
							r.physicalID = replacementID
						}
						r.mu.Unlock()
					}
				}}
				r.scope = scope
			}
			err = f.db.ReconcileBotHomeSessions(t.Context(), f.binding, func(context.Context) error { return nil })
			calls := f.calls()
			if strings.Contains(calls, "volume rm ") {
				t.Errorf("post-absence/join change retired overlay: %s", calls)
			}
			if strings.Contains(calls, "rm -f -v "+replacementID) || strings.Contains(calls, "rm -f -v "+containerName(f.id)) {
				t.Error("successor/name removal submitted")
			}
			if mode == "absent-successor" && strings.Contains(calls, "rm -f -v ") {
				t.Error("absent route removed compute")
			}
			afterRegistry, registryErr := f.db.cfg.Sessions.GetSession(f.id)
			if registryErr != nil || afterRegistry == nil {
				t.Errorf("post-absence/join change lost registry: %v", registryErr)
			} else {
				before, _ := json.Marshal(beforeRegistry)
				after, _ := json.Marshal(afterRegistry)
				if string(before) != string(after) {
					t.Error("registry changed")
				}
			}
			afterMetadata, metadataErr := os.ReadFile(filepath.Join(f.db.upperPath(f.id), dockerSessionMetadataFile))
			if metadataErr != nil || string(beforeMetadata) != string(afterMetadata) {
				t.Errorf("post-absence/join change retired/changed sidecar: %v", metadataErr)
			}
			payload, payloadErr := os.ReadFile(filepath.Join(f.db.upperPath(f.id), "private-payload"))
			if payloadErr != nil || string(payload) != "retained bytes" {
				t.Errorf("post-absence/join change retired payload: %v", payloadErr)
			}
			if err == nil {
				t.Error("post-absence/join changed authority accepted")
			}
			if scope != nil && !scope.joined {
				t.Error("join injection not reached")
			}
			if strings.HasSuffix(mode, "successor") {
				if _, err := os.Stat(filepath.Join(f.root, "replacement")); err != nil {
					t.Error("successor injection not reached")
				}
			}
			f.assertSiblings()
		})
	}
}

func TestBotHomeReconcileSharedRetryAuthority(t *testing.T) {
	t.Run("missing-container", func(t *testing.T) {
		f := newSharedCleanupFixture(t)
		f.mark("gone")
		if err := f.db.ReconcileBotHomeSessions(t.Context(), f.binding, func(context.Context) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(f.calls(), "rm -f -v ") {
			t.Fatal("absence substituted a name/physical removal")
		}
		if !strings.Contains(f.calls(), "volume rm "+overlayVolumeName(f.id)+"\n") {
			t.Fatal("missing compute did not retire target overlay")
		}
		rec, err := f.db.cfg.Sessions.GetSession(f.id)
		if err != nil || rec != nil {
			t.Fatal("missing compute registry retained")
		}
		if _, err := os.Stat(f.db.upperPath(f.id)); !os.IsNotExist(err) {
			t.Fatal("missing compute upper retained")
		}
		f.assertSiblings()
	})
	for _, testMode := range []string{"overlay", "registry", "committed-crash", "rm", "absence", "join", "restart-overlay", "restart-registry"} {
		t.Run(testMode, func(t *testing.T) {
			mode := strings.TrimPrefix(testMode, "restart-")
			f := newSharedCleanupFixture(t)
			r := f.managed()
			scope := &sharedCleanupJoinScope{ComputeRunScope: r.scope}
			r.scope = scope
			switch mode {
			case "overlay":
				f.mark("overlay-failure")
			case "registry", "committed-crash":
				f.db.cfg.Sessions = sandbox.NewSessionRegistryFromStore(&botCleanupDeleteFailureStore{SandboxSessionStore: f.store, commit: mode == "committed-crash"})
			case "rm":
				f.mark("rm-failure")
			case "absence":
				f.mark("absence-failure")
			case "join":
				scope.fail = true
			}
			if err := f.db.ReconcileBotHomeSessions(t.Context(), f.binding, func(context.Context) error { return nil }); err == nil {
				t.Fatal("interruption not reported")
			}
			m, err := f.db.readSessionMetadata(f.id)
			if err != nil || m == nil {
				t.Fatal("retry attribution lost")
			}
			if mode == "registry" || mode == "committed-crash" {
				if !m.CleanupPending {
					t.Fatal("missing cleanup receipt")
				}
				if _, err := f.db.recoverySpec(m, sandbox.SessionSpec{BotHome: f.binding}, true); err == nil {
					t.Fatal("pending cleanup recreated compute")
				}
				if _, err := os.Stat(filepath.Join(f.db.upperPath(f.id), "private-payload")); !os.IsNotExist(err) {
					t.Fatal("payload not erased before registry")
				}
			}
			if mode == "rm" && strings.Contains(f.calls(), "volume rm ") {
				t.Fatal("overlay removed after failed compute removal")
			}
			if (mode == "absence" || mode == "join") && strings.Contains(f.calls(), "volume rm ") {
				t.Fatal("overlay removed before exact absence/host join")
			}
			if mode == "overlay" || mode == "rm" || mode == "absence" || mode == "join" {
				rec, err := f.db.cfg.Sessions.GetSession(f.id)
				if err != nil || rec == nil {
					t.Fatal("failure lost registry")
				}
				if _, err := os.Stat(filepath.Join(f.db.upperPath(f.id), "private-payload")); err != nil {
					t.Fatal("premature payload removal")
				}
			}
			r.mu.Lock()
			admitted := r.admitted
			destroyed := r.destroyed
			r.mu.Unlock()
			if admitted {
				t.Fatal("failed retirement reopened admission")
			}
			if (mode == "overlay" || mode == "join" || mode == "registry" || mode == "committed-crash") && !destroyed {
				t.Fatal("removed compute missing tombstone")
			}
			switch mode {
			case "overlay":
				f.unmark("overlay-failure")
			case "rm":
				f.unmark("rm-failure")
			case "absence":
				f.unmark("absence-failure")
			case "join":
				scope.fail = false
			}
			f.db.cfg.Sessions = sandbox.NewSessionRegistryFromStore(f.store)
			if mode == "committed-crash" || strings.HasPrefix(testMode, "restart-") {
				// Reconstructed backend has durable receipt authority, not recovered epoch.
				cfg := f.db.cfg
				st, err := sandbox.NewLocalSessionStore(filepath.Join(f.root, "registry"))
				if err != nil {
					t.Fatal(err)
				}
				cfg.Sessions = sandbox.NewSessionRegistryFromStore(st)
				restarted := &DockerBackend{cfg: cfg}
				c, key := sharedHomeTestConfig()
				restarted.SetFileService(&sandbox.FileServiceClient{}, c.StorageInstanceID, c.Audience, c.Docker.Volume, key)
				f.db = restarted
				if mode == "committed-crash" {
					for _, replacement := range []string{"replacement", "overlay-replacement"} {
						if replacement == "replacement" {
							sharedCleanupJSON(t, filepath.Join(f.root, "replacement.json"), f.record(f.id, strings.Repeat("f", 64), f.public, f.binding))
						}
						f.mark(replacement)
						before := f.calls()
						if err := f.db.ReconcileBotHomeSessions(t.Context(), f.binding, func(context.Context) error { return nil }); err == nil {
							t.Fatal("receipt adopted replacement")
						}
						if strings.Contains(strings.TrimPrefix(f.calls(), before), "rm ") {
							t.Fatal("receipt removed replacement")
						}
						f.unmark(replacement)
					}
				}
			}
			if err := f.db.ReconcileBotHomeSessions(t.Context(), f.binding, func(context.Context) error { return nil }); err != nil {
				t.Fatalf("retry: %v", err)
			}
			f.assertSuccess()
			if mode != "committed-crash" && !scope.joined {
				t.Fatal("host scope not joined")
			}
			if err := f.db.ReconcileBotHomeSessions(t.Context(), f.binding, func(context.Context) error { return nil }); err != nil {
				t.Fatal(err)
			}
		})
	}
}
