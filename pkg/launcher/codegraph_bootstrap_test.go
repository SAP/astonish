package launcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/mock"
)

// TestEnsureCodegraph_IndexAlreadyExists verifies that when .codegraph/ already
// exists as a directory, EnsureCodegraph returns "" without running npx.
func TestEnsureCodegraph_IndexAlreadyExists(t *testing.T) {
	dir := t.TempDir()
	indexDir := filepath.Join(dir, ".codegraph")
	if err := os.Mkdir(indexDir, 0o755); err != nil {
		t.Fatalf("setup: %v", err)
	}

	var messages []string
	notice := EnsureCodegraph(context.Background(), dir, func(msg string) {
		messages = append(messages, msg)
	})
	if notice != "" {
		t.Errorf("expected empty notice when index exists, got: %q", notice)
	}
	if len(messages) != 0 {
		t.Errorf("expected no progress messages when index exists, got: %v", messages)
	}
}

// TestEnsureCodegraph_NpxFailsReturnsNotice verifies that when .codegraph/ does
// not exist and npx is unavailable (or fails), EnsureCodegraph returns a
// non-empty notice instructing the model to call gplan_gaps.
func TestEnsureCodegraph_NpxFailsReturnsNotice(t *testing.T) {
	dir := t.TempDir()

	// Clear PATH so npx cannot be found, guaranteeing exec failure.
	t.Setenv("PATH", "")

	var messages []string
	notice := EnsureCodegraph(context.Background(), dir, func(msg string) {
		messages = append(messages, msg)
	})
	if notice == "" {
		t.Error("expected a non-empty notice when npx fails, got empty string")
	}
	if !strings.Contains(notice, "gplan_gaps") {
		t.Errorf("notice should mention gplan_gaps, got: %q", notice)
	}
	// The "indexing" progress message should still be emitted before the failure.
	if len(messages) == 0 {
		t.Error("expected at least one progress message (indexing start) before failure")
	}
	if len(messages) > 0 && !strings.Contains(messages[0], "Indexing") {
		t.Errorf("first progress message should mention indexing, got: %q", messages[0])
	}
}

// TestEnsureCodegraph_EmptyWorkingDirDefaultsToDot verifies the "" → "."
// fallback does not panic.
func TestEnsureCodegraph_EmptyWorkingDirDefaultsToDot(t *testing.T) {
	_ = EnsureCodegraph(context.Background(), "", nil)
}

// TestEnsureCodegraph_NilCallbackDoesNotPanic verifies that passing nil for
// onProgress is safe.
func TestEnsureCodegraph_NilCallbackDoesNotPanic(t *testing.T) {
	dir := t.TempDir()
	indexDir := filepath.Join(dir, ".codegraph")
	if err := os.Mkdir(indexDir, 0o755); err != nil {
		t.Fatalf("setup: %v", err)
	}
	// Should not panic with nil callback.
	_ = EnsureCodegraph(context.Background(), dir, nil)
}

func newCodegraphMockSession(t *testing.T) *mock.MockBackend {
	t.Helper()
	m := mock.New()
	if _, err := m.CreateSession(context.Background(), sandbox.SessionSpec{SessionID: "cg", TemplateID: "base"}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return m
}

// TestEnsureCodegraphInSandbox_ExistingIndexSkipsInit verifies the in-container
// fast path: a finished index (database present, no build running) skips init.
func TestEnsureCodegraphInSandbox_ExistingIndexSkipsInit(t *testing.T) {
	m := newCodegraphMockSession(t)
	var commands []string
	m.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		commands = append(commands, strings.Join(spec.Command, " "))
		if spec.WorkDir != "" {
			t.Errorf("ExecSpec.WorkDir must stay empty, got %q", spec.WorkDir)
		}
		return &sandbox.ExecResult{ExitCode: 0}, nil
	}
	var messages []string
	notice := EnsureCodegraphInSandbox(context.Background(), m, "cg", "/root/workspace", func(msg string) {
		messages = append(messages, msg)
	})
	if notice != "" {
		t.Fatalf("notice = %q, want empty", notice)
	}
	if len(commands) != 1 || !strings.Contains(commands[0], "test -f '/root/workspace/.codegraph/codegraph.db'") || !strings.Contains(commands[0], codegraphRunDir+"/pid") {
		t.Fatalf("commands = %v, want single finished-index check", commands)
	}
	if len(messages) != 0 {
		t.Fatalf("progress = %v, want none", messages)
	}
}

