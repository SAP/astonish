package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/SAP/astonish/pkg/sandbox"
)

// Git transport for Code Cloud publishing.
//
// Security model: the GitHub token never enters a container. Inside the
// session container Astonish only commits (no credentials) and writes a
// git bundle, which is pulled to the daemon host. All authenticated git
// traffic happens on the host via a one-shot GIT_ASKPASS helper living in
// a 0700 temp dir; the token is only ever present in the environment of
// the child git process (ASTONISH_GIT_PASSWORD), never in a URL, git
// config or argv.

const (
	codePublishBundlePath = "/tmp/astonish-publish.bundle"
	codeEnvTrackedExit    = 3
	codeGitErrTailBytes   = 2048
)

var (
	codeHostGitOnce sync.Once
	codeHostGitBin  string
	codeHostGitErr  error

	codeBundleDirOnce sync.Once
	codeBundleDir     string
	codeBundleDirErr  error

	codeHexSHARe = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

// codeHostGitPath returns the host git binary or an error when git is not
// installed on the daemon host.
func codeHostGitPath() (string, error) {
	codeHostGitOnce.Do(func() {
		p, err := exec.LookPath("git")
		if err != nil {
			codeHostGitErr = errors.New("git is required on the Astonish server to publish")
			return
		}
		codeHostGitBin = p
	})
	return codeHostGitBin, codeHostGitErr
}

// codeBundleTempFile creates a host temp file for a bundle inside a shared
// 0700 directory. The caller owns the file and removes it with os.Remove.
func codeBundleTempFile() (*os.File, error) {
	codeBundleDirOnce.Do(func() {
		codeBundleDir, codeBundleDirErr = os.MkdirTemp("", "astonish-code-bundles-")
		if codeBundleDirErr == nil {
			codeBundleDirErr = os.Chmod(codeBundleDir, 0o700)
		}
	})
	if codeBundleDirErr != nil {
		return nil, fmt.Errorf("create bundle dir: %w", codeBundleDirErr)
	}
	if _, err := os.Stat(codeBundleDir); err != nil {
		// Recreate if the temp dir was cleaned up underneath us.
		if mkErr := os.MkdirAll(codeBundleDir, 0o700); mkErr != nil {
			return nil, fmt.Errorf("create bundle dir: %w", mkErr)
		}
	}
	return os.CreateTemp(codeBundleDir, "bundle-*.bundle")
}

// codeCommitScript renders the in-container commit + bundle script.
func codeCommitScript(ws, authorName, authorEmail, message string) string {
	var b strings.Builder
	b.WriteString("set -e\n")
	b.WriteString("cd " + shellQuote(ws) + "\n")
	b.WriteString("if [ ! -d .git ]; then git init -q -b main 2>/dev/null || { git init -q && git symbolic-ref HEAD refs/heads/main; }; fi\n")
	b.WriteString("if ! git rev-parse -q --verify HEAD >/dev/null 2>&1; then git symbolic-ref HEAD refs/heads/main; fi\n")
	b.WriteString("if [ ! -f .gitignore ]; then printf '%s\\n' 'node_modules/' '.codegraph/' 'dist/' 'build/' '.venv/' '__pycache__/' '*.log' '.env' '.env.*' '!.env.example' > .gitignore; fi\n")
	b.WriteString("git add -A\n")
	b.WriteString("if git diff --cached --name-only | grep -E '(^|/)\\.env($|\\.)' | grep -v '\\.env\\.example$' >&2; then echo ASTONISH_ENV_TRACKED >&2; exit 3; fi\n")
	b.WriteString("git -c user.name=" + shellQuote(authorName) + " -c user.email=" + shellQuote(authorEmail) +
		" -c commit.gpgsign=false commit -q --allow-empty -m " + shellQuote(message) + "\n")
	b.WriteString("if [ \"$(git symbolic-ref --short HEAD 2>/dev/null)\" != main ]; then git branch -f main HEAD; fi\n")
	b.WriteString("git rev-parse HEAD\n")
	b.WriteString("rm -f " + codePublishBundlePath + "\n")
	b.WriteString("git bundle create -q " + codePublishBundlePath + " HEAD main >/dev/null 2>&1 || git bundle create " + codePublishBundlePath + " HEAD main\n")
	return b.String()
}

// codeCommitAndBundle commits the workspace inside the container (no
// credentials) and pulls a bundle to a host temp file. Returns the host
// bundle path (caller removes it with os.Remove) and the HEAD sha.
func codeCommitAndBundle(ctx context.Context, backend sandbox.Backend, sessionID, ws, authorName, authorEmail, message string) (bundlePath string, commitSHA string, err error) {
	if backend == nil {
		return "", "", errors.New("sandbox backend not available")
	}
	if strings.TrimSpace(ws) == "" {
		return "", "", errors.New("workspace path is required")
	}
	if authorName == "" {
		authorName = "Astonish"
	}
	if authorEmail == "" {
		authorEmail = "astonish@users.noreply.github.com"
	}
	if message == "" {
		message = "Publish from Astonish"
	}
	res, err := backend.Exec(ctx, sessionID, sandbox.ExecSpec{
		Command: []string{"sh", "-lc", codeCommitScript(ws, authorName, authorEmail, message)},
	})
	if err != nil {
		return "", "", fmt.Errorf("commit workspace: %w", err)
	}
	if res.ExitCode == codeEnvTrackedExit {
		return "", "", errors.New("refusing to publish: .env files would be committed")
	}
	if res.ExitCode != 0 {
		return "", "", fmt.Errorf("commit workspace failed (exit %d): %s", res.ExitCode, codeTail(res.Stderr, res.Stdout))
	}
	for _, line := range strings.Split(string(res.Stdout), "\n") {
		line = strings.TrimSpace(line)
		if codeHexSHARe.MatchString(line) {
			commitSHA = line
		}
	}
	if commitSHA == "" {
		return "", "", fmt.Errorf("commit workspace: could not determine HEAD sha: %s", codeTail(res.Stdout, nil))
	}

	defer func() {
		// Best-effort cleanup of the in-container bundle.
		_, _ = backend.Exec(context.WithoutCancel(ctx), sessionID, sandbox.ExecSpec{
			Command: []string{"rm", "-f", codePublishBundlePath},
		})
	}()
	bundlePath, err = codePullBundle(ctx, backend, sessionID, codePublishBundlePath)
	if err != nil {
		return "", "", err
	}
	return bundlePath, commitSHA, nil
}

// codePullBundle copies a bundle file out of the container into a host temp
// file (caller removes it with os.Remove).
func codePullBundle(ctx context.Context, backend sandbox.Backend, sessionID, remotePath string) (string, error) {
	rc, err := backend.PullFile(ctx, sessionID, remotePath)
	if err != nil {
		return "", fmt.Errorf("pull bundle: %w", err)
	}
	defer rc.Close()
	f, err := codeBundleTempFile()
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(f, rc); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", fmt.Errorf("write bundle: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return "", fmt.Errorf("write bundle: %w", err)
	}
	return f.Name(), nil
}

