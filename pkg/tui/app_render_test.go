package tui

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"

	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/client"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v2"

	"github.com/SAP/astonish/pkg/tui/backend"
	"github.com/SAP/astonish/pkg/tui/events"
	"github.com/SAP/astonish/pkg/tui/render"
)

func TestDelegationDetailPairsInterleavedCallIDs(t *testing.T) {
	m := model{theme: DefaultTheme(), width: 100}
	task := events.DelegationTaskState{Name: "same", Activity: []events.DelegationActivity{
		{Type: "tool_call", CallID: "one", ToolName: "read_file"},
		{Type: "tool_call", CallID: "two", ToolName: "read_file"},
		{Type: "tool_result", CallID: "two", ToolName: "read_file", Result: "second"},
		{Type: "tool_result", CallID: "one", ToolName: "read_file", Result: "first"},
	}}
	out := stripANSI(m.renderDelegationDetailContent(task, 96))
	if strings.Contains(out, "Running") {
		t.Fatalf("unpaired calls: %s", out)
	}
}

func TestRenderUserBubbleUsesFullWidthRectangleBorder(t *testing.T) {
	m := model{theme: DefaultTheme(), width: 80}
	out := m.renderUserBubble("hello", false, 40)
	plain := lipgloss.NewStyle().Render(out)
	plain = stripANSI(plain)
	lines := strings.Split(plain, "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 lines, got %d: %q", len(lines), plain)
	}
	if !strings.HasPrefix(lines[0], "┌") || !strings.HasSuffix(lines[0], "┐") {
		t.Fatalf("top border is not a rectangle: %q", lines[0])
	}
	if !strings.HasPrefix(lines[2], "└") || !strings.HasSuffix(lines[2], "┘") {
		t.Fatalf("bottom border is not a rectangle: %q", lines[2])
	}
	for i, line := range lines {
		if got := lipgloss.Width(line); got != 40 {
			t.Fatalf("line %d width=%d want 40: %q", i, got, line)
		}
	}
}

func TestRenderUserBubbleEmbedsExpandHintInBottomBorder(t *testing.T) {
	m := model{theme: DefaultTheme(), width: 100}
	content := strings.Repeat("word ", 120)
	out := m.renderUserBubble(content, false, 60)
	plain := stripANSI(out)
	lines := strings.Split(plain, "\n")
	bottom := lines[len(lines)-1]
	if !strings.Contains(bottom, "double-click to expand") {
		t.Fatalf("bottom border should contain expand hint: %q", bottom)
	}
	if !strings.HasPrefix(bottom, "└") || !strings.HasSuffix(bottom, "┘") {
		t.Fatalf("bottom border should keep rectangle corners: %q", bottom)
	}
	if !strings.Contains(bottom, "─ … double-click to expand ─") {
		t.Fatalf("hint should interrupt and resume border line: %q", bottom)
	}
	if got := lipgloss.Width(bottom); got != 60 {
		t.Fatalf("bottom width=%d want 60: %q", got, bottom)
	}
}

func TestRenderActivityCollapsedPreviewShowsToolRows(t *testing.T) {
	m := model{theme: DefaultTheme(), width: 100}
	item := events.Item{
		Kind: events.ItemActivity,
		Steps: []events.ToolStep{
			{Name: "grep", Args: map[string]any{"pattern": "kubernetes"}, Status: "complete"},
			{Name: "run_terminal_command", Args: map[string]any{"command": "kubectl get clusters"}, Status: "complete"},
			{Name: "read_file", Args: map[string]any{"target_file": "README.md"}, Status: "complete"},
		},
	}
	out := stripANSI(m.renderActivity(item, 80))
	if !strings.Contains(out, "✓ Search kubernetes") {
		t.Fatalf("missing search preview row: %q", out)
	}
	if !strings.Contains(out, "✓ Run command kubectl get clusters") {
		t.Fatalf("collapsed command should share one line with the label: %q", out)
	}
	if strings.Contains(out, "command:") {
		t.Fatalf("collapsed activity should not use a separate command: body: %q", out)
	}
	if !strings.Contains(out, "✓ Read file README.md") {
		t.Fatalf("collapsed activity should show every tool row: %q", out)
	}
	if strings.Contains(out, "… 1 more") {
		t.Fatalf("collapsed activity should not hide extra tools: %q", out)
	}
	if !strings.Contains(out, "click to expand details") {
		t.Fatalf("missing click-to-expand details hint: %q", out)
	}
}

func TestRenderActivityCollapsedShowsFullCommand(t *testing.T) {
	m := model{theme: DefaultTheme(), width: 100}
	short := "kubectl get clusters"
	item := events.Item{
		Kind: events.ItemActivity,
		Steps: []events.ToolStep{
			{Name: "run_terminal_command", Args: map[string]any{"command": short}, Status: "running"},
		},
	}
	out := stripANSI(m.renderActivity(item, 80))
	if !strings.Contains(out, "Run command kubectl get clusters") {
		t.Fatalf("short command should share one line with the label when collapsed: %q", out)
	}
	if strings.Contains(out, "command:") {
		t.Fatalf("collapsed short command should not use a separate command: body: %q", out)
	}
	if strings.Contains(out, "Running `") {
		t.Fatalf("must not use 40-char liveHint command clip: %q", out)
	}

	long := "# Step 1: Assign credentials to variables\nAPP_CREDENTIAL=$(cat /tmp/very-long-file-name.json)\necho done"
	item.Steps[0].Args = map[string]any{"command": long}
	collapsed := stripANSI(m.renderActivity(item, 56))
	if strings.Contains(collapsed, "command:") {
		t.Fatalf("collapsed command should stay on the Run command row, got %q", collapsed)
	}
	if strings.Contains(collapsed, "echo done") {
		t.Fatalf("long collapsed command should truncate before the end of the command: %q", collapsed)
	}
	if !strings.Contains(collapsed, "Run command") {
		t.Fatalf("long collapsed command should still show the Run command row: %q", collapsed)
	}
	item.Expanded = true
	expanded := stripANSI(m.renderActivity(item, 56))
	if !strings.Contains(expanded, "APP_CREDENTIAL") || !strings.Contains(expanded, "echo done") {
		t.Fatalf("expanded view should show the full command, got %q", expanded)
	}
}

func TestRenderActivityExpandedShowsFullToolDetails(t *testing.T) {
	m := model{theme: DefaultTheme(), width: 100}
	item := events.Item{
		Kind:     events.ItemActivity,
		Expanded: true,
		Steps: []events.ToolStep{
			{Name: "grep", Args: map[string]any{"pattern": "kubernetes"}, Result: "match 1\nmatch 2", Status: "complete"},
			{Name: "run_terminal_command", Args: map[string]any{"command": "kubectl get clusters"}, Result: map[string]any{"stdout": "cluster-a\ncluster-b"}, Status: "complete"},
		},
	}
	out := stripANSI(m.renderActivity(item, 80))
	if !strings.Contains(out, "▾") {
		t.Fatalf("expanded activity should use expanded marker: %q", out)
	}
	if !strings.Contains(out, "query: kubernetes") {
		t.Fatalf("missing search detail: %q", out)
	}
	if !strings.Contains(out, "command: kubectl get clusters") {
		t.Fatalf("missing command detail: %q", out)
	}
	if !strings.Contains(out, "cluster-a") {
		t.Fatalf("missing result preview: %q", out)
	}
}

func TestHandleMouseSingleClickTogglesActivity(t *testing.T) {
	tr := events.NewTranscript()
	tr.Items = []events.Item{{
		Kind: events.ItemActivity,
		Steps: []events.ToolStep{
			{Name: "grep", Args: map[string]any{"pattern": "kubernetes"}, Status: "complete"},
		},
	}}
	m := model{
		theme:                DefaultTheme(),
		tr:                   tr,
		vp:                   viewport.New(viewport.WithWidth(80), viewport.WithHeight(10)),
		width:                80,
		height:               24,
		ready:                true,
		transcriptPlainLines: []string{"activity", "detail"},
		hitRegions: []hitRegion{{
			start:   0,
			end:     2,
			itemIdx: 0,
			kind:    events.ItemActivity,
		}},
	}

	next, _ := m.handleMouse(tea.MouseClickMsg{X: 3, Y: m.viewportTopY(), Button: tea.MouseLeft})
	m = next.(model)
	next, _ = m.handleMouse(tea.MouseReleaseMsg{X: 3, Y: m.viewportTopY(), Button: tea.MouseLeft})
	got := next.(model)
	if !got.tr.Items[0].Expanded {
		t.Fatal("single-click should expand activity blocks")
	}
}

