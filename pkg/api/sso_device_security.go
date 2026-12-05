package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"html"
	"net"
	"net/http"
	"strings"
	"time"
)

// Browser-visible session identifiers, human codes and redemption secrets are
// separate. Security metadata lives in the existing result_data JSON column.
type deviceSecurity struct {
	Authorized   bool   `json:"authorized"`
	UserCode     string `json:"user_code"`
	BrowserHash  string `json:"browser_hash"`
	PKCEVerifier string `json:"pkce_verifier"`
}

func ssoSecretHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func ssoBrowserCookieName(code string) string { return "astonish_sso_" + ssoSecretHash(code)[:24] }

func ssoHostBrowserCookieName(code string) string { return "__Host-" + ssoBrowserCookieName(code) }

func isLoopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), "]"), "[")
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func ssoBrowserCookieNameForRequest(r *http.Request, code string) (string, bool) {
	if isSecureRequest(r) {
		return ssoHostBrowserCookieName(code), true
	}
	if isLoopbackHost(r.Host) {
		return ssoBrowserCookieName(code), true
	}
	return "", false
}

// readSSOBrowserCookie enforces __Host- on HTTPS, allows the unprefixed cookie
// only on loopback plain HTTP, and rejects ambiguous duplicate binding cookies.
func readSSOBrowserCookie(r *http.Request, code string) (string, bool) {
	expectedName, ok := ssoBrowserCookieNameForRequest(r, code)
	if !ok {
		return "", false
	}
	baseName := ssoBrowserCookieName(code)
	hostName := ssoHostBrowserCookieName(code)
	var matched *http.Cookie
	count := 0
	for _, c := range r.Cookies() {
		if c.Name == baseName || c.Name == hostName {
			count++
			matched = c
		}
	}
	if count != 1 || matched == nil || matched.Name != expectedName || matched.Value == "" {
		return "", false
	}
	return matched.Value, true
}

func ssoBrowserMatches(r *http.Request, sess *deviceSession) bool {
	value, ok := readSSOBrowserCookie(r, sess.DeviceCode)
	return ok && sess.Security.BrowserHash != "" && subtle.ConstantTimeCompare([]byte(ssoSecretHash(value)), []byte(sess.Security.BrowserHash)) == 1
}

func setSSOBrowserCookie(w http.ResponseWriter, r *http.Request, code, value string) bool {
	name, ok := ssoBrowserCookieNameForRequest(r, code)
	if !ok {
		return false
	}
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   int(deviceSessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   isSecureRequest(r),
		SameSite: http.SameSiteLaxMode,
	})
	return true
}

func ssoResponseHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
}

func (h *SSOHandler) renderDeviceApproval(w http.ResponseWriter, locator, csrf string) {
	ssoResponseHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Authorize Astonish CLI</title><style>%s input,button{margin:12px;padding:12px;max-width:100%%} h1{margin-bottom:16px}</style></head><body><main class="card"><h1>Authorize your Astonish CLI</h1><p class="muted">Continue only if you started this login in your own terminal. Enter the code displayed there. Never authorize a login requested by someone else or enter a code sent in a message.</p><form method="post" action="/api/auth/sso/verify/%s"><input type="hidden" name="csrf" value="%s"><label for="user_code">Code from your terminal</label><input id="user_code" name="user_code" required autocomplete="off" maxlength="32"><button type="submit">Authorize my CLI</button></form><a href="/">Cancel</a></main></body></html>`, ssoPageBaseCSS, html.EscapeString(locator), html.EscapeString(csrf))
}

// Claim changes the state with a compare-and-swap. A browser request and a
// callback each claim once, so neither can be replayed across server replicas.
func (s *memoryDeviceSessionStore) Claim(_ context.Context, code, state, next string, security deviceSecurity) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.sessions[code]
	if sess == nil || sess.State != state || sess.Status != deviceStatusPending || time.Since(sess.CreatedAt) > deviceSessionTTL {
		return false
	}
	copy := *sess
	delete(s.byState, state)
	copy.State = next
	copy.Security = security
	s.sessions[code] = &copy
	s.byState[next] = code
	return true
}

func (s *memoryDeviceSessionStore) Consume(_ context.Context, code string) *deviceSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.sessions[code]
	if sess == nil || sess.Status != deviceStatusComplete || time.Since(sess.CreatedAt) > deviceSessionTTL {
		return nil
	}
	delete(s.sessions, code)
	delete(s.byState, sess.State)
	copy := *sess
	return &copy
}

func normalizeSSOUserCode(value string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(value), "-", ""))
}
