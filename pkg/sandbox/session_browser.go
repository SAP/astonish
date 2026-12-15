package sandbox

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// SessionBrowserState is the lifecycle state of a session-owned browser.
type SessionBrowserState string

const (
	SessionBrowserStopped  SessionBrowserState = "stopped"
	SessionBrowserStarting SessionBrowserState = "starting"
	SessionBrowserRunning  SessionBrowserState = "running"
	SessionBrowserStopping SessionBrowserState = "stopping"
	SessionBrowserFailed   SessionBrowserState = "failed"
)

// DefaultSessionBrowserIdle is how long an unused, unwatched browser stays up.
const DefaultSessionBrowserIdle = 10 * time.Minute

const sessionBrowserStopTimeout = 60 * time.Second

// SessionBrowserStatus is a point-in-time snapshot of a session browser.
type SessionBrowserStatus struct {
	State         SessionBrowserState
	ViewAvailable bool
	LastUsedAt    time.Time
	IdleTimeout   time.Duration
	Restarted     bool
	Viewers       int
	Err           string
}

// SessionBrowser owns one session's browser service. The browser belongs to
// the session, not to a turn: it starts on first use, survives turn release,
// and is stopped when neither tool use nor an open viewer touched it within
// the idle window. A connected viewer is never idled out.
type SessionBrowser struct {
	backend  SessionServiceBackend
	id       string
	viewport Viewport
	idle     time.Duration
	now      func() time.Time
	after    func(time.Duration, func()) sessionBrowserTimer

	mu       sync.Mutex
	state    SessionBrowserState
	changed  chan struct{}
	lastUsed time.Time
	viewers  int
	starts   int
	err      string
	timer    sessionBrowserTimer
	epoch    uint64
}

type sessionBrowserTimer interface{ Stop() bool }

type sessionBrowserKey struct {
	backend Backend
	id      string
}

var sessionBrowsers sync.Map // sessionBrowserKey -> *SessionBrowser

// GetSessionBrowser returns the session's browser controller, creating it on
// first use. It returns nil when the backend has no session service support.
func GetSessionBrowser(b Backend, id string, vp Viewport, idle time.Duration) *SessionBrowser {
	svc, ok := b.(SessionServiceBackend)
	if !ok || b == nil || id == "" {
		return nil
	}
	key := sessionBrowserKey{b, id}
	if v, ok := sessionBrowsers.Load(key); ok {
		return v.(*SessionBrowser)
	}
	v, _ := sessionBrowsers.LoadOrStore(key, newSessionBrowser(svc, id, vp, idle, time.Now, realSessionBrowserTimer))
	return v.(*SessionBrowser)
}

// LookupSessionBrowser returns an existing controller without creating one.
func LookupSessionBrowser(b Backend, id string) *SessionBrowser {
	if b == nil || id == "" {
		return nil
	}
	if v, ok := sessionBrowsers.Load(sessionBrowserKey{b, id}); ok {
		return v.(*SessionBrowser)
	}
	return nil
}

// ResetSessionBrowser marks the browser stopped because its compute is gone
// (removed, destroyed or replaced). No backend call is made.
func ResetSessionBrowser(b Backend, id string) {
	if sb := LookupSessionBrowser(b, id); sb != nil {
		sb.Reset()
	}
}

func realSessionBrowserTimer(d time.Duration, f func()) sessionBrowserTimer {
	return time.AfterFunc(d, f)
}

func newSessionBrowser(svc SessionServiceBackend, id string, vp Viewport, idle time.Duration, now func() time.Time, after func(time.Duration, func()) sessionBrowserTimer) *SessionBrowser {
	if idle <= 0 {
		idle = DefaultSessionBrowserIdle
	}
	return &SessionBrowser{backend: svc, id: id, viewport: vp, idle: idle, now: now, after: after, state: SessionBrowserStopped, changed: make(chan struct{})}
}

