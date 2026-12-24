package docker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func dockerRunTokenFixture() sandbox.ComputeRunToken {
	return sandbox.ComputeRunToken{Owner: sandbox.ComputeOwner{Kind: sandbox.ComputeOwnerChat, OrgID: "org-a", Scope: store.FileResourceUser, OwnerID: "user-a", ResourceID: uuid.NewString()}, Recipe: sandbox.RecipeDigest(strings.Repeat("a", 64)), Incarnation: sandbox.ComputeIncarnation(uuid.New()), Epoch: 1, RunID: uuid.New()}
}
func managedDockerFixture(t *testing.T) (*DockerBackend, *dockerComputeRun, string) {
	t.Helper()
	db := &DockerBackend{}
	token := dockerRunTokenFixture()
	scope, err := sandbox.NewComputeRunScope(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	r := &dockerComputeRun{token: token, physicalID: strings.Repeat("b", 64), boot: uuid.New(), scope: scope, admitted: true, env: map[string]string{"SECRET": "run-only"}}
	id := uuid.NewString()
	dockerComputeRuns.Store(sessionEnvKey{db, id}, r)
	t.Cleanup(func() { dockerComputeRuns.Delete(sessionEnvKey{db, id}) })
	return db, r, id
}
func TestComputeRunManagedEnvironmentBaseline(t *testing.T) {
	t.Setenv("AMBIENT_PARENT_SECRET", "must-not-inherit")
	for _, tc := range []struct {
		name                string
		sessionEnv, execEnv map[string]string
		wantPath            string
		unsafe              bool
	}{
		{name: "baseline", wantPath: "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"},
		{name: "session-secret", sessionEnv: map[string]string{"API_KEY": "durable"}, wantPath: "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", unsafe: true},
		{name: "exec-secret", execEnv: map[string]string{"API_KEY": "durable"}, wantPath: "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", unsafe: true},
		{name: "intentional-path", sessionEnv: map[string]string{"PATH": "/opt/tools/bin"}, execEnv: map[string]string{"PATH": "/usr/bin:/bin"}, wantPath: "/usr/bin:/bin", unsafe: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, r, id := managedDockerFixture(t)
			r.env = tc.sessionEnv
			r.unrevocableEnv = len(tc.sessionEnv) > 0
			ctx, err := db.ComputeRunContext(context.Background(), id, r.token)
			if err != nil {
				t.Fatal(err)
			}
			_, finish, _, args, err := db.beginComputeExec(ctx, id, []string{"/usr/local/bin/astonish", "node"}, "/root", tc.execEnv, false)
			if err != nil {
				t.Fatal(err)
			}
			finish()
			env := map[string]string{}
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "--env" {
					key, value, _ := strings.Cut(args[i+1], "=")
					if _, exists := env[key]; exists {
						t.Fatalf("duplicate environment %s", key)
					}
					env[key] = value
				}
			}
			if env["PATH"] != tc.wantPath || env["HOME"] != "/root" {
				t.Fatalf("missing workload baseline: %v", env)
			}
			if _, exists := env["AMBIENT_PARENT_SECRET"]; exists {
				t.Fatal("inherited parent secret")
			}
			if r.unrevocableEnv != tc.unsafe {
				t.Fatalf("baseline classified as authority: %v", r.unrevocableEnv)
			}
			dockerReceiptRuntime(t, db, r, dockerCompleteReceipt(r))
			err = db.TerminateComputeRun(context.Background(), id, r.token)
			if (err != nil) != tc.unsafe {
				t.Fatalf("revocation unsafe=%v: %v", tc.unsafe, err)
			}
			if !tc.unsafe {
				if err := db.VerifyComputeRunRevoked(context.Background(), id, r.token); err != nil {
					t.Fatal(err)
				}
			} else if err := db.VerifyComputeRunRevoked(context.Background(), id, r.token); err == nil {
				t.Fatal("caller environment retained warm")
			}
		})
	}
}

