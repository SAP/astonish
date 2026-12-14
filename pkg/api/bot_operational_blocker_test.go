package api

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestBotOperationalBlockerRetainsSavedWork(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	w := store.NewBotAgentWorkState(store.BotWorkContract{BotID: req.Bot.ID, RunID: req.Run.ID, Version: req.Run.Version, Instructions: req.Instructions})
	saved := &agentExecutionWorkStore{state: w}
	artifact := store.BotArtifact{ID: uuid.New(), HomeID: uuid.New(), SHA256: strings.Repeat("a", 64)}
	publishedFiles := []store.BotArtifact{artifact}
	resources := &BotChatResources{Work: saved, PublishedFiles: func() []store.BotArtifact { return publishedFiles }}
	cause := fmt.Errorf("SECRET wrapper: %w", &execution.OperationalBlocker{Reason: string(store.BotEmployeeReasonMediaEstimator), Cause: errors.New("SECRET raw provider")})
	result, retained, err := runBotAgentWork(ctx, req, resources, w, func(_ bot.RunRequest, c *ChatCompletion) (bot.RunResult, error) {
		return botChatFailure(bot.ErrorPermanent, cause)
	})
	if err == nil || result.Status != store.RunFailed || result.Report.Failure == nil || result.Report.Failure.Reason != store.BotEmployeeReasonMediaEstimator {
		t.Fatalf("operational cause lost: %+v %v", result, err)
	}
	if !reflect.DeepEqual(retained, saved.state) || !reflect.DeepEqual(result.Report.Work, store.BuildBotWorkProjection(saved.state)) {
		t.Fatalf("saved work lost: retained=%+v report=%+v", retained, result.Report.Work)
	}
	// Registry availability does not authorize delivery without an accepted candidate.
	if len(result.Report.Artifacts) != 0 || !reflect.DeepEqual(resources.PublishedFiles(), []store.BotArtifact{artifact}) {
		t.Fatalf("artifact registry/delivery boundary lost: %+v", result.Report.Artifacts)
	}
	message := bot.ComposeEmployeeMessage(context.Background(), result.Status, result.Report, nil, bot.EmployeeMessageOptions{Work: saved.state})
	if !strings.Contains(message.Text, "media token estimator") || strings.Contains(message.Text, artifact.ID.String()) || strings.Contains(message.Text, "SECRET") || strings.Contains(message.Text, "couldn't complete") {
		t.Fatalf("unsafe lossy normalized failure: %+v", message)
	}
}