// codeTail returns the trailing codeGitErrTailBytes of the first non-empty
// buffer, trimmed.
func codeTail(primary, fallback []byte) string {
	b := bytes.TrimSpace(primary)
	if len(b) == 0 {
		b = bytes.TrimSpace(fallback)
	}
	if len(b) > codeGitErrTailBytes {
		b = b[len(b)-codeGitErrTailBytes:]
	}
	return string(b)
}

// codeScrub replaces every occurrence of token in s with ***.
func codeScrub(s, token string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "***")
}

// codeHostGitEnv prepares an isolated git environment in a fresh 0700 temp
// dir. The returned cleanup removes the dir (and the askpass script).
type codeHostGitEnv struct {
	git string
	dir string
	// env is used for every git command; it only allows https remotes
	// (codeHostGitProtocolEnv). localEnv additionally allows the file
	// transport and is used only to clone the daemon's own bundle files.
	env      []string
	localEnv []string
	token    string
}

const codeAskpassScript = "#!/bin/sh\ncase \"$1\" in *sername*) echo x-access-token;; *) printf '%s' \"$ASTONISH_GIT_PASSWORD\";; esac\n"

func newCodeHostGitEnv(token string) (*codeHostGitEnv, func(), error) {
	git, err := codeHostGitPath()
	if err != nil {
		return nil, func() {}, err
	}
	dir, err := os.MkdirTemp("", "astonish-git-")
	if err != nil {
		return nil, func() {}, fmt.Errorf("create git temp dir: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	if err := os.Chmod(dir, 0o700); err != nil {
		cleanup()
		return nil, func() {}, fmt.Errorf("chmod git temp dir: %w", err)
	}
	askpass := filepath.Join(dir, "askpass.sh")
	if err := os.WriteFile(askpass, []byte(codeAskpassScript), 0o700); err != nil {
		cleanup()
		return nil, func() {}, fmt.Errorf("write askpass: %w", err)
	}
	env := make([]string, 0, len(os.Environ())+8)
	for _, kv := range os.Environ() {
		k := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			k = kv[:i]
		}
		if strings.HasPrefix(k, "GIT_") || k == "HOME" || k == "XDG_CONFIG_HOME" ||
			k == "ASTONISH_GIT_PASSWORD" || k == "SSH_ASKPASS" {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"HOME="+dir,
		"XDG_CONFIG_HOME="+filepath.Join(dir, ".config"),
		"GIT_ASKPASS="+askpass,
		"ASTONISH_GIT_PASSWORD="+token,
	)
	base := env
	env = append(append([]string(nil), base...), codeHostGitProtocolEnv(codeGitAllowFile)...)
	localEnv := append(append([]string(nil), base...), codeHostGitProtocolEnv(true)...)
	return &codeHostGitEnv{git: git, dir: dir, env: env, localEnv: localEnv, token: token}, cleanup, nil
}

// codeHostGitProtocolEnv restricts host-side git to https remotes (plus http
// when the test-only codeGitAllowHTTP is set, and file when allowFile), so a
// hostile clone URL cannot make the daemon use ext::, ssh, file or other
// transports. protocol.file.allow also covers plain local paths.
func codeHostGitProtocolEnv(allowFile bool) []string {
	protos := "https"
	if codeGitAllowHTTP {
		protos += ":http"
	}
	fileAllow := "never"
	if allowFile {
		protos += ":file"
		fileAllow = "always"
	}
	return []string{
		"GIT_ALLOW_PROTOCOL=" + protos,
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=protocol.file.allow",
		"GIT_CONFIG_VALUE_0=" + fileAllow,
	}
}

// cloneLocalBundle bare-clones a bundle file the daemon itself wrote into
// repo. Cloning a bundle uses git's file transport, so this one command runs
// with file allowed; every command that talks to a remote uses g.env.
func (g *codeHostGitEnv) cloneLocalBundle(ctx context.Context, bundlePath, repo string) error {
	_, err := g.runEnv(ctx, g.localEnv, "clone", "-q", "--bare", bundlePath, repo)
	return err
}

// run executes git with the isolated env and returns trimmed stdout. Errors
// carry a token-scrubbed stderr tail.
func (g *codeHostGitEnv) run(ctx context.Context, args ...string) (string, error) {
	return g.runEnv(ctx, g.env, args...)
}

func (g *codeHostGitEnv) runEnv(ctx context.Context, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, g.git, args...)
	cmd.Env = env
	cmd.Dir = g.dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		sub := "git"
		if len(args) > 0 {
			sub = "git " + args[0]
			if args[0] == "-C" && len(args) > 2 {
				sub = "git " + args[2]
			}
		}
		msg := fmt.Sprintf("%s failed: %v: %s", sub, err, codeTail(stderr.Bytes(), stdout.Bytes()))
		return "", errors.New(codeScrub(msg, g.token))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// codeHostPush clones the bundle bare into a 0700 temp dir and pushes its
// HEAD to refs/heads/<branch> at cloneURL, authenticating via an ephemeral
// GIT_ASKPASS script. force => --force. Token is scrubbed from errors.
func codeHostPush(ctx context.Context, bundlePath, cloneURL, branch, token string, force bool) (err error) {
	if bundlePath == "" || cloneURL == "" || branch == "" {
		return errors.New("bundle path, clone URL and branch are required")
	}
	g, cleanup, err := newCodeHostGitEnv(token)
	if err != nil {
		return err
	}
	defer cleanup()
	defer func() {
		if err != nil {
			err = errors.New(codeScrub(err.Error(), token))
		}
	}()

	repo := filepath.Join(g.dir, "repo.git")
	if err := g.cloneLocalBundle(ctx, bundlePath, repo); err != nil {
		return err
	}
	sha, rerr := g.run(ctx, "-C", repo, "rev-parse", "--verify", "-q", "HEAD^{commit}")
	if rerr != nil || sha == "" {
		sha, rerr = g.run(ctx, "-C", repo, "rev-parse", "--verify", "-q", "refs/heads/main^{commit}")
	}
	if rerr != nil || sha == "" {
		heads, herr := g.run(ctx, "-C", repo, "for-each-ref", "--format=%(objectname)", "refs/heads")
		if herr != nil || strings.TrimSpace(heads) == "" {
			return errors.New("bundle contains no commits")
		}
		sha = strings.Fields(heads)[0]
	}
	args := []string{"-C", repo, "-c", "credential.helper=", "push", "-q"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, cloneURL, sha+":refs/heads/"+branch)
	if _, err := g.run(ctx, args...); err != nil {
		return err
	}
	return nil
}

// codeHostFetchBundle clones cloneURL's branch (single-branch, bare) with
// askpass auth and writes a bundle of that branch to a host temp file.
// Returns the bundle path (caller removes it) and the branch tip sha.
func codeHostFetchBundle(ctx context.Context, cloneURL, branch, token string) (bundlePath string, sha string, err error) {
	if cloneURL == "" || branch == "" {
		return "", "", errors.New("clone URL and branch are required")
	}
	g, cleanup, err := newCodeHostGitEnv(token)
	if err != nil {
		return "", "", err
	}
	defer cleanup()
	defer func() {
		if err != nil {
			err = errors.New(codeScrub(err.Error(), token))
		}
	}()

	repo := filepath.Join(g.dir, "repo.git")
	if _, err := g.run(ctx, "-c", "credential.helper=", "clone", "-q", "--bare", "--single-branch", "-b", branch, cloneURL, repo); err != nil {
		return "", "", err
	}
	sha, err = g.run(ctx, "-C", repo, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return "", "", err
	}
	f, err := codeBundleTempFile()
	if err != nil {
		return "", "", err
	}
	out := f.Name()
	_ = f.Close()
	// Point HEAD at the branch and include it, so cloning the bundle (the
	// env builder does) checks the branch out instead of an empty tree.
	if _, err := g.run(ctx, "-C", repo, "symbolic-ref", "HEAD", "refs/heads/"+branch); err != nil {
		os.Remove(out)
		return "", "", err
	}
	if _, err := g.run(ctx, "-C", repo, "bundle", "create", "-q", out, "HEAD", "refs/heads/"+branch); err != nil {
		// Older git lacks `bundle create -q`; retry without it.
		if _, err2 := g.run(ctx, "-C", repo, "bundle", "create", out, "HEAD", "refs/heads/"+branch); err2 != nil {
			os.Remove(out)
			return "", "", err2
		}
	}
	return out, sha, nil
}

// errCodeBranchNotFound is returned by codeHostRemoteHead when the remote
// answers but has no such branch (as opposed to a repository, auth or
// network failure).
var errCodeBranchNotFound = errors.New("branch not found")

// codeHostRemoteHeadFn is the test seam for codeHostRemoteHead.
var codeHostRemoteHeadFn = codeHostRemoteHead

// codeHostRemoteHead returns the tip sha of branch at cloneURL via
// `git ls-remote` on the host (askpass auth, token scrubbed from errors).
func codeHostRemoteHead(ctx context.Context, cloneURL, branch, token string) (string, error) {
	if cloneURL == "" || branch == "" {
		return "", errors.New("clone URL and branch are required")
	}
	g, cleanup, err := newCodeHostGitEnv(token)
	if err != nil {
		return "", err
	}
	defer cleanup()
	out, err := g.run(ctx, "-c", "credential.helper=", "ls-remote", cloneURL, "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == "refs/heads/"+branch && codeHexSHARe.MatchString(f[0]) {
			return f[0], nil
		}
	}
	return "", fmt.Errorf("%w: %s", errCodeBranchNotFound, branch)
}

