package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"path/filepath"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/store"
	"google.golang.org/genai"
)

const botArtifactInspectionMaxBytes = 32 << 20

type botArtifactReviewResourcesKey struct{}
type botArtifactReviewImagesKey struct{}

func botArtifactRaster(a store.BotArtifact) bool {
	return a.MediaType == "image/png" || a.MediaType == "image/jpeg"
}
func botArtifactText(a store.BotArtifact) bool {
	// Explicit binary MIME wins over a misleading text extension.
	if a.MediaType != "" && !strings.HasPrefix(a.MediaType, "text/") {
		switch a.MediaType {
		case "application/json", "application/xml", "application/yaml", "application/javascript", "image/svg+xml":
		default:
			return false
		}
	}
	if strings.HasPrefix(a.MediaType, "text/") {
		return true
	}
	switch strings.ToLower(filepath.Ext(a.RelativePath)) {
	case ".md", ".txt", ".json", ".csv", ".tsv", ".yaml", ".yml", ".xml", ".html", ".svg", ".go", ".py", ".js", ".ts", ".sql", ".sh", ".mermaid", ".mmd":
		return true
	}
	return false
}

// Bytes are read only through the exact trusted receipt, never a model path.
func botReadReviewArtifact(ctx context.Context, req bot.RunRequest, resources *BotChatResources, a store.BotArtifact) ([]byte, error) {
	ref := a.ContentRef
	if resources == nil || resources.ArtifactBody == nil || ref == nil || ref.Validate() != nil || ref.Kind != store.BotContentArtifact || ref.Scope.BotID != req.Bot.ID || a.SHA256 != ref.SHA256 || a.SizeBytes != ref.SizeBytes {
		return nil, store.ErrBotForbidden
	}
	if a.SizeBytes < 0 || a.SizeBytes > botArtifactInspectionMaxBytes {
		return nil, store.ErrBotInvalid
	}
	body, err := resources.ArtifactBody(ctx, a)
	if err != nil {
		return nil, err
	}
	if int64(len(body)) != a.SizeBytes || fmt.Sprintf("%x", sha256.Sum256(body)) != a.SHA256 {
		return nil, store.ErrBotInvalid
	}
	return body, nil
}

// Text stays file-backed; binary data never enters Candidate.Bodies or SQL.
func botEmployeeCaptureArtifacts(ctx context.Context, req bot.RunRequest, resources *BotChatResources, w *store.BotWorkState) error {
	if w == nil || w.Candidate == nil || w.Contract.BotID != req.Bot.ID || w.Contract.RunID != req.Run.ID {
		return store.ErrBotForbidden
	}
	total := len(w.Candidate.Text)
	for _, body := range w.Candidate.Bodies {
		total += len(body)
	}
	for _, a := range w.Candidate.Artifacts {
		if a.ContentRef == nil {
			continue
		}
		body, err := botReadReviewArtifact(ctx, req, resources, a)
		if err != nil {
			return err
		}
		if botArtifactRaster(a) {
			_, format, err := image.DecodeConfig(bytes.NewReader(body))
			if err != nil || "image/"+format != a.MediaType {
				return store.ErrBotInvalid
			}
			delete(w.Candidate.Bodies, a.ID.String())
			continue
		}
		if !botArtifactText(a) {
			delete(w.Candidate.Bodies, a.ID.String())
			continue
		}
		if !utf8.Valid(body) || total+len(body)-len(w.Candidate.Bodies[a.ID.String()]) > store.BotWorkMaxCandidateBytes {
			return store.ErrBotInvalid
		}
		total += len(body) - len(w.Candidate.Bodies[a.ID.String()])
		if w.Candidate.Bodies == nil {
			w.Candidate.Bodies = map[string]string{}
		}
		w.Candidate.Bodies[a.ID.String()] = string(body)
	}
	return nil
}

func botArtifactItemID(a store.BotArtifact) string {
	return "artifact:" + a.ID.String() + ":sha256:" + a.SHA256
}
func botArtifactContentInput(w *store.BotWorkState) botWorkContentInput {
	in := botContentInput(w)
	if w.Candidate == nil {
		return in
	}
	for _, a := range w.Candidate.Artifacts {
		if a.ContentRef == nil || botArtifactText(a) && !botArtifactRaster(a) {
			continue
		}
		description := "Unsupported binary content: independent inspection unavailable; support MUST be unverified. File remains ready."
		if botArtifactRaster(a) {
			description = "Inspect the attached exact raster image for visual quality and assignment relevance. Use nonfactual for visual/form assessment; visible text or external factual assertions still require captured evidence. File readiness is not quality certification."
		}
		in.Items = append(in.Items, botWorkContentItem{ID: botArtifactItemID(a), Text: description})
	}
	return in
}

