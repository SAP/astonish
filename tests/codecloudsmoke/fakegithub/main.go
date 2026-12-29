// Command fakegithub is a minimal GitHub stand-in for the Code Cloud smoke
// harness: the OAuth web flow (authorize redirect, code + PKCE + secret
// exchange), a few REST endpoints and file:// bare remotes.
//
// Usage: go run ./tests/codecloudsmoke/fakegithub -repos /tmp/repos -addr-file /tmp/addr
package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/cgi" // #nosec G504 -- test-only fake; Go >= 1.6.3 is not affected by httpoxy
	"net/url"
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

// grant is an issued authorization code.
type grant struct {
	clientID    string
	redirectURI string
	challenge   string
}

// fakeClientSecret is the client secret the fake accepts (the smoke harness
// seeds the GitHub plugin's sign-in client with it).
const fakeClientSecret = "fake-secret"

type server struct {
	addr  string
	repos string
	token string
	// public is the address clients (and the daemon) use; httpGit serves
	// repositories over git smart HTTP instead of file:// clone URLs, for
	// daemons that cannot read the host's disk (Kubernetes).
	public  string
	httpGit bool

	mu    sync.Mutex
	codes map[string]grant   // authorization code -> grant
	pulls map[string][]*pull // owner/name -> pull requests
}

type pull struct {
	Number int
	Head   string
	Base   string
	State  string
	Merged bool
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

func (s *server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	redirect := q.Get("redirect_uri")
	if q.Get("client_id") == "" || redirect == "" || q.Get("state") == "" || q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	u, err := url.Parse(redirect)
	if err != nil || u.Host == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	code := "code-" + randHex(8)
	s.mu.Lock()
	s.codes[code] = grant{clientID: q.Get("client_id"), redirectURI: redirect, challenge: q.Get("code_challenge")}
	s.mu.Unlock()
	rq := u.Query()
	rq.Set("code", code)
	rq.Set("state", q.Get("state"))
	u.RawQuery = rq.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound) // #nosec G710 -- test-only fake GitHub: redirecting to the caller-supplied redirect_uri is the OAuth authorize contract
}

func (s *server) accessToken(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	code := r.Form.Get("code")
	s.mu.Lock()
	g, ok := s.codes[code]
	delete(s.codes, code)
	s.mu.Unlock()
	sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
	if !ok || g.clientID != r.Form.Get("client_id") || r.Form.Get("client_secret") != fakeClientSecret ||
		g.redirectURI != r.Form.Get("redirect_uri") || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
		writeJSON(w, http.StatusOK, map[string]string{"error": "bad_verification_code", "error_description": "The code passed is incorrect or expired."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"access_token": s.token, "token_type": "bearer", "scope": "repo,read:org"})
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
		"html_url":  "http://" + s.public + "/" + owner + "/" + name,
		"clone_url": s.cloneURL(owner, name, path), "default_branch": "main", "private": private,
		"owner": map[string]string{"login": owner},
	}
}

func (s *server) cloneURL(owner, name, path string) string {
	if s.httpGit {
		return "http://" + s.public + "/git/" + owner + "/" + name + ".git"
	}
	return "file://" + path
}

// gitHTTP serves /git/<owner>/<name>.git/... with git http-backend (smart
// HTTP, push enabled). Credentials, when sent (the daemon always sends the
// token), must be the fake token; the harness's own host-side git runs
// anonymously.
func (s *server) gitHTTP(w http.ResponseWriter, r *http.Request) {
	if _, pw, ok := r.BasicAuth(); ok && pw != s.token {
		w.Header().Set("WWW-Authenticate", `Basic realm="fakegithub"`)
		http.Error(w, "auth required", http.StatusUnauthorized)
		return
	}
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	h := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + s.repos, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=" + login},
	}
	r2 := r.Clone(r.Context())
	r2.URL.Path = strings.TrimPrefix(r.URL.Path, "/git")
	h.ServeHTTP(w, r2)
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

func (s *server) repoPath(owner, name string) string {
	return filepath.Join(s.repos, owner, name+".git")
}

