package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/tui/backend"
	"github.com/SAP/astonish/pkg/tui/events"
)

func TestCodePermissionIndicatorsStateMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		setup      func(*model)
	}{
		{"unknown", "Folders ?  Tools ?", func(m *model) { m.permissions.known = false }},
		{"welcome nil transcript", "Folders ?  Tools ?", func(m *model) { m.tr = nil }},
		{"loading unknown", "Folders ?  Tools ?", func(m *model) { m.permissions.known = false; m.permissions.loading = true }},
		{"failed read", "Folders ?  Tools ?", func(m *model) {
			m.permissions.err = "read failed"
			m.permissions.snapshot.SessionAllFolders = true
			m.permissions.snapshot.AllToolsSession = true
		}},
		{"owner mismatch", "Folders ?  Tools ?", func(m *model) { m.permissionOwner = events.NewTranscript() }},
		{"session mismatch", "Folders ?  Tools ?", func(m *model) { m.permissionSession = "other" }},
		{"snapshot mismatch", "Folders ?  Tools ?", func(m *model) { m.permissions.snapshot.SessionID = "other" }},
		{"current approvals", "Folders ○  Tools ○", func(m *model) {}},
		{"pending full highlight", "Folders ○  Tools ○", func(m *model) { m.tr.Apply(events.NewPlan("Pending", events.PlanPending)); m.tr.ApprovalCursor = 1 }},
		{"session folders", "Folders ✓  Tools ○", func(m *model) { m.permissions.snapshot.SessionAllFolders = true }},
		{"session tools", "Folders ○  Tools ✓", func(m *model) { m.permissions.snapshot.AllToolsSession = true }},
		{"both session", "Folders ✓  Tools ✓", func(m *model) {
			m.permissions.snapshot.SessionAllFolders = true
			m.permissions.snapshot.AllToolsSession = true
		}},
		{"active matching plan", "Folders ✓  Tools ✓", func(m *model) { m.permissions.snapshot.PlanFullAccess = true; m.permissions.snapshot.PlanID = "active" }},
		{"stale plan", "Folders ○  Tools ○", func(m *model) { m.permissions.snapshot.PlanFullAccess = true; m.permissions.snapshot.PlanID = "other" }},
		{"completed plan", "Folders ○  Tools ○", func(m *model) {
			m.permissions.snapshot.PlanFullAccess = true
			m.permissions.snapshot.PlanID = "active"
			s := m.tr.Items[0].PlanSnapshot
			s.Steps[0].Status = "complete"
			s.Document.Results = "Verified"
		}},
		{"snapshot CLI override", "Folders ✓  Tools ✓", func(m *model) { m.permissions.snapshot.CLIOverride = true }},
		{"known CLI override before snapshot", "Folders ✓  Tools ✓", func(m *model) { m.info.AutoApprove = true; m.permissions.known = false; m.tr = nil }},
		{"platform", "", func(m *model) { m.info.Mode = "platform"; m.info.AutoApprove = true }},
		{"bot mode", "", func(m *model) { m.info.Mode = "bot"; m.info.AutoApprove = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestComposerModel(110)
			defer m.cancel()
			m.info.Mode = "code"
			m.tr.SessionID = "session"
			s := agent.PlanSnapshot{PlanID: "active", Revision: 1, Sequence: 1, Document: agent.PlanDocumentInfo{Lifecycle: agent.PlanLifecycleApproved, CodeExecutionMode: agent.CodePlanRunToCompletion}, Steps: []agent.PlanStepInfo{{Name: "one", Status: "pending"}}}
			m.applyEvent(events.Event{Kind: events.KindPlanSnapshot, PlanSnapshot: &s})
			m.syncCodePermissions()
			m.permissions.known = true
			m.permissions.snapshot = backend.CodePermissionsSnapshot{SessionID: "session"}
			tc.setup(&m)
			if got := m.codePermissionFooter(); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRenderHintsNarrowIndicators(t *testing.T) {
	for _, width := range []int{20, 24, 30, 40, 60, 120} {
		for _, state := range []string{"unknown", "current", "folders", "tools", "both"} {
			m := newTestComposerModel(width)
			m.info.Mode = "code"
			m.syncCodePermissions()
			m.permissions.known = state != "unknown"
			m.permissions.snapshot.SessionAllFolders = state == "folders" || state == "both"
			m.permissions.snapshot.AllToolsSession = state == "tools" || state == "both"
			out := stripANSI(m.renderHints())
			want := map[string]string{
				"unknown": "Folders ?  Tools ?", "current": "Folders ○  Tools ○",
				"folders": "Folders ✓  Tools ○", "tools": "Folders ○  Tools ✓", "both": "Folders ✓  Tools ✓",
			}[state]
			// The badge rides the hints line, right-aligned; at narrow widths the
			// hints may be dropped but the badge must still fit and render.
			if !strings.Contains(out, want) || strings.Contains(out, "\n") || lipgloss.Width(out) > width {
				t.Fatalf("width=%d state=%s hints=%q", width, state, out)
			}
			m.cancel()
		}
	}
}

func TestCodePermissionsFooterExpiresPlanButKeepsSessionGrant(t *testing.T) {
	m := newTestComposerModel(110)
	defer m.cancel()
	m.info.Mode = "code"
	s := agent.PlanSnapshot{PlanID: "active", Revision: 1, Sequence: 1, Steps: []agent.PlanStepInfo{{Name: "one"}}}
	s.Document.Lifecycle = agent.PlanLifecycleApproved
	s.Document.CodeExecutionMode = agent.CodePlanRunToCompletion
	m.applyEvent(events.Event{Kind: events.KindPlanSnapshot, PlanSnapshot: &s})
	m.syncCodePermissions()
	m.permissions.known = true
	m.permissions.snapshot = backend.CodePermissionsSnapshot{PlanID: "active", PlanFullAccess: true, SessionAllFolders: true}
	if !strings.Contains(m.codePermissionFooter(), "Folders ✓  Tools ✓") {
		t.Fatal("active lease missing")
	}
	s.Sequence++
	s.Steps[0].Status = "complete"
	s.Document.Results = "Verified"
	m.applyEvent(events.Event{Kind: events.KindPlanSnapshot, PlanSnapshot: &s})
	m.syncCodePermissions()
	if got := m.codePermissionFooter(); got != "Folders ✓  Tools ○" {
		t.Fatalf("completed permission footer = %q", got)
	}
	m.tr.ApprovalCursor = 1
	if strings.Contains(m.codePermissionFooter(), "Full access") {
		t.Fatal("selection claimed effective authority")
	}
}

func TestModelFooterTextShowsProviderAndConcreteModel(t *testing.T) {
	got := modelFooterText("sap-ai-core", "anthropic--claude-3.7-sonnet")
	want := "sap-ai-core / anthropic--claude-3.7-sonnet"
	if got != want {
		t.Fatalf("modelFooterText() = %q, want %q", got, want)
	}
}

func TestModelFooterTextDoesNotShowDefaultAsModel(t *testing.T) {
	got := modelFooterText("sap-ai-core", "default")
	want := "sap-ai-core / model resolving…"
	if got != want {
		t.Fatalf("modelFooterText() = %q, want %q", got, want)
	}
}

func TestModelFooterTextWaitsForProviderAndModel(t *testing.T) {
	got := modelFooterText("", "")
	want := "Provider/model loading…"
	if got != want {
		t.Fatalf("modelFooterText() = %q, want %q", got, want)
	}
}

func TestFooterWorkDirText(t *testing.T) {
	if got := footerWorkDirText("", ""); got != "" {
		t.Fatalf("footerWorkDirText(\"\",\"\") = %q, want empty", got)
	}

	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no home directory available")
	}
	got := footerWorkDirText(filepath.Join(home, "Projects", "astonish"), "")
	want := "~" + string(filepath.Separator) + "Projects" + string(filepath.Separator) + "astonish"
	if got != want {
		t.Fatalf("footerWorkDirText(home/Projects/astonish, \"\") = %q, want %q", got, want)
	}
	if strings.Contains(got, home) {
		t.Fatalf("footerWorkDirText should not include the raw home path: %q", got)
	}

	if got := footerWorkDirText("/tmp/my-project", ""); got != "/tmp/my-project" {
		t.Fatalf("footerWorkDirText(non-home, \"\") = %q, want unchanged", got)
	}

	// With a branch: should include the icon and branch name.
	gotBranch := footerWorkDirText("/tmp/proj", "main")
	if !strings.Contains(gotBranch, "⎇") {
		t.Fatalf("footerWorkDirText with branch should contain ⎇ icon, got %q", gotBranch)
	}
	if !strings.Contains(gotBranch, "main") {
		t.Fatalf("footerWorkDirText with branch should contain branch name, got %q", gotBranch)
	}

	// Without a branch: should not include the icon.
	gotNoBranch := footerWorkDirText("/tmp/proj", "")
	if strings.Contains(gotNoBranch, "⎇") {
		t.Fatalf("footerWorkDirText without branch should not contain ⎇ icon, got %q", gotNoBranch)
	}
}

func TestTruncatePathLeft(t *testing.T) {
	if got := truncatePathLeft("~/Projects/astonish", 80); got != "~/Projects/astonish" {
		t.Fatalf("short path should be unchanged, got %q", got)
	}
	if got := truncatePathLeft("~/Projects/astonish", 0); got != "" {
		t.Fatalf("width 0 should be empty, got %q", got)
	}
	if got := truncatePathLeft("~/Projects/astonish", 1); got != "…" {
		t.Fatalf("width 1 should be ellipsis, got %q", got)
	}

	got := truncatePathLeft("~/very/deep/nested/path/astonish", 12)
	if !strings.HasPrefix(got, "…") {
		t.Fatalf("truncated path should start with ellipsis, got %q", got)
	}
	if !strings.HasSuffix(got, "astonish") {
		t.Fatalf("truncated path should keep the project name, got %q", got)
	}
	if w := lipgloss.Width(got); w > 12 {
		t.Fatalf("truncated path wider than requested: width=%d %q", w, got)
	}
}

func TestTruncatePathLeftKeepsShortPath(t *testing.T) {
	if got := truncatePathLeft("pkg/tui", 20); got != "pkg/tui" {
		t.Fatalf("short path should be unchanged, got %q", got)
	}
}

func TestRenderFooterMetaShowsFolderInCodeMode(t *testing.T) {
	m := model{
		theme: DefaultTheme(),
		width: 120,
		info: backend.Info{
			Mode:       "code",
			Provider:   "sap-ai-core",
			Model:      "anthropic--claude-3.7-sonnet",
			WorkingDir: "/tmp/my-project",
		},
	}
	out := stripANSI(m.renderFooterMeta())
	if strings.Contains(out, "\n") {
		t.Fatalf("footer should stay on one line: %q", out)
	}
	if !strings.Contains(out, "sap-ai-core / anthropic--claude-3.7-sonnet") {
		t.Fatalf("footer missing model: %q", out)
	}
	if !strings.Contains(out, "/tmp/my-project") {
		t.Fatalf("footer missing project folder: %q", out)
	}
	if got := lipgloss.Width(out); got != 120 {
		t.Fatalf("footer width=%d want 120: %q", got, out)
	}
}

// In code mode the folder sits to the right of the model on the footer; the
// Folders/Tools approval badge now lives on the hints line, not here.
func TestRenderFooterMetaShowsFolderAfterModel(t *testing.T) {
	m := model{
		theme: DefaultTheme(),
		width: 140,
		info: backend.Info{
			Mode:        "code",
			Provider:    "sap-ai-core",
			Model:       "anthropic--claude-3.7-sonnet",
			WorkingDir:  "/tmp/my-project",
			AutoApprove: true,
		},
	}
	out := stripANSI(m.renderFooterMeta())
	modelIdx := strings.Index(out, "sap-ai-core / anthropic--claude-3.7-sonnet")
	folderIdx := strings.Index(out, "/tmp/my-project")
	if modelIdx < 0 || folderIdx < 0 {
		t.Fatalf("footer missing model or folder: %q", out)
	}
	if modelIdx >= folderIdx {
		t.Fatalf("expected model before folder: %q", out)
	}
	if strings.Contains(out, "Folders") || strings.Contains(out, "Tools") {
		t.Fatalf("approval badge should not be on the footer in code mode: %q", out)
	}
}

func TestRenderFooterMetaDropsOrTruncatesFolderWhenNarrow(t *testing.T) {
	m := model{
		theme: DefaultTheme(),
		width: 48,
		info: backend.Info{
			Mode:       "code",
			Provider:   "sap-ai-core",
			Model:      "anthropic--claude-3.7-sonnet",
			WorkingDir: "/tmp/very/deep/nested/path/astonish",
		},
	}
	out := stripANSI(m.renderFooterMeta())
	if strings.Contains(out, "\n") {
		t.Fatalf("footer should stay on one line: %q", out)
	}
	if strings.Contains(out, "/tmp/very/deep/nested/path/astonish") {
		t.Fatalf("full long path should not leak on a narrow footer: %q", out)
	}
	if got := lipgloss.Width(out); got != 48 {
		t.Fatalf("footer width=%d want 48: %q", got, out)
	}
}

func TestRenderFooterMetaOmitsFolderInPlatformMode(t *testing.T) {
	m := model{
		theme: DefaultTheme(),
		width: 80,
		info: backend.Info{
			Mode:     "platform",
			Provider: "sap-ai-core",
			Model:    "anthropic--claude-3.7-sonnet",
		},
	}
	out := stripANSI(m.renderFooterMeta())
	if !strings.Contains(out, "sap-ai-core / anthropic--claude-3.7-sonnet") {
		t.Fatalf("platform footer missing model: %q", out)
	}
	if strings.Contains(out, "/") && strings.Contains(out, "tmp") {
		t.Fatalf("platform footer should not show a host folder: %q", out)
	}
	if strings.Contains(out, "Folder:") {
		t.Fatalf("platform footer should not use a Folder label: %q", out)
	}
}

func TestRenderFooterMetaHyphenatedFolderStaysOneLine(t *testing.T) {
	m := model{
		theme: DefaultTheme(),
		width: 120,
		info: backend.Info{
			Mode:       "code",
			Provider:   "sap-ai-core",
			Model:      "claude",
			WorkingDir: "/tmp/my-long-hyphenated-project-name-here",
		},
	}
	out := stripANSI(m.renderFooterMeta())
	if strings.Contains(out, "\n") {
		t.Fatalf("hyphenated folder must stay on one line: %q", out)
	}
	if !strings.Contains(out, "my-long-hyphenated-project-name-here") {
		t.Fatalf("hyphenated folder missing: %q", out)
	}
}

func TestStatusTextIncludesFolderInCodeMode(t *testing.T) {
	m := model{
		info: backend.Info{
			Mode:       "code",
			SessionID:  "sess-1",
			Provider:   "sap-ai-core",
			Model:      "claude",
			WorkingDir: "/tmp/my-project",
			GitBranch:  "main",
		},
		tr: events.NewTranscript(),
	}
	got := m.statusText()
	if !strings.Contains(got, "Folder: /tmp/my-project") {
		t.Fatalf("status missing folder: %q", got)
	}
	if !strings.Contains(got, "Branch: main") {
		t.Fatalf("status missing branch: %q", got)
	}
}

func TestStatusTextOmitsFolderInPlatformMode(t *testing.T) {
	m := model{
		info: backend.Info{
			Mode:     "platform",
			Provider: "sap-ai-core",
			Model:    "claude",
		},
		tr: events.NewTranscript(),
	}
	got := m.statusText()
	if strings.Contains(got, "Folder:") {
		t.Fatalf("platform status should omit folder: %q", got)
	}
}

func TestStatusTextOmitsBranchWhenEmpty(t *testing.T) {
	m := model{
		info: backend.Info{
			Mode:       "code",
			Provider:   "sap-ai-core",
			Model:      "claude",
			WorkingDir: "/tmp/my-project",
			GitBranch:  "",
		},
		tr: events.NewTranscript(),
	}
	got := m.statusText()
	if strings.Contains(got, "Branch:") {
		t.Fatalf("status should omit Branch: when GitBranch is empty: %q", got)
	}
}

func TestRenderFooterMetaShowsGitBranch(t *testing.T) {
	m := model{
		theme: DefaultTheme(),
		width: 120,
		info: backend.Info{
			Mode:       "code",
			Provider:   "sap-ai-core",
			Model:      "anthropic--claude-3.7-sonnet",
			WorkingDir: "/tmp/my-project",
			GitBranch:  "feature/my-branch",
		},
	}
	out := stripANSI(m.renderFooterMeta())
	if strings.Contains(out, "\n") {
		t.Fatalf("footer with branch should stay on one line: %q", out)
	}
	if !strings.Contains(out, "⎇") {
		t.Fatalf("footer missing branch icon ⎇: %q", out)
	}
	if !strings.Contains(out, "feature/my-branch") {
		t.Fatalf("footer missing branch name: %q", out)
	}
	if !strings.Contains(out, "sap-ai-core / anthropic--claude-3.7-sonnet") {
		t.Fatalf("footer missing model: %q", out)
	}
	if got := lipgloss.Width(out); got != 120 {
		t.Fatalf("footer width=%d want 120: %q", got, out)
	}
}

func TestRenderFooterMetaNoGitBranchWhenEmpty(t *testing.T) {
	m := model{
		theme: DefaultTheme(),
		width: 120,
		info: backend.Info{
			Mode:       "code",
			Provider:   "sap-ai-core",
			Model:      "anthropic--claude-3.7-sonnet",
			WorkingDir: "/tmp/my-project",
			GitBranch:  "",
		},
	}
	out := stripANSI(m.renderFooterMeta())
	if strings.Contains(out, "⎇") {
		t.Fatalf("footer should not show ⎇ when GitBranch is empty: %q", out)
	}
}

// In an independent workspace the footer shows a short, stable identifier and
// the "workspace" tag instead of the long, meaningless worktree path. When the
// detached worktree has a branch, the branch is the identifier; otherwise the
// short workspace id is used.
func TestRenderFooterMetaShowsWorkspaceIdentifierNotPath(t *testing.T) {
	longPath := "/tmp/astonish/code-workspaces/60f45e58aad89cd7ccc95bcce7d3b0b2/worktrees/6ea8fd55-54f7-425e"

	// Branch present → branch is the identifier.
	withBranch := model{
		theme: DefaultTheme(),
		width: 140,
		info: backend.Info{
			Mode:          "code",
			Provider:      "sap-ai-core",
			Model:         "claude",
			WorkingDir:    longPath,
			GitBranch:     "feature/my-branch",
			WorkspaceMode: backend.WorkspaceIndependent,
			WorkspaceID:   "6ea8fd55-4274-...",
		},
	}
	out := stripANSI(withBranch.renderFooterMeta())
	if strings.Contains(out, longPath) {
		t.Fatalf("workspace footer should not show the long worktree path: %q", out)
	}
	if !strings.Contains(out, "feature/my-branch") {
		t.Fatalf("workspace footer should show the branch identifier: %q", out)
	}
	if !strings.Contains(out, "workspace") {
		t.Fatalf("workspace footer should show the 'workspace' tag: %q", out)
	}
	if strings.Contains(out, "independent") {
		t.Fatalf("workspace footer should not show the raw 'independent' mode: %q", out)
	}

	// No branch (detached worktree without one) → short workspace id.
	noBranch := model{
		theme: DefaultTheme(),
		width: 140,
		info: backend.Info{
			Mode:          "code",
			Provider:      "sap-ai-core",
			Model:         "claude",
			WorkingDir:    longPath,
			GitBranch:     "",
			WorkspaceMode: backend.WorkspaceIndependent,
			WorkspaceID:   "6ea8fd55-4274-aaaa-bbbb",
		},
	}
	out = stripANSI(noBranch.renderFooterMeta())
	if strings.Contains(out, longPath) {
		t.Fatalf("workspace footer should not show the long worktree path: %q", out)
	}
	if !strings.Contains(out, "6ea8fd55") {
		t.Fatalf("workspace footer should show the short workspace id: %q", out)
	}
	if strings.Contains(out, "6ea8fd55-4274") {
		t.Fatalf("workspace footer should truncate the workspace id to 8 chars: %q", out)
	}
	if !strings.Contains(out, "workspace") {
		t.Fatalf("workspace footer should show the 'workspace' tag: %q", out)
	}
}

// The code-mode Folders/Tools approval badge renders on the hints line
// (renderHints), right-aligned, not on the footer meta row.
func TestRenderHintsCarriesApprovalBadgeInCodeMode(t *testing.T) {
	m := newTestComposerModel(140)
	defer m.cancel()
	m.info.Mode = "code"
	m.syncCodePermissions()
	m.permissions.known = true
	m.permissions.snapshot.SessionAllFolders = true
	m.permissions.snapshot.AllToolsSession = true
	hints := stripANSI(m.renderHints())
	if !strings.Contains(hints, "Folders ✓  Tools ✓") {
		t.Fatalf("hints line should carry the approval badge in code mode: %q", hints)
	}
	footer := stripANSI(m.renderFooterMeta())
	if strings.Contains(footer, "Folders") || strings.Contains(footer, "Tools") {
		t.Fatalf("approval badge must not be on the footer meta row: %q", footer)
	}
}