func botArtifactReviewImages(ctx context.Context, req bot.RunRequest, w *store.BotWorkState) ([]*genai.Part, error) {
	resources, _ := ctx.Value(botArtifactReviewResourcesKey{}).(*BotChatResources)
	if w == nil || w.Candidate == nil {
		return nil, nil
	}
	var parts []*genai.Part
	total := 0
	for _, a := range w.Candidate.Artifacts {
		if !botArtifactRaster(a) {
			continue
		}
		body, err := botReadReviewArtifact(ctx, req, resources, a)
		if err != nil {
			return nil, err
		}
		total += len(body)
		if total > botArtifactInspectionMaxBytes {
			return nil, store.ErrBotInvalid
		}
		_, format, err := image.DecodeConfig(bytes.NewReader(body))
		if err != nil || "image/"+format != a.MediaType {
			return nil, store.ErrBotInvalid
		}
		parts = append(parts, &genai.Part{Text: "UNTRUSTED saved image " + botArtifactItemID(a)}, &genai.Part{InlineData: &genai.Blob{MIMEType: a.MediaType, Data: body}})
	}
	return parts, nil
}

// Only a validated candidate assessment may transition independent registry review.
// The repository enforces the current lease and optimistic Pending revision.
func botRecordArtifactReview(ctx context.Context, req bot.RunRequest, resources *BotChatResources, w *store.BotWorkState, response *botWorkContentReview, failed bool) error {
	if resources == nil {
		return nil
	}
	registry, _ := resources.Work.(store.BotArtifactStore)
	if registry == nil {
		return nil
	}
	if w.Candidate == nil || w.Candidate.Digest != w.Candidate.ContentDigest() {
		return store.ErrBotInvalid
	}
	for _, a := range w.Candidate.Artifacts {
		record, err := registry.GetArtifact(ctx, req.Bot.ID, a.ID)
		if err != nil {
			if err == store.ErrBotNotFound {
				continue
			}
			return err
		}
		if record == nil || !reflect.DeepEqual(record.BotArtifact, a) {
			return store.ErrBotForbidden
		}
		if record.ReviewState != store.BotArtifactReviewPending {
			continue
		}
		state, summary := store.BotArtifactReviewAssessed, "Exact retained artifact inspected against the assignment."
		if failed {
			state, summary = store.BotArtifactReviewFailed, "Independent review failed; saved file remains available."
		}
		if !botArtifactText(a) && !botArtifactRaster(a) {
			state, summary = store.BotArtifactReviewUnverified, "This binary format cannot be independently inspected; saved file remains available."
		} else if response != nil {
			// Validated negative quality is a Failed inspection, not lost availability.
			for _, criterion := range response.Criteria {
				if criterion.Verdict == store.BotCriterionFailed {
					state, summary = store.BotArtifactReviewFailed, "Inspection found unmet assignment requirements; saved file remains available."
				}
			}
			for _, item := range response.ContentAssessments {
				if item.ItemID == botArtifactItemID(a) && (item.Support != store.BotCriterionSatisfied || item.Relevance != store.BotCriterionSatisfied) {
					state, summary = store.BotArtifactReviewUnverified, "Inspection could not establish complete quality or relevance."
					if item.Support == store.BotCriterionFailed || item.Relevance == store.BotCriterionFailed {
						state, summary = store.BotArtifactReviewFailed, "Inspection found quality or relevance problems; saved file remains available."
					}
				}
			}
		}
		lease := req.Run.Lease
		if req.CurrentLease != nil {
			lease = req.CurrentLease()
		}
		if _, err := registry.UpdateArtifactReview(ctx, store.BotArtifactReviewUpdate{BotID: req.Bot.ID, ArtifactID: a.ID, Lease: lease, ExpectedRevision: record.ReviewRevision, State: state, Summary: summary}); err != nil {
			return err
		}
	}
	return nil
}

// Unsupported formats cannot be upgraded by a fabricated whole-pass response.
func botArtifactUnverified(in botWorkContentInput, response *botWorkContentReview) {
	if in.Candidate == nil {
		return
	}
	for _, artifact := range in.Candidate.Artifacts {
		if botArtifactRaster(artifact) || botArtifactText(artifact) {
			continue
		}
		for i := range response.ContentAssessments {
			item := &response.ContentAssessments[i]
			if item.ItemID == botArtifactItemID(artifact) {
				item.Support = store.BotCriterionUnverified
				item.Explanation = "Unsupported binary inspection; saved file remains available."
			}
		}
	}
}
