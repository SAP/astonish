// Package envbuilder turns a project's .astonish/env.yaml recipe into a
// clean, secret-free sandbox template layer and proves that the layer boots
// and serves the app in a brand-new container.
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
	// RecipePath is the workspace-relative location of the environment recipe.
	RecipePath = ".astonish/env.yaml"
	// StartScript is the workspace-relative default start script.
	StartScript = ".astonish/start-services.sh"

	// RecipeVersion is the only supported recipe schema version.
	RecipeVersion = 1

	defaultReadyPath    = "/"
	defaultReadyTimeout = 90
)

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
	Start      string            `yaml:"start,omitempty"` // default StartScript
	Ready      []Ready           `yaml:"ready,omitempty"`
	Env        map[string]string `yaml:"env,omitempty"` // non-secret only
}

var (
	packageNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]*$`)
	envKeyRE      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// ParseRecipe decodes and validates an env.yaml document, applying defaults.
func ParseRecipe(data []byte) (*Recipe, error) {
	var r Recipe
	if err := yaml.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("parse %s: %w", RecipePath, err)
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
		return fmt.Errorf("%s: empty recipe", RecipePath)
	}
	if r.Version != RecipeVersion {
		return fmt.Errorf("%s: unsupported version %d (want %d)", RecipePath, r.Version, RecipeVersion)
	}
	for _, p := range r.Packages {
		if !packageNameRE.MatchString(p) {
			return fmt.Errorf("%s: invalid package name %q", RecipePath, p)
		}
	}
	for i, rd := range r.Ready {
		if rd.Port < 1 || rd.Port > 65535 {
			return fmt.Errorf("%s: ready[%d]: port %d out of range 1..65535", RecipePath, i, rd.Port)
		}
		if rd.Path != "" && !strings.HasPrefix(rd.Path, "/") {
			return fmt.Errorf("%s: ready[%d]: path must start with /", RecipePath, i)
		}
		if rd.TimeoutSec < 0 {
			return fmt.Errorf("%s: ready[%d]: negative timeout", RecipePath, i)
		}
	}
	for k := range r.Env {
		if !envKeyRE.MatchString(k) {
			return fmt.Errorf("%s: invalid env key %q", RecipePath, k)
		}
		if looksSecretKey(k) {
			return fmt.Errorf("%s: env key %q looks like a secret; secrets must not be stored in env.yaml", RecipePath, k)
		}
	}
	for _, c := range append(append([]string(nil), r.Install...), r.Build...) {
		if strings.TrimSpace(c) == "" {
			return fmt.Errorf("%s: empty install/build command", RecipePath)
		}
	}
	return nil
}

func (r *Recipe) applyDefaults() {
	if r.Start == "" {
		r.Start = StartScript
	}
	for i := range r.Ready {
		if r.Ready[i].Path == "" {
			r.Ready[i].Path = defaultReadyPath
		}
		if r.Ready[i].TimeoutSec == 0 {
			r.Ready[i].TimeoutSec = defaultReadyTimeout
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
	c.Ready = append([]Ready(nil), r.Ready...)
	c.applyDefaults()
	b, err := c.Marshal()
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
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
