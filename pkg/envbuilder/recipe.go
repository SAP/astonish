// Package envbuilder turns a project's environment recipe (env.yaml plus a
// start script, stored in Astonish, never in the repository) into a clean,
// secret-free sandbox template layer and proves that the layer boots and
// serves the app in a brand-new container.
package envbuilder

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// LegacyRecipePath is the workspace-relative location older projects kept
	// their recipe at. Read only for the one-time import into Astonish.
	LegacyRecipePath = ".astonish/env.yaml"
	// LegacyStartScript is the workspace-relative start script of older
	// projects (one-time import and the bootstrap fallback of old envs).
	LegacyStartScript = ".astonish/start-services.sh"

	// RecipeFileName and StartScriptName are the file names inside the
	// recipe dir (RecipeDirFor), outside the workspace.
	RecipeFileName  = "env.yaml"
	StartScriptName = "start-services.sh"

	// RecipeVersion is the only supported recipe schema version.
	RecipeVersion = 1

	defaultReadyPath    = "/"
	defaultReadyTimeout = 90
)

// RecipeDirFor returns the directory, outside the repository checkout, that
// holds a session's env.yaml and start-services.sh. Environment layers carry
// it, so sessions and proofs run the start script from there.
func RecipeDirFor(workspace string) string {
	if strings.HasPrefix(workspace, "/sandbox/") {
		return "/sandbox/.astonish/project"
	}
	return "/root/.astonish/project"
}

// Ready declares an HTTP readiness check against a port inside the sandbox.
type Ready struct {
	Port       int    `yaml:"port"`
	Path       string `yaml:"path,omitempty"`        // default "/"
	TimeoutSec int    `yaml:"timeout_sec,omitempty"` // default 90
}

// Recipe is the parsed form of .astonish/env.yaml.
type Recipe struct {
	Version    int               `yaml:"version"`
	Toolchains map[string]string `yaml:"toolchains,omitempty"`
	Packages   []string          `yaml:"packages,omitempty"` // apt packages
	Install    []string          `yaml:"install,omitempty"`
	Build      []string          `yaml:"build,omitempty"`
	// Start is deprecated and ignored: the start script lives next to the
	// recipe (RecipeDirFor). Kept so older recipes still parse.
	Start string            `yaml:"start,omitempty"`
	Ready []Ready           `yaml:"ready,omitempty"`
	Env   map[string]string `yaml:"env,omitempty"` // non-secret only
	// Test is an optional command whose result is recorded as a baseline
	// during Prove; it never fails the proof.
	Test string `yaml:"test,omitempty"`
	// Smoke declares HTTP checks run after the ready checks; any failure
	// fails the proof.
	Smoke []Smoke `yaml:"smoke,omitempty"`
	// Requires lists runtime capabilities the environment needs beyond a
	// plain container (currently only "docker").
	Requires []string `yaml:"requires,omitempty"`
}

// RecipeCapabilities are the values allowed in Recipe.Requires.
var RecipeCapabilities = map[string]bool{CapabilityDocker: true}

// Smoke is an HTTP GET against a port inside the sandbox that must answer
// with status < 400 and (when Expect is set) a body containing Expect.
type Smoke struct {
	Port   int    `yaml:"port"`
	Path   string `yaml:"path,omitempty"` // default "/"
	Expect string `yaml:"expect,omitempty"`
}

const maxSmokeExpect = 200

