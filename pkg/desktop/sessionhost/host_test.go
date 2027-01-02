package sessionhost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeAgent is a scripted Agent: turn runs the per-test script.
type fakeAgent struct {
	turn    func(ctx context.Context, req TurnRequest, emit func(Event)) error
	respond func(choice string) bool
	closed  atomic.Int32
	mu      sync.Mutex
	reqs    []TurnRequest
}

func (f *fakeAgent) Turn(ctx context.Context, req TurnRequest, emit func(Event)) error {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	if f.turn == nil {
		emit(ev("text", `{"text":"hi"}`))
		return nil
	}
	return f.turn(ctx, req, emit)
}

func (f *fakeAgent) RespondSubAgent(choice string) bool {
	if f.respond == nil {
		return false
	}
	return f.respond(choice)
}

func (f *fakeAgent) History(context.Context) (json.RawMessage, error) {
	return json.RawMessage(`[{"type":"user","content":"hello"}]`), nil
}

func (f *fakeAgent) Info() Info {
	return Info{SessionID: "sess-1", WorkingDir: "/repo", Branch: "main", Configured: true}
}

func (f *fakeAgent) Close() error { f.closed.Add(1); return nil }

func ev(t, data string) Event { return Event{Type: t, Data: json.RawMessage(data)} }

// collect returns the replay plus every live event until the channel closes.
func collect(t *testing.T, sub *Subscription) []Event {
	t.Helper()
	out := append([]Event(nil), sub.Replay...)
	if sub.C == nil {
		return out
	}
	timeout := time.After(5 * time.Second)
	for {
		select {
		case e, ok := <-sub.C:
			if !ok {
				return out
			}
			out = append(out, e)
		case <-timeout:
			t.Fatalf("timed out collecting events; got %v", types(out))
		}
	}
}

func types(evs []Event) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = e.Type
	}
	return out
}

func wantTypes(t *testing.T, evs []Event, want ...string) {
	t.Helper()
	got := strings.Join(types(evs), ",")
	if got != strings.Join(want, ",") {
		t.Fatalf("events = %s, want %s", got, strings.Join(want, ","))
	}
}

func TestHostEventOrderExactlyOneDone(t *testing.T) {
	a := &fakeAgent{turn: func(_ context.Context, _ TurnRequest, emit func(Event)) error {
		emit(ev("text", `{"text":"a"}`))
		emit(ev("tool_call", `{"name":"read_file"}`))
		emit(ev("done", `{"done":true,"x":1}`))
		emit(ev("text", `{"text":"late"}`))
		return nil
	}}
	h := NewHost(a)
	sub, err := h.StartTurn(TurnRequest{Message: "go"})
	if err != nil {
		t.Fatal(err)
	}
	evs := collect(t, sub)
	wantTypes(t, evs, "text", "tool_call", "text", "done")
	if string(evs[3].Data) != `{"done":true,"x":1}` {
		t.Fatalf("done data = %s, want agent payload", evs[3].Data)
	}
	if h.Running() {
		t.Fatal("still running after done")
	}
}

func TestHostErrorThenDone(t *testing.T) {
	a := &fakeAgent{turn: func(_ context.Context, _ TurnRequest, emit func(Event)) error {
		emit(ev("text", `{"text":"a"}`))
		return errors.New("boom")
	}}
	h := NewHost(a)
	sub, err := h.StartTurn(TurnRequest{Message: "go"})
	if err != nil {
		t.Fatal(err)
	}
	evs := collect(t, sub)
	wantTypes(t, evs, "text", "error", "done")
	if !strings.Contains(string(evs[1].Data), "boom") {
		t.Fatalf("error data = %s", evs[1].Data)
	}
}

func TestHostAttachMidRunReplays(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})
	a := &fakeAgent{turn: func(_ context.Context, _ TurnRequest, emit func(Event)) error {
		emit(ev("text", `{"text":"one"}`))
		emit(ev("text", `{"text":"two"}`))
		close(started)
		<-release
		emit(ev("text", `{"text":"three"}`))
		return nil
	}}
	h := NewHost(a)
	first, err := h.StartTurn(TurnRequest{Message: "go"})
	if err != nil {
		t.Fatal(err)
	}
	first.Close()
	<-started
	sub, ok := h.Attach()
	if !ok {
		t.Fatal("attach failed")
	}
	if len(sub.Replay) != 2 {
		t.Fatalf("replay = %v, want 2 events", types(sub.Replay))
	}
	close(release)
	wantTypes(t, collect(t, sub), "text", "text", "text", "done")
	// Attaching after the run ended still replays the full run.
	again, ok := h.Attach()
	if !ok || again.C != nil || !again.Done {
		t.Fatal("expected finished replay-only subscription")
	}
	wantTypes(t, again.Replay, "text", "text", "text", "done")
}

