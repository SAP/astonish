package entstore

import (
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/store"
)

func TestPublicationExpiryReasonSeparatesCallerAuthority(t *testing.T) {
	mandate := time.Now().Add(time.Hour)
	run := store.BotRun{CallerCeiling: &execution.BotCallerCeiling{ExpiresAt: time.Now().Add(-time.Minute)}}
	if got := presentationExpiryReason(run, mandate); got != store.BotEmployeeReasonAuthorityExpired {
		t.Fatalf("caller ceiling expiry = %s", got)
	}
	run.CallerCeiling.ExpiresAt = mandate.Add(time.Minute)
	if got := presentationExpiryReason(run, mandate); got != store.BotEmployeeReasonExpired {
		t.Fatalf("mandate expiry = %s", got)
	}
	if got := presentationExpiryReason(store.BotRun{}, mandate); got != store.BotEmployeeReasonExpired {
		t.Fatalf("no ceiling = %s", got)
	}
}
