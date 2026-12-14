package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/google/uuid"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

const botHomeMount = "/mnt/astonish-bot-home"
const botHomeScopeLabel = "astonish.bot-home.scope"
const botHomeVersionLabel = "astonish.bot-home.version"

func botHomeVolume(scope sandbox.BotHomeScope) string { return "astonish-bot-home-" + scope.Key() }

var _ sandbox.BotHomeBackend = (*DockerBackend)(nil)
var _ sandbox.BotHomeArtifactBackend = (*DockerBackend)(nil)
var _ sandbox.BotHomeDeleteBackend = (*DockerBackend)(nil)

const botHomeReaderLabel = "astonish.bot-home.reader"

func validateBotHomeReference(b *sandbox.BotHomeBinding) error {
	if b == nil {
		return errors.New("sandbox/docker: missing bot home binding")
	}
	if err := b.Validate(); err != nil {
		return err
	}
	if b.Backend != sandbox.BackendKindDocker || !validBotHomeVolume(b) {
		return errors.New("sandbox/docker: invalid bot home binding")
	}
	return nil
}

// DeleteBotHome never detaches containers or forces deletion. Docker's volume
// reference check also closes a concurrent attachment race after our preflight.
func (db *DockerBackend) DeleteBotHome(ctx context.Context, b *sandbox.BotHomeBinding) error {
	return db.botStorage.Purge(ctx, b)
}

var _ sandbox.BotHomeSessionCleanupBackend = (*DockerBackend)(nil)

type botCleanupMountRequest struct {
	Type, Source, Target string
	ReadOnly             bool
	VolumeOptions        *struct{ Subpath string }
}

type botCleanupIdentity struct {
	PhysicalID string
	Managed    *dockerComputeRun
	Token      sandbox.ComputeRunToken
}

type botCleanupContainer struct {
	ID, Name string
	Config   struct{ Labels map[string]string }
	Mounts   []struct {
		Type, Name, Source, Destination string
		RW                              bool
	}
	HostConfig struct{ Mounts []botCleanupMountRequest }
}

func (db *DockerBackend) inspectBotCleanupContainer(ctx context.Context, ref string) (*botCleanupContainer, error) {
	raw, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{json .}}", ref)
	if err != nil {
		return nil, err
	}
	var c botCleanupContainer
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	if c.ID == "" {
		return nil, errors.New("sandbox/docker: missing immutable container identity")
	}
	return &c, nil
}

// ReconcileBotHomeSessions is only for service-authorized retirement, never raw
// volume deletion. Labels alone are not ownership: require the recovery binding,
// scoped registry owner, canonical mounts and exact immutable container identity.
func (db *DockerBackend) ReconcileBotHomeSessions(ctx context.Context, b *sandbox.BotHomeBinding, authorize func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b == nil {
		return errors.New("sandbox/docker: missing bot home binding")
	}
	exact := *b
	b = &exact
	if _, err := db.botStorage.Binding(b); err != nil {
		return err
	}
	public, err := db.botStorage.PublicSubpath(b)
	if err != nil {
		return err
	}
	if b.Backend != sandbox.BackendKindDocker || db.botStorage.Volume == "" {
		return errors.New("sandbox/docker: shared Docker storage required")
	}
	if authorize == nil {
		return errors.New("sandbox/docker: cleanup authorization required")
	}
	if db.cfg.Sessions == nil {
		return errors.New("sandbox/docker: cleanup registry required")
	}
	if err := authorize(ctx); err != nil {
		return err
	}
	candidates, err := db.discoverBotCleanupCandidates(ctx, b, public)
	if err != nil {
		return err
	}
	ordered := make([]string, 0, len(candidates))
	for id := range candidates {
		ordered = append(ordered, id)
	}
	sort.Strings(ordered)
	var unlocks []func()
	defer func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}()
	for _, id := range ordered {
		unlock, err := db.lockSession(ctx, id)
		if err != nil {
			return err
		}
		unlocks = append(unlocks, unlock)
	}
	// Preflight every candidate before any mutation, against discovery's frozen
	// physical identity and full managed epoch (not a token sampled at destruction).
	for _, id := range ordered {
		if err := db.checkBotCleanupIdentity(ctx, b, id, candidates[id]); err != nil {
			return err
		}
	}
	for _, id := range ordered {
		if err := authorize(ctx); err != nil {
			return err
		}
		identity := candidates[id]
		if err := db.checkBotCleanupIdentity(ctx, b, id, identity); err != nil {
			return err
		}
		rec, err := db.cfg.Sessions.GetSession(id)
		if err != nil {
			return err
		}
		if rec == nil {
			// Receipt-only authority proves BOTH named compute and overlay absent.
			if _, err := db.validateBotCleanupSession(ctx, b, id); err != nil {
				return err
			}
			if err := db.checkBotCleanupAbsent(ctx, id, identity); err != nil {
				return err
			}
			if err := os.RemoveAll(db.upperPath(id)); err != nil {
				return err
			}
			sessionLaunchEnvs.Delete(sessionEnvKey{db, id})
			continue
		}
		if err := db.destroyBotCleanupSessionLocked(ctx, id, identity); err != nil {
			return err
		}
	}
	remaining, err := db.discoverBotCleanupCandidates(ctx, b, public)
	if err != nil {
		return err
	}
	if len(remaining) != 0 {
		return errors.New("sandbox/docker: target home attachment remains; retained")
	}
	return ctx.Err()
}

