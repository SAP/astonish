package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"iter"
	"strings"
	"sync"
	"testing"

	astonishsession "github.com/SAP/astonish/pkg/session"
	adkagent "google.golang.org/adk/agent"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/genai"
)

var testImageBytes = []byte{0x89, 'P', 'N', 'G', 1, 2, 3}

func testModelImageOutput() map[string]any {
	return map[string]any{
		"note": "ok",
		modelImagesKey: []any{map[string]any{
			"mime": "image/png",
			"data": base64.StdEncoding.EncodeToString(testImageBytes),
		}},
	}
}

func TestModelImagesKeyMatchesToolsPackage(t *testing.T) {
	// pkg/tools.ModelImagesKey is "model_images"; the agent cannot import it.
	if modelImagesKey != "model_images" {
		t.Fatalf("modelImagesKey = %q", modelImagesKey)
	}
}

func TestTakeModelImagesStripsBytes(t *testing.T) {
	out := testModelImageOutput()
	stripped, imgs := takeModelImages(out)
	if len(imgs) != 1 || imgs[0].mime != "image/png" || string(imgs[0].data) != string(testImageBytes) {
		t.Fatalf("images = %+v", imgs)
	}
	placeholder, _ := stripped[modelImagesKey].(string)
	if placeholder != fmt.Sprintf(modelImagesAttachedNote, 1) {
		t.Fatalf("placeholder = %q", placeholder)
	}
	if _, isString := out[modelImagesKey].(string); isString {
		t.Fatal("original output was mutated")
	}
	wire, _ := json.Marshal(stripped)
	if strings.Contains(string(wire), base64.StdEncoding.EncodeToString(testImageBytes)) {
		t.Fatalf("stripped output still has base64: %s", wire)
	}

	// Typed slices from in-process callers decode too.
	typed := map[string]any{modelImagesKey: []struct {
		MIME string `json:"mime"`
		Data string `json:"data"`
	}{{MIME: "image/jpeg", Data: base64.StdEncoding.EncodeToString([]byte{9})}, {MIME: "text/plain", Data: "eA=="}}}
	if _, imgs := takeModelImages(typed); len(imgs) != 1 || imgs[0].mime != "image/jpeg" {
		t.Fatalf("typed images = %+v", imgs)
	}

	// No field: unchanged map.
	plain := map[string]any{"a": 1}
	if got, imgs := takeModelImages(plain); imgs != nil || len(got) != 1 {
		t.Fatalf("plain output changed: %v %v", got, imgs)
	}
}

func imageResponseContent(id string) *genai.Content {
	stripped, _ := takeModelImages(testModelImageOutput())
	return &genai.Content{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: id, Name: "view_image", Response: stripped}}}}
}

// TestAttachToolImagesStableAcrossCalls: every image stays attached to its own
// result for the whole turn, so each model call's request starts with the
// previous call's request unchanged (the prompt cache stays valid).
func TestAttachToolImagesStableAcrossCalls(t *testing.T) {
	ring := &modelImageRing{}
	var contents []*genai.Content
	var previous []*genai.Content
	for i := 0; i < 12; i++ {
		id := fmt.Sprintf("call%d", i)
		stripped := stripModelImages(id, ring, testModelImageOutput())
		contents = append(contents, &genai.Content{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: id, Name: "view_image", Response: stripped}}}})
		got := attachToolImages(contents, ring)
		for j := range previous {
			was, _ := json.Marshal(previous[j])
			now, _ := json.Marshal(got[j])
			if string(was) != string(now) {
				t.Fatalf("call %d changed earlier result %d", i, j)
			}
		}
		for j, c := range got {
			if fr := c.Parts[0].FunctionResponse; len(fr.Parts) != 1 || fr.Parts[0].InlineData == nil {
				t.Fatalf("call %d: result %d lost its image", i, j)
			}
		}
		previous = got
	}
}

