package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/process"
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
	// PackIDs are the processes the project offers (empty = all).
	PackIDs []string `json:"packIds"`
	// PackID is the configured default process ("" = built-in default).
	PackID string `json:"packId"`
	// EffectivePackID is the process runs use when none is chosen.
	EffectivePackID string `json:"effectivePackId"`
}

func codeProjectProcessView(p *store.CodeProject) CodeProjectProcessView {
	return CodeProjectProcessView{
		ArtifactsBase:   p.Process.ArtifactsBase,
		EffectiveBase:   p.Process.Base(),
		DefaultBase:     store.CodeProcessDefaultBase,
		PackIDs:         append([]string{}, p.Process.PackIDs...),
		PackID:          p.Process.PackID,
		EffectivePackID: codeEffectivePackID(p.Process),
	}
}

// codeEffectivePackID is the process runs use when none is chosen: the
// configured default when the project offers it, else the built-in default
// when offered, else the first offered process. The packs listing applies
// the same order to the processes that still resolve.
func codeEffectivePackID(c store.CodeProcessConfig) string {
	if id := strings.TrimSpace(c.PackID); id != "" && c.Offers(id) {
		return id
	}
	if c.Offers(process.DefaultPackID) || len(c.PackIDs) == 0 {
		return process.DefaultPackID
	}
	return c.PackIDs[0]
}

// CodeProjectProcessRequest is the body of PUT /api/code/projects/{id}/process.
// An omitted field is left unchanged.
type CodeProjectProcessRequest struct {
	ArtifactsBase *string   `json:"artifactsBase,omitempty"`
	PackIDs       *[]string `json:"packIds,omitempty"`
	PackID        *string   `json:"packId,omitempty"`
}

// CodeProjectProcessHandler handles PUT /api/code/projects/{id}/process.
// It sets the workspace folder process documents are written under
// (<folder>/<feature>/<file>), the processes the project offers and its
// default process. The change applies to runs started later; a running or
// finished run keeps the folder and the process it started with.
func CodeProjectProcessHandler(w http.ResponseWriter, r *http.Request) {
	ps, ok := codeRequireProjectStore(w, r)
	if !ok {
		return
	}
	p, ok := codeGetProject(w, r, ps)
	if !ok {
		return
	}
	// Where every later run writes and commits documents, and which
	// process it follows, is the project owner's (or a team admin's)
	// decision, like delete and publish.
	if !codeRequireProjectActor(w, r, p, true) {
		return
	}
	var req CodeProjectProcessRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	cfg := p.Process
	if req.ArtifactsBase != nil {
		base, err := store.ValidateArtifactsBase(*req.ArtifactsBase)
		if err != nil {
			respondError(w, http.StatusBadRequest, err.Error())
			return
		}
		cfg.ArtifactsBase = base
	}
	if req.PackIDs != nil || req.PackID != nil {
		src := codePackSourceFor(r)
		known := func(id string) error {
			if !codePackIDRe.MatchString(id) {
				return fmt.Errorf("unknown process %q", id)
			}
			if _, err := src.Pack(r.Context(), id); err != nil {
				if errors.Is(err, process.ErrUnknownPack) {
					return fmt.Errorf("unknown process %q", id)
				}
				return err
			}
			return nil
		}
		if req.PackIDs != nil {
			seen := map[string]bool{}
			ids := []string{}
			for _, id := range *req.PackIDs {
				id = strings.TrimSpace(id)
				if id == "" || seen[id] {
					continue
				}
				if err := known(id); err != nil {
					respondError(w, http.StatusBadRequest, err.Error())
					return
				}
				seen[id] = true
				ids = append(ids, id)
			}
			if len(ids) > 50 {
				respondError(w, http.StatusBadRequest, "at most 50 processes")
				return
			}
			cfg.PackIDs = ids
		}
		if req.PackID != nil {
			id := strings.TrimSpace(*req.PackID)
			if id != "" {
				if err := known(id); err != nil {
					respondError(w, http.StatusBadRequest, err.Error())
					return
				}
			}
			cfg.PackID = id
		}
		def := cfg.PackID
		if def == "" {
			def = process.DefaultPackID
		}
		if !cfg.Offers(def) {
			respondError(w, http.StatusBadRequest, "the default process must be available in the project")
			return
		}
	}
	p.Process = cfg
	if err := ps.UpdateProject(r.Context(), p); err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, codeProjectView(r.Context(), ps, p, effectiveUserID(r)))
}

func registerCodeProcessSettingsRoutes(router *mux.Router) {
	router.HandleFunc("/api/code/projects/{id}/process", CodeProjectProcessHandler).Methods("PUT")
}