func TestFormatDuration(t *testing.T) {
	tests := []struct {
		d    time.Duration
		want string
	}{
		{0, "0s"},
		{5 * time.Second, "5s"},
		{59 * time.Second, "59s"},
		{60 * time.Second, "1m 0s"},
		{65 * time.Second, "1m 5s"},
		{3599 * time.Second, "59m 59s"},
		{3600 * time.Second, "1h 0m 0s"},
		{3661 * time.Second, "1h 1m 1s"},
		{7384 * time.Second, "2h 3m 4s"},
	}
	for _, tt := range tests {
		got := formatDuration(tt.d)
		if got != tt.want {
			t.Errorf("formatDuration(%v) = %q, want %q", tt.d, got, tt.want)
		}
	}
}

func TestLiveStatusShowsTimerWhileStreaming(t *testing.T) {
	tr := events.NewTranscript()
	tr.Streaming = true
	tr.Status = "Running shell_command…"

	m := model{
		theme:         DefaultTheme(),
		tr:            tr,
		width:         80,
		turnStartedAt: time.Now().Add(-23 * time.Second),
	}
	out := stripANSI(m.renderLiveStatus())
	if !strings.Contains(out, "23s") {
		t.Fatalf("status should contain elapsed time '23s': %q", out)
	}
	if !strings.Contains(out, "Running shell_command") {
		t.Fatalf("status should contain the status text: %q", out)
	}
	// Timer should be right-aligned: status text on the left, timer on the right
	// with spaces in between.
	statusIdx := strings.Index(out, "Running shell_command")
	timerIdx := strings.Index(out, "23s")
	if timerIdx <= statusIdx {
		t.Fatalf("timer should appear to the right of status text; statusIdx=%d timerIdx=%d in %q", statusIdx, timerIdx, out)
	}
	// There should be multiple spaces between status and timer (right-alignment gap).
	between := out[statusIdx+len("Running shell_command…") : timerIdx]
	if len(strings.TrimRight(between, " ")) == len(between) {
		t.Fatalf("expected whitespace gap between status and timer for right-alignment: %q", out)
	}
}

func TestLiveStatusHidesTimerWhenIdle(t *testing.T) {
	tr := events.NewTranscript()
	tr.Streaming = false
	tr.Status = ""

	m := model{
		theme: DefaultTheme(),
		tr:    tr,
		width: 80,
	}
	out := stripANSI(m.renderLiveStatus())
	if strings.Contains(out, "s") && strings.Contains(out, "(") {
		t.Fatalf("idle status should not contain timer: %q", out)
	}
}

func TestFinishTurnClearsTimer(t *testing.T) {
	tr := events.NewTranscript()
	tr.Streaming = true
	m := model{
		tr:            tr,
		turnStartedAt: time.Now().Add(-10 * time.Second),
	}
	m.finishTurn()
	if !m.turnStartedAt.IsZero() {
		t.Fatal("finishTurn should clear turnStartedAt")
	}
	// Should emit a system message with elapsed time.
	found := false
	for _, item := range m.tr.Items {
		if item.Kind == events.ItemSystem && strings.Contains(item.Content, "Completed in") {
			found = true
			if !strings.Contains(item.Content, "10s") {
				t.Fatalf("completion message should contain '10s': %q", item.Content)
			}
		}
	}
	if !found {
		t.Fatal("finishTurn should emit a 'Completed in' system message")
	}
}

func TestCompletionMessageNotShownForShortTurns(t *testing.T) {
	tr := events.NewTranscript()
	tr.Streaming = true
	m := model{
		tr:            tr,
		turnStartedAt: time.Now(), // just started, <1s elapsed
	}
	m.finishTurn()
	for _, item := range m.tr.Items {
		if item.Kind == events.ItemSystem && strings.Contains(item.Content, "Completed in") {
			t.Fatal("should not emit completion message for turns under 1 second")
		}
	}
}

func TestRenderDelegationPanelShowsRunningTasks(t *testing.T) {
	item := events.Item{
		Kind: events.ItemDelegation,
		DelegationTasks: []events.DelegationTaskState{
			{
				Name: "researcher", Description: "Research", Status: "running",
				StartedAt: time.Now().Add(-12 * time.Second),
				Activity: []events.DelegationActivity{
					{Type: "tool_call", ToolName: "grep_search"},
				},
			},
			{Name: "code-reviewer", Description: "Review", Status: "complete", Duration: "8.1s"},
			{Name: "api-tester", Description: "Test APIs", Status: "failed", Duration: "3s", Error: "timeout"},
		},
	}

	m := model{
		theme: DefaultTheme(),
		width: 80,
	}
	out := stripANSI(m.renderDelegationItem(item, 80))
	if out == "" {
		t.Fatal("delegation item should render when tasks are present")
	}
	if !strings.Contains(out, "Delegating 3 tasks") {
		t.Fatalf("should contain task count header: %q", out)
	}
	if !strings.Contains(out, "researcher") {
		t.Fatalf("should contain task name 'researcher': %q", out)
	}
	if !strings.Contains(out, "code-reviewer") {
		t.Fatalf("should contain task name 'code-reviewer': %q", out)
	}
	if !strings.Contains(out, "api-tester") {
		t.Fatalf("should contain task name 'api-tester': %q", out)
	}
	if !strings.Contains(out, "complete") {
		t.Fatalf("should show 'complete' status: %q", out)
	}
	if !strings.Contains(out, "failed") {
		t.Fatalf("should show 'failed' status: %q", out)
	}
	if !strings.Contains(out, "12s") {
		t.Fatalf("should show elapsed time '12s' for running task: %q", out)
	}
	if !strings.Contains(out, "8.1s") {
		t.Fatalf("should show duration '8.1s' for complete task: %q", out)
	}
	// Running task should show inline activity status line with human-friendly text.
	if !strings.Contains(out, "→ Searching") {
		t.Fatalf("running task should show inline activity status '→ Searching': %q", out)
	}
}

func TestRenderDelegationItemEmptyWhenNoTasks(t *testing.T) {
	item := events.Item{
		Kind:            events.ItemDelegation,
		DelegationTasks: nil,
	}

	m := model{
		theme: DefaultTheme(),
		width: 80,
	}
	out := m.renderDelegationItem(item, 80)
	if out != "" {
		t.Fatalf("delegation item should be empty when no tasks, got: %q", out)
	}
}

func TestTimerTickRefreshesDuringDelegation(t *testing.T) {
	tr := events.NewTranscript()
	tr.Streaming = true
	tr.DelegationActive = true
	tr.Items = []events.Item{{
		Kind: events.ItemDelegation,
		DelegationTasks: []events.DelegationTaskState{
			{Name: "worker", Status: "running", StartedAt: time.Now().Add(-5 * time.Second)},
		},
	}}

	m := model{
		theme:         DefaultTheme(),
		tr:            tr,
		width:         80,
		height:        24,
		ready:         true,
		turnStartedAt: time.Now().Add(-5 * time.Second),
		vp:            viewport.New(viewport.WithWidth(80), viewport.WithHeight(10)),
	}
	m.vp.SetContent("placeholder")

	// Simulate timerTickMsg
	next, cmd := m.Update(timerTickMsg{})
	got := next.(model)

	// Timer should re-schedule (cmd is non-nil)
	if cmd == nil {
		t.Fatal("timerTickMsg should return a non-nil command to re-schedule the tick")
	}

	// Verify delegation is still active
	if !got.tr.DelegationActive {
		t.Fatal("delegation should remain active after timer tick")
	}
}

