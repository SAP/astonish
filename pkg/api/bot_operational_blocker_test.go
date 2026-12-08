package api

import (
	"context"
	"errors"
	"fmt"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"strings"
	"testing"
)

func TestBotOperationalBlockerRetainsSavedWork(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	w := store.NewBotAgentWorkState(store.BotWorkContract{BotID: req.Bot.ID, RunID: req.Run.ID, Version: req.Run.Version, Instructions: req.Instructions})
	saved := &agentExecutionWorkStore{state: w}
	artifact := store.BotArtifact{ID: uuid.New(), HomeID: uuid.New(), SHA256: strings.Repeat("a", 64)}
	cause := fmt.Errorf("SECRET wrapper: %w", &execution.OperationalBlocker{Reason: string(store.BotEmployeeReasonMediaEstimator), Cause: errors.New("SECRET raw provider")})
	result, _, err := runBotAgentWork(ctx, req, &BotChatResources{Work: saved, PublishedFiles: func() []store.BotArtifact { return []store.BotArtifact{artifact} }}, w, func(_ bot.RunRequest, c *ChatCompletion) (bot.RunResult, error) {
		return botChatFailure(bot.ErrorPermanent, cause)
	})
	if err == nil || len(result.Report.Artifacts) != 1 || result.Report.Artifacts[0].ID != artifact.ID || result.Report.Failure.Reason != store.BotEmployeeReasonMediaEstimator {
		t.Fatalf("saved work/cause lost: %+v %v", result, err)
	}
	message := bot.ComposeEmployeeMessage(context.Background(), result.Status, result.Report, nil, bot.EmployeeMessageOptions{Work: saved.state})
	if !strings.Contains(message.Text, "media token estimator") || !strings.Contains(message.Text, artifact.ID.String()) || strings.Contains(message.Text, "SECRET") || strings.Contains(message.Text, "couldn't complete") {
		t.Fatalf("unsafe lossy normalized failure: %+v", message)
	}
}
