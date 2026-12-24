package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

const supervisorSocket = "/run/astonish-supervisor/control.sock"
const supervisorBinary = "/usr/local/bin/astonish-host"
const supervisorIncarnationEnv = "ASTONISH_RUN_SUPERVISOR_INCARNATION"

// Entries deliberately survive teardown as sealed tombstones: a delayed exec
// must never fall back to the legacy, uncontained wrapper.
var dockerComputeRuns sync.Map // sessionEnvKey -> *dockerComputeRun

type dockerComputeRun struct {
	mu         sync.Mutex
	token      sandbox.ComputeRunToken
	physicalID string
	boot       uuid.UUID
	scope      sandbox.ComputeRunScope
	env        map[string]string
	admitted   bool
	terminated bool
	destroyed  bool
	stopped    bool
	receipt    *sandbox.RunSupervisorRevocationReceipt
	// Unknown environment values may be durable external bearer credentials.
	// Local erasure is not revocation; without an authority owner these runs
	// must take exact destructive fallback, even with an empty cgroup.
	unrevocableEnv bool
}

func (db *DockerBackend) computeRun(id string) *dockerComputeRun {
	v, ok := dockerComputeRuns.Load(sessionEnvKey{db, id})
	if !ok {
		return nil
	}
	return v.(*dockerComputeRun)
}

