// code_resources.go — per-project sandbox sizing (memory / CPUs).
//
// A project's resources override the daemon's global session limits for
// every session bound to it and for its environment builds. Changes apply
// live to running sessions on backends that support it (Docker: docker
// update + recovery metadata) and to every new or recreated session.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

const (
	codeResourcesMinMemoryMiB  = 1024
	codeResourcesMaxMemoryMiB  = 65536
	codeResourcesMemoryStepMiB = 256
	// codeResourcesHostReserveMiB is left to the host when capping memory.
	codeResourcesHostReserveMiB = 512
	codeHostCapacityTTL         = 60 * time.Second
)

// CodeProjectResourcesView is the project's sizing as shown in Studio.
// MemoryMiB/CPUs are the project override (0 = default). Max values are 0
// when the backend cannot report host capacity.
type CodeProjectResourcesView struct {
	MemoryMiB        int  `json:"memoryMiB"`
	CPUs             int  `json:"cpus"`
	DefaultMemoryMiB int  `json:"defaultMemoryMiB"`
	DefaultCPUs      int  `json:"defaultCpus"`
	MaxMemoryMiB     int  `json:"maxMemoryMiB"`
	MaxCPUs          int  `json:"maxCpus"`
	LiveResize       bool `json:"liveResize"`
}

// CodeProjectResourcesResponse is the PUT /resources response.
type CodeProjectResourcesResponse struct {
	Project    CodeProjectResponse `json:"project"`
	Applied    int                 `json:"applied"`
	Failed     int                 `json:"failed"`
	LiveResize bool                `json:"liveResize"`
}

// codeProjectLimits returns the pool defaults overlaid with the project's
// non-zero resource overrides.
func codeProjectLimits(p *store.CodeProject, pool sandbox.ToolNodePool) sandbox.ResourceLimits {
	l := sandbox.PoolDefaultLimits(pool)
	if p == nil {
		return l
	}
	if p.Resources.MemoryMiB > 0 {
		l.MemoryMiB = p.Resources.MemoryMiB
	}
	if p.Resources.CPUs > 0 {
		l.CPUs = p.Resources.CPUs
	}
	return l
}

// codeCurrentPool returns the chat manager's sandbox pool without
// initializing it (views must not trigger a lazy init).
func codeCurrentPool() sandbox.ToolNodePool {
	cm := GetChatManager()
	cm.mu.Lock()
	defer cm.mu.Unlock()
	if cm.components == nil {
		return nil
	}
	return cm.components.SandboxPool
}

var codeHostCapacityCache struct {
	mu  sync.Mutex
	key sandbox.Backend
	at  time.Time
	val sandbox.HostCapacity
}

// codeHostCapacity returns the backend host's capacity, cached for a minute.
// Zero means unknown.
func codeHostCapacity(ctx context.Context, b sandbox.Backend) sandbox.HostCapacity {
	r, ok := b.(sandbox.SessionResizer)
	if !ok || b == nil {
		return sandbox.HostCapacity{}
	}
	c := &codeHostCapacityCache
	c.mu.Lock()
	if c.key == b && time.Since(c.at) < codeHostCapacityTTL {
		v := c.val
		c.mu.Unlock()
		return v
	}
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	v, err := r.HostCapacity(ctx)
	if err != nil {
		slog.Debug("code host capacity", "error", err)
		return sandbox.HostCapacity{}
	}
	c.mu.Lock()
	c.key, c.at, c.val = b, time.Now(), v
	c.mu.Unlock()
	return v
}

// codeResourceMax returns the largest memory and CPU values a project may
// request on this host (0 = unknown host size).
func codeResourceMax(capacity sandbox.HostCapacity) (memMiB, cpus int) {
	memMiB = codeResourcesMaxMemoryMiB
	if capacity.MemoryMiB > 0 {
		if m := capacity.MemoryMiB - codeResourcesHostReserveMiB; m < memMiB {
			memMiB = m
		}
		memMiB -= memMiB % codeResourcesMemoryStepMiB
	} else {
		memMiB = 0
	}
	return memMiB, capacity.CPUs
}

