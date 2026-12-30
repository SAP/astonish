// Command fakeplatform is a tiny Astonish platform for the desktop connect
// smoke: OAuth discovery, authorize (302 to the loopback redirect, checking
// client_id, the redirect and S256), token (PKCE, refresh rotation, replay
// answers invalid_grant), revoke and GET /api/studio/whoami. GET
// /debug/revoked lists the revoked tokens. It prints {"port":N} on stdout
// once it listens on 127.0.0.1.
//
//	go run ./tests/desktopsmoke/fakeplatform [-no-whoami] [-email you@x]
package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

type state struct {
	mu      sync.Mutex
	seq     int
	codes   map[string]string
	refresh map[string]bool
	used    map[string]bool
	access  map[string]bool
	revoked []string
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func main() {
	noWhoAmI := flag.Bool("no-whoami", false, "serve no /api/studio/whoami (an older server)")
	email := flag.String("email", "dev@astonish.local", "the signed-in user's email")
	flag.Parse()

	st := &state{codes: map[string]string{}, refresh: map[string]bool{}, used: map[string]bool{}, access: map[string]bool{}}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"issuer": base, "authorization_endpoint": base + "/oauth/authorize",
			"token_endpoint": base + "/oauth/token", "revocation_endpoint": base + "/oauth/revoke",
			"code_challenge_methods_supported": []string{"S256"},
		})
	})
	mux.HandleFunc("GET /oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		redirect, err := url.Parse(q.Get("redirect_uri"))
		if q.Get("client_id") != "astonish-cli" || err != nil || redirect.Scheme != "http" ||
			redirect.Hostname() != "127.0.0.1" || redirect.Path != "/oauth/callback" ||
			q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
			http.Error(w, "bad authorize request", http.StatusBadRequest)
			return
		}
		st.mu.Lock()
		st.seq++
		code := fmt.Sprintf("code-%d", st.seq)
		st.codes[code] = q.Get("code_challenge")
		st.mu.Unlock()
		redirect.RawQuery = url.Values{"code": {code}, "state": {q.Get("state")}}.Encode()
		// Test fake: redirect_uri is checked above to be a 127.0.0.1 loopback callback.
		// #nosec G710 -- loopback-only redirect in a test fake.
		http.Redirect(w, r, redirect.String(), http.StatusFound)
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		st.mu.Lock()
		defer st.mu.Unlock()
		bad := func() {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "invalid grant"})
		}
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			ch, ok := st.codes[r.Form.Get("code")]
			delete(st.codes, r.Form.Get("code"))
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != ch {
				bad()
				return
			}
		case "refresh_token":
			rt := r.Form.Get("refresh_token")
			if st.used[rt] || !st.refresh[rt] {
				bad()
				return
			}
			delete(st.refresh, rt)
			st.used[rt] = true
		default:
			bad()
			return
		}
		st.seq++
		at, rt := fmt.Sprintf("fake-access-%d", st.seq), fmt.Sprintf("fake-refresh-%d", st.seq)
		st.access[at], st.refresh[rt] = true, true
		writeJSON(w, http.StatusOK, map[string]any{"access_token": at, "refresh_token": rt, "expires_in": 900, "token_type": "Bearer"})
	})
	mux.HandleFunc("POST /oauth/revoke", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		st.mu.Lock()
		st.revoked = append(st.revoked, r.Form.Get("token"))
		delete(st.refresh, r.Form.Get("token"))
		st.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /debug/revoked", func(w http.ResponseWriter, _ *http.Request) {
		st.mu.Lock()
		list := append([]string{}, st.revoked...)
		st.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"revoked": list})
	})
	if !*noWhoAmI {
		mux.HandleFunc("GET /api/studio/whoami", func(w http.ResponseWriter, r *http.Request) {
			st.mu.Lock()
			ok := st.access[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
			st.mu.Unlock()
			if !ok {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"user":   map[string]string{"id": "u1", "email": *email, "displayName": "Dev Admin"},
				"org":    "acme",
				"team":   "core",
				"server": map[string]any{"version": "fake-1.0", "desktopApi": 1},
			})
		})
	}
	fmt.Printf("{\"port\":%d}\n", ln.Addr().(*net.TCPAddr).Port)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	if err := srv.Serve(ln); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