// TestModelImageBudgetNeverTouchesEarlierResults: once the turn's budget is
// spent, a new result is stored with a budget note and gets no image, while
// every earlier result keeps its images and its note.
func TestModelImageBudgetNeverTouchesEarlierResults(t *testing.T) {
	ring := &modelImageRing{}
	var contents []*genai.Content
	for i := 0; i < maxTurnModelImages+3; i++ {
		id := fmt.Sprintf("call%d", i)
		stripped := stripModelImages(id, ring, testModelImageOutput())
		contents = append(contents, &genai.Content{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: id, Name: "view_image", Response: stripped}}}})
	}
	got := attachToolImages(contents, ring)
	for i, c := range got {
		fr := c.Parts[0].FunctionResponse
		note, _ := fr.Response[modelImagesKey].(string)
		if i < maxTurnModelImages {
			if len(fr.Parts) != 1 || note != fmt.Sprintf(modelImagesAttachedNote, 1) {
				t.Fatalf("result %d: parts %d note %q", i, len(fr.Parts), note)
			}
			continue
		}
		if len(fr.Parts) != 0 || !strings.Contains(note, "0 of 1 image(s) attached") {
			t.Fatalf("over-budget result %d: parts %d note %q", i, len(fr.Parts), note)
		}
	}
	if strings.Contains(modelImagesBudgetNote, "call view_image again") {
		t.Fatal("budget note must not invite a re-view")
	}
}

func TestAttachToolImagesDoesNotMutateHistory(t *testing.T) {
	ring := &modelImageRing{}
	ring.put("a", []modelImage{{mime: "image/png", data: testImageBytes}})
	four := make([]modelImage, 4)
	for i := range four {
		four[i] = modelImage{mime: "image/png", data: testImageBytes}
	}
	ring.put("b", four)
	original := []*genai.Content{imageResponseContent("a"), imageResponseContent("b"), genai.NewContentFromText("hi", genai.RoleUser)}
	before, _ := json.Marshal(original)
	got := attachToolImages(original, ring)
	after, _ := json.Marshal(original)
	if string(before) != string(after) {
		t.Fatal("history was mutated")
	}
	if got[0] == original[0] || got[1] == original[1] || got[2] != original[2] {
		t.Fatal("only changed contents should be copied")
	}
	if len(got[1].Parts[0].FunctionResponse.Parts) != 4 || len(got[0].Parts[0].FunctionResponse.Parts) != 1 {
		t.Fatal("every result should keep its own images")
	}
	// No images: same slice back.
	plain := []*genai.Content{genai.NewContentFromText("x", genai.RoleUser)}
	if res := attachToolImages(plain, ring); &res[0] != &plain[0] {
		t.Fatal("unchanged request should be returned as is")
	}
}

