package astonish

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/SAP/astonish/pkg/client"
	"github.com/SAP/astonish/pkg/tui"
)

// handleBotsCommand implements `astonish bots`: list Bots with their team
// line, show a Bot's team board, and talk to a Bot's Lead.
func handleBotsCommand(args []string) error {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		printBotsUsage()
		return nil
	}
	c, err := client.New()
	if err != nil {
		return err
	}
	if len(args) == 0 || args[0] == "list" || args[0] == "ls" {
		return botsScopeHint(botsList(c, os.Stdout))
	}
	switch args[0] {
	case "team", "show":
		if len(args) < 2 {
			return fmt.Errorf("usage: astonish bots team <name>")
		}
		return botsScopeHint(botsTeam(c, os.Stdout, args[1]))
	case "chat", "send":
		if len(args) < 2 {
			return fmt.Errorf("usage: astonish bots chat <name> [message]")
		}
		b, err := c.FindBot(args[1])
		if err != nil {
			return botsScopeHint(err)
		}
		if len(args) > 2 {
			return botsScopeHint(botsSend(c, os.Stdout, b, strings.Join(args[2:], " ")))
		}
		return botsScopeHint(botsChatLoop(c, os.Stdin, os.Stdout, b))
	}
	printBotsUsage()
	return fmt.Errorf("unknown subcommand: %s", args[0])
}

// errBotsScope is returned when the platform refuses a Bots call because
// the sign-in lacks the bots scope (403 insufficient_scope).
var errBotsScope = fmt.Errorf("your sign-in does not include Bots; run 'astonish login' again")

// botsScopeHint turns the platform's insufficient_scope refusal for the
// bots scope into a re-login hint; any other error (including a refusal for
// another scope, such as chat) is returned unchanged.
func botsScopeHint(err error) error {
	var scopeErr *client.InsufficientScopeError
	if errors.As(err, &scopeErr) && scopeErr.Scope == "bots" {
		return errBotsScope
	}
	return err
}

func printBotsUsage() {
	fmt.Println("usage: astonish bots [list | team <name> | chat <name> [message]]")
	fmt.Println()
	fmt.Println("  list               List your Bots with their team status (default)")
	fmt.Println("  team <name>        Show a Bot's team board")
	fmt.Println("  chat <name> [msg]  Send a message to the Bot's Lead; without a")
	fmt.Println("                     message, read messages from stdin until EOF")
}

// botTeamLine renders the terminal team line of a Bot from its team view.
func botTeamLine(team *client.BotTeam) string {
	if team == nil || team.Run == nil {
		return tui.BotTeamStatusLine(tui.BotTeamState{})
	}
	run := team.Run
	st := tui.BotTeamState{RunStatus: run.Status, Reason: run.InterruptReason}
	if st.Reason == "" {
		st.Reason = run.Error
	}
	names := map[string]string{}
	for _, r := range run.Pack.Roles {
		names[r.ID] = r.Name
	}
	running := map[string]time.Duration{}
	for _, h := range run.Handoffs {
		if h.Status == "running" {
			running[h.Role] = time.Duration(h.ElapsedSeconds) * time.Second
		}
	}
	for _, r := range run.Pack.Roles {
		el, ok := running[r.ID]
		st.Roles = append(st.Roles, tui.BotTeamRoleState{Name: r.Name, Working: ok, Elapsed: el})
	}
	for _, it := range run.Items {
		switch it.Status {
		case "blocked":
			st.Waiting++
		case "done", "cancelled":
		default:
			st.Open++
		}
	}
	return tui.BotTeamStatusLine(st)
}

func botsList(c *client.Client, w io.Writer) error {
	bots, err := c.ListBots()
	if err != nil {
		return err
	}
	if len(bots) == 0 {
		fmt.Fprintln(w, "No Bots yet. Create one in Studio and tell it what it should do.")
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSCOPE\tSTATUS\tTEAM")
	for i := range bots {
		b := &bots[i]
		line := "Lead · starting"
		if b.SessionID != "" {
			team, err := c.GetBotTeam(b.ID)
			if err != nil {
				line = "team unavailable: " + err.Error()
			} else {
				line = botTeamLine(team)
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", b.Name, b.Scope, b.Status, line)
	}
	return tw.Flush()
}

func botsTeam(c *client.Client, w io.Writer, name string) error {
	b, err := c.FindBot(name)
	if err != nil {
		return err
	}
	team, err := c.GetBotTeam(b.ID)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "%s — %s\n", b.Name, botTeamLine(team))
	if team.Run == nil || len(team.Run.Items) == 0 {
		fmt.Fprintf(w, "Nothing in progress. Ask %s for something.\n", b.Name)
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATUS\tOWNER\tTITLE")
	for _, it := range team.Run.Items {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", it.ID, it.Status, it.Owner, it.Title)
	}
	return tw.Flush()
}

// botsSend sends one message to the Bot's Lead and prints the streamed
// reply text.
func botsSend(c *client.Client, w io.Writer, b *client.Bot, message string) error {
	stream, err := c.SendBotMessage(b, message)
	if err != nil {
		return err
	}
	defer func() { _ = stream.Close() }()
	wrote := false
	for {
		ev, err := stream.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch ev.Type {
		case "text":
			var p struct {
				Text string `json:"text"`
			}
			if json.Unmarshal([]byte(ev.Data), &p) == nil && p.Text != "" {
				fmt.Fprint(w, p.Text)
				wrote = true
			}
		case "error":
			var p struct {
				Error string `json:"error"`
			}
			if json.Unmarshal([]byte(ev.Data), &p) == nil && p.Error != "" {
				return fmt.Errorf("%s", p.Error)
			}
		case "done":
			if wrote {
				fmt.Fprintln(w)
			}
			return nil
		}
	}
	if wrote {
		fmt.Fprintln(w)
	}
	return nil
}

func botsChatLoop(c *client.Client, in io.Reader, w io.Writer, b *client.Bot) error {
	fmt.Fprintf(w, "Talking to %s's Lead. End with Ctrl+D.\n", b.Name)
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for {
		fmt.Fprint(w, "> ")
		if !sc.Scan() {
			fmt.Fprintln(w)
			return sc.Err()
		}
		msg := strings.TrimSpace(sc.Text())
		if msg == "" {
			continue
		}
		if err := botsScopeHint(botsSend(c, w, b, msg)); err != nil {
			if err == errBotsScope {
				return err
			}
			fmt.Fprintf(w, "error: %v\n", err)
		}
	}
}
