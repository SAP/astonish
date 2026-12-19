package envbuilder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
)

// Backend is the sandbox backend envbuilder composes.
type Backend = sandbox.Backend

// Step names reported in StepError and log callbacks.
const (
	StepCreate = "create"
	StepStart  = "start"
	StepPorts  = "ports"
)

const (
	// PurposeLabel is the sandbox label key used to tag builder/prover sessions.
	PurposeLabel = "astonish.io/purpose"
	// TemplateSlugLabel, when set in Options.Labels, is used as the layer
	// alias name on backends that support AliasLayer (Docker).
	TemplateSlugLabel = "astonish.io/template-slug"

	startLogPath   = "/tmp/astonish-start-services.log"
	stepTimeout    = 20 * time.Minute
	tailMaxLines   = 40
	tailMaxBytes   = 4096
	redactedMarker = "[REDACTED]"
)

// Options configures ProveSnapshot.
type Options struct {
	Backend   sandbox.Backend
	Image     string
	Workspace string   // absolute workspace path inside the sandbox
	Forbidden []string // substrings (tokens) that must never appear in logs
	Labels    map[string]string
	Log       func(step, line string)
	OrgSlug   string
	TeamSlug  string
	// Limits sizes the prover session (Code Cloud per-project resources).
	// Zero fields use the backend default.
	Limits sandbox.ResourceLimits
	// RecipeDir holds the start script (outside the workspace). Default
	// RecipeDirFor(Workspace).
	RecipeDir string
	// StartScript is the project's optional start script content.
	StartScript string
	// Secrets are pushed into the prover session.
	Secrets *Secrets
}

// Secrets are values pushed into a prover session (never a builder).
type Secrets struct {
	Env   map[string]string
	Files []SecretFile
}

// SecretFile is one secret file materialized at Path with Mode.
type SecretFile struct {
	Path    string
	Content string
	Mode    os.FileMode
}

// Secret delivery paths inside a session. The env file is shell-sourceable;
// files live under SecretFilesDir and are symlinked from their declared path.
const (
	SecretDir         = "/run/astonish"
	SecretEnvPath     = "/run/astonish/secrets.env"
	SecretFilesDir    = "/run/astonish/files"
	SecretProfilePath = "/etc/profile.d/zz-astonish-secrets.sh"
)

// SecretEnvFile renders env as `export K='v'` lines (sorted).
func SecretEnvFile(env map[string]string) string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString("export " + k + "=" + shq(env[k]) + "\n")
	}
	return b.String()
}

// ParseSecretEnvFile parses what SecretEnvFile writes (`export K='v'`
// lines, with ' written as '"'"'). Malformed lines are skipped.
func ParseSecretEnvFile(data string) map[string]string {
	out := map[string]string{}
	rest := data
	for rest != "" {
		if !strings.HasPrefix(rest, "export ") {
			i := strings.IndexByte(rest, '\n')
			if i < 0 {
				break
			}
			rest = rest[i+1:]
			continue
		}
		rest = rest[len("export "):]
		eq := strings.IndexByte(rest, '=')
		if eq <= 0 || eq+1 >= len(rest) || rest[eq+1] != '\'' {
			i := strings.IndexByte(rest, '\n')
			if i < 0 {
				break
			}
			rest = rest[i+1:]
			continue
		}
		key := rest[:eq]
		rest = rest[eq+2:]
		var v strings.Builder
		ok := false
		for {
			j := strings.IndexByte(rest, '\'')
			if j < 0 {
				rest = ""
				break
			}
			v.WriteString(rest[:j])
			rest = rest[j+1:]
			if strings.HasPrefix(rest, `"'"'`) {
				v.WriteByte('\'')
				rest = rest[len(`"'"'`):]
				continue
			}
			ok = true
			break
		}
		if ok {
			out[key] = v.String()
		}
		if i := strings.IndexByte(rest, '\n'); i >= 0 {
			rest = rest[i+1:]
		} else {
			rest = ""
		}
	}
	return out
}

