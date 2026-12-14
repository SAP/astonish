package browser

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"math"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	"golang.org/x/image/draw"
)

const (
	// maxScreenshotDimension is the maximum pixels on the longest side.
	maxScreenshotDimension = 2000
	// maxScreenshotBytes is the target maximum file size (5MB).
	maxScreenshotBytes = 5 * 1024 * 1024
)

// ScreenshotOptions controls screenshot capture.
type ScreenshotOptions struct {
	FullPage bool   // Capture the full scrollable page
	Format   string // "png" (default) or "jpeg"
	Quality  int    // JPEG quality 0-100 (default: 80)
	Ref      string // Element ref to screenshot (optional)
	Selector string // CSS selector to screenshot (optional)
}

// TakeScreenshot captures a screenshot of the page or a specific element.
// The result is automatically compressed: resized if exceeding 2000px on the
// longest side, and for JPEG progressively quality-reduced to stay under 5MB.
func TakeScreenshot(pg *rod.Page, refs *RefMap, opts ScreenshotOptions) ([]byte, string, error) {
	format := proto.PageCaptureScreenshotFormatPng
	if opts.Format == "jpeg" || opts.Format == "jpg" {
		format = proto.PageCaptureScreenshotFormatJpeg
	}

	quality := opts.Quality
	if quality == 0 {
		quality = 80
	}

	var data []byte
	var err error

	// Element screenshot by ref
	if opts.Ref != "" {
		el, err := refs.ResolveElement(pg, opts.Ref)
		if err != nil {
			return nil, "", err
		}
		data, err = el.Screenshot(format, quality)
		if err != nil {
			return nil, "", err
		}
	} else if opts.Selector != "" {
		// Element screenshot by CSS selector
		el, err := pg.Element(opts.Selector)
		if err != nil {
			return nil, "", err
		}
		data, err = el.Screenshot(format, quality)
		if err != nil {
			return nil, "", err
		}
	} else {
		// Full page or viewport screenshot
		req := &proto.PageCaptureScreenshot{
			Format:  format,
			Quality: &quality,
		}
		if opts.FullPage {
			data, err = captureBoundedFullPage(pg, req)
		} else {
			data, err = pg.Screenshot(false, req)
		}
		if err != nil {
			return nil, "", err
		}
	}

	// Apply compression: resize large images and reduce JPEG quality if needed.
	data, err = compressScreenshot(data, string(format), quality)
	if err != nil {
		return nil, "", fmt.Errorf("compress screenshot: %w", err)
	}

	return data, string(format), nil
}

// captureBoundedFullPage captures the entire CSS document without Rod's
// Screenshot(true) viewport expansion. Scaling happens in Chromium before PNG
// allocation/encoding and before Go decoding, not after a potentially huge bitmap.
func captureBoundedFullPage(pg *rod.Page, req *proto.PageCaptureScreenshot) ([]byte, error) {
	metrics, err := (proto.PageGetLayoutMetrics{}).Call(pg)
	if err != nil {
		return nil, fmt.Errorf("full-page screenshot layout metrics: %w", err)
	}
	// CSSContentSize is in CSS pixels; the older ContentSize is device pixels.
	size := metrics.CSSContentSize
	if size == nil {
		return nil, fmt.Errorf("full-page screenshot: CSS content dimensions unavailable")
	}
	dprResult, err := pg.Eval(`() => window.devicePixelRatio`)
	if err != nil {
		return nil, fmt.Errorf("full-page screenshot device scale: %w", err)
	}
	clip, err := boundedScreenshotClip(size, dprResult.Value.Num())
	if err != nil {
		return nil, err
	}
	req.Clip = clip
	req.FromSurface = true
	req.CaptureBeyondViewport = true
	result, err := req.Call(pg)
	if err != nil {
		return nil, fmt.Errorf("full-page screenshot capture (CSS %.0fx%.0f, scale %.6g, max %dpx): %w", size.Width, size.Height, clip.Scale, maxScreenshotDimension, err)
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(result.Data))
	if err != nil {
		return nil, fmt.Errorf("full-page screenshot invalid image: %w", err)
	}
	if config.Width < 1 || config.Height < 1 || config.Width > maxScreenshotDimension || config.Height > maxScreenshotDimension {
		return nil, fmt.Errorf("full-page screenshot returned unexpected dimensions %dx%d (CSS %.0fx%.0f, scale %.6g, max %dpx)", config.Width, config.Height, size.Width, size.Height, clip.Scale, maxScreenshotDimension)
	}
	return result.Data, nil
}

