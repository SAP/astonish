package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/gorilla/mux"

	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/store"
)

// Process Studio: the team's library of process packs. Library packs live in
// the team agent_packs table under codeLibraryScope. Built-in packs are
// listed read-only; a team customizes one by forking it (a one-time copy).

const (
	codeLibraryBodyMax  = 512 << 10
	codeLibraryIDMax    = 40
	codeLibraryNoTeam   = "Process Studio needs a team workspace"
	codeLibraryReadOnly = "Built-in processes are read-only; fork to customize"
	codeLibraryNoEdit   = "Only the process creator or a team admin can change it"
)

// CodeLibraryProjectRef names a project that uses a process.
type CodeLibraryProjectRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// CodeLibraryPackView is a process in the Process Studio library.
type CodeLibraryPackView struct {
	ID          string                  `json:"id"`
	Name        string                  `json:"name"`
	Version     string                  `json:"version"`
	Description string                  `json:"description,omitempty"`
	Digest      string                  `json:"digest"`
	Builtin     bool                    `json:"builtin"`
	Editable    bool                    `json:"editable"`
	ForkedFrom  string                  `json:"forkedFrom,omitempty"`
	CreatedBy   string                  `json:"createdBy,omitempty"`
	UpdatedBy   string                  `json:"updatedBy,omitempty"`
	Tracks      []process.TrackSpec     `json:"tracks"`
	Roles       int                     `json:"roles"`
	Kinds       int                     `json:"kinds"`
	Gates       int                     `json:"gates"`
	AvailableIn []CodeLibraryProjectRef `json:"availableIn"`
	DefaultIn   []CodeLibraryProjectRef `json:"defaultIn"`
}

// CodeLibraryDetail is one process with its full definition.
type CodeLibraryDetail struct {
	Pack  *process.Pack       `json:"pack"`
	YAML  string              `json:"yaml"`
	View  CodeLibraryPackView `json:"view"`
	Rules string              `json:"rules"`
}