func TestComputeRunSupervisorCommandExactAuthority(t *testing.T) {
	token := dockerRunTokenFixture()
	boot := uuid.New()
	command := []string{"/bin/sh", "-c", "printf '%s' '$literal'"}
	args := supervisorCommand(sandbox.RunSupervisorLaunch, token, boot, command, "/workspace", map[string]string{"Z": "a b", "A": "literal"})
	raw, _ := json.Marshal(token)
	expected := []string{supervisorBinary, "run-supervisor", "launch", "--socket", supervisorSocket, "--boot-id", boot.String(), "--token-json", string(raw), "--workdir", "/workspace", "--env", "A=literal", "--env", "HOME=/root", "--env", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "--env", "Z=a b", "--"}
	expected = append(expected, command...)
	if !reflect.DeepEqual(args, expected) {
		t.Fatalf("wrapper mismatch: %#v", args)
	}
}
func TestComputeRunStaleCleanupNeverDispatches(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	stale := r.token
	stale.Epoch++
	for _, call := range []func(context.Context, string, sandbox.ComputeRunToken) error{db.TerminateComputeRun, db.DestroyComputeRun, db.StopComputeRun, db.VerifyComputeRunRevoked} {
		if err := call(context.Background(), id, stale); err == nil || !strings.Contains(err.Error(), "stale") {
			t.Fatalf("stale callback: %v", err)
		}
	}
	if !r.admitted {
		t.Fatal("stale callback sealed successor")
	}
}
func TestComputeRunLaunchStripsLegacyShellWrapper(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	ctx, err := db.ComputeRunContext(context.Background(), id, r.token)
	if err != nil {
		t.Fatal(err)
	}
	// Regression: browser launch/CDP tunnel commands are built for the legacy
	// outer wrapper. Inside the supervisor rootfs that wrapper fell back to an
	// interactive "bash -l", discarding the command and hanging until timeout.
	_, finish, _, command, err := db.beginComputeExec(ctx, id, []string{astonishShell, "sh", "-c", "echo DONE"}, "", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	sep := -1
	for i, a := range command {
		if a == "--" {
			sep = i
			break
		}
	}
	if sep < 0 || !reflect.DeepEqual(command[sep+1:], []string{"/bin/sh", "-c", "echo DONE"}) {
		t.Fatalf("managed launch kept legacy wrapper: %#v", command)
	}
}

func TestComputeRunLaunchSnapshotAndSeal(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	ctx, err := db.ComputeRunContext(context.Background(), id, r.token)
	if err != nil {
		t.Fatal(err)
	}
	_, finish, physical, command, err := db.beginComputeExec(ctx, id, []string{"/bin/echo", "ok"}, "/tmp", map[string]string{"SECRET": "override"}, false)
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	if physical != r.physicalID || command[0] != supervisorBinary || !strings.Contains(strings.Join(command, " "), "SECRET=override") {
		t.Fatal(command)
	}
	if err := r.scope.Seal(r.token); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := db.beginComputeExec(ctx, id, nil, "", nil, true); err == nil {
		t.Fatal("unsafe PTY admitted")
	}
}
func TestComputeRunStaleDispatchTokenRejected(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	ctx, err := db.ComputeRunContext(context.Background(), id, r.token)
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.token.Epoch++
	r.mu.Unlock()
	for _, old := range []context.Context{ctx, context.Background()} {
		if _, _, _, _, err := db.beginComputeExec(old, id, []string{"/bin/true"}, "", nil, false); err == nil {
			t.Fatal("stale/absent dispatch token admitted")
		}
	}
}

func TestComputeRunLaunchEnvHook(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	args := db.dockerRunArgs(sandbox.SessionSpec{SessionID: id}, containerName(id), "@base", t.TempDir())
	want := "--env=" + supervisorIncarnationEnv + "=" + uuid.UUID(r.token.Incarnation).String()
	found := false
	for _, arg := range args {
		if arg == want {
			found = true
		}
		if strings.Contains(arg, "SECRET=") {
			t.Fatal("credentials in outer container env")
		}
	}
	if !found {
		t.Fatal("trusted incarnation absent", args)
	}
}
func TestComputeRunDestroyUsesExactIDAndRetainsFiles(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace")
	runtime := filepath.Join(dir, "runtime")
	script := "#!/bin/sh\nprintf '%s ' \"$@\" >> '" + trace + "'\nprintf '\\n' >> '" + trace + "'\nif [ \"$1\" = inspect ]; then echo 'Error: No such object' >&2; exit 1; fi\nexit 0\n"
	if err := os.WriteFile(runtime, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	db.cfg.ContainerRuntimePath = runtime
	if err := db.DestroyComputeRun(context.Background(), id, r.token); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	expected := "container rm --force " + r.physicalID + " \ninspect --format {{.Id}} " + r.physicalID + " \n"
	if string(raw) != expected {
		t.Fatalf("unsafe destruction commands: %q", raw)
	}
	if !r.destroyed || r.admitted || r.env != nil {
		t.Fatal("destroyed authority retained")
	}
	if _, _, _, _, err := db.beginComputeExec(context.Background(), id, nil, "", nil, false); err == nil {
		t.Fatal("destroyed run fell back to legacy")
	}
}

func TestComputeRunDestroyedTombstoneAdmitsFreshIncarnation(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	r.destroyed, r.admitted = true, false
	runtime := filepath.Join(t.TempDir(), "runtime")
	// Every inspect reports absence; creation is then attempted and fails, which
	// proves the tombstone check passed without reaching real Docker.
	if err := os.WriteFile(runtime, []byte("#!/bin/sh\necho 'Error: No such object' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	db.cfg.ContainerRuntimePath = runtime
	fresh := r.token
	fresh.Incarnation = sandbox.ComputeIncarnation(uuid.New())
	fresh.Epoch = 1 // destruction ended the durable epoch chain
	fresh.Recipe = sandbox.RecipeDigest(strings.Repeat("c", 64))
	spec := sandbox.SessionSpec{SessionID: id}
	if err := db.AcquireComputeRun(context.Background(), id, spec, fresh, nil); err != nil && strings.Contains(err.Error(), "requires exact predecessor") {
		t.Fatal("destroyed tombstone blocked fresh incarnation", err)
	}
	for name, mutate := range map[string]func(*sandbox.ComputeRunToken){
		"same-incarnation": func(tk *sandbox.ComputeRunToken) { tk.Incarnation = r.token.Incarnation },
		"foreign-owner":    func(tk *sandbox.ComputeRunToken) { tk.Owner.OwnerID = "user-b" },
	} {
		t.Run(name, func(t *testing.T) {
			dockerComputeRuns.Store(sessionEnvKey{db, id}, r) // exact destroyed tombstone
			bad := fresh
			bad.Incarnation = sandbox.ComputeIncarnation(uuid.New())
			mutate(&bad)
			if err := db.AcquireComputeRun(context.Background(), id, spec, bad, nil); err == nil || !strings.Contains(err.Error(), "requires exact predecessor") {
				t.Fatal("unsafe replacement admitted", err)
			}
		})
	}
	live, lr, lid := managedDockerFixture(t)
	other := lr.token
	other.Incarnation = sandbox.ComputeIncarnation(uuid.New())
	if err := live.AcquireComputeRun(context.Background(), lid, sandbox.SessionSpec{SessionID: lid}, other, nil); err == nil || !strings.Contains(err.Error(), "requires exact predecessor") {
		t.Fatal("live incarnation replaced", err)
	}
}

func TestComputeRunSubmissionAbsenceObservesOnly(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		absent       bool
	}{
		{name: "absent", script: "if [ \"$1\" = inspect ]; then echo 'Error: No such object' >&2; exit 1; fi\nexit 0\n", absent: true},
		{name: "canonical-present", script: "if [ \"$1\" = inspect ]; then echo abc; exit 0; fi\nexit 0\n"},
		{name: "labelled-present", script: "if [ \"$1\" = inspect ]; then echo 'Error: No such object' >&2; exit 1; fi\nif [ \"$1\" = ps ]; then echo deadbeef; fi\nexit 0\n"},
		{name: "unobservable", script: "echo 'Cannot connect to the Docker daemon' >&2\nexit 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			trace := filepath.Join(dir, "trace")
			runtime := filepath.Join(dir, "runtime")
			if err := os.WriteFile(runtime, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+trace+"'\n"+tc.script), 0700); err != nil {
				t.Fatal(err)
			}
			db := &DockerBackend{}
			db.cfg.ContainerRuntimePath = runtime
			id := uuid.NewString()
			q := store.BotExecutorReservation{BotID: uuid.New(), RunID: uuid.New(), Fence: 5, WorkerID: "w", Generation: uuid.New(), CanonicalSessionID: id}
			intent := store.BotExecutorSubmissionIntent{BotID: q.BotID, Backend: "docker", DeploymentLocator: db.executorDeployment(), ResourceName: containerName(id), Incarnation: uuid.New()}
			err := db.VerifyBotComputeSubmissionAbsent(context.Background(), q, intent)
			if (err == nil) != tc.absent {
				t.Fatalf("absent=%v err=%v", tc.absent, err)
			}
			raw, _ := os.ReadFile(trace)
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				if line != "" && !strings.HasPrefix(line, "inspect ") && !strings.HasPrefix(line, "ps ") {
					t.Fatalf("verifier mutated compute: %q", line)
				}
			}
			foreign := intent
			foreign.ResourceName = "astonish-session-other"
			if db.VerifyBotComputeSubmissionAbsent(context.Background(), q, foreign) == nil {
				t.Fatal("foreign intent accepted")
			}
		})
	}
}