func newCodegraphBuildMock(t *testing.T, startOut string, startCode int, statuses ...string) (*sandboxCodegraphExecutor, *[]string) {
	t.Helper()
	m := newCodegraphMockSession(t)
	var scripts []string
	polls := 0
	m.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		script := strings.Join(spec.Command, " ")
		scripts = append(scripts, script)
		switch {
		case strings.Contains(script, "test -f"):
			return &sandbox.ExecResult{ExitCode: 1}, nil
		case strings.Contains(script, "setsid"):
			return &sandbox.ExecResult{ExitCode: startCode, Stdout: []byte(startOut)}, nil
		default:
			out := "running\n"
			if polls < len(statuses) {
				out = statuses[polls]
			}
			polls++
			return &sandbox.ExecResult{Stdout: []byte(out)}, nil
		}
	}
	return &sandboxCodegraphExecutor{backend: m, sessionID: "cg", poll: time.Millisecond}, &scripts
}

// TestCodegraphSandboxInitDetachedSucceeds: init starts detached and succeeds
// once the status poll reports exit 0.
func TestCodegraphSandboxInitDetachedSucceeds(t *testing.T) {
	ex, scripts := newCodegraphBuildMock(t, "started\n", 0, "running\n", "running\n", "exit 0\nindexed 5632 files\n")
	var messages []string
	notice := ensureCodegraphWith(context.Background(), ex, "/root/workspace", func(msg string) { messages = append(messages, msg) })
	if notice != "" {
		t.Fatalf("notice = %q", notice)
	}
	var start string
	for _, s := range *scripts {
		if strings.Contains(s, "setsid") {
			start = s
		}
	}
	if !strings.Contains(start, "cd '/root/workspace'") || !strings.Contains(start, "npx --yes @colbymchenry/codegraph init") || !strings.Contains(start, codegraphRunDir+"/exit") {
		t.Fatalf("start script = %q", start)
	}
	if len(messages) != 2 || !strings.Contains(messages[1], "ready") {
		t.Fatalf("progress = %v", messages)
	}
}

// TestCodegraphSandboxInitStillIndexing: when the caller's wait ends while
// the build runs, the notice says it is still indexing, not that it failed.
func TestCodegraphSandboxInitStillIndexing(t *testing.T) {
	ex, _ := newCodegraphBuildMock(t, "started\n", 0)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	notice := ensureCodegraphWith(ctx, ex, "/root/workspace", nil)
	if notice != codegraphStillIndexingNotice {
		t.Fatalf("notice = %q, want still-indexing notice", notice)
	}
	if strings.Contains(notice, "failed") {
		t.Fatal("still-indexing notice must not report a failure")
	}
}

// TestCodegraphSandboxInitAttachesToRunningBuild: a running build is joined,
// not restarted (the start script exits early with "running").
func TestCodegraphSandboxInitAttachesToRunningBuild(t *testing.T) {
	ex, scripts := newCodegraphBuildMock(t, "running\n", 0, "exit 0\n")
	if notice := ensureCodegraphWith(context.Background(), ex, "/root/workspace", nil); notice != "" {
		t.Fatalf("notice = %q", notice)
	}
	var start string
	for _, s := range *scripts {
		if strings.Contains(s, "setsid") {
			start = s
		}
	}
	if !strings.Contains(start, "then echo running; exit 0") {
		t.Fatalf("start script does not join a running build: %q", start)
	}
}

// TestEnsureCodegraphInSandbox_InitFailureReturnsNotice verifies that a build
// that exits non-zero returns the gplan_gaps notice with its log.
func TestEnsureCodegraphInSandbox_InitFailureReturnsNotice(t *testing.T) {
	ex, _ := newCodegraphBuildMock(t, "started\n", 0, "exit 127\nnpx: not found\n")
	var messages []string
	notice := ensureCodegraphWith(context.Background(), ex, "/root/workspace", func(msg string) { messages = append(messages, msg) })
	if !strings.Contains(notice, "gplan_gaps") || !strings.Contains(notice, "npx: not found") {
		t.Fatalf("notice = %q, want gplan_gaps notice with detail", notice)
	}
	if len(messages) != 1 || !strings.Contains(messages[0], "Indexing") {
		t.Fatalf("progress = %v, want single indexing message", messages)
	}
}

// TestEnsureCodegraphInSandbox_UnreachableIsNotInitFailure: when the backend
// refuses the command, the notice says the command could not run, not that
// `codegraph init` failed.
func TestEnsureCodegraphInSandbox_UnreachableIsNotInitFailure(t *testing.T) {
	m := newCodegraphMockSession(t)
	m.ExecResultFn = func(string, sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		return nil, errors.New(`sandbox/docker: session "role" is not registered`)
	}
	notice := EnsureCodegraphInSandbox(context.Background(), m, "cg", "/root/workspace", nil)
	if strings.Contains(notice, "init failed") || !strings.Contains(notice, "could not run") || !strings.Contains(notice, "not registered") {
		t.Fatalf("notice = %q", notice)
	}
}
