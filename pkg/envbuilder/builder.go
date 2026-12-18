package envbuilder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/SAP/astonish/pkg/sandbox"
)

// Backend is the sandbox backend envbuilder composes.
type Backend = sandbox.Backend

// Step names reported in StepError and log callbacks.
const (
	StepCreate   = "create"
	StepClone    = "clone"
	StepPackages = "packages"
	StepInstall  = "install"
	StepBuild    = "build"
	StepScan     = "secret-scan"
	StepCleanup  = "cleanup"
	StepCapture  = "capture"
	StepStart    = "start"
	StepReady    = "ready"
	StepVerify   = "verify"
	StepSmoke    = "smoke"
	StepTest     = "test"
)

const (
	// PurposeLabel is the sandbox label key used to tag builder/prover sessions.
	PurposeLabel = "astonish.io/purpose"
	// TemplateSlugLabel, when set in Options.Labels, is used as the layer
	// alias name on backends that support AliasLayer (Docker).
	TemplateSlugLabel = "astonish.io/template-slug"

	srcBundlePath  = "/tmp/astonish-src.bundle"
	scanPatPath    = "/tmp/astonish-scan.pat"
	startLogPath   = "/tmp/astonish-start-services.log"
	stepTimeout    = 20 * time.Minute
	tailMaxLines   = 40
	tailMaxBytes   = 4096
	redactedMarker = "[REDACTED]"
)

