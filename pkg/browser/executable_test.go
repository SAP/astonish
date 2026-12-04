package browser

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestResolveExecutableInstalledOnly(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "chromium")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	home := func() (string, error) { return dir, nil }
	for _, tc := range []struct{ name, configured, goos, candidate string }{
		{"PATH", "", "linux", "chromium"},
		{"explicit", bin, "linux", bin},
		{"home", "~/chromium", "linux", bin},
		{"mac application", "", "darwin", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"},
		{"windows PATH", "", "windows", "chrome.exe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := func(name string) (string, error) {
				if name == tc.candidate {
					return bin, nil
				}
				return "", errors.New("missing")
			}
			got, err := resolveExecutable(tc.configured, tc.goos, lookup, home)
			if err != nil || got != bin {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
	for _, configured := range []string{"", filepath.Join(dir, "missing"), dir} {
		got, err := resolveExecutable(configured, "linux", func(string) (string, error) { return "", errors.New("missing") }, home)
		if got != "" || err == nil || !strings.Contains(err.Error(), "install") {
			t.Fatalf("expected actionable failure: %q %v", got, err)
		}
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(bin, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveExecutable(bin); err == nil {
			t.Fatal("nonexecutable accepted")
		}
	}
}

type rejectBrowserDownload struct{ calls int }

func (r *rejectBrowserDownload) RoundTrip(*http.Request) (*http.Response, error) {
	r.calls++
	return nil, errors.New("unexpected network download")
}

func TestLocalMissingBinaryDoesNotDownload(t *testing.T) {
	// Even with no browser installed, fail before Rod's downloader or profile setup.
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	transport := &rejectBrowserDownload{}
	original := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = original })
	m := NewManager(BrowserConfig{ChromePath: filepath.Join(dir, "missing-chrome"), UserDataDir: filepath.Join(dir, "profile")})
	defer m.Cleanup()
	if _, err := m.GetOrLaunch(); err == nil || !strings.Contains(err.Error(), "install Chromium") {
		t.Fatalf("unexpected error: %v", err)
	}
	if transport.calls != 0 {
		t.Fatalf("attempted %d downloads", transport.calls)
	}
	if _, err := os.Stat(m.config.UserDataDir); !os.IsNotExist(err) {
		t.Fatalf("profile created before prerequisite check: %v", err)
	}
}

func TestLocalHeadedFailureRemainsFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	bin := filepath.Join(dir, "chromium")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + argsFile + "'\necho 'display unavailable' >&2\nexit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISPLAY", ":999")
	m := NewManager(BrowserConfig{ChromePath: bin, Headless: false})
	defer m.Cleanup()
	if _, err := m.GetOrLaunch(); err == nil || !strings.Contains(err.Error(), "headed Chromium") {
		t.Fatalf("headed failure hidden: %v", err)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(args), "--headless") || strings.Count(string(args), "--remote-debugging-port") != 1 {
		t.Fatalf("unexpected retry/mode: %s", args)
	}
}

func TestBrowserDefaultHeadedAndHeadlessOptIn(t *testing.T) {
	if DefaultConfig().Headless || OverrideConfig(ConfigOverrides{}).Headless {
		t.Fatal("headed default lost")
	}
	yes := true
	if !OverrideConfig(ConfigOverrides{Headless: &yes}).Headless {
		t.Fatal("explicit headless ignored")
	}
}