func TestHostBusyAndSubAgentApprovalContinuesRun(t *testing.T) {
	answer := make(chan string, 1)
	var pending atomic.Bool
	a := &fakeAgent{}
	a.turn = func(_ context.Context, _ TurnRequest, emit func(Event)) error {
		pending.Store(true)
		emit(ev("approval", `{"tool":"write_file","options":["Allow","Deny"],"sub_agent":true}`))
		choice := <-answer
		emit(ev("text", fmt.Sprintf(`{"text":%q}`, "got "+choice)))
		return nil
	}
	a.respond = func(choice string) bool {
		if !pending.CompareAndSwap(true, false) {
			return false
		}
		answer <- choice
		return true
	}
	h := NewHost(a)
	first, err := h.StartTurn(TurnRequest{Message: "go"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return h.Pending() != nil })
	if p := h.Pending(); p.Tool != "write_file" || !p.SubAgent || len(p.Options) != 2 {
		t.Fatalf("pending = %+v", p)
	}
	second, err := h.StartTurn(TurnRequest{Message: "Allow"})
	if err != nil {
		t.Fatal(err)
	}
	if second.RunID != first.RunID {
		t.Fatalf("approval started a new run %d, want %d", second.RunID, first.RunID)
	}
	evs := collect(t, second)
	wantTypes(t, evs, "approval", "system", "text", "done")
	if !strings.Contains(string(evs[1].Data), "Approval: Allow") {
		t.Fatalf("system data = %s", evs[1].Data)
	}
	wantTypes(t, collect(t, first), "approval", "system", "text", "done")
	if len(a.reqs) != 1 {
		t.Fatalf("agent.Turn called %d times, want 1", len(a.reqs))
	}
}

