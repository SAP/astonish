package sandbox

import (
	"context"
	"net"
)

// Supervisor operations for the session service. Unlike runs, the session
// service is not tied to a turn: it survives run termination and is stopped
// explicitly (idle release, compute replacement, removal or destruction).
const (
	RunSupervisorServiceStart  = "service-start"
	RunSupervisorServiceStop   = "service-stop"
	RunSupervisorServiceStatus = "service-status"
)

// SessionServiceID names a fixed, trusted session service. It is a closed set:
// callers can never supply argv, environment or a working directory for it.
type SessionServiceID string

// SessionServiceBrowser is the headed Chromium + KasmVNC desktop.
const SessionServiceBrowser SessionServiceID = "browser"

// SessionServiceState is the observed state of a session service.
type SessionServiceState string

const (
	SessionServiceStopped SessionServiceState = "stopped"
	SessionServiceRunning SessionServiceState = "running"
)

// Viewport is the display geometry for the browser session service.
type Viewport struct {
	W int `json:"w,omitempty"`
	H int `json:"h,omitempty"`
}

// SessionPortDialer is an optional backend capability: it connects to a
// loopback port inside a managed session through the trusted outer binary
// (astonish-host run-supervisor port-relay). It needs no run token and never
// executes anything from the session overlay. Callers own port authorization.
// ErrComputeContainmentUnsupported means the session is not managed.
type SessionPortDialer interface {
	DialSessionPortTrusted(ctx context.Context, sessionID string, port int) (net.Conn, error)
}

// SessionServiceBackend is an optional backend capability that starts, stops
// and inspects a fixed session service in a managed session.
// ErrComputeContainmentUnsupported means the session is not managed.
type SessionServiceBackend interface {
	StartSessionService(ctx context.Context, sessionID string, svc SessionServiceID, vp Viewport) error
	StopSessionService(ctx context.Context, sessionID string, svc SessionServiceID) error
	SessionServiceStatus(ctx context.Context, sessionID string, svc SessionServiceID) (SessionServiceState, error)
}
