package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"html"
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
func ssoBrowserMatches(r *http.Request, sess *deviceSession) bool {
	cookie, err := r.Cookie(ssoBrowserCookieName(sess.DeviceCode))
	return err == nil && cookie.Value != "" && sess.Security.BrowserHash != "" && subtle.ConstantTimeCompare([]byte(ssoSecretHash(cookie.Value)), []byte(sess.Security.BrowserHash)) == 1
}
func setSSOBrowserCookie(w http.ResponseWriter, r *http.Request, code, value string) {
	http.SetCookie(w, &http.Cookie{Name: ssoBrowserCookieName(code), Value: value, Path: "/api/auth/sso/", MaxAge: int(deviceSessionTTL.Seconds()), HttpOnly: true, Secure: isSecureRequest(r), SameSite: http.SameSiteLaxMode})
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
