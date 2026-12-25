package client

import (
	"fmt"
	"net/url"
	"strings"
)

// BotAppName is the session app namespace of Bot sessions (mirrors
// api.BotAppName).
const BotAppName = "astonish_bot"

// BotTeamSummary is the roster's one-line team state of a Bot.
type BotTeamSummary struct {
	Status  string `json:"status"`
	Open    int    `json:"open"`
	Waiting int    `json:"waiting"`
	Working int    `json:"working"`
	Reason  string `json:"reason,omitempty"`
}

// Bot is a Bot as returned by GET /api/studio/bots.
type Bot struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	SessionID   string          `json:"sessionId,omitempty"`
	Status      string          `json:"status"`
	Pinned      bool            `json:"pinned"`
	Scope       string          `json:"scope"`
	Team        *BotTeamSummary `json:"team,omitempty"`
	Roles       []string        `json:"roles,omitempty"`
}

// BotTeamRole is a role entry of a Bot team view.
type BotTeamRole struct {
	SessionID string `json:"sessionId,omitempty"`
	Status    string `json:"status"`
	Turns     int    `json:"turns"`
}

// BotTeamHandoff is a handoff entry of a Bot team view.
type BotTeamHandoff struct {
	ID             string `json:"id"`
	Role           string `json:"role"`
	Status         string `json:"status"`
	ElapsedSeconds int    `json:"elapsedSeconds,omitempty"`
}

// BotTeamItem is a board item of a Bot team view.
type BotTeamItem struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	Owner  string `json:"owner"`
	Status string `json:"status"`
}

// BotTeamPackRole names a role of the Bot's team pack.
type BotTeamPackRole struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// BotTeamRun is the run part of GET /api/studio/bots/{id}/team (same shape
// as the Code Cloud process view; only the fields the terminal needs).
type BotTeamRun struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Pack   struct {
		Roles []BotTeamPackRole `json:"roles"`
	} `json:"pack"`
	Items           []BotTeamItem          `json:"items"`
	Roles           map[string]BotTeamRole `json:"roles"`
	Handoffs        []BotTeamHandoff       `json:"handoffs"`
	WaitingUser     bool                   `json:"waitingUser"`
	Error           string                 `json:"error,omitempty"`
	InterruptReason string                 `json:"interruptReason,omitempty"`
}

// BotTeam is GET /api/studio/bots/{id}/team.
type BotTeam struct {
	Run *BotTeamRun `json:"run"`
}

// ListBots returns the caller's Bots (personal and team scope).
func (c *Client) ListBots() ([]Bot, error) {
	var bots []Bot
	if err := c.DoJSON("GET", "/api/studio/bots", nil, &bots); err != nil {
		return nil, err
	}
	return bots, nil
}

// FindBot resolves a Bot by id or (case-insensitive) name.
func (c *Client) FindBot(nameOrID string) (*Bot, error) {
	bots, err := c.ListBots()
	if err != nil {
		return nil, err
	}
	key := strings.TrimSpace(nameOrID)
	for i := range bots {
		if bots[i].ID == key {
			return &bots[i], nil
		}
	}
	var match *Bot
	for i := range bots {
		if strings.EqualFold(bots[i].Name, key) {
			if match != nil {
				return nil, fmt.Errorf("more than one Bot is named %q; use its id", key)
			}
			match = &bots[i]
		}
	}
	if match == nil {
		return nil, fmt.Errorf("no Bot named %q", key)
	}
	return match, nil
}

// GetBotTeam returns the Bot's team view.
func (c *Client) GetBotTeam(botID string) (*BotTeam, error) {
	var team BotTeam
	if err := c.DoJSON("GET", "/api/studio/bots/"+url.PathEscape(botID)+"/team", nil, &team); err != nil {
		return nil, err
	}
	return &team, nil
}

// SendBotMessage sends message to the Bot's Employee (an ordinary chat turn
// in the Bot session) and returns the SSE stream.
func (c *Client) SendBotMessage(b *Bot, message string) (*SSEStream, error) {
	if b == nil || b.SessionID == "" {
		return nil, fmt.Errorf("the Bot has no session yet")
	}
	return c.SSE("POST", "/api/studio/chat", map[string]any{
		"appName":   BotAppName,
		"sessionId": b.SessionID,
		"message":   message,
	})
}