// Component-aware intersection: similarly prefixed sibling names never overlap.
func botCleanupPathsIntersect(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func (db *DockerBackend) discoverBotCleanupCandidates(ctx context.Context, b *sandbox.BotHomeBinding, public string) (map[string]botCleanupIdentity, error) {
	targets := map[string]botCleanupIdentity{}
	entries, err := os.ReadDir(db.cfg.UppersDir)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(db.cfg.UppersDir, entry.Name(), dockerSessionMetadataFile))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var m dockerSessionMetadata
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("sandbox/docker: cannot attribute recovery storage: %w", err)
		}
		if !m.BotHome.Equal(b) {
			continue
		}
		id := entry.Name()
		if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id {
			return nil, errors.New("sandbox/docker: invalid Bot session identity; retained")
		}
		identity := botCleanupIdentity{}
		// Snapshot the managed authority before runtime discovery can race an epoch.
		if r := db.computeRun(id); r != nil {
			r.mu.Lock()
			identity.Managed = r
			identity.Token = r.token
			identity.PhysicalID = r.physicalID
			r.mu.Unlock()
		}
		targets[id] = identity
	}
	attached, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "ps", "-aq", "--no-trunc", "--filter=volume="+db.botStorage.Volume, "--filter=label="+botHomeScopeLabel+"="+b.Scope.Key())
	if err != nil {
		return nil, err
	}
	seen := map[string]string{}
	for _, ref := range strings.Fields(string(attached)) {
		c, err := db.inspectBotCleanupContainer(ctx, ref)
		if err != nil {
			return nil, err
		}
		if c.ID != ref {
			return nil, errors.New("sandbox/docker: discovery immutable identity mismatch; retained")
		}
		id := c.Config.Labels["astonish.session_id"]
		if identity, ok := targets[id]; ok {
			if seen[id] != "" && seen[id] != c.ID {
				return nil, errors.New("sandbox/docker: ambiguous home attachment; retained")
			}
			seen[id] = c.ID
			if identity.PhysicalID != "" && identity.PhysicalID != c.ID {
				return nil, errors.New("sandbox/docker: managed physical identity changed; retained")
			}
			identity.PhysicalID = c.ID
			targets[id] = identity
			continue // exact sidecars always force full validation, even for bad mounts
		}
		// Only exact canonical sibling public mounts may be excluded. A same-scope
		// root/private/alias or unattested intersection is never adopted or removed.
		for _, actual := range c.Mounts {
			if actual.Destination == botPrivateMount || (actual.Name == db.botStorage.Volume && actual.Destination != botHomeMount) {
				return nil, errors.New("sandbox/docker: private or aliased shared attachment; retained")
			}
		}
		sibling := false
		for _, mount := range c.HostConfig.Mounts {
			if mount.Target == botPrivateMount {
				return nil, errors.New("sandbox/docker: private shared attachment; retained")
			}
			if mount.Source != db.botStorage.Volume {
				continue
			}
			if sibling || mount.Target != botHomeMount || mount.Type != "volume" || mount.VolumeOptions == nil || mount.ReadOnly {
				return nil, errors.New("sandbox/docker: unattested shared attachment; retained")
			}
			p := mount.VolumeOptions.Subpath
			parts := strings.Split(p, "/")
			canonical := len(parts) == 9 && parts[0] == "v1" && parts[1] == "orgs" && parts[2] != "" && (parts[3] == "users" || parts[3] == "teams") && parts[4] != "" && parts[5] == "sessions" && parts[8] == "public"
			for _, component := range parts {
				if component == "" || component == "." || component == ".." || strings.Contains(component, "\\") {
					canonical = false
				}
			}
			if canonical {
				for _, v := range []string{parts[6], parts[7]} {
					u, e := uuid.Parse(v)
					if e != nil || u.String() != v {
						canonical = false
					}
				}
			}
			if !canonical || botCleanupPathsIntersect(p, public) {
				return nil, errors.New("sandbox/docker: unattributed target attachment; retained")
			}
			sibling = true
		}
		if !sibling {
			return nil, errors.New("sandbox/docker: missing shared public mount proof; retained")
		}
	}
	// Sidecars also discover containers whose labels were changed or were absent
	// from the hint query, and partial cleanup where the container is already gone.
	for id, identity := range targets {
		c, err := db.inspectBotCleanupContainer(ctx, containerName(id))
		if err != nil && !isDockerNotFoundError(err) {
			return nil, err
		}
		if err == nil {
			if identity.PhysicalID != "" && identity.PhysicalID != c.ID {
				return nil, errors.New("sandbox/docker: discovered attachment changed; retained")
			}
			identity.PhysicalID = c.ID
		}
		targets[id] = identity
	}
	return targets, nil
}

