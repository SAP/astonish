package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// App names of the session namespaces the harness reads.
const (
	appChat = "astonish"
	appBot  = "astonish_bot"
)

var errNonLoopback = errors.New("modeleval only targets a local daemon (localhost, 127.0.0.1 or ::1)")

// Client talks to a local Astonish daemon.
type Client struct {
	Base  string
	HTTP  *http.Client
	token string
}

// NewClient returns a client for a loopback base URL. Auth: ASTONISH_TOKEN
// (bearer), else ASTONISH_EVAL_EMAIL/ASTONISH_EVAL_PASSWORD (cookie login),
// else none (a no-auth local daemon).
func NewClient(base string) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid base URL %q", base)
	}
	if !isLoopbackHost(u.Hostname()) {
		return nil, errNonLoopback
	}
	jar, _ := cookiejar.New(nil)
	c := &Client{Base: u.String(), HTTP: &http.Client{Jar: jar}, token: os.Getenv("ASTONISH_TOKEN")}
	if c.token == "" {
		if email, pw := os.Getenv("ASTONISH_EVAL_EMAIL"), os.Getenv("ASTONISH_EVAL_PASSWORD"); email != "" {
			if err := c.login(email, pw); err != nil {
				return nil, err
			}
		}
	}
	return c, nil
}

func isLoopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func (c *Client) login(email, pw string) error {
	code, err := c.JSON(http.MethodPost, "/api/auth/login", map[string]string{"email": email, "password": pw}, nil)
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	if code != http.StatusOK {
		return fmt.Errorf("login: HTTP %d", code)
	}
	return nil
}

func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return req, nil
}

// HTTPError is a non-2xx response.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Status, clip(e.Body, 300)) }

// JSON sends a JSON request and decodes a JSON response into out (when not
// nil). It returns the status; non-2xx responses also return an *HTTPError.
func (c *Client) JSON(method, path string, body, out any) (int, error) {
	return c.JSONCtx(context.Background(), method, path, body, out)
}

