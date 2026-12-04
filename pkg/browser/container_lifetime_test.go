package browser

import (
	"github.com/go-rod/rod"
	"testing"
)

func TestDetachContainerConnectionPreservesBrowserProcess(t *testing.T) {
	mgr := NewManager(DefaultConfig())
	mgr.SandboxEnabled = true
	disconnected := 0
	mgr.containerDisconnect = func() error { disconnected++; return nil }
	mgr.browser = rod.New()
	mgr.containerName = "retained-sharing"
	process := &sharingProcessCloser{}
	mgr.browserProcess = process
	mgr.DetachContainerConnection()
	mgr.DetachContainerConnection()
	if disconnected != 1 || process.closed || mgr.browser != nil || mgr.containerName != "retained-sharing" {
		t.Fatal("detach must close only the request connection, not the session browser")
	}
	mgr.Cleanup()
	if !process.closed {
		t.Fatal("final cleanup did not release process")
	}
}

type sharingProcessCloser struct{ closed bool }

func (c *sharingProcessCloser) Close() error { c.closed = true; return nil }
