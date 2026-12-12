package docker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"strings"
)

const botPrivateMount = "/mnt/astonish-bot-private"

func (db *DockerBackend) executorDeployment() string {
	return db.cfg.ContainerRuntimePath + "|" + os.Getenv("DOCKER_HOST") + "|" + os.Getenv("DOCKER_CONTEXT")
}

func isReservedEnvKey(key string) bool {
	switch key {
	case envSessionID, envLayerChain, envUpperDir, envWorkDir, envLayersDir, envUppersDir, envHandoff, envHandoffArg, "HOME", "ASTONISH_BOT_HOME", "ASTONISH_POD_UID":
		return true
	default:
		return false
	}
}

func (db *DockerBackend) prepareBotExecutorSpec(ctx context.Context, r store.BotExecutorReservation, h *sandbox.BotHomeBinding) (sandbox.SessionSpec, *dockerSessionMetadata, error) {
	// A previous live object is NEVER adopted, even with the same Home.
	_, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{.Id}}", containerName(r.CanonicalSessionID))
	if err == nil {
		return sandbox.SessionSpec{}, nil, store.ErrBotConflict
	}
	if !isDockerNotFoundError(err) {
		return sandbox.SessionSpec{}, nil, err
	}
	spec, present := sandbox.BotExecutorSessionSpec(ctx)
	if !present {
		return sandbox.SessionSpec{}, nil, fmt.Errorf("sandbox/docker: admitted Bot executor launch recipe required")
	}
	spec.SessionID, spec.BotHome = r.CanonicalSessionID, h
	if spec.TemplateID == "" {
		spec.TemplateID = sandbox.BaseTemplateID
	}
	if spec.Image == "" {
		spec.Image = db.cfg.SandboxImage
	}
	chain, err := db.resolveLayerChain(spec.LayerChain, spec.TemplateID)
	if err != nil {
		return sandbox.SessionSpec{}, nil, err
	}
	spec.LayerChain = strings.Split(chain, ",")
	for k := range spec.Env {
		if isReservedEnvKey(k) {
			return sandbox.SessionSpec{}, nil, fmt.Errorf("sandbox/docker: reserved Bot executor environment key %q", k)
		}
	}
	meta, err := db.readSessionMetadata(r.CanonicalSessionID)
	if err != nil {
		return sandbox.SessionSpec{}, nil, err
	}
	if meta == nil {
		if _, e := os.Stat(filepath.Join(db.upperPath(r.CanonicalSessionID), layerChainFile)); e == nil {
			return sandbox.SessionSpec{}, nil, fmt.Errorf("sandbox/docker: incompatible unknown retained Bot executor recipe; overlay unchanged")
		} else if !os.IsNotExist(e) {
			return sandbox.SessionSpec{}, nil, e
		}
	}
	if meta != nil {
		if err = db.validateBotExecutorRecipe(meta, spec); err != nil {
			return sandbox.SessionSpec{}, nil, err
		}
	}
	spec.Type = sandbox.SessionTypeChat
	spec.OrgSlug, spec.TeamSlug, spec.UserID = h.Scope.OrgID, h.Scope.TeamID, h.Scope.UserID
	labels := make(map[string]string, len(spec.Labels)+3)
	for k, v := range spec.Labels {
		labels[k] = v
	}
	for k, v := range sandbox.BotExecutorLabels(r) {
		labels[k] = v
	}
	spec.Labels = labels
	return spec, meta, nil
}

func (db *DockerBackend) PrepareBotRunExecutor(ctx context.Context, r store.BotExecutorReservation, commit sandbox.BotExecutorCommit) (*store.BotExecutorIdentity, error) {
	h, err := sandbox.BotExecutorHome(r)
	if err != nil || h.Backend != sandbox.BackendKindDocker || commit == nil {
		return nil, store.ErrBotInvalid
	}
	unlock, err := db.lockSession(ctx, r.CanonicalSessionID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if _, _, err := db.prepareBotExecutorSpec(ctx, r, h); err != nil {
		return nil, err
	}
	return commit(func() (*store.BotExecutorIdentity, error) {
		spec, meta, err := db.prepareBotExecutorSpec(ctx, r, h)
		if err != nil {
			return nil, err
		}
		// Refresh the persisted launch recipe so createSessionLocked preserves the
		// new server generation, not the predecessor's identity labels.
		if meta != nil {
			meta = newDockerSessionMetadata(spec)
			if err := db.writeSessionMetadata(meta); err != nil {
				return nil, err
			}
		}
		if _, err := db.createSessionLocked(ctx, spec); err != nil {
			return nil, err
		}
		raw, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{.Id}}", containerName(r.CanonicalSessionID))
		if err != nil {
			return nil, err
		}
		id := strings.TrimSpace(string(raw))
		if id == "" {
			return nil, store.ErrBotConflict
		}
		return &store.BotExecutorIdentity{Reservation: r, Backend: string(sandbox.BackendKindDocker), DeploymentLocator: db.executorDeployment(), ResourceName: containerName(r.CanonicalSessionID), ResourceID: id}, nil
	})
}

