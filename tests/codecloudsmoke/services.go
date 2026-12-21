package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type smokeService struct {
	Name     string `json:"name"`
	Status   string `json:"status"`
	PID      int    `json:"pid"`
	Port     int    `json:"port"`
	ExitCode *int   `json:"exitCode"`
}

func (h *harness) services(sid string, bodies *[]string) ([]smokeService, error) {
	code, data, err := h.request(http.MethodGet, "/api/code/sessions/"+sid+"/services", nil)
	if err != nil || code != http.StatusOK {
		return nil, fmt.Errorf("services: HTTP %d %s %v", code, data, err)
	}
	*bodies = append(*bodies, string(data))
	var out struct {
		Services []smokeService `json:"services"`
	}
	return out.Services, json.Unmarshal(data, &out)
}

func (h *harness) service(sid, name string, bodies *[]string) (*smokeService, error) {
	list, err := h.services(sid, bodies)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Name == name {
			return &list[i], nil
		}
	}
	return nil, fmt.Errorf("service %s not listed: %+v", name, list)
}

func (h *harness) waitService(sid, name, status string, bodies *[]string) (*smokeService, error) {
	var s *smokeService
	err := waitFor(30*time.Second, func() (bool, error) {
		var err error
		s, err = h.service(sid, name, bodies)
		if err != nil {
			return false, err
		}
		return s.Status == status, fmt.Errorf("status %s, want %s", s.Status, status)
	})
	return s, err
}

func (h *harness) previewServes(sid, want string) error {
	pp, err := h.waitPreviewPort(sid, previewPort, 60*time.Second)
	if err != nil {
		return err
	}
	return waitFor(60*time.Second, func() (bool, error) {
		code, body, err := getBody(h.client, pp.PreviewURL, nil)
		if err != nil {
			return false, err
		}
		return code == http.StatusOK && strings.Contains(body, want), fmt.Errorf("HTTP %d body=%.120q", code, body)
	})
}

// servicesStage registers a web server as a managed service, restarts, stops
// and starts it through the API, and checks the preview follows it.
func servicesStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	token, err := fakeGitHubToken()
	if err != nil {
		return h.fail("connect", err)
	}
	content := "hello-service-" + randToken()
	p, _, err := h.importRepo(map[string]string{"index.html": content + "\n"}, &bodies)
	if p != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	}
	if err != nil {
		return h.fail("import", err)
	}
	code, data, err := h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", map[string]string{})
	if err != nil || code != http.StatusCreated {
		return h.fail("session", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	var s codeSession
	_ = json.Unmarshal(data, &s)
	h.created[s.ID] = true
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("session", err)
	}
	if list, err := h.services(s.ID, &bodies); err != nil || len(list) != 0 {
		return h.fail("empty-list", fmt.Errorf("%+v %v", list, err))
	}
	h.pass("empty-list")

	code, data, err = h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/services", map[string]any{
		"name": "web", "port": previewPort, "cwd": "/root/workspace",
		"command": fmt.Sprintf("python3 -m http.server %d --bind 0.0.0.0", previewPort),
	})
	if err != nil || code != http.StatusCreated {
		return h.fail("start", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	bodies = append(bodies, string(data))
	first, err := h.waitService(s.ID, "web", "running", &bodies)
	if err != nil || first.Port != previewPort || first.PID == 0 {
		return h.fail("start", fmt.Errorf("%+v %v", first, err))
	}
	if err := h.previewServes(s.ID, content); err != nil {
		return h.fail("preview", err)
	}
	h.pass("service-running-and-previewed")

	code, data, err = h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/services/web/restart", nil)
	if err != nil || code != http.StatusOK {
		return h.fail("restart", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	again, err := h.waitService(s.ID, "web", "running", &bodies)
	if err != nil || again.PID == first.PID {
		return h.fail("restart", fmt.Errorf("pid %d -> %+v %v", first.PID, again, err))
	}
	if err := h.previewServes(s.ID, content); err != nil {
		return h.fail("restart-preview", err)
	}
	h.pass("restart-new-pid-preview-serves")

	code, data, err = h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/services/web/stop", nil)
	if err != nil || code != http.StatusOK {
		return h.fail("stop", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	if _, err := h.waitService(s.ID, "web", "stopped", &bodies); err != nil {
		return h.fail("stop", err)
	}
	h.pass("stop")

	code, data, err = h.request(http.MethodPost, "/api/code/sessions/"+s.ID+"/services/web/start", nil)
	if err != nil || code != http.StatusOK {
		return h.fail("start-again", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	if _, err := h.waitService(s.ID, "web", "running", &bodies); err != nil {
		return h.fail("start-again", err)
	}
	h.pass("start-again")

	code, data, err = h.request(http.MethodGet, "/api/code/sessions/"+s.ID+"/services/web/logs?tail=50", nil)
	if err != nil || code != http.StatusOK || !strings.Contains(string(data), "GET /") {
		return h.fail("logs", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	bodies = append(bodies, string(data))
	h.pass("logs")

	if err := noTokenIn(bodies, token); err != nil {
		return h.fail("no-token-in-api", err)
	}
	h.pass("no-token-in-api")
	if code, err := h.deleteSession(s.ID); err != nil || code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("HTTP %d %v", code, err))
	}
	h.pass("cleanup")
	return nil
}