func (db *DockerBackend) compareBotCleanupManaged(id string, identity botCleanupIdentity) error {
	r := db.computeRun(id)
	if r != identity.Managed {
		return errors.New("sandbox/docker: managed cleanup authority changed; retained")
	}
	if r != nil {
		r.mu.Lock()
		same := r.token == identity.Token && r.physicalID == identity.PhysicalID
		r.mu.Unlock()
		if !same {
			return errors.New("sandbox/docker: stale managed cleanup identity; retained")
		}
	}
	return nil
}
func (db *DockerBackend) checkBotCleanupIdentity(ctx context.Context, b *sandbox.BotHomeBinding, id string, identity botCleanupIdentity) error {
	if err := db.compareBotCleanupManaged(id, identity); err != nil {
		return err
	}
	ref, err := db.validateBotCleanupSession(ctx, b, id)
	if err != nil {
		return err
	}
	if ref != identity.PhysicalID {
		// A permanently sealed tombstone keeps its physical ID after successful rm.
		gone := false
		if identity.Managed != nil && ref == "" {
			identity.Managed.mu.Lock()
			sealed := !identity.Managed.admitted
			identity.Managed.mu.Unlock()
			if sealed {
				_, absenceErr := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{.Id}}", identity.PhysicalID)
				gone = isDockerNotFoundError(absenceErr)
				if absenceErr != nil && !gone {
					return absenceErr
				}
			}
		}
		if !gone {
			return errors.New("sandbox/docker: cleanup physical identity changed; retained")
		}
	}
	return db.compareBotCleanupManaged(id, identity)
}

func (db *DockerBackend) destroyBotCleanupSessionLocked(ctx context.Context, id string, identity botCleanupIdentity) error {
	if err := db.compareBotCleanupManaged(id, identity); err != nil {
		return err
	}
	r := identity.Managed
	if r == nil {
		if identity.PhysicalID == "" {
			if err := db.checkBotCleanupAbsent(ctx, id, identity); err != nil {
				return err
			}
		}
		return db.destroySessionLocked(ctx, id, identity.PhysicalID)
	}
	r.mu.Lock()
	if r.token != identity.Token || r.physicalID != identity.PhysicalID {
		r.mu.Unlock()
		return sandbox.ErrComputeScopeToken
	}
	r.admitted = false
	scope := r.scope
	r.mu.Unlock()
	if scope != nil {
		if err := scope.Seal(identity.Token); err != nil {
			return err
		}
	}
	if identity.PhysicalID == "" {
		return errors.New("sandbox/docker: missing managed physical identity; retained")
	}
	if _, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "rm", "-f", "-v", identity.PhysicalID); err != nil && !isDockerNotFoundError(err) {
		return err
	}
	if _, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{.Id}}", identity.PhysicalID); err == nil {
		return errors.New("sandbox/docker: exact compute still exists")
	} else if !isDockerNotFoundError(err) {
		return err
	}
	r.mu.Lock()
	r.destroyed = true
	r.receipt = nil
	r.env = nil
	r.mu.Unlock()
	sessionLaunchEnvs.Delete(sessionEnvKey{db, id})
	if scope != nil {
		if err := scope.CancelAndJoin(ctx, identity.Token); err != nil {
			return err
		}
	}
	// Recheck after host join, not merely before exact removal: a successor
	// observed here must retain the overlay and durable retry attribution.
	if err := db.checkBotCleanupAbsent(ctx, id, identity); err != nil {
		return err
	}
	// Existing retry receipt/payload/registry ordering remains the sole authority
	// for local teardown. No second removal by a reusable name is submitted.
	return db.destroySessionLocked(ctx, id, "")
}