// Options configures Build and Prove.
type Options struct {
	Backend      sandbox.Backend
	BaseChain    []string // default ["@base"]
	Image        string
	Workspace    string // absolute workspace path inside the sandbox
	BundlePath   string // daemon-local git bundle file (Build only)
	RepoHTTPSURL string // origin URL without any credential
	Recipe       *Recipe
	Forbidden    []string // substrings (tokens) that must never appear
	Labels       map[string]string
	Log          func(step, line string)
	OrgSlug      string
	TeamSlug     string
	// Limits sizes the builder and prover sessions (Code Cloud per-project
	// resources). Zero fields use the backend default.
	Limits sandbox.ResourceLimits
	// RecipeDir is where Build writes env.yaml and start-services.sh into
	// the layer (outside the workspace). Default RecipeDirFor(Workspace).
	RecipeDir string
	// StartScript is the start script content baked into RecipeDir.
	StartScript string
	// Secrets are pushed into the prover session only. Build never reads
	// them: environment layers must never contain secrets.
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

// BuildResult is the outcome of a successful Build.
type BuildResult struct {
	Artifact *sandbox.TemplateArtifact
	Chain    []string // BaseChain + LayerID
	Log      string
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

// aliaser is implemented by backends (Docker) that can name a layer.
type aliaser interface {
	AliasLayer(name, layerID string) error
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

func (o Options) validate(needBundle bool) error {
	if o.Backend == nil {
		return errors.New("envbuilder: backend is required")
	}
	if o.Recipe == nil {
		return errors.New("envbuilder: recipe is required")
	}
	if err := o.Recipe.Validate(); err != nil {
		return err
	}
	if !path.IsAbs(o.Workspace) || path.Clean(o.Workspace) == "/" {
		return errors.New("envbuilder: workspace must be an absolute, non-root path")
	}
	if needBundle && o.BundlePath == "" {
		return errors.New("envbuilder: bundle path is required")
	}
	if o.RepoHTTPSURL != "" && containsForbidden(o.RepoHTTPSURL, o.Forbidden) {
		return errors.New("envbuilder: repository URL must not contain credentials")
	}
	return nil
}

func (o Options) baseChain() []string {
	if len(o.BaseChain) == 0 {
		return []string{sandbox.BaseTemplateID}
	}
	return append([]string(nil), o.BaseChain...)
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

// Build creates a clean builder session from the base chain, clones the
// bundle into the workspace, runs packages/install/build, scans for secrets
// (fail closed), cleans up, captures the session as a template layer and
// destroys the builder. On failure the returned BuildResult (if non-nil)
// carries the scrubbed log.
func Build(ctx context.Context, o Options) (*BuildResult, error) {
	if err := o.validate(true); err != nil {
		return nil, err
	}
	base := o.baseChain()
	r := &runner{o: o, id: sandbox.EnvBuilderSessionPrefix + uuid.NewString()}
	fail := func(err error) (*BuildResult, error) {
		return &BuildResult{Log: r.String()}, err
	}

	defer func() {
		dctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_ = o.Backend.DestroySession(dctx, r.id)
	}()
	if err := o.startSession(ctx, r, r.id, base, "code-env-builder"); err != nil {
		return fail(err)
	}

	f, err := os.Open(o.BundlePath)
	if err != nil {
		return fail(fmt.Errorf("envbuilder: open bundle: %w", err))
	}
	err = o.Backend.PushFile(ctx, r.id, srcBundlePath, f, 0o600)
	f.Close()
	if err != nil {
		return fail(fmt.Errorf("envbuilder: push bundle: %s", r.scrub(err.Error())))
	}

	ws := o.Workspace
	// (1) clone
	clone := fmt.Sprintf("mkdir -p %s && git clone %s %s", shq(path.Dir(ws)), srcBundlePath, shq(ws))
	if o.RepoHTTPSURL != "" {
		clone += fmt.Sprintf(" && git -C %s remote set-url origin %s", shq(ws), shq(o.RepoHTTPSURL))
	} else {
		clone += fmt.Sprintf(" && git -C %s remote remove origin", shq(ws))
	}
	clone += " && rm -f " + srcBundlePath
	if _, err := r.mustExec(ctx, StepClone, clone); err != nil {
		return fail(err)
	}
	// (1a) the recipe dir: env.yaml and the start script, outside the repo,
	// captured with the layer so sessions and proofs run the same script.
	if err := writeRecipeDir(ctx, r); err != nil {
		return fail(err)
	}

	// (1b) nested Docker: install the engine into this layer and start it so
	// install/build commands may use it. Its data stays on the builder's
	// Docker volume and is never captured.
	if o.Recipe.RequiresDocker() {
		if err := prepareDocker(ctx, r); err != nil {
			return fail(err)
		}
		if _, err := r.mustExec(ctx, StepDocker, DockerInstallScript()); err != nil {
			return fail(err)
		}
		if _, err := r.mustExec(ctx, StepDocker, DockerUpPath); err != nil {
			return fail(err)
		}
	}

	// (2) apt packages
	if len(o.Recipe.Packages) > 0 {
		q := make([]string, len(o.Recipe.Packages))
		for i, p := range o.Recipe.Packages {
			q[i] = shq(p)
		}
		script := "export DEBIAN_FRONTEND=noninteractive; apt-get update && apt-get install -y --no-install-recommends " + strings.Join(q, " ")
		if _, err := r.mustExec(ctx, StepPackages, script); err != nil {
			return fail(err)
		}
	}

	// (3) install + build
	envPrefix := envExports(o.Recipe.Env)
	for _, c := range o.Recipe.Install {
		r.logf(StepInstall, "$ %s", c)
		if _, err := r.mustExec(ctx, StepInstall, envPrefix+"cd "+shq(ws)+" && "+c); err != nil {
			return fail(err)
		}
	}
	for _, c := range o.Recipe.Build {
		r.logf(StepBuild, "$ %s", c)
		if _, err := r.mustExec(ctx, StepBuild, envPrefix+"cd "+shq(ws)+" && "+c); err != nil {
			return fail(err)
		}
	}

	// (4) secret scan
	if err := secretScan(ctx, r); err != nil {
		return fail(err)
	}

	// (5) cleanup
	cleanup := "rm -rf /tmp/astonish-* /root/.cache/pip"
	if o.Recipe.RequiresDocker() {
		cleanup = DockerDownPath + "; " + cleanup
	}
	if _, err := r.mustExec(ctx, StepCleanup, cleanup); err != nil {
		return fail(err)
	}

	// (6) capture
	art, err := o.Backend.SaveSessionAsTemplate(ctx, r.id)
	if err != nil {
		return fail(fmt.Errorf("envbuilder: capture: %s", r.scrub(err.Error())))
	}
	if art == nil || art.LayerID == "" {
		return fail(errors.New("envbuilder: capture returned no layer"))
	}
	r.logf(StepCapture, "captured layer %s (%d bytes)", art.LayerID, art.SizeBytes)
	if slug := o.Labels[TemplateSlugLabel]; slug != "" {
		if a, ok := o.Backend.(aliaser); ok {
			if err := a.AliasLayer(slug, art.LayerID); err != nil {
				return fail(fmt.Errorf("envbuilder: alias layer: %s", r.scrub(err.Error())))
			}
			r.logf(StepCapture, "aliased layer as %s", slug)
		}
	}
	return &BuildResult{Artifact: art, Chain: append(base, art.LayerID), Log: r.String()}, nil
}

func writeRecipeDir(ctx context.Context, r *runner) error {
	dir := r.o.recipeDir()
	if _, err := r.mustExec(ctx, StepClone, "mkdir -p "+shq(dir)); err != nil {
		return err
	}
	raw, err := r.o.Recipe.Marshal()
	if err != nil {
		return fmt.Errorf("envbuilder: marshal recipe: %w", err)
	}
	if err := r.o.Backend.PushFile(ctx, r.id, path.Join(dir, RecipeFileName), strings.NewReader(string(raw)), 0o644); err != nil {
		return fmt.Errorf("envbuilder: write recipe: %s", r.scrub(err.Error()))
	}
	if strings.TrimSpace(r.o.StartScript) != "" {
		if err := r.o.Backend.PushFile(ctx, r.id, path.Join(dir, StartScriptName), strings.NewReader(r.o.StartScript), 0o755); err != nil {
			return fmt.Errorf("envbuilder: write start script: %s", r.scrub(err.Error()))
		}
	}
	r.logf(StepClone, "recipe written to %s", dir)
	return nil
}

// prepareDocker gives the runner's session its Docker data volume, or fails
// clearly when the backend cannot run Docker.
func prepareDocker(ctx context.Context, r *runner) error {
	nd, ok := sandbox.SupportsNestedDocker(r.o.Backend)
	if !ok {
		return &StepError{Step: StepDocker, ExitCode: -1, Tail: sandbox.ErrNestedDockerUnsupported.Error() + " (requires: [docker] in env.yaml)"}
	}
	if err := nd.PrepareNestedDocker(ctx, r.id); err != nil {
		return fmt.Errorf("envbuilder: prepare docker: %s", r.scrub(err.Error()))
	}
	r.logf(StepDocker, "docker data volume ready")
	return nil
}

func secretScan(ctx context.Context, r *runner) error {
	ws := shq(r.o.Workspace)
	envFind := "cd " + ws + " && find . \\( -path ./node_modules -o -path ./.git \\) -prune -o -name '.env*' ! -name '.env.example' -print | head -n 5"
	out, code, err := r.exec(ctx, StepScan, envFind, stepTimeout)
	if err != nil {
		return err
	}
	if code != 0 {
		return &StepError{Step: StepScan, ExitCode: code, Tail: out}
	}
	if strings.TrimSpace(out) != "" {
		return &StepError{Step: StepScan, ExitCode: 1, Tail: "secret scan: .env files present: " + strings.Join(strings.Fields(out), ", ")}
	}

	var pats []string
	for _, s := range r.o.Forbidden {
		if s = strings.TrimSpace(s); s != "" && !strings.ContainsAny(s, "\n\r") {
			pats = append(pats, s)
		}
	}
	if len(pats) > 0 {
		// The secrets travel only as a pushed pattern file; never in argv.
		if err := r.o.Backend.PushFile(ctx, r.id, scanPatPath, strings.NewReader(strings.Join(pats, "\n")+"\n"), 0o600); err != nil {
			return fmt.Errorf("envbuilder: secret scan: push patterns: %s", r.scrub(err.Error()))
		}
		script := "trap 'rm -f " + scanPatPath + "' EXIT; " +
			"grep -rIlF --exclude-dir=node_modules --exclude-dir=.git --exclude-dir=proc --exclude-dir=sys -f " + scanPatPath + " " +
			ws + " " + shq(path.Join(r.o.Workspace, ".git", "config")) + " /root /etc /tmp 2>/dev/null | grep -vxF " + scanPatPath + " | head -n 3"
		out, code, err := r.exec(ctx, StepScan, script, stepTimeout)
		if err != nil {
			return err
		}
		if code != 0 {
			return &StepError{Step: StepScan, ExitCode: code, Tail: out}
		}
		if strings.TrimSpace(out) != "" {
			return &StepError{Step: StepScan, ExitCode: 1, Tail: "secret scan: credential material found in: " + strings.Join(strings.Fields(out), ", ")}
		}
	}
	r.logf(StepScan, "secret scan clean")
	return nil
}

// ProofResult is the outcome of ProveWith.
type ProofResult struct {
	// Log is the scrubbed proof log.
	Log string
	// TestBaseline is "exit <code>\n<output tail>" of the recipe's test
	// command, or "" when no test command is declared.
	TestBaseline string
}

// Prove boots a fresh session from chain, runs the start script and waits
// for every Ready check to answer HTTP < 500. With no Ready checks the proof
// is that the workspace is a git checkout. Returns the scrubbed log. It is
// ProveWith without the test baseline.
func Prove(ctx context.Context, o Options, chain []string) (string, error) {
	res, err := ProveWith(ctx, o, chain)
	return res.Log, err
}

// ProveWith is Prove plus the recipe's smoke checks (which fail the proof)
// and test command (whose result is only recorded as TestBaseline).
func ProveWith(ctx context.Context, o Options, chain []string) (ProofResult, error) {
	if err := o.validate(false); err != nil {
		return ProofResult{}, err
	}
	if len(chain) == 0 {
		return ProofResult{}, errors.New("envbuilder: prove: empty layer chain")
	}
	// The prover scrubs pushed secret values from every log line.
	o.Forbidden = append(append([]string(nil), o.Forbidden...), o.Secrets.SecretValues()...)
	r := &runner{o: o, id: sandbox.EnvProverSessionPrefix + uuid.NewString()}
	var res ProofResult
	done := func(err error) (ProofResult, error) {
		res.Log = r.String()
		return res, err
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_ = o.Backend.DestroySession(dctx, r.id)
	}()
	if err := o.startSession(ctx, r, r.id, append([]string(nil), chain...), "code-env-prover"); err != nil {
		return done(err)
	}
	if o.Recipe.RequiresDocker() {
		if err := prepareDocker(ctx, r); err != nil {
			return done(err)
		}
		if _, err := r.mustExec(ctx, StepDocker, DockerUpPath); err != nil {
			return done(err)
		}
	}
	if o.Secrets != nil {
		err := ApplySecrets(ctx, o.Backend, r.id, o.Workspace, o.Secrets, func(script string) error {
			_, err := r.mustExec(ctx, StepStart, script)
			return err
		})
		if err != nil {
			return done(err)
		}
		r.logf(StepStart, "pushed %d secret env vars and %d files", len(o.Secrets.Env), len(o.Secrets.Files))
	}
	ws := shq(o.Workspace)

	if len(o.Recipe.Ready) == 0 {
		r.logf(StepVerify, "no ready checks declared")
		if _, err := r.mustExec(ctx, StepVerify, "test -d "+ws+" && git -C "+ws+" rev-parse HEAD"); err != nil {
			return done(err)
		}
		// Smoke checks need the services running even without ready checks.
		if len(o.Recipe.Smoke) > 0 {
			if err := startServices(ctx, r); err != nil {
				return done(err)
			}
		}
	} else {
		if err := startServices(ctx, r); err != nil {
			return done(err)
		}
		if err := readyChecks(ctx, r); err != nil {
			return done(err)
		}
	}

	if err := smokeChecks(ctx, r); err != nil {
		return done(err)
	}
	if o.Recipe.Test != "" {
		baseline, err := testBaseline(ctx, r)
		if err != nil {
			return done(err)
		}
		res.TestBaseline = baseline
	}
	return done(nil)
}

func startServices(ctx context.Context, r *runner) error {
	o := r.o
	ws := shq(o.Workspace)
	start := shq(o.startScript())
	src := "[ -r " + SecretEnvPath + " ] && . " + SecretEnvPath + "; "
	script := "cd " + ws + " && test -f " + start + " && (nohup sh -c " + shq(src+"exec sh "+o.startScript()) + " > " + startLogPath + " 2>&1 &)"
	if _, err := r.mustExec(ctx, StepStart, script); err != nil {
		var se *StepError
		if errors.As(err, &se) {
			se.Tail = strings.TrimSpace("start script " + o.startScript() + " missing or failed to launch. " + se.Tail)
		}
		return err
	}
	r.logf(StepStart, "started %s", o.startScript())
	return nil
}

func readyChecks(ctx context.Context, r *runner) error {
	for _, rd := range r.o.Recipe.Ready {
		p := rd.Path
		if p == "" {
			p = defaultReadyPath
		}
		t := rd.TimeoutSec
		if t <= 0 {
			t = defaultReadyTimeout
		}
		url := "http://127.0.0.1:" + strconv.Itoa(rd.Port) + p
		check := "deadline=$(( $(date +%s) + " + strconv.Itoa(t) + " )); " +
			"while :; do code=$(curl -s -o /dev/null -m 5 -w '%{http_code}' " + shq(url) + " 2>/dev/null || true); " +
			"case \"$code\" in ''|000|5??) ;; *) echo \"ready $code\"; exit 0;; esac; " +
			"if [ \"$(date +%s)\" -ge \"$deadline\" ]; then echo \"not ready (last status ${code:-none})\"; exit 1; fi; " +
			"sleep 1; done"
		out, code, err := r.exec(ctx, StepReady, check, time.Duration(t)*time.Second+30*time.Second)
		if err != nil {
			return err
		}
		if code != 0 {
			svc, _, _ := r.exec(ctx, StepReady, "tail -n 40 "+startLogPath+" 2>/dev/null || true", time.Minute)
			msg := fmt.Sprintf("port %d%s never became ready within %ds: %s", rd.Port, p, t, strings.TrimSpace(out))
			if svc != "" {
				msg += "\nstart-services.log:\n" + svc
			}
			return &StepError{Step: StepReady, ExitCode: code, Tail: msg}
		}
		r.logf(StepReady, "port %d%s ready", rd.Port, p)
	}
	return nil
}

// smokeChecks GETs every declared smoke URL once. The status must be < 400
// and the body must contain Expect (when set). The body match runs inside
// the sandbox so a large response is not judged on a truncated tail.
func smokeChecks(ctx context.Context, r *runner) error {
	for _, s := range r.o.Recipe.Smoke {
		p := s.Path
		if p == "" {
			p = defaultReadyPath
		}
		url := "http://127.0.0.1:" + strconv.Itoa(s.Port) + p
		script := "out=$(curl -s -m 10 -w '\\n%{http_code}' " + shq(url) + " 2>/dev/null); " +
			"code=$(printf '%s' \"$out\" | tail -n 1); " +
			"echo \"status ${code:-000}\"; "
		if s.Expect != "" {
			script += "if printf '%s' \"$out\" | sed '$d' | grep -qF -- " + shq(s.Expect) + "; then echo 'expect found'; else echo 'expect missing'; fi"
		} else {
			script += "true"
		}
		out, _, err := r.exec(ctx, StepSmoke, script, time.Minute)
		if err != nil {
			return err
		}
		status := 0
		for _, l := range strings.Split(out, "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), "status "); ok {
				status, _ = strconv.Atoi(strings.TrimSpace(v))
			}
		}
		if status == 0 || status >= 400 {
			return &StepError{Step: StepSmoke, ExitCode: 1, Tail: fmt.Sprintf("smoke %d%s: HTTP status %d", s.Port, p, status)}
		}
		if s.Expect != "" && !strings.Contains(out, "expect found") {
			return &StepError{Step: StepSmoke, ExitCode: 1, Tail: fmt.Sprintf("smoke %d%s: response does not contain %q", s.Port, p, s.Expect)}
		}
		r.logf(StepSmoke, "smoke %d%s ok", s.Port, p)
	}
	return nil
}

// testBaseline runs the recipe's test command once and records its exit
// code and output tail. A non-zero exit is not an error.
func testBaseline(ctx context.Context, r *runner) (string, error) {
	r.logf(StepTest, "$ %s", r.o.Recipe.Test)
	src := "[ -r " + SecretEnvPath + " ] && . " + SecretEnvPath + "; "
	out, code, err := r.exec(ctx, StepTest, src+envExports(r.o.Recipe.Env)+"cd "+shq(r.o.Workspace)+" && "+r.o.Recipe.Test, stepTimeout)
	if err != nil {
		return "", err
	}
	r.logf(StepTest, "test exit %d (baseline only)", code)
	return fmt.Sprintf("exit %d\n%s", code, out), nil
}

// shq single-quotes s for POSIX sh.
func shq(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func envExports(env map[string]string) string {
	if len(env) == 0 {
		return ""
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString("export " + k + "=" + shq(env[k]) + "; ")
	}
	return b.String()
}

func containsForbidden(s string, forbidden []string) bool {
	for _, f := range forbidden {
		if f != "" && strings.Contains(s, f) {
			return true
		}
	}
	return false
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
