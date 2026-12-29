package githubclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// DefaultScopes are the OAuth scopes Code Cloud requests at sign-in.
const DefaultScopes = "repo read:org"

// postForm posts form to the web host (OAuth endpoints). GitHub answers OAuth
// errors with HTTP 200 or 400 and a JSON {error} body; both are decoded into
// out so callers can report them.
func (c Config) postForm(ctx context.Context, path string, form url.Values, out any) error {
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
		if resp.StatusCode == http.StatusBadRequest {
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

// AuthorizeURL is the GitHub consent page of the OAuth web flow for
// clientID, with PKCE (S256) and DefaultScopes.
func (c Config) AuthorizeURL(clientID, redirectURI, state, challenge string) string {
	q := url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"scope":                 {DefaultScopes},
		"state":                 {state},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"allow_signup":          {"false"},
	}
	return strings.TrimRight(c.WebURL, "/") + "/login/oauth/authorize?" + q.Encode()
}

// ExchangeCode redeems an authorization code for an access token. The
// secret, code and verifier never appear in returned errors.
func (c Config) ExchangeCode(ctx context.Context, clientID, clientSecret, code, redirectURI, verifier string) (string, error) {
	var out struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	form := url.Values{
		"client_id":     {clientID},
		"client_secret": {clientSecret},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	}
	if err := c.postForm(ctx, "/login/oauth/access_token", form, &out); err != nil {
		return "", err
	}
	if out.Error != "" {
		msg := out.Error
		if out.Description != "" {
			msg += ": " + out.Description
		}
		return "", &APIError{Status: http.StatusBadRequest, Message: msg}
	}
	if out.AccessToken == "" {
		return "", errors.New("github: empty token response")
	}
	return out.AccessToken, nil
}
