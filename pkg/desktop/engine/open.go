package engine

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// OpenTarget is where POST .../open sends a path or URL.
type OpenTarget string

const (
	// OpenEditor opens a file or folder in the user's code editor.
	OpenEditor OpenTarget = "editor"
	// OpenFinder reveals a file or folder in Finder (the file manager).
	OpenFinder OpenTarget = "finder"
	// OpenDefault opens a file with its default application.
	OpenDefault OpenTarget = "default"
	// OpenBrowser opens a localhost URL in the default browser (and, via
	// POST /local/v1/open-url, the signed-in platform's pages).
	OpenBrowser OpenTarget = "browser"
)

// editorCandidates are tried in order on the login PATH after $ASTONISH_EDITOR.
var editorCandidates = []string{"cursor", "code", "zed"}

// opener starts a program detached; tests replace it.
type opener func(name string, args []string, env []string) error

// startDetached runs name without waiting for it (GUI launchers return
// quickly; the process is reaped in the background).
func startDetached(name string, args []string, env []string) error {
	cmd := exec.Command(name, args...) // #nosec G204 -- fixed programs, confined paths, validated URLs
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// openRequest is the body of the open routes.
type openRequest struct {
	Path   string     `json:"path"`
	URL    string     `json:"url"`
	Target OpenTarget `json:"target"`
}

// errBadURL rejects URLs other than http(s) on localhost.
var errBadURL = errors.New("only http(s)://localhost or 127.0.0.1 URLs can be opened")

// localURL validates raw as an http(s) URL on localhost / 127.0.0.1.
func localURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return "", errBadURL
	}
	host := u.Hostname()
	if host != "localhost" && host != "127.0.0.1" {
		return "", errBadURL
	}
	if p := u.Port(); p != "" {
		if _, err := net.LookupPort("tcp", p); err != nil {
			return "", errBadURL
		}
	}
	return u.String(), nil
}

// openCommand returns the program and arguments that open abs (or rawURL)
// for target, in env.
func openCommand(target OpenTarget, abs, rawURL string, env []string) (string, []string, error) {
	darwin := runtime.GOOS == "darwin"
	switch target {
	case OpenBrowser:
		if darwin {
			return "open", []string{rawURL}, nil
		}
		return "xdg-open", []string{rawURL}, nil
	case OpenFinder:
		if darwin {
			return "open", []string{"-R", abs}, nil
		}
		dir := abs
		if st, err := os.Stat(abs); err == nil && !st.IsDir() {
			dir = filepath.Dir(abs)
		}
		return "xdg-open", []string{dir}, nil
	case OpenDefault:
		if darwin {
			return "open", []string{abs}, nil
		}
		return "xdg-open", []string{abs}, nil
	case OpenEditor:
		if fields := splitCommand(envValue(env, "ASTONISH_EDITOR")); len(fields) > 0 {
			if p, ok := lookPathIn(env, fields[0]); ok {
				return p, append(fields[1:], abs), nil
			}
		}
		for _, name := range editorCandidates {
			if p, ok := lookPathIn(env, name); ok {
				return p, []string{abs}, nil
			}
		}
		if darwin {
			if st, err := os.Stat(abs); err == nil && !st.IsDir() {
				return "open", []string{"-t", abs}, nil
			}
			return "open", []string{abs}, nil
		}
		return "xdg-open", []string{abs}, nil
	}
	return "", nil, errors.New("unknown open target")
}

