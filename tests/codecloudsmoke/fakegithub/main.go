// Command fakegithub is a minimal GitHub stand-in for the Code Cloud smoke
// harness: OAuth device flow, a few REST endpoints and file:// bare remotes.
//
// Usage: go run ./tests/codecloudsmoke/fakegithub -repos /tmp/repos -addr-file /tmp/addr
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const login = "codecloud-tester"

var nameRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

type device struct {
	userCode string
	approved bool
}

type server struct {
	addr  string
	repos string
	token string

	mu      sync.Mutex
	devices map[string]*device // device_code -> state
	seq     int
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *server) deviceCode(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	if r.Form.Get("client_id") == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client"})
		return
	}
	s.mu.Lock()
	s.seq++
	dc := "dc-" + randHex(8)
	uc := fmt.Sprintf("FAKE-%04d", s.seq)
	s.devices[dc] = &device{userCode: uc}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"device_code": dc, "user_code": uc,
		"verification_uri": "http://" + s.addr + "/login/device",
		"expires_in":       900, "interval": 1,
	})
}

func (s *server) accessToken(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	s.mu.Lock()
	d := s.devices[r.Form.Get("device_code")]
	s.mu.Unlock()
	switch {
	case d == nil:
		writeJSON(w, http.StatusOK, map[string]string{"error": "expired_token"})
	case !d.approved:
		writeJSON(w, http.StatusOK, map[string]string{"error": "authorization_pending"})
	default:
		s.mu.Lock()
		delete(s.devices, r.Form.Get("device_code"))
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]string{"access_token": s.token, "token_type": "bearer", "scope": "repo,read:org"})
	}
}

func (s *server) approve(w http.ResponseWriter, r *http.Request) {
	uc := r.URL.Query().Get("user_code")
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.devices {
		if d.userCode == uc {
			d.approved = true
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown user_code"})
}

func (s *server) authed(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+s.token {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "Bad credentials"})
			return
		}
		next(w, r)
	}
}

func (s *server) repoJSON(owner, name string, private bool) map[string]any {
	path := filepath.Join(s.repos, owner, name+".git")
	return map[string]any{
		"id": len(owner) + len(name), "name": name, "full_name": owner + "/" + name,
		"html_url":  "http://" + s.addr + "/" + owner + "/" + name,
		"clone_url": "file://" + path, "default_branch": "main", "private": private,
		"owner": map[string]string{"login": owner},
	}
}

func (s *server) createRepo(owner string, w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name    string `json:"name"`
		Private bool   `json:"private"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !nameRE.MatchString(body.Name) {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "Validation Failed: invalid name"})
		return
	}
	path := filepath.Join(s.repos, owner, body.Name+".git")
	if _, err := os.Stat(path); err == nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "Repository creation failed: name already exists on this account"})
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": err.Error()})
		return
	}
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", path).CombinedOutput(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "git init: " + string(out)})
		return
	}
	writeJSON(w, http.StatusCreated, s.repoJSON(owner, body.Name, body.Private))
}

func (s *server) rest(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/user":
		writeJSON(w, http.StatusOK, map[string]string{"login": login, "name": "Code Cloud Tester", "avatar_url": "http://" + s.addr + "/avatar.png"})
	case r.Method == http.MethodGet && r.URL.Path == "/user/orgs":
		writeJSON(w, http.StatusOK, []map[string]string{{"login": "cc-org", "avatar_url": ""}})
	case r.Method == http.MethodPost && r.URL.Path == "/user/repos":
		s.createRepo(login, w, r)
	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "orgs" && parts[2] == "repos":
		s.createRepo(parts[1], w, r)
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "repos":
		if _, err := os.Stat(filepath.Join(s.repos, parts[1], parts[2]+".git")); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		writeJSON(w, http.StatusOK, s.repoJSON(parts[1], parts[2], true))
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
	}
}

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "listen address")
	repos := flag.String("repos", filepath.Join(os.TempDir(), "astonish-cc-fakegh"), "bare repo directory")
	addrFile := flag.String("addr-file", "", "write the bound address here")
	flag.Parse()

	abs, err := filepath.Abs(*repos)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		log.Fatal(err)
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	s := &server{addr: ln.Addr().String(), repos: abs, token: "fake-gh-token-" + randHex(12), devices: map[string]*device{}}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /login/device/code", s.deviceCode)
	mux.HandleFunc("POST /login/oauth/access_token", s.accessToken)
	mux.HandleFunc("POST /__fake/approve", s.approve)
	mux.HandleFunc("GET /__fake/token", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"token": s.token})
	})
	mux.HandleFunc("GET /login/device", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("fake GitHub device page"))
	})
	mux.HandleFunc("/", s.authed(s.rest))

	if *addrFile != "" {
		tmp := *addrFile + ".tmp"
		if err := os.WriteFile(tmp, []byte(s.addr), 0o644); err != nil {
			log.Fatal(err)
		}
		if err := os.Rename(tmp, *addrFile); err != nil {
			log.Fatal(err)
		}
	}
	log.Printf("fakegithub listening on %s (repos %s)", s.addr, abs)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.Serve(ln))
}
