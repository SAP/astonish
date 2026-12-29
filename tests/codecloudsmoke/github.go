package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

func init() { register("github", githubStage) }

type ghStatus struct {
	Configured   bool   `json:"configured"`
	SignInPlugin string `json:"signInPlugin"`
	Connected    bool   `json:"connected"`
	Login        string `json:"login"`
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

// githubSeedPlugin adds a GitHub plugin whose admin sign-in client signs in
// at the fake GitHub, as an administrator would (test route).
func (h *harness) githubSeedPlugin(bodies *[]string) error {
	code, data, err := h.request(http.MethodPost, "/api/code/github/_test/plugin", map[string]string{"clientId": "fake-client", "clientSecret": "fake-secret"})
	if err != nil {
		return err
	}
	*bodies = append(*bodies, string(data))
	if code != http.StatusOK {
		return fmt.Errorf("seed plugin: HTTP %d %s", code, data)
	}
	return nil
}

// githubConnect signs in through the GitHub plugin's OAuth app end to end
// against the fake GitHub: start, consent (the fake redirects at once),
// complete with the relayed code.
func (h *harness) githubConnect(bodies *[]string) error {
	if err := h.githubSeedPlugin(bodies); err != nil {
		return err
	}
	code, data, err := h.request(http.MethodPost, "/api/code/github/oauth/start", nil)
	if err != nil {
		return err
	}
	*bodies = append(*bodies, string(data))
	if code != http.StatusOK {
		return fmt.Errorf("oauth/start: HTTP %d %s", code, data)
	}
	var start struct {
		AuthorizeURL string `json:"authorizeUrl"`
		State        string `json:"state"`
	}
	if err := json.Unmarshal(data, &start); err != nil || start.AuthorizeURL == "" || start.State == "" {
		return fmt.Errorf("oauth/start: bad body %s", data)
	}
	if strings.Contains(string(data), "secret") || strings.Contains(string(data), "verifier") {
		return fmt.Errorf("oauth/start leaked server-side material: %s", data)
	}
	au, err := url.Parse(start.AuthorizeURL)
	if err != nil || au.Query().Get("client_id") != "fake-client" || !strings.HasSuffix(au.Query().Get("redirect_uri"), "/api/plugins/oauth/callback") {
		return fmt.Errorf("oauth/start: authorize URL %s", start.AuthorizeURL)
	}
	nc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := nc.Get(start.AuthorizeURL)
	if err != nil {
		return fmt.Errorf("consent: %w", err)
	}
	_ = resp.Body.Close()
	loc, err := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || err != nil || loc.Query().Get("state") != start.State || loc.Query().Get("code") == "" {
		return fmt.Errorf("consent: HTTP %d location %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	code, data, err = h.request(http.MethodPost, "/api/code/github/oauth/complete", map[string]string{"state": start.State, "code": loc.Query().Get("code")})
	if err != nil {
		return err
	}
	*bodies = append(*bodies, string(data))
	if code != http.StatusOK || !strings.Contains(string(data), `"connected"`) {
		return fmt.Errorf("oauth/complete: HTTP %d %s", code, data)
	}
	return nil
}

func githubStage(h *harness) error {
	if fakeGitHubURL() == "" {
		h.skip("all", "ASTONISH_CC_FAKE_GITHUB not set")
		return nil
	}
	var bodies []string

	st, err := h.githubStatus(&bodies)
	if err != nil {
		return h.fail("status-without-plugin", err)
	}
	if st.Configured {
		// An earlier stage of this run already seeded the plugin.
		h.skip("status-without-plugin", "the GitHub plugin was seeded by an earlier stage")
	} else {
		if st.Connected {
			return h.fail("status-without-plugin", fmt.Errorf("connected without sign-in: %+v", st))
		}
		if code, data, _ := h.request(http.MethodPost, "/api/code/github/oauth/start", nil); code != http.StatusPreconditionFailed {
			return h.fail("status-without-plugin", fmt.Errorf("oauth/start without plugin: HTTP %d %s", code, data))
		}
		h.pass("status-without-plugin")
	}
	if code, _, _ := h.request(http.MethodPost, "/api/code/github/"+"device/start", nil); code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		return h.fail("device-routes-removed", fmt.Errorf("device/start: HTTP %d", code))
	}
	h.pass("device-routes-removed")

	if err := h.githubSeedPlugin(&bodies); err != nil {
		return h.fail("status-initial", err)
	}
	st, err = h.githubStatus(&bodies)
	if err != nil {
		return h.fail("status-initial", err)
	}
	if !st.Configured || st.Connected || st.SignInPlugin != "GitHub" {
		return h.fail("status-initial", fmt.Errorf("want configured && !connected, got %+v", st))
	}
	h.pass("status-initial")

	if err := h.githubConnect(&bodies); err != nil {
		return h.fail("plugin-sign-in", err)
	}
	h.pass("plugin-sign-in")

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
		if strings.Contains(b, tok) || strings.Contains(b, "fake-secret") {
			return h.fail("no-token-leak", fmt.Errorf("token found in response body %q", b))
		}
	}
	h.pass(fmt.Sprintf("no-token-leak (%d bodies)", len(bodies)))
	return nil
}
