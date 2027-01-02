package openshell

import (
	"context"
	"errors"
	"testing"
)

// ---------------------------------------------------------------------------
// EnsureOrgNetwork / DeleteOrgNetwork
// ---------------------------------------------------------------------------

func TestEnsureOrgNetwork_Noop(t *testing.T) {
	gw := &mockGateway{}
	b := newTestBackendWithGateway(t, gw)

	if err := b.EnsureOrgNetwork(context.Background(), "acme"); err != nil {
		t.Fatalf("EnsureOrgNetwork: %v", err)
	}
}

func TestEnsureOrgNetwork_CancelledContext(t *testing.T) {
	b := newTestBackend(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.EnsureOrgNetwork(ctx, "x"); err == nil {
		t.Fatal("expected error for cancelled context")
	}
}

func TestDeleteOrgNetwork_Noop(t *testing.T) {
	gw := &mockGateway{}
	b := newTestBackendWithGateway(t, gw)

	if err := b.DeleteOrgNetwork(context.Background(), "acme"); err != nil {
		t.Fatalf("DeleteOrgNetwork: %v", err)
	}
}

// ---------------------------------------------------------------------------
// ExposePort
// ---------------------------------------------------------------------------

func TestExposePort_Success(t *testing.T) {
	gw := &mockGateway{}
	b := newTestBackendWithGateway(t, gw)
	seedSession(t, b, "sess-expose", "sb-expose")

	addr, err := b.ExposePort(context.Background(), "sess-expose", 8080, "tcp")
	if err != nil {
		t.Fatalf("ExposePort: %v", err)
	}
	if addr.Port != 8080 {
		t.Errorf("Port = %d, want 8080", addr.Port)
	}
	if addr.Protocol != "tcp" {
		t.Errorf("Protocol = %q, want %q", addr.Protocol, "tcp")
	}
	if addr.Host == "" {
		t.Error("Host should not be empty")
	}
}

func TestExposePort_DefaultProtocol(t *testing.T) {
	gw := &mockGateway{}
	b := newTestBackendWithGateway(t, gw)
	seedSession(t, b, "sess-defproto", "sb-defproto")

	addr, err := b.ExposePort(context.Background(), "sess-defproto", 3000, "")
	if err != nil {
		t.Fatalf("ExposePort: %v", err)
	}
	if addr.Protocol != "tcp" {
		t.Errorf("Protocol = %q, want default %q", addr.Protocol, "tcp")
	}
}

func TestExposePort_InvalidPort(t *testing.T) {
	gw := &mockGateway{}
	b := newTestBackendWithGateway(t, gw)

	_, err := b.ExposePort(context.Background(), "sess", 0, "tcp")
	if err == nil {
		t.Fatal("expected error for port 0")
	}

	_, err = b.ExposePort(context.Background(), "sess", 70000, "tcp")
	if err == nil {
		t.Fatal("expected error for port > 65535")
	}
}

func TestExposePort_EmptySessionID(t *testing.T) {
	gw := &mockGateway{}
	b := newTestBackendWithGateway(t, gw)

	_, err := b.ExposePort(context.Background(), "", 80, "tcp")
	if err == nil {
		t.Fatal("expected error for empty sessionID")
	}
}

func TestExposePort_NilGateway(t *testing.T) {
	b := newTestBackend(t)
	_, err := b.ExposePort(context.Background(), "x", 80, "tcp")
	if !errors.Is(err, ErrNotImplementedYet) {
		t.Errorf("got %v, want ErrNotImplementedYet", err)
	}
}

func TestExposePort_SessionNotFound(t *testing.T) {
	gw := &mockGateway{}
	b := newTestBackendWithGateway(t, gw)

	_, err := b.ExposePort(context.Background(), "ghost", 80, "tcp")
	if err == nil {
		t.Fatal("expected error for nonexistent session")
	}
}

// ---------------------------------------------------------------------------
// UnexposePort
// ---------------------------------------------------------------------------

func TestUnexposePort_Success(t *testing.T) {
	gw := &mockGateway{}
	b := newTestBackendWithGateway(t, gw)
	seedSession(t, b, "sess-unexpose", "sb-unexpose")

	// Expose first to have something to unexpose.
	_, _ = b.ExposePort(context.Background(), "sess-unexpose", 8080, "tcp")

	if err := b.UnexposePort(context.Background(), "sess-unexpose", 8080); err != nil {
		t.Fatalf("UnexposePort: %v", err)
	}
}

func TestUnexposePort_SessionGoneIsNoop(t *testing.T) {
	gw := &mockGateway{}
	b := newTestBackendWithGateway(t, gw)

	// Should not error for nonexistent session.
	if err := b.UnexposePort(context.Background(), "ghost", 8080); err != nil {
		t.Fatalf("UnexposePort on ghost session: %v", err)
	}
}

func TestUnexposePort_InvalidPort(t *testing.T) {
	gw := &mockGateway{}
	b := newTestBackendWithGateway(t, gw)

	if err := b.UnexposePort(context.Background(), "x", 0); err == nil {
		t.Fatal("expected error for port 0")
	}
}

func TestUnexposePort_NilGateway(t *testing.T) {
	b := newTestBackend(t)
	err := b.UnexposePort(context.Background(), "x", 80)
	if !errors.Is(err, ErrNotImplementedYet) {
		t.Errorf("got %v, want ErrNotImplementedYet", err)
	}
}
