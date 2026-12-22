package daemon

import (
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/store"
)

// composeBotWorker installs the Bot request services for every daemon mode and
// reports whether this process must also run the worker loops.
//
// In the cloud layout (ASTONISH_MODE=api) API pods admit Bot work durably:
// creation, title start, messages, approvals and Home setup commit to the
// shared database, and worker pods discover queued runs from that database on
// their poll interval. API pods therefore get the same admission, Home setup
// and file services as a combined daemon, but no dispatch loops, scheduler
// callbacks or in-process run notifications: nothing in an API pod consumes
// them. Interactive admission still requires the durable mandate policy; the
// process-local turn registry cannot authorize a run on another pod.
func composeBotWorker(svc *store.Services, w *BotWorker, mode string, sched *MultiTenantScheduler, schedulerEnabled bool) (startLoops bool) {
	if svc == nil || w == nil {
		return false
	}
	svc.BotHomeSetup = w.provisionHome
	svc.BotFilesFactory = w.filesForRequest
	if mode == config.DaemonModeAPI {
		// Worker pods own the scheduler; activation readiness of triggers must
		// reflect that deployment, not this process.
		w.schedulerReady.Store(schedulerEnabled)
		if svc.BotMandatePolicy != nil {
			setBotInteractiveReady(svc, w)
		}
		return false
	}
	svc.BotRunStateNotify = w.NotifyRunState
	setBotInteractiveReady(svc, w)
	if sched != nil {
		sched.SetBotSchedulerCallbacks(w.SchedulerCallbacks())
	}
	return true
}
