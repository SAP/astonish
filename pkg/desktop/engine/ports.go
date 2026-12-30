package engine

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// portScanTimeout bounds one lsof run.
const portScanTimeout = 3 * time.Second

// PortsStatus is the status of a ports scan.
const (
	PortsOK          = "ok"
	PortsUnavailable = "unavailable"
)

// localPort mirrors the Code Cloud CodePort.
type localPort struct {
	Port       int    `json:"port"`
	URL        string `json:"url"`
	PreviewURL string `json:"previewUrl"`
}

// lsofListen is one listening socket from `lsof -Fpn`.
type lsofListen struct {
	pid  int
	port int
}

// parseLsofListen parses `lsof -nP -iTCP -sTCP:LISTEN -Fpn` output and keeps
// sockets bound to loopback or every address (a dev server the user can open
// on localhost).
func parseLsofListen(out string) []lsofListen {
	var res []lsofListen
	pid := 0
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			pid, _ = strconv.Atoi(line[1:])
		case 'n':
			name := line[1:]
			if i := strings.Index(name, "->"); i >= 0 {
				continue // a connection, not a listener
			}
			host, portStr, err := net.SplitHostPort(name)
			if err != nil {
				continue
			}
			port, err := strconv.Atoi(portStr)
			if err != nil || port <= 0 || pid <= 0 {
				continue
			}
			if !localListenHost(host) {
				continue
			}
			res = append(res, lsofListen{pid: pid, port: port})
		}
	}
	return res
}

func localListenHost(host string) bool {
	host = strings.Trim(host, "[]")
	switch host {
	case "*", "localhost", "0.0.0.0", "::":
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// parseLsofCwd parses `lsof -a -d cwd -p <pids> -Fpn` into pid -> cwd.
func parseLsofCwd(out string) map[int]string {
	res := map[int]string{}
	pid := 0
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			pid, _ = strconv.Atoi(line[1:])
		case 'n':
			if pid > 0 {
				res[pid] = line[1:]
			}
		}
	}
	return res
}

// scanPorts lists dev servers listening on localhost whose process works
// inside root. ok is false when lsof is not available.
func (s *server) scanPorts(ctx context.Context, root string) ([]localPort, bool) {
	env := LoginEnv(ctx)
	lsof, found := lookPathIn(env, "lsof")
	if !found {
		for _, p := range []string{"/usr/sbin/lsof", "/usr/bin/lsof"} {
			if _, err := os.Stat(p); err == nil {
				lsof, found = p, true
				break
			}
		}
	}
	if !found {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, portScanTimeout)
	defer cancel()
	run := func(args ...string) string {
		cmd := exec.CommandContext(ctx, lsof, args...) // #nosec G204 -- fixed program, numeric pids
		cmd.Env = env
		killGroupOnCancel(cmd)
		cmd.WaitDelay = subprocessWaitDelay
		out, _ := cmd.Output() // lsof exits 1 when nothing matches
		return string(out)
	}
	listens := parseLsofListen(run("-nP", "-iTCP", "-sTCP:LISTEN", "-Fpn"))
	self := os.Getpid()
	pids := map[int]bool{}
	for _, l := range listens {
		if l.pid != self && l.port != s.port && !s.hiddenPorts[l.port] {
			pids[l.pid] = true
		}
	}
	if len(pids) == 0 {
		return []localPort{}, true
	}
	list := make([]string, 0, len(pids))
	for p := range pids {
		list = append(list, strconv.Itoa(p))
	}
	sort.Strings(list)
	cwds := parseLsofCwd(run("-a", "-d", "cwd", "-p", strings.Join(list, ","), "-Fpn"))
	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		rootReal = root
	}
	seen := map[int]bool{}
	ports := []localPort{}
	for _, l := range listens {
		if !pids[l.pid] || seen[l.port] {
			continue
		}
		cwd, ok := cwds[l.pid]
		if !ok {
			continue
		}
		if real, err := filepath.EvalSymlinks(cwd); err == nil {
			cwd = real
		}
		if !within(rootReal, cwd) {
			continue
		}
		seen[l.port] = true
		u := "http://localhost:" + strconv.Itoa(l.port)
		ports = append(ports, localPort{Port: l.port, URL: u, PreviewURL: u})
	}
	sort.Slice(ports, func(i, j int) bool { return ports[i].Port < ports[j].Port })
	return ports, true
}

func (s *server) handlePorts(w http.ResponseWriter, r *http.Request, root string) {
	ports, ok := s.scanPorts(r.Context(), root)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"status": PortsUnavailable, "ports": []localPort{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": PortsOK, "ports": ports})
}

// devOriginPorts returns the ports of loopback dev origins (the app's own UI
// dev server, e.g. Vite on http://localhost:1420 under `tauri dev`). Preview
// hides them: they are the app itself, not something the session started.
func devOriginPorts(origins []string) map[int]bool {
	out := map[int]bool{}
	for _, o := range origins {
		u, err := url.Parse(o)
		if err != nil || u.Port() == "" || !isLoopbackHost(u.Hostname()) {
			continue
		}
		if p, err := strconv.Atoi(u.Port()); err == nil {
			out[p] = true
		}
	}
	return out
}