func codeResourcesView(ctx context.Context, p *store.CodeProject, pool sandbox.ToolNodePool) CodeProjectResourcesView {
	def := sandbox.PoolDefaultLimits(pool)
	v := CodeProjectResourcesView{MemoryMiB: p.Resources.MemoryMiB, CPUs: p.Resources.CPUs, DefaultMemoryMiB: def.MemoryMiB, DefaultCPUs: def.CPUs}
	if pool == nil || pool.GetBackend() == nil {
		return v
	}
	b := pool.GetBackend()
	_, v.LiveResize = sandbox.SupportsLiveResize(b)
	v.MaxMemoryMiB, v.MaxCPUs = codeResourceMax(codeHostCapacity(ctx, b))
	return v
}

// codeValidateResources checks a requested sizing against host capacity.
// Zero fields mean "use the default" and are always valid.
func codeValidateResources(req store.CodeResources, capacity sandbox.HostCapacity) error {
	maxMem, maxCPU := codeResourceMax(capacity)
	if req.MemoryMiB < 0 || req.CPUs < 0 {
		return fmt.Errorf("memory and CPUs must not be negative")
	}
	if req.MemoryMiB > 0 {
		limit := codeResourcesMaxMemoryMiB
		if maxMem > 0 {
			limit = maxMem
		}
		if req.MemoryMiB < codeResourcesMinMemoryMiB {
			return fmt.Errorf("memory must be at least %d MiB", codeResourcesMinMemoryMiB)
		}
		if req.MemoryMiB%codeResourcesMemoryStepMiB != 0 {
			return fmt.Errorf("memory must be a multiple of %d MiB", codeResourcesMemoryStepMiB)
		}
		if req.MemoryMiB > limit {
			return fmt.Errorf("memory %d MiB exceeds what this host can give a session (%d MiB)", req.MemoryMiB, limit)
		}
	}
	if req.CPUs > 0 && maxCPU > 0 && req.CPUs > maxCPU {
		return fmt.Errorf("%d CPUs exceeds the host's %d CPUs", req.CPUs, maxCPU)
	}
	if req.CPUs > 256 {
		return fmt.Errorf("too many CPUs")
	}
	return nil
}

// codeApplyProjectLimits records the project's limits for one session in the
// pool (new and recreated containers) and, when the backend supports it,
// resizes the running container. It reports whether a live resize ran.
func codeApplyProjectLimits(ctx context.Context, pool sandbox.ToolNodePool, p *store.CodeProject, sessionID string) (bool, error) {
	l := codeProjectLimits(p, pool)
	sandbox.SetPoolSessionLimits(pool, sessionID, l)
	if pool == nil {
		return false, nil
	}
	r, ok := sandbox.SupportsLiveResize(pool.GetBackend())
	if !ok {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := r.UpdateSessionLimits(ctx, sessionID, l); err != nil {
		return false, err
	}
	return true, nil
}

// CodeProjectResourcesHandler handles PUT /api/code/projects/{id}/resources.
func CodeProjectResourcesHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	var req store.CodeResources
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	pool, err := codeSandboxPool(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if err := codeValidateResources(req, codeHostCapacity(r.Context(), pool.GetBackend())); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	p.Resources = req
	if err := ps.UpdateProject(r.Context(), p); err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	_, live := sandbox.SupportsLiveResize(pool.GetBackend())
	out := CodeProjectResourcesResponse{LiveResize: live}
	if bindings, err := ps.ListBindings(r.Context(), p.ID); err == nil {
		for _, b := range bindings {
			resized, err := codeApplyProjectLimits(r.Context(), pool, p, b.SessionID)
			switch {
			case err != nil:
				out.Failed++
				slog.Warn("code project resize", "project", p.ID, "session", b.SessionID, "error", err)
			case resized:
				out.Applied++
			}
		}
	}
	out.Project = codeProjectView(r.Context(), ps, p, effectiveUserID(r))
	respondJSON(w, http.StatusOK, out)
}

func registerCodeResourceRoutes(router *mux.Router) {
	router.HandleFunc("/api/code/projects/{id}/resources", CodeProjectResourcesHandler).Methods("PUT")
}