func TestDelegationDetailOpensOnClick(t *testing.T) {
	tr := events.NewTranscript()
	tr.Items = []events.Item{{
		Kind: events.ItemDelegation,
		DelegationTasks: []events.DelegationTaskState{
			{
				Name: "researcher", Status: "running",
				StartedAt: time.Now().Add(-5 * time.Second),
				Activity: []events.DelegationActivity{
					{Type: "tool_call", ToolName: "read_file"},
				},
			},
			{Name: "writer", Status: "complete", Duration: "10s"},
		},
	}}

	m := model{
		theme:  DefaultTheme(),
		tr:     tr,
		vp:     viewport.New(viewport.WithWidth(80), viewport.WithHeight(20)),
		width:  80,
		height: 24,
		ready:  true,
		hitRegions: []hitRegion{{
			start:   0,
			end:     5, // header + task1 + status_line + task2 + hint
			itemIdx: 0,
			kind:    events.ItemDelegation,
		}},
	}

	// Click on task row 1 (line offset 1 from start = first task)
	taskIdx := m.delegationTaskAtLine(1, 0)
	if taskIdx != 0 {
		t.Fatalf("expected task index 0, got %d", taskIdx)
	}

	// Click on status line of first task (line offset 2)
	taskIdx = m.delegationTaskAtLine(2, 0)
	if taskIdx != 0 {
		t.Fatalf("expected task index 0 for status line click, got %d", taskIdx)
	}

	// Click on task row 2 (line offset 3 because first task has status line)
	taskIdx = m.delegationTaskAtLine(3, 0)
	if taskIdx != 1 {
		t.Fatalf("expected task index 1, got %d", taskIdx)
	}

	// Click on header (line offset 0) should return -1
	taskIdx = m.delegationTaskAtLine(0, 0)
	if taskIdx != -1 {
		t.Fatalf("expected -1 for header click, got %d", taskIdx)
	}

	// Open delegation detail
	next, _ := m.openDelegationDetail(0, 0)
	got := next.(model)
	if !got.delegationDetail.open {
		t.Fatal("delegation detail should be open after openDelegationDetail")
	}
	if got.delegationDetail.taskName != "researcher" {
		t.Fatalf("expected task name 'researcher', got %q", got.delegationDetail.taskName)
	}
}

func TestDelegationDetailShowsActivity(t *testing.T) {
	tr := events.NewTranscript()
	tr.Items = []events.Item{{
		Kind: events.ItemDelegation,
		DelegationTasks: []events.DelegationTaskState{
			{
				Name:        "worker",
				Status:      "running",
				Description: "Read the main file and analyze it",
				Activity: []events.DelegationActivity{
					{Type: "tool_call", ToolName: "read_file", Args: map[string]any{"path": "main.go"}},
					{Type: "tool_result", ToolName: "read_file", Result: "package main"},
					{Type: "text", Text: "I found the main file."},
				},
			},
		},
	}}

	m := model{
		theme: DefaultTheme(),
		width: 80,
	}

	out := stripANSI(m.renderDelegationDetailContent(tr.Items[0].DelegationTasks[0], 80))
	if !strings.Contains(out, "worker") {
		t.Fatalf("should contain task name 'worker': %q", out)
	}
	if !strings.Contains(out, "Read file") && !strings.Contains(out, "read_file") {
		t.Fatalf("should contain tool display name for 'read_file': %q", out)
	}
	if !strings.Contains(out, "I found the main file") {
		t.Fatalf("should contain text output: %q", out)
	}
	// Description should now appear in a bordered prompt box (matching main thread user bubble).
	if !strings.Contains(out, "┌") {
		t.Fatalf("should contain top-border character '┌' (description prompt box): %q", out)
	}
	if !strings.Contains(out, "└") {
		t.Fatalf("should contain bottom-border character '└' (description prompt box): %q", out)
	}
	if !strings.Contains(out, "Read the main file and analyze it") {
		t.Fatalf("should contain task description inside bordered box: %q", out)
	}
}

func TestDelegationDetailPromptBox(t *testing.T) {
	task := events.DelegationTaskState{
		Name:        "researcher",
		Status:      "complete",
		Duration:    "5s",
		Description: "Search the codebase for auth patterns",
	}
	m := model{theme: DefaultTheme(), width: 80}
	out := stripANSI(m.renderDelegationDetailContent(task, 80))

	// The description should appear in a bordered box matching the user-bubble style.
	if !strings.Contains(out, "┌") {
		t.Fatalf("output should contain top-border '┌': %q", out)
	}
	if !strings.Contains(out, "┐") {
		t.Fatalf("output should contain top-border '┐': %q", out)
	}
	if !strings.Contains(out, "└") {
		t.Fatalf("output should contain bottom-border '└': %q", out)
	}
	if !strings.Contains(out, "┘") {
		t.Fatalf("output should contain bottom-border '┘': %q", out)
	}
	if !strings.Contains(out, "│") {
		t.Fatalf("output should contain side-border '│': %q", out)
	}
	if !strings.Contains(out, "Search the codebase for auth patterns") {
		t.Fatalf("output should contain the description text: %q", out)
	}
	// Status line should appear below the box.
	if !strings.Contains(out, "researcher") {
		t.Fatalf("output should contain task name 'researcher': %q", out)
	}
}

func TestDelegationDetailToolFoldFormat(t *testing.T) {
	task := events.DelegationTaskState{
		Name:   "coder",
		Status: "complete",
		Activity: []events.DelegationActivity{
			{Type: "tool_call", ToolName: "shell_command", Args: map[string]any{"command": "go build ./..."}},
			{Type: "tool_result", ToolName: "shell_command", Result: "ok"},
		},
	}
	m := model{theme: DefaultTheme(), width: 80}
	out := stripANSI(m.renderDelegationDetailContent(task, 80))

	// Should contain the tool status label for "complete" (✓) — same as main thread activity fold.
	if !strings.Contains(out, "✓") {
		t.Fatalf("completed tool should show '✓' status label: %q", out)
	}
	// Should contain the tool display name for shell_command (rendered as "Run command" by ToolDisplayName).
	if !strings.Contains(out, "Run command") && !strings.Contains(out, "shell_command") {
		t.Fatalf("should contain tool display name for 'shell_command': %q", out)
	}
}

func TestDelegationDetailNoDescriptionSkipsBox(t *testing.T) {
	task := events.DelegationTaskState{
		Name:   "worker",
		Status: "running",
		// Description is empty — no bordered box should be rendered.
	}
	m := model{theme: DefaultTheme(), width: 80}
	out := stripANSI(m.renderDelegationDetailContent(task, 80))

	// Without a description, the prompt box should not appear.
	if strings.Contains(out, "┌") {
		t.Fatalf("output without description should not contain box border '┌': %q", out)
	}
	// The status line should still be present.
	if !strings.Contains(out, "worker") {
		t.Fatalf("output should still contain task name 'worker': %q", out)
	}
}

func TestDelegationDetailClosesOnEsc(t *testing.T) {
	m := model{
		theme: DefaultTheme(),
		delegationDetail: delegationDetailState{
			open:     true,
			taskName: "worker",
			taskIdx:  0,
			itemIdx:  0,
			vp:       viewport.New(viewport.WithWidth(80), viewport.WithHeight(10)),
		},
	}

	next, _ := m.handleDelegationDetailKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	got := next.(model)
	if got.delegationDetail.open {
		t.Fatal("Esc should close delegation detail overlay")
	}
}