// AcquireComputeRun is an optional backend capability. An existing legacy
// container is never adopted, even if its canonical name matches.
func (db *DockerBackend) AcquireComputeRun(ctx context.Context, id string, spec sandbox.SessionSpec, token sandbox.ComputeRunToken, previous *sandbox.ComputeRunToken) error {
	if err := token.Validate(); err != nil {
		return err
	}
	if id == "" || spec.SessionID != id {
		return errors.New("sandbox/docker: compute session mismatch")
	}
	for k := range spec.Env {
		if strings.HasPrefix(k, "ASTONISH_") {
			return fmt.Errorf("sandbox/docker: reserved managed environment %s", k)
		}
	}
	unlock, err := db.lockSession(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	r := db.computeRun(id)
	if previous == nil {
		if r != nil {
			r.mu.Lock()
			// An exactly destroyed tombstone admits only a fresh incarnation for
			// the same owner. Destruction ends the durable epoch chain, so a fresh
			// incarnation restarts at epoch 1 (and may carry a new recipe); stale
			// tokens remain rejected because they name the destroyed incarnation.
			// Physical absence is still re-observed below before creation.
			replace := r.destroyed && r.token.Incarnation != token.Incarnation && r.token.Owner == token.Owner
			r.mu.Unlock()
			if !replace {
				return errors.New("sandbox/docker: managed incarnation requires exact predecessor")
			}
		}
		state, err := db.settledContainerState(ctx, containerName(id))
		if err != nil {
			return err
		}
		if state != sandbox.SessionStateGone {
			if r != nil {
				return errors.New("sandbox/docker: cannot adopt legacy compute")
			}
			// No in-memory incarnation: the container was launched by a previous
			// daemon (restart) or before managed compute. It is never adopted.
			// Retire exactly that container when it is provably this session's
			// stopped Chat compute (never a running one), keeping the overlay
			// volume and shared files, then launch a fresh incarnation.
			if err := db.retirePriorSessionContainer(ctx, id); err != nil {
				return err
			}
		}
		r = &dockerComputeRun{token: token, env: cloneEnv(spec.Env), unrevocableEnv: len(spec.Env) > 0}
		dockerComputeRuns.Store(sessionEnvKey{db, id}, r)
		// Credentials are supplied only to contained launches, never PID 1 or the
		// outer CLI. The trusted incarnation is injected separately by dockerRunArgs.
		spec.Env = nil
		if _, err := db.createSessionLocked(ctx, spec); err != nil {
			return err
		}
		out, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{.Id}}", containerName(id))
		if err != nil {
			return err
		}
		physical := strings.TrimSpace(string(out))
		if len(physical) != 64 || strings.Trim(physical, "0123456789abcdef") != "" {
			return errors.New("sandbox/docker: invalid physical container identity")
		}
		if r.physicalID != "" && r.physicalID != physical {
			return errors.New("sandbox/docker: launch identity replaced; exact teardown required")
		}
		candidate := &dockerComputeRun{physicalID: physical}
		if err := db.verifyComputeIncarnation(ctx, candidate, token); err != nil {
			return err
		}
		r.physicalID = physical
	} else {
		if r == nil {
			return errors.New("sandbox/docker: missing exact predecessor identity")
		}
		r.mu.Lock()
		valid := r.token == *previous && r.terminated && !r.admitted && !r.destroyed && !r.unrevocableEnv && validDockerRevocationReceipt(r.receipt, *previous, r.boot) && token.Owner == previous.Owner && token.Recipe == previous.Recipe && token.Incarnation == previous.Incarnation && token.Epoch > previous.Epoch
		stopped, oldBoot := r.stopped, r.boot
		r.mu.Unlock()
		if !valid {
			return errors.New("sandbox/docker: stale compute handoff")
		}
		// Install the exact successor cleanup intent while lifecycle-serialized,
		// before inspect/start/open can fail or have unknown effects. It remains
		// unadmitted until Open succeeds. Predecessor callbacks cannot destroy it.
		scope, err := sandbox.NewComputeRunScope(context.Background(), token)
		if err != nil {
			return err
		}
		if err := scope.Seal(token); err != nil {
			return err
		}
		r.mu.Lock()
		r.token = token
		r.scope = scope
		r.env = cloneEnv(spec.Env)
		r.unrevocableEnv = len(spec.Env) > 0
		r.receipt = nil
		r.terminated = false
		r.stopped = false
		r.mu.Unlock()
		if err := db.verifyComputePhysical(ctx, r); err != nil {
			return err
		}
		if stopped {
			if _, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "container", "start", r.physicalID); err != nil {
				return err
			}
		}
		boot, err := db.waitComputeSupervisor(ctx, r.physicalID)
		if err != nil {
			return err
		}
		if stopped && boot == oldBoot {
			return errors.New("sandbox/docker: stopped resume retained stale supervisor boot")
		}
		if !stopped && boot != oldBoot {
			return errors.New("sandbox/docker: unexpected supervisor restart")
		}
		r.mu.Lock()
		r.boot = boot
		r.mu.Unlock()
	}
	if previous == nil {
		boot, err := db.waitComputeSupervisor(ctx, r.physicalID)
		if err != nil {
			return err
		}
		r.mu.Lock()
		r.boot = boot
		r.mu.Unlock()
	}
	if err := db.computeControl(ctx, r, sandbox.RunSupervisorOpen); err != nil {
		return err
	}
	scope, err := sandbox.NewComputeRunScope(context.Background(), token)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.scope = scope
	r.admitted = true
	r.mu.Unlock()
	return nil
}

func (db *DockerBackend) verifyComputeIncarnation(ctx context.Context, r *dockerComputeRun, token sandbox.ComputeRunToken) error {
	out, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{json .Config.Env}}", r.physicalID)
	if err != nil {
		return err
	}
	var env []string
	if err := json.Unmarshal(out, &env); err != nil {
		return err
	}
	want := supervisorIncarnationEnv + "=" + uuid.UUID(token.Incarnation).String()
	count := 0
	for _, entry := range env {
		if strings.HasPrefix(entry, supervisorIncarnationEnv+"=") {
			if entry != want {
				return errors.New("sandbox/docker: physical incarnation mismatch")
			}
			count++
		}
	}
	if count != 1 {
		return errors.New("sandbox/docker: physical incarnation absent or ambiguous")
	}
	return nil
}

func (db *DockerBackend) verifyComputePhysical(ctx context.Context, r *dockerComputeRun) error {
	if r.physicalID == "" {
		return errors.New("sandbox/docker: physical compute identity unavailable")
	}
	out, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{.Id}}", r.physicalID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(out)) != r.physicalID {
		return errors.New("sandbox/docker: physical identity mismatch")
	}
	return nil
}