// validateBotExecutorRecipe rejects rebasing a retained upper onto a new lower.
// Ordinary recovery deliberately keeps its previous recipe; new run generations
// must instead use the admitted recipe and fresh environment/limits/labels.
func (db *DockerBackend) validateBotExecutorRecipe(m *dockerSessionMetadata, s sandbox.SessionSpec) error {
	if m == nil || s.BotHome == nil {
		return fmt.Errorf("sandbox/docker: incompatible admitted Bot executor recipe")
	}
	for k := range s.Env {
		if isReservedEnvKey(k) {
			return fmt.Errorf("sandbox/docker: incompatible admitted Bot executor reserved environment key %q", k)
		}
	}
	if s.TemplateID == "" {
		s.TemplateID = sandbox.BaseTemplateID
	}
	if s.Image == "" {
		s.Image = db.cfg.SandboxImage
	}
	chain, err := db.resolveLayerChain(s.LayerChain, s.TemplateID)
	if err != nil {
		return err
	}
	if m.CleanupPending || m.SessionID != s.SessionID || !m.BotHome.Equal(s.BotHome) || m.UserID != s.BotHome.Scope.UserID || m.OrgSlug != s.BotHome.Scope.OrgID || m.TeamSlug != s.BotHome.Scope.TeamID || m.Type != sandbox.SessionTypeChat || m.TemplateID != s.TemplateID || m.Image != s.Image || strings.Join(m.LayerChain, ",") != chain {
		return fmt.Errorf("sandbox/docker: incompatible admitted Bot executor template; retained overlay unchanged")
	}
	return nil
}

func (db *DockerBackend) WaitBotRunExecutorReady(ctx context.Context, identity store.BotExecutorIdentity) error {
	unlock, err := db.lockSession(ctx, identity.Reservation.CanonicalSessionID)
	if err != nil {
		return err
	}
	defer unlock()
	if err := db.validateExecutorIdentity(identity); err != nil {
		return err
	}
	raw, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{.Id}}", identity.ResourceName)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(raw)) != identity.ResourceID {
		return store.ErrBotConflict
	}
	return db.WaitForSessionReady(ctx, identity.Reservation.CanonicalSessionID)
}

var _ sandbox.BotRunExecutorBackend = (*DockerBackend)(nil)

// resolveBotFileTarget pins mounts and execution to one physical container.
// It deliberately never consults a session store or performs lifecycle work.
func (db *DockerBackend) resolveBotFileTarget(ctx context.Context, id string, b *sandbox.BotHomeBinding) (string, error) {
	raw, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{json .}}", containerName(id))
	if err != nil {
		return "", err
	}
	var c struct {
		ID     string `json:"Id"`
		State  struct{ Running bool }
		Config struct{ Labels map[string]string }
		Mounts []struct {
			Type, Name, Destination string
			RW                      bool
		}
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return "", err
	}
	if c.ID == "" || !c.State.Running || c.Config.Labels["astonish.session_id"] != id {
		return "", errors.New("sandbox/docker: file target identity mismatch")
	}
	home, private := false, false
	for _, m := range c.Mounts {
		switch m.Destination {
		case botHomeMount:
			if home || m.Type != "volume" || m.Name != b.Ref || !m.RW {
				return "", errors.New("sandbox/docker: Home mount mismatch")
			}
			home = true
		case botPrivateMount:
			if private || m.Type != "volume" || m.Name != workspaceVolume(b) || !m.RW {
				return "", errors.New("sandbox/docker: private mount mismatch")
			}
			private = true
		}
	}
	if !home || !private {
		return "", errors.New("sandbox/docker: retained mounts missing")
	}
	return c.ID, nil
}

// BindBotHomeSession deliberately performs no SQL or Docker IO. Codec callers
// can bind a transaction-derived record without re-entering their repository.
func (db *DockerBackend) BindBotHomeSession(b *sandbox.BotHomeBinding, id string) error {
	if _, err := db.botStorage.Binding(b); err != nil {
		return err
	}
	if id == "" {
		return errors.New("sandbox/docker: missing Bot session")
	}
	if old, loaded := db.botFileSessions.LoadOrStore(*b, id); loaded && old.(string) != id {
		return errors.New("sandbox/docker: Bot file session binding is immutable")
	}
	return nil
}

