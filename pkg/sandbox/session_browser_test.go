package sandbox

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeServiceBackend struct {
	mu       sync.Mutex
	starts   int
	stops    int
	startErr error
	gate     chan struct{}
}

func (f *fakeServiceBackend) StartSessionService(ctx context.Context, _ string, _ SessionServiceID, _ Viewport) error {
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	return f.startErr
}
func (f *fakeServiceBackend) StopSessionService(context.Context, string, SessionServiceID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	return nil
}
func (f *fakeServiceBackend) SessionServiceStatus(context.Context, string, SessionServiceID) (SessionServiceState, error) {
	return SessionServiceRunning, nil
}
func (f *fakeServiceBackend) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starts, f.stops
}

// manualClock drives the controller's idle timer deterministically.
type manualClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*manualTimer
}
type manualTimer struct {
	at      time.Time
	f       func()
	stopped atomic.Bool
}

func (t *manualTimer) Stop() bool { return !t.stopped.Swap(true) }

func (c *manualClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *manualClock) After(d time.Duration, f func()) sessionBrowserTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &manualTimer{at: c.now.Add(d), f: f}
	c.timers = append(c.timers, t)
	return t
}

// Advance moves time forward and fires due timers in order.
func (c *manualClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []*manualTimer
	rest := c.timers[:0]
	for _, t := range c.timers {
		if !t.at.After(c.now) {
			due = append(due, t)
		} else {
			rest = append(rest, t)
		}
	}
	c.timers = rest
	c.mu.Unlock()
	for _, t := range due {
		if !t.stopped.Swap(true) {
			t.f()
		}
	}
}

func newTestSessionBrowser(f *fakeServiceBackend, idle time.Duration) (*SessionBrowser, *manualClock) {
	c := &manualClock{now: time.Unix(1_000_000, 0)}
	return newSessionBrowser(f, "session", Viewport{W: 1280, H: 720}, idle, c.Now, c.After), c
}

func TestSessionBrowserStartsOnceConcurrent(t *testing.T) {
	f := &fakeServiceBackend{gate: make(chan struct{})}
	sb, _ := newTestSessionBrowser(f, time.Minute)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := sb.Ensure(context.Background()); errs <- err }()
	}
	time.Sleep(20 * time.Millisecond)
	close(f.gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if starts, _ := f.counts(); starts != 1 {
		t.Fatalf("browser started %d times, want 1", starts)
	}
	if st := sb.Status(); st.State != SessionBrowserRunning || !st.ViewAvailable {
		t.Fatalf("status %+v", st)
	}
}

func TestSessionBrowserIdleStopsWithoutViewer(t *testing.T) {
	f := &fakeServiceBackend{}
	sb, c := newTestSessionBrowser(f, 10*time.Minute)
	if _, err := sb.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.Advance(9 * time.Minute)
	sb.Touch() // tool use restarts the window
	c.Advance(9 * time.Minute)
	if _, stops := f.counts(); stops != 0 || sb.Status().State != SessionBrowserRunning {
		t.Fatal("browser stopped while still in use")
	}
	c.Advance(2 * time.Minute)
	if _, stops := f.counts(); stops != 1 {
		t.Fatalf("idle browser not released: stops=%d", stops)
	}
	if st := sb.Status(); st.State != SessionBrowserStopped || st.ViewAvailable {
		t.Fatalf("status after idle %+v", st)
	}
}

func TestSessionBrowserViewerBlocksIdle(t *testing.T) {
	f := &fakeServiceBackend{}
	sb, c := newTestSessionBrowser(f, 10*time.Minute)
	if _, err := sb.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	sb.ViewerOpened()
	c.Advance(30 * time.Minute)
	c.Advance(30 * time.Minute)
	if _, stops := f.counts(); stops != 0 {
		t.Fatal("watched browser was idled out")
	}
	sb.ViewerClosed()
	c.Advance(5 * time.Minute)
	if _, stops := f.counts(); stops != 0 {
		t.Fatal("browser stopped before the idle window after the viewer closed")
	}
	c.Advance(6 * time.Minute)
	if _, stops := f.counts(); stops != 1 {
		t.Fatalf("browser not released after viewer closed: stops=%d", stops)
	}
}

func TestSessionBrowserRestartReported(t *testing.T) {
	f := &fakeServiceBackend{}
	sb, c := newTestSessionBrowser(f, time.Minute)
	if restarted, err := sb.Ensure(context.Background()); err != nil || restarted {
		t.Fatalf("first start: restarted=%v err=%v", restarted, err)
	}
	if restarted, _ := sb.Ensure(context.Background()); restarted {
		t.Fatal("reuse of a running browser reported a restart")
	}
	c.Advance(2 * time.Minute)
	restarted, err := sb.Ensure(context.Background())
	if err != nil || !restarted {
		t.Fatalf("start after idle release: restarted=%v err=%v", restarted, err)
	}
	if starts, _ := f.counts(); starts != 2 {
		t.Fatalf("starts=%d", starts)
	}
}

func TestSessionBrowserStartFailureRetries(t *testing.T) {
	f := &fakeServiceBackend{startErr: errors.New("kasm missing")}
	sb, _ := newTestSessionBrowser(f, time.Minute)
	if _, err := sb.Ensure(context.Background()); err == nil {
		t.Fatal("start failure hidden")
	}
	if st := sb.Status(); st.State != SessionBrowserFailed || st.Err == "" || st.ViewAvailable {
		t.Fatalf("status after failure %+v", st)
	}
	f.mu.Lock()
	f.startErr = nil
	f.mu.Unlock()
	if _, err := sb.Ensure(context.Background()); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if sb.Status().State != SessionBrowserRunning {
		t.Fatal("retry did not start the browser")
	}
}

func TestSessionBrowserReset(t *testing.T) {
	f := &fakeServiceBackend{}
	sb, c := newTestSessionBrowser(f, time.Minute)
	if _, err := sb.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	sb.Reset()
	if sb.Status().State != SessionBrowserStopped {
		t.Fatal("reset did not stop")
	}
	c.Advance(5 * time.Minute)
	if _, stops := f.counts(); stops != 0 {
		t.Fatal("reset browser was stopped through the backend")
	}
	if restarted, err := sb.Ensure(context.Background()); err != nil || !restarted {
		t.Fatalf("ensure after compute loss: restarted=%v err=%v", restarted, err)
	}
}

func TestSessionBrowserRegistry(t *testing.T) {
	b := &serviceRegistryBackend{}
	sb := GetSessionBrowser(b, "s1", Viewport{}, 0)
	if sb == nil || GetSessionBrowser(b, "s1", Viewport{}, 0) != sb || LookupSessionBrowser(b, "s1") != sb {
		t.Fatal("registry did not return the session's single controller")
	}
	if sb.Status().IdleTimeout != DefaultSessionBrowserIdle {
		t.Fatal("default idle window not applied")
	}
	if GetSessionBrowser(&interfaceTestStub{}, "s1", Viewport{}, 0) != nil {
		t.Fatal("backend without session service got a controller")
	}
	if LookupSessionBrowser(b, "other") != nil {
		t.Fatal("lookup created a controller")
	}
}

type serviceRegistryBackend struct {
	interfaceTestStub
	fakeServiceBackend
}