func imageFixtureTool(t *testing.T) tool.Tool {
	t.Helper()
	fixture, err := functiontool.New(functiontool.Config{Name: "view_image", Description: "fixture"}, func(_ tool.Context, _ struct{}) (map[string]any, error) {
		return testModelImageOutput(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return fixture
}

func requestImageParts(req *model.LLMRequest) []*genai.FunctionResponsePart {
	var out []*genai.FunctionResponsePart
	for _, c := range req.Contents {
		for _, p := range c.Parts {
			if p != nil && p.FunctionResponse != nil {
				out = append(out, p.FunctionResponse.Parts...)
			}
		}
	}
	return out
}

func TestChatAgentToolImageReachesModel(t *testing.T) {
	service := session.InMemoryService()
	llm := &memoryCaptureModel{respond: func(_ context.Context, i int, _ *model.LLMRequest) (*model.LLMResponse, error) {
		content := genai.NewContentFromText("I see it", genai.RoleModel)
		if i == 0 {
			content = &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "img1", Name: "view_image", Args: map[string]any{}}}}}
		}
		return &model.LLMResponse{Content: content, TurnComplete: true}, nil
	}}
	chat := NewChatAgent(llm, []tool.Tool{imageFixtureTool(t)}, nil, service, &SystemPromptBuilder{CustomPrompt: "CORE"}, false, false)
	chat.Compactor = astonishsession.NewCompactor(1000000)
	r := memoryTestRunner(t, chat, service)
	for _, err := range r.Run(context.Background(), "u", "s", genai.NewContentFromText("look", genai.RoleUser), adkagent.RunConfig{}) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(llm.requests) != 2 {
		t.Fatalf("model calls = %d", len(llm.requests))
	}
	parts := requestImageParts(llm.requests[1])
	if len(parts) != 1 || parts[0].InlineData == nil || string(parts[0].InlineData.Data) != string(testImageBytes) {
		t.Fatalf("second request image parts = %+v", parts)
	}
	got, err := service.Get(context.Background(), &session.GetRequest{AppName: "memory", UserID: "u", SessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString(testImageBytes)
	sawPlaceholder := false
	for e := range got.Session.Events().All() {
		wire, _ := json.Marshal(e)
		if strings.Contains(string(wire), b64) {
			t.Fatalf("stored event contains image base64: %s", wire)
		}
		if strings.Contains(string(wire), "attached to this result") {
			sawPlaceholder = true
		}
	}
	if !sawPlaceholder {
		t.Fatal("stored tool result lacks the image placeholder")
	}
}

func TestSubAgentToolImageReachesModel(t *testing.T) {
	mgr := newLivenessTestManager(SubAgentConfig{})
	mgr.ToolGroups = map[string]*ToolGroup{"core": {Name: "core", Tools: []tool.Tool{imageFixtureTool(t)}}}
	var mu sync.Mutex
	var requests []*model.LLMRequest
	mgr.LLM = livenessTestLLM{generate: func(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
		wire, _ := json.Marshal(req)
		var snapshot model.LLMRequest
		_ = json.Unmarshal(wire, &snapshot)
		mu.Lock()
		requests = append(requests, &snapshot)
		n := len(requests)
		mu.Unlock()
		return func(yield func(*model.LLMResponse, error) bool) {
			if n == 1 {
				yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "child-img", Name: "view_image", Args: map[string]any{}}}}}}, nil)
				return
			}
			yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{Text: "described"}}}, TurnComplete: true}, nil)
		}
	}}
	result := mgr.RunTask(context.Background(), SubAgentTask{Name: "look", Description: "look at it", ToolFilter: []string{"view_image"}})
	if result.Status != "success" {
		t.Fatalf("result = %#v", result)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) < 2 {
		t.Fatalf("model calls = %d", len(requests))
	}
	parts := requestImageParts(requests[1])
	if len(parts) != 1 || parts[0].InlineData == nil || parts[0].InlineData.MIMEType != "image/png" {
		t.Fatalf("child second request image parts = %+v", parts)
	}
}

