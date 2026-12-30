package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/SAP/astonish/pkg/pdfgen"
)

// reportPDFBrowserFn selects the Chrome used for report PDFs. Tests replace it.
var reportPDFBrowserFn = reportPDFBrowser

// reportPDFBrowser returns the browser for rendering a trusted, server-built
// report document. It follows the slides PDF export contract: with the sandbox
// enabled it uses the caller's dedicated per-user PDF sandbox (shared with
// slides export and reaped when idle) and never falls back to the host. With
// the sandbox disabled, host headless Chrome is the legitimate path.
//
// The chat session's own container is deliberately not used: managed chat
// compute refuses browser launches outside an admitted chat run, and after a
// daemon restart its registry scope is not yet resolved.
func reportPDFBrowser(r *http.Request) (pdfgen.BrowserProvider, func(), error) {
	required, backendLabel := sandboxBrowserRequiredFn()
	if !required {
		return GetLocalPDFBrowserManager(), nil, nil
	}
	userID := effectiveUserID(r)
	sessionID := slidesPDFSandboxSessionID(r.Context(), r, userID)
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	mgr, cleanup, err := newSlidesPDFSandboxBrowserFn(ctx, r, sessionID, userID)
	if err != nil {
		return nil, cleanup, fmt.Errorf("prepare PDF sandbox (%s): %w", backendLabel, err)
	}
	if mgr == nil || !mgr.SandboxEnabled {
		return nil, cleanup, fmt.Errorf("PDF rendering requires an in-container browser, which is not available on backend %q", backendLabel)
	}
	appMCPIdleTracker.StartIdleWatchdog(context.Background(), 10*time.Minute)
	done := func() {
		appMCPIdleTracker.touch(sessionID)
		if cleanup != nil {
			cleanup()
		}
	}
	return mgr, done, nil
}
