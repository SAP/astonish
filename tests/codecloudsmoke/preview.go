package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func init() { register("preview", previewStage) }

const previewPort = 8765

type previewPortInfo struct {
	Port       int    `json:"port"`
	URL        string `json:"url"`
	PreviewURL string `json:"previewUrl"`
}

// ports fetches the session's detected preview ports.
func (h *harness) ports(id string) (string, []previewPortInfo, error) {
	code, data, err := h.request(http.MethodGet, "/api/code/sessions/"+id+"/ports", nil)
	if err != nil {
		return "", nil, err
	}
	if code != http.StatusOK {
		return "", nil, fmt.Errorf("ports: HTTP %d %s", code, data)
	}
	var resp struct {
		Status string            `json:"status"`
		Ports  []previewPortInfo `json:"ports"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", nil, err
	}
	return resp.Status, resp.Ports, nil
}

// waitPreviewPort polls the ports endpoint until port appears.
func (h *harness) waitPreviewPort(id string, port int, timeout time.Duration) (previewPortInfo, error) {
	var found previewPortInfo
	err := waitFor(timeout, func() (bool, error) {
		status, ports, err := h.ports(id)
		if err != nil {
			return false, err
		}
		for _, p := range ports {
			if p.Port == port {
				found = p
				return true, nil
			}
		}
		return false, fmt.Errorf("status %s, ports %v", status, ports)
	})
	return found, err
}

func getBody(c *http.Client, u string, hdr http.Header) (int, string, error) {
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return 0, "", err
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data), nil
}

// startPreviewServer writes a page and starts a server for it.
func (h *harness) startPreviewServer(id, content string) error {
	marker := "srv-started-" + randToken()
	cmd := "cd /root/workspace && echo " + content + " > index.html && " + startServicesScript() + " && echo " + marker
	_, err := h.termExec(id, cmd, marker, 60*time.Second)
	return err
}

// previewStage proves port detection, token-gated preview access, the
// preview after pause/resume and cross-session cookie isolation.
func previewStage(h *harness) error {
	s1, err := h.createSession("smoke preview 1")
	if err != nil {
		return h.fail("create", err)
	}
	if err := h.waitRunning(s1.ID, 120*time.Second); err != nil {
		return h.fail("create", err)
	}
	content := "hello-cloud-" + randToken()
	if err := h.startPreviewServer(s1.ID, content); err != nil {
		return h.fail("start-server", err)
	}
	h.pass("start-server")

	p1, err := h.waitPreviewPort(s1.ID, previewPort, 60*time.Second)
	if err != nil {
		return h.fail("detect-port", err)
	}
	// One label under the base domain ("<container>-<port>-preview.<domain>"),
	// so a single *.<domain> wildcard certificate covers every preview.
	if u, err := url.Parse(p1.URL); err != nil || !strings.HasSuffix(strings.SplitN(u.Hostname(), ".", 2)[0], fmt.Sprintf("-%d-preview", previewPort)) || strings.Contains(u.Hostname(), ".preview.") {
		return h.fail("detect-port", fmt.Errorf("preview host %q is not <container>-<port>-preview.<domain>", p1.URL))
	}
	if !strings.Contains(p1.PreviewURL, "__astonish_preview?t=") || !strings.HasPrefix(p1.PreviewURL, p1.URL) {
		return h.fail("detect-port", fmt.Errorf("unexpected urls %+v", p1))
	}
	h.pass("detect-port")

	if code, body, err := getBody(h.client, p1.PreviewURL, nil); err != nil || code != http.StatusOK || !strings.Contains(body, content) {
		return h.fail("preview-token-200", fmt.Errorf("HTTP %d err=%v body=%.200q", code, err, body))
	}
	h.pass("preview-token-200")

	if code, _, err := getBody(newClient(), p1.URL, nil); err != nil || code != http.StatusForbidden {
		return h.fail("no-cookie-403", fmt.Errorf("HTTP %d err=%v", code, err))
	}
	h.pass("no-cookie-403")

	code, data, _ := h.request(http.MethodPost, "/api/code/sessions/"+s1.ID+"/pause", nil)
	if code != http.StatusOK {
		return h.fail("pause", fmt.Errorf("HTTP %d %s", code, data))
	}
	if code, _, _ := getBody(h.client, p1.URL, nil); code == http.StatusOK {
		return h.fail("pause-preview-down", fmt.Errorf("preview still 200 while paused"))
	}
	h.pass("pause-preview-down")

	code, data, _ = h.request(http.MethodPost, "/api/code/sessions/"+s1.ID+"/resume", nil)
	var resumed struct {
		Status    string `json:"status"`
		Bootstrap string `json:"bootstrap"`
	}
	_ = json.Unmarshal(data, &resumed)
	if code != http.StatusOK || resumed.Status != "running" {
		return h.fail("resume-replay", fmt.Errorf("HTTP %d %s", code, data))
	}
	// Resume runs no start script (only Makefile targets that were running
	// come back); start the page again.
	if err := h.startPreviewServer(s1.ID, content); err != nil {
		return h.fail("resume-replay", err)
	}
	var lastCode int
	if err := waitFor(30*time.Second, func() (bool, error) {
		p, err := h.waitPreviewPort(s1.ID, previewPort, 2*time.Second)
		if err != nil {
			return false, err
		}
		c, body, err := getBody(h.client, p.PreviewURL, nil)
		lastCode = c
		if err == nil && c == http.StatusOK && strings.Contains(body, content) {
			p1 = p
			return true, nil
		}
		return false, fmt.Errorf("HTTP %d err=%v", c, err)
	}); err != nil {
		return h.fail("resume-replay", fmt.Errorf("last HTTP %d: %w", lastCode, err))
	}
	h.pass("resume-replay-preview-200")

	s2, err := h.createSession("smoke preview 2")
	if err != nil {
		return h.fail("cross-session", err)
	}
	if err := h.waitRunning(s2.ID, 120*time.Second); err != nil {
		return h.fail("cross-session", err)
	}
	if err := h.startPreviewServer(s2.ID, "second-"+randToken()); err != nil {
		return h.fail("cross-session", err)
	}
	p2, err := h.waitPreviewPort(s2.ID, previewPort, 60*time.Second)
	if err != nil {
		return h.fail("cross-session", err)
	}
	jar2 := newClient()
	if code, _, err := getBody(jar2, p2.PreviewURL, nil); err != nil || code != http.StatusOK {
		return h.fail("cross-session", fmt.Errorf("session 2 own preview HTTP %d err=%v", code, err))
	}
	if code, _, err := getBody(jar2, p1.URL, nil); err != nil || code != http.StatusForbidden {
		return h.fail("cross-session-403", fmt.Errorf("jar request HTTP %d err=%v", code, err))
	}
	// Replay session 2's cookie explicitly on session 1's host.
	u2, _ := url.Parse(p2.URL)
	hdr := http.Header{}
	for _, c := range jar2.Jar.Cookies(u2) {
		hdr.Add("Cookie", c.Name+"="+c.Value)
	}
	if len(hdr) == 0 {
		return h.fail("cross-session-403", fmt.Errorf("session 2 received no preview cookie"))
	}
	if code, _, err := getBody(&http.Client{Transport: jar2.Transport, Timeout: 30 * time.Second}, p1.URL, hdr); err != nil || code != http.StatusForbidden {
		return h.fail("cross-session-403", fmt.Errorf("replayed cookie HTTP %d err=%v", code, err))
	}
	h.pass("cross-session-cookie-403")

	for _, id := range []string{s1.ID, s2.ID} {
		if code, err := h.deleteSession(id); err != nil || code != http.StatusNoContent {
			return h.fail("delete", fmt.Errorf("HTTP %d err=%v", code, err))
		}
	}
	if code, _, _ := getBody(h.client, p1.URL, nil); code == http.StatusOK {
		return h.fail("delete", fmt.Errorf("preview still 200 after delete"))
	}
	h.pass("delete")
	return nil
}

// startServicesScript starts the page server in the background: python3's
// http.server when the image has it, otherwise BusyBox httpd.
func startServicesScript() string {
	port := fmt.Sprint(previewPort)
	return "cd /root/workspace && if command -v python3 >/dev/null 2>&1; then " +
		"nohup python3 -m http.server " + port + " --bind 0.0.0.0 >/tmp/srv.log 2>&1 & " +
		"else busybox httpd -p 0.0.0.0:" + port + " -h /root/workspace; fi"
}

// shellSingle single-quotes s for sh.
func shellSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