// JSONCtx is JSON with a context.
func (c *Client) JSONCtx(ctx context.Context, method, path string, body, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := c.newRequest(ctx, method, path, rd)
	if err != nil {
		return 0, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode, &HTTPError{Status: resp.StatusCode, Body: string(data)}
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, fmt.Errorf("decode %s %s: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

// --- chat (SSE) --------------------------------------------------------------

// ChatRequest is the subset of POST /api/studio/chat the harness sends.
type ChatRequest struct {
	SessionID     string `json:"sessionId,omitempty"`
	AppName       string `json:"appName,omitempty"`
	Message       string `json:"message"`
	SystemContext string `json:"systemContext,omitempty"`
	Provider      string `json:"provider,omitempty"`
	Model         string `json:"model,omitempty"`
	AutoApprove   bool   `json:"autoApprove"`
}

// Event is one SSE event.
type Event struct {
	Type string         `json:"type"`
	Data map[string]any `json:"data,omitempty"`
	At   time.Time      `json:"at"`
}

// ChatResult is one chat turn's stream.
type ChatResult struct {
	SessionID string
	Events    []Event
	Blocked   bool
	Done      bool
	Err       string
}

// blockingEvents end a turn waiting for the user.
var blockingEvents = map[string]bool{"approval": true, "chat_question": true, "network_denial_hint": true}

// Chat sends one turn and reads its SSE stream until `done`, EOF or ctx end.
// A context deadline is returned as ctx.Err() together with the partial result.
func (c *Client) Chat(ctx context.Context, req ChatRequest, onEvent func(Event)) (ChatResult, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return ChatResult{}, err
	}
	hreq, err := c.newRequest(ctx, http.MethodPost, "/api/studio/chat", bytes.NewReader(raw))
	if err != nil {
		return ChatResult{}, err
	}
	hreq.Header.Set("Accept", "text/event-stream")
	resp, err := c.HTTP.Do(hreq)
	if err != nil {
		if ctx.Err() != nil {
			return ChatResult{SessionID: req.SessionID}, ctx.Err()
		}
		return ChatResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return ChatResult{}, &HTTPError{Status: resp.StatusCode, Body: string(data)}
	}
	res := ChatResult{SessionID: req.SessionID}
	err = parseSSE(resp.Body, func(ev Event) bool {
		res.Events = append(res.Events, ev)
		switch ev.Type {
		case "session":
			if id, _ := ev.Data["sessionId"].(string); id != "" {
				res.SessionID = id
			}
		case "error":
			if msg, _ := ev.Data["error"].(string); msg != "" && res.Err == "" {
				res.Err = msg
			}
		case "done":
			res.Done = true
		}
		if blockingEvents[ev.Type] {
			res.Blocked = true
		}
		if onEvent != nil {
			onEvent(ev)
		}
		return ev.Type != "done"
	})
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return res, err
	}
	return res, nil
}

// parseSSE reads SSE blocks and calls fn for each event with a JSON object
// payload; fn returns false to stop.
func parseSSE(r io.Reader, fn func(Event) bool) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	eventType := "message"
	var data []string
	flush := func() bool {
		defer func() { eventType, data = "message", nil }()
		if len(data) == 0 {
			return true
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(strings.Join(data, "\n")), &obj); err != nil {
			return true
		}
		return fn(Event{Type: eventType, Data: obj, At: time.Now()})
	}
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" {
			if !flush() {
				return nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			eventType = strings.TrimSpace(value)
		case "data":
			data = append(data, value)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	flush()
	return nil
}

// --- sessions -----------------------------------------------------------------

// Usage is cumulative session usage.
type Usage struct {
	InputTokens  int `json:"inputTokens"`
	OutputTokens int `json:"outputTokens"`
	TotalTokens  int `json:"totalTokens"`
}

// Message is one StudioMessage of the session detail.
type Message struct {
	Type       string `json:"type"`
	Content    string `json:"content,omitempty"`
	ToolName   string `json:"toolName,omitempty"`
	ToolID     string `json:"toolId,omitempty"`
	ToolArgs   any    `json:"toolArgs,omitempty"`
	ToolResult any    `json:"toolResult,omitempty"`
	// Tasks and Events describe a delegate_tasks batch (type
	// "subtask_execution"); sub-agent tool activity is not listed as tool_call.
	Tasks  []SubTask      `json:"tasks,omitempty"`
	Events []SubTaskEvent `json:"events,omitempty"`
}

// SubTask is one delegated task.
type SubTask struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// SubTaskEvent is a delegation lifecycle event.
type SubTaskEvent struct {
	Type     string `json:"type"`
	TaskName string `json:"task_name,omitempty"`
	Text     string `json:"text,omitempty"`
	Error    string `json:"error,omitempty"`
}

// Artifact is a file produced in the session.
type Artifact struct {
	Path     string `json:"path"`
	FileName string `json:"fileName,omitempty"`
	FileType string `json:"fileType,omitempty"`
	ToolName string `json:"toolName,omitempty"`
}

// Detail is GET /api/studio/sessions/{id}.
type Detail struct {
	ID         string     `json:"id"`
	Messages   []Message  `json:"messages"`
	Artifacts  []Artifact `json:"artifacts,omitempty"`
	TotalUsage *Usage     `json:"totalUsage,omitempty"`
}

// FinalText is the last agent message.
func (d *Detail) FinalText() string {
	if d == nil {
		return ""
	}
	for i := len(d.Messages) - 1; i >= 0; i-- {
		m := d.Messages[i]
		if (m.Type == "agent" || m.Type == "model") && strings.TrimSpace(m.Content) != "" {
			return m.Content
		}
	}
	return ""
}

func (c *Client) SessionDetail(ctx context.Context, id, app string) (*Detail, error) {
	var d Detail
	_, err := c.JSONCtx(ctx, http.MethodGet, "/api/studio/sessions/"+url.PathEscape(id)+"?app="+url.QueryEscape(app), nil, &d)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (c *Client) DeleteSession(ctx context.Context, id, app string) error {
	_, err := c.JSONCtx(ctx, http.MethodDelete, "/api/studio/sessions/"+url.PathEscape(id)+"?app="+url.QueryEscape(app), nil, nil)
	return err
}

// ModelStatusInfo is GET /api/studio/sessions/{id}/model-status.
type ModelStatusInfo struct {
	PinnedProvider    string `json:"pinnedProvider"`
	PinnedModel       string `json:"pinnedModel"`
	EffectiveProvider string `json:"effectiveProvider"`
	EffectiveModel    string `json:"effectiveModel"`
}

func (c *Client) ModelStatus(ctx context.Context, id string) (ModelStatusInfo, error) {
	var s ModelStatusInfo
	_, err := c.JSONCtx(ctx, http.MethodGet, "/api/studio/sessions/"+url.PathEscape(id)+"/model-status", nil, &s)
	return s, err
}

// DefaultModel is the user's personal default model.
type DefaultModel struct {
	Provider string `json:"defaultProvider"`
	Model    string `json:"defaultModel"`
}

// DaemonVersion returns the daemon's version ("dev" for development builds),
// or "" when it cannot be read.
func (c *Client) DaemonVersion(ctx context.Context) string {
	var v struct {
		Version string `json:"version"`
	}
	if _, err := c.JSONCtx(ctx, http.MethodGet, "/api/version", nil, &v); err != nil {
		return ""
	}
	return v.Version
}

func (c *Client) GetDefaultModel(ctx context.Context) (DefaultModel, error) {
	var d DefaultModel
	_, err := c.JSONCtx(ctx, http.MethodGet, "/api/user-settings/default-model", nil, &d)
	return d, err
}

func (c *Client) SetDefaultModel(ctx context.Context, provider, model string) error {
	_, err := c.JSONCtx(ctx, http.MethodPatch, "/api/user-settings/default-model", DefaultModel{Provider: provider, Model: model}, nil)
	return err
}

// --- session files -------------------------------------------------------------

func filesPath(id, action, p string) string {
	s := "/api/studio/sessions/" + url.PathEscape(id) + "/files"
	if action != "" {
		s += "/" + action
	}
	return s + "?path=" + url.QueryEscape(p)
}

// UploadFile creates a file in the session's shared /workspace.
func (c *Client) UploadFile(ctx context.Context, id, p string, data []byte) error {
	req, err := c.newRequest(ctx, http.MethodPost, filesPath(id, "upload", p), bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.ContentLength = int64(len(data))
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return &HTTPError{Status: resp.StatusCode, Body: string(body)}
	}
	return nil
}

// FileEntry is one listed workspace entry.
type FileEntry struct {
	Path  string
	IsDir bool
}

// ListFiles lists a workspace directory. The response shape is decoded
// leniently: a JSON array, or an object with entries/files/items.
func (c *Client) ListFiles(ctx context.Context, id, dir string) ([]FileEntry, error) {
	var raw any
	if _, err := c.JSONCtx(ctx, http.MethodGet, filesPath(id, "", dir), nil, &raw); err != nil {
		return nil, err
	}
	return parseFileEntries(raw, dir), nil
}

func parseFileEntries(raw any, dir string) []FileEntry {
	var items []any
	switch v := raw.(type) {
	case []any:
		items = v
	case map[string]any:
		for _, k := range []string{"entries", "files", "items", "children"} {
			if arr, ok := v[k].([]any); ok {
				items = arr
				break
			}
		}
	}
	var out []FileEntry
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		p, _ := m["path"].(string)
		if p == "" {
			name, _ := m["name"].(string)
			if name == "" {
				continue
			}
			p = strings.TrimRight(dir, "/") + "/" + name
		}
		isDir, _ := m["isDir"].(bool)
		if !isDir {
			isDir, _ = m["dir"].(bool)
		}
		if t, _ := m["type"].(string); t == "dir" || t == "directory" {
			isDir = true
		}
		if k, _ := m["kind"].(string); k == "dir" || k == "directory" {
			isDir = true
		}
		out = append(out, FileEntry{Path: p, IsDir: isDir})
	}
	return out
}

// DownloadFile returns a workspace file's bytes.
func (c *Client) DownloadFile(ctx context.Context, id, p string) ([]byte, error) {
	req, err := c.newRequest(ctx, http.MethodGet, filesPath(id, "download", p), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode/100 != 2 {
		return nil, &HTTPError{Status: resp.StatusCode, Body: string(data)}
	}
	return data, nil
}

// --- bots ------------------------------------------------------------------------

// BotRole is one role entry of a team run.
type BotRole struct {
	SessionID string     `json:"sessionId,omitempty"`
	Sessions  SessionSet `json:"sessions,omitempty"`
	Status    string     `json:"status,omitempty"`
}

// BotRun is the run part of GET /api/studio/bots/{id}/team.
type BotRun struct {
	Status       string             `json:"status"`
	WaitingUser  bool               `json:"waitingUser,omitempty"`
	PendingGates json.RawMessage    `json:"pendingGates,omitempty"`
	Error        string             `json:"error,omitempty"`
	Roles        map[string]BotRole `json:"roles,omitempty"`
	Dossier      *struct {
		Summary string `json:"summary,omitempty"`
	} `json:"dossier,omitempty"`
}

// PendingGateCount handles pendingGates as a number or a list.
func (r *BotRun) PendingGateCount() int {
	if r == nil || len(r.PendingGates) == 0 {
		return 0
	}
	var n int
	if json.Unmarshal(r.PendingGates, &n) == nil {
		return n
	}
	var arr []any
	if json.Unmarshal(r.PendingGates, &arr) == nil {
		return len(arr)
	}
	return 0
}

// BotTeamView is GET /api/studio/bots/{id}/team.
type BotTeamView struct {
	Run       *BotRun       `json:"run"`
	Proposals []BotProposal `json:"proposals,omitempty"`
}

// BotProposal is a pending or decided role proposal.
type BotProposal struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Role   struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"role"`
}

// BotRoutine is one Bot routine.
type BotRoutine struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Cron     string `json:"cron,omitempty"`
	WhenText string `json:"whenText,omitempty"`
	Paused   bool   `json:"paused,omitempty"`
}

// ApproveProposal approves a Bot role proposal.
func (c *Client) ApproveProposal(ctx context.Context, botID, pid string) error {
	_, err := c.JSONCtx(ctx, http.MethodPost, "/api/studio/bots/"+url.PathEscape(botID)+"/team/proposals/"+url.PathEscape(pid)+"/approve", map[string]any{}, nil)
	return err
}

// BotRoutines lists a Bot's routines (object with routines/items, or array).
func (c *Client) BotRoutines(ctx context.Context, botID string) ([]BotRoutine, error) {
	var raw json.RawMessage
	if _, err := c.JSONCtx(ctx, http.MethodGet, "/api/studio/bots/"+url.PathEscape(botID)+"/routines", nil, &raw); err != nil {
		return nil, err
	}
	var arr []BotRoutine
	if json.Unmarshal(raw, &arr) == nil {
		return arr, nil
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) == nil {
		for _, k := range []string{"routines", "items"} {
			if v, ok := obj[k]; ok && json.Unmarshal(v, &arr) == nil {
				return arr, nil
			}
		}
	}
	return nil, nil
}

// BotReply answers a waiting Bot in its main session.
func (c *Client) BotReply(ctx context.Context, sessionID, text string) (ChatResult, error) {
	return c.Chat(ctx, ChatRequest{SessionID: sessionID, AppName: appBot, Message: text, AutoApprove: true}, nil)
}

// CreatedBot is POST /api/studio/bots.
type CreatedBot struct {
	Bot struct {
		ID        string `json:"id"`
		SessionID string `json:"sessionId"`
	} `json:"bot"`
	Session string `json:"session"`
}

func (c *Client) CreateBot(ctx context.Context, name, message string) (CreatedBot, error) {
	var out CreatedBot
	_, err := c.JSONCtx(ctx, http.MethodPost, "/api/studio/bots", map[string]string{"name": name, "message": message}, &out)
	if err == nil && out.Session == "" {
		out.Session = out.Bot.SessionID
	}
	return out, err
}

func (c *Client) BotTeam(ctx context.Context, id string) (BotTeamView, error) {
	var v BotTeamView
	_, err := c.JSONCtx(ctx, http.MethodGet, "/api/studio/bots/"+url.PathEscape(id)+"/team", nil, &v)
	return v, err
}

func (c *Client) DeleteBot(ctx context.Context, id string) error {
	_, err := c.JSONCtx(ctx, http.MethodDelete, "/api/studio/bots/"+url.PathEscape(id), nil, nil)
	return err
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// --- traces & live streams -----------------------------------------------------

// TraceEvent is one entry of GET /api/studio/sessions/{id}/trace.
type TraceEvent struct {
	Type       string         `json:"type"`
	Timestamp  string         `json:"timestamp"`
	Author     string         `json:"author,omitempty"`
	Session    string         `json:"session,omitempty"`
	Text       string         `json:"text,omitempty"`
	ToolName   string         `json:"tool_name,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	Args       map[string]any `json:"args,omitempty"`
	Result     any            `json:"result,omitempty"`
	DurationMs int64          `json:"duration_ms,omitempty"`
	Success    *bool          `json:"success,omitempty"`
	Error      string         `json:"error,omitempty"`
}

// Trace returns the full (recursive, untruncated) trace of a session.
func (c *Client) Trace(ctx context.Context, id string) ([]TraceEvent, error) {
	var out struct {
		Events []TraceEvent `json:"events"`
	}
	_, err := c.JSONCtx(ctx, http.MethodGet, "/api/studio/sessions/"+url.PathEscape(id)+"/trace?recursive=true&verbose=true", nil, &out)
	return out.Events, err
}

// SessionRunning reports whether a session has a live turn.
func (c *Client) SessionRunning(ctx context.Context, id string) (bool, error) {
	var out struct {
		Running bool `json:"running"`
	}
	_, err := c.JSONCtx(ctx, http.MethodGet, "/api/studio/sessions/"+url.PathEscape(id)+"/status", nil, &out)
	return out.Running, err
}

// StreamEvents attaches to a running session's SSE stream until it ends or
// ctx is done. A 404 (nothing running) returns nil.
func (c *Client) StreamEvents(ctx context.Context, id string, on func(Event)) error {
	req, err := c.newRequest(ctx, http.MethodGet, "/api/studio/sessions/"+url.PathEscape(id)+"/stream", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode/100 != 2 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return &HTTPError{Status: resp.StatusCode, Body: string(data)}
	}
	err = parseSSE(resp.Body, func(ev Event) bool {
		if on != nil {
			on(ev)
		}
		return ev.Type != "done"
	})
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// --- Code Cloud (factory) --------------------------------------------------------

// CodeSession is a Code Cloud session.
type CodeSession struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

// decodeCodeSession accepts {id,...} or {session:{id,...}}.
func decodeCodeSession(raw json.RawMessage) CodeSession {
	var s CodeSession
	_ = json.Unmarshal(raw, &s)
	if s.ID == "" {
		var w struct {
			Session CodeSession `json:"session"`
		}
		if json.Unmarshal(raw, &w) == nil {
			s = w.Session
		}
	}
	return s
}

func (c *Client) CreateCodeSession(ctx context.Context, title string) (CodeSession, error) {
	var raw json.RawMessage
	if _, err := c.JSONCtx(ctx, http.MethodPost, "/api/code/sessions", map[string]string{"title": title}, &raw); err != nil {
		return CodeSession{}, err
	}
	s := decodeCodeSession(raw)
	if s.ID == "" {
		return s, fmt.Errorf("create code session: no id in %s", clip(string(raw), 200))
	}
	return s, nil
}

func (c *Client) GetCodeSession(ctx context.Context, id string) (CodeSession, error) {
	var raw json.RawMessage
	if _, err := c.JSONCtx(ctx, http.MethodGet, "/api/code/sessions/"+url.PathEscape(id), nil, &raw); err != nil {
		return CodeSession{}, err
	}
	return decodeCodeSession(raw), nil
}

func (c *Client) DeleteCodeSession(ctx context.Context, id string) error {
	_, err := c.JSONCtx(ctx, http.MethodDelete, "/api/code/sessions/"+url.PathEscape(id), nil, nil)
	return err
}

// StartProcess starts a real factory run in a code session.
func (c *Client) StartProcess(ctx context.Context, id, request, packID string) error {
	_, err := c.JSONCtx(ctx, http.MethodPost, "/api/code/sessions/"+url.PathEscape(id)+"/process", map[string]string{"request": request, "packId": packID}, nil)
	return err
}

// ProcessUsage is token usage of a run or role.
type ProcessUsage struct {
	InputTokens  int64   `json:"inputTokens"`
	OutputTokens int64   `json:"outputTokens"`
	Seconds      float64 `json:"seconds,omitempty"`
}

// ProcessGate is one gate of a run.
type ProcessGate struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// ProcessRole is one role of a run.
type ProcessRole struct {
	SessionID string       `json:"sessionId,omitempty"`
	Sessions  SessionSet   `json:"sessions,omitempty"`
	Status    string       `json:"status,omitempty"`
	Turns     int          `json:"turns,omitempty"`
	Usage     ProcessUsage `json:"usage"`
}

// SessionSet decodes a role's sessions given as a list or a work → id map.
type SessionSet []string

// UnmarshalJSON accepts ["a","b"] or {"work":"a"}.
func (s *SessionSet) UnmarshalJSON(b []byte) error {
	var arr []string
	if json.Unmarshal(b, &arr) == nil {
		*s = arr
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		*s = nil
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(m))
	for _, k := range keys {
		out = append(out, m[k])
	}
	*s = out
	return nil
}

// ProcessHandoff is one handoff of a run.
type ProcessHandoff struct {
	ID         string          `json:"id"`
	Role       string          `json:"role"`
	Status     string          `json:"status"`
	StartedAt  *time.Time      `json:"startedAt,omitempty"`
	EndedAt    *time.Time      `json:"endedAt,omitempty"`
	Attempt    int             `json:"attempt,omitempty"`
	Recoveries int             `json:"recoveries,omitempty"`
	Report     json.RawMessage `json:"report,omitempty"`
	Error      string          `json:"error,omitempty"`
}

// ProcessRun is the run of GET /api/code/sessions/{id}/process.
type ProcessRun struct {
	ID           string                 `json:"id"`
	Status       string                 `json:"status"`
	FeatureDir   string                 `json:"featureDir,omitempty"`
	Error        string                 `json:"error,omitempty"`
	WaitingUser  bool                   `json:"waitingUser,omitempty"`
	Delivered    bool                   `json:"delivered,omitempty"`
	Standalone   bool                   `json:"standalone,omitempty"`
	PendingGates json.RawMessage        `json:"pendingGates,omitempty"`
	Gates        []ProcessGate          `json:"gates,omitempty"`
	Roles        map[string]ProcessRole `json:"roles,omitempty"`
	Handoffs     []ProcessHandoff       `json:"handoffs,omitempty"`
	Usage        ProcessUsage           `json:"usage"`
	Dossier      *struct {
		Summary string `json:"summary,omitempty"`
	} `json:"dossier,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
}

// PendingGateIDs returns pending gate ids (from gates[] or a pendingGates list).
func (r *ProcessRun) PendingGateIDs() []string {
	if r == nil {
		return nil
	}
	var ids []string
	seen := map[string]bool{}
	for _, g := range r.Gates {
		if g.ID != "" && gatePending(g.Status) && !seen[g.ID] {
			seen[g.ID] = true
			ids = append(ids, g.ID)
		}
	}
	var arr []json.RawMessage
	if len(r.PendingGates) > 0 && json.Unmarshal(r.PendingGates, &arr) == nil {
		for _, it := range arr {
			var g ProcessGate
			var s string
			if json.Unmarshal(it, &s) == nil && s != "" {
				g.ID = s
			} else {
				_ = json.Unmarshal(it, &g)
			}
			if g.ID != "" && !seen[g.ID] {
				seen[g.ID] = true
				ids = append(ids, g.ID)
			}
		}
	}
	return ids
}

// gatePending reports a gate still waiting for a decision.
func gatePending(status string) bool {
	switch strings.ToLower(status) {
	case "", "pending", "open", "raised", "waiting":
		return true
	}
	return false
}

// ProcessView is GET /api/code/sessions/{id}/process.
type ProcessView struct {
	Run *ProcessRun `json:"run"`
}

func (c *Client) GetProcess(ctx context.Context, id string) (ProcessView, error) {
	var raw json.RawMessage
	if _, err := c.JSONCtx(ctx, http.MethodGet, "/api/code/sessions/"+url.PathEscape(id)+"/process", nil, &raw); err != nil {
		return ProcessView{}, err
	}
	var v ProcessView
	if len(raw) == 0 {
		return v, nil
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("decode process: %w", err)
	}
	if v.Run == nil {
		// Some shapes return the run itself.
		var r ProcessRun
		if json.Unmarshal(raw, &r) == nil && r.Status != "" {
			v.Run = &r
		}
	}
	return v, nil
}

// DecideGate approves or rejects a gate.
func (c *Client) DecideGate(ctx context.Context, id, gid, decision string) error {
	_, err := c.JSONCtx(ctx, http.MethodPost, "/api/code/sessions/"+url.PathEscape(id)+"/process/gates/"+url.PathEscape(gid), map[string]string{"decision": decision}, nil)
	return err
}

// ProcessInput answers the Orchestrator.
func (c *Client) ProcessInput(ctx context.Context, id, text string) error {
	_, err := c.JSONCtx(ctx, http.MethodPost, "/api/code/sessions/"+url.PathEscape(id)+"/process/input", map[string]string{"text": text}, nil)
	return err
}

func codeFilesPath(id, action, p string) string {
	s := "/api/code/sessions/" + url.PathEscape(id) + "/files"
	if action != "" {
		s += "/" + action
	}
	return s + "?path=" + url.QueryEscape(p)
}

// CodeFiles lists a Code Cloud workspace directory.
func (c *Client) CodeFiles(ctx context.Context, id, dir string) ([]FileEntry, error) {
	var raw any
	if _, err := c.JSONCtx(ctx, http.MethodGet, codeFilesPath(id, "", dir), nil, &raw); err != nil {
		return nil, err
	}
	return parseFileEntries(raw, dir), nil
}

// CodeDownload returns a Code Cloud workspace file's bytes.
func (c *Client) CodeDownload(ctx context.Context, id, p string) ([]byte, error) {
	req, err := c.newRequest(ctx, http.MethodGet, codeFilesPath(id, "download", p), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode/100 != 2 {
		return nil, &HTTPError{Status: resp.StatusCode, Body: string(data)}
	}
	return data, nil
}