func supervisorCommand(op string, token sandbox.ComputeRunToken, boot uuid.UUID, command []string, workdir string, env map[string]string) []string {
	raw, _ := json.Marshal(token)
	args := []string{supervisorBinary, "run-supervisor", op, "--socket", supervisorSocket, "--boot-id", boot.String(), "--token-json", string(raw)}
	if op == sandbox.RunSupervisorLaunch {
		if workdir == "" {
			workdir = "/"
		}
		args = append(args, "--workdir", workdir)
		// This fixed workload baseline is not inherited from the outer process and
		// is not a run grant. Keep it out of r.env and unrevocableEnv accounting.
		baseline := map[string]string{
			"PATH": "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
			"HOME": "/root",
		}
		for k, v := range env {
			baseline[k] = v // intentional caller overrides remain unrevocable authority
		}
		env = baseline
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			args = append(args, "--env", k+"="+env[k])
		}
		args = append(args, "--")
		args = append(args, command...)
	}
	return args
}
func (db *DockerBackend) computeControl(ctx context.Context, r *dockerComputeRun, op string) error {
	args := append([]string{"exec", r.physicalID}, supervisorCommand(op, r.token, r.boot, nil, "", nil)...)
	_, err := runDocker(ctx, db.cfg.ContainerRuntimePath, args...)
	return err
}
func (db *DockerBackend) waitComputeSupervisor(ctx context.Context, physical string) (uuid.UUID, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		// Read only the outer boot receipt, then confirm the live socket's boot.
		out, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "exec", physical, "/bin/cat", "/run/astonish-supervisor/ready.json")
		var receipt sandbox.RunSupervisorFrame
		if err == nil && json.Unmarshal(out, &receipt) == nil && receipt.BootID != uuid.Nil {
			out, err = runDocker(ctx, db.cfg.ContainerRuntimePath, "exec", physical, supervisorBinary, "run-supervisor", sandbox.RunSupervisorHello, "--socket", supervisorSocket)
			var hello sandbox.RunSupervisorFrame
			if err == nil && json.Unmarshal(out, &hello) == nil && hello.BootID == receipt.BootID {
				return hello.BootID, nil
			}
		}
		select {
		case <-ctx.Done():
			return uuid.Nil, fmt.Errorf("sandbox/docker: protected supervisor readiness: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

type dockerComputeTokenContextKey struct{}

// ComputeRunContext binds dispatch to the caller's admitted epoch. Composition
// must capture this context once per run; never refresh it from current state.
func (db *DockerBackend) ComputeRunContext(ctx context.Context, id string, token sandbox.ComputeRunToken) (context.Context, error) {
	if ctx == nil {
		return nil, errors.New("sandbox/docker: nil run context")
	}
	if _, err := db.exactCompute(id, token); err != nil {
		return nil, err
	}
	return context.WithValue(ctx, dockerComputeTokenContextKey{}, token), nil
}

// beginComputeExec snapshots authority and increments its operation count under
// the same lock that fences sealing. Nil means explicitly unbound legacy exec.
func (db *DockerBackend) beginComputeExec(ctx context.Context, id string, command []string, workdir string, env map[string]string, pty bool) (context.Context, func(), string, []string, error) {
	r := db.computeRun(id)
	if r == nil {
		return ctx, func() {}, "", nil, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	callerToken, ok := ctx.Value(dockerComputeTokenContextKey{}).(sandbox.ComputeRunToken)
	if !ok || callerToken != r.token {
		return nil, nil, "", nil, errors.New("sandbox/docker: missing or stale dispatch token")
	}
	if !r.admitted || r.scope == nil {
		return nil, nil, "", nil, errors.New("sandbox/docker: managed run is not admitted")
	}
	opctx, done, err := r.scope.BeginOperation(ctx, r.token)
	if err != nil {
		return nil, nil, "", nil, err
	}
	merged := cloneEnv(r.env)
	if merged == nil {
		merged = make(map[string]string)
	}
	for k, v := range env {
		merged[k] = v
	}
	if len(merged) > 0 {
		r.unrevocableEnv = true
	}
	if len(command) == 0 {
		command = []string{"/bin/sh"}
	}
	command = sandbox.ManagedOverlayCommand(command)
	args := supervisorCommand(sandbox.RunSupervisorLaunch, r.token, r.boot, command, workdir, merged)
	if pty {
		args = append(args[:3], append([]string{"--tty"}, args[3:]...)...)
	}
	return opctx, done, r.physicalID, args, nil
}

// retirePriorSessionContainer removes the canonically named container left by
// a previous daemon, by exact physical ID, only when its labels name this
// session's Chat compute AND it is no longer running. Its overlay volume
// (persisted upper layer) and the shared file volume are retained, so the
// fresh incarnation resumes the same filesystem.
//
// A missing in-memory incarnation does not prove the container's owner is
// gone: another Astonish process sharing this Docker host could be driving it.
// A running (or starting/paused/removing) container is therefore never
// removed; the turn fails with an explicit error until it stops. Removal is
// non-forced, so a container that starts between inspect and rm is refused by
// Docker rather than killed. Callers hold the session lock and have no
// in-memory incarnation for id.
func (db *DockerBackend) retirePriorSessionContainer(ctx context.Context, id string) error {
	out, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", `{{.Id}} {{index .Config.Labels "astonish.session_id"}} {{index .Config.Labels "astonish.type"}} {{.State.Status}}`, containerName(id))
	if err != nil {
		return fmt.Errorf("sandbox/docker: inspect prior session container: %w", err)
	}
	// Only ordinary Chat compute is retired: Bot executors carry durable
	// admission state and keep their exact reconciliation path.
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) != 4 || len(fields[0]) != 64 || strings.Trim(fields[0], "0123456789abcdef") != "" || fields[1] != id || fields[2] != string(sandbox.SessionTypeChat) {
		return errors.New("sandbox/docker: cannot adopt legacy compute")
	}
	physical, status := fields[0], fields[3]
	if status != "exited" && status != "dead" {
		msg := fmt.Sprintf("sandbox/docker: prior session container is %s and may belong to another daemon; it is never adopted or stopped (stop it to recover this session)", status)
		if status == "running" {
			return &priorSessionContainerRunningError{msg: msg}
		}
		return errors.New(msg)
	}
	if _, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "container", "rm", physical); err != nil && !isDockerNotFoundError(err) {
		return fmt.Errorf("sandbox/docker: retire prior session container: %w", err)
	}
	if _, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{.Id}}", physical); err == nil {
		return errors.New("sandbox/docker: prior session container still exists")
	} else if !isDockerNotFoundError(err) {
		return err
	}
	return nil
}

