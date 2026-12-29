// Package githubclient implements the small slice of GitHub the Code Cloud
// publish flow needs: the OAuth web flow token exchange and a few REST calls. Endpoints
// are configurable so GitHub Enterprise or a test fake can be used. Tokens are
// never logged or included in errors.
package githubclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds the GitHub endpoints.
type Config struct {
	WebURL string
	APIURL string
	HTTP   *http.Client
}

// DefaultWebURL and DefaultAPIURL are the public GitHub endpoints.
const (
	DefaultWebURL = "https://github.com"
	DefaultAPIURL = "https://api.github.com"
)

// ConfigFromEnv reads ASTONISH_GITHUB_URL and ASTONISH_GITHUB_API_URL
// (default github.com). The OAuth client comes from the GitHub plugin's
// sign-in settings, not from the environment.
func ConfigFromEnv() Config {
	c := Config{
		WebURL: strings.TrimRight(os.Getenv("ASTONISH_GITHUB_URL"), "/"),
		APIURL: strings.TrimRight(os.Getenv("ASTONISH_GITHUB_API_URL"), "/"),
	}
	if c.WebURL == "" {
		c.WebURL = DefaultWebURL
	}
	if c.APIURL == "" {
		c.APIURL = DefaultAPIURL
	}
	c.HTTP = newHTTPClient()
	return c
}

func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("github: redirects are not followed")
		},
	}
}

func (c Config) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return newHTTPClient()
}

// Errors returned by the REST client.
var (
	ErrNotFound     = errors.New("github: not found")
	ErrUnauthorized = errors.New("github: unauthorized")
)

// APIError is a non-2xx GitHub response.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("github: HTTP %d: %s", e.Status, e.Message)
}

// Is maps 401/404 onto the sentinel errors.
func (e *APIError) Is(target error) bool {
	switch target {
	case ErrUnauthorized:
		return e.Status == http.StatusUnauthorized
	case ErrNotFound:
		return e.Status == http.StatusNotFound
	}
	return false
}

