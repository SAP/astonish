package launcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
// stat fast path: when `test -d <dir>/.codegraph` succeeds, init never runs.
func TestEnsureCodegraphInSandbox_ExistingIndexSkipsInit(t *testing.T) {
	m := newCodegraphMockSession(t)
	var commands [][]string
	m.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		commands = append(commands, spec.Command)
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
	if len(commands) != 1 || strings.Join(commands[0], " ") != "test -d /root/workspace/.codegraph" {
		t.Fatalf("commands = %v, want single index stat", commands)
	}
	if len(messages) != 0 {
		t.Fatalf("progress = %v, want none", messages)
	}
}

// TestEnsureCodegraphInSandbox_InitFailureReturnsNotice verifies that a failing
// in-container init returns the gplan_gaps notice with the command output.
func TestEnsureCodegraphInSandbox_InitFailureReturnsNotice(t *testing.T) {
	m := newCodegraphMockSession(t)
	var initCmd string
	m.ExecResultFn = func(_ string, spec sandbox.ExecSpec) (*sandbox.ExecResult, error) {
		if spec.Command[0] == "test" {
			return &sandbox.ExecResult{ExitCode: 1}, nil
		}
		initCmd = strings.Join(spec.Command, " ")
		return &sandbox.ExecResult{ExitCode: 127, Stderr: []byte("npx: not found")}, nil
	}
	var messages []string
	notice := EnsureCodegraphInSandbox(context.Background(), m, "cg", "/root/workspace", func(msg string) {
		messages = append(messages, msg)
	})
	if !strings.Contains(notice, "gplan_gaps") || !strings.Contains(notice, "npx: not found") {
		t.Fatalf("notice = %q, want gplan_gaps notice with detail", notice)
	}
	if !strings.Contains(initCmd, "cd '/root/workspace'") || !strings.Contains(initCmd, "npx --yes @colbymchenry/codegraph init") {
		t.Fatalf("init command = %q", initCmd)
	}
	if len(messages) != 1 || !strings.Contains(messages[0], "Indexing") {
		t.Fatalf("progress = %v, want single indexing message", messages)
	}
}
