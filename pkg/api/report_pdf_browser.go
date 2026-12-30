package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/SAP/astonish/pkg/pdfgen"
)

// reportPDFColdRenderTimeout bounds the page lifecycle when Chrome runs in the
// dedicated PDF sandbox. A cold container launch plus in-container Chrome start
// can exceed the 30s default, so this matches slides PDF export.
const reportPDFColdRenderTimeout = 90 * time.Second

// reportPDFBrowserFn selects the Chrome used for report PDFs. Tests replace it.
var reportPDFBrowserFn = reportPDFBrowser

// reportPDFBrowser returns the browser for rendering a report PDF and the
// render timeout to use with it. It follows the slides PDF export contract:
// with the sandbox enabled it uses the caller's dedicated per-user PDF sandbox
// (shared with slides export and reaped when idle) and never falls back to the
// host. With the sandbox disabled, host headless Chrome is the legitimate path.
//
// Report markdown is untrusted (agent- or user-authored); pdfgen renders it
// under a restrictive Content-Security-Policy, so it cannot run its own
// scripts or make network requests from this shared browser.
//
// The chat session's own container is deliberately not used: managed chat
// compute refuses browser launches outside an admitted chat run, and after a
// daemon restart its registry scope is not yet resolved.
func reportPDFBrowser(r *http.Request) (pdfgen.BrowserProvider, time.Duration, func(), error) {
	required, backendLabel := sandboxBrowserRequiredFn()
	if !required {
		return GetLocalPDFBrowserManager(), 0, nil, nil
	}
	userID := effectiveUserID(r)
	sessionID := slidesPDFSandboxSessionID(r.Context(), r, userID)
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	mgr, cleanup, err := newSlidesPDFSandboxBrowserFn(ctx, r, sessionID, userID)
	if err != nil {
		return nil, 0, cleanup, fmt.Errorf("prepare PDF sandbox (%s): %w", backendLabel, err)
	}
	if mgr == nil || !mgr.SandboxEnabled {
		return nil, 0, cleanup, fmt.Errorf("PDF rendering requires an in-container browser, which is not available on backend %q", backendLabel)
	}
	appMCPIdleTracker.StartIdleWatchdog(context.Background(), 10*time.Minute)
	done := func() {
		appMCPIdleTracker.touch(sessionID)
		if cleanup != nil {
			cleanup()
		}
	}
	return mgr, reportPDFColdRenderTimeout, done, nil
}