// PrepareBotHomeSession is the pre-transaction lifecycle boundary. StartSession
// serializes concurrent callers and reuses the persisted authorized recipe.
func (db *DockerBackend) PrepareBotHomeSession(ctx context.Context, b *sandbox.BotHomeBinding, id string) error {
	if err := db.BindBotHomeSession(b, id); err != nil {
		return err
	}
	meta, err := db.readSessionMetadata(id)
	if err != nil {
		return err
	}
	if meta == nil || !meta.BotHome.Equal(b) {
		return errors.New("sandbox/docker: missing or mismatched authorized Bot session recipe")
	}
	if state, err := db.SessionState(ctx, id); err != nil {
		return err
	} else if state == sandbox.SessionStateRunning {
		return nil
	}
	if err := db.StartSession(ctx, id); err != nil {
		return err
	}
	return db.WaitForSessionReady(ctx, id)
}

func (db *DockerBackend) botFileSession(ctx context.Context, b *sandbox.BotHomeBinding) (string, error) {
	value, ok := db.botFileSessions.Load(*b)
	if !ok {
		return "", errors.New("sandbox/docker: Bot file access requires a trusted session binding")
	}
	id := value.(string)
	meta, err := db.readSessionMetadata(id)
	if err != nil {
		return "", err
	}
	if meta == nil {
		return "", errors.New("sandbox/docker: Bot file session has no authorized launch recipe; create the session with its configured tool template first")
	}
	if !meta.BotHome.Equal(b) {
		return "", errors.New("sandbox/docker: Bot session Home mismatch")
	}
	state, stateErr := db.SessionState(ctx, id)
	if stateErr == nil && state == sandbox.SessionStateRunning {
		// File codecs may run inside a store transaction. Do not re-enter the
		// session repository via Exec/WaitForSessionReady/TouchActivity here.
		if err := db.validateBotFileMount(ctx, id, b); err != nil {
			return "", err
		}
		return id, nil
	}
	if stateErr != nil {
		return "", stateErr
	}
	// Codec calls can hold a store transaction. Lifecycle recovery re-enters that
	// repository, and reads must not unpause or provision compute as a side effect.
	// The trusted launcher must prepare the existing authorized recipe first.
	return "", fmt.Errorf("sandbox/docker: Bot file session is %s; trusted lifecycle preparation required before file IO", state)
}

func (db *DockerBackend) validateBotFileMount(ctx context.Context, id string, b *sandbox.BotHomeBinding) error {
	raw, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{json .Mounts}}", containerName(id))
	if err != nil {
		return err
	}
	var mounts []struct {
		Type, Name, Destination string
		RW                      bool
	}
	if err = json.Unmarshal(raw, &mounts); err != nil {
		return err
	}
	found, foundHome := false, false
	for _, m := range mounts {
		if m.Destination == botHomeMount {
			if foundHome || m.Type != "volume" || m.Name != b.Ref || !m.RW {
				return errors.New("sandbox/docker: Home session mount mismatch")
			}
			foundHome = true
		}
		if m.Destination == botPrivateMount {
			if found || m.Type != "volume" || m.Name != workspaceVolume(b) || !m.RW {
				return errors.New("sandbox/docker: private session mount mismatch")
			}
			found = true
		}
	}
	if !foundHome {
		return errors.New("sandbox/docker: Home session mount missing")
	}
	if !found {
		return errors.New("sandbox/docker: session predates private content mount; explicit compute recreation required, storage retained")
	}
	return nil
}

// Directory descriptors select retained content, not a security boundary: the
// interpreter belongs to the writable session overlay, just like agent tools.
func botSessionPythonArgs(id, program string) []string {
	script := fmt.Sprintf("exec 8<%s; exec 9<%s; exec chroot /sandbox/rootfs /usr/bin/python3 -I -c %s", botPrivateMount, botHomeMount, quoteShell(program))
	return []string{"exec", "--interactive", containerName(id), "/bin/sh", "-ec", script}
}

// Cancellation addresses only this exec's PID in the container PID namespace.
// A cancellation marker closes the race with a docker exec that starts late.
func (db *DockerBackend) botSessionCommand(ctx context.Context, id, program string) *exec.Cmd {
	return db.botSessionExecCommand(ctx, containerName(id), botSessionPythonArgs(id, program))
}

