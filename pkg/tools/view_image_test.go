package tools

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestPNG(t *testing.T, path string, img image.Image) {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func opaqueImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 128, A: 255})
		}
	}
	return img
}

func TestViewImageResizesAndEncodes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "wide.png")
	writeTestPNG(t, p, opaqueImage(3000, 1000))
	res, err := ViewImage(nil, ViewImageArgs{Paths: []string{p}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != 1 || len(res.ModelImages) != 1 {
		t.Fatalf("unexpected result: %+v", res.Images)
	}
	got := res.Images[0]
	if got.Width != 1568 || got.OriginalWidth != 3000 || got.OriginalHeight != 1000 || got.Height != 522 {
		t.Fatalf("unexpected sizes: %+v", got)
	}
	if res.ModelImages[0].MIME != "image/jpeg" {
		t.Fatalf("opaque image must be JPEG, got %s", res.ModelImages[0].MIME)
	}
	data, err := base64.StdEncoding.DecodeString(res.ModelImages[0].Data)
	if err != nil {
		t.Fatal(err)
	}
	decoded, format, err := image.Decode(bytes.NewReader(data))
	if err != nil || format != "jpeg" || decoded.Bounds().Dx() != 1568 {
		t.Fatalf("model image not a 1568-wide jpeg: format=%s err=%v", format, err)
	}
	if res.Note == "" {
		t.Fatal("missing note")
	}
}

func TestViewImageAlphaKeepsPNG(t *testing.T) {
	img := opaqueImage(40, 40)
	img.Set(0, 0, color.RGBA{})
	p := filepath.Join(t.TempDir(), "alpha.png")
	writeTestPNG(t, p, img)
	res, err := ViewImage(nil, ViewImageArgs{Paths: []string{p}})
	if err != nil {
		t.Fatal(err)
	}
	if res.ModelImages[0].MIME != "image/png" || res.Images[0].Width != 40 {
		t.Fatalf("transparent image must stay PNG at original size: %+v %s", res.Images[0], res.ModelImages[0].MIME)
	}
}

func TestViewImageRejectsNonImageAndTooMany(t *testing.T) {
	dir := t.TempDir()
	txt := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(txt, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := ViewImage(nil, ViewImageArgs{Paths: []string{txt}})
	if err == nil || !strings.Contains(err.Error(), "png, jpg, jpeg, gif, webp") || !strings.Contains(err.Error(), "notes.txt") {
		t.Fatalf("non-image must name path and supported formats, got %v", err)
	}
	p := filepath.Join(dir, "a.png")
	writeTestPNG(t, p, opaqueImage(4, 4))
	if _, err := ViewImage(nil, ViewImageArgs{Paths: []string{p, p, p, p, p}}); err == nil {
		t.Fatal("five paths must be rejected")
	}
	if _, err := ViewImage(nil, ViewImageArgs{}); err == nil {
		t.Fatal("no paths must be rejected")
	}
}

func TestViewImagePathAlias(t *testing.T) {
	p := filepath.Join(t.TempDir(), "one.png")
	writeTestPNG(t, p, opaqueImage(10, 20))
	res, err := ViewImage(nil, ViewImageArgs{Path: "  " + p + " "})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Images) != 1 || res.Images[0].Width != 10 || res.Images[0].Height != 20 {
		t.Fatalf("unexpected result: %+v", res.Images)
	}
}
