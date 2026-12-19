package envbuilder

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/SAP/astonish/pkg/sandbox"
)

// Prover timings; variables so tests can shorten them.
var (
	proveStartTimeout = 5 * time.Minute
	proveSettle       = 15 * time.Second
)

// ProofResult is the outcome of ProveSnapshot.
type ProofResult struct {
	// Log is the scrubbed proof log.
	Log string
	// Ports are the user ports listening after the start script ran.
	Ports []int
	// Warnings are project problems the proof observed. They never fail it.
	Warnings []string
}

// ProveSnapshot boots a fresh session from chain and checks what a new
// session would get: nested Docker (when available), the project's secrets
// and the optional start script. Project problems (a failing start script,
// a Docker engine that does not start) are recorded as warnings; only
// infrastructure errors (the session cannot boot or exec) return an error.
// The prover session is always destroyed.
func ProveSnapshot(ctx context.Context, o Options, chain []string) (ProofResult, error) {
	if err := o.validate(); err != nil {
		return ProofResult{}, err
	}
	if len(chain) == 0 {
		return ProofResult{}, errors.New("envbuilder: prove: empty layer chain")
	}
	// The prover scrubs pushed secret values from every log line.
	o.Forbidden = append(append([]string(nil), o.Forbidden...), o.Secrets.SecretValues()...)
	r := &runner{o: o, id: sandbox.EnvProverSessionPrefix + uuid.NewString()}
	var res ProofResult
	warn := func(format string, args ...any) {
		w := r.scrub(fmt.Sprintf(format, args...))
		res.Warnings = append(res.Warnings, w)
		r.logf(StepStart, "warning: %s", w)
	}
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
	if _, ok := sandbox.SupportsNestedDocker(o.Backend); ok && o.Backend.Capabilities().SupportsNestedDocker {
		if err := prepareDocker(ctx, r); err != nil {
			warn("docker: %v", err)
		} else if out, code, err := r.exec(ctx, StepDocker, DockerUpCommand(), stepTimeout); err != nil {
			return done(err)
		} else if code != 0 {
			warn("docker engine did not start (exit %d): %s", code, lastLine(out))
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
	if strings.TrimSpace(o.StartScript) == "" {
		r.logf(StepStart, "no start script")
		return done(nil)
	}
	dir := o.recipeDir()
	if _, err := r.mustExec(ctx, StepStart, "mkdir -p "+shq(dir)); err != nil {
		return done(err)
	}
	if err := o.Backend.PushFile(ctx, r.id, o.startScript(), strings.NewReader(o.StartScript), 0o755); err != nil {
		return done(fmt.Errorf("envbuilder: push start script: %s", r.scrub(err.Error())))
	}
	src := "[ -r " + SecretEnvPath + " ] && . " + SecretEnvPath + "; "
	script := src + "cd " + shq(o.Workspace) + " 2>/dev/null || cd /; sh " + shq(o.startScript()) + " > " + startLogPath + " 2>&1; rc=$?; tail -n 40 " + startLogPath + "; exit $rc"
	r.logf(StepStart, "$ sh %s", o.startScript())
	_, code, err := r.exec(ctx, StepStart, script, proveStartTimeout)
	if err != nil {
		if ctx.Err() != nil {
			return done(ctx.Err())
		}
		// A start script that never returns (a foreground server) is a
		// project problem, not an infrastructure failure.
		warn("start script did not finish within %s", proveStartTimeout)
		code = 0
	}
	if code != 0 {
		warn("start script exited %d", code)
	} else {
		r.logf(StepStart, "start script exited 0")
	}
	if proveSettle > 0 {
		select {
		case <-ctx.Done():
			return done(ctx.Err())
		case <-time.After(proveSettle):
		}
	}
	ports, err := ListeningPorts(ctx, o.Backend, r.id)
	if err != nil {
		warn("could not list listening ports: %v", err)
		return done(nil)
	}
	res.Ports = ports
	if len(ports) == 0 {
		r.logf(StepPorts, "no listening ports")
	} else {
		r.logf(StepPorts, "listening ports: %s", joinInts(ports))
	}
	return done(nil)
}

// ListeningPorts returns the user-facing TCP ports listening in a session
// (LISTEN sockets from /proc/net/tcp{,6}; ports < 1024 except 80 and the
// sandbox's own infrastructure ports are dropped).
func ListeningPorts(ctx context.Context, b sandbox.Backend, sessionID string) ([]int, error) {
	cctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	res, err := b.Exec(cctx, sessionID, sandbox.ExecSpec{Command: []string{"sh", "-c", "cat /proc/net/tcp /proc/net/tcp6 2>/dev/null"}})
	if err != nil {
		return nil, err
	}
	var out []int
	for _, p := range parseListening(string(res.Stdout)) {
		if !reservedPort(p) {
			out = append(out, p)
		}
	}
	return out, nil
}

func parseListening(raw string) []int {
	seen := map[int]bool{}
	sc := bufio.NewScanner(strings.NewReader(raw))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 4 || f[3] != "0A" {
			continue
		}
		i := strings.LastIndex(f[1], ":")
		if i < 0 {
			continue
		}
		p, err := strconv.ParseUint(f[1][i+1:], 16, 16)
		if err != nil || p == 0 {
			continue
		}
		seen[int(p)] = true
	}
	out := make([]int, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

func reservedPort(p int) bool {
	switch {
	case p == 80:
		return false
	case p < 1024:
		return true
	case p >= 5900 && p <= 5999:
		return true
	}
	switch p {
	case 6080, 6901, 9222, 9223, 9394:
		return true
	}
	return false
}

func joinInts(v []int) string {
	s := make([]string, len(v))
	for i, n := range v {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ", ")
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}