var (
	packageNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]*$`)
	envKeyRE      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// ParseRecipe decodes and validates an env.yaml document, applying defaults.
func ParseRecipe(data []byte) (*Recipe, error) {
	var r Recipe
	if err := yaml.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("parse env.yaml: %w", err)
	}
	if err := r.Validate(); err != nil {
		return nil, err
	}
	r.applyDefaults()
	return &r, nil
}

// Validate checks the recipe for structural and security problems.
func (r *Recipe) Validate() error {
	if r == nil {
		return fmt.Errorf("%s: empty recipe", "env.yaml")
	}
	if r.Version != RecipeVersion {
		return fmt.Errorf("%s: unsupported version %d (want %d)", "env.yaml", r.Version, RecipeVersion)
	}
	for _, c := range r.Requires {
		if !RecipeCapabilities[c] {
			return fmt.Errorf("%s: unknown requires entry %q (supported: docker)", "env.yaml", c)
		}
	}
	for _, p := range r.Packages {
		if !packageNameRE.MatchString(p) {
			return fmt.Errorf("%s: invalid package name %q", "env.yaml", p)
		}
	}
	for i, rd := range r.Ready {
		if rd.Port < 1 || rd.Port > 65535 {
			return fmt.Errorf("%s: ready[%d]: port %d out of range 1..65535", "env.yaml", i, rd.Port)
		}
		if rd.Path != "" && !strings.HasPrefix(rd.Path, "/") {
			return fmt.Errorf("%s: ready[%d]: path must start with /", "env.yaml", i)
		}
		if rd.TimeoutSec < 0 {
			return fmt.Errorf("%s: ready[%d]: negative timeout", "env.yaml", i)
		}
	}
	for i, s := range r.Smoke {
		if s.Port < 1 || s.Port > 65535 {
			return fmt.Errorf("%s: smoke[%d]: port %d out of range 1..65535", "env.yaml", i, s.Port)
		}
		if s.Path != "" && !strings.HasPrefix(s.Path, "/") {
			return fmt.Errorf("%s: smoke[%d]: path must start with /", "env.yaml", i)
		}
		if len(s.Expect) > maxSmokeExpect {
			return fmt.Errorf("%s: smoke[%d]: expect longer than %d characters", "env.yaml", i, maxSmokeExpect)
		}
	}
	for k := range r.Env {
		if !envKeyRE.MatchString(k) {
			return fmt.Errorf("%s: invalid env key %q", "env.yaml", k)
		}
		if looksSecretKey(k) {
			return fmt.Errorf("%s: env key %q looks like a secret; secrets must not be stored in env.yaml", "env.yaml", k)
		}
	}
	for _, c := range append(append([]string(nil), r.Install...), r.Build...) {
		if strings.TrimSpace(c) == "" {
			return fmt.Errorf("%s: empty install/build command", "env.yaml")
		}
	}
	return nil
}

func (r *Recipe) applyDefaults() {
	for i := range r.Ready {
		if r.Ready[i].Path == "" {
			r.Ready[i].Path = defaultReadyPath
		}
		if r.Ready[i].TimeoutSec == 0 {
			r.Ready[i].TimeoutSec = defaultReadyTimeout
		}
	}
	for i := range r.Smoke {
		if r.Smoke[i].Path == "" {
			r.Smoke[i].Path = defaultReadyPath
		}
	}
}

// Marshal renders the recipe as YAML (map keys are emitted sorted, so the
// output is canonical for a given recipe).
func (r *Recipe) Marshal() ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Hash returns the hex sha256 of the canonical (defaults-applied) marshal.
func (r *Recipe) Hash() string {
	c := *r
	c.Start = ""
	c.Ready = append([]Ready(nil), r.Ready...)
	c.Smoke = append([]Smoke(nil), r.Smoke...)
	c.applyDefaults()
	b, err := c.Marshal()
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// LockfilePaths lists the workspace-relative files whose content determines
// the installed dependencies and toolchains; a change in any of them means
// the environment should be rebuilt.
func LockfilePaths() []string {
	return []string{
		"package-lock.json", "pnpm-lock.yaml", "yarn.lock", "go.sum", "uv.lock",
		"poetry.lock", "requirements.txt", "Pipfile.lock", "Gemfile.lock",
		"Cargo.lock", "composer.lock", ".tool-versions", ".nvmrc",
		".python-version", "mise.toml",
	}
}

// LockHash returns the hex sha256 over "path\x00content\x00" for every
// present LockfilePaths entry, in order. read reports whether the path
// exists. Returns "" when no lockfile is present.
func LockHash(read func(string) ([]byte, bool)) string {
	h := sha256.New()
	found := false
	for _, p := range LockfilePaths() {
		b, ok := read(p)
		if !ok {
			continue
		}
		found = true
		h.Write([]byte(p))
		h.Write([]byte{0})
		h.Write(b)
		h.Write([]byte{0})
	}
	if !found {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// looksSecretKey is a conservative heuristic for env keys that carry secrets.
func looksSecretKey(key string) bool {
	k := strings.ToUpper(key)
	for _, s := range []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "API_KEY", "APIKEY", "AUTH", "CREDENTIAL", "PRIVATE"} {
		if strings.Contains(k, s) {
			return true
		}
	}
	return strings.HasSuffix(k, "_KEY") || k == "KEY"
}