// checkBotCleanupAbsent is reconciliation-only authority for empty-ref local
// teardown. Canonical-name absence and the full frozen managed identity must
// still hold at this boundary; it is not a distributed runtime lock.
func (db *DockerBackend) checkBotCleanupAbsent(ctx context.Context, id string, identity botCleanupIdentity) error {
	if err := db.compareBotCleanupManaged(id, identity); err != nil {
		return err
	}
	if _, err := db.inspectBotCleanupContainer(ctx, containerName(id)); err == nil {
		return errors.New("sandbox/docker: container exists before local cleanup; retained")
	} else if !isDockerNotFoundError(err) {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return db.compareBotCleanupManaged(id, identity)
}

func (db *DockerBackend) validateBotCleanupSession(ctx context.Context, b *sandbox.BotHomeBinding, id string) (string, error) {
	m, err := db.readSessionMetadata(id)
	if err != nil {
		return "", err
	}
	if m == nil || !m.BotHome.Equal(b) || m.UserID != b.Scope.UserID || m.OrgSlug != b.Scope.OrgID || m.TeamSlug != b.Scope.TeamID {
		return "", errors.New("sandbox/docker: cleanup recovery ownership mismatch; retained")
	}
	db.cfg.Sessions.SetSessionScope(id, b.Scope.OrgID, b.Scope.TeamID)
	rec, err := db.cfg.Sessions.GetSession(id)
	if err != nil {
		return "", err
	}
	if rec == nil && m.CleanupPending {
		// This receipt authorizes only final local cleanup, not container or
		// volume destruction without a registry owner. Replacements fail closed.
		if _, err := db.inspectBotCleanupContainer(ctx, containerName(id)); err == nil {
			return "", errors.New("sandbox/docker: container exists after cleanup receipt; retained")
		} else if !isDockerNotFoundError(err) {
			return "", err
		}
		if _, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "volume", "inspect", overlayVolumeName(id)); err == nil {
			return "", errors.New("sandbox/docker: overlay exists after cleanup receipt; retained")
		} else if !isDockerNotFoundError(err) && !strings.Contains(strings.ToLower(err.Error()), "no such volume") {
			return "", err
		}
		return "", ctx.Err()
	}
	if rec == nil || rec.SessionID != id || rec.CreatedBy != b.Scope.UserID || rec.Backend != string(sandbox.BackendKindDocker) || rec.ContainerName != containerName(id) {
		return "", errors.New("sandbox/docker: cleanup registry ownership mismatch; retained")
	}
	c, err := db.inspectBotCleanupContainer(ctx, containerName(id))
	if err != nil {
		if isDockerNotFoundError(err) {
			return "", nil // never remove by name after observing absence
		}
		return "", err
	}
	// Resolve the reusable name only to detect replacement, then consume one
	// immutable-ID inspect record for both actual mounts and requested subpaths.
	physical := c.ID
	c, err = db.inspectBotCleanupContainer(ctx, physical)
	if err != nil {
		return "", err
	}
	if c.ID != physical {
		return "", errors.New("sandbox/docker: cleanup immutable inspect mismatch; retained")
	}
	labels := c.Config.Labels
	if c.Name != "/"+containerName(id) || labels["astonish.session_id"] != id || labels[botHomeScopeLabel] != b.Scope.Key() || labels["astonish.org"] != b.Scope.OrgID || labels["astonish.team"] != b.Scope.TeamID {
		return "", errors.New("sandbox/docker: cleanup container identity mismatch; retained")
	}
	public, err := db.botStorage.PublicSubpath(b)
	if err != nil {
		return "", err
	}
	if len(c.Mounts) != 4 || len(c.HostConfig.Mounts) != 4 {
		return "", errors.New("sandbox/docker: cleanup mount proof missing; retained")
	}
	actual := map[string]bool{}
	for _, mount := range c.Mounts {
		if actual[mount.Destination] {
			return "", errors.New("sandbox/docker: duplicate cleanup mount; retained")
		}
		actual[mount.Destination] = true
		valid := false
		switch mount.Destination {
		case botHomeMount:
			valid = mount.Type == "volume" && mount.Name == db.botStorage.Volume && mount.RW
		case mountOverlay:
			valid = mount.Type == "volume" && mount.Name == overlayVolumeName(id) && mount.RW
		case mountUppers:
			valid = mount.Type == "bind" && filepath.Clean(mount.Source) == filepath.Clean(db.upperPath(id)) && mount.RW
		case mountLayers:
			valid = mount.Type == "bind" && filepath.Clean(mount.Source) == filepath.Clean(db.cfg.LayersDir) && !mount.RW
		}
		if !valid {
			return "", errors.New("sandbox/docker: cleanup resolved mount mismatch; retained")
		}
	}
	requested := map[string]bool{}
	for _, mount := range c.HostConfig.Mounts {
		if requested[mount.Target] || !actual[mount.Target] {
			return "", errors.New("sandbox/docker: duplicate or inconsistent cleanup request; retained")
		}
		requested[mount.Target] = true
		valid := false
		emptySubpath := mount.VolumeOptions == nil || mount.VolumeOptions.Subpath == ""
		switch mount.Target {
		case botHomeMount:
			valid = mount.Type == "volume" && mount.Source == db.botStorage.Volume && !mount.ReadOnly && mount.VolumeOptions != nil && mount.VolumeOptions.Subpath == public
		case mountOverlay:
			valid = mount.Type == "volume" && mount.Source == overlayVolumeName(id) && !mount.ReadOnly && emptySubpath
		case mountUppers:
			valid = mount.Type == "bind" && filepath.Clean(mount.Source) == filepath.Clean(db.upperPath(id)) && !mount.ReadOnly && emptySubpath
		case mountLayers:
			valid = mount.Type == "bind" && filepath.Clean(mount.Source) == filepath.Clean(db.cfg.LayersDir) && mount.ReadOnly && emptySubpath
		}
		if !valid {
			return "", errors.New("sandbox/docker: cleanup mount request mismatch; retained")
		}
	}
	return c.ID, nil
}

