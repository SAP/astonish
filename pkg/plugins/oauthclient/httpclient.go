// Package oauthclient is a minimal OAuth 2.1 client for remote MCP servers:
// protected-resource and authorization-server discovery (RFC 9728, RFC 8414 /
// OpenID Connect discovery), dynamic client registration (RFC 7591), PKCE
// (RFC 7636) and the authorization-code exchange with resource indicators
// (RFC 8707). It has no dependency on the Astonish API.
package oauthclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

const (
	// MaxResponseBytes caps every response body read through NewHTTPClient.
	MaxResponseBytes = 1 << 20
	maxRedirects     = 5
	clientTimeout    = 15 * time.Second
)

// ErrBlockedAddress is returned when a request targets a disallowed address.
var ErrBlockedAddress = errors.New("oauthclient: destination address is not allowed")

// NewHTTPClient returns an HTTP client for outbound discovery, registration
// and token requests. It only allows https URLs, refuses to connect to
// private, loopback, link-local and unspecified addresses, re-checks every
// redirect (at most 5) and caps response bodies at 1 MB. allowLoopback
// additionally permits loopback destinations over plain http (tests and
// local development only).
func NewHTTPClient(allowLoopback bool) *http.Client {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil {
				return fmt.Errorf("%w: %s", ErrBlockedAddress, host)
			}
			if blockedIP(ip, allowLoopback) {
				return fmt.Errorf("%w: %s", ErrBlockedAddress, ip)
			}
			return nil
		},
	}
	base := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: clientTimeout,
		MaxIdleConns:          10,
		IdleConnTimeout:       30 * time.Second,
	}
	return &http.Client{
		Timeout:   clientTimeout,
		Transport: &guardTransport{base: base, allowLoopback: allowLoopback},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("oauthclient: too many redirects")
			}
			return CheckURL(req.URL, allowLoopback)
		},
	}
}

// guardTransport enforces the URL policy on every request and caps bodies.
type guardTransport struct {
	base          http.RoundTripper
	allowLoopback bool
}

func (g *guardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := CheckURL(req.URL, g.allowLoopback); err != nil {
		return nil, err
	}
	resp, err := g.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &limitedBody{r: io.LimitReader(resp.Body, MaxResponseBytes), c: resp.Body}
	return resp, nil
}

type limitedBody struct {
	r io.Reader
	c io.Closer
}

func (l *limitedBody) Read(p []byte) (int, error) { return l.r.Read(p) }
func (l *limitedBody) Close() error               { return l.c.Close() }

// CheckURL validates an outbound URL: https only (plain http only for
// loopback hosts when allowLoopback), no embedded credentials, and no
// literal IP that is private, loopback, link-local or unspecified.
func CheckURL(u *url.URL, allowLoopback bool) error {
	if u == nil || u.Host == "" {
		return errors.New("oauthclient: URL must be absolute")
	}
	if u.User != nil {
		return errors.New("oauthclient: URL must not contain credentials")
	}
	host := u.Hostname()
	loop := isLoopbackName(host)
	switch u.Scheme {
	case "https":
	case "http":
		if !(allowLoopback && loop) {
			return fmt.Errorf("oauthclient: %s must use https", u.Redacted())
		}
	default:
		return fmt.Errorf("oauthclient: unsupported URL scheme %q", u.Scheme)
	}
	if loop && !allowLoopback {
		return fmt.Errorf("%w: %s", ErrBlockedAddress, host)
	}
	if ip := net.ParseIP(host); ip != nil && blockedIP(ip, allowLoopback) {
		return fmt.Errorf("%w: %s", ErrBlockedAddress, ip)
	}
	return nil
}

func isLoopbackName(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func blockedIP(ip net.IP, allowLoopback bool) bool {
	if ip.IsLoopback() {
		return !allowLoopback
	}
	if ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() ||
		isCGNAT(ip) {
		return true
	}
	for _, n := range extraBlockedNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// extraBlockedNets are special-purpose ranges net.IP has no predicate for:
// IETF protocol assignments, benchmarking, and NAT64 (which can map to any
// internal IPv4 address).
var extraBlockedNets = func() []*net.IPNet {
	var out []*net.IPNet
	for _, cidr := range []string{"192.0.0.0/24", "198.18.0.0/15", "64:ff9b::/96", "64:ff9b:1::/48"} {
		_, n, err := net.ParseCIDR(cidr)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}()

// isCGNAT reports 100.64.0.0/10 (shared address space, often cluster-internal).
func isCGNAT(ip net.IP) bool {
	v4 := ip.To4()
	return v4 != nil && v4[0] == 100 && v4[1]&0xc0 == 64
}

// do sends req with ctx and returns the response; callers close the body.
func do(ctx context.Context, hc *http.Client, req *http.Request) (*http.Response, error) {
	if hc == nil {
		hc = NewHTTPClient(false)
	}
	return hc.Do(req.WithContext(ctx))
}
