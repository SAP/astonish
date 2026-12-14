//go:build linux

package astonish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/creack/pty"
	"github.com/google/uuid"
)

func supervisorPumpArgs(socket string, modes ...string) []string {
	token := sandbox.ComputeRunToken{Owner: sandbox.ComputeOwner{Kind: sandbox.ComputeOwnerChat, OrgID: "org", OwnerID: "user", Scope: "user", ResourceID: uuid.NewString()}, Recipe: sandbox.RecipeDigest(strings.Repeat("a", 64)), Incarnation: sandbox.ComputeIncarnation(uuid.New()), Epoch: 1, RunID: uuid.New()}
	data, _ := json.Marshal(token)
	args := []string{"launch", "--socket", socket, "--boot-id", uuid.NewString(), "--token-json", string(data)}
	return append(append(args, modes...), "--", "/bin/sh")
}

func supervisorPumpServer(t *testing.T, modes ...string) (string, <-chan struct{}) {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "cli.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, err := listener.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		var req sandbox.RunSupervisorRequest
		if json.NewDecoder(c).Decode(&req) != nil {
			return
		}
		if len(modes) > 0 && modes[0] == "disconnect" {
			return
		}
		enc := json.NewEncoder(c)
		_ = enc.Encode(sandbox.RunSupervisorFrame{Type: sandbox.RunSupervisorFrameStdout, Data: []byte("exact-output")})
		_ = enc.Encode(sandbox.RunSupervisorFrame{Type: sandbox.RunSupervisorFrameExit, ExitCode: 37})
	}()
	return socket, done
}

type supervisorTrackedInput struct {
	*io.PipeReader
	active  atomic.Int32
	started atomic.Bool
	joined  chan struct{}
}

func (r *supervisorTrackedInput) Read(p []byte) (int, error) {
	r.started.Store(true)
	r.active.Add(1)
	defer func() {
		r.active.Add(-1)
		select {
		case <-r.joined:
		default:
			close(r.joined)
		}
	}()
	return r.PipeReader.Read(p)
}

type supervisorFiniteInput struct {
	*strings.Reader
	closed   atomic.Bool
	readDone chan struct{}
}

func (r *supervisorFiniteInput) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		close(r.readDone)
	}
	return n, err
}
func (r *supervisorFiniteInput) Close() error { r.closed.Store(true); return nil }

func TestRunSupervisorFramedOwnedInputClosed(t *testing.T) {
	input := &supervisorFiniteInput{Reader: strings.NewReader(""), readDone: make(chan struct{})}
	socket := filepath.Join(t.TempDir(), "finite.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, err := listener.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		var req sandbox.RunSupervisorRequest
		if json.NewDecoder(c).Decode(&req) != nil {
			return
		}
		<-input.readDone
		_ = json.NewEncoder(c).Encode(sandbox.RunSupervisorFrame{Type: sandbox.RunSupervisorFrameExit, ExitCode: 37})
	}()
	err = runSupervisorCommand(context.Background(), supervisorPumpArgs(socket, "--framed"), sandbox.RunSupervisorOwnedInput{ReadCloser: input}, io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !input.closed.Load() {
		t.Fatal("owned framed input was not closed before result")
	}
	<-done
}

func TestRunSupervisorFramedInputJoined(t *testing.T) {
	socket, done := supervisorPumpServer(t)
	r, w := io.Pipe()
	defer w.Close()
	tracked := &supervisorTrackedInput{PipeReader: r, joined: make(chan struct{})}
	var out bytes.Buffer
	err := runSupervisorCommand(context.Background(), supervisorPumpArgs(socket, "--framed"), sandbox.RunSupervisorOwnedInput{ReadCloser: tracked}, &out, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if tracked.active.Load() != 0 {
		t.Fatal("result published with input read active")
	}
	// The pump may be cancelled before its first read when the result arrives
	// immediately; any read that did start must have been joined.
	select {
	case <-tracked.joined:
	default:
		if tracked.started.Load() {
			t.Fatal("input was not joined")
		}
	}
	if !strings.Contains(out.String(), `"exit_code":37`) {
		t.Fatal(out.String())
	}
	<-done
}

func TestRunSupervisorFramedDisconnectJoined(t *testing.T) {
	socket, done := supervisorPumpServer(t, "disconnect")
	r, w := io.Pipe()
	defer w.Close()
	tracked := &supervisorTrackedInput{PipeReader: r, joined: make(chan struct{})}
	err := runSupervisorCommand(context.Background(), supervisorPumpArgs(socket, "--framed"), sandbox.RunSupervisorOwnedInput{ReadCloser: tracked}, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("transport failure lost")
	}
	if tracked.active.Load() != 0 {
		t.Fatal("failed call left input read active")
	}
	// A reader that had not yet started must still be closed on this path.
	if _, err := r.Read(make([]byte, 1)); err != io.ErrClosedPipe {
		t.Fatalf("input not closed: %v", err)
	}
	<-done
}

func TestRunSupervisorNativeCLIExitJoined(t *testing.T) {
	if os.Getenv("ASTONISH_PUMP_CLI_HELPER") == "1" {
		err := runSupervisorCommand(context.Background(), supervisorPumpArgs(os.Getenv("ASTONISH_PUMP_SOCKET"), "--tty"), os.Stdin, os.Stdout, os.Stderr)
		var exit *RunSupervisorExitError
		if errors.As(err, &exit) {
			os.Exit(exit.Code)
		}
		if err != nil {
			_, _ = os.Stderr.WriteString(err.Error())
			os.Exit(99)
		}
		os.Exit(0)
	}
	socket, done := supervisorPumpServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunSupervisorNativeCLIExitJoined$")
	cmd.Env = append(os.Environ(), "ASTONISH_PUMP_CLI_HELPER=1", "ASTONISH_PUMP_SOCKET="+socket, "TERM=dumb", "NO_COLOR=1")
	master, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	var output bytes.Buffer
	copied := make(chan struct{})
	go func() { defer close(copied); _, _ = io.Copy(&output, master) }()
	err = cmd.Wait()
	<-copied
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 37 || !strings.Contains(output.String(), "exact-output") {
		t.Fatalf("native subprocess output=%q err=%v", output.String(), err)
	}
	if ctx.Err() != nil {
		t.Fatal("native CLI remained blocked on idle terminal input")
	}
	<-done
}
