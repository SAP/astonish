//go:build pty

package astonish

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/config"
	persistentsession "github.com/SAP/astonish/pkg/session"
	adksession "google.golang.org/adk/session"
)

// A real Code CLI in a PTY: /model changes only the open session. The
// configured default stays, a new session starts on the default, and the
// session reopens on the model picked for it.
func TestCodeModelPinPTY(t *testing.T) {
	home := t.TempDir()
	work := filepath.Join(home, "project")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" || r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"pty-model"},{"id":"pty-picked"}]}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	cfg := &config.AppConfig{General: config.GeneralConfig{DefaultProvider: "fixture", DefaultModel: "pty-model"}, Providers: map[string]config.ProviderConfig{"fixture": {"type": "openai_compat", "base_url": server.URL, "api_key": "fixture"}}}
	if err := config.SaveAppConfigTo(home, cfg); err != nil {
		t.Fatal(err)
	}
	base, err := config.SessionsDirFromBase(home, &cfg.Sessions)
	if err != nil {
		t.Fatal(err)
	}
	store, err := persistentsession.NewFileStore(filepath.Join(base, "code"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(work))
	created, err := store.Create(context.Background(), &adksession.CreateRequest{AppName: "astonish_code", UserID: fmt.Sprintf("local_user_%x", sum[:8])})
	if err != nil {
		t.Fatal(err)
	}
	sid := created.Session.ID()
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "npx"), []byte("#!/bin/sh\nexit 127\n"), 0700); err != nil {
		t.Fatal(err)
	}
	start := func(resume string) *handoffPTY {
		t.Helper()
		args := []string{"-test.run=^TestBotCLIProcess$", "--", "code", "--dir", work}
		if resume != "" {
			args = append(args, "--resume", resume)
		}
		cmd := exec.Command(os.Args[0], args...)
		cmd.Dir = work
		cmd.Env = append(os.Environ(), "ASTONISH_BOT_CLI_CHILD=1", "TERM=xterm-256color", "NO_COLOR=1", "HOME="+home, "XDG_CONFIG_HOME="+home, "SUDO_USER=", "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		return newHandoffPTYSize(t, cmd, 160, 32)
	}
	defaultModel := func() string {
		t.Helper()
		got, err := config.LoadAppConfigFromBase(home)
		if err != nil {
			t.Fatal(err)
		}
		return got.General.DefaultProvider + "/" + got.General.DefaultModel
	}

	term := start(sid)
	term.wait("pty-model", "Enter send")
	term.send("/model")
	term.wait("/model")
	term.send("\r")
	term.wait("fixture", "(current)")
	term.send("\r")
	term.wait("pty-picked")
	term.send("\x1b[B")
	term.wait("› pty-picked")
	term.send("\r")
	term.wait("for this session (Normal)")
	if got := defaultModel(); got != "fixture/pty-model" {
		t.Fatalf("default changed by a session pick: %s", got)
	}
	pins, err := store.SessionModelPins(sid)
	if err != nil || pins["normal"].Model != "pty-picked" {
		reopened, _ := persistentsession.NewFileStore(filepath.Join(base, "code"))
		pins, _ = reopened.SessionModelPins(sid)
		if pins["normal"].Model != "pty-picked" {
			t.Fatalf("session pin not stored: %v %v", pins, err)
		}
	}
	term.close()

	// A new session starts on the configured default.
	fresh := start("")
	frame := fresh.wait("pty-model", "Enter send")
	if strings.Contains(frame, "pty-picked") {
		t.Fatalf("new session inherited another session's model:\n%s", frame)
	}
	fresh.close()

	// The session reopens on its own model.
	again := start(sid)
	again.wait("pty-picked", "Enter send")
	again.close()
	if got := defaultModel(); got != "fixture/pty-model" {
		t.Fatalf("default changed: %s", got)
	}
}