// openIn validates q against root and starts the matching program. It
// returns the program's base name.
func (s *server) openIn(ctx context.Context, root string, q openRequest) (string, int, error) {
	env := LoginEnv(ctx)
	var abs, rawURL string
	switch q.Target {
	case OpenBrowser:
		u, err := localURL(q.URL)
		if err != nil {
			return "", http.StatusBadRequest, err
		}
		rawURL = u
	case OpenEditor, OpenFinder, OpenDefault:
		if q.URL != "" {
			return "", http.StatusBadRequest, errBadURL
		}
		p, err := confine(root, q.Path)
		if err != nil {
			switch {
			case errors.Is(err, errOutsideRoot):
				return "", http.StatusForbidden, err
			case errors.Is(err, errRootNotFound):
				return "", http.StatusNotFound, err
			}
			return "", http.StatusBadRequest, errInvalidPath
		}
		if _, err := os.Stat(p); err != nil {
			return "", http.StatusNotFound, errors.New("file not found")
		}
		abs = p
	default:
		return "", http.StatusBadRequest, errors.New("target must be editor, finder, default or browser")
	}
	name, args, err := openCommand(q.Target, abs, rawURL, env)
	if err != nil {
		return "", http.StatusBadRequest, err
	}
	open := s.opener
	if open == nil {
		open = startDetached
	}
	if err := open(name, args, env); err != nil {
		return "", http.StatusInternalServerError, err
	}
	return filepath.Base(name), http.StatusOK, nil
}

func (s *server) handleOpen(w http.ResponseWriter, r *http.Request, root string) {
	var q openRequest
	if err := decodeBody(r, &q); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	opened, code, err := s.openIn(r.Context(), root, q)
	if err != nil {
		writeError(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"opened": opened})
}

// handleRepositoryOpen opens the repository folder itself in the editor or
// Finder (the sidebar repository menu; no session needed).
func (s *server) handleRepositoryOpen(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.repository(w, r)
	if !ok {
		return
	}
	var q openRequest
	if err := decodeBody(r, &q); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if q.Target != OpenEditor && q.Target != OpenFinder {
		writeError(w, http.StatusBadRequest, "target must be editor or finder")
		return
	}
	root, err := filepath.EvalSymlinks(repo.Path)
	if err != nil {
		writeError(w, http.StatusNotFound, "folder not found")
		return
	}
	opened, code, err := s.openIn(r.Context(), root, openRequest{Target: q.Target, Path: q.Path})
	if err != nil {
		writeError(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"opened": opened})
}

// pathOpenURL opens a URL in the system browser (Desktop P6b): the Code
// tab's "Open in browser" / "Manage in browser" links and a preview's
// "Open in new tab".
const pathOpenURL = "/local/v1/open-url"

// errOpenURLRefused rejects URLs other than the signed-in platform's and
// loopback ones.
var errOpenURLRefused = errors.New("only the signed-in platform or loopback URLs can be opened")

// openableURL validates raw for POST /local/v1/open-url: a loopback
// http(s) URL (localURL), or an http(s) URL without user info whose scheme
// and host equal platformURL's ("" = no sign-in: loopback only).
func openableURL(raw, platformURL string) (string, error) {
	if u, err := localURL(raw); err == nil {
		return u, nil
	}
	if platformURL == "" {
		return "", errOpenURLRefused
	}
	p, err := url.Parse(platformURL)
	if err != nil || p.Host == "" {
		return "", errOpenURLRefused
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Opaque != "" || u.User != nil || u.Host == "" {
		return "", errOpenURLRefused
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || scheme != strings.ToLower(p.Scheme) || !strings.EqualFold(u.Host, p.Host) {
		return "", errOpenURLRefused
	}
	return u.String(), nil
}

// handleOpenURL opens a URL in the system browser (engine token). Only
// loopback URLs and the signed-in (connected or expired) platform's own
// origin are opened.
func (s *server) handleOpenURL(w http.ResponseWriter, r *http.Request) {
	var q struct {
		URL string `json:"url"`
	}
	if !decodeJSONBody(w, r, 16<<10, &q) {
		return
	}
	var platformURL string
	if s.platform != nil {
		if info := s.platform.info(); info.State == PlatformConnected || info.State == PlatformExpired {
			platformURL = info.URL
		}
	}
	u, err := openableURL(q.URL, platformURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	env := LoginEnv(r.Context())
	name, args, err := openCommand(OpenBrowser, "", u, env)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	open := s.opener
	if open == nil {
		open = startDetached
	}
	if err := open(name, args, env); err != nil {
		writeError(w, http.StatusInternalServerError, "could not open the browser")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"opened": filepath.Base(name)})
}
