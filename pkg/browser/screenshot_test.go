package browser

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

func TestScreenshotCompressionRejectsInvalidData(t *testing.T) {
	data, err := compressScreenshot([]byte("invalid PNG"), "png", 80)
	if err == nil || len(data) != 0 {
		t.Fatalf("invalid screenshot must fail closed: bytes=%d err=%v", len(data), err)
	}
}

func TestScreenshotCompressionBoundsAndFailures(t *testing.T) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 40, 20))); err != nil {
		t.Fatal(err)
	}
	original := encoded.Bytes()
	if got, err := compressScreenshot(original, "png", 80); err != nil || !bytes.Equal(got, original) {
		t.Fatalf("normal PNG changed: %v", err)
	}
	for _, tc := range []struct {
		name   string
		data   []byte
		format string
	}{
		{"oversizedPNG", append(append([]byte(nil), original...), make([]byte, maxScreenshotBytes)...), "png"},
		{"wrongFormat", original, "jpeg"},
		{"truncatedPixels", original[:len(original)-15], "png"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := compressScreenshot(tc.data, tc.format, 80); err == nil || len(got) != 0 {
				t.Fatalf("invalid output succeeded: bytes=%d err=%v", len(got), err)
			}
		})
	}
	encoded.Reset()
	if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 2100, 100))); err != nil {
		t.Fatal(err)
	}
	got, err := compressScreenshot(encoded.Bytes(), "png", 80)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(got))
	if err != nil || cfg.Width != 2000 || cfg.Height != 95 {
		t.Fatalf("resize regression: %+v %v", cfg, err)
	}
}

func TestScreenshotResizeSkinnyImage(t *testing.T) {
	img := resizeImage(image.NewRGBA(image.Rect(0, 0, 1, 4000)), 1, 4000)
	if img.Bounds().Dx() != 1 || img.Bounds().Dy() != maxScreenshotDimension {
		t.Fatalf("invalid resized bounds: %v", img.Bounds())
	}
}

// An isolated installed headed browser, never a user session/profile or download.
// Set ASTONISH_SCREENSHOT_CDP to the endpoint of an isolated sandbox to exercise
// the exact same fixture against installed overlay Chromium instead of local Chrome.
func TestBoundedScreenshotHeadedAcceptance(t *testing.T) {
	if os.Getenv("ASTONISH_SCREENSHOT_ACCEPTANCE") != "1" {
		t.Skip("set ASTONISH_SCREENSHOT_ACCEPTANCE=1 for isolated headed acceptance")
	}
	endpoint := os.Getenv("ASTONISH_SCREENSHOT_CDP")
	if endpoint == "" {
		bin, ok := launcher.LookPath()
		if !ok {
			t.Fatal("installed Chrome/Chromium required")
		}
		l := launcher.New().Bin(bin).Headless(false).UserDataDir(t.TempDir())
		var err error
		endpoint, err = l.Launch()
		if err != nil {
			t.Fatal(err)
		}
		defer l.Cleanup()
	}
	endpoint, err := launcher.ResolveURL(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	b := rod.New().ControlURL(endpoint)
	if err := b.Connect(); err != nil {
		t.Fatal(err)
	}
	// External endpoint is owned by the isolated harness, not by this test.
	if os.Getenv("ASTONISH_SCREENSHOT_CDP") == "" {
		defer b.Close()
	}
	version, err := b.Version()
	if err != nil || strings.Contains(version.UserAgent, "HeadlessChrome") {
		t.Fatalf("headed browser required: %v %v", version, err)
	}
	pg, err := b.Page(proto.TargetCreateTarget{URL: "about:blank"})
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	pg = pg.Timeout(30 * time.Second)
	if err := pg.SetViewport(&proto.EmulationSetDeviceMetricsOverride{Width: 1200, Height: 800, DeviceScaleFactor: 2}); err != nil {
		t.Fatal(err)
	}
	// Drain the asynchronous initial emulation resize before installing the
	// fixture's resize-sensitive document, so only capture-induced changes count.
	if _, err := pg.Eval(`() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))`); err != nil {
		t.Fatal(err)
	}
	html := `<!doctype html><style>html,body{margin:0}#doc{height:12000px;background:#fff;position:relative}#top,#bottom{position:absolute;height:1000px;width:100%;background:#ff0000}#top{top:0}#bottom{bottom:0;background:#0000ff}#element{width:100px;height:50px;background:#00ff00;position:absolute;top:2000px}</style><div id="doc"><div id="top"></div><div id="element"></div><div id="bottom"></div></div><script>window.resizes=0;window.originalSize=[innerWidth,innerHeight];window.addEventListener('resize',()=>{if(innerWidth!==window.originalSize[0]||innerHeight!==window.originalSize[1]){window.resizes++;document.getElementById('doc').style.height=(12000+window.innerHeight)+'px'}});</script>`
	html = strings.ReplaceAll(html, "12000", "120000")
	html = strings.ReplaceAll(html, "height:1000px", "height:10000px")
	if err := pg.SetDocumentContent(html); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Eval(`() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => { document.getElementById('doc').style.height='120000px'; window.resizes=0; resolve(); })))`); err != nil {
		t.Fatal(err)
	}
	before, err := pg.Eval(`()=>({w:innerWidth,h:innerHeight,dpr:devicePixelRatio})`)
	if err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"png", "jpeg"} {
		data, actual, err := TakeScreenshot(pg, NewRefMap(), ScreenshotOptions{FullPage: true, Format: format})
		if err != nil {
			t.Fatal(err)
		}
		img, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		bounds := img.Bounds()
		if bounds.Dx() < 1 || bounds.Dy() != 2000 || bounds.Dx() > 2000 || len(data) > maxScreenshotBytes || actual != format {
			t.Fatalf("unbounded screenshot: %v bytes=%d format=%s", bounds, len(data), actual)
		}
		r, g, blue, _ := img.At(bounds.Dx()/2, 20).RGBA()
		if r < 50000 || g > 12000 || blue > 12000 {
			t.Fatalf("top missing: %d %d %d", r, g, blue)
		}
		r, g, blue, _ = img.At(bounds.Dx()/2, bounds.Dy()-20).RGBA()
		if blue < 50000 || r > 12000 || g > 12000 {
			t.Fatalf("bottom missing: %d %d %d", r, g, blue)
		}
		after, err := pg.Eval(`()=>({w:innerWidth,h:innerHeight,dpr:devicePixelRatio})`)
		if err != nil || before.Value.JSON("", "") != after.Value.JSON("", "") {
			t.Fatalf("viewport changed: before=%s after=%s err=%v", before.Value.JSON("", ""), after.Value.JSON("", ""), err)
		}
		count, err := pg.Eval(`()=>window.resizes`)
		if err != nil || count.Value.Int() != 0 {
			t.Fatalf("capture changed viewport via resize: %v %v", count, err)
		}
		t.Logf("%s headed %s full document 1200x120000 DPR=2 => %v bytes=%d; viewport unchanged, size-changing resize events=0", version.Product, format, bounds, len(data))
	}
	data, _, err := TakeScreenshot(pg, NewRefMap(), ScreenshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != 2000 || cfg.Height != 1333 {
		t.Fatalf("viewport compatibility: %v %v", cfg, err)
	}
	data, _, err = TakeScreenshot(pg, NewRefMap(), ScreenshotOptions{Selector: "#element", FullPage: true})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != 100 || cfg.Height != 50 {
		t.Fatalf("element compatibility: %v %v", cfg, err)
	}
}
