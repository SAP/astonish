package agent

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/provider/llmerror"
	"google.golang.org/adk/session"
)

// providerRetryPolicy bounds automatic replay of model requests that failed
// before any output was produced. Delays grow exponentially (with jitter) up to
// MaxDelay, and retrying stops when either MaxAttempts or MaxElapsed is spent.
type providerRetryPolicy struct {
	BaseDelay   time.Duration
	MaxDelay    time.Duration
	MaxElapsed  time.Duration
	MaxAttempts int
	Jitter      float64 // fraction of the delay, e.g. 0.2 => ±20%
}

// defaultProviderRetryPolicy yields 2s, 4s, 8s, 16s, 32s, 60s, 60s… for up to
// ten retries or fifteen minutes. Tests may override it.
var defaultProviderRetryPolicy = providerRetryPolicy{
	BaseDelay:   2 * time.Second,
	MaxDelay:    60 * time.Second,
	MaxElapsed:  15 * time.Minute,
	MaxAttempts: 10,
	Jitter:      0.2,
}

// delay returns the wait before retry number attempt (zero-based). A
// provider-supplied Retry-After wins, capped at MaxDelay.
func (p providerRetryPolicy) delay(attempt int, err error) time.Duration {
	if ra := llmerror.GetRetryAfter(err); ra > 0 {
		return min(ra, p.MaxDelay)
	}
	d := p.BaseDelay
	for i := 0; i < attempt && d < p.MaxDelay; i++ {
		d *= 2
	}
	d = min(d, p.MaxDelay)
	if p.Jitter > 0 {
		// #nosec G404 -- jitter only spreads retries; not security relevant.
		d += time.Duration((rand.Float64()*2 - 1) * p.Jitter * float64(d))
	}
	return max(d, 0)
}

// providerRetrier tracks one contiguous run of transient failures. A model
// response that arrives successfully resets it, so a long turn with many
// model calls gets a fresh budget after each recovery.
type providerRetrier struct {
	policy   providerRetryPolicy
	now      func() time.Time
	attempts int
	started  time.Time
}

func newProviderRetrier(policy providerRetryPolicy) *providerRetrier {
	return &providerRetrier{policy: policy, now: time.Now}
}

func (r *providerRetrier) reset() {
	r.attempts = 0
	r.started = time.Time{}
}

// next reports whether another retry is allowed and how long to wait first.
func (r *providerRetrier) next(err error) (time.Duration, bool) {
	now := r.now()
	if r.attempts == 0 {
		r.started = now
	}
	if r.attempts >= r.policy.MaxAttempts {
		return 0, false
	}
	wait := r.policy.delay(r.attempts, err)
	if r.policy.MaxElapsed > 0 && now.Add(wait).Sub(r.started) > r.policy.MaxElapsed {
		return 0, false
	}
	r.attempts++
	return wait, true
}

// isTransientProviderError reports whether a failed model request can be
// replayed safely. Classified provider errors keep their own Retryable flag.
// Raw transport failures (no response headers, reset connections, DNS or TLS
// hiccups, per-request deadlines) are transient while the caller's context is
// still live. Streams that already delivered output and user cancellation are
// never retried.
func isTransientProviderError(ctx context.Context, err error) bool {
	if err == nil || (ctx != nil && ctx.Err() != nil) {
		return false
	}
	var interrupted *llmerror.InterruptedStreamError
	if errors.As(err, &interrupted) {
		return false
	}
	var llmErr *llmerror.LLMError
	if errors.As(err, &llmErr) {
		return llmErr.Retryable
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{
		"timeout awaiting response headers",
		"tls handshake timeout",
		"i/o timeout",
		"connection reset by peer",
		"connection refused",
		"broken pipe",
		"http2: client connection lost",
		"http2: server sent goaway",
		"server closed idle connection",
		"no such host",
		"unexpected eof",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// providerRetryNotice is a content-free status event: it updates the TUI and
// Studio spinner through the existing _spinner_text state contract without
// entering model-visible history.
func providerRetryNotice(attempt int, wait time.Duration, err error) *session.Event {
	reason := err.Error()
	if len(reason) > 160 {
		reason = reason[:160] + "…"
	}
	text := fmt.Sprintf("Model request failed (%s). Retrying in %s (attempt %d)…", reason, wait.Round(time.Second), attempt)
	event := session.NewEvent("")
	event.Author = "system"
	event.Actions.StateDelta = map[string]any{"_spinner_text": text}
	return event
}

// sleepContext waits for d or until ctx is done.
func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