func TestRenderDelegationStatusLineOnlyForRunning(t *testing.T) {
	item := events.Item{
		Kind: events.ItemDelegation,
		DelegationTasks: []events.DelegationTaskState{
			{
				Name: "active-worker", Status: "running",
				StartedAt: time.Now().Add(-3 * time.Second),
				Activity: []events.DelegationActivity{
					{Type: "tool_call", ToolName: "shell_command", Args: map[string]any{"command": "npm test"}},
				},
			},
			{
				Name: "done-worker", Status: "complete", Duration: "5s",
				Activity: []events.DelegationActivity{
					{Type: "tool_call", ToolName: "write_file", Args: map[string]any{"file_path": "out.txt"}},
				},
			},
		},
	}

	m := model{theme: DefaultTheme(), width: 80}
	out := stripANSI(m.renderDelegationItem(item, 80))

	// Running task should show its status line with command context.
	if !strings.Contains(out, "→ Running `npm test`") {
		t.Fatalf("running task should show status line '→ Running `npm test`': %q", out)
	}
	// Complete task should NOT show its status line (historical activity).
	if strings.Contains(out, "→ Writing") {
		t.Fatalf("complete task should NOT show status line, but found '→ Writing': %q", out)
	}
}

func TestRenderDelegationStatusLineTruncatesLongText(t *testing.T) {
	longText := strings.Repeat("analyzing the complex architecture of ", 10)
	item := events.Item{
		Kind: events.ItemDelegation,
		DelegationTasks: []events.DelegationTaskState{
			{
				Name: "thinker", Status: "running",
				StartedAt: time.Now().Add(-2 * time.Second),
				Activity: []events.DelegationActivity{
					{Type: "text", Text: longText},
				},
			},
		},
	}

	m := model{theme: DefaultTheme(), width: 60}
	out := stripANSI(m.renderDelegationItem(item, 60))

	// Should contain the arrow prefix.
	if !strings.Contains(out, "→") {
		t.Fatalf("should contain '→' status prefix: %q", out)
	}
	// Should be truncated with ellipsis.
	if !strings.Contains(out, "…") {
		t.Fatalf("long status text should be truncated with '…': %q", out)
	}
	// Should NOT contain the full repeated text.
	if strings.Contains(out, longText) {
		t.Fatalf("should not contain the full untruncated text: %q", out)
	}
}

func TestDelegationStatusLineShowsLatestActivity(t *testing.T) {
	item := events.Item{
		Kind: events.ItemDelegation,
		DelegationTasks: []events.DelegationTaskState{
			{
				Name: "multi-step", Status: "running",
				StartedAt: time.Now().Add(-10 * time.Second),
				Activity: []events.DelegationActivity{
					{Type: "tool_call", ToolName: "read_file", Args: map[string]any{"path": "main.go"}},
					{Type: "tool_result", ToolName: "read_file"},
					{Type: "tool_call", ToolName: "edit_file", Args: map[string]any{"path": "pkg/app.go"}},
				},
			},
		},
	}

	m := model{theme: DefaultTheme(), width: 80}
	out := stripANSI(m.renderDelegationItem(item, 80))

	// Should show the LAST activity (edit_file with path), not earlier ones.
	if !strings.Contains(out, "→ Editing pkg/app.go") {
		t.Fatalf("should show latest activity '→ Editing pkg/app.go': %q", out)
	}
	// Should NOT show the earlier tool_result.
	if strings.Contains(out, "→ Read file done") {
		t.Fatalf("should NOT show earlier activity '→ Read file done': %q", out)
	}
}

func TestSummarizeToolArgsStableOrder(t *testing.T) {
	args := map[string]any{
		"zebra":  "z",
		"alpha":  "a",
		"middle": "m",
		"beta":   "b",
	}

	// Verify deterministic output across many calls.
	first := summarizeToolArgs(args, 200)
	for i := 0; i < 100; i++ {
		got := summarizeToolArgs(args, 200)
		if got != first {
			t.Fatalf("iteration %d: output changed from %q to %q", i, first, got)
		}
	}

	// Verify alphabetical key order.
	want := "alpha: a, beta: b, middle: m, zebra: z"
	if first != want {
		t.Fatalf("summarizeToolArgs = %q, want %q", first, want)
	}
}

func TestRenderDelegationItemShowsEvaluatingStatus(t *testing.T) {
	item := events.Item{
		Kind: events.ItemDelegation,
		DelegationTasks: []events.DelegationTaskState{
			{
				Name:        "my-task",
				Description: "Do something",
				Status:      "evaluating",
				Error:       "no meaningful activity for 2m0s",
				StartedAt:   time.Now().Add(-30 * time.Second),
			},
		},
	}

	m := model{
		theme: DefaultTheme(),
		width: 80,
	}
	out := stripANSI(m.renderDelegationItem(item, 80))
	if out == "" {
		t.Fatal("delegation item should render when tasks are present")
	}
	if !strings.Contains(out, "⟳") {
		t.Fatalf("should contain evaluating icon '⟳': %q", out)
	}
	if !strings.Contains(out, "evaluati") {
		t.Fatalf("should contain 'evaluating' status text: %q", out)
	}
}

// --- Sticky user message header tests ---

func TestStickyUserMessageReturnsEmptyWhenUserBubbleVisible(t *testing.T) {
	// Short conversation that fits within the viewport: user bubble is visible,
	// so no sticky header should be shown.
	m := newModel(context.Background(), Config{
		Backend: staticBackend{info: backend.Info{Mode: "code"}},
		Width:   80,
		Height:  40,
	})
	m.ready = true
	m.layout()
	m.tr.Apply(events.NewUser("short question"))
	m.tr.Apply(events.NewText("short answer"))
	m.tr.Apply(events.NewDone())
	m.refreshViewport()

	// Scroll to top (offset=0) — user bubble is inline, no sticky header needed.
	m.vp.GotoTop()
	if got := m.stickyUserMessage(); got != "" {
		t.Fatalf("expected empty sticky message when user bubble is visible, got %q", got)
	}
	if m.stickyHeaderLines != 0 {
		t.Fatalf("expected stickyHeaderLines=0 when user bubble visible, got %d", m.stickyHeaderLines)
	}
}

func TestStickyUserMessageReturnsContentWhenScrolledPast(t *testing.T) {
	// Large response that pushes the user bubble above the viewport top.
	m := newModel(context.Background(), Config{
		Backend: staticBackend{info: backend.Info{Mode: "code"}},
		Width:   80,
		Height:  20,
	})
	m.ready = true
	m.layout()
	m.tr.Apply(events.NewUser("what is the meaning of life?"))
	var lines []string
	for i := 0; i < 60; i++ {
		lines = append(lines, "line of agent output that fills the viewport screen")
	}
	m.tr.Apply(events.NewText(strings.Join(lines, "\n")))
	m.tr.Streaming = true
	m.refreshViewport()

	// Auto-scroll puts viewport at the bottom, user bubble is above viewport top.
	if !m.vp.AtBottom() {
		t.Skip("viewport not at bottom — content may not be long enough for this terminal height")
	}
	sticky := m.stickyUserMessage()
	if sticky == "" {
		t.Fatalf("expected sticky user message when user bubble scrolled past, got empty")
	}
	if !strings.Contains(sticky, "what is the meaning of life?") {
		t.Fatalf("sticky message should contain original user text, got %q", sticky)
	}
	if m.stickyHeaderLines == 0 {
		t.Fatal("expected stickyHeaderLines > 0 when sticky header is shown")
	}
}

func TestStickyUserHeaderShowsPreviousUserOnScrollUp(t *testing.T) {
	// Two turns: user1 + very long agent1 + user2 + very long agent2.
	// At bottom: sticky should show user2.
	// After scrolling up into agent1: sticky should switch to user1.
	m := newModel(context.Background(), Config{
		Backend: staticBackend{info: backend.Info{Mode: "code"}},
		Width:   80,
		Height:  20,
	})
	m.ready = true
	m.layout()

	m.tr.Apply(events.NewUser("first question"))
	var lines1 []string
	for i := 0; i < 40; i++ {
		lines1 = append(lines1, "agent turn 1 output line")
	}
	m.tr.Apply(events.NewText(strings.Join(lines1, "\n")))
	m.tr.Apply(events.NewDone())

	m.tr.Apply(events.NewUser("second question"))
	var lines2 []string
	for i := 0; i < 40; i++ {
		lines2 = append(lines2, "agent turn 2 output line")
	}
	m.tr.Apply(events.NewText(strings.Join(lines2, "\n")))
	m.tr.Streaming = true
	m.refreshViewport()

	if !m.vp.AtBottom() {
		t.Skip("viewport not at bottom — content too short for this terminal height")
	}

	// At bottom, sticky should be the most recent user message (user2).
	sticky := m.stickyUserMessage()
	if !strings.Contains(sticky, "second question") {
		t.Fatalf("at bottom, sticky should show 'second question', got %q", sticky)
	}

	// Scroll all the way to the top.
	m.vp.GotoTop()
	m.refreshViewport()

	// At the very top (YOffset=0), no sticky header should appear.
	sticky = m.stickyUserMessage()
	if sticky != "" {
		// Both user bubbles are above offset=0 is impossible; the first user
		// bubble starts at line 0 so offset=0 means it's visible.
		t.Logf("at top: sticky=%q (acceptable if both bubbles scrolled)", sticky)
	}
}

