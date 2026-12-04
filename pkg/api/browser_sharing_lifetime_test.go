package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SAP/astonish/pkg/browser"
	"github.com/SAP/astonish/pkg/execution"
)

func TestScopedBrowserSharingSurvivesTurnCleanup(t *testing.T) {
	owner := execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: "sharing-owner", OrgSlug: "org", TeamSlug: "team", Authenticated: true}
	parent, cancel := context.WithCancel(t.Context())
	ctx, err := execution.WithPrincipal(parent, owner)
	if err != nil {
		t.Fatal(err)
	}
	mgr := browser.NewManager(browser.DefaultConfig())
	mgr.SetSessionID("sharing-after-turn")
	mgr.SetContainerForTest("sharing-container", "127.0.0.1")
	disposed := 0
	register, release, err := BindPersistentScopedBrowserHandoff(ctx, "sharing-after-turn", mgr, func() { disposed++ })
	if err != nil {
		t.Fatal(err)
	}
	token, err := register("sharing-container", "sharing-after-turn")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if !release() || disposed != 0 {
		t.Fatal("turn cleanup disposed active sharing")
	}
	if _, valid := browser.GetHandoffTokenRegistry().ValidateToken(token); !valid {
		t.Fatal("turn cleanup revoked viewer token")
	}
	doneCtx, _ := execution.WithPrincipal(t.Context(), owner)
	req := httptest.NewRequest(http.MethodPost, "/api/browser/handoff-done?session_id=sharing-after-turn", nil).WithContext(doneCtx)
	response := httptest.NewRecorder()
	BrowserHandoffDoneHandler(response, req)
	if response.Code != http.StatusOK || disposed != 1 {
		t.Fatalf("Done did not dispose detached sharing: status=%d disposed=%d", response.Code, disposed)
	}
	if _, valid := browser.GetHandoffTokenRegistry().ValidateToken(token); valid {
		t.Fatal("Done retained token")
	}
	release()
	if disposed != 1 {
		t.Fatal("duplicate disposal")
	}
}
