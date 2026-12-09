package api

import (
	"context"
	"errors"
	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/execution"
	"google.golang.org/adk/session"
	"testing"
)

func TestBotEmployeeWorkerTerminalProgressDrain(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "settled", true: "fenced"}[fail], func(t *testing.T) {
			ctx, req, _ := botChatTestRequest(t)
			ctx = execution.WithBotRunIdentity(ctx, req.Policy.Identity())
			ctx = execution.WithRunPolicy(ctx, req.Policy)
			ctx = agent.WithBotPrivateWorkerExecution(ctx)
			ss := session.InMemoryService()
			_, err := ss.Create(ctx, &session.CreateRequest{AppName: studioChatAppName, UserID: req.Bot.OwnerID.String(), SessionID: "terminal-worker"})
			if err != nil {
				t.Fatal(err)
			}
			llm := NewMockLLM(TextTurn("Joined final answer"))
			chat := agent.NewChatAgent(llm, nil, nil, ss, &agent.SystemPromptBuilder{}, false, false)
			called := 0
			drainErr := errors.New("durable settlement failed")
			r := &BotChatResources{Agent: chat, SessionService: ss, AppName: studioChatAppName, DrainProgress: func(c context.Context) error {
				called++
				if c.Err() != nil {
					t.Fatal("settlement used canceled dispatch")
				}
				if fail {
					return drainErr
				}
				return nil
			}}
			completion := runBotEmployeeWorkerTurn(ctx, req, r, "terminal-worker", "Answer privately")
			if called != 1 {
				t.Fatalf("terminal drain calls=%d", called)
			}
			if fail && !errors.Is(completion.Err, drainErr) {
				t.Fatalf("drain error lost: %v", completion.Err)
			}
			if !fail && (completion.Err != nil || completion.FinalText == "") {
				t.Fatalf("joined completion lost: %+v", completion)
			}
		})
	}
}
