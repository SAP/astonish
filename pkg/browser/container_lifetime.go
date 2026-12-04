package browser

// DetachContainerConnection releases only this request's CDP transport. The
// session-owned Chromium window and KasmVNC display remain available to a human
// viewer and a later request. Tool authority is canceled by the calling runtime.
func (m *Manager) DetachContainerConnection() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.SandboxEnabled || m.containerDisconnect == nil {
		return
	}
	for _, capture := range m.responseCaptures {
		_ = capture.Stop()
	}
	m.responseCaptures = nil
	_ = m.containerDisconnect()
	m.containerDisconnect = nil
	m.browser, m.incognito, m.activePg = nil, nil, nil
}

// ReleaseContainerConnection drops attempt-owned resources without closing the
// session's browser or revoking another turn's active visual sharing token.
func (m *Manager) ReleaseContainerConnection() {
	m.DetachContainerConnection()
	m.mu.Lock()
	if m.containerDisconnect == nil && m.browser == nil && m.SandboxEnabled {
		m.containerName, m.containerIP = "", ""
	}
	m.mu.Unlock()
	m.Cleanup()
}
