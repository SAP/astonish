package astonish

import "testing"

// Local drills target operator dev servers on this host. Literal loopback must
// be reachable (as in Code mode) while private networks stay blocked.
func TestLocalDrillBrowserGuardAllowsLoopbackOnly(t *testing.T) {
	b := &browserToolExecutor{headless: true}
	if err := b.ensureInit(); err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, url := range []string{"http://127.0.0.1:9393/#/chat", "http://localhost:5173/"} {
		if err := b.guard.Check(url); err != nil {
			t.Fatalf("%s blocked: %v", url, err)
		}
	}
	for _, url := range []string{"http://10.0.0.5/", "http://192.168.1.1/", "file:///etc/passwd"} {
		if err := b.guard.Check(url); err == nil {
			t.Fatalf("%s allowed", url)
		}
	}
}
