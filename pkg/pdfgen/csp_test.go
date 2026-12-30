package pdfgen

import (
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
)

func TestRestrictedTemplateCarriesNonceCSPFirst(t *testing.T) {
	html := wrapInRestrictedHTMLTemplate("<p>x</p><script>alert(1)</script>", "N0nce")
	head := html[:strings.Index(html, "<style>")]
	if !strings.Contains(head, `http-equiv="Content-Security-Policy"`) || !strings.Contains(head, "script-src 'nonce-N0nce'") {
		t.Fatalf("CSP meta must precede content and require the nonce:\n%s", head)
	}
	for _, want := range []string{"connect-src 'none'", "frame-src 'none'", "default-src 'none'"} {
		if !strings.Contains(head, want) {
			t.Fatalf("CSP missing %q", want)
		}
	}
	if got := strings.Count(html, `nonce="N0nce"`); got != 2 {
		t.Fatalf("template scripts with nonce = %d, want 2 (runtime + init)", got)
	}
	if strings.Contains(html, "<script>alert(1)</script>") && strings.Contains(html, `<script nonce="N0nce">alert(1)`) {
		t.Fatal("untrusted script must not receive the nonce")
	}
}

type launchedBrowser struct{ b *rod.Browser }

func (l launchedBrowser) GetOrLaunch() (*rod.Browser, error) { return l.b, nil }

// Untrusted report markdown must not run scripts or reach the network from the
// PDF browser: an inline <script>, an event handler, an iframe and a fetch to a
// local server are all blocked, while the document still prints.
func TestConvertMarkdownToPDFChromeBlocksUntrustedScriptsAndRequests(t *testing.T) {
	if testing.Short() {
		t.Skip("launches Chrome")
	}
	bin, ok := launcher.LookPath()
	if !ok {
		t.Skip("no Chrome/Chromium installed")
	}
	var hits atomic.Int32
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		t.Logf("blocked request reached server: %s", r.URL.Path)
	}), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	u := "http://" + ln.Addr().String()

	l := launcher.New().Bin(bin).Headless(true)
	t.Cleanup(l.Cleanup) // kills Chrome and removes its profile dir
	url, err := l.Launch()
	if err != nil {
		t.Skipf("cannot launch Chrome: %v", err)
	}
	b := rod.New().ControlURL(url)
	if err := b.Connect(); err != nil {
		t.Skipf("cannot connect to Chrome: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })

	// Chrome writes document.title into the PDF /Title, so a script that ran
	// is visible in the output even without network access.
	md := "# Report\n\n" +
		"<script>document.title='PWNEDSCRIPT';fetch('" + u + "/script')</script>\n\n" +
		"<img src=x onerror=\"document.title='PWNEDHANDLER';fetch('" + u + "/onerror')\">\n\n" +
		"<iframe src=\"" + u + "/frame\"></iframe>\n\n" +
		"<img src=\"" + u + "/http-image\">\n"
	pdf, err := ConvertMarkdownToPDFChromeWithTimeout([]byte(md), launchedBrowser{b}, 20*time.Second)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.HasPrefix(string(pdf), "%PDF") {
		t.Fatalf("output is not a PDF")
	}
	if strings.Contains(string(pdf), "PWNED") {
		t.Fatal("untrusted script in report markdown executed in the PDF browser")
	}
	time.Sleep(300 * time.Millisecond)
	if n := hits.Load(); n != 0 {
		t.Fatalf("untrusted markdown reached the network %d time(s)", n)
	}
}
