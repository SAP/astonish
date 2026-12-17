package githubclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// DefaultScopes are the OAuth scopes requested by the Code Cloud device flow.
const DefaultScopes = "repo read:org"

// DeviceCode is the response of the device authorization request. DeviceCode
// is a server-side secret and must never be sent to the browser.
type DeviceCode struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

// PollResult is the outcome of a single device-flow token poll.
type PollResult string

const (
	PollPending  PollResult = "authorization_pending"
	PollSlowDown PollResult = "slow_down"
	PollExpired  PollResult = "expired_token"
	PollDenied   PollResult = "access_denied"
	PollOK       PollResult = "ok"
	// PollFailed is a terminal error from GitHub (device flow disabled, bad
	// device code, wrong client, …): the flow cannot complete.
	PollFailed PollResult = "failed"
)

func (c Config) postForm(ctx context.Context, path string, form url.Values, out any) error {
	return c.postFormOpts(ctx, path, form, out, false)
}

// postFormOpts posts form; with oauthErrors it also decodes HTTP 400 bodies,
// where RFC 8628 servers return authorization_pending and friends.
func (c Config) postFormOpts(ctx context.Context, path string, form url.Values, out any, oauthErrors bool) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.WebURL, "/")+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		if oauthErrors && resp.StatusCode == http.StatusBadRequest {
			var probe struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(data, &probe) == nil && probe.Error != "" {
				return json.Unmarshal(data, out)
			}
		}
		return apiErrorFrom(resp.StatusCode, data)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("github: decode %s response: %w", path, err)
	}
	return nil
}

// StartDevice begins the OAuth device flow.
func (c Config) StartDevice(ctx context.Context) (*DeviceCode, error) {
	if !c.Configured() {
		return nil, fmt.Errorf("github: client ID not configured")
	}
	var dc DeviceCode
	form := url.Values{"client_id": {c.ClientID}, "scope": {DefaultScopes}}
	if err := c.postForm(ctx, "/login/device/code", form, &dc); err != nil {
		return nil, err
	}
	if dc.DeviceCode == "" || dc.UserCode == "" {
		return nil, fmt.Errorf("github: device code response missing fields")
	}
	if dc.Interval <= 0 {
		dc.Interval = 5
	}
	return &dc, nil
}

// PollDevice performs a single token poll for deviceCode. The caller paces
// polls according to the device-code interval.
func (c Config) PollDevice(ctx context.Context, deviceCode string) (string, PollResult, error) {
	var out struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	form := url.Values{
		"client_id":   {c.ClientID},
		"device_code": {deviceCode},
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
	}
	if err := c.postFormOpts(ctx, "/login/oauth/access_token", form, &out, true); err != nil {
		return "", "", err
	}
	if out.AccessToken != "" {
		return out.AccessToken, PollOK, nil
	}
	switch PollResult(out.Error) {
	case PollPending, PollSlowDown, PollExpired, PollDenied:
		return "", PollResult(out.Error), nil
	}
	if out.Error == "" {
		return "", "", fmt.Errorf("github: empty token response")
	}
	msg := out.Error
	if out.Description != "" {
		msg += ": " + out.Description
	}
	return "", PollFailed, &APIError{Status: http.StatusBadRequest, Message: msg}
}
