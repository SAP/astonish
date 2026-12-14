package sap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"math"

	"google.golang.org/adk/model"
	"google.golang.org/genai"
)

// EstimateInputTokens is a local conservative bound, not an HTTP token-count
// request. Raster accounting follows the effective SAP model family; all text,
// tools and configuration retain the JSON-byte upper bound. Media is omitted
// only from this temporary accounting copy, never from the inference request.
func (p *Provider) EstimateInputTokens(ctx context.Context, req *model.LLMRequest) (int64, error) {
	if req == nil {
		return 0, errors.New("nil budget model request")
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	copy := *req
	total := int64(256)
	cloneContent := func(c *genai.Content) (*genai.Content, error) {
		if c == nil {
			return nil, nil
		}
		cc := *c
		cc.Parts = append([]*genai.Part(nil), c.Parts...)
		for i, part := range c.Parts {
			if part == nil {
				continue
			}
			if part.FileData != nil {
				return nil, errors.New("remote media requires model-aware remote token count")
			}
			if part.InlineData == nil {
				continue
			}
			blob := part.InlineData
			if blob.MIMEType != "image/png" && blob.MIMEType != "image/jpeg" {
				return nil, errors.New("unsupported SAP budget media type")
			}
			if len(blob.Data) == 0 || len(blob.Data) > 32<<20 {
				return nil, errors.New("invalid SAP budget raster size")
			}
			cfg, format, err := image.DecodeConfig(bytes.NewReader(blob.Data))
			if err != nil || "image/"+format != blob.MIMEType || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width) > (32<<20)/int64(cfg.Height) {
				return nil, errors.New("invalid SAP budget raster dimensions")
			}
			n, err := sapRasterTokens(p.modelName, int64(cfg.Width), int64(cfg.Height))
			if err != nil {
				return nil, err
			}
			if total > math.MaxInt64-n {
				return nil, errors.New("input token estimate overflow")
			}
			total += n
			cp := *part
			cp.InlineData = nil
			cc.Parts[i] = &cp
		}
		return &cc, nil
	}
	copy.Contents = make([]*genai.Content, len(req.Contents))
	for i, c := range req.Contents {
		var err error
		copy.Contents[i], err = cloneContent(c)
		if err != nil {
			return 0, err
		}
	}
	if req.Config != nil {
		cfg := *req.Config
		if cfg.CachedContent != "" {
			return 0, errors.New("cached content requires model-aware remote token count")
		}
		var err error
		cfg.SystemInstruction, err = cloneContent(cfg.SystemInstruction)
		if err != nil {
			return 0, err
		}
		copy.Config = &cfg
	}
	data, err := json.Marshal(&copy)
	if err != nil {
		return 0, err
	}
	if int64(len(data)) > math.MaxInt64-total {
		return 0, errors.New("input token estimate overflow")
	}
	return total + int64(len(data)), nil
}

func sapRasterTokens(name string, w, h int64) (int64, error) {
	// Do not apply provider downscaling: the original dimensions upper-bound
	// resized tiles/patches. Round every component upward, including framing.
	switch {
	case sapBudgetClaudeModel(name):
		// Claude's documented image estimate is width*height/750.
		return (w*h+749)/750 + 256, nil
	case name == "gemini-2.5-pro" || name == "gemini-2.5-flash":
		// Gemini 2.5 uses 258 tokens per 768px crop. 384px steps conservatively
		// cover overlap and the small-image path without assuming a resize.
		return ((w+383)/384)*((h+383)/384)*258 + 256, nil
	case sapBudgetOpenAIModel(name):
		// The highest documented OpenAI tile tariff is GPT-4o-mini's 2833 base
		// plus 5667 per 512px tile. It also upper-bounds documented 32px patch
		// accounting (including multipliers). Use this cross-encoding ceiling for
		// SAP OpenAI deployments whose image-detail/encoding is server-selected.
		// Account for high-detail upscaling of the short side to 768px too:
		// original dimensions alone do not bound small-image tile counts.
		if w < 768 || h < 768 {
			short := min(w, h)
			w = max(w, (w*768+short-1)/short)
			h = max(h, (h*768+short-1)/short)
		}
		return 2833 + 5667*((w+511)/512)*((h+511)/512) + 256, nil
	default:
		return 0, errors.New("unsupported SAP model image budget accounting")
	}
}

// sapBudgetClaudeModel keeps tariff support explicit: catalog additions must not
// silently opt an unverified model into an existing image-accounting rule.
func sapBudgetClaudeModel(name string) bool {
	switch name {
	case "anthropic--claude-3-sonnet", "anthropic--claude-3-haiku", "anthropic--claude-3-opus",
		"anthropic--claude-3.5-sonnet", "anthropic--claude-3.7-sonnet",
		"anthropic--claude-4-sonnet", "anthropic--claude-4-opus",
		"anthropic--claude-4.5-sonnet", "anthropic--claude-4.5-opus", "anthropic--claude-4.5-haiku",
		"anthropic--claude-4.6-sonnet", "anthropic--claude-4.6-opus",
		"anthropic--claude-4.7-opus", "anthropic--claude-4.8-opus":
		return true
	default:
		return false
	}
}

func sapBudgetOpenAIModel(name string) bool {
	switch name {
	case "gpt-4o", "gpt-4o-mini", "gpt-4.1", "gpt-4.1-mini", "gpt-4.1-nano", "gpt-5", "gpt-5-mini", "gpt-5-nano", "gpt-5.4", "gpt-5.5", "gpt-5.6-luna", "gpt-5.6-sol", "gpt-5.6-terra", "o1", "o3", "o4-mini":
		return true
	default:
		return false
	}
}
