package agent

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"google.golang.org/adk/agent"
	"google.golang.org/adk/agent/llmagent"
	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// modelImagesKey is the tool-result field carrying images for the model. It
// must equal modelImagesKey (pkg/tools imports this package, so the
// constant cannot be shared; TestModelImagesKeyMatchesTools guards it).
const modelImagesKey = "model_images"

// A turn's tool-result images follow the history rule: once a result is in
// the conversation it is sent byte for byte the same on every later model
// call of the turn (so the prompt cache stays valid). Images therefore stay
// attached for the whole turn and are never dropped or re-labelled. The turn
// has a budget that keeps requests inside provider limits (Anthropic: 100
// images, 32 MB per request); a result that arrives once the budget is spent
// is stored with a note saying so, and nothing earlier changes.
const (
	maxTurnModelImages     = 40
	maxTurnModelImageBytes = 16 << 20 // decoded; about 21 MB as base64
)

// modelImagesAttachedNote is the stored text in place of a result's
// model_images field when all of its images were attached. It stays true in
// later turns, which no longer carry the bytes.
const modelImagesAttachedNote = "[%d image(s) attached to this result for you to look at in the turn that called the tool]"

// modelImagesBudgetNote is the stored text when the turn's image budget did
// not fit every image of the result.
const modelImagesBudgetNote = "[%d of %d image(s) attached: this turn already carries its image limit (%d images, %d MB). " +
	"Work from the images you have already seen; if you must see more, combine frames into one contact sheet]"

type modelImage struct {
	mime string
	data []byte
}

// modelImageRing holds the decoded bytes of the turn's tool-result images,
// keyed by function-call ID. It lives for one agent invocation only; bytes are
// never written to session events, and an image once added is never removed.
type modelImageRing struct {
	mu     sync.Mutex
	byCall map[string][]modelImage
	count  int
	bytes  int
}

// put adds a call's images within the turn budget and returns how many were
// accepted (a prefix of imgs). A call ID already present keeps its images.
func (r *modelImageRing) put(callID string, imgs []modelImage) int {
	if r == nil || callID == "" || len(imgs) == 0 {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byCall == nil {
		r.byCall = map[string][]modelImage{}
	}
	if have, exists := r.byCall[callID]; exists {
		return len(have)
	}
	accepted := 0
	for _, img := range imgs {
		if r.count+1 > maxTurnModelImages || r.bytes+len(img.data) > maxTurnModelImageBytes {
			break
		}
		r.count++
		r.bytes += len(img.data)
		accepted++
	}
	if accepted > 0 {
		r.byCall[callID] = imgs[:accepted]
	}
	return accepted
}

func (r *modelImageRing) get(callID string) []modelImage {
	if r == nil || callID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byCall[callID]
}

// takeModelImages removes the model_images field from a tool result. It
// returns a shallow copy with the field replaced by a short placeholder, plus
// the decoded images. Outputs without the field are returned unchanged.
func takeModelImages(output map[string]any) (map[string]any, []modelImage) {
	if output == nil {
		return output, nil
	}
	raw, ok := output[modelImagesKey]
	if !ok {
		return output, nil
	}
	var imgs []modelImage
	add := func(mime, data string) {
		mime = strings.ToLower(strings.TrimSpace(mime))
		if !strings.HasPrefix(mime, "image/") || data == "" {
			return
		}
		decoded, err := base64.StdEncoding.DecodeString(data)
		if err != nil || len(decoded) == 0 {
			return
		}
		imgs = append(imgs, modelImage{mime: mime, data: decoded})
	}
	addMap := func(m map[string]any) {
		mime, _ := m["mime"].(string)
		data, _ := m["data"].(string)
		add(mime, data)
	}
	switch v := raw.(type) {
	case string:
		// Already a placeholder.
		return output, nil
	case []any:
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				addMap(m)
			}
		}
	case []map[string]any:
		for _, m := range v {
			addMap(m)
		}
	default:
		// Typed slices (for example []tools.ModelImage) from in-process callers.
		var decoded []struct {
			MIME string `json:"mime"`
			Data string `json:"data"`
		}
		if b, err := json.Marshal(v); err == nil && json.Unmarshal(b, &decoded) == nil {
			for _, img := range decoded {
				add(img.MIME, img.Data)
			}
		}
	}
	stripped := make(map[string]any, len(output))
	for k, val := range output {
		stripped[k] = val
	}
	if len(imgs) == 0 {
		delete(stripped, modelImagesKey)
		return stripped, nil
	}
	stripped[modelImagesKey] = fmt.Sprintf(modelImagesAttachedNote, len(imgs))
	return stripped, imgs
}

// stripModelImages removes model image bytes from a tool result and, when a
// ring and call ID are available, keeps them for the rest of the turn. The
// stored note says how many were attached; it is written once and never
// changed afterwards.
func stripModelImages(callID string, ring *modelImageRing, output map[string]any) map[string]any {
	stripped, imgs := takeModelImages(output)
	if len(imgs) == 0 || ring == nil || callID == "" {
		return stripped
	}
	if accepted := ring.put(callID, imgs); accepted < len(imgs) {
		stripped[modelImagesKey] = fmt.Sprintf(modelImagesBudgetNote, accepted, len(imgs), maxTurnModelImages, maxTurnModelImageBytes>>20)
	}
	return stripped
}

// attachToolImagesCallback attaches the turn's images to copies of their own
// FunctionResponse parts in the outgoing request. History is never mutated,
// and a result gets the same images on every call of the turn.
func attachToolImagesCallback(ring *modelImageRing) llmagent.BeforeModelCallback {
	return func(_ agent.CallbackContext, req *model.LLMRequest) (*model.LLMResponse, error) {
		if req == nil || len(req.Contents) == 0 {
			return nil, nil
		}
		req.Contents = attachToolImages(req.Contents, ring)
		return nil, nil
	}
}

func attachToolImages(contents []*genai.Content, ring *modelImageRing) []*genai.Content {
	var out []*genai.Content
	for ci, content := range contents {
		if content == nil {
			continue
		}
		var parts []*genai.Part
		for pi, part := range content.Parts {
			if part == nil || part.FunctionResponse == nil {
				continue
			}
			fr := part.FunctionResponse
			imgs := ring.get(fr.ID)
			if len(imgs) == 0 {
				continue
			}
			if out == nil {
				out = append([]*genai.Content(nil), contents...)
			}
			if parts == nil {
				parts = append([]*genai.Part(nil), content.Parts...)
			}
			frCopy := *fr
			partCopy := *part
			frCopy.Parts = make([]*genai.FunctionResponsePart, 0, len(imgs))
			for _, img := range imgs {
				frCopy.Parts = append(frCopy.Parts, &genai.FunctionResponsePart{InlineData: &genai.FunctionResponseBlob{MIMEType: img.mime, Data: img.data}})
			}
			partCopy.FunctionResponse = &frCopy
			parts[pi] = &partCopy
		}
		if parts != nil {
			contentCopy := *content
			contentCopy.Parts = parts
			out[ci] = &contentCopy
		}
	}
	if out == nil {
		return contents
	}
	return out
}
