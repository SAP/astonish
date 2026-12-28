// Command botteamsmoke drives a running Astonish daemon through Bots on the
// agent-team engine without a model provider: turns are scripted (test
// routes). Run it through run.sh, which starts a throwaway daemon.
//
// Usage: go run ./tests/botteamsmoke -base http://localhost:9494 -stages team
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type stage struct {
	name string
	run  func(*harness) error
}

var stages []stage

func register(name string, fn func(*harness) error) { stages = append(stages, stage{name, fn}) }

type harness struct {
	base            string
	client          *http.Client
	stage           string
	email, password string
	loggedInAt      time.Time
	created         map[string]bool
}

func (h *harness) pass(step string) { fmt.Printf("PASS %s/%s\n", h.stage, step) }
func (h *harness) skip(step, why string) {
	fmt.Printf("SKIP %s/%s (%s)\n", h.stage, step, why)
}
func (h *harness) fail(step string, err error) error {
	return fmt.Errorf("%s/%s: %w", h.stage, step, err)
}

func (h *harness) ensureLogin() error {
	if h.email == "" || time.Since(h.loggedInAt) < 10*time.Minute {
		return nil
	}
	raw, _ := json.Marshal(map[string]string{"email": h.email, "password": h.password})
	resp, err := h.client.Post(h.base+"/api/auth/login", "application/json", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("login: HTTP %d %s", resp.StatusCode, data)
	}
	h.loggedInAt = time.Now()
	return nil
}

func (h *harness) request(method, path string, body any) (int, []byte, error) {
	if err := h.ensureLogin(); err != nil {
		return 0, nil, err
	}
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, h.base+path, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	resp, err := h.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data, nil
}

func waitFor(timeout time.Duration, cond func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		ok, err := cond()
		if ok {
			return nil
		}
		last = err
		time.Sleep(500 * time.Millisecond)
	}
	if last != nil {
		return fmt.Errorf("timed out after %s: %w", timeout, last)
	}
	return fmt.Errorf("timed out after %s", timeout)
}

// --- Bot API ----------------------------------------------------------------

type botSession struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Error  string `json:"error"`
}

type botView struct {
	ID        string      `json:"id"`
	Name      string      `json:"name"`
	SessionID string      `json:"sessionId"`
	Status    string      `json:"status"`
	Session   *botSession `json:"session"`
	Team      *struct {
		Status  string `json:"status"`
		Open    int    `json:"open"`
		Waiting int    `json:"waiting"`
		Working int    `json:"working"`
	} `json:"team"`
}

type teamHandoff struct {
	ID         string `json:"id"`
	Role       string `json:"role"`
	Work       string `json:"work"`
	Status     string `json:"status"`
	Attempt    int    `json:"attempt"`
	Recoveries int    `json:"recoveries"`
}