func apiErrorFrom(status int, body []byte) error {
	var m struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(body, &m)
	msg := m.Message
	if msg == "" {
		msg = m.Error
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	return &APIError{Status: status, Message: msg}
}

// Client is an authenticated REST client.
type Client struct {
	cfg   Config
	token string
}

// WithToken returns a REST client using tok.
func (c Config) WithToken(tok string) *Client { return &Client{cfg: c, token: tok} }

// User is the authenticated GitHub user.
type User struct {
	Login     string `json:"login"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url"`
}

// Owner is an account repositories can be created under.
type Owner struct {
	Login     string `json:"login"`
	Type      string `json:"type"` // "user" | "org"
	AvatarURL string `json:"avatarUrl"`
}

// Repo is a GitHub repository.
type Repo struct {
	ID            int64  `json:"id"`
	FullName      string `json:"full_name"`
	Name          string `json:"name"`
	HTMLURL       string `json:"html_url"`
	CloneURL      string `json:"clone_url"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
	Owner         struct {
		Login string `json:"login"`
	} `json:"owner"`
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.cfg.APIURL, "/")+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.cfg.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		return apiErrorFrom(resp.StatusCode, data)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("github: decode %s %s: %w", method, path, err)
	}
	return nil
}

// User returns the authenticated user (GET /user).
func (c *Client) User(ctx context.Context) (*User, error) {
	var u User
	if err := c.do(ctx, http.MethodGet, "/user", nil, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

// UserScopes returns the authenticated user and the OAuth scopes GitHub
// reports for the token (the X-OAuth-Scopes header). reported is false
// when GitHub sends no such header (GitHub App user tokens, which carry
// the app's permissions instead of scopes).
func (c *Client) UserScopes(ctx context.Context) (u *User, scopes []string, reported bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.cfg.APIURL, "/")+"/user", nil)
	if err != nil {
		return nil, nil, false, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := c.cfg.httpClient().Do(req)
	if err != nil {
		return nil, nil, false, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return nil, nil, false, apiErrorFrom(resp.StatusCode, data)
	}
	var out User
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, nil, false, fmt.Errorf("github: decode GET /user: %w", err)
	}
	if vals, ok := resp.Header[http.CanonicalHeaderKey("X-OAuth-Scopes")]; ok {
		reported = true
		for _, v := range vals {
			for _, s := range strings.Split(v, ",") {
				if s = strings.TrimSpace(s); s != "" {
					scopes = append(scopes, s)
				}
			}
		}
	}
	return &out, scopes, reported, nil
}

// Owners returns the user followed by their organizations.
func (c *Client) Owners(ctx context.Context) ([]Owner, error) {
	u, err := c.User(ctx)
	if err != nil {
		return nil, err
	}
	var orgs []struct {
		Login     string `json:"login"`
		AvatarURL string `json:"avatar_url"`
	}
	if err := c.do(ctx, http.MethodGet, "/user/orgs?per_page=100", nil, &orgs); err != nil {
		return nil, err
	}
	out := []Owner{{Login: u.Login, Type: "user", AvatarURL: u.AvatarURL}}
	for _, o := range orgs {
		out = append(out, Owner{Login: o.Login, Type: "org", AvatarURL: o.AvatarURL})
	}
	return out, nil
}

// CreateRepo creates an empty repository under the user (isUser) or org owner.
func (c *Client) CreateRepo(ctx context.Context, owner string, isUser bool, name string, private bool) (*Repo, error) {
	path := "/user/repos"
	if !isUser {
		path = "/orgs/" + url.PathEscape(owner) + "/repos"
	}
	body := map[string]any{"name": name, "private": private, "auto_init": false}
	var r Repo
	if err := c.do(ctx, http.MethodPost, path, body, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// GetRepo returns owner/name, or ErrNotFound.
func (c *Client) GetRepo(ctx context.Context, owner, name string) (*Repo, error) {
	var r Repo
	if err := c.do(ctx, http.MethodGet, "/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name), nil, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// ListRepos returns the first page (up to 100, most recently updated) of
// repositories the token can access: for a user owner, those it owns,
// collaborates on or reaches through an organization; for an org, the
// org's repositories.
func (c *Client) ListRepos(ctx context.Context, owner string, isUser bool) ([]Repo, error) {
	path := "/user/repos?affiliation=owner,collaborator,organization_member&sort=updated&per_page=100"
	if !isUser {
		path = "/orgs/" + url.PathEscape(owner) + "/repos?per_page=100&sort=updated"
	}
	var out []Repo
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// PullRef is one side (head or base) of a pull request.
type PullRef struct {
	Ref string `json:"ref"`
}

// Pull is a GitHub pull request.
type Pull struct {
	Number  int     `json:"number"`
	Title   string  `json:"title"`
	HTMLURL string  `json:"html_url"`
	State   string  `json:"state"` // "open" | "closed"
	Merged  bool    `json:"merged"`
	Draft   bool    `json:"draft"`
	Head    PullRef `json:"head"`
	Base    PullRef `json:"base"`
}

// NewPull describes a pull request to open.
type NewPull struct {
	Head  string `json:"head"`
	Base  string `json:"base"`
	Title string `json:"title"`
	Body  string `json:"body"`
	Draft bool   `json:"draft,omitempty"`
}

func repoPath(owner, name string) string {
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

// CreatePull opens a pull request from head into base.
func (c *Client) CreatePull(ctx context.Context, owner, name, head, base, title, body string) (*Pull, error) {
	return c.OpenPull(ctx, owner, name, NewPull{Head: head, Base: base, Title: title, Body: body})
}

// OpenPull opens the pull request described by np (optionally as a draft).
func (c *Client) OpenPull(ctx context.Context, owner, name string, np NewPull) (*Pull, error) {
	var p Pull
	if err := c.do(ctx, http.MethodPost, repoPath(owner, name)+"/pulls", np, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// GetPull returns pull request number, or ErrNotFound.
func (c *Client) GetPull(ctx context.Context, owner, name string, number int) (*Pull, error) {
	var p Pull
	if err := c.do(ctx, http.MethodGet, repoPath(owner, name)+"/pulls/"+strconv.Itoa(number), nil, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// ListPulls lists pull requests filtered by head ("owner:branch") and state
// ("open", "closed" or "all"); empty filters are omitted.
func (c *Client) ListPulls(ctx context.Context, owner, name, head, state string) ([]Pull, error) {
	q := url.Values{}
	if head != "" {
		q.Set("head", head)
	}
	if state != "" {
		q.Set("state", state)
	}
	path := repoPath(owner, name) + "/pulls"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out []Pull
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}
