package openshell

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestStandardBrowserLaunchContract(t *testing.T) {
	script := buildBrowserLaunchScript(BrowserLaunchConfig{Proxy: "http://proxy:8080"}, 1366, 768, defaultKasmVNCPort)
	for _, want := range []string{"KasmVNC is required", "Chromium is not installed", "KasmVNC display is not ready", "BROWSER_BIN=$(command -v chromium)", "--remote-debugging-port=9223", "TCP:127.0.0.1:9223", "-websocketPort 6901", "export DISPLAY=:0", "--proxy-server=http://proxy:8080", "openshell-proxy-ca", "exec sleep infinity"} {
		if !strings.Contains(script, want) {
			t.Errorf("missing %q", want)
		}
	}
	cmd := exec.Command("/bin/sh", "-n")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("shell syntax: %v: %s", err, out)
	}
	cmd = exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "KasmVNC is required") {
		t.Fatalf("must fail before launching without display service: %v: %s", err, out)
	}
}
