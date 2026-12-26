package tools

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"strings"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
	"google.golang.org/adk/tool"
)

const (
	// ModelImagesKey is the tool-result field that carries images for the model.
	ModelImagesKey = "model_images"
	// ModelImageDefaultSide is the default longest side of an image sent to the model.
	ModelImageDefaultSide = 1568

	modelImageMaxSide      = 2000
	modelImageMinSide      = 256
	viewImageMaxFiles      = 4
	viewImageMaxInputBytes = 40 << 20
)

const viewImageFormats = "supported formats are png, jpg, jpeg, gif, webp"

// ModelImage is an encoded image handed to the model. Data is std base64.
type ModelImage struct {
	MIME string `json:"mime"`
	Data string `json:"data"`
}

type ViewImageArgs struct {
	Paths   []string `json:"paths,omitempty" jsonschema:"1 to 4 image files (png, jpg, jpeg, gif, webp)"`
	Path    string   `json:"path,omitempty" jsonschema:"Alias for a single image path"`
	MaxSide int      `json:"max_side,omitempty" jsonschema:"Longest side in pixels sent to you (default 1568, 256-2000)"`
}

type ViewedImage struct {
	Path           string `json:"path"`
	Width          int    `json:"width"`
	Height         int    `json:"height"`
	OriginalWidth  int    `json:"original_width"`
	OriginalHeight int    `json:"original_height"`
	Bytes          int    `json:"bytes"`
}

type ViewImageResult struct {
	Images      []ViewedImage `json:"images"`
	ModelImages []ModelImage  `json:"model_images,omitempty"`
	Note        string        `json:"note,omitempty"`
}

// ModelImageFromBytes decodes data, resizes it so its longest side is at most
// maxSide, and re-encodes it as JPEG (or PNG when it has transparency). It
// returns the encoded image plus the original and new sizes.
func ModelImageFromBytes(data []byte, maxSide int) (ModelImage, image.Point, image.Point, error) {
	if maxSide <= 0 {
		maxSide = ModelImageDefaultSide
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return ModelImage{}, image.Point{}, image.Point{}, fmt.Errorf("decode image: %w", err)
	}
	b := src.Bounds()
	orig := image.Point{X: b.Dx(), Y: b.Dy()}
	if orig.X <= 0 || orig.Y <= 0 {
		return ModelImage{}, orig, image.Point{}, fmt.Errorf("image has no pixels")
	}
	out := src
	size := orig
	if longest := max(orig.X, orig.Y); longest > maxSide {
		if orig.X >= orig.Y {
			size = image.Point{X: maxSide, Y: max(1, orig.Y*maxSide/orig.X)}
		} else {
			size = image.Point{X: max(1, orig.X*maxSide/orig.Y), Y: maxSide}
		}
		dst := image.NewRGBA(image.Rect(0, 0, size.X, size.Y))
		draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
		out = dst
	}
	var buf bytes.Buffer
	mime := "image/jpeg"
	if hasTransparency(out) {
		mime = "image/png"
		err = png.Encode(&buf, out)
	} else {
		err = jpeg.Encode(&buf, out, &jpeg.Options{Quality: 85})
	}
	if err != nil {
		return ModelImage{}, orig, size, fmt.Errorf("encode image: %w", err)
	}
	return ModelImage{MIME: mime, Data: base64.StdEncoding.EncodeToString(buf.Bytes())}, orig, size, nil
}

// hasTransparency samples up to a 32x32 grid of pixels for any alpha below opaque.
func hasTransparency(img image.Image) bool {
	b := img.Bounds()
	stepsX, stepsY := min(32, b.Dx()), min(32, b.Dy())
	for iy := 0; iy < stepsY; iy++ {
		y := b.Min.Y + iy*b.Dy()/stepsY
		for ix := 0; ix < stepsX; ix++ {
			x := b.Min.X + ix*b.Dx()/stepsX
			if _, _, _, a := img.At(x, y).RGBA(); a < 0xffff {
				return true
			}
		}
	}
	return false
}

// ViewImage loads one to four image files and returns them resized for the model.
func ViewImage(_ tool.Context, args ViewImageArgs) (ViewImageResult, error) {
	var paths []string
	for _, p := range append(append([]string{}, args.Paths...), args.Path) {
		if p = strings.TrimSpace(p); p != "" {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return ViewImageResult{}, fmt.Errorf("view_image needs at least one path (%s)", viewImageFormats)
	}
	if len(paths) > viewImageMaxFiles {
		return ViewImageResult{}, fmt.Errorf("view_image accepts at most %d images per call, got %d", viewImageMaxFiles, len(paths))
	}
	maxSide := args.MaxSide
	switch {
	case maxSide == 0:
		maxSide = ModelImageDefaultSide
	case maxSide < modelImageMinSide:
		maxSide = modelImageMinSide
	case maxSide > modelImageMaxSide:
		maxSide = modelImageMaxSide
	}
	result := ViewImageResult{Note: "The images are attached for you to look at."}
	for _, p := range paths {
		path := expandPath(p)
		if isProtectedPath(path) {
			return ViewImageResult{}, fmt.Errorf("access denied: %s is a protected path", p)
		}
		info, err := os.Stat(path)
		if err != nil {
			return ViewImageResult{}, fmt.Errorf("%s: %w", p, err)
		}
		if !info.Mode().IsRegular() {
			return ViewImageResult{}, fmt.Errorf("%s is not a regular file (%s)", p, viewImageFormats)
		}
		if info.Size() > viewImageMaxInputBytes {
			return ViewImageResult{}, fmt.Errorf("%s is too large (%d bytes, limit %d)", p, info.Size(), viewImageMaxInputBytes)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return ViewImageResult{}, fmt.Errorf("%s: %w", p, err)
		}
		img, orig, size, err := ModelImageFromBytes(data, maxSide)
		if err != nil {
			return ViewImageResult{}, fmt.Errorf("%s could not be read as an image (%s): %w", p, viewImageFormats, err)
		}
		result.Images = append(result.Images, ViewedImage{
			Path: p, Width: size.X, Height: size.Y,
			OriginalWidth: orig.X, OriginalHeight: orig.Y, Bytes: len(data),
		})
		result.ModelImages = append(result.ModelImages, img)
	}
	return result, nil
}
