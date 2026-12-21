package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

func init() { register("secrets", secretsStage) }

type secretView struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

type secretsView struct {
	Requirements []secretView `json:"requirements"`
	Missing      []string     `json:"missing"`
}

func (h *harness) projectSecrets(id string) (*secretsView, string, error) {
	code, data, err := h.request(http.MethodGet, "/api/code/projects/"+id+"/secrets", nil)
	if err != nil || code != http.StatusOK {
		return nil, string(data), fmt.Errorf("secrets: HTTP %d %s %v", code, data, err)
	}
	var out secretsView
	return &out, string(data), json.Unmarshal(data, &out)
}

func secretStatus(v *secretsView, name string) string {
	for _, r := range v.Requirements {
		if r.Name == name {
			return r.Status
		}
	}
	return ""
}

// secretsStage declares an api_key secret (env) and a raw_content secret
// (file) on a project: sessions are refused (412) until the user provides
// them, the values then reach tool calls and the file, never docker inspect
// or any API body, and a team credential satisfies the requirement too.
func secretsStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string
	keyVal := "sk-smoke-" + randToken() + randToken()
	fileVal := `{"client_secret":"cs-smoke-` + randToken() + randToken() + `"}`
	teamVal := "sk-team-" + randToken() + randToken()
	keyName, fileName := "smoke-key-"+randToken(), "smoke-file-"+randToken()
	defer func() {
		for _, n := range []string{keyName, fileName} {
			for _, scope := range []string{"personal", "team"} {
				_, _, _ = h.request(http.MethodDelete, "/api/credentials/"+url.PathEscape(n)+"?scope="+scope, nil)
			}
		}
	}()

	p, _, err := h.importRepo(map[string]string{"index.html": "secrets\n"}, &bodies)
	if p != nil {
		defer func() { _, _, _ = h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil) }()
	}
	if err != nil {
		return h.fail("import", err)
	}
	reqs := []map[string]any{
		{"name": keyName, "type": "api_key", "required": true, "description": "smoke key", "env": []map[string]string{{"var": "SMOKE_API_KEY", "field": "value"}}},
		{"name": fileName, "type": "raw_content", "required": true, "files": []map[string]string{{"path": "~/.config/smoke/creds.json", "field": "content", "mode": "0600"}}},
	}
	code, data, err := h.request(http.MethodPut, "/api/code/projects/"+p.ID+"/secrets", map[string]any{"requirements": reqs})
	if err != nil || code != http.StatusOK {
		return h.fail("declare", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	bodies = append(bodies, string(data))
	h.pass("declare")

	code, data, _ = h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", map[string]string{})
	var gate struct {
		Missing []string `json:"missingSecrets"`
	}
	_ = json.Unmarshal(data, &gate)
	if code != http.StatusPreconditionFailed || len(gate.Missing) != 2 {
		return h.fail("gate-412", fmt.Errorf("HTTP %d %s", code, data))
	}
	h.pass("session-refused-412-lists-missing")

	for name, fields := range map[string]map[string]string{keyName: {"value": keyVal}, fileName: {"content": fileVal}} {
		code, data, err := h.request(http.MethodPut, "/api/code/projects/"+p.ID+"/secrets/"+url.PathEscape(name)+"/value", map[string]any{"fields": fields})
		if err != nil || code != http.StatusOK {
			return h.fail("provide", fmt.Errorf("%s: HTTP %d %s %v", name, code, data, err))
		}
		bodies = append(bodies, string(data))
	}
	sv, raw, err := h.projectSecrets(p.ID)
	if err != nil || secretStatus(sv, keyName) != "personal" || secretStatus(sv, fileName) != "personal" || len(sv.Missing) != 0 {
		return h.fail("provide", fmt.Errorf("status %s %v", raw, err))
	}
	bodies = append(bodies, raw)
	h.pass("provided-as-personal-credentials")

	code, data, err = h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", map[string]string{})
	if err != nil || code != http.StatusCreated {
		return h.fail("session", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	bodies = append(bodies, string(data))
	var s codeSession
	_ = json.Unmarshal(data, &s)
	h.created[s.ID] = true
	if err := h.waitRunning(s.ID, 180*time.Second); err != nil {
		return h.fail("session", err)
	}
	h.pass("session-starts-after-provide")

	out, err := h.nodeTool(s.ID, "shell_command", map[string]any{"command": "echo KEY=$SMOKE_API_KEY; cat ~/.config/smoke/creds.json; echo; stat -c %a /run/astonish/secrets.env"})
	if err != nil {
		return h.fail("tool-sees-secrets", err)
	}
	stdout, _ := out["stdout"].(string)
	if stdout == "" {
		stdout, _ = out["output"].(string)
	}
	if !strings.Contains(stdout, "KEY="+keyVal) || !strings.Contains(stdout, fileVal) || !strings.Contains(stdout, "600") {
		return h.fail("tool-sees-secrets", fmt.Errorf("output %q", stdout))
	}
	h.pass("tool-call-sees-env-and-file")

	cid, err := dockerContainer(s.ID)
	if err != nil {
		return h.fail("docker-inspect", err)
	}
	inspect, err := exec.Command("docker", "inspect", cid).Output()
	if err != nil {
		return h.fail("docker-inspect", err)
	}
	if strings.Contains(string(inspect), keyVal) || strings.Contains(string(inspect), "cs-smoke-") {
		return h.fail("docker-inspect", fmt.Errorf("secret visible in docker inspect"))
	}
	h.pass("docker-inspect-has-no-secret")

	// A team credential satisfies the requirement when the user has none.
	for _, n := range []string{keyName} {
		if code, data, _ := h.request(http.MethodDelete, "/api/credentials/"+url.PathEscape(n)+"?scope=personal", nil); code != http.StatusOK && code != http.StatusNoContent {
			return h.fail("team-credential", fmt.Errorf("remove personal: HTTP %d %s", code, data))
		}
	}
	code, data, err = h.request(http.MethodPost, "/api/credentials?scope=team", map[string]any{"name": keyName, "credential": map[string]string{"type": "api_key", "value": teamVal}})
	if err != nil || code != http.StatusOK {
		code, data, err = h.request(http.MethodPost, "/api/credentials?scope=team", map[string]any{"name": keyName, "type": "api_key", "value": teamVal})
	}
	if err != nil || code != http.StatusOK {
		return h.fail("team-credential", fmt.Errorf("save team: HTTP %d %s %v", code, data, err))
	}
	sv, raw, err = h.projectSecrets(p.ID)
	if err != nil || secretStatus(sv, keyName) != "team" {
		return h.fail("team-credential", fmt.Errorf("status %s %v", raw, err))
	}
	bodies = append(bodies, raw)
	code, data, err = h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/sessions", map[string]string{})
	if err != nil || code != http.StatusCreated {
		return h.fail("team-credential", fmt.Errorf("session: HTTP %d %s %v", code, data, err))
	}
	var s2 codeSession
	_ = json.Unmarshal(data, &s2)
	h.created[s2.ID] = true
	if err := h.waitRunning(s2.ID, 180*time.Second); err != nil {
		return h.fail("team-credential", err)
	}
	out, err = h.nodeTool(s2.ID, "shell_command", map[string]any{"command": "echo KEY=$SMOKE_API_KEY"})
	if err != nil {
		return h.fail("team-credential", err)
	}
	stdout, _ = out["stdout"].(string)
	if stdout == "" {
		stdout, _ = out["output"].(string)
	}
	if !strings.Contains(stdout, "KEY="+teamVal) {
		return h.fail("team-credential", fmt.Errorf("output %q", stdout))
	}
	h.pass("team-credential-satisfies-and-reaches-session")

	// A secret value written into a file blocks Save as environment; the
	// error names the file, never the value. Removing it lets the save pass.
	if _, err := h.nodeTool(s2.ID, "shell_command", map[string]any{"command": "mkdir -p /opt && printf '%s' \"$SMOKE_API_KEY\" > /opt/leak.txt"}); err != nil {
		return h.fail("save-refuses-secret", err)
	}
	code, data, err = h.request(http.MethodPost, "/api/code/projects/"+p.ID+"/environment", map[string]string{"sessionId": s2.ID})
	if err != nil || code != http.StatusAccepted {
		return h.fail("save-refuses-secret", fmt.Errorf("save HTTP %d %s %v", code, data, err))
	}
	bodies = append(bodies, string(data))
	failed, ferr := h.waitProjectStatus(p.ID, 10*time.Minute, &bodies, func(*publishProject) bool { return false })
	if ferr == nil || !strings.Contains(ferr.Error(), "step snapshot failed") || !strings.Contains(ferr.Error(), "/opt/leak.txt") || strings.Contains(ferr.Error(), teamVal) {
		return h.fail("save-refuses-secret", fmt.Errorf("want a snapshot failure naming /opt/leak.txt: %v (%+v)", ferr, failed))
	}
	h.pass("save-refused-names-file-not-value")
	if _, err := h.nodeTool(s2.ID, "shell_command", map[string]any{"command": "rm -f /opt/leak.txt"}); err != nil {
		return h.fail("save-after-removal", err)
	}
	if _, err := h.saveEnvironment(p.ID, s2.ID, 1, &bodies); err != nil {
		return h.fail("save-after-removal", err)
	}
	h.pass("save-succeeds-after-removal")

	for _, b := range bodies {
		for _, v := range []string{keyVal, teamVal, "cs-smoke-"} {
			if strings.Contains(b, v) {
				return h.fail("no-value-in-api", fmt.Errorf("a secret value was returned by the API"))
			}
		}
	}
	h.pass("no-value-in-api")

	for _, id := range []string{s.ID, s2.ID} {
		if code, err := h.deleteSession(id); err != nil || code != http.StatusNoContent {
			return h.fail("cleanup", fmt.Errorf("delete session HTTP %d %v", code, err))
		}
	}
	if code, data, _ := h.request(http.MethodDelete, "/api/code/projects/"+p.ID, nil); code != http.StatusNoContent {
		return h.fail("cleanup", fmt.Errorf("delete project HTTP %d %s", code, data))
	}
	h.pass("cleanup")
	return nil
}