type codeLibraryCreateRequest struct {
	From        string `json:"from,omitempty"`
	YAML        string `json:"yaml,omitempty"`
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type codeLibraryUpdateRequest struct {
	Pack   json.RawMessage `json:"pack,omitempty"`
	YAML   string          `json:"yaml,omitempty"`
	Digest string          `json:"digest"`
}

func registerCodeLibraryRoutes(router *mux.Router) {
	router.HandleFunc("/api/code/processes", CodeLibraryListHandler).Methods("GET")
	router.HandleFunc("/api/code/processes", CodeLibraryCreateHandler).Methods("POST")
	router.HandleFunc("/api/code/processes/_validate", CodeLibraryValidateHandler).Methods("POST")
	router.HandleFunc("/api/code/processes/_assist", CodeLibraryAssistHandler).Methods("POST")
	router.HandleFunc("/api/code/processes/{pid}", CodeLibraryGetHandler).Methods("GET")
	router.HandleFunc("/api/code/processes/{pid}", CodeLibraryUpdateHandler).Methods("PUT")
	router.HandleFunc("/api/code/processes/{pid}", CodeLibraryDeleteHandler).Methods("DELETE")
	router.HandleFunc("/api/code/processes/{pid}/yaml", CodeLibraryYAMLHandler).Methods("GET")
}

func codeLibraryRequire(w http.ResponseWriter, r *http.Request) (process.PackStore, bool) {
	st := codeLibraryStore(r)
	if st == nil {
		respondError(w, http.StatusServiceUnavailable, codeLibraryNoTeam)
		return nil, false
	}
	return st, true
}

func codeIsBuiltinPack(id string) bool {
	for _, b := range process.BuiltinIDs() {
		if b == id {
			return true
		}
	}
	return false
}

// codeStudioBuiltinIDs are the built-in processes Code runs can use (pull
// request delivery), sorted.
func codeStudioBuiltinIDs() []string {
	var ids []string
	for _, id := range process.BuiltinIDs() {
		if p, err := process.Builtin(id); err == nil && p.DeliveryMode() == process.DeliveryPR {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// codeLibraryCheckDelivery refuses packs Code cannot deliver.
func codeLibraryCheckDelivery(p *process.Pack) error {
	if p.DeliveryMode() != process.DeliveryPR {
		return fmt.Errorf("process pack %s: delivery: Code processes deliver by pull request (got %q)", p.ID, p.DeliveryMode())
	}
	return nil
}

// codeLibraryLoad returns the process id (built-in or library).
func codeLibraryLoad(r *http.Request, st process.PackStore, id string) (*process.Pack, bool, error) {
	if codeIsBuiltinPack(id) {
		p, err := process.Builtin(id)
		return p, true, err
	}
	if !codePackIDRe.MatchString(id) {
		return nil, false, fmt.Errorf("%w %q", process.ErrUnknownPack, id)
	}
	p, err := process.StoreSource{Store: st, ScopeKey: codeLibraryScope}.Pack(r.Context(), id)
	return p, false, err
}

// codeLibraryStoredDigest is the CAS digest of the stored library pack.
func codeLibraryStoredDigest(r *http.Request, st process.PackStore, id string) string {
	data, err := st.GetPack(r.Context(), codeLibraryScope, id)
	if err != nil {
		return ""
	}
	return process.StoredDigest(data)
}

func codeLibraryEditable(r *http.Request, p *process.Pack, builtin bool) bool {
	if builtin {
		return false
	}
	if IsTeamAdmin(r) {
		return true
	}
	return p.Library != nil && p.Library.CreatedBy != "" && p.Library.CreatedBy == effectiveUserID(r)
}

// codeLibraryUsage returns, per process id, the projects that offer it
// explicitly and the projects that default to it. An error means the
// projects could not be listed (never "used nowhere").
func codeLibraryUsage(r *http.Request) (map[string][]CodeLibraryProjectRef, map[string][]CodeLibraryProjectRef, error) {
	avail, def := map[string][]CodeLibraryProjectRef{}, map[string][]CodeLibraryProjectRef{}
	ps := codeProjectStore(r)
	if ps == nil {
		return avail, def, nil
	}
	projects, err := ps.ListProjects(r.Context())
	if err != nil {
		return nil, nil, fmt.Errorf("list projects: %w", err)
	}
	for _, p := range projects {
		ref := CodeLibraryProjectRef{ID: p.ID, Name: codeProjectDisplayName(p)}
		for _, id := range p.Process.PackIDs {
			avail[id] = append(avail[id], ref)
		}
		d := strings.TrimSpace(p.Process.PackID)
		if d == "" {
			d = process.DefaultPackID
		}
		def[d] = append(def[d], ref)
	}
	return avail, def, nil
}

func codeLibraryView(r *http.Request, p *process.Pack, builtin bool, digest string, avail, def map[string][]CodeLibraryProjectRef) CodeLibraryPackView {
	v := CodeLibraryPackView{
		ID: p.ID, Name: p.Name, Version: p.Version, Description: p.Description, Digest: digest,
		Builtin: builtin, Editable: codeLibraryEditable(r, p, builtin),
		Tracks: append([]process.TrackSpec{}, p.Tracks...),
		Roles:  len(p.Roles), Kinds: len(p.Kinds), Gates: len(p.Gates),
		AvailableIn: append([]CodeLibraryProjectRef{}, avail[p.ID]...),
		DefaultIn:   append([]CodeLibraryProjectRef{}, def[p.ID]...),
	}
	if p.Library != nil {
		v.ForkedFrom, v.CreatedBy, v.UpdatedBy = p.Library.ForkedFrom, p.Library.CreatedBy, p.Library.UpdatedBy
	}
	return v
}

func codeLibraryDetail(r *http.Request, st process.PackStore, p *process.Pack, builtin bool) (CodeLibraryDetail, error) {
	data, err := process.PackYAML(p)
	if err != nil {
		return CodeLibraryDetail{}, err
	}
	digest := p.Digest()
	if !builtin {
		digest = codeLibraryStoredDigest(r, st, p.ID)
	}
	avail, def, err := codeLibraryUsage(r)
	if err != nil {
		return CodeLibraryDetail{}, err
	}
	return CodeLibraryDetail{Pack: p, YAML: string(data), View: codeLibraryView(r, p, builtin, digest, avail, def), Rules: process.RulesSummary(p)}, nil
}

func respondCodeLibraryDetail(w http.ResponseWriter, r *http.Request, st process.PackStore, p *process.Pack, builtin bool, status int) {
	d, err := codeLibraryDetail(r, st, p, builtin)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	respondJSON(w, status, d)
}

// CodeLibraryListHandler handles GET /api/code/processes.
func CodeLibraryListHandler(w http.ResponseWriter, r *http.Request) {
	st, ok := codeLibraryRequire(w, r)
	if !ok {
		return
	}
	avail, def, err := codeLibraryUsage(r)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := []CodeLibraryPackView{}
	for _, id := range codeStudioBuiltinIDs() {
		p, err := process.Builtin(id)
		if err != nil {
			continue
		}
		out = append(out, codeLibraryView(r, p, true, p.Digest(), avail, def))
	}
	ids, err := st.ListPacks(r.Context(), codeLibraryScope)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var lib []CodeLibraryPackView
	for _, id := range ids {
		p, err := process.StoreSource{Store: st, ScopeKey: codeLibraryScope}.Pack(r.Context(), id)
		if err != nil {
			// A pack that no longer parses is skipped rather than
			// failing the whole library.
			continue
		}
		lib = append(lib, codeLibraryView(r, p, false, codeLibraryStoredDigest(r, st, id), avail, def))
	}
	sort.SliceStable(lib, func(i, j int) bool {
		if lib[i].Name != lib[j].Name {
			return lib[i].Name < lib[j].Name
		}
		return lib[i].ID < lib[j].ID
	})
	respondJSON(w, http.StatusOK, map[string]any{"packs": append(out, lib...)})
}

// CodeLibraryGetHandler handles GET /api/code/processes/{pid}.
func CodeLibraryGetHandler(w http.ResponseWriter, r *http.Request) {
	st, ok := codeLibraryRequire(w, r)
	if !ok {
		return
	}
	p, builtin, ok := codeLibraryGet(w, r, st)
	if !ok {
		return
	}
	respondCodeLibraryDetail(w, r, st, p, builtin, http.StatusOK)
}

func codeLibraryGet(w http.ResponseWriter, r *http.Request, st process.PackStore) (*process.Pack, bool, bool) {
	p, builtin, err := codeLibraryLoad(r, st, mux.Vars(r)["pid"])
	if errors.Is(err, process.ErrUnknownPack) {
		respondError(w, http.StatusNotFound, "This process does not exist")
		return nil, false, false
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return nil, false, false
	}
	return p, builtin, true
}

// CodeLibraryYAMLHandler handles GET /api/code/processes/{pid}/yaml.
func CodeLibraryYAMLHandler(w http.ResponseWriter, r *http.Request) {
	st, ok := codeLibraryRequire(w, r)
	if !ok {
		return
	}
	p, _, ok := codeLibraryGet(w, r, st)
	if !ok {
		return
	}
	data, err := process.PackYAML(p)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/yaml")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", p.ID+".yaml"))
	_, _ = w.Write(data)
}

func codeLibraryCheckID(id string) error {
	switch {
	case !codePackIDRe.MatchString(id) || len(id) > codeLibraryIDMax:
		return fmt.Errorf("invalid id %q: use lowercase letters, digits, - and _ (at most %d characters)", id, codeLibraryIDMax)
	case codeIsBuiltinPack(id):
		return fmt.Errorf("id %q is reserved for a built-in process", id)
	}
	return nil
}

// CodeLibraryCreateHandler handles POST /api/code/processes: fork a process
// ({from}) or import one ({yaml}) under a new id.
func CodeLibraryCreateHandler(w http.ResponseWriter, r *http.Request) {
	st, ok := codeLibraryRequire(w, r)
	if !ok {
		return
	}
	var req codeLibraryCreateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, codeLibraryBodyMax)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	req.ID = strings.TrimSpace(req.ID)
	req.From = strings.TrimSpace(req.From)
	if (req.From == "") == (strings.TrimSpace(req.YAML) == "") {
		respondError(w, http.StatusBadRequest, "give either from (fork) or yaml (import)")
		return
	}
	if err := codeLibraryCheckID(req.ID); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	var p *process.Pack
	if req.From != "" {
		src, _, err := codeLibraryLoad(r, st, req.From)
		if errors.Is(err, process.ErrUnknownPack) {
			respondError(w, http.StatusBadRequest, fmt.Sprintf("unknown process %q", req.From))
			return
		}
		if err != nil {
			respondError(w, http.StatusInternalServerError, err.Error())
			return
		}
		p, err = process.ForkPack(src, req.ID, req.Name, req.Description)
		if err != nil {
			respondError(w, http.StatusBadRequest, err.Error())
			return
		}
	} else {
		parsed, err := process.ParsePack([]byte(req.YAML))
		if err != nil {
			respondError(w, http.StatusBadRequest, err.Error())
			return
		}
		p = parsed
		p.ID = req.ID
		if n := strings.TrimSpace(req.Name); n != "" {
			p.Name = n
		}
		if d := strings.TrimSpace(req.Description); d != "" {
			p.Description = d
		}
		if strings.TrimSpace(p.Version) == "" {
			p.Version = "1.0.0"
		}
		p.Library = &process.LibraryInfo{}
	}
	if err := codeLibraryCheckDelivery(p); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	user := effectiveUserID(r)
	p.Library.CreatedBy, p.Library.UpdatedBy = user, user
	if err := process.SavePack(r.Context(), st, codeLibraryScope, p, ""); err != nil {
		if errors.Is(err, process.ErrPackConflict) {
			respondError(w, http.StatusConflict, fmt.Sprintf("a process with id %q already exists", req.ID))
			return
		}
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	saved, _, err := codeLibraryLoad(r, st, p.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	respondCodeLibraryDetail(w, r, st, saved, false, http.StatusCreated)
}

// codeLibraryParseSubmitted parses a submitted pack (JSON or YAML) and
// validates it like a stored pack. Any client library block is dropped (the
// server owns it); a non-empty id replaces the submitted one before
// validation so error paths name the stored process.
func codeLibraryParseSubmitted(raw json.RawMessage, yamlText, id string) (*process.Pack, error) {
	hasJSON := len(raw) > 0 && string(raw) != "null"
	if hasJSON == (strings.TrimSpace(yamlText) != "") {
		return nil, errors.New("give either pack or yaml")
	}
	var p process.Pack
	if hasJSON {
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			return nil, fmt.Errorf("pack: %v", err)
		}
	} else {
		parsed, err := process.ParsePack([]byte(yamlText))
		if err != nil {
			return nil, err
		}
		p = *parsed
	}
	if id != "" {
		p.ID = id
	}
	p.Library = nil
	data, err := process.PackYAML(&p)
	if err != nil {
		return nil, err
	}
	return process.ParsePack(data)
}

// CodeLibraryUpdateHandler handles PUT /api/code/processes/{pid}.
func CodeLibraryUpdateHandler(w http.ResponseWriter, r *http.Request) {
	st, ok := codeLibraryRequire(w, r)
	if !ok {
		return
	}
	stored, builtin, ok := codeLibraryGet(w, r, st)
	if !ok {
		return
	}
	if builtin {
		respondError(w, http.StatusForbidden, codeLibraryReadOnly)
		return
	}
	if !codeLibraryEditable(r, stored, false) {
		respondError(w, http.StatusForbidden, codeLibraryNoEdit)
		return
	}
	var req codeLibraryUpdateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, codeLibraryBodyMax)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if strings.TrimSpace(req.Digest) == "" {
		respondError(w, http.StatusBadRequest, "digest is required")
		return
	}
	// The submitted id is ignored; the library metadata is the server's.
	next, err := codeLibraryParseSubmitted(req.Pack, req.YAML, stored.ID)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := codeLibraryCheckDelivery(next); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	lib := process.LibraryInfo{}
	if stored.Library != nil {
		lib = *stored.Library
	}
	lib.UpdatedBy = effectiveUserID(r)
	next.Library = &lib
	changed := process.ContentDigest(next) != process.ContentDigest(stored)
	if !changed && next.Version == stored.Version {
		// Nothing to save: keep the stored pack (and its digest) so other
		// open editors are not sent a needless conflict.
		if req.Digest != codeLibraryStoredDigest(r, st, stored.ID) {
			respondError(w, http.StatusConflict, "This process was changed by someone else; reload it")
			return
		}
		respondCodeLibraryDetail(w, r, st, stored, false, http.StatusOK)
		return
	}
	if changed && next.Version == stored.Version {
		next.Version = process.BumpVersion(stored.Version)
	}
	if err := process.SavePack(r.Context(), st, codeLibraryScope, next, req.Digest); err != nil {
		if errors.Is(err, process.ErrPackConflict) {
			respondError(w, http.StatusConflict, "This process was changed by someone else; reload it")
			return
		}
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	saved, _, err := codeLibraryLoad(r, st, stored.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	respondCodeLibraryDetail(w, r, st, saved, false, http.StatusOK)
}

// CodeLibraryValidateHandler handles POST /api/code/processes/_validate: a
// dry run that parses and validates a pack without saving it.
func CodeLibraryValidateHandler(w http.ResponseWriter, r *http.Request) {
	if _, ok := codeLibraryRequire(w, r); !ok {
		return
	}
	var req codeLibraryUpdateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, codeLibraryBodyMax)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	p, err := codeLibraryParseSubmitted(req.Pack, req.YAML, "")
	if err != nil {
		respondJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	data, err := process.PackYAML(p)
	if err != nil {
		respondJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "pack": p, "yaml": string(data), "rules": process.RulesSummary(p)})
}

// CodeLibraryDeleteHandler handles DELETE /api/code/processes/{pid}?digest=.
func CodeLibraryDeleteHandler(w http.ResponseWriter, r *http.Request) {
	st, ok := codeLibraryRequire(w, r)
	if !ok {
		return
	}
	stored, builtin, ok := codeLibraryGet(w, r, st)
	if !ok {
		return
	}
	if builtin {
		respondError(w, http.StatusForbidden, codeLibraryReadOnly)
		return
	}
	if !codeLibraryEditable(r, stored, false) {
		respondError(w, http.StatusForbidden, codeLibraryNoEdit)
		return
	}
	digest := strings.TrimSpace(r.URL.Query().Get("digest"))
	if digest == "" {
		respondError(w, http.StatusBadRequest, "digest is required")
		return
	}
	names, err := codeLibraryUsers(r, stored.ID)
	if err != nil {
		// Fail closed: a process is deleted only when it is known to be unused.
		respondError(w, http.StatusServiceUnavailable, "Could not check which projects use this process; try again")
		return
	}
	if len(names) > 0 {
		respondError(w, http.StatusConflict, "Used by "+strings.Join(names, ", ")+"; change those projects first")
		return
	}
	del, ok := st.(process.PackDeleter)
	if !ok {
		respondError(w, http.StatusNotImplemented, "this store cannot delete processes")
		return
	}
	switch err := del.DeletePack(r.Context(), codeLibraryScope, stored.ID, digest); {
	case errors.Is(err, process.ErrPackConflict):
		respondError(w, http.StatusConflict, "This process was changed by someone else; reload it")
	case errors.Is(err, process.ErrUnknownPack):
		respondError(w, http.StatusNotFound, "This process does not exist")
	case err != nil:
		respondError(w, http.StatusInternalServerError, err.Error())
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// codeLibraryUsers names the projects that offer (explicitly) or default to
// the process id. An error means the projects could not be listed.
func codeLibraryUsers(r *http.Request, id string) ([]string, error) {
	avail, def, err := codeLibraryUsage(r)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var names []string
	for _, ref := range append(append([]CodeLibraryProjectRef{}, avail[id]...), def[id]...) {
		if !seen[ref.ID] {
			seen[ref.ID] = true
			names = append(names, ref.Name)
		}
	}
	return names, nil
}

func codeProjectDisplayName(p *store.CodeProject) string {
	if p.Name != "" {
		return p.Name
	}
	return p.ID
}