// botCompiledFilesCommand uses the shipped outer executable, never overlay PATH.
// The target is a resolved physical container ID, not a reusable session name.
func (db *DockerBackend) botCompiledFilesCommand(ctx context.Context, target string) *exec.Cmd {
	script := fmt.Sprintf("exec 8<%s; exec 9<%s; exec /usr/local/bin/astonish-host node --internal-home-files", botPrivateMount, botHomeMount)
	return db.botSessionExecCommand(ctx, target, []string{"exec", "--interactive", target, "/bin/sh", "-ec", script})
}

func (db *DockerBackend) botSessionExecCommand(ctx context.Context, target string, args []string) *exec.Cmd {
	token := "/tmp/astonish-file-exec-" + uuid.NewString()
	inner := args[len(args)-1]
	args[len(args)-1] = fmt.Sprintf(`mkdir -p %[1]s; test ! -e %[1]s/cancelled || exit 125; exec 7<&0; ( %[2]s %[1]s ) <&7 & p=$!; echo "$p" > %[1]s/pid; if test -e %[1]s/cancelled; then kill -KILL "$p" 2>/dev/null || true; fi; rc=0; wait "$p" || rc=$?; rm -rf %[1]s; exit "$rc"`, token, inner)
	args = append(args, token) // shell $0 and Python argv both identify this exact exec.
	cmd := exec.CommandContext(ctx, db.cfg.ContainerRuntimePath, args...)
	cmd.WaitDelay = 3 * time.Second
	cmd.Cancel = func() error {
		c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, err := runDocker(c, db.cfg.ContainerRuntimePath, "exec", target, "/bin/sh", "-ec", fmt.Sprintf(`mkdir -p %s; touch %s/cancelled; if test -f %s/pid; then read p < %s/pid; if test -r /proc/$p/cmdline && tr '\000' '\n' < /proc/$p/cmdline | grep -Fxq %s; then kill -KILL "$p"; fi; fi`, token, token, token, token, token))
		if cmd.Process != nil {
			err = errors.Join(err, cmd.Process.Kill())
		}
		return err
	}
	return cmd
}

func (db *DockerBackend) BotComputeAdmissionSpec(ctx context.Context, r store.BotExecutorReservation, spec sandbox.SessionSpec) (sandbox.SessionSpec, store.BotExecutorSubmissionIntent, error) {
	h, err := sandbox.BotExecutorHome(r)
	if err != nil {
		return spec, store.BotExecutorSubmissionIntent{}, err
	}
	spec.SessionID, spec.BotHome = r.CanonicalSessionID, h
	if spec.TemplateID == "" {
		spec.TemplateID = sandbox.BaseTemplateID
	}
	if spec.Image == "" {
		spec.Image = db.cfg.SandboxImage
	}
	chain, err := db.resolveLayerChain(spec.LayerChain, spec.TemplateID)
	if err != nil {
		return spec, store.BotExecutorSubmissionIntent{}, err
	}
	spec.LayerChain = strings.Split(chain, ",")
	if meta, err := db.readSessionMetadata(spec.SessionID); err != nil {
		return spec, store.BotExecutorSubmissionIntent{}, err
	} else if meta != nil {
		if err := db.validateBotExecutorRecipe(meta, spec); err != nil {
			return spec, store.BotExecutorSubmissionIntent{}, err
		}
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return spec, store.BotExecutorSubmissionIntent{}, err
	}
	owner := r.HomeScope.UserID
	if r.Home.Scope == store.BotScopeTeam {
		owner = r.HomeScope.TeamID
	}
	intent := store.BotExecutorSubmissionIntent{BotID: r.BotID, OrgID: r.HomeScope.OrgID, Scope: r.Home.Scope, OwnerID: owner, Backend: "docker", DeploymentLocator: db.executorDeployment(), ResourceName: containerName(spec.SessionID), RecipeDigest: fmt.Sprintf("%x", sha256.Sum256(raw)), Incarnation: uuid.New()}
	spec.Labels = sandbox.BotExecutorLabels(r)
	return spec, intent, nil
}
func (db *DockerBackend) BotComputeIdentity(ctx context.Context, r store.BotExecutorReservation, token sandbox.ComputeRunToken) (*store.BotExecutorIdentity, error) {
	current, err := db.exactCompute(r.CanonicalSessionID, token)
	if err != nil {
		return nil, err
	}
	if err := db.verifyComputePhysical(ctx, current); err != nil {
		return nil, err
	}
	return &store.BotExecutorIdentity{Reservation: r, Backend: "docker", DeploymentLocator: db.executorDeployment(), ResourceName: containerName(r.CanonicalSessionID), ResourceID: current.physicalID}, nil
}
