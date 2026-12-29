// Package fetch downloads GitHub repository tarballs over HTTPS. It never
// invokes git or runs repository code; extraction applies size, file-count,
// depth and containment limits.
package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/plugins/pkgarchive"
)

// Default endpoints.
const (
	DefaultAPIBase      = "https://api.github.com"
	DefaultCodeloadBase = "https://codeload.github.com"
)

// DefaultAllowedHosts are the only hosts contacted unless overridden.
var DefaultAllowedHosts = []string{"api.github.com", "codeload.github.com", "github.com"}

// Limits bounds tarball extraction.
type Limits = pkgarchive.Limits

// DefaultLimits: 200 MB total, 20 MB per file, 20000 files, depth 32.
var DefaultLimits = pkgarchive.DefaultLimits

var (
	repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	shaRe  = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// ValidRepo reports whether repo is a well-formed "owner/name".
func ValidRepo(repo string) bool {
	return repoRe.MatchString(repo) && !strings.Contains(repo, "..")
}

// Client talks to GitHub. The zero value uses the public endpoints.
type Client struct {
	HTTP         *http.Client
	APIBase      string
	CodeloadBase string
	Token        string
	// AllowedHosts extends DefaultAllowedHosts. The hosts of APIBase and
	// CodeloadBase are always allowed.
	AllowedHosts []string
}

func (c *Client) apiBase() string {
	if c.APIBase != "" {
		return strings.TrimRight(c.APIBase, "/")
	}
	return DefaultAPIBase
}

func (c *Client) codeloadBase() string {
	if c.CodeloadBase != "" {
		return strings.TrimRight(c.CodeloadBase, "/")
	}
	return DefaultCodeloadBase
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

func (c *Client) hostAllowed(host string) bool {
	host = strings.ToLower(host)
	for _, list := range [][]string{DefaultAllowedHosts, c.AllowedHosts, {hostOf(c.apiBase()), hostOf(c.codeloadBase())}} {
		for _, h := range list {
			if h != "" && strings.EqualFold(h, host) {
				return true
			}
		}
	}
	return false
}

func (c *Client) httpClient() *http.Client {
	base := c.HTTP
	if base == nil {
		base = &http.Client{Timeout: 5 * time.Minute}
	}
	cp := *base
	prev := cp.CheckRedirect
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if !c.hostAllowed(req.URL.Host) {
			return fmt.Errorf("redirect to disallowed host %q", req.URL.Host)
		}
		if prev != nil {
			return prev(req, via)
		}
		return nil
	}
	return &cp
}

func (c *Client) do(ctx context.Context, rawURL, accept string) (*http.Response, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid url %q: %w", rawURL, err)
	}
	if !c.hostAllowed(u.Host) {
		return nil, fmt.Errorf("host %q is not allowed", u.Host)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	req.Header.Set("User-Agent", "astonish-plugins")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", u.Redacted(), err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: HTTP %d: %s", u.Redacted(), resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resp, nil
}

// ResolveRef resolves ref (branch, tag or SHA; empty means HEAD) of repo to a
// 40-hex commit SHA.
func (c *Client) ResolveRef(ctx context.Context, repo, ref string) (string, error) {
	if !ValidRepo(repo) {
		return "", fmt.Errorf("invalid repository %q", repo)
	}
	if ref == "" {
		ref = "HEAD"
	}
	u := c.apiBase() + "/repos/" + repo + "/commits/" + url.PathEscape(ref)
	resp, err := c.do(ctx, u, "application/vnd.github.sha")
	if err != nil {
		return "", fmt.Errorf("resolve %s@%s: %w", repo, ref, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256))
	if err != nil {
		return "", fmt.Errorf("resolve %s@%s: read: %w", repo, ref, err)
	}
	sha := strings.ToLower(strings.TrimSpace(string(body)))
	if !shaRe.MatchString(sha) {
		return "", fmt.Errorf("resolve %s@%s: unexpected response %q", repo, ref, truncate(sha, 64))
	}
	return sha, nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// DownloadTarball downloads repo at sha and extracts it into dest with the
// top-level directory stripped. Zero-valued limit fields use DefaultLimits.
func (c *Client) DownloadTarball(ctx context.Context, repo, sha, dest string, limits Limits) (*pkgarchive.Result, error) {
	if !ValidRepo(repo) {
		return nil, fmt.Errorf("invalid repository %q", repo)
	}
	if !shaRe.MatchString(sha) {
		return nil, fmt.Errorf("invalid commit sha %q", sha)
	}
	resp, err := c.do(ctx, c.codeloadBase()+"/"+repo+"/tar.gz/"+sha, "")
	if err != nil {
		return nil, fmt.Errorf("download %s@%s: %w", repo, sha, err)
	}
	defer resp.Body.Close()
	lim := limits
	if lim.MaxTotalBytes <= 0 {
		lim.MaxTotalBytes = DefaultLimits.MaxTotalBytes
	}
	// Bound compressed bytes too, so a gzip bomb cannot stream forever.
	body := io.LimitReader(resp.Body, lim.MaxTotalBytes+1)
	res, err := pkgarchive.Extract(body, dest, pkgarchive.ExtractOptions{Limits: lim, StripTopLevel: true})
	if err != nil {
		return res, fmt.Errorf("extract %s@%s: %w", repo, sha, err)
	}
	return res, nil
}
