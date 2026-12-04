package sandbox

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/browser"
	"github.com/gorilla/websocket"
)

// TestChromiumKasmVNCLive provisions only a disposable container. Opt in explicitly;
// it needs Docker, internet access for the production installer, and ~1GB of space.
func TestChromiumKasmVNCLive(t *testing.T) {
	if os.Getenv("ASTONISH_TEST_CHROMIUM_KASMVNC") != "1" {
		t.Skip("set ASTONISH_TEST_CHROMIUM_KASMVNC=1 for disposable Docker acceptance")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
	defer cancel()
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	arch := docker("info", "--format", "{{.Architecture}}")
	if arch == "arm64" {
		arch = "aarch64"
	}
	if arch == "amd64" {
		arch = "x86_64"
	}
	if arch != "aarch64" && arch != "x86_64" {
		t.Fatalf("unsupported Docker architecture %q", arch)
	}
	name := fmt.Sprintf("astonish-chromium-acceptance-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		out, err := exec.CommandContext(cleanupCtx, "docker", "rm", "-f", name).CombinedOutput()
		if err != nil {
			t.Errorf("disposable container cleanup: %v: %s", err, out)
		} else {
			t.Logf("Removed disposable container %s", name)
		}
	})
	docker("run", "-d", "--name", name, "--shm-size=256m", "-p", "127.0.0.1::9222", "-p", "127.0.0.1::6901", "debian:bookworm", "sleep", "infinity")
	t.Logf("Created isolated container %s (%s)", name, arch)
	t.Cleanup(func() {
		if t.Failed() {
			diagnosticCtx, diagnosticCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer diagnosticCancel()
			out, _ := exec.CommandContext(diagnosticCtx, "docker", "exec", name, "sh", "-c", "cat /tmp/astonish-browser.log /tmp/kasmvnc_start.log /tmp/acceptance-launch.log 2>/dev/null").CombinedOutput()
			t.Logf("Launch diagnostics:\n%s", out)
		}
	})
	commands := BrowserContainerInstallCommands("default", arch, DistroDebianBookworm)
	for i, command := range commands {
		t.Logf("Production install %d/%d: %s", i+1, len(commands), command[0])
		args := append([]string{"exec", "-e", "DEBIAN_FRONTEND=noninteractive", name}, command...)
		docker(args...)
	}
	t.Logf("Installed %s", docker("exec", name, "chromium", "--version"))
	script := buildBackendBrowserLaunchScript(browser.DefaultConfig(), 1280, 720)
	// Download/package tools are replaced only in this disposable container's
	// launch PATH. Any launch-time download attempt makes the acceptance fail.
	docker("exec", name, "sh", "-c", `mkdir -p /tmp/no-download
for cmd in wget curl apt apt-get pip pip3; do
 printf '#!/bin/sh\necho "$0 $*" >> /tmp/launch-download-attempts\nexit 97\n' > /tmp/no-download/$cmd
 chmod +x /tmp/no-download/$cmd
done`)
	encoded := base64.StdEncoding.EncodeToString([]byte(script))
	docker("exec", name, "sh", "-c", "printf '%s' '"+encoded+"' | base64 -d > /tmp/acceptance-launch.sh")
	docker("exec", "-d", "-e", "PATH=/tmp/no-download:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", name, "sh", "-c", "sh /tmp/acceptance-launch.sh > /tmp/acceptance-launch.log 2>&1")
	endpoint := "http://" + docker("port", name, "9222/tcp")
	client := &http.Client{Timeout: 3 * time.Second}
	get := func(address string) ([]byte, error) {
		resp, err := client.Get(address)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, body)
		}
		return body, err
	}
	var pages []struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		data, err := get(endpoint + "/json/list")
		if err == nil && json.Unmarshal(data, &pages) == nil && len(pages) > 0 {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if len(pages) == 0 {
		t.Fatal("production launch did not expose CDP")
	}
	wsURL, err := url.Parse(pages[0].WebSocketDebuggerURL)
	if err != nil {
		t.Fatal(err)
	}
	hostURL, _ := url.Parse(endpoint)
	wsURL.Host = hostURL.Host
	ws, _, err := websocket.DefaultDialer.DialContext(ctx, wsURL.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	_ = ws.SetReadDeadline(time.Now().Add(30 * time.Second))
	id := 0
	call := func(method string, params map[string]any) json.RawMessage {
		t.Helper()
		id++
		if err := ws.WriteJSON(map[string]any{"id": id, "method": method, "params": params}); err != nil {
			t.Fatal(err)
		}
		for {
			var response struct {
				ID     int             `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  json.RawMessage `json:"error"`
			}
			if err := ws.ReadJSON(&response); err != nil {
				t.Fatal(err)
			}
			if response.ID != id {
				continue
			}
			if len(response.Error) > 0 {
				t.Fatalf("%s: %s", method, response.Error)
			}
			return response.Result
		}
	}
	call("Page.enable", nil)
	result := call("Page.navigate", map[string]any{"url": "data:text/html,<title>Chromium KasmVNC acceptance</title><h1>Headed native Chromium</h1>"})
	if strings.Contains(string(result), "errorText") {
		t.Fatalf("navigation failed: %s", result)
	}
	for i := 0; i < 20; i++ {
		result = call("Runtime.evaluate", map[string]any{"expression": "document.title", "returnByValue": true})
		if strings.Contains(string(result), "Chromium KasmVNC acceptance") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(string(result), "Chromium KasmVNC acceptance") {
		t.Fatalf("CDP title: %s", result)
	}
	t.Logf("CDP navigation and title verified: %s", result)
	var screenshot struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(call("Page.captureScreenshot", nil), &screenshot); err != nil {
		t.Fatal(err)
	}
	png, err := base64.StdEncoding.DecodeString(screenshot.Data)
	if err != nil || len(png) < 8 || string(png[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("invalid screenshot: %v (%d bytes)", err, len(png))
	}
	t.Logf("CDP screenshot verified: %d PNG bytes", len(png))
	argv := docker("exec", name, "sh", "-c", `for p in /proc/[0-9]*/cmdline; do
 [ "$(cat "${p%/cmdline}/comm" 2>/dev/null)" = chromium ] || continue
 args=$(tr '\0' ' ' < "$p")
 case "$args" in *--remote-debugging-port=9223*)
  case "$args" in *--headless*) exit 1;; esac
  tr '\0' '\n' < "${p%/cmdline}/environ" | grep -qx 'DISPLAY=:0' || exit 2
  echo "$args"; echo 'DISPLAY=:0'; exit 0;;
 esac
done
exit 3`)
	t.Logf("Headed process verified: %s", argv)
	html, err := get("http://" + docker("port", name, "6901/tcp") + "/")
	if err != nil || !strings.Contains(strings.ToLower(string(html)), "<html") {
		t.Fatalf("KasmVNC client: %v: %s", err, html)
	}
	t.Logf("KasmVNC HTTP 6901 client verified: %d bytes", len(html))
	docker("exec", name, "sh", "-c", "test ! -e /tmp/launch-download-attempts && grep -q 'DONE: browser ready' /tmp/acceptance-launch.log")
	t.Log("Production launcher ready; no launch-time download command invoked")
}
