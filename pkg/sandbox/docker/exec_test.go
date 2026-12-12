package docker

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
)

func TestComputeRunBufferedExecDispatchesImmutableSupervisor(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	ctx, err := db.ComputeRunContext(context.Background(), id, r.token)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	runtime := filepath.Join(dir, "runtime")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + log + "'\nprintf 'exact-output'\n"
	if err := os.WriteFile(runtime, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	db.cfg.ContainerRuntimePath = runtime
	result, err := db.Exec(ctx, id, sandbox.ExecSpec{Command: []string{"/bin/echo", "value"}, Env: map[string]string{"X": "literal space"}})
	if err != nil {
		t.Fatal(err)
	}
	if string(result.Stdout) != "exact-output" {
		t.Fatal(result)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(args) < 12 || args[0] != "exec" || args[1] != "-i" || args[2] != r.physicalID || args[3] != supervisorBinary || args[4] != "run-supervisor" || args[5] != "launch" {
		t.Fatalf("unprotected dispatch %#v", args)
	}
	for _, a := range args {
		if a == astonishShell || a == "-e" || a == containerName(id) {
			t.Fatalf("legacy/outer env dispatch: %#v", args)
		}
	}
	if !strings.Contains(string(raw), "X=literal space") || !strings.Contains(string(raw), r.boot.String()) {
		t.Fatal(string(raw))
	}
}
func TestComputeRunStreamingRetainsScopeUntilClose(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	ctx, err := db.ComputeRunContext(context.Background(), id, r.token)
	if err != nil {
		t.Fatal(err)
	}
	runtime := filepath.Join(t.TempDir(), "runtime")
	if err := os.WriteFile(runtime, []byte("#!/bin/sh\nprintf stream-output\n"), 0700); err != nil {
		t.Fatal(err)
	}
	db.cfg.ContainerRuntimePath = runtime
	stream, err := db.ExecStreaming(ctx, id, sandbox.ExecStreamSpec{Command: []string{"/bin/echo", "value"}})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if _, err := io.ReadAll(stream); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := r.scope.Seal(r.token); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.scope.CancelAndJoin(ctx, r.token); err != nil {
		t.Fatal(err)
	}
}
func TestComputeRunStreamingCancellationJoinsAbandonedTransport(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	ctx, err := db.ComputeRunContext(context.Background(), id, r.token)
	if err != nil {
		t.Fatal(err)
	}
	runtime := filepath.Join(t.TempDir(), "runtime")
	// Read blocks until the cancelled Docker CLI has its pipe closed.
	if err := os.WriteFile(runtime, []byte("#!/bin/sh\nread value\n"), 0700); err != nil {
		t.Fatal(err)
	}
	db.cfg.ContainerRuntimePath = runtime
	stream, err := db.ExecStreaming(ctx, id, sandbox.ExecStreamSpec{Command: []string{"/bin/cat"}})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	readerDone := make(chan struct{})
	go func() { defer close(readerDone); _, _ = io.Copy(io.Discard, stream) }()
	joinCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := r.scope.CancelAndJoin(joinCtx, r.token); err != nil {
		t.Fatal(err)
	}
	select {
	case <-readerDone:
	case <-joinCtx.Done():
		t.Fatal("stdout consumer not joined")
	}
}

func TestComputeRunUnboundTransfersFailClosed(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	ctx, err := db.ComputeRunContext(context.Background(), id, r.token)
	if err != nil {
		t.Fatal(err)
	}
	_ = ctx
	_ = r
	if err := db.PushFile(context.Background(), id, "/tmp/a", strings.NewReader("x"), 0600); err == nil {
		t.Fatal("managed push bypass")
	}
	if _, err := db.PullFile(context.Background(), id, "/tmp/a"); err == nil {
		t.Fatal("managed pull bypass")
	}
	if _, err := db.PullArtifact(context.Background(), id, "/tmp/a"); err == nil {
		t.Fatal("managed artifact bypass")
	}
}

func TestComputeRunBufferedPreservesActualExitStatus(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	ctx, err := db.ComputeRunContext(context.Background(), id, r.token)
	if err != nil {
		t.Fatal(err)
	}
	runtime := filepath.Join(t.TempDir(), "runtime")
	if err := os.WriteFile(runtime, []byte("#!/bin/sh\nprintf failure-out\nprintf failure-err >&2\nexit 37\n"), 0700); err != nil {
		t.Fatal(err)
	}
	db.cfg.ContainerRuntimePath = runtime
	result, err := db.Exec(ctx, id, sandbox.ExecSpec{Command: []string{"/bin/false"}})
	if err != nil || result.ExitCode != 37 || string(result.Stdout) != "failure-out" || string(result.Stderr) != "failure-err" {
		t.Fatalf("lost workload status: %#v %v", result, err)
	}
}
func TestComputeRunPTYDispatchAndInitialSize(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	ctx, err := db.ComputeRunContext(context.Background(), id, r.token)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	runtime := filepath.Join(dir, "runtime")
	if err := os.WriteFile(runtime, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+log+"'\nstty size\nexit 19\n"), 0700); err != nil {
		t.Fatal(err)
	}
	db.cfg.ContainerRuntimePath = runtime
	stream, err := db.ExecInteractive(ctx, id, sandbox.PTYSpec{Command: []string{"/bin/sh"}, Rows: 31, Cols: 97})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	out, err := io.ReadAll(stream)
	if err != nil {
		t.Fatal(err)
	}
	exit, err := stream.Wait()
	if err != nil || exit != 19 || !strings.Contains(string(out), "31 97") {
		t.Fatalf("PTY result %d %v %q", exit, err, out)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	args := string(raw)
	if !strings.HasPrefix(args, "exec\n-i\n-t\n"+r.physicalID+"\n"+supervisorBinary+"\nrun-supervisor\nlaunch\n") || !strings.Contains(args, "--tty\n") || !strings.Contains(args, "--rows\n31\n--cols\n97\n") {
		t.Fatalf("uncontained PTY dispatch: %q", args)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	join, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := r.scope.CancelAndJoin(join, r.token); err != nil {
		t.Fatal(err)
	}
}
func TestDockerPTYResizeAndExit(t *testing.T) {
	stream, err := newDockerPTYStream(exec.Command("/bin/sh", "-c", "read value; stty size; exit 23"), 24, 80)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if err := stream.Resize(43, 101); err != nil {
		t.Fatal(err)
	}
	if err := stream.Resize(0, 80); err == nil {
		t.Fatal("invalid resize admitted")
	}
	if _, err := stream.Write([]byte("go\n")); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(stream)
	if err != nil {
		t.Fatal(err)
	}
	exit, err := stream.Wait()
	if err != nil || exit != 23 || !strings.Contains(string(out), "43 101") {
		t.Fatalf("PTY resize/status %d %v %q", exit, err, out)
	}
}
func TestComputeRunManagedTransfersUseContainedExec(t *testing.T) {
	db, r, id := managedDockerFixture(t)
	ctx, err := db.ComputeRunContext(context.Background(), id, r.token)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	runtime := filepath.Join(dir, "runtime")
	if err := os.WriteFile(runtime, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >> '"+log+"'\ncat\n"), 0700); err != nil {
		t.Fatal(err)
	}
	db.cfg.ContainerRuntimePath = runtime
	if err := db.PushFile(ctx, id, "/tmp/a\"; injected", strings.NewReader("payload"), 0600); err != nil {
		t.Fatal(err)
	}
	reader, err := db.PullFile(ctx, id, "/tmp/a")
	if err != nil {
		t.Fatal(err)
	}
	_ = reader.Close()
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), supervisorBinary) != 2 || strings.Contains(string(raw), astonishShell) || strings.Contains(string(raw), containerName(id)) {
		t.Fatalf("uncontained transfer: %q", raw)
	}
	if _, err := db.PullFile(context.Background(), id, "/tmp/a"); err == nil {
		t.Fatal("missing dispatch token admitted")
	}
}
