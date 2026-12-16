// exec.go — Docker exec and file I/O methods for DockerBackend.
//
// All exec operations use `docker exec` which runs a process inside a running
// container. File transfers use `docker cp`.
//
// ExecInteractive and ExecStreaming return an execStream that wraps a docker
// exec subprocess with stdin/stdout piped through. The process is started as a
// background goroutine and the caller communicates via io.Reader/Writer pipes.
package docker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/creack/pty"
	"syscall"
)

// Exec runs a command non-interactively inside the container and returns the
// captured stdout/stderr + exit code. Blocks until the process exits or ctx is
// cancelled.
func (db *DockerBackend) Exec(ctx context.Context, sessionID string, opts sandbox.ExecSpec) (*sandbox.ExecResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := db.requireRegisteredSession(sessionID); err != nil {
		return nil, err
	}
	opctx, finish, physical, managedCommand, err := db.beginComputeExec(ctx, sessionID, opts.Command, opts.WorkDir, opts.Env, false)
	if err != nil {
		return nil, err
	}
	ctx = opctx
	defer finish()
	if physical == "" {
		if err := db.prepareBotHomeExec(ctx, sessionID); err != nil {
			return nil, err
		}
	}
	cname := containerName(sessionID)

	command, workDir := managedCommand, ""
	if physical == "" {
		command, workDir, err = db.homeExecCommand(sessionID, opts.Command, opts.WorkDir)
	}
	if err != nil {
		return nil, err
	}
	args := buildDockerExecArgs(cname, workDir, opts.Env, false, command)
	if physical != "" {
		args = buildDockerExecArgs(physical, "", nil, false, managedCommand)
	}
	cmd := exec.CommandContext(ctx, db.cfg.ContainerRuntimePath, args...)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if opts.Stdin != nil {
		cmd.Stdin = opts.Stdin
	}

	err = cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if ok := isExitError(err, &exitErr); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return nil, fmt.Errorf("sandbox/docker: exec in %s: %w", sessionID, err)
		}
	}
	return &sandbox.ExecResult{
		ExitCode: exitCode,
		Stdout:   stdout.Bytes(),
		Stderr:   stderr.Bytes(),
	}, nil
}

// ExecInteractive starts a PTY-attached process inside the container.
// The returned ExecStream gives the caller bidirectional PTY I/O.
func (db *DockerBackend) ExecInteractive(ctx context.Context, sessionID string, opts sandbox.PTYSpec) (sandbox.ExecStream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := db.requireRegisteredSession(sessionID); err != nil {
		return nil, err
	}
	opctx, finish, physical, managedCommand, err := db.beginComputeExec(ctx, sessionID, opts.Command, opts.WorkDir, opts.Env, true)
	if err != nil {
		return nil, err
	}
	ctx = opctx
	transferred := false
	defer func() {
		if !transferred {
			finish()
		}
	}()
	if physical == "" {
		if err := db.prepareBotHomeExec(ctx, sessionID); err != nil {
			return nil, err
		}
	}
	cname := containerName(sessionID)

	// -i -t allocates a PTY and attaches stdin.
	args := []string{"exec", "-i", "-t"}
	command, workDir := managedCommand, ""
	if physical == "" {
		command, workDir, err = db.homeExecCommand(sessionID, opts.Command, opts.WorkDir)
	}
	if err != nil {
		return nil, err
	}
	if workDir != "" {
		args = append(args, "-w", workDir)
	}
	for k, v := range opts.Env {
		args = append(args, "-e", fmt.Sprintf("%s=%s", k, v))
	}
	args = append(args, cname)
	args = append(args, command...)

	if physical != "" {
		rows, cols := opts.Rows, opts.Cols
		if rows == 0 {
			rows = 24
		}
		if cols == 0 {
			cols = 80
		}
		if rows < 1 || cols < 1 || rows > 65535 || cols > 65535 {
			return nil, errors.New("sandbox/docker: invalid PTY size")
		}
		managedCommand = append(managedCommand[:3], append([]string{"--rows", fmt.Sprint(rows), "--cols", fmt.Sprint(cols)}, managedCommand[3:]...)...)
		args = append([]string{"exec", "-i", "-t", physical}, managedCommand...)
	}
	cmd := exec.CommandContext(ctx, db.cfg.ContainerRuntimePath, args...)
	stream, err := newDockerPTYStream(cmd, opts.Rows, opts.Cols)
	if err != nil {
		return nil, err
	}
	transferred = true
	return newScopedDockerExecStream(ctx, stream, finish), nil
}

