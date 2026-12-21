package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

// Code Cloud environment GC: env versions are sandbox templates with their
// own layers, so a project that rebuilds often would fill the disk. After
// every publish the project keeps its current version, building versions,
// the newest codeEnvKeepSuperseded non-current proven or superseded
// versions (counted together) and any version a live project session is
// pinned to; deleting a project removes all of its env templates.

const codeEnvKeepSuperseded = 2

// codeEnvTemplateStoresFn returns the platform template and layer stores the
// env templates live in (the same stores codePersistTemplateFn writes).
var codeEnvTemplateStoresFn = func() (store.SandboxTemplateStore, store.LayerStore) {
	pb := getPlatformBackend()
	if pb == nil {
		return nil, nil
	}
	return pb.SandboxTemplates(), pb.SandboxLayers()
}

// codeDeleteEnvTemplateFn deletes one env version's template (test seam).
var codeDeleteEnvTemplateFn = codeDeleteEnvTemplate

// codeDeleteEnvTemplate removes env's template row, releases its layer
// reference, removes the layer bytes once nothing references them, and drops
// the Docker alias. A template row that is already gone is not an error.
func codeDeleteEnvTemplate(ctx context.Context, backend sandbox.Backend, team string, env *store.CodeEnvVersion) error {
	if env == nil || env.TemplateSlug == "" {
		return nil
	}
	templates, layers := codeEnvTemplateStoresFn()
	if templates != nil && layers != nil {
		layer, err := deleteTemplateRowWith(ctx, store.SandboxTemplateScopeTeam, team, env.TemplateSlug, templates, layers)
		if err != nil {
			return err
		}
		if backend != nil && layer != "" {
			reclaimLayerBytesWith(ctx, backend, layers, layer)
		}
	}
	if backend != nil && backend.Kind() == sandbox.BackendKindDocker {
		// The alias is a symlink named after the slug; removing it never
		// touches the content-addressed layer it points to.
		if err := backend.DeleteTemplate(ctx, env.TemplateSlug, true); err != nil {
			return fmt.Errorf("remove alias %s: %w", env.TemplateSlug, err)
		}
	}
	return nil
}

// codeEnvInUse reports whether a project session that still exists is pinned
// to version. Unknown session state counts as in use (fail safe).
func codeEnvInUse(ctx context.Context, ps store.CodeProjectStore, pool sandbox.ToolNodePool, org, team, projectID string, version int) bool {
	bindings, err := ps.ListBindings(ctx, projectID)
	if err != nil {
		return true
	}
	for _, b := range bindings {
		if b.Role != store.CodeSessionProject || b.EnvVersion != version {
			continue
		}
		if pool == nil || pool.GetBackend() == nil {
			return true
		}
		if org != "" || team != "" {
			pool.SetSessionScope(b.SessionID, org, team)
		}
		state, err := pool.GetBackend().SessionState(ctx, b.SessionID)
		if err != nil || state != sandbox.SessionStateGone {
			return true
		}
	}
	return false
}

// codeGCEnvs deletes the env versions of p that retention no longer keeps.
// Best effort: failures are logged and never fail the publish.
func codeGCEnvs(ctx context.Context, j *codeJob, p *store.CodeProject) {
	envs, err := j.store.ListEnvVersions(ctx, p.ID)
	if err != nil {
		slog.Warn("code env gc: list versions", "project", p.ID, "error", err)
		return
	}
	sort.Slice(envs, func(a, b int) bool { return envs[a].Version > envs[b].Version })
	kept := 0
	for _, env := range envs {
		switch {
		case env.Version == p.CurrentEnv, env.Status == store.CodeEnvBuilding:
			continue
		case (env.Status == store.CodeEnvProven || env.Status == store.CodeEnvSuperseded) && kept < codeEnvKeepSuperseded:
			// An unpublished proven version shares the budget with
			// superseded ones so it is not kept forever.
			kept++
			continue
		}
		if codeEnvInUse(ctx, j.store, j.pool, j.org, j.team, p.ID, env.Version) {
			continue
		}
		var raw sandbox.Backend
		if j.pool != nil {
			raw = j.pool.GetBackend()
		}
		if err := codeDeleteEnvTemplateFn(ctx, raw, j.team, env); err != nil {
			slog.Warn("code env gc: delete template", "project", p.ID, "version", env.Version, "error", err)
			continue
		}
		if err := j.store.DeleteEnvVersion(ctx, p.ID, env.Version); err != nil && !errors.Is(err, store.ErrCodeEnvVersionNotFound) {
			slog.Warn("code env gc: delete version", "project", p.ID, "version", env.Version, "error", err)
			continue
		}
		slog.Info(fmt.Sprintf("code env gc: deleted Env v%d of %s", env.Version, p.Slug))
	}
}

// codeDeleteProjectEnvs removes every env template of a project being
// deleted. It stops at the first failure so the project row (and the
// record of what is left) stays.
func codeDeleteProjectEnvs(ctx context.Context, ps store.CodeProjectStore, backend sandbox.Backend, team string, projectID string) error {
	envs, err := ps.ListEnvVersions(ctx, projectID)
	if err != nil {
		return err
	}
	for _, env := range envs {
		if err := codeDeleteEnvTemplateFn(ctx, backend, team, env); err != nil {
			slog.Warn("code project delete: env template", "project", projectID, "version", env.Version, "error", err)
			return fmt.Errorf("Could not remove environment Env v%d; try again", env.Version)
		}
		if err := ps.DeleteEnvVersion(ctx, projectID, env.Version); err != nil && !errors.Is(err, store.ErrCodeEnvVersionNotFound) {
			return fmt.Errorf("Could not remove environment Env v%d; try again", env.Version)
		}
	}
	return nil
}

func init() { codeAfterPublishFn = codeGCEnvs }
