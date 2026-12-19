// Package envbuilder proves Code Cloud environments: an environment is a
// snapshot of a working session (sandbox.SessionSnapshotter); envbuilder
// boots it in a brand-new container, applies the project's secrets, runs
// the optional start script and reports what it saw.
package envbuilder

import "strings"

const (
	// LegacyRecipePath is the workspace-relative recipe older projects kept
	// in their repository. Only reported by the repo map.
	LegacyRecipePath = ".astonish/env.yaml"
	// LegacyStartScript is the workspace-relative start script of older
	// projects (one-time import and the bootstrap fallback of old envs).
	LegacyStartScript = ".astonish/start-services.sh"

	// RecipeFileName is the legacy env.yaml name inside the recipe dir;
	// StartScriptName is the start script there.
	RecipeFileName  = "env.yaml"
	StartScriptName = "start-services.sh"
)

// RecipeDirFor returns the directory, outside the repository checkout, that
// holds a session's start-services.sh.
func RecipeDirFor(workspace string) string {
	if strings.HasPrefix(workspace, "/sandbox/") {
		return "/sandbox/.astonish/project"
	}
	return "/root/.astonish/project"
}
