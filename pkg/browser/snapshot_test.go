package browser

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

// Opt-in, installed headed Chrome only: never reuse a user profile or download.
func TestScopedSnapshotHeadedAcceptance(t *testing.T) {
	if os.Getenv("ASTONISH_SCOPED_SNAPSHOT_ACCEPTANCE") != "1" {
		t.Skip("set ASTONISH_SCOPED_SNAPSHOT_ACCEPTANCE=1 for isolated headed Chrome acceptance")
	}
	bin, ok := launcher.LookPath()
	if !ok {
		t.Fatal("installed Chrome/Chromium required")
	}
	l := launcher.New().Bin(bin).Headless(false).UserDataDir(t.TempDir())
	endpoint, err := l.Launch()
	if err != nil {
		t.Fatal(err)
	}
	defer l.Cleanup()
	b := rod.New().ControlURL(endpoint)
	if err := b.Connect(); err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	version, err := b.Version()
	if err != nil || strings.Contains(version.UserAgent, "HeadlessChrome") {
		t.Fatalf("expected real headed Chrome: %v %v", version, err)
	}
	t.Logf("installed headed browser: %s (PID %d), isolated profile", version.Product, l.PID())
	fixture := func(sparse bool) string {
		outside := `<button aria-label="Outside">Outside</button>`
		if !sparse {
			outside += strings.Repeat(`<section aria-label="Outside region"><h2>Outside heading</h2><button>Outside action</button></section>`, 15)
		}
		depth := 12
		if sparse {
			depth = 0
			outside = `<button aria-label="Outside" aria-hidden="true">Outside</button>`
		}
		return `<!doctype html><title>Scoped fixture</title>` + outside + strings.Repeat(`<section aria-label="Deep ancestor">`, depth) + `<div id="scope"><div role="dialog" aria-label="Consent"><p>Dialog only content</p><button aria-label="Agree" onclick="document.body.dataset.agreed='yes'">Agree</button></div></div>` + strings.Repeat(`</section>`, depth)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/frame" {
			fmt.Fprint(w, `<!doctype html><button aria-label="Top outside">Top outside</button><iframe id="child" src="/sparse"></iframe><iframe id="dense" src="/"></iframe><iframe id="ignored" src="/ignored"></iframe>`)
			return
		}
		content := fixture(r.URL.Path == "/sparse")
		if r.URL.Path == "/ignored" {
			// CNN-style consent: DOM remains visible but the AX root is ignored.
			content = strings.ReplaceAll(content, `role="dialog" aria-label="Consent"`, `role="dialog" aria-label="Consent" aria-hidden="true" style="position:fixed;top:20px;left:20px"`)
			content = strings.ReplaceAll(content, `<button aria-label="Agree" onclick="document.body.dataset.agreed='yes'">Agree</button>`, `<a role="button" tabindex="0" onclick="document.body.dataset.agreed='yes'">Agree</a>`)
		}
		fmt.Fprint(w, content)
	}))
	defer server.Close()
	pg, err := b.Page(proto.TargetCreateTarget{URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	pg = pg.Timeout(10 * time.Second)
	if err := pg.WaitLoad(); err != nil {
		t.Fatal(err)
	}
	refs := NewRefMap()
	assertScoped := func(t *testing.T, result *SnapshotResult, target *rod.Page) {
		t.Helper()
		if strings.Contains(result.Text, "Outside") || strings.Contains(result.Text, "Deep ancestor") || !strings.Contains(result.Text, "Agree") {
			t.Fatalf("selector escaped or lost dialog: %s", result.Text)
		}
		var agreeRef string
		for i := 1; i <= refs.Count(); i++ {
			ref := fmt.Sprintf("ref%d", i)
			entry, _ := refs.Get(ref)
			if entry.Role == "button" && entry.Name == "Agree" {
				agreeRef = ref
			}
		}
		if agreeRef == "" {
			t.Fatalf("Agree ref missing: %s", result.Text)
		}
		el, err := refs.ResolveElement(pg, agreeRef)
		if err != nil {
			t.Fatal(err)
		}
		if err := el.Click(proto.InputMouseButtonLeft, 1); err != nil {
			t.Fatal(err)
		}
		clicked, err := target.Eval(`() => document.body.dataset.agreed`)
		if err != nil || clicked.Value.Str() != "yes" {
			t.Fatalf("scoped ref did not click Agree: %v %v", clicked, err)
		}
		t.Logf("dialog-only snapshot and clickable %s:\n%s", agreeRef, result.Text)
	}
	for _, tc := range []struct {
		name, path, selector string
		dom, efficient       bool
	}{
		{"ignored consent full", "/ignored", `[role="dialog"]`, false, false},
		{"ignored consent efficient", "/ignored", `[role="dialog"]`, false, true},
		{"deep AX full", "/", `[role="dialog"]`, false, false},
		{"deep AX efficient", "/", `[role="dialog"]`, false, true},
		{"sparse fallback", "/sparse", `[role="dialog"]`, false, false},
		{"DOM scoped efficient", "/sparse", `#scope`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := pg.Navigate(server.URL + tc.path); err != nil {
				t.Fatal(err)
			}
			if err := pg.WaitLoad(); err != nil {
				t.Fatal(err)
			}
			opts := SnapshotOptions{Selector: tc.selector}
			if tc.efficient {
				opts.InteractiveOnly = true
				opts.Compact = true
				opts.MaxDepth = 6
				opts.MaxChars = 10000
			}
			var result *SnapshotResult
			var err error
			if tc.dom {
				if _, err := takeDOMSnapshot(pg, refs, SnapshotOptions{}); err != nil {
					t.Fatal(err)
				}
				result, err = takeDOMSnapshot(pg, refs, opts)
			} else {
				result, err = TakeSnapshot(pg, refs, opts)
			}
			if err != nil {
				t.Fatal(err)
			}
			assertScoped(t, result, pg)
			if tc.path == "/sparse" {
				entry, _ := refs.Get("ref1")
				if entry.CSSSelector == "" {
					t.Fatal("sparse fixture did not exercise DOM fallback")
				}
			}
		})
	}
	t.Run("ordinary page", func(t *testing.T) {
		if err := pg.Navigate(server.URL); err != nil {
			t.Fatal(err)
		}
		if err := pg.WaitLoad(); err != nil {
			t.Fatal(err)
		}
		result, err := TakeSnapshot(pg, refs, SnapshotOptions{})
		if err != nil || !strings.Contains(result.Text, "Outside") || !strings.Contains(result.Text, "Agree") {
			t.Fatalf("ordinary snapshot changed: %v %v", result, err)
		}
	})
	t.Run("bounded missing selector", func(t *testing.T) {
		start := time.Now()
		_, err := TakeSnapshot(pg, refs, SnapshotOptions{Selector: "#missing"})
		if err == nil || !strings.Contains(err.Error(), "selector") || time.Since(start) > 2*time.Second {
			t.Fatalf("missing selector must fail promptly, elapsed %s: %v", time.Since(start), err)
		}
	})
	t.Run("iframe DOM and AX refs", func(t *testing.T) {
		if err := pg.Navigate(server.URL + "/frame"); err != nil {
			t.Fatal(err)
		}
		if err := pg.WaitLoad(); err != nil {
			t.Fatal(err)
		}
		frameEl, err := pg.Element("#child")
		if err != nil {
			t.Fatal(err)
		}
		frame, err := frameEl.Frame()
		if err != nil {
			t.Fatal(err)
		}
		for _, dom := range []bool{false, true} {
			var result *SnapshotResult
			if dom {
				result, err = takeDOMSnapshot(frame, refs, SnapshotOptions{Selector: `[role="dialog"]`})
			} else {
				result, err = TakeSnapshot(pg, refs, SnapshotOptions{Frame: "#child", Selector: `[role="dialog"]`, MaxDepth: 6})
			}
			if err != nil {
				t.Fatal(err)
			}
			assertScoped(t, result, frame)
		}
		denseEl, err := pg.Element("#dense")
		if err != nil {
			t.Fatal(err)
		}
		dense, err := denseEl.Frame()
		if err != nil {
			t.Fatal(err)
		}
		result, err := TakeSnapshot(pg, refs, SnapshotOptions{Frame: "#dense", Selector: `[role="dialog"]`, InteractiveOnly: true, Compact: true, MaxDepth: 6})
		if err != nil {
			t.Fatal(err)
		}
		assertScoped(t, result, dense)
		ignoredEl, err := pg.Element("#ignored")
		if err != nil {
			t.Fatal(err)
		}
		ignored, err := ignoredEl.Frame()
		if err != nil {
			t.Fatal(err)
		}
		result, err = TakeSnapshot(pg, refs, SnapshotOptions{Frame: "#ignored", Selector: `[role="dialog"]`, InteractiveOnly: true, Compact: true, MaxDepth: 6})
		if err != nil {
			t.Fatal(err)
		}
		assertScoped(t, result, ignored)
	})
}
