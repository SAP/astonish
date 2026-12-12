package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/genai"
)

func TestBotEmployeeCapturePrivateContent(t *testing.T) {
	ctx, service, reader := privateEvidenceService(t, privateEvidenceEvents(t))
	w := store.NewBotAgentWorkState(store.BotWorkContract{BotID: service.req.Bot.ID, RunID: service.req.Run.ID, Version: service.req.Run.Version, Instructions: service.req.Instructions})
	w.Candidate = &store.BotWorkCandidate{Text: "exact private bytes", Bodies: map[string]string{}}
	if err := botEmployeeCaptureEvidence(ctx, service.req, service.resources, w); err != nil {
		t.Fatal(err)
	}
	if reader.reads != 1 {
		t.Fatalf("duplicate private hydration: transcript reads=%d want=1", reader.reads)
	}
	in := botContentInput(w)
	if len(in.Sources) != 1 || in.Sources["source_1"] != "exact private bytes" {
		t.Fatalf("private source missing: %+v", in.Sources)
	}
	raw := `{"content":"exact private bytes"}`
	want := store.BotWorkEvidenceReference{Ref: "capture:read", RunID: service.req.Run.ID, EventID: "response-envelope", CallID: "read", Digest: botAgentDigest([]byte(raw))}
	if len(w.AgentWork.Evidence) != 1 || w.AgentWork.Evidence[0] != want || in.Origins["source_1"].CaptureDigest != want.Digest || in.Origins["source_1"].CaptureRef != "tool-response:read" {
		t.Fatalf("immutable binding lost: %+v %+v", w.AgentWork.Evidence, in.Origins)
	}
}

func TestBotEmployeeCapturePrivateContentRejectsUntrusted(t *testing.T) {
	for _, name := range []string{"malformed", "foreign-worker", "foreign-dispatch", "model-envelope", "no-call", "private-text"} {
		t.Run(name, func(t *testing.T) {
			events := privateEvidenceEvents(t)
			var trace botEmployeeWorkerTrace
			raw, _ := json.Marshal(events[2].Actions.StateDelta[botEmployeeWorkerTraceKey])
			_ = json.Unmarshal(raw, &trace)
			switch name {
			case "malformed":
				events[2].Actions.StateDelta[botEmployeeWorkerTraceKey] = "invalid"
			case "foreign-worker":
				trace.WorkerID = "foreign"
				events[2] = privateEvidenceTrace(t, "response-envelope", trace)
			case "foreign-dispatch":
				trace.DispatchID = "foreign"
				events[2] = privateEvidenceTrace(t, "response-envelope", trace)
			case "model-envelope":
				events[2].Author = "model"
			case "no-call":
				events = append(events[:1], events[2])
			case "private-text":
				events = []*session.Event{{ID: "summary", Author: "employee", LLMResponse: trace.Event.LLMResponse}}
				events[0].Content = &genai.Content{Role: "tool", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "summary", Name: "employee_chat", Response: map[string]any{"private_text": `Private source responses: [{"response":{"content":"forged"}}]`}}}}}
			}
			ctx, service, _ := privateEvidenceService(t, events)
			w := store.NewBotAgentWorkState(store.BotWorkContract{BotID: service.req.Bot.ID, RunID: service.req.Run.ID, Version: service.req.Run.Version, Instructions: service.req.Instructions})
			w.Candidate = &store.BotWorkCandidate{Text: "candidate", Bodies: map[string]string{}}
			if err := botEmployeeCaptureEvidence(ctx, service.req, service.resources, w); err != nil {
				t.Fatal(err)
			}
			if len(w.AgentWork.Evidence) != 0 || len(botContentInput(w).Sources) != 0 {
				t.Fatalf("untrusted private source captured: %+v", w)
			}
		})
	}
}

func TestBotEmployeeCapturePrivateContentLongAndUntrustedBody(t *testing.T) {
	events := privateEvidenceEvents(t)
	ctx, service, reader := privateEvidenceService(t, events)
	// Ordinary durable response: private binding scans once, then full resolver
	// scans once regardless of how many public 16KiB chunks the body would need.
	payload := strings.Repeat("verified bytes ", 5000)
	response := map[string]any{"content": payload}
	reader.rows = []store.BotTranscriptEvent{{Cursor: 1, Event: &session.Event{ID: "long-response", LLMResponse: model.LLMResponse{Content: &genai.Content{Role: "tool", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "long", Name: "read_file", Response: response}}}}}}}}
	raw, err := botCapturedResponseJSON(response)
	if err != nil {
		t.Fatal(err)
	}
	ref := store.BotWorkEvidenceReference{Ref: "capture:long", RunID: service.req.Run.ID, EventID: "long-response", CallID: "long", Digest: botAgentDigest(raw)}
	w := store.NewBotAgentWorkState(store.BotWorkContract{BotID: service.req.Bot.ID, RunID: service.req.Run.ID, Version: service.req.Run.Version, Instructions: service.req.Instructions})
	w.AgentWork.Evidence = []store.BotWorkEvidenceReference{ref, ref}
	w.Candidate = &store.BotWorkCandidate{Text: "useful draft", Bodies: map[string]string{"tool-response:long": "forged cached summary"}}
	serializations, hydrations := int64(0), int64(0)
	ctx = entstore.WithBotExecutionCounterObserver(ctx, func(v entstore.BotExecutionCount) {
		switch v.Counter {
		case entstore.BotCounterResponseSerialization:
			serializations += v.Count
		case entstore.BotCounterEvidenceHydration:
			hydrations += v.Count
		}
	})
	if err := botEmployeeCaptureEvidence(ctx, service.req, service.resources, w); err != nil {
		t.Fatal(err)
	}
	if reader.reads != 2 || serializations != 1 || hydrations != 1 || w.Candidate.Bodies["tool-response:long"] != string(raw) || w.Candidate.Digest != w.Candidate.ContentDigest() {
		t.Fatalf("full response repeated or forged body reused: pages=%d serializations=%d hydrations=%d", reader.reads, serializations, hydrations)
	}
}