// artifactBuffer bounds CLI output as well as the container-side read. Returning
// an error stops exec's copy loop; the operation context bounds process lifetime.
type artifactBuffer struct {
	buffer    bytes.Buffer
	remaining int64
}

func (b *artifactBuffer) Bytes() []byte  { return b.buffer.Bytes() }
func (b *artifactBuffer) String() string { return b.buffer.String() }

func (b *artifactBuffer) Write(p []byte) (int, error) {
	if int64(len(p)) > b.remaining {
		return 0, errors.New("sandbox/docker: artifact exceeds byte limit")
	}
	b.remaining -= int64(len(p))
	return b.buffer.Write(p)
}

func (db *DockerBackend) ReadBotHomeArtifact(ctx context.Context, b *sandbox.BotHomeBinding, path string, maxBytes int64) (data []byte, err error) {
	return db.botStorage.ReadArtifact(ctx, b, path, maxBytes)
}

// RecoverBotHome checks the exact retained Home and its private workspace. It
// never provisions replacement storage, selects another generation, or starts
// compute. Callers must authorize the saved binding before recovery.
func (db *DockerBackend) RecoverBotHome(ctx context.Context, binding *sandbox.BotHomeBinding) error {
	_, err := db.ListBotHomeFiles(ctx, binding, ".", "", 1)
	return err
}

// EnsureBotHome provisions only a local, independently retained named volume.
// Inspect after create also detects a concurrent conflicting adoption. Never
// accept driver options (which could turn a named volume into a host bind).
func (db *DockerBackend) EnsureBotHome(ctx context.Context, scope sandbox.BotHomeScope) (*sandbox.BotHomeBinding, error) {
	return db.EnsureBotHomeSession(ctx, scope, scope.BotID)
}

func (db *DockerBackend) EnsureBotHomeSession(ctx context.Context, scope sandbox.BotHomeScope, homeSessionID string) (*sandbox.BotHomeBinding, error) {
	// Backend contract: a cancelled context short-circuits before validation.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h, err := db.botStorage.NewSessionBinding(scope, homeSessionID, "")
	if err != nil {
		return nil, err
	}
	if err = db.botStorage.Ensure(ctx, h); err != nil {
		return nil, err
	}
	return h, nil
}

var _ sandbox.BotHomeOwnedSessionBackend = (*DockerBackend)(nil)