// SecretProfileScript sources the secret env file in login shells.
func SecretProfileScript() string {
	return "[ -r " + SecretEnvPath + " ] && . " + SecretEnvPath + "\n"
}

// SecretValues lists every value in s (for scrubbing).
func (s *Secrets) SecretValues() []string {
	if s == nil {
		return nil
	}
	var out []string
	for _, v := range s.Env {
		if v != "" {
			out = append(out, v)
		}
	}
	for _, f := range s.Files {
		for _, l := range strings.Split(f.Content, "\n") {
			if l = strings.TrimSpace(l); len(l) >= 6 {
				out = append(out, l)
			}
		}
	}
	return out
}

// ExpandHome replaces a leading ~/ with home.
func ExpandHome(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return path.Join(home, p[2:])
	}
	return p
}

// HomeFor returns the session home for a workspace (/root or /sandbox).
func HomeFor(workspace string) string {
	if strings.HasPrefix(workspace, "/sandbox/") {
		return "/sandbox"
	}
	return "/root"
}

// PushSecretsScript returns the script that prepares SecretDir; files and
// the env file are pushed separately (values never go through argv).
func prepareSecretDirScript() string {
	return "mkdir -p " + SecretFilesDir + " && chmod 700 " + SecretDir + " && rm -f " + SecretFilesDir + "/*"
}

// ApplySecrets pushes s into a running session: the env file, every file
// (under SecretFilesDir, symlinked from its declared path) and the profile
// hook. Values only travel through PushFile, never through an Exec argv.
func ApplySecrets(ctx context.Context, b sandbox.Backend, sessionID, workspace string, s *Secrets, exec func(script string) error) error {
	if s == nil {
		return nil
	}
	if err := exec(prepareSecretDirScript()); err != nil {
		return err
	}
	if err := b.PushFile(ctx, sessionID, SecretEnvPath, strings.NewReader(SecretEnvFile(s.Env)), 0o600); err != nil {
		return fmt.Errorf("push secret env: %w", err)
	}
	home := HomeFor(workspace)
	for i, f := range s.Files {
		mode := f.Mode
		if mode == 0 {
			mode = 0o600
		}
		dst := path.Join(SecretFilesDir, fmt.Sprintf("%d-%s", i, path.Base(f.Path)))
		if err := b.PushFile(ctx, sessionID, dst, strings.NewReader(f.Content), mode); err != nil {
			return fmt.Errorf("push secret file: %w", err)
		}
		target := ExpandHome(f.Path, home)
		if err := exec("mkdir -p " + shq(path.Dir(target)) + " && ln -sfn " + shq(dst) + " " + shq(target)); err != nil {
			return err
		}
	}
	if err := b.PushFile(ctx, sessionID, SecretProfilePath, strings.NewReader(SecretProfileScript()), 0o644); err != nil {
		return fmt.Errorf("push secret profile: %w", err)
	}
	return nil
}

// StepError reports a non-zero exit (or failed check) of a build/prove step.
type StepError struct {
	Step     string
	ExitCode int
	Tail     string
}

func (e *StepError) Error() string {
	msg := fmt.Sprintf("envbuilder: step %s failed (exit %d)", e.Step, e.ExitCode)
	if e.Tail != "" {
		msg += ": " + e.Tail
	}
	return msg
}

// runner wraps a backend session with scrubbed logging.
type runner struct {
	o   Options
	id  string
	mu  sync.Mutex
	log strings.Builder
}

func (r *runner) scrub(s string) string { return scrub(s, r.o.Forbidden) }

func (r *runner) logf(step, format string, args ...any) {
	line := r.scrub(fmt.Sprintf(format, args...))
	r.mu.Lock()
	fmt.Fprintf(&r.log, "[%s] %s\n", step, line)
	r.mu.Unlock()
	if r.o.Log != nil {
		r.o.Log(step, line)
	}
}

func (r *runner) logOutput(step, out string) {
	for _, l := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			r.logf(step, "%s", l)
		}
	}
}

func (r *runner) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.log.String()
}