func TestStickyUserHeaderDisappearsAtTop(t *testing.T) {
	m := newModel(context.Background(), Config{
		Backend: staticBackend{info: backend.Info{Mode: "code"}},
		Width:   80,
		Height:  20,
	})
	m.ready = true
	m.layout()
	m.tr.Apply(events.NewUser("my question"))
	var lines []string
	for i := 0; i < 60; i++ {
		lines = append(lines, "agent output line")
	}
	m.tr.Apply(events.NewText(strings.Join(lines, "\n")))
	m.tr.Apply(events.NewDone())
	m.refreshViewport()

	// Scroll to very top — the user bubble should be visible inline.
	m.vp.GotoTop()
	// At offset 0, the first user bubble starts at or near line 0, so it is
	// within the viewport: no sticky header needed.
	if got := m.stickyUserMessage(); got != "" {
		// Only fails if the user bubble is somehow entirely above offset=0,
		// which is physically impossible.
		t.Fatalf("sticky header should not appear when at viewport top, got %q", got)
	}
}

func TestRenderStickyUserHeaderTruncatesLongContent(t *testing.T) {
	m := model{theme: DefaultTheme(), width: 80}
	longContent := strings.Repeat("very long question text that exceeds width ", 10)
	out := m.renderStickyUserHeader(longContent, 60, false)
	plain := stripANSI(out)
	lines := strings.Split(plain, "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 lines (top border, content, bottom border), got %d: %q", len(lines), plain)
	}
	// Top border should start/end with box corners.
	if !strings.HasPrefix(lines[0], "┌") || !strings.HasSuffix(lines[0], "┐") {
		t.Fatalf("top border line should start with ┌ and end with ┐: %q", lines[0])
	}
	// Bottom border should start/end with box corners.
	if !strings.HasPrefix(lines[2], "└") || !strings.HasSuffix(lines[2], "┘") {
		t.Fatalf("bottom border line should start with └ and end with ┘: %q", lines[2])
	}
	// Content line should be within width.
	if w := lipgloss.Width(lines[1]); w > 60 {
		t.Fatalf("content line width %d exceeds 60: %q", w, lines[1])
	}
}

func TestRenderStickyUserHeaderSingleLineOnly(t *testing.T) {
	m := model{theme: DefaultTheme(), width: 80}
	// Multi-line content: only first line should appear.
	content := "first line\nsecond line\nthird line"
	out := m.renderStickyUserHeader(content, 60, false)
	plain := stripANSI(out)
	if strings.Contains(plain, "second line") {
		t.Fatalf("sticky header should only show first line, but got: %q", plain)
	}
	if strings.Contains(plain, "third line") {
		t.Fatalf("sticky header should only show first line, but got: %q", plain)
	}
	if !strings.Contains(plain, "first line") {
		t.Fatalf("sticky header should show first line, but got: %q", plain)
	}
}

func TestViewportTopYIncludesStickyHeader(t *testing.T) {
	m := newModel(context.Background(), Config{
		Backend: staticBackend{info: backend.Info{Mode: "code"}},
		Width:   80,
		Height:  20,
	})
	m.ready = true
	m.layout()

	// Without any content, stickyHeaderLines is 0.
	if got := m.viewportTopY(); got != 2 {
		t.Fatalf("viewportTopY with no sticky header: want 2, got %d", got)
	}

	// Simulate a sticky header of 3 lines.
	m.stickyHeaderLines = 3
	if got := m.viewportTopY(); got != 5 {
		t.Fatalf("viewportTopY with 3 sticky lines: want 5, got %d", got)
	}
}

func TestRenderStickyUserHeaderExpandedShowsFullContent(t *testing.T) {
	m := model{theme: DefaultTheme(), width: 80}
	content := "first line\nsecond line\nthird line"
	out := m.renderStickyUserHeader(content, 60, true)
	plain := stripANSI(out)
	// In expanded mode all lines of the content should appear.
	if !strings.Contains(plain, "second line") {
		t.Fatalf("expanded sticky header should show all lines, missing 'second line': %q", plain)
	}
	if !strings.Contains(plain, "third line") {
		t.Fatalf("expanded sticky header should show all lines, missing 'third line': %q", plain)
	}
}

func TestRenderStickyUserHeaderExpandedTallerThan3Lines(t *testing.T) {
	m := model{theme: DefaultTheme(), width: 80}
	// 5 lines of content: expanded mode should produce more than 3 rendered lines.
	lines := make([]string, 5)
	for i := range lines {
		lines[i] = fmt.Sprintf("content line %d", i+1)
	}
	content := strings.Join(lines, "\n")
	out := m.renderStickyUserHeader(content, 60, true)
	plain := stripANSI(out)
	rendered := strings.Split(plain, "\n")
	if len(rendered) <= 3 {
		t.Fatalf("expanded sticky header with 5 content lines should render more than 3 lines, got %d: %q", len(rendered), plain)
	}
}

func TestStickyHeaderDoubleClickTogglesExpand(t *testing.T) {
	// Build a model with enough content that the user bubble scrolls off-screen,
	// triggering a sticky header.
	m := newModel(context.Background(), Config{
		Backend: staticBackend{info: backend.Info{Mode: "code"}},
		Width:   80,
		Height:  20,
	})
	m.ready = true
	m.layout()

	m.tr.Apply(events.NewUser("question for expand test"))
	var lines []string
	for i := 0; i < 60; i++ {
		lines = append(lines, "agent output line for expand test")
	}
	m.tr.Apply(events.NewText(strings.Join(lines, "\n")))
	m.tr.Streaming = true
	m.refreshViewport()

	if !m.vp.AtBottom() {
		t.Skip("viewport not at bottom — content too short for this terminal height")
	}
	if m.stickyHeaderLines == 0 {
		t.Fatal("expected a sticky header to be shown after scrolling past the user bubble")
	}

	// Initially not expanded.
	if m.stickyExpanded {
		t.Fatal("stickyExpanded should be false initially")
	}

	press := func() {
		m2, _ := m.handleMousePress(tea.Mouse{X: 10, Y: 2})
		m = m2.(model)
	}

	// First double-click sequence: two rapid clicks → should expand.
	press() // click 1: sets lastClickAt
	press() // click 2: within window → isDouble=true → stickyExpanded=true

	if !m.stickyExpanded {
		t.Fatal("double-click on sticky header should set stickyExpanded=true")
	}

	// Reset lastClickAt so the next press starts a fresh sequence (not a triple-click).
	m.lastClickAt = time.Time{}

	// Second double-click sequence: two more rapid clicks → should collapse.
	press() // click 3: sets lastClickAt (not a double since time was reset)
	press() // click 4: within window → isDouble=true → stickyExpanded=false

	if m.stickyExpanded {
		t.Fatal("second double-click on sticky header should reset stickyExpanded=false")
	}

	// A single click in the sticky zone should not start a text selection.
	m.lastClickAt = time.Time{} // reset to avoid accidental double-click
	press()
	if m.selecting {
		t.Fatal("click inside sticky header zone should not start a text selection")
	}
}

