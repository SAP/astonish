package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"iter"
	"reflect"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

func TestBotArtifactImageReviewExactBytesAndCorrection(t *testing.T) {
	for _, mode := range []string{"initial", "jpeg", "correction", "corrupt", "forged", "pdf", "video"} {
		t.Run(mode, func(t *testing.T) {
			ctx, req, _ := botChatTestRequest(t)
			var buf bytes.Buffer
			if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 3, 4))); err != nil {
				t.Fatal(err)
			}
			data := buf.Bytes()
			media, path := "image/png", "image.png"
			if mode == "jpeg" {
				buf.Reset()
				if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 3, 4)), nil); err != nil {
					t.Fatal(err)
				}
				data, media, path = buf.Bytes(), "image/jpeg", "image.jpg"
			}
			if mode == "pdf" {
				data, media, path = []byte("%PDF-1.7 unsupported"), "application/pdf", "report.pdf"
			}
			if mode == "video" {
				data, media, path = []byte("video binary"), "video/mp4", "recording.mp4"
			}
			ref := store.BotContentRef{Format: store.BotContentFormatVersion, Scope: store.BotContentScope{BotID: req.Bot.ID, OwnerID: req.Bot.OwnerID.String()}, Kind: store.BotContentArtifact, Key: "content-v1/artifact-1-review", Revision: 1, SizeBytes: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
			a := store.BotArtifact{ID: req.Run.ID, HomeID: uuid.New(), Title: "Saved image", RelativePath: path, MediaType: media, ContentRef: &ref, SizeBytes: ref.SizeBytes, SHA256: ref.SHA256}
			resources := &BotChatResources{ArtifactBody: func(_ context.Context, got store.BotArtifact) ([]byte, error) {
				if !reflect.DeepEqual(got, a) || mode == "forged" {
					return nil, store.ErrBotForbidden
				}
				if mode == "corrupt" {
					return []byte("corrupt"), nil
				}
				return data, nil
			}}
			w := store.NewBotAgentWorkState(store.BotWorkContract{BotID: req.Bot.ID, RunID: req.Run.ID, Version: 1, Instructions: "Provide a screenshot"})
			w.EmployeeReviewPolicy = store.BotEmployeeReviewEvidenceBoundV1
			w.Criteria = botEmployeeReviewCriteria(w)
			w.Candidate = &store.BotWorkCandidate{Revision: 1, EventID: "final", Text: "Saved", Artifacts: []store.BotArtifact{a}}
			if err := botEmployeeCaptureArtifacts(ctx, req, resources, w); err != nil {
				if mode == "corrupt" || mode == "forged" {
					return
				}
				t.Fatal(err)
			}
			if len(w.Candidate.Bodies) != 0 {
				t.Fatal("binary entered candidate bodies")
			}
			w.Candidate.Digest = w.Candidate.ContentDigest()
			if err := w.Validate(); err != nil {
				t.Fatal(err)
			}
			ctx = context.WithValue(ctx, botArtifactReviewResourcesKey{}, resources)
			calls := 0
			llm := &agentCheckModel{run: func(_ context.Context, q *model.LLMRequest) iter.Seq2[*model.LLMResponse, error] {
				return func(yield func(*model.LLMResponse, error) bool) {
					calls++
					var in botWorkContentInput
					if err := json.Unmarshal([]byte(q.Contents[0].Parts[0].Text), &in); err != nil {
						t.Fatal(err)
					}
					images := 0
					for _, part := range q.Contents[0].Parts {
						if part.InlineData != nil {
							images++
							if !bytes.Equal(part.InlineData.Data, data) || part.InlineData.MIMEType != media {
								t.Fatal("image bytes changed")
							}
						}
					}
					if (media == "image/png" || media == "image/jpeg") && images != 1 || (media != "image/png" && media != "image/jpeg") && images != 0 {
						t.Fatal("wrong image count")
					}
					if mode == "correction" && calls == 1 {
						yield(&model.LLMResponse{Content: genai.NewContentFromText("{", "model")}, nil)
						return
					}
					r := botEmployeeAssessment{BotEmployeeRepairFeedback: BotEmployeeRepairFeedback{Kind: botEmployeeRepairNone}}
					r.CandidateDigest = in.Candidate.Digest
					r.Criteria = []store.BotCriterionAssessment{{CriterionID: in.Criteria[0].ID, Verdict: store.BotCriterionSatisfied, Method: store.BotAssessmentModel, EvidenceRefs: []string{"candidate:" + in.Candidate.Digest}, Explanation: "Visual assignment met"}}
					for _, item := range in.Items {
						r.ContentAssessments = append(r.ContentAssessments, botWorkContentAssessment{ItemID: item.ID, ClaimType: botContentNonfactual, Relevance: store.BotCriterionSatisfied, Support: store.BotCriterionSatisfied, Explanation: "Visual inspection"})
					}
					raw, _ := json.Marshal(r)
					yield(&model.LLMResponse{Content: genai.NewContentFromText(string(raw), "model")}, nil)
				}
			}}
			review, _, err := reviewBotEmployeeCandidate(ctx, req, llm, w, &store.BotUsage{})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "correction" && calls != 2 {
				t.Fatal("correction did not carry exact input")
			}
			if mode == "pdf" || mode == "video" {
				if review.Criteria[0].Verdict == store.BotCriterionSatisfied {
					t.Fatal("unsupported binary certified")
				}
			}
			if !reflect.DeepEqual(w.Candidate.Artifacts[0], a) {
				t.Fatal("review changed ready identity")
			}
		})
	}
}