func TestHostBusyWhenNotSubAgent(t *testing.T) {
	release := make(chan struct{})
	a := &fakeAgent{turn: func(ctx context.Context, _ TurnRequest, _ func(Event)) error {
		<-release
		return nil
	}}
	h := NewHost(a)
	if _, err := h.StartTurn(TurnRequest{Message: "go"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.StartTurn(TurnRequest{Message: "again"}); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	close(release)
	if !h.Wait(5 * time.Second) {
		t.Fatal("run did not finish")
	}
}

func TestHostPendingApprovalPassedToNextTurn(t *testing.T) {
	a := &fakeAgent{}
	a.turn = func(_ context.Context, req TurnRequest, emit func(Event)) error {
		if req.Message == "go" {
			emit(ev("approval", `{"name":"shell_command","options":["Yes","No"],"kind":"tool"}`))
		}
		return nil
	}
	h := NewHost(a)
	sub, _ := h.StartTurn(TurnRequest{Message: "go"})
	collect(t, sub)
	if p := h.Pending(); p == nil || p.Tool != "shell_command" || p.Kind != "tool" {
		t.Fatalf("pending = %+v", p)
	}
	sub, _ = h.StartTurn(TurnRequest{Message: "Yes"})
	collect(t, sub)
	if got := a.reqs[1].PendingApproval; got == nil || got.Tool != "shell_command" {
		t.Fatalf("second turn pending = %+v", got)
	}
	if h.Pending() != nil {
		t.Fatal("pending approval not cleared")
	}
}

func TestHostStopEndsWithDone(t *testing.T) {
	a := &fakeAgent{turn: func(ctx context.Context, _ TurnRequest, emit func(Event)) error {
		emit(ev("text", `{"text":"working"}`))
		<-ctx.Done()
		return ctx.Err()
	}}
	h := NewHost(a)
	sub, err := h.StartTurn(TurnRequest{Message: "go"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(sub.Replay) > 0 || h.Running() })
	h.Stop()
	wantTypes(t, collect(t, sub), "text", "done")
}

func TestHostSlowSubscriberDropped(t *testing.T) {
	release := make(chan struct{})
	emitted := make(chan struct{})
	a := &fakeAgent{turn: func(_ context.Context, _ TurnRequest, emit func(Event)) error {
		for i := 0; i < subscriberBuffer+10; i++ {
			emit(ev("text", fmt.Sprintf(`{"i":%d}`, i)))
		}
		close(emitted)
		<-release
		return nil
	}}
	h := NewHost(a)
	sub, err := h.StartTurn(TurnRequest{Message: "go"})
	if err != nil {
		t.Fatal(err)
	}
	<-emitted
	n := 0
	for range sub.C { // closed by the drop, while the run is still active
		n++
	}
	if n != subscriberBuffer {
		t.Fatalf("slow subscriber got %d events before drop, want %d", n, subscriberBuffer)
	}
	if !h.Running() {
		t.Fatal("run should still be active")
	}
	re, _ := h.Attach()
	if len(re.Replay) != subscriberBuffer+10 {
		t.Fatalf("reattach replay = %d", len(re.Replay))
	}
	close(release)
	if evs := collect(t, re); evs[len(evs)-1].Type != "done" {
		t.Fatal("reattached stream did not end with done")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// --- Serve ---

const testToken = "0123456789abcdef0123456789abcdef"

type served struct {
	socket string
	stdin  *io.PipeWriter
	client *http.Client
	errCh  chan error
	ready  ReadyEvent
}

func startServe(t *testing.T, a Agent) *served {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "asds-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "s.sock")
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := &served{socket: sock, stdin: inW, errCh: make(chan error, 1)}
	go func() {
		s.errCh <- Serve(context.Background(), ServeOptions{Stdin: inR, Stdout: outW, Socket: sock, Agent: a})
	}()
	if _, err := io.WriteString(inW, testToken+"\n"); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(outR).ReadString('\n')
	if err != nil {
		t.Fatalf("ready line: %v", err)
	}
	go func() { _, _ = io.Copy(io.Discard, outR) }()
	if err := json.Unmarshal([]byte(line), &s.ready); err != nil {
		t.Fatalf("ready line %q: %v", line, err)
	}
	s.client = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}}}
	t.Cleanup(func() { _ = inW.Close() })
	return s
}

func (s *served) do(t *testing.T, method, path, body string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, _ := http.NewRequest(method, "http://localhost"+path, rd)
	req.Header.Set("Authorization", "Bearer "+testToken)
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestServeAuthAndRoutes(t *testing.T) {
	a := &fakeAgent{}
	s := startServe(t, a)
	if s.ready.Event != "ready" || s.ready.SessionID != "sess-1" || s.ready.API != APIVersion || s.ready.Socket != s.socket {
		t.Fatalf("ready = %+v", s.ready)
	}
	st, err := os.Stat(s.socket)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %v, want 0600", st.Mode().Perm())
	}
	if resp, _ := s.do(t, "GET", pathInfo, "", map[string]string{"Authorization": ""}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: %d", resp.StatusCode)
	}
	if resp, _ := s.do(t, "GET", pathInfo, "", map[string]string{"Authorization": "Bearer wrong"}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", resp.StatusCode)
	}
	if resp, _ := s.do(t, "GET", pathInfo, "", map[string]string{"Origin": "tauri://localhost"}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("origin: %d", resp.StatusCode)
	}
	resp, body := s.do(t, "GET", pathInfo, "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"sessionId":"sess-1"`) {
		t.Fatalf("info: %d %s", resp.StatusCode, body)
	}
	if resp, _ := s.do(t, "GET", pathStream, "", nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("stream without run: %d", resp.StatusCode)
	}
	if resp, _ := s.do(t, "POST", pathTurn, `{"message":"  "}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty message: %d", resp.StatusCode)
	}
	resp, body = s.do(t, "POST", pathTurn, `{"message":"hi"}`, nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("turn: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if body != "event: text\ndata: {\"text\":\"hi\"}\n\nevent: done\ndata: {\"done\":true}\n\n" {
		t.Fatalf("turn body = %q", body)
	}
	resp, body = s.do(t, "GET", pathStream, "", nil)
	if resp.StatusCode != 200 || !strings.HasSuffix(body, "event: done\ndata: {\"done\":true}\n\n") {
		t.Fatalf("stream replay: %d %q", resp.StatusCode, body)
	}
	resp, body = s.do(t, "GET", pathHistory, "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"messages":[{"type":"user","content":"hello"}]`) {
		t.Fatalf("history: %d %s", resp.StatusCode, body)
	}
	resp, body = s.do(t, "GET", pathStatus, "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"running":false`) {
		t.Fatalf("status: %d %s", resp.StatusCode, body)
	}
}

func TestServeBusyAndStop(t *testing.T) {
	started := make(chan struct{})
	a := &fakeAgent{turn: func(ctx context.Context, _ TurnRequest, emit func(Event)) error {
		emit(ev("text", `{"text":"working"}`))
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}}
	s := startServe(t, a)
	bodyCh := make(chan string, 1)
	go func() {
		_, body := s.do(t, "POST", pathTurn, `{"message":"go"}`, nil)
		bodyCh <- body
	}()
	<-started
	if resp, body := s.do(t, "POST", pathTurn, `{"message":"again"}`, nil); resp.StatusCode != http.StatusConflict || !strings.Contains(body, `"busy"`) {
		t.Fatalf("busy: %d %s", resp.StatusCode, body)
	}
	if resp, body := s.do(t, "GET", pathStatus, "", nil); !strings.Contains(body, `"running":true`) {
		t.Fatalf("status: %d %s", resp.StatusCode, body)
	}
	if resp, _ := s.do(t, "POST", pathStop, "", nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("stop: %d", resp.StatusCode)
	}
	select {
	case body := <-bodyCh:
		if !strings.HasSuffix(body, "event: done\ndata: {\"done\":true}\n\n") || strings.Contains(body, "event: error") {
			t.Fatalf("stopped stream = %q", body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not end after stop")
	}
}

func TestServeStdinEOFClosesAgent(t *testing.T) {
	a := &fakeAgent{}
	s := startServe(t, a)
	_ = s.stdin.Close()
	select {
	case err := <-s.errCh:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after stdin EOF")
	}
	if a.closed.Load() != 1 {
		t.Fatalf("agent closed %d times, want 1", a.closed.Load())
	}
	if _, err := os.Stat(s.socket); !os.IsNotExist(err) {
		t.Fatalf("socket not removed: %v", err)
	}
}

func TestServeRejectsShortTokenAndOpenDir(t *testing.T) {
	a := &fakeAgent{}
	err := Serve(context.Background(), ServeOptions{Stdin: strings.NewReader("short\n"), Stdout: io.Discard, Socket: "/tmp/x.sock", Agent: a})
	if err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("short token err = %v", err)
	}
	dir, _ := os.MkdirTemp("/tmp", "asds-")
	defer os.RemoveAll(dir)
	_ = os.Chmod(dir, 0o755)
	err = Serve(context.Background(), ServeOptions{Stdin: strings.NewReader(testToken + "\n"), Stdout: io.Discard, Socket: filepath.Join(dir, "s.sock"), Agent: a})
	if err == nil || !strings.Contains(err.Error(), "0700") {
		t.Fatalf("open dir err = %v", err)
	}
}

// titleAgent is a fakeAgent that also implements TitleSetter.
type titleAgent struct {
	fakeAgent
	mu    sync.Mutex
	title string
}

func (a *titleAgent) SetTitle(_ context.Context, title string) error {
	if strings.TrimSpace(title) == "" {
		return fmt.Errorf("%w: empty", ErrInvalidTitle)
	}
	a.mu.Lock()
	a.title = title
	a.mu.Unlock()
	return nil
}

func TestServeTitleRoute(t *testing.T) {
	a := &titleAgent{}
	s := startServe(t, a)
	if resp, body := s.do(t, "POST", pathTitle, `{"title":"Renamed"}`, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("title: %d %s", resp.StatusCode, body)
	}
	a.mu.Lock()
	got := a.title
	a.mu.Unlock()
	if got != "Renamed" {
		t.Fatalf("title = %q", got)
	}
	if resp, _ := s.do(t, "POST", pathTitle, `{"title":"  "}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty title: %d", resp.StatusCode)
	}
	if resp, _ := s.do(t, "POST", pathTitle, `not json`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad body: %d", resp.StatusCode)
	}
}

func TestServeTitleRouteNotImplemented(t *testing.T) {
	s := startServe(t, &fakeAgent{})
	if resp, _ := s.do(t, "POST", pathTitle, `{"title":"x"}`, nil); resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("title without TitleSetter: %d", resp.StatusCode)
	}
}

// reintegrateAgent is a fakeAgent that implements Reintegrator.
type reintegrateAgent struct {
	fakeAgent
	steps []ReintegrateStep
	err   error
}

func (a *reintegrateAgent) Reintegrate(_ context.Context, step ReintegrateStep, allowStash bool, tip string) (Reintegration, error) {
	a.mu.Lock()
	a.steps = append(a.steps, step)
	a.mu.Unlock()
	if a.err != nil {
		return Reintegration{}, a.err
	}
	return Reintegration{Phase: "ready", SourceBranch: "main", WorkspaceBranch: "astonish/ws-1", SourceTip: tip, NeedsStash: allowStash}, nil
}

func TestServeReintegrateRoute(t *testing.T) {
	if resp, _ := startServe(t, &fakeAgent{}).do(t, "POST", "/session/v1/reintegrate/prepare", "", nil); resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("without Reintegrator: %d", resp.StatusCode)
	}
	a := &reintegrateAgent{}
	s := startServe(t, a)
	resp, body := s.do(t, "POST", "/session/v1/reintegrate/finish", `{"allowStash":true,"expectedSourceTip":"abc"}`, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"phase":"ready"`) || !strings.Contains(body, `"sourceTip":"abc"`) || !strings.Contains(body, `"needsStash":true`) {
		t.Fatalf("finish: %d %s", resp.StatusCode, body)
	}
	if resp, _ := s.do(t, "POST", "/session/v1/reintegrate/bogus", "", nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad step: %d", resp.StatusCode)
	}
	a.err = fmt.Errorf("%w: moved", ErrReintegrateSourceMoved)
	if resp, body := s.do(t, "POST", "/session/v1/reintegrate/prepare", "", nil); resp.StatusCode != http.StatusConflict || !strings.Contains(body, `"source_moved"`) {
		t.Fatalf("source moved: %d %s", resp.StatusCode, body)
	}
	a.err = fmt.Errorf("%w: original checkout is not on main", ErrReintegrateConflict)
	if resp, body := s.do(t, "POST", "/session/v1/reintegrate/finish", "", nil); resp.StatusCode != http.StatusConflict || !strings.Contains(body, "not on main") {
		t.Fatalf("state conflict: %d %s", resp.StatusCode, body)
	}
	a.err = errors.New("disk full")
	if resp, body := s.do(t, "POST", "/session/v1/reintegrate/stash-pop", "", nil); resp.StatusCode != http.StatusInternalServerError || !strings.Contains(body, "disk full") {
		t.Fatalf("failure: %d %s", resp.StatusCode, body)
	}
}

func TestServeReintegrateBusyDuringTurn(t *testing.T) {
	started := make(chan struct{})
	a := &reintegrateAgent{}
	a.turn = func(ctx context.Context, _ TurnRequest, emit func(Event)) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	s := startServe(t, a)
	go func() { _, _ = s.do(t, "POST", pathTurn, `{"message":"go"}`, nil) }()
	<-started
	if resp, body := s.do(t, "POST", "/session/v1/reintegrate/prepare", "", nil); resp.StatusCode != http.StatusConflict || !strings.Contains(body, "busy") {
		t.Fatalf("during turn: %d %s", resp.StatusCode, body)
	}
	s.do(t, "POST", pathStop, "", nil)
}

// While an exclusive operation (reintegration) runs, no turn can start.
// A turn sent while an exclusive operation runs (a mode switch as a new
// session opens) waits for it and then runs, instead of failing with busy.
func TestHostExclusiveDelaysTurnStart(t *testing.T) {
	h := NewHost(&fakeAgent{})
	inside := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- h.RunExclusive(func() error { close(inside); <-release; return nil })
	}()
	<-inside
	if err := h.RunExclusive(func() error { return nil }); !errors.Is(err, ErrBusy) {
		t.Fatalf("nested exclusive = %v, want ErrBusy", err)
	}
	type started struct {
		sub *Subscription
		err error
	}
	turn := make(chan started, 1)
	go func() {
		sub, err := h.StartTurn(TurnRequest{Message: "hi"})
		turn <- started{sub, err}
	}()
	select {
	case got := <-turn:
		t.Fatalf("StartTurn returned during the exclusive operation: %v", got.err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-turn:
		if got.err != nil {
			t.Fatalf("StartTurn after exclusive = %v", got.err)
		}
		collect(t, got.sub)
	case <-time.After(5 * time.Second):
		t.Fatal("StartTurn did not start after the exclusive operation ended")
	}
}

// An exclusive operation that outlasts exclusiveWait still makes the turn
// answer ErrBusy.
func TestHostExclusiveTurnWaitTimesOut(t *testing.T) {
	saved := exclusiveWait
	exclusiveWait = 50 * time.Millisecond
	t.Cleanup(func() { exclusiveWait = saved })
	h := NewHost(&fakeAgent{})
	inside := make(chan struct{})
	release := make(chan struct{})
	go func() { _ = h.RunExclusive(func() error { close(inside); <-release; return nil }) }()
	<-inside
	defer close(release)
	if _, err := h.StartTurn(TurnRequest{Message: "hi"}); !errors.Is(err, ErrBusy) {
		t.Fatalf("StartTurn after the wait = %v, want ErrBusy", err)
	}
}

// modelAgent implements ModelSetter and PermissionsController.
type modelAgent struct {
	fakeAgent
	model    string
	lastMode string
	err      error
	perms    Permissions
	setErr   error
}

func (a *modelAgent) SetModel(_ context.Context, mode, provider, model string) (Info, error) {
	if a.err != nil {
		return Info{}, a.err
	}
	a.mu.Lock()
	a.model = provider + "/" + model
	a.lastMode = mode
	a.mu.Unlock()
	return Info{SessionID: "sess-1", Provider: provider, Model: model, Mode: mode, Configured: true}, nil
}

func (a *modelAgent) SelectMode(_ context.Context, mode string) (Info, error) {
	if a.err != nil {
		return Info{}, a.err
	}
	a.mu.Lock()
	a.lastMode = mode
	a.mu.Unlock()
	return Info{SessionID: "sess-1", Provider: "p", Model: mode + "-model", Mode: mode, Configured: true}, nil
}

func (a *modelAgent) Permissions(context.Context) (Permissions, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.perms, nil
}

func (a *modelAgent) SetPermission(_ context.Context, scope PermissionScope, allow bool) (Permissions, error) {
	if a.setErr != nil {
		return Permissions{}, a.setErr
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch scope {
	case PermissionAllFolders:
		a.perms.AllFolders = allow
	case PermissionAllTools:
		a.perms.AllTools = allow
	case PermissionPlanFullAccess:
		a.perms.PlanFullAccess = false
	}
	return a.perms, nil
}

func TestServeModelRoute(t *testing.T) {
	if resp, _ := startServe(t, &fakeAgent{}).do(t, "POST", pathModel, `{"provider":"p","model":"m"}`, nil); resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("without ModelSetter: %d", resp.StatusCode)
	}
	a := &modelAgent{}
	s := startServe(t, a)
	resp, body := s.do(t, "POST", pathModel, `{"provider":"p","model":"m"}`, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"model":"m"`) || a.model != "p/m" || a.lastMode != ModeNormal {
		t.Fatalf("set model: %d %s mode=%q", resp.StatusCode, body, a.lastMode)
	}
	resp, body = s.do(t, "POST", pathModel, `{"mode":"plan","provider":"p","model":"pm"}`, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"mode":"plan"`) || a.model != "p/pm" || a.lastMode != ModePlan {
		t.Fatalf("set plan model: %d %s mode=%q", resp.StatusCode, body, a.lastMode)
	}
	if resp, _ := s.do(t, "POST", pathModel, `{"mode":"bogus","provider":"p","model":"m"}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown mode: %d", resp.StatusCode)
	}
	if resp, _ := s.do(t, "POST", pathModel, `{"provider":"p"}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing model: %d", resp.StatusCode)
	}
	a.err = fmt.Errorf("%w: no swap", ErrModelUnavailable)
	if resp, body := s.do(t, "POST", pathModel, `{"provider":"p","model":"m"}`, nil); resp.StatusCode != http.StatusConflict || !strings.Contains(body, "unavailable") {
		t.Fatalf("unavailable: %d %s", resp.StatusCode, body)
	}
}

func TestServeModelBusyDuringTurn(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	a := &modelAgent{}
	a.turn = func(ctx context.Context, _ TurnRequest, emit func(Event)) error {
		close(started)
		<-release
		return nil
	}
	s := startServe(t, a)
	go func() { _, _ = s.do(t, "POST", pathTurn, `{"message":"go"}`, nil) }()
	<-started
	if resp, _ := s.do(t, "POST", pathModel, `{"provider":"p","model":"m"}`, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("model during turn: %d", resp.StatusCode)
	}
	close(release)
}

func TestServeModelModeRoute(t *testing.T) {
	if resp, _ := startServe(t, &fakeAgent{}).do(t, "POST", pathModelMode, `{"mode":"plan"}`, nil); resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("without ModeSelector: %d", resp.StatusCode)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	a := &modelAgent{}
	s := startServe(t, a)
	resp, body := s.do(t, "POST", pathModelMode, `{"mode":"plan"}`, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"mode":"plan"`) || !strings.Contains(body, `"model":"plan-model"`) || a.lastMode != ModePlan {
		t.Fatalf("select plan: %d %s", resp.StatusCode, body)
	}
	if resp, _ := s.do(t, "POST", pathModelMode, `{"mode":"bogus"}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown mode: %d", resp.StatusCode)
	}
	a.mu.Lock()
	a.turn = func(ctx context.Context, _ TurnRequest, emit func(Event)) error {
		close(started)
		<-release
		return nil
	}
	a.mu.Unlock()
	go func() { _, _ = s.do(t, "POST", pathTurn, `{"message":"go"}`, nil) }()
	<-started
	if resp, body := s.do(t, "POST", pathModelMode, `{"mode":"normal"}`, nil); resp.StatusCode != http.StatusConflict || !strings.Contains(body, "busy") {
		t.Fatalf("mode during turn: %d %s", resp.StatusCode, body)
	}
	close(release)
}

func TestServePermissionsRoutes(t *testing.T) {
	if resp, _ := startServe(t, &fakeAgent{}).do(t, "GET", pathPermissions, "", nil); resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("without controller: %d", resp.StatusCode)
	}
	a := &modelAgent{perms: Permissions{PlanFullAccess: true, Source: "plan_full_access"}}
	s := startServe(t, a)
	if resp, body := s.do(t, "GET", pathPermissions, "", nil); resp.StatusCode != 200 || !strings.Contains(body, `"planFullAccess":true`) {
		t.Fatalf("get: %d %s", resp.StatusCode, body)
	}
	if resp, body := s.do(t, "POST", pathPermissions, `{"scope":"all_folders","allow":true}`, nil); resp.StatusCode != 200 || !strings.Contains(body, `"allFolders":true`) {
		t.Fatalf("grant: %d %s", resp.StatusCode, body)
	}
	if resp, _ := s.do(t, "POST", pathPermissions, `{"scope":"plan_full_access","allow":true}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("grant plan: %d", resp.StatusCode)
	}
	if resp, body := s.do(t, "POST", pathPermissions, `{"scope":"plan_full_access","allow":false}`, nil); resp.StatusCode != 200 || !strings.Contains(body, `"planFullAccess":false`) {
		t.Fatalf("revoke plan: %d %s", resp.StatusCode, body)
	}
	if resp, _ := s.do(t, "POST", pathPermissions, `{"scope":"nope","allow":true}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad scope: %d", resp.StatusCode)
	}
	a.setErr = fmt.Errorf("%w: cli", ErrPermissionLocked)
	if resp, _ := s.do(t, "POST", pathPermissions, `{"scope":"all_tools","allow":true}`, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("locked: %d", resp.StatusCode)
	}
}

func TestServeTurnAttachments(t *testing.T) {
	a := &fakeAgent{}
	s := startServe(t, a)
	img := `{"filename":"image-1.png","mimeType":"image/png","data":"iVBORw0KGgo="}`
	if resp, body := s.do(t, "POST", pathTurn, `{"message":"","attachments":[`+img+`]}`, nil); resp.StatusCode != 200 {
		t.Fatalf("image-only turn: %d %s", resp.StatusCode, body)
	}
	a.mu.Lock()
	got := a.reqs[len(a.reqs)-1].Attachments
	a.mu.Unlock()
	if len(got) != 1 || got[0].MimeType != "image/png" || got[0].Filename != "image-1.png" {
		t.Fatalf("attachments = %+v", got)
	}
	if resp, _ := s.do(t, "POST", pathTurn, `{"message":"x","attachments":[{"mimeType":"application/pdf","data":"AA=="}]}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("non-image: %d", resp.StatusCode)
	}
	many := strings.TrimSuffix(strings.Repeat(img+",", MaxAttachments+1), ",")
	if resp, _ := s.do(t, "POST", pathTurn, `{"message":"x","attachments":[`+many+`]}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("too many: %d", resp.StatusCode)
	}
}

// handoffAgent is a fakeAgent that implements HandoffSummarizer.
type handoffAgent struct {
	fakeAgent
	branch string
	err    error
}

func (a *handoffAgent) HandoffSummary(_ context.Context, branch string) (string, error) {
	a.mu.Lock()
	a.branch = branch
	a.mu.Unlock()
	if a.err != nil {
		return "", a.err
	}
	return "## Goal\nship " + branch, nil
}

func TestServeHandoffSummaryRoute(t *testing.T) {
	if resp, _ := startServe(t, &fakeAgent{}).do(t, "POST", pathHandoff, `{"branch":"astonish/x"}`, nil); resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("without HandoffSummarizer: %d", resp.StatusCode)
	}
	a := &handoffAgent{}
	s := startServe(t, a)
	resp, body := s.do(t, "POST", pathHandoff, `{"branch":"astonish/x-1"}`, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"summary":"## Goal\nship astonish/x-1"`) || a.branch != "astonish/x-1" {
		t.Fatalf("summary: %d %s", resp.StatusCode, body)
	}
	if resp, _ := s.do(t, "POST", pathHandoff, `{"branch":"x"}`, map[string]string{"Authorization": ""}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: %d", resp.StatusCode)
	}
	if resp, _ := s.do(t, "POST", pathHandoff, `nope`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad body: %d", resp.StatusCode)
	}
	a.err = fmt.Errorf("%w: unconfigured", ErrNoModel)
	if resp, body := s.do(t, "POST", pathHandoff, `{}`, nil); resp.StatusCode != http.StatusConflict || !strings.Contains(body, `"error":"no_model"`) {
		t.Fatalf("no model: %d %s", resp.StatusCode, body)
	}
	a.err = fmt.Errorf("%w: nothing", ErrNothingToSummarize)
	if resp, body := s.do(t, "POST", pathHandoff, `{}`, nil); resp.StatusCode != http.StatusConflict || !strings.Contains(body, `"error":"empty"`) {
		t.Fatalf("empty: %d %s", resp.StatusCode, body)
	}
	a.err = fmt.Errorf("provider exploded")
	if resp, body := s.do(t, "POST", pathHandoff, `{}`, nil); resp.StatusCode != http.StatusInternalServerError || !strings.Contains(body, "provider exploded") {
		t.Fatalf("other: %d %s", resp.StatusCode, body)
	}
}

func TestServeHandoffSummaryBusyDuringTurn(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	a := &handoffAgent{}
	a.turn = func(ctx context.Context, _ TurnRequest, emit func(Event)) error {
		close(started)
		<-release
		return nil
	}
	s := startServe(t, a)
	go func() { _, _ = s.do(t, "POST", pathTurn, `{"message":"go"}`, nil) }()
	<-started
	if resp, body := s.do(t, "POST", pathHandoff, `{"branch":"astonish/x"}`, nil); resp.StatusCode != http.StatusConflict || !strings.Contains(body, "busy") {
		t.Fatalf("summary during turn: %d %s", resp.StatusCode, body)
	}
	close(release)
}

// restoringAgent reopens a session that waits on an approval.
type restoringAgent struct{ fakeAgent }

func (r *restoringAgent) RestoredApproval() *Approval {
	return &Approval{Kind: "folder", Tool: "read_file", Options: []string{"Allow once", "Deny"}}
}

// A resumed session waiting on an approval: the host reports it pending and
// hands it to the next turn, so the answer is routed as the decision.
func TestHostRestoresPendingApproval(t *testing.T) {
	a := &restoringAgent{}
	h := NewHost(a)
	if p := h.Pending(); p == nil || p.Tool != "read_file" || p.Kind != "folder" {
		t.Fatalf("pending = %+v", p)
	}
	sub, err := h.StartTurn(TurnRequest{Message: "Allow once"})
	if err != nil {
		t.Fatal(err)
	}
	collect(t, sub)
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.reqs) != 1 || a.reqs[0].PendingApproval == nil || a.reqs[0].PendingApproval.Tool != "read_file" {
		t.Fatalf("turn requests = %+v", a.reqs)
	}
	if h.Pending() != nil {
		t.Fatal("pending not cleared by the answer")
	}
}

// Two turns sent during one exclusive operation: the first starts when it
// ends, the second finds that turn running and answers busy.
func TestHostTwoTurnsWaitingForExclusive(t *testing.T) {
	block := make(chan struct{})
	h := NewHost(&fakeAgent{turn: func(ctx context.Context, _ TurnRequest, emit func(Event)) error {
		select {
		case <-block:
		case <-ctx.Done():
		}
		return nil
	}})
	inside := make(chan struct{})
	release := make(chan struct{})
	go func() { _ = h.RunExclusive(func() error { close(inside); <-release; return nil }) }()
	<-inside
	errs := make(chan error, 2)
	for range 2 {
		go func() { _, err := h.StartTurn(TurnRequest{Message: "hi"}); errs <- err }()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	var busy, ok int
	for range 2 {
		if err := <-errs; errors.Is(err, ErrBusy) {
			busy++
		} else if err == nil {
			ok++
		} else {
			t.Fatal(err)
		}
	}
	close(block)
	if ok != 1 || busy != 1 {
		t.Fatalf("started %d, busy %d; want 1 and 1", ok, busy)
	}
}