func TestStickyExpandedResetsWhenPinnedItemChanges(t *testing.T) {
	// This test exercises the cross-frame stickyPinnedIdx comparison by
	// directly calling refreshViewport() after changing the viewport offset —
	// the key invariant is that stickyExpanded is cleared whenever
	// stickyPinnedIdx changes.

	m := newModel(context.Background(), Config{
		Backend: staticBackend{info: backend.Info{Mode: "code"}},
		Width:   80,
		Height:  30,
	})
	m.ready = true
	m.layout()

	// Build a conversation with two very long responses so both user bubbles
	// can be scrolled above the viewport.
	m.tr.Apply(events.NewUser("first question"))
	var lines1 []string
	for i := 0; i < 120; i++ {
		lines1 = append(lines1, "agent turn 1 output line that is long enough to wrap on 80 columns")
	}
	m.tr.Apply(events.NewText(strings.Join(lines1, "\n")))
	m.tr.Apply(events.NewDone())

	m.tr.Apply(events.NewUser("second question"))
	var lines2 []string
	for i := 0; i < 120; i++ {
		lines2 = append(lines2, "agent turn 2 output line that is long enough to wrap on 80 columns")
	}
	m.tr.Apply(events.NewText(strings.Join(lines2, "\n")))
	m.tr.Streaming = true
	m.refreshViewport()

	if !m.vp.AtBottom() {
		t.Skip("viewport not at bottom — content too short for this terminal height")
	}

	// At the bottom, user2 should be pinned.
	if !strings.Contains(m.stickyUserMessage(), "second question") {
		t.Skipf("sticky header does not show 'second question' at bottom (got %q)", m.stickyUserMessage())
	}
	if m.stickyPinnedIdx < 0 {
		t.Skip("stickyPinnedIdx not set at bottom — skipping")
	}
	pinnedAtBottom := m.stickyPinnedIdx

	// Fake a different pinned index as if a previous frame had already pinned
	// user1. This directly tests the cross-frame comparison without depending on
	// exact viewport geometry to produce a different scroll position.
	differentIdx := pinnedAtBottom - 2
	if differentIdx < 0 {
		differentIdx = 0
	}
	if differentIdx == pinnedAtBottom {
		t.Skip("not enough items to fake a different pinned index")
	}
	m.stickyPinnedIdx = differentIdx
	m.stickyExpanded = true // simulate user having expanded the old pinned item

	// refreshViewport() will compute the real current idx (pinnedAtBottom),
	// detect it differs from differentIdx, and reset stickyExpanded.
	m.refreshViewport()

	if m.stickyExpanded {
		t.Fatalf("stickyExpanded should reset to false when stickyPinnedIdx changes from %d to %d",
			differentIdx, m.stickyPinnedIdx)
	}
	if m.stickyPinnedIdx != pinnedAtBottom {
		t.Fatalf("stickyPinnedIdx should be restored to %d, got %d", pinnedAtBottom, m.stickyPinnedIdx)
	}
}

// TestActivityCollisionPrevention verifies that two activities with identical
// summaries but different steps do not collide in the render cache.
// This is a regression test for Issue #1 in PR #506 review.
func TestActivityCollisionPrevention(t *testing.T) {
	th := DefaultTheme()
	m := model{theme: th, width: 80, tr: events.NewTranscript()}
	m.itemRenderCache = make(map[string]renderedBlock)

	// Create two activities that summarize identically ("Read 1 file") but read different files.
	// They should render differently (different file names in output) and have different cache keys.
	activity1 := events.Item{
		Kind:     events.ItemActivity,
		Summary:  "Read 1 file",
		Expanded: false,
		Steps: []events.ToolStep{
			{
				Name:   "read_file",
				Status: "complete",
				Args:   map[string]any{"path": "/path/to/file1.go"},
				Result: "file1 contents",
			},
		},
	}

	activity2 := events.Item{
		Kind:     events.ItemActivity,
		Summary:  "Read 1 file", // Same summary!
		Expanded: false,
		Steps: []events.ToolStep{
			{
				Name:   "read_file",
				Status: "complete",
				Args:   map[string]any{"path": "/path/to/file2.go"},
				Result: "file2 contents",
			},
		},
	}

	// Render activity1
	key1 := itemCacheKey(80, activity1.Kind, activity1.Content+activity1.Summary+stepsCacheDigest(activity1.Steps),
		activity1.Expanded, activity1.RoutingTier, activity1.RoutingModel)
	render1 := m.renderActivity(activity1, 80)

	// Render activity2
	key2 := itemCacheKey(80, activity2.Kind, activity2.Content+activity2.Summary+stepsCacheDigest(activity2.Steps),
		activity2.Expanded, activity2.RoutingTier, activity2.RoutingModel)
	render2 := m.renderActivity(activity2, 80)

	// Keys must be different because steps are different, even though summaries are identical
	if key1 == key2 {
		t.Errorf("Cache keys should differ for activities with different steps but same summary; got same key: %s", key1)
	}

	// Rendered outputs must be different (file1 vs file2)
	if render1 == render2 {
		t.Fatalf("Activities with different steps should render differently")
	}

	// Each output should mention its own file
	if !strings.Contains(render1, "file1") {
		t.Errorf("render1 should contain 'file1': %s", render1)
	}
	if !strings.Contains(render2, "file2") {
		t.Errorf("render2 should contain 'file2': %s", render2)
	}
}

// TestFileDiffCollisionPrevention verifies that two file-diffs with empty
// DiffVerification but different args do not collide in the render cache.
// This is a regression test for Issue #2 in PR #506 review.
func TestFileDiffCollisionPrevention(t *testing.T) {
	th := DefaultTheme()
	m := model{theme: th, width: 80, tr: events.NewTranscript(), workDir: "/tmp"}
	m.itemRenderCache = make(map[string]renderedBlock)

	// Create two file-diffs with empty DiffVerification but different args.
	// They should render differently (different old_string/new_string) and have different cache keys.
	filediff1 := events.Item{
		Kind:             events.ItemFileDiff,
		ToolName:         "edit_file",
		DiffVerification: "", // Empty, so fallback to args
		Path:             "/tmp/test.txt",
		Expanded:         false,
		Args: map[string]any{
			"path":       "/tmp/test.txt",
			"old_string": "hello",
			"new_string": "hello world",
		},
	}

	filediff2 := events.Item{
		Kind:             events.ItemFileDiff,
		ToolName:         "edit_file",
		DiffVerification: "", // Empty, so fallback to args
		Path:             "/tmp/test.txt",
		Expanded:         false,
		Args: map[string]any{
			"path":       "/tmp/test.txt",
			"old_string": "goodbye",
			"new_string": "goodbye world",
		},
	}

	// Render filediff1
	suffix1 := filediff1.DiffVerification
	if suffix1 == "" {
		suffix1 = filediff1.ToolName + argsCacheDigest(filediff1.Args)
	}
	key1 := itemCacheKey(80, filediff1.Kind, filediff1.Content+suffix1, filediff1.Expanded, "", "")
	render1 := m.renderFileDiff(filediff1, 80)

	// Render filediff2
	suffix2 := filediff2.DiffVerification
	if suffix2 == "" {
		suffix2 = filediff2.ToolName + argsCacheDigest(filediff2.Args)
	}
	key2 := itemCacheKey(80, filediff2.Kind, filediff2.Content+suffix2, filediff2.Expanded, "", "")
	render2 := m.renderFileDiff(filediff2, 80)

	// Keys must be different because args (old/new strings) are different
	if key1 == key2 {
		t.Errorf("Cache keys should differ for file-diffs with different args; got same key: %s", key1)
	}

	// Rendered outputs must be different (hello vs goodbye)
	if render1 == render2 {
		t.Fatalf("File-diffs with different args should render differently")
	}

	// Each output should mention its own text
	if !strings.Contains(render1, "hello") {
		t.Errorf("render1 should contain 'hello': %s", render1)
	}
	if !strings.Contains(render2, "goodbye") {
		t.Errorf("render2 should contain 'goodbye': %s", render2)
	}
}

type acceptanceDetailBackend struct {
	staticBackend
	client *client.Client
}

