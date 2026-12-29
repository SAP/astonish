package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestPortsParseLsof(t *testing.T) {
	listen := "p100\nf5\nn127.0.0.1:3000\nf6\nn[::1]:3000\np200\nf3\nn*:8080\np300\nn10.0.0.5:9000\np400\nn127.0.0.1:5000->127.0.0.1:61000\np500\nnlocalhost:4000\n"
	got := parseLsofListen(listen)
	want := []lsofListen{{100, 3000}, {100, 3000}, {200, 8080}, {500, 4000}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("listen = %v, want %v", got, want)
	}
	cwd := parseLsofCwd("p100\nfcwd\nn/Users/me/app\np200\nfcwd\nn/tmp\n")
	if cwd[100] != "/Users/me/app" || cwd[200] != "/tmp" {
		t.Fatalf("cwd = %v", cwd)
	}
}

// startHTTPServer runs python3 -m http.server on a free port with cwd dir.
func startHTTPServer(t *testing.T, dir string) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	cmd := exec.Command("python3", "-m", "http.server", fmt.Sprint(port), "--bind", "127.0.0.1")
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		t.Skipf("python3 unavailable: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			_ = c.Close()
			return port
		}
		if time.Now().After(deadline) {
			t.Fatalf("http.server did not listen on %d", port)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestPortsListsServersStartedInTheFolder(t *testing.T) {
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("lsof not available")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	e, dir := workbenchEngine(t, nil)
	inside := startHTTPServer(t, dir)
	outside := startHTTPServer(t, t.TempDir())
	var body struct {
		Status string      `json:"status"`
		Ports  []localPort `json:"ports"`
	}
	resp := e.do(t, http.MethodGet, e.sessionURL("s1", "ports"), nil, auth())
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Status != PortsOK {
		t.Fatalf("status = %q", body.Status)
	}
	found := map[int]localPort{}
	for _, p := range body.Ports {
		found[p.Port] = p
	}
	p, ok := found[inside]
	if !ok || p.URL != fmt.Sprintf("http://localhost:%d", inside) || p.PreviewURL != p.URL {
		t.Fatalf("server in the folder not listed: %+v (want %d)", body.Ports, inside)
	}
	if _, ok := found[outside]; ok {
		t.Fatalf("server outside the folder listed: %+v", body.Ports)
	}
}

func TestPortsUnavailableWithoutLsof(t *testing.T) {
	s := &server{}
	t.Cleanup(setLoginEnvForTest([]string{"PATH=" + t.TempDir()}))
	if _, err := os.Stat("/usr/sbin/lsof"); err == nil {
		t.Skip("lsof is at a fixed path on this system")
	}
	if _, ok := s.scanPorts(context.Background(), t.TempDir()); ok {
		t.Fatal("scan without lsof reported ok")
	}
}

func TestDevOriginPorts(t *testing.T) {
	got := devOriginPorts([]string{"http://localhost:1420", "http://127.0.0.1:5173", "https://example.com:8443", "http://localhost", "not a url"})
	if !got[1420] || !got[5173] || got[8443] || len(got) != 2 {
		t.Fatalf("devOriginPorts = %v", got)
	}
}

// The app's own UI dev server (a DevOrigins port) is not listed even when it
// runs inside the session's folder (developing Astonish in Astonish).
func TestPortsHidesTheAppsOwnDevServer(t *testing.T) {
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("lsof not available")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	dir := t.TempDir()
	dev := startHTTPServer(t, dir)
	other := startHTTPServer(t, dir)
	s := &server{hiddenPorts: devOriginPorts([]string{fmt.Sprintf("http://localhost:%d", dev)})}
	ports, ok := s.scanPorts(context.Background(), dir)
	if !ok {
		t.Skip("lsof scan unavailable")
	}
	found := map[int]bool{}
	for _, p := range ports {
		found[p.Port] = true
	}
	if found[dev] {
		t.Fatalf("app dev server %d listed: %+v", dev, ports)
	}
	if !found[other] {
		t.Fatalf("project server %d missing: %+v", other, ports)
	}
}
