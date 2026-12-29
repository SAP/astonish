//go:build windows

package engine

import "net/http"

// terminalManager is a no-op on Windows (no PTY terminal yet).
type terminalManager struct{}

func newTerminalManager() *terminalManager { return &terminalManager{} }

func (m *terminalManager) stopAll() {}

func (s *server) handleTerminal(w http.ResponseWriter, _ *http.Request, _ string) {
	writeError(w, http.StatusNotImplemented, "terminal is not supported on this platform")
}