func TestComputeRunWarmReleaseFailsClosedWithoutRevocation(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	runtime := filepath.Join(t.TempDir(), "runtime")
	if err := os.WriteFile(runtime, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	db.cfg.ContainerRuntimePath = runtime
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := db.TerminateComputeRun(ctx, id, r.token)
	if err == nil {
		t.Fatalf("unsafe warm proof: %v", err)
	}
	if r.admitted || r.terminated {
		t.Fatal("untrusted release retained warm authority")
	}
	if err := db.StopComputeRun(ctx, id, r.token); err == nil {
		t.Fatal("unsafe stop accepted")
	}
}

func dockerReceiptRuntime(t *testing.T, db *DockerBackend, r *dockerComputeRun, frame sandbox.RunSupervisorFrame) {
	t.Helper()
	raw, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "runtime")
	script := "#!/bin/sh\nif [ \"$1\" = inspect ]; then printf '%s' '" + r.physicalID + "'; exit 0; fi\nprintf '%s' '" + string(raw) + "'\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	db.cfg.ContainerRuntimePath = path
}
func dockerCompleteReceipt(r *dockerComputeRun) sandbox.RunSupervisorFrame {
	return sandbox.RunSupervisorFrame{Type: sandbox.RunSupervisorFrameOK, BootID: r.boot, Receipt: &sandbox.RunSupervisorRevocationReceipt{BootID: r.boot, Token: r.token, ProcessesJoined: true, EphemeralGrantRemoved: true, ScopedAuthoritiesRevoked: true}}
}
func TestComputeRunVerifiedNarrowRevocation(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	r.env = nil // explicitly no bearer credentials or scoped grants admitted
	dockerReceiptRuntime(t, db, r, dockerCompleteReceipt(r))
	if err := db.TerminateComputeRun(context.Background(), id, r.token); err != nil {
		t.Fatal(err)
	}
	if err := db.VerifyComputeRunRevoked(context.Background(), id, r.token); err != nil {
		t.Fatal(err)
	}
	if !r.terminated || r.admitted || r.env != nil || db.computeRun(id) != r {
		t.Fatal("release did not retain fenced tombstone")
	}
	// Cached proof can never certify a successor epoch or changed supervisor boot.
	r.token.Epoch++
	if err := db.VerifyComputeRunRevoked(context.Background(), id, r.token); err == nil {
		t.Fatal("old receipt certified successor")
	}
}
func TestComputeRunRejectsIncompleteStaleAndRawCredentialProof(t *testing.T) {
	for _, name := range []string{"missing", "epoch", "boot", "frame-boot", "process", "grant", "authority", "raw-env", "cached-env", "previous-env"} {
		t.Run(name, func(t *testing.T) {
			db, r, id := managedDockerFixture(t)
			r.env = nil
			frame := dockerCompleteReceipt(r)
			switch name {
			case "missing":
				frame.Receipt = nil
			case "epoch":
				frame.Receipt.Token.Epoch++
			case "boot":
				frame.Receipt.BootID = uuid.New()
			case "frame-boot":
				frame.BootID = uuid.New()
			case "process":
				frame.Receipt.ProcessesJoined = false
			case "grant":
				frame.Receipt.EphemeralGrantRemoved = false
			case "authority":
				frame.Receipt.ScopedAuthoritiesRevoked = false
			case "raw-env":
				r.env = map[string]string{"API_KEY": "durable"}
			case "cached-env":
				sessionLaunchEnvs.Store(sessionEnvKey{db, id}, map[string]string{"TOKEN": "durable"})
			case "previous-env":
				r.unrevocableEnv = true
			}
			dockerReceiptRuntime(t, db, r, frame)
			if err := db.TerminateComputeRun(context.Background(), id, r.token); err == nil {
				t.Fatal("unsafe warm receipt accepted")
			}
			if err := db.VerifyComputeRunRevoked(context.Background(), id, r.token); err == nil {
				t.Fatal("unsafe proof accepted")
			}
			if r.terminated || r.admitted || r.env != nil {
				t.Fatal("authority retained")
			}
			if _, ok := sessionLaunchEnvs.Load(sessionEnvKey{db, id}); ok {
				t.Fatal("host credentials retained")
			}
		})
	}
}

