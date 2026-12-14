package k8s

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/SAP/astonish/pkg/store"
)

type homeReadbackRoundTripper func(*http.Request) (*http.Response, error)

func (f homeReadbackRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type homeReadbackCloseFailure struct {
	io.ReadCloser
	sentinel error
	injected *bool
}

func (b *homeReadbackCloseFailure) Close() error {
	err := b.ReadCloser.Close()
	*b.injected = true
	return errors.Join(err, b.sentinel)
}

func TestBotHomeContentReadbackAdapter(t *testing.T) {
	for _, mode := range []string{"valid", "deny", "double", "cancel", "corrupt-stage", "terminal"} {
		t.Run(mode, func(t *testing.T) {
			b, h, root := localHomeFilesBackend(t)
			privateRoot := filepath.Join(root, "private")
			terminalSentinel := errors.New("readback terminal failure")
			terminalInjected := false
			if mode == "terminal" {
				b.botStorage.Client.HTTP = &http.Client{Transport: homeReadbackRoundTripper(func(req *http.Request) (*http.Response, error) {
					resp, err := http.DefaultTransport.RoundTrip(req)
					if err != nil {
						return nil, err
					}
					resp.Body = &homeReadbackCloseFailure{ReadCloser: resp.Body, sentinel: terminalSentinel, injected: &terminalInjected}
					return resp, nil
				})}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			body := bytes.Repeat([]byte("stored\x00bytes\n"), 10000)
			barrier := func(f func() error) error {
				switch mode {
				case "deny":
					return store.ErrBotForbidden
				case "cancel":
					cancel()
				case "corrupt-stage":
					files, err := filepath.Glob(filepath.Join(privateRoot, "content-v1", ".stage-*"))
					if err != nil || len(files) != 1 {
						t.Fatal(files, err)
					}
					if err = os.WriteFile(files[0], bytes.Repeat([]byte("!"), len(body)), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if err := f(); err != nil {
					return err
				}
				if mode == "double" {
					return f()
				}
				return nil
			}
			ref, raw, err := b.PutBotContentReadback(ctx, h, store.BotContentEvidence, int64(len(body)), bytes.NewReader(body), 1, barrier)
			if mode != "valid" {
				if err == nil || ref != nil || raw != nil {
					t.Fatal("unsafe readback accepted", err)
				}
				if mode == "terminal" && (!terminalInjected || !errors.Is(err, terminalSentinel)) {
					t.Fatalf("terminal close failure not observed: injected=%v err=%v", terminalInjected, err)
				}
				return
			}
			if err != nil || !bytes.Equal(raw, body) {
				t.Fatal("readback", err)
			}
			disk, err := os.ReadFile(filepath.Join(privateRoot, ref.Key))
			if err != nil || !bytes.Equal(disk, raw) {
				t.Fatal("not stored bytes", err)
			}
			// Shared-service reads never allocate a Kubernetes attachment or reservation.
			if actions := b.client.(*fake.Clientset).Actions(); len(actions) != 0 {
				t.Fatalf("helper attachment or reservation used Kubernetes API: %+v", actions)
			}
		})
	}
}