// TestCompactionNeverPersistsToolImages: a turn whose request compacts
// (with persistence) still sends the tool image to the model, but what
// compaction persists holds no image bytes, because images are attached
// after compaction.
func TestCompactionNeverPersistsToolImages(t *testing.T) {
	service := session.InMemoryService()
	llm := &memoryCaptureModel{respond: func(_ context.Context, i int, _ *model.LLMRequest) (*model.LLMResponse, error) {
		content := genai.NewContentFromText("I see it", genai.RoleModel)
		if i == 0 {
			content = &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "img1", Name: "view_image", Args: map[string]any{}}}}}
		}
		return &model.LLMResponse{Content: content, TurnComplete: true}, nil
	}}
	chat := NewChatAgent(llm, []tool.Tool{imageFixtureTool(t)}, nil, service, &SystemPromptBuilder{CustomPrompt: "CORE"}, false, false)
	compactor := astonishsession.NewCompactor(400) // tiny window: every call compacts
	compactor.Threshold = 0.01
	var persisted [][]*genai.Content
	compactor.SetPersistCompacted(func(_ context.Context, _ string, compacted []*genai.Content) error {
		persisted = append(persisted, compacted)
		return nil
	})
	chat.Compactor = compactor
	r := memoryTestRunner(t, chat, service)
	for _, err := range r.Run(context.Background(), "u", "s", genai.NewContentFromText(strings.Repeat("look at the picture please ", 40), genai.RoleUser), adkagent.RunConfig{}) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(llm.requests) != 2 {
		t.Fatalf("model calls = %d", len(llm.requests))
	}
	if parts := requestImageParts(llm.requests[1]); len(parts) != 1 {
		t.Fatalf("the model did not get the image: %+v", parts)
	}
	if len(persisted) == 0 {
		t.Fatal("compaction did not run; the test does not exercise persistence")
	}
	for _, contents := range persisted {
		for _, c := range contents {
			for _, p := range c.Parts {
				if p != nil && (p.InlineData != nil || (p.FunctionResponse != nil && len(p.FunctionResponse.Parts) > 0)) {
					t.Fatalf("compaction persisted image bytes: %+v", p)
				}
			}
		}
	}
	for _, c := range []*genai.Content{{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "x", Name: "view_image",
		Parts: []*genai.FunctionResponsePart{{InlineData: &genai.FunctionResponseBlob{MIMEType: "image/png", Data: testImageBytes}}}}}}}} {
		if got := astonishsession.WithoutInlineMedia(c); len(got.Parts[0].FunctionResponse.Parts) != 0 || len(c.Parts[0].FunctionResponse.Parts) != 1 {
			t.Fatal("WithoutInlineMedia must strip a copy and leave the original intact")
		}
	}
}

// TestCompactionRoundTripKeepsUserAttachments: the compacted transcript
// keeps an image the user attached to their message (top-level InlineData)
// and drops only transient tool-result media, so after the rewritten
// transcript is reloaded a later turn still sees the user's attachment and
// never the tool screenshot.
func TestCompactionRoundTripKeepsUserAttachments(t *testing.T) {
	userImg := &genai.Part{InlineData: &genai.Blob{MIMEType: "image/jpeg", Data: []byte("user-photo")}}
	contents := []*genai.Content{
		{Role: "user", Parts: []*genai.Part{{Text: "what is in my photo?"}, userImg}},
		{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "img1", Name: "view_image"}}}},
		{Role: "user", Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "img1", Name: "view_image", Response: map[string]any{"ok": true},
			Parts: []*genai.FunctionResponsePart{{InlineData: &genai.FunctionResponseBlob{MIMEType: "image/png", Data: testImageBytes}}}}}}},
	}
	events := astonishsession.ContentsToSessionEvents(contents)
	service := session.InMemoryService()
	created, err := service.Create(context.Background(), &session.CreateRequest{AppName: "app", UserID: "u", SessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		if err := service.AppendEvent(context.Background(), created.Session, ev); err != nil {
			t.Fatal(err)
		}
	}
	got, err := service.Get(context.Background(), &session.GetRequest{AppName: "app", UserID: "u", SessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	var userImages, toolImages int
	for ev := range got.Session.Events().All() {
		if ev.Content == nil {
			continue
		}
		for _, p := range ev.Content.Parts {
			if p == nil {
				continue
			}
			if p.InlineData != nil && string(p.InlineData.Data) == "user-photo" {
				userImages++
			}
			if p.FunctionResponse != nil && len(p.FunctionResponse.Parts) > 0 {
				toolImages++
			}
		}
	}
	if userImages != 1 || toolImages != 0 {
		t.Fatalf("reloaded transcript: user attachments=%d (want 1), tool images=%d (want 0)", userImages, toolImages)
	}
	if len(contents[2].Parts[0].FunctionResponse.Parts) != 1 {
		t.Fatal("the outbound contents must not be modified")
	}
}