func TestComputeRunRejectsReceiptAfterLiveSupervisorRestart(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	r.env = nil
	dockerReceiptRuntime(t, db, r, dockerCompleteReceipt(r))
	if err := db.TerminateComputeRun(context.Background(), id, r.token); err != nil {
		t.Fatal(err)
	}
	restarted := dockerCompleteReceipt(r)
	restarted.BootID = uuid.New()
	dockerReceiptRuntime(t, db, r, restarted)
	if err := db.VerifyComputeRunRevoked(context.Background(), id, r.token); err == nil {
		t.Fatal("receipt survived unexpected live supervisor restart")
	}
}

func TestComputeRunHandoffRequiresBackendOwnedReceipt(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	r.terminated, r.admitted = true, false
	previous := r.token
	next := previous
	next.Epoch++
	next.RunID = uuid.New()
	if err := db.AcquireComputeRun(context.Background(), id, sandbox.SessionSpec{SessionID: id}, next, &previous); err == nil || !strings.Contains(err.Error(), "stale compute handoff") {
		t.Fatalf("unverified handoff: %v", err)
	}
}

func TestComputeRunManagedRuntimeTmpfsOnly(t *testing.T) {
	db, _, id := managedDockerFixture(t)
	for _, tc := range []struct {
		id      string
		managed bool
	}{{id, true}, {uuid.NewString(), false}} {
		args := db.dockerRunArgs(sandbox.SessionSpec{SessionID: tc.id}, containerName(tc.id), "@base", t.TempDir())
		found := false
		for _, arg := range args {
			if arg == "--tmpfs=/run:rw,nosuid,nodev,noexec,mode=0755" {
				found = true
			}
		}
		if found != tc.managed {
			t.Fatalf("private ephemeral runtime managed=%v: %v", tc.managed, args)
		}
	}
}

