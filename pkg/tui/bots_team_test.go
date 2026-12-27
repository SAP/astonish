package tui

import (
	"testing"
	"time"
)

func TestBotTeamStatusLine(t *testing.T) {
	cases := []struct {
		name string
		in   BotTeamState
		want string
	}{
		{"idle", BotTeamState{}, "Lead · idle"},
		{"working", BotTeamState{
			RunStatus: "running",
			Roles: []BotTeamRoleState{
				{Name: "Researcher", Working: true, Elapsed: 3*time.Minute + 10*time.Second},
				{Name: "Writer"},
			},
			Open: 2, Waiting: 1,
		}, "Lead · Researcher working 3m · 2 open · 1 waiting for you"},
		{"interrupted", BotTeamState{RunStatus: "interrupted", Reason: "model unavailable", Open: 1},
			"Lead · Interrupted: model unavailable · 1 open"},
		{"paused", BotTeamState{RunStatus: "paused"}, "Lead · paused"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := BotTeamStatusLine(tc.in); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}
