package browser

import (
	"github.com/go-rod/rod/lib/proto"
	"math"
	"testing"
)

func TestBoundedScreenshotClip(t *testing.T) {
	for _, tc := range []struct {
		name             string
		w, h, dpr, scale float64
	}{
		{"small", 800, 600, 1, 1}, {"tall", 1200, 120000, 1, 1.0 / 60}, {"highDPI", 1200, 12000, 2, 1.0 / 12}, {"square", 4000, 4000, 2, .25},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clip, err := boundedScreenshotClip(&proto.DOMRect{X: -10, Y: 5, Width: tc.w, Height: tc.h}, tc.dpr)
			if err != nil {
				t.Fatal(err)
			}
			if clip.X != -10 || clip.Y != 5 || clip.Width != tc.w || clip.Height != tc.h || math.Abs(clip.Scale-tc.scale) > 1e-12 {
				t.Fatalf("document clipped or scale incorrect: %+v", clip)
			}
			if clip.Width*clip.Scale*tc.dpr > 2000.0001 || clip.Height*clip.Scale*tc.dpr > 2000.0001 {
				t.Fatalf("capture not bounded: %+v", clip)
			}
		})
	}
	for _, size := range []*proto.DOMRect{nil, {Width: 0, Height: 10}, {Width: math.Inf(1), Height: 10}, {Width: 10, Height: math.NaN()}, {Width: 1, Height: 1e9}, {X: math.NaN(), Width: 10, Height: 10}} {
		if clip, err := boundedScreenshotClip(size, 1); err == nil || clip != nil {
			t.Fatalf("unsafe capture accepted: %+v", size)
		}
	}
	for _, dpr := range []float64{0, -1, math.Inf(1), math.NaN()} {
		if _, err := boundedScreenshotClip(&proto.DOMRect{Width: 100, Height: 100}, dpr); err == nil {
			t.Fatalf("invalid DPR accepted: %g", dpr)
		}
	}
}
