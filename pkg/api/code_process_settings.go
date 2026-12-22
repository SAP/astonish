package api

import (
	"encoding/json"
	"net/http"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/store"
)

// CodeProjectProcessView is the API view of a project's process settings.
type CodeProjectProcessView struct {
	// ArtifactsBase is the configured documents folder ("" = default).
	ArtifactsBase string `json:"artifactsBase"`
	// EffectiveBase is the folder runs actually use.
	EffectiveBase string `json:"effectiveBase"`
	// DefaultBase is the folder used when none is configured.
	DefaultBase string `json:"defaultBase"`
}

func codeProjectProcessView(p *store.CodeProject) CodeProjectProcessView {
	return CodeProjectProcessView{
		ArtifactsBase: p.Process.ArtifactsBase,
		EffectiveBase: p.Process.Base(),
		DefaultBase:   store.CodeProcessDefaultBase,
	}
}

// CodeProjectProcessRequest is the body of PUT /api/code/projects/{id}/process.
type CodeProjectProcessRequest struct {
	ArtifactsBase string `json:"artifactsBase"`
}

// CodeProjectProcessHandler handles PUT /api/code/projects/{id}/process.
// It sets the workspace folder process documents are written under
// (<folder>/<feature>/<file>). The change applies to runs started later;
// a running or finished run keeps the folder it started with.
func CodeProjectProcessHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	// Where every later run writes and commits documents is the project
	// owner's (or a team admin's) decision, like delete and publish.
	if !codeRequireProjectActor(w, r, p, true) {
		return
	}
	var req CodeProjectProcessRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	base, err := store.ValidateArtifactsBase(req.ArtifactsBase)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	p.Process.ArtifactsBase = base
	if err := ps.UpdateProject(r.Context(), p); err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, codeProjectView(r.Context(), ps, p, effectiveUserID(r)))
}

func registerCodeProcessSettingsRoutes(router *mux.Router) {
	router.HandleFunc("/api/code/projects/{id}/process", CodeProjectProcessHandler).Methods("PUT")
}
