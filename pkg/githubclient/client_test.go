package githubclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func testConfig(srv *httptest.Server) Config {
	return Config{WebURL: srv.URL, APIURL: srv.URL, ClientID: "cid", HTTP: srv.Client()}
}

func TestStartDeviceAndPoll(t *testing.T) {
	var polls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Header.Get("Accept") != "application/json" {
			t.Errorf("missing Accept header")
		}
		switch r.URL.Path {
		case "/login/device/code":
			if r.Form.Get("client_id") != "cid" || r.Form.Get("scope") != DefaultScopes {
				t.Errorf("bad form %v", r.Form)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"device_code": "dc", "user_code": "ABCD-1234", "verification_uri": "https://x/login/device", "expires_in": 900, "interval": 5})
		case "/login/oauth/access_token":
			if r.Form.Get("device_code") != "dc" || r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:device_code" {
				t.Errorf("bad poll form %v", r.Form)
			}
			if atomic.AddInt32(&polls, 1) == 1 {
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "authorization_pending"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "tok"})
		}
	}))
	defer srv.Close()
	cfg := testConfig(srv)
	dc, err := cfg.StartDevice(context.Background())
	if err != nil || dc.UserCode != "ABCD-1234" || dc.DeviceCode != "dc" || dc.Interval != 5 {
		t.Fatalf("start: %+v %v", dc, err)
	}
	tok, res, err := cfg.PollDevice(context.Background(), "dc")
	if err != nil || res != PollPending || tok != "" {
		t.Fatalf("poll1: %q %q %v", tok, res, err)
	}
	tok, res, err = cfg.PollDevice(context.Background(), "dc")
	if err != nil || res != PollOK || tok != "tok" {
		t.Fatalf("poll2: %q %q %v", tok, res, err)
	}
}

func TestPollDeniedExpired(t *testing.T) {
	for _, want := range []PollResult{PollDenied, PollExpired, PollSlowDown} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]string{"error": string(want)})
		}))
		_, res, err := testConfig(srv).PollDevice(context.Background(), "dc")
		srv.Close()
		if err != nil || res != want {
			t.Fatalf("want %s got %s %v", want, res, err)
		}
	}
}

func TestCreateRepoUserAndOrgPaths(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
			t.Errorf("bad headers %v", r.Header)
		}
		paths = append(paths, r.Method+" "+r.URL.Path)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["name"] != "app" || body["private"] != true || body["auto_init"] != false {
			t.Errorf("bad body %v", body)
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 7, "name": "app", "full_name": "o/app", "clone_url": "https://x/o/app.git", "default_branch": "main", "private": true, "owner": map[string]string{"login": "o"}})
	}))
	defer srv.Close()
	c := testConfig(srv).WithToken("tok")
	r, err := c.CreateRepo(context.Background(), "me", true, "app", true)
	if err != nil || r.ID != 7 || r.Owner.Login != "o" || r.DefaultBranch != "main" {
		t.Fatalf("user repo: %+v %v", r, err)
	}
	if _, err := c.CreateRepo(context.Background(), "my-org", false, "app", true); err != nil {
		t.Fatal(err)
	}
	if strings.Join(paths, ",") != "POST /user/repos,POST /orgs/my-org/repos" {
		t.Fatalf("paths %v", paths)
	}
}

func TestOwnersIncludesOrgs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user":
			_ = json.NewEncoder(w).Encode(map[string]string{"login": "me", "avatar_url": "a"})
		case "/user/orgs":
			_ = json.NewEncoder(w).Encode([]map[string]string{{"login": "org1"}, {"login": "org2"}})
		}
	}))
	defer srv.Close()
	owners, err := testConfig(srv).WithToken("tok").Owners(context.Background())
	if err != nil || len(owners) != 3 || owners[0] != (Owner{Login: "me", Type: "user", AvatarURL: "a"}) || owners[2].Login != "org2" || owners[2].Type != "org" {
		t.Fatalf("owners %+v %v", owners, err)
	}
}

func TestUnauthorizedMapped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/o/missing" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
	}))
	defer srv.Close()
	c := testConfig(srv).WithToken("secret-token")
	_, err := c.User(context.Background())
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("want ErrUnauthorized, got %v", err)
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Fatal("token leaked into error")
	}
	if _, err := c.GetRepo(context.Background(), "o", "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestConfigFromEnvDefaults(t *testing.T) {
	t.Setenv("ASTONISH_GITHUB_URL", "")
	t.Setenv("ASTONISH_GITHUB_API_URL", "")
	t.Setenv("ASTONISH_GITHUB_CLIENT_ID", "")
	c := ConfigFromEnv()
	if c.WebURL != "https://github.com" || c.APIURL != "https://api.github.com" || c.ClientID != DefaultClientID || !c.Configured() {
		t.Fatalf("defaults %+v", c)
	}
	if c.HTTP == nil || c.HTTP.Timeout == 0 || c.HTTP.CheckRedirect == nil {
		t.Fatal("http client not hardened")
	}
	// GitHub Enterprise without its own app: the github.com app does not
	// exist there, so the server stays unconfigured.
	t.Setenv("ASTONISH_GITHUB_URL", "http://ghe/")
	t.Setenv("ASTONISH_GITHUB_API_URL", "http://ghe/api/v3")
	if c := ConfigFromEnv(); c.Configured() {
		t.Fatalf("GHE must not inherit the github.com client ID: %+v", c)
	}
	t.Setenv("ASTONISH_GITHUB_CLIENT_ID", "abc")
	c = ConfigFromEnv()
	if c.WebURL != "http://ghe" || c.APIURL != "http://ghe/api/v3" || !c.Configured() {
		t.Fatalf("env %+v", c)
	}
}

