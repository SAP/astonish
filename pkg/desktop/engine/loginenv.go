package engine

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// loginEnvMarker separates login-shell banners from the env dump.
const loginEnvMarker = "\x1e__ASTONISH_ENV__\x1e"

// loginEnvTimeout bounds the one-time login shell run.
const loginEnvTimeout = 10 * time.Second

var (
	loginEnvOnce  sync.Once
	loginEnvCache []string
	// loginEnvSource computes the login environment; tests replace it.
	loginEnvSource = resolveLoginEnv
)

// LoginEnv returns the user's login-shell environment, resolved once per
// engine process. An app opened from Finder inherits launchd's minimal PATH;
// the terminal, git, port scanning, `open` and session children use this
// environment instead so they see the same tools as the user's own terminal.
// Any failure falls back to the engine's own environment.
func LoginEnv(ctx context.Context) []string {
	loginEnvOnce.Do(func() {
		env := loginEnvSource(ctx)
		if len(env) == 0 {
			env = os.Environ()
		}
		loginEnvCache = mergeOwnEnv(env, os.Environ())
	})
	return append([]string(nil), loginEnvCache...)
}

// mergeOwnEnv keeps the engine's own Astonish settings on top of the login
// environment: variables the login shell does not set are added, and
// XDG_CONFIG_HOME / ASTONISH_* always come from the engine, so an isolated
// config directory (tests, smoke runs) is never swapped for the user's.
func mergeOwnEnv(login, own []string) []string {
	// The probe ran in a temp directory: its working-directory variables
	// describe that probe, not the children's folders.
	probe := map[string]bool{"PWD": true, "OLDPWD": true, "SHLVL": true, "_": true}
	kept := login[:0:0]
	for _, kv := range login {
		if eq := strings.IndexByte(kv, '='); eq > 0 && probe[kv[:eq]] {
			continue
		}
		kept = append(kept, kv)
	}
	login = kept
	have := map[string]bool{}
	for _, kv := range login {
		if eq := strings.IndexByte(kv, '='); eq > 0 {
			have[kv[:eq]] = true
		}
	}
	var add []string
	for _, kv := range own {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		k := kv[:eq]
		if probe[k] {
			continue
		}
		if !have[k] || k == "XDG_CONFIG_HOME" || strings.HasPrefix(k, "ASTONISH_") {
			add = append(add, kv)
		}
	}
	return withEnv(login, add...)
}

// loginShell is the user's shell: $SHELL, else the platform default.
func loginShell() string {
	if sh := os.Getenv("SHELL"); sh != "" {
		return sh
	}
	if runtime.GOOS == "darwin" {
		return "/bin/zsh"
	}
	return "/bin/sh"
}

func resolveLoginEnv(ctx context.Context) []string {
	if runtime.GOOS == "windows" {
		return os.Environ()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loginEnvTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, loginShell(), "-l", "-c", `printf '\036__ASTONISH_ENV__\036'; env -0`)
	cmd.Stdin = nil
	cmd.Dir = os.TempDir()
	out, err := cmd.Output()
	if err != nil {
		return os.Environ()
	}
	env := parseLoginEnv(out)
	if len(env) == 0 {
		return os.Environ()
	}
	return env
}

// parseLoginEnv extracts KEY=VALUE pairs from the NUL-separated `env -0`
// output that follows the marker; anything before the marker (login banners,
// motd) is ignored. It returns nil when the marker is missing.
func parseLoginEnv(out []byte) []string {
	i := bytes.LastIndex(out, []byte(loginEnvMarker))
	if i < 0 {
		return nil
	}
	var env []string
	for _, kv := range bytes.Split(out[i+len(loginEnvMarker):], []byte{0}) {
		s := string(kv)
		if eq := strings.IndexByte(s, '='); eq > 0 {
			env = append(env, s)
		}
	}
	return env
}

// withEnv returns base with each KEY=VALUE in kv set (replacing any existing
// value of KEY).
func withEnv(base []string, kv ...string) []string {
	out := make([]string, 0, len(base)+len(kv))
	override := map[string]bool{}
	for _, p := range kv {
		if eq := strings.IndexByte(p, '='); eq > 0 {
			override[p[:eq]] = true
		}
	}
	for _, p := range base {
		if eq := strings.IndexByte(p, '='); eq > 0 && override[p[:eq]] {
			continue
		}
		out = append(out, p)
	}
	return append(out, kv...)
}

// envValue returns KEY's value in env ("" when unset).
func envValue(env []string, key string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], key+"="); ok {
			return v
		}
	}
	return ""
}

// lookPathIn finds name on the PATH of env (not the engine's own PATH).
func lookPathIn(env []string, name string) (string, bool) {
	if strings.ContainsRune(name, os.PathSeparator) {
		if st, err := os.Stat(name); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return name, true
		}
		return "", false
	}
	for _, dir := range strings.Split(envValue(env, "PATH"), string(os.PathListSeparator)) {
		if dir == "" {
			continue
		}
		p := dir + string(os.PathSeparator) + name
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, true
		}
	}
	return "", false
}
