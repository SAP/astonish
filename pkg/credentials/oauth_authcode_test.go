package credentials

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// authCodeTokenServer is a fake token endpoint for refresh_token grants. It
// records the last request's form and Basic auth, and answers with resp.
type authCodeTokenServer struct {
	srv       *httptest.Server
	form      map[string]string
	basicUser string
	basicPass string
	hasBasic  bool
}

func newAuthCodeTokenServer(t *testing.T, resp map[string]any) *authCodeTokenServer {
	t.Helper()
	s := &authCodeTokenServer{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		s.form = map[string]string{}
		for k := range r.PostForm {
			s.form[k] = r.PostForm.Get(k)
		}
		s.basicUser, s.basicPass, s.hasBasic = r.BasicAuth()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func TestRefreshAuthCodePublicClient(t *testing.T) {
	s := newAuthCodeTokenServer(t, map[string]any{"access_token": "new-at", "expires_in": 120})
	at, rt, exp, err := RefreshAuthCodeToken(&Credential{Type: CredOAuthAuthCode, TokenURL: s.srv.URL, ClientID: "pub", RefreshToken: "rt-1"})
	if err != nil {
		t.Fatal(err)
	}
	if at != "new-at" || rt != "" || exp != 120 {
		t.Errorf("got %q %q %d", at, rt, exp)
	}
	if s.hasBasic {
		t.Error("public client sent Basic auth")
	}
	if s.form["client_id"] != "pub" || s.form["grant_type"] != "refresh_token" || s.form["refresh_token"] != "rt-1" {
		t.Errorf("form = %v", s.form)
	}
	if _, ok := s.form["client_secret"]; ok {
		t.Error("public client sent client_secret")
	}
}

func TestRefreshAuthCodeConfidentialClient(t *testing.T) {
	s := newAuthCodeTokenServer(t, map[string]any{"access_token": "conf-at"})
	at, _, exp, err := RefreshAuthCodeToken(&Credential{Type: CredOAuthAuthCode, TokenURL: s.srv.URL, ClientID: "cid", ClientSecret: "sec", RefreshToken: "rt"})
	if err != nil {
		t.Fatal(err)
	}
	if at != "conf-at" || exp != 3600 {
		t.Errorf("got %q %d", at, exp)
	}
	if !s.hasBasic || s.basicUser != "cid" || s.basicPass != "sec" {
		t.Errorf("basic = %v %q %q", s.hasBasic, s.basicUser, s.basicPass)
	}
	if _, ok := s.form["client_id"]; ok {
		t.Error("confidential client duplicated client_id in form")
	}
	// The package-internal caller still works through the alias.
	if at2, _, _, err := refreshAuthCodeToken(&Credential{TokenURL: s.srv.URL, ClientID: "cid", ClientSecret: "sec", RefreshToken: "rt"}); err != nil || at2 != "conf-at" {
		t.Errorf("alias = %q %v", at2, err)
	}
}

func TestRefreshAuthCodeRotatesRefreshToken(t *testing.T) {
	s := newAuthCodeTokenServer(t, map[string]any{"access_token": "at-2", "refresh_token": "rt-2", "expires_in": 60})
	at, rt, exp, err := RefreshAuthCodeToken(&Credential{TokenURL: s.srv.URL, ClientID: "pub", RefreshToken: "rt-1"})
	if err != nil {
		t.Fatal(err)
	}
	if at != "at-2" || rt != "rt-2" || exp != 60 {
		t.Errorf("got %q %q %d", at, rt, exp)
	}
	// Missing inputs are rejected before any request.
	for name, c := range map[string]*Credential{
		"nil":       nil,
		"no url":    {ClientID: "c", RefreshToken: "r"},
		"no rt":     {TokenURL: s.srv.URL, ClientID: "c"},
		"no client": {TokenURL: s.srv.URL, RefreshToken: "r"},
	} {
		if _, _, _, err := RefreshAuthCodeToken(c); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	// Provider errors are surfaced.
	e := newAuthCodeTokenServer(t, map[string]any{"error": "invalid_grant", "error_description": "revoked"})
	if _, _, _, err := RefreshAuthCodeToken(&Credential{TokenURL: e.srv.URL, ClientID: "pub", RefreshToken: "rt"}); err == nil {
		t.Error("expected invalid_grant error")
	}
}

func TestTokenPlaceholderCredentialNames(t *testing.T) {
	got := TokenPlaceholderCredentialNames(map[string]string{
		"Authorization": "Bearer {{CREDENTIAL:b:token}}",
		"X-Other":       "{{CREDENTIAL:a:token}} {{CREDENTIAL:b:token}}",
		"X-Value":       "{{CREDENTIAL:c:value}}",
		"Plain":         "nothing",
	})
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("names = %v", got)
	}
	if TokenPlaceholderCredentialNames(nil) != nil {
		t.Error("expected nil for no placeholders")
	}
}
