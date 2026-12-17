package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func init() { register("github", githubStage) }

type ghStatus struct {
	Configured bool   `json:"configured"`
	Connected  bool   `json:"connected"`
	Login      string `json:"login"`
}

// fakeGitHubURL is the fake GitHub base URL exported by run.sh.
func fakeGitHubURL() string { return strings.TrimRight(os.Getenv("ASTONISH_CC_FAKE_GITHUB"), "/") }

func fakeGitHubDo(method, path string) (int, []byte, error) {
	req, err := http.NewRequest(method, fakeGitHubURL()+path, nil)
	if err != nil {
		return 0, nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data, nil
}

// fakeGitHubToken returns the token the fake issues, for leak checks.
func fakeGitHubToken() (string, error) {
	code, data, err := fakeGitHubDo(http.MethodGet, "/__fake/token")
	if err != nil || code != http.StatusOK {
		return "", fmt.Errorf("fake token: HTTP %d %s %v", code, data, err)
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(data, &out); err != nil || out.Token == "" {
		return "", fmt.Errorf("fake token: %s", data)
	}
	return out.Token, nil
}

func (h *harness) githubStatus(bodies *[]string) (*ghStatus, error) {
	code, data, err := h.request(http.MethodGet, "/api/code/github/status", nil)
	if err != nil {
		return nil, err
	}
	*bodies = append(*bodies, string(data))
	if code != http.StatusOK {
		return nil, fmt.Errorf("status: HTTP %d %s", code, data)
	}
	var st ghStatus
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

// githubConnect runs the device flow end to end against the fake GitHub.
func (h *harness) githubConnect(bodies *[]string) error {
	code, data, err := h.request(http.MethodPost, "/api/code/github/device/start", nil)
	if err != nil {
		return err
	}
	*bodies = append(*bodies, string(data))
	if code != http.StatusOK {
		return fmt.Errorf("device/start: HTTP %d %s", code, data)
	}
	var start struct {
		UserCode        string `json:"userCode"`
		VerificationURI string `json:"verificationUri"`
		Interval        int    `json:"interval"`
	}
	if err := json.Unmarshal(data, &start); err != nil || start.UserCode == "" || start.VerificationURI == "" {
		return fmt.Errorf("device/start: bad body %s", data)
	}
	if strings.Contains(string(data), "device_code") || strings.Contains(string(data), "deviceCode") {
		return fmt.Errorf("device/start leaked the device code: %s", data)
	}
	// Pending before approval.
	code, data, err = h.request(http.MethodPost, "/api/code/github/device/poll", nil)
	if err != nil {
		return err
	}
	*bodies = append(*bodies, string(data))
	if code != http.StatusOK || !strings.Contains(string(data), `"pending"`) {
		return fmt.Errorf("poll before approval: HTTP %d %s", code, data)
	}
	if c, d, err := fakeGitHubDo(http.MethodPost, "/__fake/approve?user_code="+url.QueryEscape(start.UserCode)); err != nil || c != http.StatusNoContent {
		return fmt.Errorf("approve: HTTP %d %s %v", c, d, err)
	}
	return waitFor(30*time.Second, func() (bool, error) {
		code, data, err := h.request(http.MethodPost, "/api/code/github/device/poll", nil)
		if err != nil {
			return false, err
		}
		*bodies = append(*bodies, string(data))
		if code != http.StatusOK {
			return false, fmt.Errorf("poll: HTTP %d %s", code, data)
		}
		var out struct {
			Status string `json:"status"`
			Login  string `json:"login"`
		}
		_ = json.Unmarshal(data, &out)
		switch out.Status {
		case "connected":
			return true, nil
		case "pending":
			return false, fmt.Errorf("still pending")
		}
		return false, fmt.Errorf("poll: %s", data)
	})
}

func githubStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string

	st, err := h.githubStatus(&bodies)
	if err != nil {
		return h.fail("status-initial", err)
	}
	if !st.Configured || st.Connected {
		return h.fail("status-initial", fmt.Errorf("want configured && !connected, got %+v", st))
	}
	h.pass("status-initial")

	if err := h.githubConnect(&bodies); err != nil {
		return h.fail("device-flow", err)
	}
	h.pass("device-flow")

	st, err = h.githubStatus(&bodies)
	if err != nil {
		return h.fail("status-connected", err)
	}
	if !st.Connected || st.Login != "codecloud-tester" {
		return h.fail("status-connected", fmt.Errorf("got %+v", st))
	}
	h.pass("status-connected")

	code, data, err := h.request(http.MethodGet, "/api/code/github/owners", nil)
	if err != nil {
		return h.fail("owners", err)
	}
	bodies = append(bodies, string(data))
	var owners []struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	}
	if code != http.StatusOK || json.Unmarshal(data, &owners) != nil || len(owners) < 2 ||
		owners[0].Login != "codecloud-tester" || owners[0].Type != "user" {
		return h.fail("owners", fmt.Errorf("HTTP %d %s", code, data))
	}
	hasOrg := false
	for _, o := range owners {
		hasOrg = hasOrg || (o.Login == "cc-org" && o.Type == "org")
	}
	if !hasOrg {
		return h.fail("owners", fmt.Errorf("cc-org missing: %s", data))
	}
	h.pass("owners")

	code, data, err = h.request(http.MethodDelete, "/api/code/github", nil)
	if err != nil || code != http.StatusNoContent {
		return h.fail("disconnect", fmt.Errorf("HTTP %d %s %v", code, data, err))
	}
	st, err = h.githubStatus(&bodies)
	if err != nil || st.Connected {
		return h.fail("disconnect", fmt.Errorf("status after disconnect %+v %v", st, err))
	}
	if code, data, _ := h.request(http.MethodGet, "/api/code/github/owners", nil); code != http.StatusPreconditionRequired {
		return h.fail("disconnect", fmt.Errorf("owners after disconnect: HTTP %d %s", code, data))
	}
	h.pass("disconnect")

	// Reconnect and leave connected for the publish stage.
	if err := h.githubConnect(&bodies); err != nil {
		return h.fail("reconnect", err)
	}
	if st, err = h.githubStatus(&bodies); err != nil || !st.Connected {
		return h.fail("reconnect", fmt.Errorf("status %+v %v", st, err))
	}
	h.pass("reconnect")

	tok, err := fakeGitHubToken()
	if err != nil {
		return h.fail("no-token-leak", err)
	}
	for _, b := range bodies {
		if strings.Contains(b, tok) {
			return h.fail("no-token-leak", fmt.Errorf("token found in response body %q", b))
		}
	}
	h.pass(fmt.Sprintf("no-token-leak (%d bodies)", len(bodies)))
	return nil
}