// notifyLocked wakes waiters after a state change.
func (s *SessionBrowser) notifyLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// Ensure makes the browser available, starting it if needed. restarted is
// true when this call started the browser again after an earlier run of it
// ended (idle release, failure or compute loss): open tabs were lost.
func (s *SessionBrowser) Ensure(ctx context.Context) (restarted bool, err error) {
	if ctx == nil {
		return false, errors.New("sandbox: nil session browser context")
	}
	for {
		s.mu.Lock()
		switch s.state {
		case SessionBrowserRunning:
			s.touchLocked()
			s.mu.Unlock()
			return false, nil
		case SessionBrowserStopped, SessionBrowserFailed:
			s.state = SessionBrowserStarting
			s.notifyLocked()
			epoch := s.epoch
			s.mu.Unlock()
			startErr := s.backend.StartSessionService(ctx, s.id, SessionServiceBrowser, s.viewport)
			s.mu.Lock()
			if epoch != s.epoch {
				// Reset raced the start: the compute it started on is gone.
				s.mu.Unlock()
				if startErr == nil {
					continue
				}
				return false, startErr
			}
			if startErr != nil {
				s.state, s.err = SessionBrowserFailed, startErr.Error()
				s.notifyLocked()
				s.mu.Unlock()
				return false, startErr
			}
			s.starts++
			s.state, s.err = SessionBrowserRunning, ""
			restarted = s.starts > 1
			s.touchLocked()
			s.notifyLocked()
			s.mu.Unlock()
			if restarted {
				slog.Info("session browser restarted", "component", "sandbox", "session", shortSession(s.id))
			}
			return restarted, nil
		default:
			wait := s.changed
			s.mu.Unlock()
			select {
			case <-wait:
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
	}
}

// Touch records browser use and restarts the idle window.
func (s *SessionBrowser) Touch() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.touchLocked()
}

func (s *SessionBrowser) touchLocked() {
	s.lastUsed = s.now()
	s.armLocked(s.idle)
}

func (s *SessionBrowser) armLocked(d time.Duration) {
	if s.timer != nil {
		s.timer.Stop()
	}
	if s.state != SessionBrowserRunning {
		s.timer = nil
		return
	}
	epoch := s.epoch
	s.timer = s.after(d, func() { s.idleFire(epoch) })
}

// ViewerOpened counts an open shared view; a watched browser is never idled out.
func (s *SessionBrowser) ViewerOpened() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.viewers++
	s.lastUsed = s.now()
}

// ViewerClosed ends one shared view and restarts the idle window.
func (s *SessionBrowser) ViewerClosed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.viewers > 0 {
		s.viewers--
	}
	s.touchLocked()
}

func (s *SessionBrowser) idleFire(epoch uint64) {
	s.mu.Lock()
	if epoch != s.epoch || s.state != SessionBrowserRunning {
		s.mu.Unlock()
		return
	}
	if s.viewers > 0 {
		s.armLocked(s.idle)
		s.mu.Unlock()
		return
	}
	if rest := s.idle - s.now().Sub(s.lastUsed); rest > 0 {
		s.armLocked(rest)
		s.mu.Unlock()
		return
	}
	s.state = SessionBrowserStopping
	s.timer = nil
	s.notifyLocked()
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), sessionBrowserStopTimeout)
	defer cancel()
	err := s.backend.StopSessionService(ctx, s.id, SessionServiceBrowser)
	s.mu.Lock()
	defer s.mu.Unlock()
	if epoch != s.epoch {
		return
	}
	if err != nil && !errors.Is(err, ErrComputeContainmentUnsupported) {
		s.state, s.err = SessionBrowserFailed, err.Error()
		slog.Warn("session browser idle stop failed", "component", "sandbox", "session", shortSession(s.id), "error", err)
	} else {
		s.state, s.err = SessionBrowserStopped, ""
		slog.Info("session browser released after idle", "component", "sandbox", "session", shortSession(s.id), "idle", s.idle)
	}
	s.notifyLocked()
}

// Reset marks the browser stopped without a backend call: its compute is gone.
func (s *SessionBrowser) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.epoch++
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.state, s.err = SessionBrowserStopped, ""
	s.notifyLocked()
}

// Status returns a snapshot for the session browser status endpoint.
func (s *SessionBrowser) Status() SessionBrowserStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return SessionBrowserStatus{State: s.state, ViewAvailable: s.state == SessionBrowserRunning, LastUsedAt: s.lastUsed, IdleTimeout: s.idle, Restarted: s.starts > 1, Viewers: s.viewers, Err: s.err}
}
