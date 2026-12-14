package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	botdomain "github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/memory"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

// botDocumentFiles resolves existing retained files only; it never provisions Home.
// Scope has already been authenticated and validated by botRequestStore.
func botDocumentFiles(r *http.Request) (store.BotFiles, error) {
	svc := store.FromContext(r.Context())
	if svc == nil || svc.BotFilesFactory == nil {
		return nil, store.ErrBotUnsupported
	}
	scope := store.BotScopePersonal
	if r.URL.Query().Get("scope") == string(store.BotScopeTeam) {
		scope = store.BotScopeTeam
	}
	return svc.BotFilesFactory(r.Context(), svc, scope)
}

func BotKnowledgeRetentionHandler(w http.ResponseWriter, r *http.Request) {
	repo, _, ok := botRequestStore(w, r)
	if !ok {
		return
	}
	id, ok := botPathID(w, r)
	if !ok {
		return
	}
	capability, ok := repo.(store.BotKnowledgeRetentionReviewStore)
	if !ok {
		botHTTPError(w, store.ErrBotUnsupported)
		return
	}
	limit, ok := botMemoryInt(w, r, "limit", 50, 1, 100)
	if !ok {
		return
	}
	q := store.BotKnowledgeRetentionQuery{Limit: limit}
	if text := r.URL.Query().Get("after_id"); text != "" {
		var err error
		q.AfterID, err = uuid.Parse(text)
		if err != nil {
			botHTTPError(w, store.ErrBotInvalid)
			return
		}
		q.AfterSequence, err = strconv.ParseInt(r.URL.Query().Get("after_sequence"), 10, 64)
		if err != nil {
			botHTTPError(w, store.ErrBotInvalid)
			return
		}
	}
	if q.Validate() != nil {
		botHTTPError(w, store.ErrBotInvalid)
		return
	}
	page, err := capability.ListBotKnowledgeRetention(r.Context(), id, q)
	if err != nil {
		botHTTPError(w, err)
		return
	}
	availability, err := evaluateBotKnowledgeAvailability(r, repo, id)
	if err != nil {
		botHTTPError(w, err)
		return
	}
	botWriteJSON(w, http.StatusOK, struct {
		*store.BotKnowledgeRetentionPage
		Availability botKnowledgeAvailability `json:"availability"`
	}{page, availability})
}

const (
	botKnowledgeAvailable   = "available"
	botKnowledgeEmpty       = "empty"
	botKnowledgeDegraded    = "degraded"
	botKnowledgeUnsupported = "unsupported"
)

type botKnowledgeAvailability struct {
	Status      string    `json:"status"`
	EvaluatedAt time.Time `json:"evaluated_at"`
	Category    string    `json:"category,omitempty"`
}