type priorSessionContainerRunningError struct {
	msg string
}

func (e *priorSessionContainerRunningError) Error() string { return e.msg }

func (e *priorSessionContainerRunningError) Is(target error) bool {
	return target == sandbox.ErrPriorSessionContainerRunning
}

func (db *DockerBackend) exactCompute(id string, token sandbox.ComputeRunToken) (*dockerComputeRun, error) {
	r := db.computeRun(id)
	if r == nil {
		return nil, errors.New("sandbox/docker: unknown compute incarnation")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.token != token {
		return nil, errors.New("sandbox/docker: stale compute token")
	}
	return r, nil
}
func (db *DockerBackend) TerminateComputeRun(ctx context.Context, id string, token sandbox.ComputeRunToken) error {
	unlock, err := db.lockSession(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	r, err := db.exactCompute(id, token)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.admitted = false
	if len(r.env) > 0 {
		r.unrevocableEnv = true
	}
	if cached, ok := sessionLaunchEnvs.Load(sessionEnvKey{db, id}); ok && len(cached.(map[string]string)) > 0 {
		r.unrevocableEnv = true
	}
	scope := r.scope
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.env = nil
		r.mu.Unlock()
		sessionLaunchEnvs.Delete(sessionEnvKey{db, id})
	}()
	if scope == nil {
		return errors.New("sandbox/docker: missing admitted scope")
	}
	if err := scope.Seal(token); err != nil {
		return err
	}
	if err := db.computeControl(ctx, r, sandbox.RunSupervisorSeal); err != nil {
		return err
	}
	if err := scope.CancelAndJoin(ctx, token); err != nil {
		return err
	}
	if err := db.verifyComputePhysical(ctx, r); err != nil {
		return err
	}
	args := append([]string{"exec", r.physicalID}, supervisorCommand(sandbox.RunSupervisorTerminate, token, r.boot, nil, "", nil)...)
	out, err := runDocker(ctx, db.cfg.ContainerRuntimePath, args...)
	if err != nil {
		return err
	}
	var frame sandbox.RunSupervisorFrame
	if err := json.Unmarshal(out, &frame); err != nil {
		return fmt.Errorf("sandbox/docker: revocation unproven: invalid terminate receipt: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// Ordinary Docker bridge connectivity is transport, not a per-run network
	// grant. This backend declares no scoped network/token grants to Open. The
	// supervisor attests those absent/revoked declarations; it cannot revoke raw
	// credentials supplied as environment values by their external issuer.
	unknown := r.unrevocableEnv || len(r.env) > 0
	if cached, ok := sessionLaunchEnvs.Load(sessionEnvKey{db, id}); ok && len(cached.(map[string]string)) > 0 {
		unknown = true
	}
	// Drop host copies even when external revocation cannot be proven.
	r.env = nil
	sessionLaunchEnvs.Delete(sessionEnvKey{db, id})
	if unknown || frame.Type != sandbox.RunSupervisorFrameOK || frame.BootID != r.boot || !validDockerRevocationReceipt(frame.Receipt, token, r.boot) {
		return errors.New("sandbox/docker: credential and network revocation unproven; exact destruction required")
	}
	receipt := *frame.Receipt
	r.receipt = &receipt
	r.terminated = true
	return nil
}
func (db *DockerBackend) DestroyComputeRun(ctx context.Context, id string, token sandbox.ComputeRunToken) error {
	unlock, err := db.lockSession(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	r, err := db.exactCompute(id, token)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.admitted = false
	scope := r.scope
	r.mu.Unlock()
	if scope != nil {
		_ = scope.Seal(token)
	}
	if r.physicalID == "" {
		return errors.New("sandbox/docker: ambiguous launch lacks exact physical ID; reconciliation required")
	}
	_, err = runDocker(ctx, db.cfg.ContainerRuntimePath, "container", "rm", "--force", r.physicalID)
	if err != nil && !isDockerNotFoundError(err) {
		return err
	}
	_, err = runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{.Id}}", r.physicalID)
	if err == nil {
		return errors.New("sandbox/docker: exact compute still exists")
	}
	if !isDockerNotFoundError(err) {
		return err
	}
	if scope != nil {
		if err := scope.CancelAndJoin(ctx, token); err != nil {
			return err
		}
	}
	r.mu.Lock()
	r.destroyed = true
	r.receipt = nil
	r.env = nil
	sessionLaunchEnvs.Delete(sessionEnvKey{db, id})
	r.mu.Unlock()
	return nil // shared files and overlay volume are deliberately retained
}

// VerifyBotComputeSubmissionAbsent observes, never deletes. It holds the same
// session lock as AcquireComputeRun, so no submission for this session can be
// in flight. Any canonically named container, any container carrying this exact
// reservation's labels, or a live in-memory incarnation is presence.
func (db *DockerBackend) VerifyBotComputeSubmissionAbsent(ctx context.Context, r store.BotExecutorReservation, intent store.BotExecutorSubmissionIntent) error {
	id := r.CanonicalSessionID
	if id == "" || intent.Backend != "docker" || intent.BotID != r.BotID || intent.ResourceName != containerName(id) || intent.DeploymentLocator != db.executorDeployment() {
		return errors.New("sandbox/docker: submission intent does not match this deployment")
	}
	unlock, err := db.lockSession(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	if run := db.computeRun(id); run != nil {
		run.mu.Lock()
		live := uuid.UUID(run.token.Incarnation) == intent.Incarnation && !run.destroyed
		run.mu.Unlock()
		if live {
			return errors.New("sandbox/docker: uncertain submission has a live incarnation")
		}
	}
	if _, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{.Id}}", containerName(id)); err == nil {
		return errors.New("sandbox/docker: canonical compute container exists")
	} else if !isDockerNotFoundError(err) {
		return err
	}
	labels := sandbox.BotExecutorLabels(r)
	args := []string{"ps", "-a", "-q", "--no-trunc"}
	for _, k := range []string{"astonish.io/bot-executor-generation", "astonish.io/bot-executor-fence", "astonish.io/bot-executor-reservation"} {
		args = append(args, "--filter", "label="+k+"="+labels[k])
	}
	out, err := runDocker(ctx, db.cfg.ContainerRuntimePath, args...)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(out)) != "" {
		return errors.New("sandbox/docker: container for uncertain reservation exists")
	}
	return nil
}
func (db *DockerBackend) StopComputeRun(ctx context.Context, id string, token sandbox.ComputeRunToken) error {
	unlock, err := db.lockSession(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	r, err := db.exactCompute(id, token)
	if err != nil {
		return err
	}
	r.mu.Lock()
	clean := r.terminated && !r.admitted && !r.destroyed && !r.unrevocableEnv && validDockerRevocationReceipt(r.receipt, token, r.boot)
	r.mu.Unlock()
	if !clean {
		return errors.New("sandbox/docker: cannot stop without trusted release receipt")
	}
	if err := db.verifyComputePhysical(ctx, r); err != nil {
		return err
	}
	if _, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "container", "stop", r.physicalID); err != nil {
		return err
	}
	// A successful stop submission alone is not a stopped receipt. Confirm the
	// exact physical container is no longer running before allowing a new boot.
	out, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{.State.Running}}", r.physicalID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(out)) != "false" {
		return errors.New("sandbox/docker: idle stop did not verify exact container stopped")
	}
	r.mu.Lock()
	r.stopped = true
	r.mu.Unlock()
	return nil
}

