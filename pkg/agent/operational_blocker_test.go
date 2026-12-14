package agent

import (
	"fmt"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
	"strings"
	"testing"
)

func TestMissingToolConcreteBlockerOutcome(t *testing.T) {
	cause := fmt.Errorf("SECRET: %w", &unresolvedToolTargetError{name: "SECRET tool name"})
	message := bot.EmployeeMessageFallback(store.RunFailed, store.BotReport{}, cause)
	if message.Reason != store.BotEmployeeReasonToolUnavailable || !strings.Contains(message.Text, "required tool") || strings.Contains(message.Text, "SECRET") {
		t.Fatalf("unsafe missing-tool outcome: %+v", message)
	}
}