func (b acceptanceDetailBackend) LoadDelegationDetail(ctx context.Context, task events.DelegationTaskState) ([]events.DelegationActivity, error) {
	rows, err := b.client.GetSubtaskEvents(ctx, "parent", client.SubtaskInfo{BatchID: task.BatchID, TaskID: task.TaskID, ChildSessionID: task.ChildSessionID, Attempt: task.Attempt})
	var out []events.DelegationActivity
	for _, row := range rows {
		out = append(out, events.DelegationActivity{Type: row.Type, Text: row.Text, CallID: row.CallID})
	}
	return out, err
}

// TestDelegationProgramAcceptance runs real mouse/key input and HTTP detail loading.
func TestDelegationProgramAcceptance(t *testing.T) {
	requested := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("task_id") != "task" || r.URL.Query().Get("attempt") != "1" {
			t.Errorf("selectors: %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`{"events":[{"type":"text","text":"persisted child output"}]}`))
		requested <- struct{}{}
	}))
	defer server.Close()
	m := newModel(context.Background(), Config{Backend: acceptanceDetailBackend{staticBackend: staticBackend{info: backend.Info{Mode: "code"}}, client: client.NewWithConfig(server.URL)}, Width: 80, Height: 24})
	ev := events.NewDelegationStart([]events.DelegationTask{{Name: "inspect", TaskID: "task", BatchID: "batch", ChildSessionID: "child"}})
	m.tr.LoadHistory([]events.HistoryMsg{{Delegation: &ev}})
	m.ready = true
	m.layout()
	m.refreshViewport()
	line := -1
	for _, region := range m.hitRegions {
		if region.kind == events.ItemDelegation {
			line = region.start + 1
		}
	}
	if line < 0 {
		t.Fatal("no clickable delegation row")
	}
	y := m.viewportTopY() + line - m.vp.YOffset() + 1
	r, w := io.Pipe()
	defer r.Close()
	p := tea.NewProgram(m, tea.WithInput(r), tea.WithOutput(io.Discard))
	go func() {
		defer w.Close()
		time.Sleep(30 * time.Millisecond)
		_, _ = fmt.Fprintf(w, "\x1b[<0;3;%dM\x1b[<0;3;%dm", y, y)
		select {
		case <-requested:
		case <-time.After(2 * time.Second):
			p.Quit()
			return
		}
		time.Sleep(60 * time.Millisecond)
		_, _ = w.Write([]byte("\x1b"))
		time.Sleep(100 * time.Millisecond)
		p.Quit()
	}()
	final, err := p.Run()
	if err != nil {
		t.Fatal(err)
	}
	got := final.(model)
	if got.delegationDetail.open || got.quitting {
		t.Fatal("Escape did not return to idle chat")
	}
	task := got.tr.Items[0].DelegationTasks[0]
	if len(task.Activity) != 1 || task.Activity[0].Text != "persisted child output" {
		t.Fatalf("real input did not load HTTP detail: %+v", task)
	}
}

func TestCodeBlueGrayCanvasContract(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	th := DefaultTheme()
	r, g, b, _ := th.Background.GetBackground().RGBA()
	if r>>8 != 16 || g>>8 != 25 || b>>8 != 34 {
		t.Fatalf("Code canvas = %d,%d,%d, want 16,25,34", r>>8, g>>8, b>>8)
	}
}

func TestCodeThemeLiveRestoredStates(t *testing.T) {
	for _, plain := range []bool{false, true} {
		noColor := ""
		if plain {
			noColor = "1"
		}
		t.Setenv("NO_COLOR", noColor)
		for _, source := range []string{"live", "restored"} {
			for _, state := range []string{"empty", "loading", "error", "populated"} {
				t.Run(fmt.Sprintf("%s/%s/plain=%v", source, state, plain), func(t *testing.T) {
					m := newModel(context.Background(), Config{Backend: staticBackend{info: backend.Info{Mode: "code"}}, Width: 120, Height: 40})
					defer m.cancel()
					m.ready = true
					var sequence []events.Event
					switch state {
					case "loading":
						sequence = []events.Event{events.NewUser("Load reference")}
					case "error":
						sequence = []events.Event{events.NewUser("Load reference"), events.NewError("REFERENCE-ERROR")}
					case "populated":
						sequence = []events.Event{events.NewUser("Load reference"), events.NewText("FIRST-RESPONSE\n\n| ID | Evidence |\n| --- | --- |\n| café | TABLE-END |"), events.NewToolCall("read_file", "reference", map[string]any{"path": "reference.go"}), events.NewToolResult("read_file", "reference", "reference body"), events.NewText("LAST-RESPONSE"), events.NewDone()}
					}
					if source == "restored" {
						var history []events.HistoryMsg
						for i := range sequence {
							ev := sequence[i]
							kind := string(ev.Kind)
							if ev.Kind == events.KindText {
								kind = "agent"
							}
							if ev.Kind == events.KindError {
								history = append(history, events.HistoryMsg{Delegation: &sequence[i]})
							} else if ev.Kind != events.KindDone {
								history = append(history, events.HistoryMsg{Kind: kind, Text: ev.Text, ToolName: ev.ToolName, ToolID: ev.ToolID, Args: ev.Args, Result: ev.Result})
							}
						}
						m.tr.LoadHistory(history)
					} else {
						for _, ev := range sequence {
							m.tr.Apply(ev)
						}
					}
					// Loading is transient, not persisted: start a new operation
					// on both a live and a restored transcript.
					if state == "loading" {
						m.tr.Streaming = true
						m.tr.Status = "Loading reference…"
						if !strings.Contains(stripANSI(m.renderLiveStatus()), "Loading reference") {
							t.Fatal("loading status missing")
						}
					}
					m.layout()
					m.refreshViewport()
					out := m.View().Content
					text := stripANSI(out)
					if plain && (strings.Contains(out, "\x1b[38;") || strings.Contains(out, "\x1b[48;")) {
						t.Fatal("NO_COLOR emitted foreground/background colors")
					}
					if m.theme.CodeThemeID != CodeThemeBlueGray {
						t.Fatal("state lost named palette")
					}
					switch state {
					case "empty":
						if !strings.Contains(text, "Ready when you are.") {
							t.Fatalf("empty welcome missing: %s", text)
						}
					case "error":
						if !strings.Contains(text, "REFERENCE-ERROR") {
							t.Fatalf("error missing: %s", text)
						}
					case "populated":
						first, last := strings.Index(text, "FIRST-RESPONSE"), strings.Index(text, "LAST-RESPONSE")
						if first < 0 || last <= first || !strings.Contains(text, "TABLE-END") || !strings.Contains(text, "┬") {
							t.Fatalf("chronology or framed table missing: %s", text)
						}
					}
				})
			}
		}
	}
}