// ExecStreaming starts a non-interactive bidirectional streaming exec (no PTY).
// Used for machine-to-machine protocols (MCP JSON-RPC, node stdio).
func (db *DockerBackend) ExecStreaming(ctx context.Context, sessionID string, opts sandbox.ExecStreamSpec) (sandbox.ExecStream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := db.requireRegisteredSession(sessionID); err != nil {
		return nil, err
	}
	opctx, finish, physical, managedCommand, err := db.beginComputeExec(ctx, sessionID, opts.Command, opts.WorkDir, opts.Env, false)
	if err != nil {
		return nil, err
	}
	ctx = opctx
	transferred := false
	defer func() {
		if !transferred {
			finish()
		}
	}()
	if physical == "" {
		if err := db.prepareBotHomeExec(ctx, sessionID); err != nil {
			return nil, err
		}
	}
	cname := containerName(sessionID)

	// -i without -t: interactive stdin but no PTY.
	args := []string{"exec", "-i"}
	command, workDir := managedCommand, ""
	if physical == "" {
		command, workDir, err = db.homeExecCommand(sessionID, opts.Command, opts.WorkDir)
	}
	if err != nil {
		return nil, err
	}
	if workDir != "" {
		args = append(args, "-w", workDir)
	}
	for k, v := range opts.Env {
		args = append(args, "-e", fmt.Sprintf("%s=%s", k, v))
	}
	args = append(args, cname)
	args = append(args, command...)

	if physical != "" {
		args = append([]string{"exec", "-i", physical}, managedCommand...)
	}
	cmd := exec.CommandContext(ctx, db.cfg.ContainerRuntimePath, args...)
	stream, err := newExecStream(ctx, cmd, opts.SeparateStderr, false)
	if err != nil {
		return nil, err
	}
	transferred = true
	return newScopedDockerExecStream(ctx, stream, finish), nil
}

