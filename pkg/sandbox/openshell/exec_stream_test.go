package openshell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	pb "github.com/SAP/astonish/pkg/sandbox/openshell/gen/openshellv1"
)

// fakeExecRecv is an interactive exec stream: it delivers events, then
// either ends (EOF) or blocks like a live gRPC stream until its context is
// cancelled.
type fakeExecRecv struct {
	ctx    context.Context
	events chan *pb.ExecSandboxEvent
	eof    bool
}

func (f *fakeExecRecv) Send(*pb.ExecSandboxInput) error { return nil }
func (f *fakeExecRecv) CloseSend() error                { return nil }
func (f *fakeExecRecv) Recv() (*pb.ExecSandboxEvent, error) {
	select {
	case ev, ok := <-f.events:
		if !ok {
			if f.eof {
				return nil, io.EOF
			}
			<-f.ctx.Done()
			return nil, f.ctx.Err()
		}
		return ev, nil
	case <-f.ctx.Done():
		return nil, f.ctx.Err()
	}
}

func stdoutEvent(b []byte) *pb.ExecSandboxEvent {
	return &pb.ExecSandboxEvent{Payload: &pb.ExecSandboxEvent_Stdout{Stdout: &pb.ExecSandboxStdout{Data: b}}}
}

func exitEvent(code int32) *pb.ExecSandboxEvent {
	return &pb.ExecSandboxEvent{Payload: &pb.ExecSandboxEvent_Exit{Exit: &pb.ExecSandboxExit{ExitCode: code}}}
}

func newFakeStream(t *testing.T, parent context.Context, eof bool, buffer int) (*gatewayExecStream, *fakeExecRecv, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	f := &fakeExecRecv{ctx: ctx, events: make(chan *pb.ExecSandboxEvent, buffer), eof: eof}
	conn := newGRPCExecStreamConn(ctx, cancel, f, nil)
	go conn.readLoop()
	return &gatewayExecStream{conn: conn, done: make(chan struct{})}, f, cancel
}

func waitWithin(t *testing.T, s *gatewayExecStream, d time.Duration) (int, error) {
	t.Helper()
	type res struct {
		code int
		err  error
	}
	ch := make(chan res, 1)
	go func() { c, err := s.Wait(); ch <- res{c, err} }()
	select {
	case r := <-ch:
		return r.code, r.err
	case <-time.After(d):
		t.Fatal("Wait did not return before Close")
		return 0, nil
	}
}

// TestGatewayExecStreamWaitAfterRemoteExit: reading every byte and then
// Wait returns the exit code without Close, even when the gateway keeps the
// stream open after the exit event (the download path calls Wait first).
func TestGatewayExecStreamWaitAfterRemoteExit(t *testing.T) {
	s, f, _ := newFakeStream(t, context.Background(), false, 4)
	f.events <- stdoutEvent([]byte("hello "))
	f.events <- stdoutEvent([]byte("world"))
	f.events <- exitEvent(0)
	got, err := io.ReadAll(io.LimitReader(s, 11))
	if err != nil || string(got) != "hello world" {
		t.Fatalf("read %q %v", got, err)
	}
	if code, err := waitWithin(t, s, 2*time.Second); code != 0 || err != nil {
		t.Fatalf("Wait = %d, %v", code, err)
	}
	_ = s.Close()
}

// TestGatewayExecStreamWaitOnCancel: cancelling the request context ends a
// stream whose command never exits; Wait returns an error, not a hang.
func TestGatewayExecStreamWaitOnCancel(t *testing.T) {
	parent, cancelReq := context.WithCancel(context.Background())
	s, _, _ := newFakeStream(t, parent, false, 1)
	cancelReq()
	if _, err := waitWithin(t, s, 2*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait error = %v, want context.Canceled", err)
	}
	if _, err := s.Read(make([]byte, 8)); err == nil {
		t.Fatal("Read after cancel must fail")
	}
}

// TestGatewayExecStreamBoundedBuffer: a reader that does not read stops
// the receive loop once the buffer is full (backpressure), and reading
// drains it to the end.
func TestGatewayExecStreamBoundedBuffer(t *testing.T) {
	const chunk = 64 << 10
	const chunks = 64 // 4 MiB, 4x the buffer bound
	s, f, _ := newFakeStream(t, context.Background(), true, 0)
	go func() {
		for i := 0; i < chunks; i++ {
			f.events <- stdoutEvent(bytes.Repeat([]byte{'x'}, chunk))
		}
		f.events <- exitEvent(0)
		close(f.events)
	}()
	conn := s.conn.(*grpcExecStreamConn)
	time.Sleep(200 * time.Millisecond)
	conn.mu.Lock()
	held := conn.buf.Len()
	conn.mu.Unlock()
	if held > execStreamBufferMax+chunk {
		t.Fatalf("buffered %d bytes ahead of the reader, bound %d", held, execStreamBufferMax+chunk)
	}
	n, err := io.Copy(io.Discard, s)
	if err != nil || n != chunk*chunks {
		t.Fatalf("copied %d %v", n, err)
	}
	if code, err := waitWithin(t, s, 2*time.Second); code != 0 || err != nil {
		t.Fatalf("Wait = %d, %v", code, err)
	}
}
