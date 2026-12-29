package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type authStatus struct {
	Status   string `json:"status"`
	Error    string `json:"error"`
	Provider string `json:"provider"`
}

func (e *settingsEngine) startAuth(t *testing.T, body string) (int, map[string]any) {
	t.Helper()
	code, out := e.call(t, "POST", pathProviderAuth, body)
	var m map[string]any
	_ = json.Unmarshal([]byte(out), &m)
	return code, m
}

func (e *settingsEngine) waitAuth(t *testing.T, id string, want string) authStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		code, out := e.call(t, "GET", pathProviderAuth+"/"+id, "")
		var st authStatus
		_ = json.Unmarshal([]byte(out), &st)
		if code == 200 && st.Status == want {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("auth %s = %d %s, want %s", id, code, out, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAuthFlowDone(t *testing.T) {
	f := newFakeSettings()
	e := startSettingsEngine(t, f)
	code, m := e.startAuth(t, `{"kind":"copilot","name":"gh"}`)
	if code != 201 || m["userCode"] != "WXYZ-0001" || m["opened"] != true {
		t.Fatalf("start = %d %v", code, m)
	}
	e.mu.Lock()
	opened := strings.Join(*e.opened, "|")
	e.mu.Unlock()
	if !strings.Contains(opened, "https://github.com/login/device") {
		t.Fatalf("browser not opened: %q", opened)
	}
	st := e.waitAuth(t, m["flowId"].(string), "done")
	if st.Provider != "gh" {
		t.Fatalf("status = %+v", st)
	}
	f.mu.Lock()
	p, ok := f.providers["gh"]
	f.mu.Unlock()
	if !ok || p.Type != "copilot_oauth" || !p.SecretsSet["github_token"] {
		t.Fatalf("provider = %+v", p)
	}
	// A second sign-in for the same name is refused.
	if code, _ := e.startAuth(t, `{"kind":"copilot","name":"gh"}`); code != 409 {
		t.Fatalf("duplicate = %d", code)
	}
}

func TestAuthFlowFailedExpiredCancelled(t *testing.T) {
	f := newFakeSettings()
	release := make(chan error, 1)
	f.wait = func(ctx context.Context) (map[string]string, error) {
		select {
		case err := <-release:
			return nil, err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	e := startSettingsEngine(t, f)

	_, m := e.startAuth(t, `{"kind":"xai","name":"a"}`)
	e.waitAuth(t, m["flowId"].(string), "pending")
	release <- errors.New("access_denied: the user said no")
	st := e.waitAuth(t, m["flowId"].(string), "failed")
	if !strings.Contains(st.Error, "access_denied") {
		t.Fatalf("failed = %+v", st)
	}

	_, m = e.startAuth(t, `{"kind":"xai","name":"b"}`)
	release <- errors.New("expired_token")
	e.waitAuth(t, m["flowId"].(string), "expired")

	_, m = e.startAuth(t, `{"kind":"xai","name":"c"}`)
	if code, _ := e.call(t, "DELETE", pathProviderAuth+"/"+m["flowId"].(string), ""); code != 204 {
		t.Fatalf("cancel = %d", code)
	}
	e.waitAuth(t, m["flowId"].(string), "cancelled")
	f.mu.Lock()
	n := len(f.providers)
	f.mu.Unlock()
	if n != 0 {
		t.Fatalf("providers saved: %d", n)
	}
	if code, _ := e.call(t, "GET", pathProviderAuth+"/nope", ""); code != 404 {
		t.Fatalf("unknown = %d", code)
	}
	if code, _ := e.call(t, "DELETE", pathProviderAuth+"/nope", ""); code != 404 {
		t.Fatalf("cancel unknown = %d", code)
	}
}

func TestAuthFlowExpiresByDeadline(t *testing.T) {
	f := newFakeSettings()
	f.start = func(DeviceAuthKind) (DevicePending, error) {
		return DevicePending{UserCode: "X", VerificationURL: "https://x.ai/device", ExpiresIn: 1}, nil
	}
	f.wait = func(ctx context.Context) (map[string]string, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	e := startSettingsEngine(t, f)
	_, m := e.startAuth(t, `{"kind":"xai","name":"slow"}`)
	e.waitAuth(t, m["flowId"].(string), "expired")
}

func TestAuthFlowRejectsBadInput(t *testing.T) {
	f := newFakeSettings()
	f.start = func(DeviceAuthKind) (DevicePending, error) {
		return DevicePending{UserCode: "X", VerificationURL: "http://evil.example/device"}, nil
	}
	e := startSettingsEngine(t, f)
	if code, _ := e.startAuth(t, `{"kind":"copilot","name":"x"}`); code != 502 {
		t.Fatalf("non-https = %d", code)
	}
	e.mu.Lock()
	n := len(*e.opened)
	e.mu.Unlock()
	if n != 0 {
		t.Fatal("opened a non-https URL")
	}
	if code, _ := e.startAuth(t, `{"kind":"other","name":"x"}`); code != 400 {
		t.Fatalf("bad kind = %d", code)
	}
	if code, _ := e.startAuth(t, `{"kind":"copilot","name":""}`); code != 400 {
		t.Fatalf("bad name = %d", code)
	}
	f.providers["taken"] = ProviderEntry{Name: "taken"}
	if code, _ := e.startAuth(t, `{"kind":"copilot","name":"taken"}`); code != 409 {
		t.Fatalf("taken = %d", code)
	}
}