// codeBundleFileLimit bounds a single file read from a bundle (1 MiB).
const codeBundleFileLimit = 1 << 20

// codeBundleFilesFn is the test seam for codeBundleFiles.
var codeBundleFilesFn = codeBundleFiles

// codeBundleFiles bare-clones bundlePath into a 0700 temp dir on the host and
// returns the set of tracked paths at HEAD, a reader for HEAD:<path>
// (limited to 1 MiB) and a cleanup func that removes the clone. No
// credentials are involved: the bundle is local.
func codeBundleFiles(ctx context.Context, bundlePath string) (map[string]bool, func(string) ([]byte, error), func(), error) {
	noop := func() {}
	if bundlePath == "" {
		return nil, nil, noop, errors.New("bundle path is required")
	}
	g, cleanup, err := newCodeHostGitEnv("")
	if err != nil {
		return nil, nil, noop, err
	}
	repo := filepath.Join(g.dir, "repo.git")
	if err := g.cloneLocalBundle(ctx, bundlePath, repo); err != nil {
		cleanup()
		return nil, nil, noop, err
	}
	head := "HEAD"
	if _, err := g.run(ctx, "-C", repo, "rev-parse", "--verify", "-q", "HEAD^{commit}"); err != nil {
		heads, herr := g.run(ctx, "-C", repo, "for-each-ref", "--format=%(refname)", "refs/heads")
		if herr != nil || strings.TrimSpace(heads) == "" {
			cleanup()
			return nil, nil, noop, errors.New("bundle contains no commits")
		}
		head = strings.Fields(heads)[0]
	}
	listing, err := g.run(ctx, "-C", repo, "ls-tree", "-r", "--name-only", head)
	if err != nil {
		cleanup()
		return nil, nil, noop, err
	}
	files := map[string]bool{}
	for _, line := range strings.Split(listing, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			files[line] = true
		}
	}
	read := func(path string) ([]byte, error) {
		if !files[path] {
			return nil, os.ErrNotExist
		}
		cmd := exec.CommandContext(ctx, g.git, "-C", repo, "show", head+":"+path)
		cmd.Env = g.env
		cmd.Dir = g.dir
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		b, rerr := io.ReadAll(io.LimitReader(stdout, codeBundleFileLimit))
		_, _ = io.Copy(io.Discard, stdout)
		werr := cmd.Wait()
		if rerr != nil {
			return nil, rerr
		}
		if werr != nil {
			return nil, fmt.Errorf("git show %s: %w", path, werr)
		}
		return b, nil
	}
	return files, read, cleanup, nil
}