func TestPollDeviceParses400OAuthErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "authorization_pending"})
	}))
	defer srv.Close()
	_, res, err := testConfig(srv).PollDevice(context.Background(), "dc")
	if err != nil || res != PollPending {
		t.Fatalf("RFC 8628 400 pending = %s %v", res, err)
	}
}

func TestPollDeviceTerminalErrorIsFailed(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusBadRequest} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "device_flow_disabled", "error_description": "Device Flow must be explicitly enabled"})
		}))
		_, res, err := testConfig(srv).PollDevice(context.Background(), "dc")
		srv.Close()
		if res != PollFailed || err == nil || !strings.Contains(err.Error(), "device_flow_disabled: Device Flow must be explicitly enabled") {
			t.Fatalf("status %d: res=%s err=%v", status, res, err)
		}
	}
}

func TestListReposUserAndOrg(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.EscapedPath()+"?"+r.URL.RawQuery)
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "full_name": "o/a", "name": "a", "default_branch": "main", "owner": map[string]string{"login": "o"}}})
	}))
	defer srv.Close()
	c := testConfig(srv).WithToken("tok")
	repos, err := c.ListRepos(context.Background(), "me", true)
	if err != nil || len(repos) != 1 || repos[0].FullName != "o/a" || repos[0].DefaultBranch != "main" {
		t.Fatalf("user repos %+v %v", repos, err)
	}
	if _, err := c.ListRepos(context.Background(), "my org", false); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET /user/repos?affiliation=owner,collaborator,organization_member&sort=updated&per_page=100",
		"GET /orgs/my%20org/repos?per_page=100&sort=updated",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("paths\n got %v\nwant %v", got, want)
	}
}

func TestCreateGetListPulls(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.EscapedPath())
		pr := map[string]any{"number": 7, "html_url": "https://gh/o/a/pull/7", "state": "open", "merged": false, "head": map[string]string{"ref": "astonish/onboarding"}, "base": map[string]string{"ref": "main"}}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/a/pulls":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["head"] != "astonish/onboarding" || body["base"] != "main" || body["title"] != "T" || body["body"] != "B" {
				t.Errorf("bad body %v", body)
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(pr)
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message":"A pull request already exists"}`))
		case r.URL.Path == "/repos/o/a/pulls/7":
			pr["state"], pr["merged"] = "closed", true
			_ = json.NewEncoder(w).Encode(pr)
		case r.URL.Path == "/repos/o/a/pulls":
			if r.URL.Query().Get("head") != "o:astonish/onboarding" || r.URL.Query().Get("state") != "all" {
				t.Errorf("bad query %v", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode([]any{pr})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := testConfig(srv).WithToken("tok")
	ctx := context.Background()

	p, err := c.CreatePull(ctx, "o", "a", "astonish/onboarding", "main", "T", "B")
	if err != nil || p.Number != 7 || p.HTMLURL != "https://gh/o/a/pull/7" || p.Head.Ref != "astonish/onboarding" || p.Base.Ref != "main" || p.State != "open" {
		t.Fatalf("create %+v %v", p, err)
	}
	_, err = c.CreatePull(ctx, "o", "dup", "h", "main", "T", "B")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusUnprocessableEntity || !strings.Contains(ae.Message, "already exists") {
		t.Fatalf("422 not surfaced as *APIError: %#v", err)
	}
	g, err := c.GetPull(ctx, "o", "a", 7)
	if err != nil || !g.Merged || g.State != "closed" {
		t.Fatalf("get %+v %v", g, err)
	}
	ps, err := c.ListPulls(ctx, "o", "a", "o:astonish/onboarding", "all")
	if err != nil || len(ps) != 1 || ps[0].Number != 7 {
		t.Fatalf("list %+v %v", ps, err)
	}
	if _, err := c.GetPull(ctx, "we ird", "re/po", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want not found, got %v", err)
	}
	if last := got[len(got)-1]; last != "GET /repos/we%20ird/re%2Fpo/pulls/1" {
		t.Fatalf("path not escaped: %s", last)
	}
}
