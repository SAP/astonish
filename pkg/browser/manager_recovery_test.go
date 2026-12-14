package browser

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/cdp"
)

type recoveryCDPClient struct {
	err   error
	calls []string
}

func (c *recoveryCDPClient) Event() <-chan *cdp.Event { return make(chan *cdp.Event) }
func (c *recoveryCDPClient) Call(ctx context.Context, _, method string, _ interface{}) ([]byte, error) {
	c.calls = append(c.calls, method)
	if c.err == nil {
		return []byte(`{"protocolVersion":"1.3","product":"Chrome/158","revision":"fixture","userAgent":"Chrome","jsVersion":"fixture"}`), nil
	}
	return nil, c.err
}

type recoveryCloser struct{ closes int }

func (c *recoveryCloser) Close() error { c.closes++; return nil }

func TestBrowserRecoveryClosedTransportSameScope(t *testing.T) {
	for _, failure := range []error{fmt.Errorf("write |1: %w", os.ErrClosed), io.EOF, io.ErrClosedPipe} {
		t.Run(failure.Error(), func(t *testing.T) {
			m := NewManager(BrowserConfig{})
			m.SandboxEnabled = true
			m.sessionID = "owner-session"
			type key struct{}
			ctx := context.WithValue(context.Background(), key{}, "overlay-chain")
			m.SetRequestContext(ctx)
			client := &recoveryCDPClient{err: failure}
			m.browser = rod.New().Client(client)
			m.incognito = rod.New().Client(client)
			m.containerName = "same-container"
			m.containerIP = "10.0.0.1"
			m.config.RemoteCDPURL = "ws://old:9222/devtools/browser/old"
			process := &recoveryCloser{}
			m.browserProcess = process
			disconnected := 0
			m.containerDisconnect = func() error { disconnected++; return nil }
			resolved := 0
			m.ContainerEnsureReadyFunc = func(got context.Context, id string) error {
				if got != ctx || id != "owner-session" {
					t.Fatalf("scope changed: %v %s", got, id)
				}
				return nil
			}
			stop := errors.New("fixture stops scoped resolve")
			m.ContainerResolveFunc = func(id string) (string, string, error) {
				resolved++
				if id != "owner-session" {
					t.Fatal(id)
				}
				return "", "", stop
			}
			start := time.Now()
			_, err := m.GetOrLaunch()
			if !errors.Is(err, stop) || resolved != 1 || time.Since(start) > time.Second {
				t.Fatalf("not bounded scoped recovery: %v resolves=%d", err, resolved)
			}
			if disconnected != 1 || process.closes != 1 || m.containerDisconnect != nil || m.browserProcess != nil || m.browser != nil || m.incognito != nil || m.config.RemoteCDPURL != "" {
				t.Fatalf("stale resources: disconnects=%d process=%d", disconnected, process.closes)
			}
			for _, method := range client.calls {
				if method != "Browser.getVersion" {
					t.Fatalf("recovery performed user effect: %s", method)
				}
			}
			_, err = m.GetOrLaunch()
			if !errors.Is(err, stop) || resolved != 2 || disconnected != 1 || process.closes != 1 {
				t.Fatalf("explicit retry ownership: %v %d", err, resolved)
			}
		})
	}
}

func TestBrowserRecoveryHealthyConnectionRetained(t *testing.T) {
	m := NewManager(BrowserConfig{})
	m.SandboxEnabled = true
	m.containerName = "owner-container"
	client := &recoveryCDPClient{}
	original := rod.New().Client(client)
	m.browser = original
	m.ContainerResolveFunc = func(string) (string, string, error) { t.Fatal("healthy browser re-resolved"); return "", "", nil }
	got, err := m.GetOrLaunch()
	if err != nil || got != original || len(client.calls) != 1 || client.calls[0] != "Browser.getVersion" {
		t.Fatalf("healthy browser changed: %v %v", got, err)
	}
}

func TestBrowserRecoveryFailedConnectClearsEndpoint(t *testing.T) {
	m := NewManager(BrowserConfig{RemoteCDPURL: "ws://stale:9222/devtools/browser/old"})
	m.SandboxEnabled = true
	m.sessionID = "owner"
	m.containerName = "owner-container"
	m.containerIP = "10.0.0.1"
	process := &recoveryCloser{}
	m.browserProcess = process
	m.ContainerDialFunc = func(string, int) (net.Conn, error) { return nil, io.ErrClosedPipe }
	_, err := m.GetOrLaunch()
	if err == nil || m.config.RemoteCDPURL != "" || m.containerName != "" || m.browserProcess != nil || process.closes != 1 {
		t.Fatalf("failed launch retained stale connection: %v %q closes=%d", err, m.config.RemoteCDPURL, process.closes)
	}
}
