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

// ProofResult is the outcome of ProveSnapshot.
type ProofResult struct {
	// Log is the scrubbed proof log.
	Log string
	// Ports is legacy (nothing runs during the proof); always empty.
	Ports []int
	// Warnings are project problems the proof observed. They never fail it.
	Warnings []string
}

// ProveSnapshot boots a fresh session from chain and checks what a new
// session would get: nested Docker (when available), the project's secrets
// and the workspace Makefile's targets. Nothing is built or run. Project
// problems (a Docker engine that does not start) are recorded as warnings;
// only infrastructure errors (the session cannot boot or exec) return an
// error. The prover session is always destroyed.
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
	// Nothing is run: report what the Services tab will offer.
	r.logf(StepStart, "%s", makefileSummary(ctx, r, o.Workspace))
	return done(nil)
}

// makeCountScript prints the workspace Makefile's target count, "none" when
// there is no Makefile, or "nomake" when make is not installed.
func makeCountScript(ws string) string {
	return "cd " + shq(ws) + " 2>/dev/null || { echo none; exit 0; }; f=''; for c in GNUmakefile makefile Makefile; do [ -f \"$c\" ] && { f=\"$c\"; break; }; done; " +
		"[ -n \"$f\" ] || { echo none; exit 0; }; command -v make >/dev/null 2>&1 || { echo nomake; exit 0; }; " +
		"make -pRrq -f \"$f\" : 2>/dev/null | sed -n '/^# Files/,/^# Finished/p' | grep -E '^[A-Za-z0-9_][A-Za-z0-9_.-]*:' | grep -vE '^(Makefile|makefile|GNUmakefile):' | sort -u | wc -l"
}

// makefileSummary is the proof log line about the workspace Makefile.
func makefileSummary(ctx context.Context, r *runner, ws string) string {
	out, code, err := r.exec(ctx, StepStart, makeCountScript(ws), time.Minute)
	if err != nil || code != 0 {
		return "makefile: could not be read"
	}
	switch v := strings.TrimSpace(lastLine(out)); v {
	case "none":
		return "no Makefile"
	case "nomake":
		return "makefile: found, but make is not installed"
	default:
		if n, err := strconv.Atoi(v); err == nil {
			return fmt.Sprintf("makefile: %d targets", n)
		}
		return "makefile: could not be read"
	}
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

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}