// PushFile writes content to a path inside the container.
// Uses `docker exec` with an in-container `sh -c 'cat > path'` pipeline to
// avoid the tar-file limitation of `docker cp` for non-root callers.
func (db *DockerBackend) PushFile(ctx context.Context, sessionID, path string, content io.Reader, mode os.FileMode) error {
	if db.computeRun(sessionID) != nil {
		result, err := db.Exec(ctx, sessionID, sandbox.ExecSpec{
			Command: []string{"/bin/sh", "-c", `mkdir -p -- "$(dirname -- "$1")" && cat > "$1" && chmod "$2" -- "$1"`, "push-file", path, fmt.Sprintf("%04o", mode.Perm())}, Stdin: content,
		})
		if err != nil {
			return err
		}
		if result.ExitCode != 0 {
			return fmt.Errorf("sandbox/docker: managed PushFile failed (%d): %s", result.ExitCode, result.Stderr)
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := db.requireRegisteredSession(sessionID); err != nil {
		return err
	}
	if err := db.prepareBotHomeExec(ctx, sessionID); err != nil {
		return err
	}
	cname := containerName(sessionID)

	// Ensure parent directory exists inside the container.
	dir := path[:strings.LastIndexByte(path, '/')+1]
	if dir != "" && dir != "/" {
		if _, err := runDocker(ctx, db.cfg.ContainerRuntimePath,
			"exec", cname, astonishShell, "mkdir", "-p", dir,
		); err != nil {
			return fmt.Errorf("sandbox/docker: PushFile mkdir %q in %s: %w", dir, sessionID, err)
		}
	}

	// Stream content via docker exec + stdin pipe.
	args := []string{
		"exec", "-i", cname, astonishShell,
		"sh", "-c", fmt.Sprintf("cat > %q && chmod %04o %q", path, mode, path),
	}
	cmd := exec.CommandContext(ctx, db.cfg.ContainerRuntimePath, args...)
	cmd.Stdin = content
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("sandbox/docker: PushFile %q in %s: %w (stderr: %s)",
			path, sessionID, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// PullFile reads a file from inside the container. Returns the raw bytes as an
// io.ReadCloser. The caller MUST close the returned reader.
func (db *DockerBackend) PullFile(ctx context.Context, sessionID, path string) (io.ReadCloser, error) {
	if db.computeRun(sessionID) != nil {
		result, err := db.Exec(ctx, sessionID, sandbox.ExecSpec{Command: []string{"/bin/cat", "--", path}})
		if err != nil {
			return nil, err
		}
		if result.ExitCode != 0 {
			return nil, fmt.Errorf("sandbox/docker: managed PullFile failed (%d): %s", result.ExitCode, result.Stderr)
		}
		return io.NopCloser(bytes.NewReader(result.Stdout)), nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := db.requireRegisteredSession(sessionID); err != nil {
		return nil, err
	}
	if err := db.prepareBotHomeExec(ctx, sessionID); err != nil {
		return nil, err
	}
	cname := containerName(sessionID)

	// Stream via docker exec + cat.
	args := []string{"exec", cname, astonishShell, "cat", path}
	out, err := runDocker(ctx, db.cfg.ContainerRuntimePath, args...)
	if err != nil {
		return nil, fmt.Errorf("sandbox/docker: PullFile %q from %s: %w", path, sessionID, err)
	}
	return io.NopCloser(bytes.NewReader(out)), nil
}

// PullArtifact reads an owner-authorized artifact from the exact Docker
// container identified by the session label. It intentionally does not trust a
// derived container name when the registry row is missing.
func (db *DockerBackend) PullArtifact(ctx context.Context, sessionID, path string) (io.ReadCloser, error) {
	if db.computeRun(sessionID) != nil {
		return db.PullFile(ctx, sessionID, path)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out, err := runDocker(ctx, db.cfg.ContainerRuntimePath,
		"ps", "--all", "--filter", "label=astonish.session_id="+sessionID,
		"--format", "{{.Names}}",
	)
	if err != nil {
		return nil, fmt.Errorf("sandbox/docker: locate artifact session %s: %w", sessionID, err)
	}
	names := strings.Fields(string(out))
	if len(names) == 0 {
		if err := db.recreateFromPersist(ctx, sessionID); err != nil {
			return nil, fmt.Errorf("sandbox/docker: restore artifact session %s: %w", sessionID, err)
		}
		names = []string{containerName(sessionID)}
	}
	if len(names) != 1 || names[0] != containerName(sessionID) {
		return nil, fmt.Errorf("sandbox/docker: artifact session %q is not uniquely registered by label", sessionID)
	}
	if err := db.prepareBotHomeExec(ctx, sessionID); err != nil {
		return nil, err
	}
	args := []string{"exec", names[0], astonishShell, "cat", path}
	content, err := runDocker(ctx, db.cfg.ContainerRuntimePath, args...)
	if err != nil {
		return nil, fmt.Errorf("sandbox/docker: PullArtifact %q from %s: %w", path, sessionID, err)
	}
	return io.NopCloser(bytes.NewReader(content)), nil
}

// ---------------------------------------------------------------------------
// Internal helpers
// ---------------------------------------------------------------------------

// requireRegisteredSession fails closed when a registry is injected and the
// session is not in it. Kubernetes and OpenShell already refuse exec and file
// pull for an unknown session ID. Docker used to derive the container name
// from the ID and run docker exec anyway, so a caller-supplied foreign ID
// reached another team's container. A nil registry keeps the old behavior so
// unit tests that construct a backend without a store still compile.
func (db *DockerBackend) requireRegisteredSession(sessionID string) error {
	if db == nil || db.cfg.Sessions == nil {
		return nil
	}
	rec, err := db.cfg.Sessions.GetSession(sessionID)
	if err != nil {
		return fmt.Errorf("sandbox/docker: session %s: %w", sessionID, err)
	}
	if rec == nil {
		return fmt.Errorf("sandbox/docker: session %q is not registered", sessionID)
	}
	return nil
}

// homeExecCommand leaves ordinary sessions byte-for-byte compatible. Retained
// sessions apply cwd inside chroot, not Docker's outer container namespace.
func (db *DockerBackend) homeExecCommand(id string, command []string, workDir string) ([]string, string, error) {
	if r := db.computeRun(id); r != nil {
		return nil, "", errors.New("sandbox/docker: managed execution requires exact run supervisor")
	}
	m, err := db.readSessionMetadata(id)
	if err != nil {
		return nil, "", err
	}
	if m != nil && m.BotHome != nil {
		return sandbox.RetainedBotHomeCommand(command, workDir), "", nil
	}
	return wrapShell(command), workDir, nil
}

func wrapShell(command []string) []string {
	if len(command) == 0 {
		return []string{astonishShell}
	}
	if command[0] == astonishShell {
		return command
	}
	return append([]string{astonishShell}, command...)
}

// buildDockerExecArgs assembles the arguments for `docker exec` from the
// common fields (container name, workdir, env, command). Does not include
// -t/-i flags; callers add those.
func buildDockerExecArgs(cname, workDir string, env map[string]string, pty bool, command []string) []string {
	args := []string{"exec"}
	if pty {
		args = append(args, "-t")
	}
	args = append(args, "-i")
	if workDir != "" {
		args = append(args, "-w", workDir)
	}
	for k, v := range env {
		args = append(args, "-e", fmt.Sprintf("%s=%s", k, v))
	}
	args = append(args, cname)
	args = append(args, command...)
	return args
}

// execStream wraps a docker exec subprocess and satisfies sandbox.ExecStream.
type execStream struct {
	terminal *os.File
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdout   io.ReadCloser
	stderr   io.ReadCloser // non-nil only when SeparateStderr != nil

	stderrDone chan struct{}
	doneCh     chan struct{}
	exit       int
	err        error
}

// newExecStream starts cmd and wires up stdin/stdout/stderr pipes.
// separateStderr, when non-nil, receives stderr separately.
func newExecStream(ctx context.Context, cmd *exec.Cmd, separateStderr io.Writer, pty bool) (*execStream, error) {
	_ = ctx // used by cmd context

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("sandbox/docker: exec stdin pipe: %w", err)
	}
	// Own the read ends with os.Pipe rather than cmd.StdoutPipe/StderrPipe:
	// exec.Cmd.Wait closes those pipes as soon as the process exits, and Wait
	// runs in the background here, so a consumer could lose unread output and
	// fail with "read |0: file already closed". With *os.File writers the
	// child gets the fds directly; the reader sees EOF once the child (and any
	// inherited copies) exit, and Close releases it.
	stdoutRead, stdoutWrite, err := os.Pipe()
	if err != nil {
		_ = stdinPipe.Close()
		return nil, fmt.Errorf("sandbox/docker: exec stdout pipe: %w", err)
	}
	cmd.Stdout = stdoutWrite

	es := &execStream{
		cmd:    cmd,
		stdin:  stdinPipe,
		stdout: stdoutRead,
		doneCh: make(chan struct{}),
	}

	var stderrWrite *os.File
	if separateStderr != nil {
		var stderrRead *os.File
		stderrRead, stderrWrite, err = os.Pipe()
		if err != nil {
			_ = stdinPipe.Close()
			_ = stdoutRead.Close()
			_ = stdoutWrite.Close()
			return nil, fmt.Errorf("sandbox/docker: exec stderr pipe: %w", err)
		}
		cmd.Stderr = stderrWrite
		es.stderr = stderrRead
		es.stderrDone = make(chan struct{})
	} else if !pty {
		// Merge stderr into stdout for non-PTY non-separated case.
		cmd.Stderr = stdoutWrite
	}

	startErr := cmd.Start()
	// The child holds its own copies; the parent must drop the write ends so
	// readers observe EOF when the child exits.
	_ = stdoutWrite.Close()
	if stderrWrite != nil {
		_ = stderrWrite.Close()
	}
	if startErr != nil {
		_ = stdinPipe.Close()
		_ = stdoutRead.Close()
		if es.stderr != nil {
			_ = es.stderr.Close()
		}
		return nil, fmt.Errorf("sandbox/docker: start exec subprocess: %w", startErr)
	}

	if es.stderr != nil {
		go func() {
			defer close(es.stderrDone)
			_, _ = io.Copy(separateStderr, es.stderr)
			_ = es.stderr.Close()
		}()
	}
	// Wait in background; signal only after the owned stderr worker joins.
	go func() {
		defer close(es.doneCh)
		exitErr := cmd.Wait()
		if es.stderrDone != nil {
			<-es.stderrDone
		}
		var exitE *exec.ExitError
		if exitErr != nil {
			if isExitError(exitErr, &exitE) {
				es.exit = exitE.ExitCode()
			} else {
				es.err = exitErr
			}
		}
	}()

	return es, nil
}

// newDockerPTYStream gives docker exec -t a genuine local terminal, rather
// than a pipe (which the Docker CLI refuses). No unjoined copy pumps are used;
// the caller reads/writes the master directly, and Close interrupts all I/O.
func newDockerPTYStream(cmd *exec.Cmd, rows, cols int) (*execStream, error) {
	if rows == 0 {
		rows = 24
	}
	if cols == 0 {
		cols = 80
	}
	if rows < 1 || cols < 1 || rows > 65535 || cols > 65535 {
		return nil, errors.New("sandbox/docker: invalid PTY size")
	}
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})
	if err != nil {
		return nil, fmt.Errorf("sandbox/docker: start PTY subprocess: %w", err)
	}
	es := &execStream{cmd: cmd, terminal: terminal, stdin: terminal, stdout: terminal, doneCh: make(chan struct{})}
	go func() {
		defer close(es.doneCh)
		err := cmd.Wait()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			es.exit = exitErr.ExitCode()
		} else {
			es.err = err
		}
	}()
	return es, nil
}

// Read reads from the exec's stdout.
func (es *execStream) Read(p []byte) (int, error) {
	n, err := es.stdout.Read(p)
	if es.terminal != nil && errors.Is(err, syscall.EIO) {
		err = io.EOF
	}
	return n, err
}

// Write writes to the exec's stdin.
func (es *execStream) Write(p []byte) (int, error) {
	return es.stdin.Write(p)
}

// Resize updates the host terminal; Docker forwards the window change to the
// attached outer PTY and the native supervisor CLI forwards it to the workload.
func (es *execStream) Resize(rows, cols int) error {
	if rows < 1 || cols < 1 || rows > 65535 || cols > 65535 {
		return errors.New("sandbox/docker: invalid PTY size")
	}
	if es.terminal != nil {
		return pty.Setsize(es.terminal, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})
	}
	return nil
}

// Wait blocks until the exec process exits and returns its exit code.
func (es *execStream) Wait() (int, error) {
	<-es.doneCh
	return es.exit, es.err
}

// Close terminates the subprocess and releases resources.
func (es *execStream) Close() error {
	_ = es.stdin.Close()
	if es.cmd.Process != nil {
		_ = es.cmd.Process.Kill()
	}
	<-es.doneCh
	if es.terminal == nil {
		// The read end is owned here (not by exec.Cmd.Wait); release it.
		_ = es.stdout.Close()
	}
	return nil
}

// scopedDockerExecStream retains the host operation until explicit stream
// closure, including stdout consumers and the stderr copy worker. Cancellation
// closes it independently of callers, so CancelAndJoin cannot deadlock on an
// abandoned transport. No successor can use the token captured by this stream.
type scopedDockerExecStream struct {
	*execStream
	once    sync.Once
	readMu  sync.Mutex
	writeMu sync.Mutex
	finish  func()
	closed  chan struct{}
}

func newScopedDockerExecStream(ctx context.Context, stream *execStream, finish func()) *scopedDockerExecStream {
	s := &scopedDockerExecStream{execStream: stream, finish: finish, closed: make(chan struct{})}
	go func() {
		select {
		case <-ctx.Done():
			_ = s.Close()
		case <-s.closed:
		}
	}()
	return s
}
func (s *scopedDockerExecStream) Read(p []byte) (int, error) {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	return s.execStream.Read(p)
}
func (s *scopedDockerExecStream) Write(p []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.execStream.Write(p)
}
func (s *scopedDockerExecStream) Close() error {
	s.once.Do(func() {
		_ = s.stdout.Close()
		_ = s.execStream.Close()
		// Join in-flight Read/Write calls before finishing the operation.
		s.readMu.Lock()
		s.writeMu.Lock()
		s.writeMu.Unlock() //nolint:staticcheck // SA2001: barrier, not a critical section.
		s.readMu.Unlock()
		s.finish()
		close(s.closed)
	})
	return nil
}

// isExitError type-asserts an error to *exec.ExitError.
func isExitError(err error, target **exec.ExitError) bool {
	var e *exec.ExitError
	if ok := (err != nil); ok {
		if e2, ok2 := err.(*exec.ExitError); ok2 {
			if target != nil {
				*target = e2
			}
			return true
		}
		_ = e
	}
	return false
}