// boundedScreenshotClip preserves the complete document rectangle, including
// its origin. CDP applies clip.Scale in addition to the device pixel ratio.
func boundedScreenshotClip(size *proto.DOMRect, dpr float64) (*proto.PageViewport, error) {
	if size == nil || !finitePositive(size.Width) || !finitePositive(size.Height) || !finitePositive(dpr) || math.IsNaN(size.X) || math.IsInf(size.X, 0) || math.IsNaN(size.Y) || math.IsInf(size.Y, 0) {
		return nil, fmt.Errorf("full-page screenshot: invalid CSS dimensions or device scale (size=%+v, DPR=%g)", size, dpr)
	}
	longest := math.Max(size.Width, size.Height)
	// Divide before multiplying to avoid overflow for extreme dimensions.
	scale := math.Min(1, float64(maxScreenshotDimension)/longest/dpr)
	if !finitePositive(scale) || size.Width*scale*dpr < 1 || size.Height*scale*dpr < 1 {
		return nil, fmt.Errorf("full-page screenshot: CSS %.0fx%.0f at DPR %g cannot preserve both dimensions within %dpx", size.Width, size.Height, dpr, maxScreenshotDimension)
	}
	return &proto.PageViewport{X: size.X, Y: size.Y, Width: size.Width, Height: size.Height, Scale: scale}, nil
}

func finitePositive(v float64) bool {
	return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
}

// compressScreenshot resizes images exceeding maxScreenshotDimension and
// progressively reduces JPEG quality to stay under maxScreenshotBytes.
func compressScreenshot(data []byte, format string, quality int) ([]byte, error) {
	cfg, actual, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || actual != format {
		return nil, fmt.Errorf("invalid screenshot encoding (expected %s, got %s): %v", format, actual, err)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("failed to decode screenshot: %w", err)
	}
	if cfg.Width <= maxScreenshotDimension && cfg.Height <= maxScreenshotDimension && len(data) <= maxScreenshotBytes {
		return data, nil
	}

	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()

	// Resize if either dimension exceeds the limit.
	needsResize := w > maxScreenshotDimension || h > maxScreenshotDimension
	if needsResize {
		img = resizeImage(img, w, h)
	}

	// For PNG: just re-encode if resized, no quality knob.
	if format == "png" {
		if !needsResize {
			return nil, fmt.Errorf("PNG screenshot exceeds %d-byte limit (%dx%d, %d bytes)", maxScreenshotBytes, w, h, len(data))
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return nil, err
		}
		if buf.Len() > maxScreenshotBytes {
			return nil, fmt.Errorf("PNG screenshot exceeds %d-byte limit after resize (%dx%d, %d bytes)", maxScreenshotBytes, img.Bounds().Dx(), img.Bounds().Dy(), buf.Len())
		}
		return buf.Bytes(), nil
	}

	// For JPEG: re-encode if resized or if over size limit.
	if !needsResize && len(data) <= maxScreenshotBytes {
		return data, nil
	}

	// Progressive quality reduction to fit under the size limit.
	q := quality
	for q >= 20 {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}); err != nil {
			return nil, err
		}
		if buf.Len() <= maxScreenshotBytes {
			return buf.Bytes(), nil
		}
		q -= 10
	}

	// Last resort: encode at quality 20.
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 20}); err != nil {
		return nil, err
	}
	if buf.Len() > maxScreenshotBytes {
		return nil, fmt.Errorf("JPEG screenshot exceeds %d-byte limit at quality 20 (%d bytes)", maxScreenshotBytes, buf.Len())
	}
	return buf.Bytes(), nil
}

// resizeImage scales an image so its longest side is maxScreenshotDimension,
// preserving aspect ratio.
func resizeImage(img image.Image, w, h int) image.Image {
	var newW, newH int
	if w >= h {
		newW = maxScreenshotDimension
		newH = max(1, h*maxScreenshotDimension/w)
	} else {
		newH = maxScreenshotDimension
		newW = max(1, w*maxScreenshotDimension/h)
	}

	dst := image.NewRGBA(image.Rect(0, 0, newW, newH))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, img.Bounds(), draw.Over, nil)
	return dst
}