type teamRun struct {
	ID          string                 `json:"id"`
	Status      string                 `json:"status"`
	Error       string                 `json:"error"`
	Delivered   bool                   `json:"delivered"`
	RecoveredAt *time.Time             `json:"recoveredAt"`
	Handoffs    []teamHandoff          `json:"handoffs"`
	Roles       map[string]teamRoleRef `json:"roles"`
	Items       []teamItem             `json:"items"`
	Works       []teamWork             `json:"works"`
	// PendingWorkCleanups: deleted works whose files are not removed yet.
	PendingWorkCleanups []string `json:"pendingWorkCleanups"`
	Pack                struct {
		Roles []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"roles"`
	} `json:"pack"`
}

type teamWork struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Total  int    `json:"total"`
}

type teamRoleRef struct {
	SessionID string            `json:"sessionId"`
	Sessions  map[string]string `json:"sessions"`
	Work      string            `json:"work"`
	Status    string            `json:"status"`
	Turns     int               `json:"turns"`
}

type teamView struct {
	Run       *teamRun `json:"run"`
	Proposals []struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Role   struct {
			ID string `json:"id"`
		} `json:"role"`
	} `json:"proposals"`
}

func (h *harness) createBot(name, message string, script json.RawMessage) (*botView, error) {
	body := map[string]any{"name": name, "message": message, "scripted": true}
	if script != nil {
		body["script"] = script
	}
	code, data, err := h.request(http.MethodPost, "/api/studio/bots", body)
	if err != nil {
		return nil, err
	}
	if code != http.StatusCreated {
		return nil, fmt.Errorf("create bot: HTTP %d %s", code, data)
	}
	var out struct {
		Bot botView `json:"bot"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	h.created[out.Bot.ID] = true
	return &out.Bot, nil
}

func (h *harness) deleteBot(id string) {
	if code, _, _ := h.request(http.MethodDelete, "/api/studio/bots/"+id, nil); code == http.StatusNoContent {
		delete(h.created, id)
	}
}

func (h *harness) getBot(id string) (*botView, error) {
	code, data, err := h.request(http.MethodGet, "/api/studio/bots/"+id, nil)
	if err != nil || code != http.StatusOK {
		return nil, fmt.Errorf("get bot: HTTP %d %s %v", code, data, err)
	}
	var b botView
	return &b, json.Unmarshal(data, &b)
}

func (h *harness) team(id string) (*teamView, error) {
	code, data, err := h.request(http.MethodGet, "/api/studio/bots/"+id+"/team", nil)
	if err != nil || code != http.StatusOK {
		return nil, fmt.Errorf("team: HTTP %d %s %v", code, data, err)
	}
	var v teamView
	return &v, json.Unmarshal(data, &v)
}

func (h *harness) waitTeam(id string, timeout time.Duration, cond func(*teamView) bool) (*teamView, error) {
	var last *teamView
	err := waitFor(timeout, func() (bool, error) {
		v, err := h.team(id)
		if err != nil || v.Run == nil {
			return false, err
		}
		last = v
		if (v.Run.Status == "failed" || v.Run.Status == "cancelled") && !cond(v) {
			return false, fmt.Errorf("run %s: %s", v.Run.Status, v.Run.Error)
		}
		return cond(v), fmt.Errorf("status %s", v.Run.Status)
	})
	return last, err
}

func (h *harness) waitBotRunning(id string, timeout time.Duration) error {
	return waitFor(timeout, func() (bool, error) {
		b, err := h.getBot(id)
		if err != nil || b.Session == nil {
			return false, err
		}
		if b.Session.Status == "error" {
			return false, fmt.Errorf("session error: %s", b.Session.Error)
		}
		return b.Session.Status == "running", fmt.Errorf("status %s", b.Session.Status)
	})
}

func (h *harness) input(id, text string) error {
	code, data, err := h.request(http.MethodPost, "/api/studio/bots/"+id+"/team/_input", map[string]string{"text": text})
	if err != nil || code != http.StatusOK {
		return fmt.Errorf("input: HTTP %d %s %v", code, data, err)
	}
	return nil
}

func (h *harness) decide(id, proposal, decision string) error {
	code, data, err := h.request(http.MethodPost, "/api/studio/bots/"+id+"/team/_proposal", map[string]string{"proposal": proposal, "decision": decision})
	if err != nil || code != http.StatusOK {
		return fmt.Errorf("proposal: HTTP %d %s %v", code, data, err)
	}
	return nil
}

func (h *harness) messages(sid string) (string, error) {
	code, data, err := h.request(http.MethodGet, "/api/studio/sessions/"+sid+"?app=astonish_bot", nil)
	if err != nil || code != http.StatusOK {
		return "", fmt.Errorf("history %s: HTTP %d %s %v", sid, code, data, err)
	}
	var hist struct {
		Messages []struct {
			Type    string `json:"type"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(data, &hist); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, m := range hist.Messages {
		b.WriteString(m.Type + ": " + m.Content + "\n")
	}
	return b.String(), nil
}

// requestRestart asks the runner's watcher to kill -9 and restart the daemon.
func (h *harness) requestRestart(mode string, timeout time.Duration) error {
	dir := os.Getenv("ASTONISH_CC_RESTART_DIR")
	if dir == "" {
		return fmt.Errorf("ASTONISH_CC_RESTART_DIR not set (run through run.sh)")
	}
	done := filepath.Join(dir, "restart.done")
	_ = os.Remove(done)
	if err := os.WriteFile(filepath.Join(dir, "restart.req"), []byte(mode), 0o600); err != nil {
		return err
	}
	var result string
	if err := waitFor(timeout, func() (bool, error) {
		data, err := os.ReadFile(done) // #nosec G304 -- harness-owned dir
		if err != nil {
			return false, fmt.Errorf("daemon not restarted yet")
		}
		result = strings.TrimSpace(string(data))
		return true, nil
	}); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("restart %s: %s", mode, result)
	}
	return nil
}

func randToken() string { return fmt.Sprintf("%06x", rand.Uint32()&0xffffff) }

func main() {
	base := flag.String("base", "http://localhost:9494", "daemon base URL")
	which := flag.String("stages", "all", "comma-separated stage names or 'all'")
	flag.Parse()
	jar, _ := cookiejar.New(nil)
	h := &harness{base: strings.TrimRight(*base, "/"), client: &http.Client{Jar: jar, Timeout: 120 * time.Second}, created: map[string]bool{},
		email: os.Getenv("ASTONISH_CC_LOGIN_EMAIL"), password: os.Getenv("ASTONISH_CC_LOGIN_PASSWORD")}
	if h.email != "" {
		if err := h.ensureLogin(); err != nil {
			fmt.Printf("FAIL login: %v\n", err)
			os.Exit(1)
		}
	}
	want := map[string]bool{}
	for _, s := range strings.Split(*which, ",") {
		if s = strings.TrimSpace(s); s != "" {
			want[s] = true
		}
	}
	ran, failed := 0, 0
	for _, st := range stages {
		if !want["all"] && !want[st.name] {
			continue
		}
		ran++
		h.stage = st.name
		fmt.Printf("=== stage %s\n", st.name)
		if err := st.run(h); err != nil {
			fmt.Printf("FAIL %v\n", err)
			failed++
		}
	}
	for id := range h.created {
		h.deleteBot(id)
	}
	if ran == 0 {
		fmt.Printf("FAIL no stage matched %q\n", *which)
		os.Exit(1)
	}
	if failed > 0 {
		fmt.Printf("RESULT: %d stage(s) failed\n", failed)
		os.Exit(1)
	}
	fmt.Println("RESULT: all stages passed")
}

// files lists one folder of a Bot's workspace (entry names; folders end in /).
func (h *harness) files(id, path string) ([]string, error) {
	code, data, err := h.request(http.MethodGet, "/api/studio/bots/"+id+"/files?path="+url.QueryEscape(path), nil)
	if err != nil || code != http.StatusOK {
		return nil, fmt.Errorf("files %s: HTTP %d %s %v", path, code, data, err)
	}
	var out struct {
		Entries []struct {
			Name  string `json:"name"`
			IsDir bool   `json:"isDir"`
			Dir   bool   `json:"dir"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(out.Entries))
	for _, e := range out.Entries {
		n := e.Name
		if e.IsDir || e.Dir {
			n += "/"
		}
		names = append(names, n)
	}
	return names, nil
}

// deleteWork deletes one work of a Bot.
func (h *harness) deleteWork(id, work string) (int, []byte, error) {
	return h.request(http.MethodDelete, "/api/studio/bots/"+id+"/works/"+url.PathEscape(work), nil)
}

// current is the role's conversation for its current work: Bot tasks always
// have a work (the single session only for runs before works).
func (r teamRoleRef) current() string {
	if sid := r.Sessions[r.Work]; sid != "" {
		return sid
	}
	return r.SessionID
}
