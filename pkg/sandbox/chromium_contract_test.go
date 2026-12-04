package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/browser"
)

func TestBackendBrowserRequiresKasmVNC(t *testing.T) {
	script := buildBackendBrowserLaunchScript(browser.DefaultConfig(), 1920, 1080)
	for _, want := range []string{"KasmVNC is required", "Chromium is not installed", "KasmVNC display is not ready", "export DISPLAY=:0", "BROWSER_BIN=$(command -v chromium)", "--remote-debugging-port=9223", "TCP:127.0.0.1:9223"} {
		if !strings.Contains(script, want) {
			t.Errorf("missing mandatory headed contract %q", want)
		}
	}
	if strings.Contains(script, "falling back") {
		t.Fatal("display failure must fail closed")
	}
	for _, script := range []string{script, buildLaunchScript("default", BrowserContainerConfig{}, 1920, 1080)} {
		cmd := exec.Command("/bin/sh", "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("shell syntax: %v: %s", err, out)
		}
	}
	path := t.TempDir()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+path)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "KasmVNC is required") {
		t.Fatalf("display service must be mandatory: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(path, "Xkasmvnc"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("/bin/sh", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+path)
	out, err = cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "Chromium is not installed") {
		t.Fatalf("native browser must be mandatory: %v: %s", err, out)
	}
}

func TestInstallUnsupportedEngineProducesNoCommands(t *testing.T) {
	for _, engine := range []string{"none", "custom", "remote", "unsupported"} {
		if got := BrowserContainerInstallCommands(engine, "x86_64", DistroDebianBookworm); len(got) != 0 {
			t.Errorf("engine %q must not provision browser: %v", engine, got)
		}
	}
}

func TestOpenShellImageNativeBrowserContract(t *testing.T) {
	data, err := os.ReadFile("../../docker/sandbox-openshell/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"add-apt-repository -y ppa:xtradeb/apps", "apt-get install -y --no-install-recommends chromium", "test -x /usr/bin/chromium", "kasmvncserver_noble_", "chmod 666 /etc/ssl/certs/ca-certificates.crt", "libnss3-tools"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("image missing %q", want)
		}
	}
}