// This is a read-only operational check, not semantic validation or usage evidence.
// Home resolution/recovery must finish before ReadCommitted's root transaction.
func evaluateBotKnowledgeAvailability(r *http.Request, repo store.BotStore, id store.BotID) (botKnowledgeAvailability, error) {
	out := botKnowledgeAvailability{Status: botKnowledgeUnsupported}
	var projection store.BotKnowledgeRecallProjection
	files, err := botDocumentFiles(r)
	if err == nil {
		if reader, ok := files.(interface {
			ReadCommitted(context.Context, store.BotID) (store.BotKnowledgeRecallProjection, error)
		}); ok {
			projection, err = reader.ReadCommitted(r.Context(), id)
		} else {
			err = store.ErrBotUnsupported
		}
	}
	out.EvaluatedAt = time.Now().UTC()
	if r.Context().Err() != nil {
		return out, r.Context().Err()
	}
	switch {
	case err == nil:
		out.Status = botKnowledgeAvailable
		if len(projection.Files) == 0 {
			out.Status = botKnowledgeEmpty
		}
	case errors.Is(err, store.ErrBotForbidden), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return out, err
	case errors.Is(err, store.ErrBotUnsupported):
		out.Category = "unsupported"
	default:
		out.Status = botKnowledgeDegraded
		out.Category = "storage_unavailable"
		if errors.Is(err, store.ErrBotKnowledgeRecallInconsistent) {
			out.Category = "inconsistent"
		}
		if errors.Is(err, store.ErrBotKnowledgeRecallTooLarge) {
			out.Category = "capacity"
		}
	}
	return out, nil
}
func BotKnowledgeRetentionUpdateHandler(w http.ResponseWriter, r *http.Request) {
	repo, _, ok := botRequestStore(w, r)
	if !ok {
		return
	}
	id, ok := botPathID(w, r)
	if !ok {
		return
	}
	capability, ok := repo.(store.BotKnowledgeRetentionReviewStore)
	if !ok {
		botHTTPError(w, store.ErrBotUnsupported)
		return
	}
	var q store.BotKnowledgeRetentionUpdate
	if !botDecodeRequest(w, r, &q) {
		return
	}
	redactor, err := botFilePreviewRedactor(r)
	if err != nil {
		botHTTPError(w, err)
		return
	}
	if err := capability.UpdateBotKnowledgeRetention(credentials.WithRedactor(r.Context(), redactor), id, q); err != nil {
		botHTTPError(w, err)
		return
	}
	botWriteJSON(w, http.StatusOK, struct {
		Updated bool `json:"updated"`
	}{true})
}
func BotKnowledgeRetentionRestoreHandler(w http.ResponseWriter, r *http.Request) {
	repo, _, ok := botRequestStore(w, r)
	if !ok {
		return
	}
	id, ok := botPathID(w, r)
	if !ok {
		return
	}
	capability, ok := repo.(store.BotKnowledgeRetirementRestoreStore)
	if !ok {
		botHTTPError(w, store.ErrBotUnsupported)
		return
	}
	var q store.BotKnowledgeRetirementRestore
	if !botDecodeRequest(w, r, &q) {
		return
	}
	if q.Validate() != nil {
		botHTTPError(w, store.ErrBotInvalid)
		return
	}
	// Resolve the production request-scoped adapter before any durable queue write.
	files, err := botDocumentFiles(r)
	if err != nil {
		botHTTPError(w, err)
		return
	}
	publisher, ok := files.(store.BotKnowledgeCommittedPublisher)
	if !ok {
		botHTTPError(w, store.ErrBotUnsupported)
		return
	}
	redactor, err := botFilePreviewRedactor(r)
	if err != nil {
		botHTTPError(w, err)
		return
	}
	ctx := credentials.WithRedactor(r.Context(), redactor)
	result, err := capability.RestoreBotKnowledgeRetirement(ctx, id, q, publisher)
	if err != nil {
		botHTTPError(w, err)
		return
	}
	botWriteJSON(w, http.StatusOK, result)
}