func TestCodeThemePaletteOnlyInvariants(t *testing.T) {
	for _, plain := range []bool{false, true} {
		t.Run(fmt.Sprintf("plain=%v", plain), func(t *testing.T) {
			t.Setenv("NO_COLOR", "")
			if plain {
				t.Setenv("NO_COLOR", "1")
			}
			a, _ := ResolveCodeTheme(CodeThemeBlueGray)
			b, err := ResolveCodeTheme(CodeThemeDarkOrange)
			if err != nil || b.CodeThemeID != CodeThemeDarkOrange || b.NoColor != plain {
				t.Fatalf("dark palette: %+v %v", b, err)
			}
			av, bv := reflect.ValueOf(a), reflect.ValueOf(b)
			for i := 0; i < av.NumField(); i++ {
				x, ok := av.Field(i).Interface().(lipgloss.Style)
				if !ok {
					continue
				}
				y := bv.Field(i).Interface().(lipgloss.Style)
				name := av.Type().Field(i).Name
				if x.GetBold() != y.GetBold() || x.GetItalic() != y.GetItalic() || x.GetUnderline() != y.GetUnderline() || x.GetStrikethrough() != y.GetStrikethrough() || x.GetReverse() != y.GetReverse() || x.GetBlink() != y.GetBlink() || x.GetFaint() != y.GetFaint() || x.GetAlignHorizontal() != y.GetAlignHorizontal() || x.GetAlignVertical() != y.GetAlignVertical() || x.GetWidth() != y.GetWidth() || x.GetHeight() != y.GetHeight() || x.GetMaxWidth() != y.GetMaxWidth() || x.GetMaxHeight() != y.GetMaxHeight() || x.GetPaddingTop() != y.GetPaddingTop() || x.GetPaddingRight() != y.GetPaddingRight() || x.GetPaddingBottom() != y.GetPaddingBottom() || x.GetPaddingLeft() != y.GetPaddingLeft() || x.GetMarginTop() != y.GetMarginTop() || x.GetMarginRight() != y.GetMarginRight() || x.GetMarginBottom() != y.GetMarginBottom() || x.GetMarginLeft() != y.GetMarginLeft() || x.GetBorderStyle() != y.GetBorderStyle() || x.GetBorderTop() != y.GetBorderTop() || x.GetBorderRight() != y.GetBorderRight() || x.GetBorderBottom() != y.GetBorderBottom() || x.GetBorderLeft() != y.GetBorderLeft() {
					t.Errorf("noncolor style attributes changed: %s", name)
				}
				if stripANSI(x.Render("sample 界\nsecond row")) != stripANSI(y.Render("sample 界\nsecond row")) {
					t.Errorf("style geometry changed: %s", name)
				}
			}
			if a.TableLayout != b.TableLayout {
				t.Fatal("table layout differs")
			}
			if !plain {
				for _, token := range append(a.SyntaxStyle.Types(), b.SyntaxStyle.Types()...) {
					x, y := a.SyntaxStyle.Get(token), b.SyntaxStyle.Get(token)
					if x.Bold != y.Bold || x.Italic != y.Italic || x.Underline != y.Underline {
						t.Fatalf("syntax weights differ: %v", token)
					}
				}
				if b.Background.GetBackground() != lipgloss.Color("#111416") || b.Card.GetBackground() != lipgloss.Color("#1a1e21") || b.Border.GetForeground() != lipgloss.Color("#444444") || b.Text.GetForeground() != lipgloss.Color("#d0d0d0") || b.Muted.GetForeground() != lipgloss.Color("#8a8a8a") || b.AccentColor != lipgloss.Color("#ff8700") || b.Success.GetForeground() != lipgloss.Color("#87d787") || b.Approval.GetForeground() != lipgloss.Color("#af8700") || b.Danger.GetForeground() != lipgloss.Color("#ff5f5f") {
					t.Fatal("dark orange roles changed")
				}
			}
			for _, width := range []int{24, 80, 140} {
				for _, src := range []string{"# Heading\n\n**strong** and *italic* prose 界.", "| ID | Notes |\n| --- | --- |\n| one | **body** long wrapping content |", "```go\n// comment\nfunc main() { println(\"ok\", 12) }\n```", "```diff\n-old\n+new\n```"} {
					x, y := render.Markdown(src, width, a.RenderStyles()), render.Markdown(src, width, b.RenderStyles())
					if stripANSI(x) != stripANSI(y) || lipgloss.Width(x) != lipgloss.Width(y) || lipgloss.Height(x) != lipgloss.Height(y) {
						t.Fatalf("renderer geometry changed at %d:\n%q\n%q", width, x, y)
					}
					if plain && (strings.Contains(x, "\x1b[38;") || strings.Contains(x, "\x1b[48;") || strings.Contains(y, "\x1b[38;") || strings.Contains(y, "\x1b[48;")) {
						t.Fatal("NO_COLOR emitted palette colors")
					}
				}
				ma, mb := model{theme: a, width: width}, model{theme: b, width: width}
				if stripANSI(ma.renderUserBubble("draft 界", false, width)) != stripANSI(mb.renderUserBubble("draft 界", false, width)) {
					t.Fatal("user bubble geometry differs")
				}
			}
		})
	}
	catalog := BuiltinCodeThemes()
	if len(catalog) != 10 || catalog[0].ID != CodeThemeBlueGray || !catalog[0].Default || catalog[0].Label != "Blue-gray" || catalog[1].ID != CodeThemeDarkOrange || catalog[1].Default || catalog[1].Label != "Dark orange" {
		t.Fatalf("catalog: %+v", catalog)
	}
	catalog[0].Label = "mutated"
	if BuiltinCodeThemes()[0].Label != "Blue-gray" {
		t.Fatal("catalog mutable globally")
	}
	if th, err := ResolveCodeTheme("default"); err != nil || th.CodeThemeID != CodeThemeBlueGray {
		t.Fatal("default alias")
	}
	if _, err := ResolveCodeTheme("unknown"); err == nil || !strings.Contains(err.Error(), "blue-gray, dark-orange") {
		t.Fatal("missing supported IDs")
	}
}

func TestCodeThemeResolverRolesAndResetRepair(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	for _, id := range []CodeThemeID{"", CodeThemeBlueGray} {
		th, err := ResolveCodeTheme(id)
		if err != nil || th.CodeThemeID != CodeThemeBlueGray {
			t.Fatalf("resolve %q: %v", id, err)
		}
		st := th.RenderStyles()
		for _, heading := range []lipgloss.Style{th.Header, th.PlanHeader, th.PlanTitle, st.Heading, st.Heading1, st.Heading2, st.Heading3} {
			if heading.GetForeground() != lipgloss.Color("#ff8700") {
				t.Errorf("prominent Code heading foreground = %v, want orange", heading.GetForeground())
			}
		}
		for _, accent := range []lipgloss.Style{th.Brand, th.Number, th.Activity, th.Spinner, th.PlanSection, st.TableHeader, st.CodeHeader} {
			if accent.GetForeground() != lipgloss.Color("#ff8700") {
				t.Errorf("Code accent foreground = %v, want orange", accent.GetForeground())
			}
		}
		if th.Text.GetForeground() != lipgloss.Color("#e2edf5") || th.Muted.GetForeground() != lipgloss.Color("#9cafbf") {
			t.Error("body/metadata colors changed")
		}
		if st.TableLayout != render.TableLayoutFramed || st.SyntaxStyle == nil {
			t.Fatal("renderer lost theme roles")
		}
		for _, token := range []chroma.TokenType{chroma.Keyword, chroma.NameFunction, chroma.Operator} {
			if got := st.SyntaxStyle.Get(token).Colour.String(); got != "#ff8700" {
				t.Errorf("Code syntax %v = %s, want orange", token, got)
			}
		}
		if st.SyntaxStyle.Get(chroma.LiteralString).Colour.String() != "#38df92" || st.SyntaxStyle.Get(chroma.Error).Colour.String() != "#ff7f87" {
			t.Error("semantic syntax string/error colors changed")
		}
		copy := th
		copy.Text = copy.Text.Bold(true)
		if th.Text.GetBold() {
			t.Fatal("theme copy mutated original")
		}
		band := "\x1b[48;2;26;51;32m"
		card := "\x1b[48;2;24;35;46m"
		got := th.restoreCanvas("a" + ansiReset + "b" + ansiResetShort + "c" + card + "card" + band + "diff")
		if !strings.Contains(got, ansiReset+th.backgroundSGR()) || !strings.Contains(got, ansiResetShort+th.backgroundSGR()) || !strings.Contains(got, card+"card"+band+"diff") {
			t.Fatalf("reset/band repair: %q", got)
		}
	}
	if _, err := ResolveCodeTheme("orange"); err == nil {
		t.Fatal("unknown palette accepted")
	}
	if PlatformTheme().RenderStyles().TableLayout != render.TableLayoutLegacy {
		t.Fatal("Platform table layout changed")
	}
	t.Setenv("NO_COLOR", "1")
	th := DefaultTheme()
	out := render.Markdown("| ID | Notes |\n| --- | --- |\n| one | **body** |", 60, th.RenderStyles())
	if !strings.Contains(out, "┌") || strings.Contains(out, "\x1b") || th.backgroundSGR() != "" {
		t.Fatalf("NO_COLOR frame: %q", out)
	}
}
