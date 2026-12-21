// Package envbuilder proves Code Cloud environments: an environment is a
// snapshot of a working session (sandbox.SessionSnapshotter); envbuilder
// boots it in a brand-new container, applies the project's secrets and
// reports what it saw (Docker, the Makefile's targets). Nothing is run.
package envbuilder

const (
	// LegacyRecipePath is the workspace-relative recipe older projects kept
	// in their repository. Only reported by the repo map.
	LegacyRecipePath = ".astonish/env.yaml"
	// LegacyStartScript is the workspace-relative start script of older
	// projects. Only reported by the repo map; nothing runs it.
	LegacyStartScript = ".astonish/start-services.sh"
)