type imageReviewRegistry struct {
	store.BotWorkStore
	store.BotArtifactStore
	record  store.BotArtifactRecord
	lease   store.BotLease
	updates int
}

func (r *imageReviewRegistry) GetArtifact(context.Context, store.BotID, uuid.UUID) (*store.BotArtifactRecord, error) {
	copy := r.record
	return &copy, nil
}
func (r *imageReviewRegistry) UpdateArtifactReview(_ context.Context, q store.BotArtifactReviewUpdate) (*store.BotArtifactRecord, error) {
	if q.Lease != r.lease {
		return nil, store.ErrBotConflict
	}
	if q.ExpectedRevision != r.record.ReviewRevision {
		return nil, store.ErrBotConflict
	}
	r.updates++
	r.record.ReviewState = q.State
	r.record.ReviewRevision++
	return &r.record, nil
}

func TestBotArtifactImageReviewStatusPreservesReadiness(t *testing.T) {
	ctx, req, _ := botChatTestRequest(t)
	for _, state := range []store.BotArtifactReviewState{store.BotArtifactReviewAssessed, store.BotArtifactReviewFailed, store.BotArtifactReviewUnverified} {
		a := store.BotArtifact{ID: req.Run.ID, MediaType: "image/png", SHA256: "digest"}
		if state == store.BotArtifactReviewUnverified {
			a.MediaType = "application/pdf"
		}
		registry := &imageReviewRegistry{record: store.BotArtifactRecord{BotArtifact: a, ReviewState: store.BotArtifactReviewPending, ReviewRevision: 1, Sequence: 42}, lease: req.Run.Lease}
		resources := &BotChatResources{Work: registry}
		w := &store.BotWorkState{Candidate: &store.BotWorkCandidate{Artifacts: []store.BotArtifact{a}}}
		w.Candidate.Digest = w.Candidate.ContentDigest()
		if err := botRecordArtifactReview(ctx, req, resources, w, nil, state == store.BotArtifactReviewFailed); err != nil {
			t.Fatal(err)
		}
		if registry.updates != 1 || registry.record.ReviewState != state || registry.record.Sequence != 42 || !reflect.DeepEqual(registry.record.BotArtifact, a) {
			t.Fatal("review altered readiness or identity")
		}
		// A superseding artifact must not mutate the old revision's immutable receipt.
		revised := a
		revised.ID = uuid.New()
		revised.SHA256 = "revised-digest"
		registry.record.BotArtifact = revised
		registry.record.SupersedesID = &a.ID
		registry.record.ReviewState = store.BotArtifactReviewPending
		original := w.Candidate.Artifacts[0]
		w.Candidate.Artifacts = []store.BotArtifact{revised}
		w.Candidate.Digest = w.Candidate.ContentDigest()
		current := req.Run.Lease
		current.Fence++
		registry.lease = current
		renewed := req
		renewed.CurrentLease = func() store.BotLease { return current }
		if err := botRecordArtifactReview(ctx, renewed, resources, w, nil, false); err != nil {
			t.Fatal(err)
		}
		if original.ID == registry.record.ID || original.SHA256 != a.SHA256 || *registry.record.SupersedesID != a.ID {
			t.Fatal("revision identity overwritten")
		}
		registry.record.ReviewState = store.BotArtifactReviewPending
		if botRecordArtifactReview(ctx, req, resources, w, nil, true) == nil {
			t.Fatal("stale lease accepted")
		}
		w.Candidate.Digest = "forged"
		if botRecordArtifactReview(ctx, req, resources, w, nil, true) == nil {
			t.Fatal("forged digest accepted")
		}
	}
}