func (s *server) listRepos(owner string) []map[string]any {
	out := []map[string]any{}
	entries, _ := os.ReadDir(filepath.Join(s.repos, owner))
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".git"); ok && e.IsDir() {
			out = append(out, s.repoJSON(owner, name, true))
		}
	}
	return out
}

func (s *server) pullJSON(owner, name string, p *pull) map[string]any {
	return map[string]any{
		"number": p.Number, "html_url": fmt.Sprintf("http://%s/%s/%s/pull/%d", s.public, owner, name, p.Number),
		"state": p.State, "merged": p.Merged,
		"head": map[string]string{"ref": p.Head}, "base": map[string]string{"ref": p.Base},
	}
}

func git(dir string, args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fake", "GIT_AUTHOR_EMAIL=fake@example.com", "GIT_COMMITTER_NAME=fake", "GIT_COMMITTER_EMAIL=fake@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %v: %v: %s", args, err, out)
	}
	return nil
}

func (s *server) branchExists(owner, name, branch string) bool {
	return exec.Command("git", "-C", s.repoPath(owner, name), "rev-parse", "--verify", "-q", "refs/heads/"+branch).Run() == nil
}

func (s *server) pullsAPI(owner, name, rest string, w http.ResponseWriter, r *http.Request) {
	key := owner + "/" + name
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && rest == "":
		var body struct{ Head, Base, Title, Body string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"message": "bad body"})
			return
		}
		if !s.branchExists(owner, name, body.Head) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "Validation Failed: head does not exist"})
			return
		}
		for _, p := range s.pulls[key] {
			if p.Head == body.Head && p.State == "open" {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "A pull request already exists for " + owner + ":" + body.Head})
				return
			}
		}
		p := &pull{Number: len(s.pulls[key]) + 1, Head: body.Head, Base: body.Base, State: "open"}
		s.pulls[key] = append(s.pulls[key], p)
		writeJSON(w, http.StatusCreated, s.pullJSON(owner, name, p))
	case r.Method == http.MethodGet && rest == "":
		head := r.URL.Query().Get("head")
		if i := strings.IndexByte(head, ':'); i >= 0 {
			head = head[i+1:]
		}
		state := r.URL.Query().Get("state")
		out := []map[string]any{}
		for _, p := range s.pulls[key] {
			if (head == "" || p.Head == head) && (state == "" || state == "all" || p.State == state) {
				out = append(out, s.pullJSON(owner, name, p))
			}
		}
		writeJSON(w, http.StatusOK, out)
	case r.Method == http.MethodGet:
		for _, p := range s.pulls[key] {
			if fmt.Sprint(p.Number) == rest {
				writeJSON(w, http.StatusOK, s.pullJSON(owner, name, p))
				return
			}
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
	}
}

// seed creates owner/name with the JSON {path: content} body committed to main.
func (s *server) seed(w http.ResponseWriter, r *http.Request) {
	owner, name := r.URL.Query().Get("owner"), r.URL.Query().Get("name")
	if owner == "" {
		owner = login
	}
	if !nameRE.MatchString(owner) || !nameRE.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "bad owner/name"})
		return
	}
	var files map[string]string
	if err := json.NewDecoder(r.Body).Decode(&files); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "bad body"})
		return
	}
	bare := s.repoPath(owner, name)
	tmp, err := os.MkdirTemp("", "fakegh-seed-")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": err.Error()})
		return
	}
	defer os.RemoveAll(tmp)
	work := filepath.Join(tmp, "w")
	steps := func() error {
		if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
			return err
		}
		if err := git(s.repos, "init", "-q", "--bare", "--initial-branch=main", bare); err != nil {
			return err
		}
		if err := git(tmp, "init", "-q", "--initial-branch=main", work); err != nil {
			return err
		}
		for p, c := range files {
			full := filepath.Join(work, filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if strings.HasSuffix(p, ".sh") {
				mode = 0o755
			}
			if err := os.WriteFile(full, []byte(c), mode); err != nil {
				return err
			}
		}
		if err := git(work, "add", "-A"); err != nil {
			return err
		}
		if err := git(work, "commit", "-q", "-m", "seed"); err != nil {
			return err
		}
		return git(work, "push", "-q", bare, "HEAD:refs/heads/main")
	}
	if err := steps(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, s.repoJSON(owner, name, true))
}

