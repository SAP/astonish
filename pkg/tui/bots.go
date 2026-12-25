package tui

import (
	"fmt"
	"strings"
	"time"
)

// BotTeamRoleState is one specialist of a Bot team for the status line.
type BotTeamRoleState struct {
	Name string
	// Working is true while the role has a running handoff; Elapsed is how
	// long it has been running.
	Working bool
	Elapsed time.Duration
}

// BotTeamState is the input of BotTeamStatusLine.
type BotTeamState struct {
	// RunStatus is the team run status (running, paused, interrupted,
	// delivered, ...); empty when the Bot has no run yet.
	RunStatus string
	Reason    string
	Roles     []BotTeamRoleState
	Open      int
	Waiting   int
}

// BotTeamStatusLine renders the one-line team state shown for a Bot in the
// terminal, e.g. "Employee · Researcher working 3m · 2 open · 1 waiting for you".
func BotTeamStatusLine(s BotTeamState) string {
	parts := []string{"Employee"}
	working := 0
	for _, r := range s.Roles {
		if !r.Working {
			continue
		}
		working++
		parts = append(parts, fmt.Sprintf("%s working %s", r.Name, shortDuration(r.Elapsed)))
	}
	switch s.RunStatus {
	case "paused":
		parts = append(parts, "paused")
	case "interrupted":
		if s.Reason != "" {
			parts = append(parts, "Interrupted: "+s.Reason)
		} else {
			parts = append(parts, "interrupted")
		}
	}
	if s.Open > 0 {
		parts = append(parts, fmt.Sprintf("%d open", s.Open))
	}
	if s.Waiting > 0 {
		parts = append(parts, fmt.Sprintf("%d waiting for you", s.Waiting))
	}
	if len(parts) == 1 && working == 0 {
		parts = append(parts, "idle")
	}
	return strings.Join(parts, " · ")
}

func shortDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	default:
		return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
	}
}