func registerBotDocumentRoutes(router *mux.Router) {
	router.HandleFunc("/api/studio/bots/{botID}/knowledge-retention/restore", BotKnowledgeRetentionRestoreHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/studio/bots/{botID}/knowledge-retention", BotKnowledgeRetentionHandler).Methods(http.MethodGet)
	router.HandleFunc("/api/studio/bots/{botID}/knowledge-retention", BotKnowledgeRetentionUpdateHandler).Methods(http.MethodPut)
	router.HandleFunc("/api/studio/bots/{botID}/documents/{document:.*}/ingest", BotDocumentIngestHandler).Methods(http.MethodPost)
	router.HandleFunc("/api/studio/bots/{botID}/documents", BotDocumentsHandler).Methods(http.MethodGet)
	router.HandleFunc("/api/studio/bots/{botID}/documents/{document:.*}", BotDocumentEditHandler).Methods(http.MethodPut)
	router.HandleFunc("/api/studio/bots/{botID}/memory-health", BotMemoryHealthHandler).Methods(http.MethodGet)
	router.HandleFunc("/api/studio/bots/{botID}/memory-health/consolidate", BotMemoryConsolidateHandler).Methods(http.MethodPost)
}

func BotDocumentsHandler(w http.ResponseWriter, r *http.Request) {
	repo, _, ok := botRequestStore(w, r)
	if !ok {
		return
	}
	id, ok := botPathID(w, r)
	if !ok {
		return
	}
	var version int64
	if values, exists := r.URL.Query()["version"]; exists {
		if len(values) != 1 {
			botHTTPError(w, store.ErrBotInvalid)
			return
		}
		var err error
		version, err = strconv.ParseInt(values[0], 10, 64)
		if err != nil || version < 1 {
			botHTTPError(w, store.ErrBotInvalid)
			return
		}
	}
	files, err := botDocumentFiles(r)
	if err != nil {
		botHTTPError(w, err)
		return
	}
	documents, err := botdomain.NewDocuments(repo, files)
	if err != nil {
		botHTTPError(w, err)
		return
	}
	projection, err := documents.LoadMapped(r.Context(), id, version, nil)
	if err != nil {
		botHTTPError(w, err)
		return
	}
	// bootstrap_prompt is read-only transparency: the exact bounded bootstrap
	// text the runtime injects, rendered by the same formatter. It confers no
	// authority.
	botWriteJSON(w, http.StatusOK, struct {
		*botdomain.DocumentProjection
		BootstrapPrompt string `json:"bootstrap_prompt"`
	}{projection, agent.BotDocumentsPrompt(projection.Documents)})
}

type botDocumentEditDTO struct {
	ExpectedSourceVersion string  `json:"expected_source_version"`
	Content               *string `json:"content"`
}

// A plain owner save of the Bot-owned IDENTITY.md: compare-and-swap on the
// file digest, no reason, confirmation or configuration version.
func BotDocumentEditHandler(w http.ResponseWriter, r *http.Request) {
	repo, _, ok := botRequestStore(w, r)
	if !ok {
		return
	}
	id, ok := botPathID(w, r)
	if !ok {
		return
	}
	var q botDocumentEditDTO
	if !botDecodeRequest(w, r, &q) {
		return
	}
	if q.Content == nil {
		botHTTPError(w, store.ErrBotInvalid)
		return
	}
	files, err := botDocumentFiles(r)
	if err != nil {
		botHTTPError(w, err)
		return
	}
	// The owner's plain save commits under an edit fence that re-reads the live
	// Bot and requires the exact registered Home and owner. Digest CAS orders it
	// against concurrent Bot writes; no run lease or configuration is involved.
	if owned, ok := files.(interface {
		WithOwnerFileCommit(func(context.Context, store.BotHomeBinding, func() error) error) store.BotFiles
	}); ok {
		files = owned.WithOwnerFileCommit(func(c context.Context, home store.BotHomeBinding, commit func() error) error {
			b, err := repo.Get(c, id)
			if err != nil {
				return err
			}
			p, ok := execution.PrincipalFromContext(c)
			if b == nil || b.Home != home || !ok || p.Subject != b.OwnerID.String() {
				return store.ErrBotConflict
			}
			return commit()
		})
	}
	documents, err := botdomain.NewDocuments(repo, files)
	if err != nil {
		botHTTPError(w, err)
		return
	}
	ack, err := documents.Edit(r.Context(), botdomain.DocumentEdit{BotID: id, Name: botdomain.DocumentName(mux.Vars(r)["document"]), Content: *q.Content, ExpectedSourceVersion: q.ExpectedSourceVersion})
	if err != nil {
		botHTTPError(w, err)
		return
	}
	botWriteJSON(w, http.StatusOK, ack)
}

// BotMemoryHealthHandler reuses the existing evaluator only AFTER Bot prefiltering.
// Recommendations are review-only and never grant rights or delete raw evidence.
func BotMemoryHealthHandler(w http.ResponseWriter, r *http.Request) {
	service, ok := botRequestMemory(w, r)
	if !ok {
		return
	}
	limit, ok := botMemoryInt(w, r, "limit", 500, 1, 2000)
	if !ok {
		return
	}
	health, err := botdomain.NewMemoryHealth(service)
	if err != nil {
		botHTTPError(w, err)
		return
	}
	snapshot, err := health.Snapshot(r.Context(), limit)
	if err != nil {
		botHTTPError(w, err)
		return
	}
	report := BuildMemoryHealth(BuildMemoryMap(snapshot.Records), false, snapshot.EvaluatedAt)
	scope := string(store.BotScopePersonal)
	if r.URL.Query().Get("scope") != "" {
		scope = r.URL.Query().Get("scope")
	}
	// The generic evaluator can propose promotion and raw-source cleanup. Those
	// are not permitted through the Bot adapter; source rows remain authoritative.
	allowedMemory := map[string]bool{}
	allowedSession := map[string]bool{}
	for _, row := range snapshot.Records {
		allowedMemory[row.ID] = true
		allowedSession[row.SessionID] = true
	}
	for i := range report.Recommendations {
		recommendation := &report.Recommendations[i]
		recommendation.TargetScope = scope
		recommendation.Card.Scope = scope
		recommendation.Card.Status = memory.ScenarioCardStatusDraft
		recommendation.Card.LastVerifiedAt = ""
		recommendation.Card.SourceMemoryIDs = botHealthKnownIDs(recommendation.Card.SourceMemoryIDs, allowedMemory)
		recommendation.Card.SourceSessionIDs = botHealthKnownIDs(recommendation.Card.SourceSessionIDs, allowedSession)
		recommendation.MemoryIDs = botHealthKnownIDs(recommendation.MemoryIDs, allowedMemory)
		recommendation.DuplicateCardIDs = botHealthKnownIDs(recommendation.DuplicateCardIDs, allowedMemory)
		recommendation.Description = "Review this scoped consolidation suggestion. Applying requires a separate explicitly confirmed proposal with source fingerprints; original evidence is retained."
	}
	report.Generated = true
	botWriteJSON(w, http.StatusOK, struct {
		BotID          store.BotID               `json:"bot_id"`
		Scope          string                    `json:"scope"`
		Snapshot       *botdomain.MemorySnapshot `json:"snapshot"`
		ReviewOnly     bool                      `json:"review_only"`
		ApplySupported bool                      `json:"apply_supported"`
		Health         MemoryHealthResponse      `json:"health"`
	}{BotID: mustBotHealthID(r), Scope: scope, Snapshot: snapshot, ReviewOnly: true, ApplySupported: true, Health: report})
}

func botHealthKnownIDs(ids []string, allowed map[string]bool) []string {
	result := []string{}
	for _, id := range ids {
		if allowed[id] {
			result = append(result, id)
		}
	}
	return result
}

func mustBotHealthID(r *http.Request) store.BotID {
	id, _ := uuid.Parse(mux.Vars(r)["botID"])
	return id
}

// Consolidation and document ingest share one explicit, atomic reviewed operation.
// Neither endpoint executes a model recommendation or imports Markdown authority.
func BotMemoryConsolidateHandler(w http.ResponseWriter, r *http.Request) {
	applyBotMemoryReview(w, r, store.BotMemoryReviewConsolidate, "")
}
func BotDocumentIngestHandler(w http.ResponseWriter, r *http.Request) {
	applyBotMemoryReview(w, r, store.BotMemoryReviewDocument, mux.Vars(r)["document"])
}
func applyBotMemoryReview(w http.ResponseWriter, r *http.Request, kind store.BotMemoryReviewKind, document string) {
	service, ok := botRequestMemory(w, r)
	if !ok {
		return
	}
	var q store.BotMemoryReview
	if !botDecodeRequest(w, r, &q) {
		return
	}
	if (q.Kind != "" && q.Kind != kind) || (q.Document != "" && q.Document != document) {
		botHTTPError(w, store.ErrBotInvalid)
		return
	}
	q.Kind = kind
	q.Document = document
	receipt, err := service.ApplyReviewed(r.Context(), q)
	if err != nil {
		botHTTPError(w, err)
		return
	}
	botWriteJSON(w, http.StatusOK, receipt)
}