// merge merges a pull request with a merge commit, like GitHub's default.
func (s *server) merge(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	owner, name := q.Get("owner"), q.Get("name")
	if owner == "" {
		owner = login
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var p *pull
	for _, c := range s.pulls[owner+"/"+name] {
		if fmt.Sprint(c.Number) == q.Get("number") {
			p = c
		}
	}
	if p == nil || p.State != "open" {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "no open pull request"})
		return
	}
	tmp, err := os.MkdirTemp("", "fakegh-merge-")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": err.Error()})
		return
	}
	defer os.RemoveAll(tmp)
	work := filepath.Join(tmp, "w")
	bare := s.repoPath(owner, name)
	steps := func() error {
		if err := git(tmp, "clone", "-q", "-b", p.Base, bare, work); err != nil {
			return err
		}
		if err := git(work, "fetch", "-q", "origin", p.Head); err != nil {
			return err
		}
		if err := git(work, "merge", "-q", "--no-ff", "-m", fmt.Sprintf("Merge pull request #%d", p.Number), "FETCH_HEAD"); err != nil {
			return err
		}
		return git(work, "push", "-q", "origin", "HEAD:refs/heads/"+p.Base)
	}
	if err := steps(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": err.Error()})
		return
	}
	p.State, p.Merged = "closed", true
	writeJSON(w, http.StatusOK, s.pullJSON(owner, name, p))
}

func (s *server) rest(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/user/repos":
		writeJSON(w, http.StatusOK, s.listRepos(login))
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "orgs" && parts[2] == "repos":
		writeJSON(w, http.StatusOK, s.listRepos(parts[1]))
	case len(parts) >= 4 && parts[0] == "repos" && parts[3] == "pulls":
		s.pullsAPI(parts[1], parts[2], strings.Join(parts[4:], "/"), w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/user":
		// Like github.com for an OAuth App token: the granted scopes.
		w.Header().Set("X-OAuth-Scopes", "repo, read:org")
		writeJSON(w, http.StatusOK, map[string]string{"login": login, "name": "Code Cloud Tester", "avatar_url": "http://" + s.public + "/avatar.png"})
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
	apiPrefix := flag.String("api-prefix", "", "serve the REST API under this path (GitHub Enterprise: /api/v3)")
	public := flag.String("public-host", "", "host[:port] clients use (default: the listen address; with -addr 0.0.0.0:P, e.g. host.lima.internal:P)")
	httpGit := flag.Bool("http-git", false, "serve repositories over git smart HTTP (/git/...) instead of file:// clone URLs")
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
	s := &server{addr: ln.Addr().String(), repos: abs, token: "fake-gh-token-" + randHex(12), codes: map[string]grant{}, pulls: map[string][]*pull{}, httpGit: *httpGit}
	s.public = s.addr
	if *public != "" {
		s.public = *public
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /login/oauth/authorize", s.authorize)
	mux.HandleFunc("POST /login/oauth/access_token", s.accessToken)
	mux.HandleFunc("POST /__fake/seed", s.seed)
	mux.HandleFunc("POST /__fake/merge", s.merge)
	mux.HandleFunc("GET /__fake/token", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"token": s.token})
	})
	mux.HandleFunc("/git/", s.gitHTTP)
	if p := strings.TrimRight(*apiPrefix, "/"); p != "" {
		mux.Handle(p+"/", http.StripPrefix(p, s.authed(s.rest)))
	} else {
		mux.HandleFunc("/", s.authed(s.rest))
	}

	if *addrFile != "" {
		tmp := *addrFile + ".tmp"
		if err := os.WriteFile(tmp, []byte(s.public), 0o644); err != nil {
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