func TestComputeRunFailedResumeInstallsExactCleanupIntent(t *testing.T) {
	for _, stage := range []string{"physical", "start", "readiness", "open", "warm-restart"} {
		t.Run(stage, func(t *testing.T) {
			db, r, id := managedDockerFixture(t)
			r.env = nil
			r.terminated, r.admitted, r.stopped = true, false, stage != "warm-restart"
			r.receipt = dockerCompleteReceipt(r).Receipt
			previous := r.token
			next := previous
			next.Epoch++
			next.RunID = uuid.New()
			dir := t.TempDir()
			trace := filepath.Join(dir, "trace")
			removed := filepath.Join(dir, "removed")
			boot := uuid.New()
			runtime := filepath.Join(dir, "runtime")
			script := "#!/bin/sh\nprintf '%s ' \"$@\" >> '" + trace + "'; printf '\\n' >> '" + trace + "'\n" +
				"if [ \"$1\" = container ] && [ \"$2\" = rm ]; then touch '" + removed + "'; exit 0; fi\n" +
				"if [ \"$1\" = inspect ]; then if [ -f '" + removed + "' ]; then echo 'Error: No such object' >&2; exit 1; fi; "
			if stage == "physical" {
				script += "echo broken >&2; exit 1; "
			} else {
				script += "printf '%s' '" + r.physicalID + "'; exit 0; "
			}
			script += "fi\n"
			if stage == "start" {
				script += "if [ \"$1\" = container ] && [ \"$2\" = start ]; then exit 1; fi\n"
			}
			if stage == "readiness" {
				script += "if [ \"$1\" = exec ]; then exit 1; fi\n"
			} else {
				script += "if [ \"$1\" = exec ]; then case \"$*\" in *' open '*) exit 1;; esac; printf '%s' '{\"boot_id\":\"" + boot.String() + "\"}'; fi\n"
			}
			if err := os.WriteFile(runtime, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			db.cfg.ContainerRuntimePath = runtime
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			if err := db.AcquireComputeRun(ctx, id, sandbox.SessionSpec{SessionID: id}, next, &previous); err == nil {
				t.Fatal("failed admission accepted")
			}
			if r.token != next || r.admitted || r.receipt != nil {
				t.Fatal("failed intent retained predecessor authority")
			}
			if err := db.DestroyComputeRun(context.Background(), id, previous); err == nil {
				t.Fatal("predecessor destroyed successor intent")
			}
			if err := db.DestroyComputeRun(context.Background(), id, next); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(raw), "container rm --force "+r.physicalID) != 1 || !r.destroyed {
				t.Fatalf("exact teardown missing: %s", raw)
			}
		})
	}
}