// exec runs script via `sh -lc` and returns scrubbed combined output tail.
func (r *runner) exec(ctx context.Context, step, script string, timeout time.Duration) (string, int, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := r.o.Backend.Exec(cctx, r.id, sandbox.ExecSpec{Command: []string{"sh", "-lc", script}})
	if err != nil {
		return "", -1, fmt.Errorf("envbuilder: step %s: exec: %s", step, r.scrub(err.Error()))
	}
	out := tail(r.scrub(string(res.Stdout)+string(res.Stderr)), tailMaxLines, tailMaxBytes)
	r.logOutput(step, out)
	return out, res.ExitCode, nil
}

// mustExec runs a step and converts non-zero exits to *StepError.
func (r *runner) mustExec(ctx context.Context, step, script string) (string, error) {
	out, code, err := r.exec(ctx, step, script, stepTimeout)
	if err != nil {
		return out, err
	}
	if code != 0 {
		return out, &StepError{Step: step, ExitCode: code, Tail: out}
	}
	return out, nil
}

func (o Options) validate() error {
	if o.Backend == nil {
		return errors.New("envbuilder: backend is required")
	}
	if !path.IsAbs(o.Workspace) || path.Clean(o.Workspace) == "/" {
		return errors.New("envbuilder: workspace must be an absolute, non-root path")
	}
	return nil
}

func (o Options) labels(purpose string) map[string]string {
	l := make(map[string]string, len(o.Labels)+1)
	for k, v := range o.Labels {
		l[k] = v
	}
	l[PurposeLabel] = purpose
	return l
}

func (o Options) recipeDir() string {
	if o.RecipeDir != "" {
		return o.RecipeDir
	}
	return RecipeDirFor(o.Workspace)
}

func (o Options) startScript() string {
	return path.Join(o.recipeDir(), StartScriptName)
}

func (o Options) startSession(ctx context.Context, r *runner, id string, chain []string, purpose string) error {
	_, err := o.Backend.CreateSession(ctx, sandbox.SessionSpec{
		SessionID:  id,
		Type:       sandbox.SessionTypeChat,
		LayerChain: chain,
		Image:      o.Image,
		OrgSlug:    o.OrgSlug,
		TeamSlug:   o.TeamSlug,
		Labels:     o.labels(purpose),
		Limits:     o.Limits,
	})
	if err != nil {
		return fmt.Errorf("envbuilder: create session: %s", r.scrub(err.Error()))
	}
	// Backends may create stopped sessions (Docker); start is a no-op when
	// the session already runs.
	if err := o.Backend.StartSession(ctx, id); err != nil {
		return fmt.Errorf("envbuilder: start session: %s", r.scrub(err.Error()))
	}
	if err := o.Backend.WaitForSessionReady(ctx, id); err != nil {
		return fmt.Errorf("envbuilder: wait for session ready: %s", r.scrub(err.Error()))
	}
	r.logf(StepCreate, "session %s ready (chain %s)", id, strings.Join(chain, ","))
	return nil
}

// prepareDocker gives the runner's session its Docker data volume, or fails
// clearly when the backend cannot run Docker.
func prepareDocker(ctx context.Context, r *runner) error {
	nd, ok := sandbox.SupportsNestedDocker(r.o.Backend)
	if !ok {
		return &StepError{Step: StepDocker, ExitCode: -1, Tail: sandbox.ErrNestedDockerUnsupported.Error()}
	}
	if err := nd.PrepareNestedDocker(ctx, r.id); err != nil {
		return fmt.Errorf("envbuilder: prepare docker: %s", r.scrub(err.Error()))
	}
	r.logf(StepDocker, "docker data volume ready")
	return nil
}

// shq single-quotes s for POSIX sh.
func shq(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func scrub(s string, forbidden []string) string {
	for _, f := range forbidden {
		if f != "" {
			s = strings.ReplaceAll(s, f, redactedMarker)
		}
	}
	return s
}

func tail(s string, maxLines, maxBytes int) string {
	s = strings.TrimRight(s, "\n")
	lines := strings.Split(s, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	out := strings.Join(lines, "\n")
	if len(out) > maxBytes {
		out = out[len(out)-maxBytes:]
	}
	return out
}