func validDockerRevocationReceipt(receipt *sandbox.RunSupervisorRevocationReceipt, token sandbox.ComputeRunToken, boot uuid.UUID) bool {
	return boot != uuid.Nil && receipt != nil && receipt.Token == token && receipt.BootID == boot && receipt.ProcessesJoined && receipt.EphemeralGrantRemoved && receipt.ScopedAuthoritiesRevoked
}

// VerifyComputeRunRevoked checks backend-owned evidence, never caller-supplied
// proof or a cgroup-only claim. Tombstones survive release to fence stale exec.
func (db *DockerBackend) VerifyComputeRunRevoked(ctx context.Context, id string, token sandbox.ComputeRunToken) error {
	unlock, err := db.lockSession(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	r, err := db.exactCompute(id, token)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.admitted || !r.terminated || r.destroyed || r.unrevocableEnv || len(r.env) > 0 || !validDockerRevocationReceipt(r.receipt, token, r.boot) {
		return errors.New("sandbox/docker: exact run revocation receipt unavailable")
	}
	if _, ok := sessionLaunchEnvs.Load(sessionEnvKey{db, id}); ok {
		return errors.New("sandbox/docker: host run environment retained")
	}
	if err := db.verifyComputePhysical(ctx, r); err != nil {
		return err
	}
	if !r.stopped {
		out, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "exec", r.physicalID, supervisorBinary, "run-supervisor", sandbox.RunSupervisorHello, "--socket", supervisorSocket)
		if err != nil {
			return err
		}
		var hello sandbox.RunSupervisorFrame
		if json.Unmarshal(out, &hello) != nil || hello.Type != sandbox.RunSupervisorFrameOK || hello.BootID != r.boot {
			return errors.New("sandbox/docker: revocation receipt supervisor boot no longer current")
		}
	}
	return nil
}

var _ sandbox.ComputeRunRevocationVerifier = (*DockerBackend)(nil)