func TestComputeRunStopRequiresExactStoppedObservation(t *testing.T) {
	for _, observed := range []string{"false", "true", "unknown"} {
		t.Run(observed, func(t *testing.T) {
			db, r, id := managedDockerFixture(t)
			r.env = nil
			r.terminated, r.admitted = true, false
			r.receipt = dockerCompleteReceipt(r).Receipt
			path := filepath.Join(t.TempDir(), "runtime")
			script := "#!/bin/sh\nif [ \"$1\" = inspect ]; then if [ \"$3\" = '{{.State.Running}}' ]; then echo '" + observed + "'; else echo '" + r.physicalID + "'; fi; fi\n"
			if err := os.WriteFile(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			db.cfg.ContainerRuntimePath = path
			err := db.StopComputeRun(context.Background(), id, r.token)
			if (err == nil) != (observed == "false") || r.stopped != (observed == "false") {
				t.Fatalf("stopped authority %q: %v stopped=%v", observed, err, r.stopped)
			}
		})
	}
}

// Regression (live session 6603fff0…): after a daemon restart the in-memory
// incarnation map is empty while the session's managed container from the
// previous daemon still exists. A stopped container must be retired by exact
// ID (never adopted) and a fresh incarnation launched, instead of failing
// every turn with "cannot adopt legacy compute". A running container may be
// driven by another daemon on the same host and must never be removed.
func TestComputeRunRetiresPriorDaemonContainerAfterRestart(t *testing.T) {
	for _, tc := range []struct {
		name, label, kind, status string
		retire                    bool
		wantErr                   string
	}{
		{"same-session-exited", "", "chat", "exited", true, ""},
		{"same-session-dead", "", "chat", "dead", true, ""},
		{"same-session-running", "", "chat", "running", false, "never adopted or stopped"},
		{"same-session-paused", "", "chat", "paused", false, "never adopted or stopped"},
		{"same-session-restarting", "", "chat", "restarting", false, "never adopted or stopped"},
		{"foreign-label", "other-session", "chat", "exited", false, "cannot adopt legacy compute"},
		{"bot-executor", "", "fleet", "exited", false, "cannot adopt legacy compute"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &DockerBackend{}
			id := uuid.NewString()
			label := tc.label
			if label == "" {
				label = id
			}
			physical := strings.Repeat("d", 64)
			dir := t.TempDir()
			trace, gone := filepath.Join(dir, "trace"), filepath.Join(dir, "gone")
			runtime := filepath.Join(dir, "runtime")
			// The settled-state probe always reports the container present (any
			// non-gone state); the retirement inspect reports labels and status.
			// After "container rm <physical>" every inspect reports absence;
			// creation then fails (no real Docker), proving retirement passed.
			script := "#!/bin/sh\nprintf '%s ' \"$@\" >> '" + trace + "'\nprintf '\\n' >> '" + trace + "'\n" +
				"if [ \"$1\" = container ] && [ \"$2\" = rm ]; then touch '" + gone + "'; exit 0; fi\n" +
				"if [ \"$1\" = inspect ]; then if [ -f '" + gone + "' ]; then echo 'Error: No such object' >&2; exit 1; fi\n" +
				"  case \"$3\" in *Labels*) echo '" + physical + " " + label + " " + tc.kind + " " + tc.status + "';; *State.Status*) echo exited;; *) echo '" + physical + "';; esac; exit 0; fi\n" +
				"echo 'unsupported' >&2; exit 1\n"
			if err := os.WriteFile(runtime, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			db.cfg.ContainerRuntimePath = runtime
			t.Cleanup(func() { dockerComputeRuns.Delete(sessionEnvKey{db, id}) })
			err := db.AcquireComputeRun(context.Background(), id, sandbox.SessionSpec{SessionID: id}, dockerRunTokenFixture(), nil)
			raw, _ := os.ReadFile(trace)
			removed := strings.Contains(string(raw), "container rm ")
			if strings.Contains(string(raw), "--force") || strings.Contains(string(raw), "container stop") || strings.Contains(string(raw), " kill ") {
				t.Fatalf("prior container must never be force-removed, stopped or killed: %q", raw)
			}
			if tc.retire {
				if err != nil && strings.Contains(err.Error(), "cannot adopt legacy compute") {
					t.Fatalf("prior-daemon container blocked the session after restart: %v", err)
				}
				if !strings.Contains(string(raw), "container rm "+physical) {
					t.Fatalf("prior-daemon container not retired by exact ID: %q", raw)
				}
				return
			}
			if removed || err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("container must be kept: err=%v trace=%q", err, raw)
			}
			if got := errors.Is(err, sandbox.ErrPriorSessionContainerRunning); got != (tc.status == "running") {
				t.Fatalf("errors.Is(err, ErrPriorSessionContainerRunning) = %v, want %v (err=%v)", got, tc.status == "running", err)
			}
		})
	}
}