func (db *DockerBackend) EnsureBotHomeOwnedSession(ctx context.Context, scope sandbox.BotHomeScope, ownership store.BotScope, homeSessionID string) (*sandbox.BotHomeBinding, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h, err := db.botStorage.NewOwnedSessionBinding(scope, ownership, homeSessionID, "")
	if err != nil {
		return nil, err
	}
	if err = db.botStorage.Ensure(ctx, h); err != nil {
		return nil, err
	}
	return h, nil
}

func (db *DockerBackend) validateBotHome(ctx context.Context, binding *sandbox.BotHomeBinding) error {
	if binding == nil {
		return nil
	}
	_, err := db.botStorage.Binding(binding)
	return err
}

func (db *DockerBackend) validateBotHomeContainer(ctx context.Context, id string, binding *sandbox.BotHomeBinding) error {
	raw, err := runDocker(ctx, db.cfg.ContainerRuntimePath, "inspect", "--format", "{{json .HostConfig.Mounts}}", containerName(id))
	if err != nil {
		return err
	}
	var mounts []struct {
		Type, Source, Target string
		ReadOnly             bool
		VolumeOptions        *struct {
			Subpath string `json:"Subpath"`
		}
	}
	if err = json.Unmarshal(raw, &mounts); err != nil {
		return err
	}
	expected := ""
	if binding != nil {
		expected, err = db.botStorage.PublicSubpath(binding)
		if err != nil {
			return err
		}
	}
	count := 0
	for _, m := range mounts {
		if m.Target == botPrivateMount {
			return fmt.Errorf("sandbox/docker: protected Bot mount forbidden")
		}
		if m.Target == botHomeMount {
			count++
			if binding == nil || m.Type != "volume" || m.Source != db.botStorage.Volume || m.ReadOnly || m.VolumeOptions == nil || m.VolumeOptions.Subpath != expected {
				return fmt.Errorf("sandbox/docker: conflicting Bot public mount")
			}
		}
		if binding != nil && m.Source == db.botStorage.Volume && m.Target != botHomeMount {
			return fmt.Errorf("sandbox/docker: shared root alias forbidden")
		}
	}
	if binding != nil && count != 1 {
		return fmt.Errorf("sandbox/docker: missing Bot public mount")
	}
	return nil
}

// Mount after composition, never below the overlay before it is mounted. Both
// source and target are fixed; reject symlink targets and mismatched existing
// mounts. The retained Bot files are presented at /workspace exactly like a
// Chat session workspace; /root (HOME) is an ordinary overlay directory that
// persists in the upper layer. The separate volume never enters the
// upper-layer capture or run-volume destruction path.
func botHomeMountScript() string {
	return strings.Join([]string{
		"set -eu",
		"exec 9>/run/astonish-bot-home.lock",
		"flock -x 9",
		"mountpoint -q " + botHomeMount,
		"mountpoint -q /sandbox/rootfs",
		"test -x /sandbox/rootfs/bin/sh",
		"test ! -L " + botWorkspaceTarget,
		"mkdir -p " + botWorkspaceTarget,
		"if mountpoint -q " + botWorkspaceTarget + "; then",
		"  test \"$(stat -c '%d:%i' " + botWorkspaceTarget + ")\" = \"$(stat -c '%d:%i' " + botHomeMount + ")\"",
		"else",
		"  chmod 0700 " + botHomeMount,
		"  mount --bind " + botHomeMount + " " + botWorkspaceTarget,
		"fi",
	}, "\n")
}

// botWorkspaceTarget is the composed-rootfs path of the Bot's /workspace.
const botWorkspaceTarget = "/sandbox/rootfs" + sandbox.DefaultSessionWorkspaceMount

func (db *DockerBackend) prepareBotHomeExec(ctx context.Context, id string) error {
	m, err := db.readSessionMetadata(id)
	if err != nil {
		return err
	}
	if m == nil || m.BotHome == nil {
		return nil
	}
	if err := db.validateBotHome(ctx, m.BotHome); err != nil {
		return err
	}
	if err := db.validateBotHomeContainer(ctx, id, m.BotHome); err != nil {
		return err
	}
	_, err = runDocker(ctx, db.cfg.ContainerRuntimePath, "exec", containerName(id), "/bin/sh", "-c", botHomeMountScript())
	if err != nil {
		return fmt.Errorf("sandbox/docker: bot home mount not ready: %w", err)
	}
	return nil
}
