package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/mock"
)

// sessionDataBackend adds SessionDataBackend to the mock backend and records
// the order of calls relative to the container's existence.
type sessionDataBackend struct {
	*mock.MockBackend
	mu    sync.Mutex
	calls []string
	err   error
}

func (b *sessionDataBackend) PrepareSessionData(_ context.Context, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	// Must run after the container is ready.
	if st, err := b.SessionState(context.Background(), id); err != nil || st != sandbox.SessionStateRunning {
		b.calls = append(b.calls, "not-ready:"+id)
	} else {
		b.calls = append(b.calls, id)
	}
	return b.err
}

func (b *sessionDataBackend) snapshot() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.calls...)
}

func newSessionDataEnv(t *testing.T, prepErr error) (*codeTestEnv, *sessionDataBackend) {
	t.Helper()
	env := newCodeTestEnv(t, true)
	sd := &sessionDataBackend{MockBackend: env.backend, err: prepErr}
	GetChatManager().components.SandboxPool = sandbox.NewBackendPool(sd, sandbox.ResourceLimits{})
	return env, sd
}

func TestCodeProvisionPreparesSessionData(t *testing.T) {
	env, sd := newSessionDataEnv(t, nil)
	s := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/sessions", nil))
	waitCodeSessionReady(t, env, s.ID)
	if got := sd.snapshot(); len(got) != 1 || got[0] != s.ID {
		t.Fatalf("create: want one ready call, got %v", got)
	}
	if rec := env.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/pause", nil); rec.Code != http.StatusOK {
		t.Fatalf("pause = %d %s", rec.Code, rec.Body.String())
	}
	if rec := env.do(t, http.MethodPost, "/api/code/sessions/"+s.ID+"/resume", nil); rec.Code != http.StatusOK {
		t.Fatalf("resume = %d %s", rec.Code, rec.Body.String())
	}
	if got := sd.snapshot(); len(got) != 2 || got[1] != s.ID {
		t.Fatalf("resume: want a second ready call, got %v", got)
	}
}

func TestCodeProvisionSessionDataErrorFails(t *testing.T) {
	env, _ := newSessionDataEnv(t, errors.New("mount: permission denied"))
	s := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/sessions", nil))
	v := waitCodeStartup(t, s.ID)
	if v.Error == "" || !strings.Contains(v.Error, "prepare session data folder") {
		t.Fatalf("startup must fail loudly, got %+v", v)
	}
}

func TestCodeProvisionSkipsSessionDataWhenUnsupported(t *testing.T) {
	env := newCodeTestEnv(t, true)
	s := decodeCodeSession(t, env.do(t, http.MethodPost, "/api/code/sessions", nil))
	waitCodeSessionReady(t, env, s.ID)
}

func TestCodeSetupPromptMentionsSessionData(t *testing.T) {
	m := mock.New()
	if h := codeSessionDataHint(sandbox.NewBackendPool(m, sandbox.ResourceLimits{})); h != "" {
		t.Fatalf("unsupported backend must have no hint: %q", h)
	}
	if h := codeSessionDataHint(nil); h != "" {
		t.Fatalf("nil pool hint: %q", h)
	}
	h := codeSessionDataHint(sandbox.NewBackendPool(&sessionDataBackend{MockBackend: m}, sandbox.ResourceLimits{}))
	for _, want := range []string{"/astonish/session-data", "ASTONISH_SESSION_DATA", ".wh.", "ASTONISH_SANDBOX_DIR=/astonish/session-data/astonish", "NOT saved into environments"} {
		if !strings.Contains(h, want) {
			t.Fatalf("hint missing %q: %s", want, h)
		}
	}
	// The scoped backend wrapper forwards (or reports unsupported).
	if err := (&codeScopedBackend{Backend: m}).PrepareSessionData(context.Background(), "x"); !errors.Is(err, sandbox.ErrSessionDataUnsupported) {
		t.Fatalf("scoped unsupported: %v", err)
	}
	sd := &sessionDataBackend{MockBackend: m}
	if err := (&codeScopedBackend{Backend: sd}).PrepareSessionData(context.Background(), "x"); err != nil || len(sd.snapshot()) != 1 {
		t.Fatalf("scoped forward: %v %v", err, sd.snapshot())
	}
}
