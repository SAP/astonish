package k8s

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/remotecommand"
)

type homeReadExecutor func(context.Context, remotecommand.StreamOptions) error

func (f homeReadExecutor) StreamWithContext(ctx context.Context, o remotecommand.StreamOptions) error {
	return f(ctx, o)
}

func TestBotHomeOfflineCapability(t *testing.T) {
	var calls atomic.Int32
	b, h := sharedHomeFilesBackendForDomain(t, sandbox.FileServicePublic, func(http.ResponseWriter, *http.Request, *bufio.Reader, sandbox.FileServiceGrant) {
		calls.Add(1)
		t.Error("canceled artifact read reached file service")
	})
	reader, ok := any(b).(sandbox.BotHomeArtifactBackend)
	if !ok {
		t.Fatal("missing offline artifact capability")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if data, err := reader.ReadBotHomeArtifact(ctx, h, "artifact.txt", 12); !errors.Is(err, context.Canceled) || data != nil {
		t.Fatalf("canceled read: %q %v", data, err)
	}
	if calls.Load() != 0 || len(b.client.(*fake.Clientset).Actions()) != 0 {
		t.Fatal("canceled read started storage or compute work")
	}
}

func TestBotHomeOfflineReadCleanup(t *testing.T) {
	for _, mode := range []string{"success", "oversized", "exec-error", "cancel", "foreign-mount", "cleanup-error"} {
		t.Run(mode, func(t *testing.T) {
			var calls, dispatches atomic.Int32
			var failedTerminal atomic.Bool
			entered := make(chan struct{})
			artifact := []byte("artifact")
			b, h := sharedHomeFilesBackendForDomain(t, sandbox.FileServicePublic, func(w http.ResponseWriter, r *http.Request, _ *bufio.Reader, grant sandbox.FileServiceGrant) {
				calls.Add(1)
				if grant.Operation != "open" {
					t.Error("unexpected artifact operation", grant.Operation)
					return
				}
				if mode == "cancel" {
					w.WriteHeader(http.StatusOK)
					w.(http.Flusher).Flush()
					close(entered)
					// Read the open request body so net/http observes the client
					// disconnect instead of waiting indefinitely for server context.
					_, _ = io.Copy(io.Discard, r.Body)
					// Hold the response open until the client cancels; returning
					// early races cancellation with an unexpected-EOF response end.
					<-r.Context().Done()
					return
				}
				body := artifact
				if mode == "oversized" {
					body = bytes.Repeat([]byte("x"), 30) // Actual DATA exceeds the requested 12-byte limit.
				}
				metadata, err := json.Marshal(store.BotFileEntry{Path: "artifact.txt", SizeBytes: int64(len(body))})
				if err != nil {
					t.Error(err)
					return
				}
				sharedHomeFrame(w, 1, append(append(metadata, '\n'), body...))
				if mode == "exec-error" {
					// Preserve the old exec failure case as an exact, failed HTTP terminal.
					failedTerminal.Store(true)
					sharedHomeTerminal(w, grant, sandbox.FileServiceFailed)
					return
				}
				sharedHomeTerminal(w, grant, sandbox.FileServiceDurable)
			})
			closeSentinel := errors.New("artifact response close denied")
			closeInjected := false
			b.botStorage.Client.HTTP = &http.Client{Transport: homeReadbackRoundTripper(func(req *http.Request) (*http.Response, error) {
				dispatches.Add(1)
				resp, err := http.DefaultTransport.RoundTrip(req)
				if err == nil && mode == "cleanup-error" {
					resp.Body = &homeReadbackCloseFailure{ReadCloser: resp.Body, sentinel: closeSentinel, injected: &closeInjected}
				}
				return resp, err
			})}
			if mode == "foreign-mount" {
				h.Scope.UserID = "other" // Scoped binding mismatch denies before transport, not a helper mount inspection.
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if mode == "cancel" {
				go func() {
					select {
					case <-entered:
						cancel()
					case <-ctx.Done():
					}
				}()
			}
			data, err := b.ReadBotHomeArtifact(ctx, h, "artifact.txt", 12)
			if mode == "success" {
				if err != nil || !bytes.Equal(data, artifact) {
					t.Fatalf("artifact: %q %v", data, err)
				}
			} else if err == nil || data != nil {
				t.Fatalf("accepted %s: %q %v", mode, data, err)
			}
			switch mode {
			case "exec-error":
				if !failedTerminal.Load() || !strings.Contains(err.Error(), "file operation failed") {
					t.Fatalf("failed exact terminal not observed: %v", err)
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("handler-entry cancellation not observed: %v", err)
				}
			case "foreign-mount":
				if !errors.Is(err, sandbox.ErrFileServiceDenied) {
					t.Fatalf("foreign binding not denied: %v", err)
				}
			case "cleanup-error":
				if !closeInjected || !errors.Is(err, closeSentinel) {
					t.Fatalf("response Body.Close failure not observed: injected=%v err=%v", closeInjected, err)
				}
			}
			wantCalls := int32(1)
			if mode == "foreign-mount" {
				wantCalls = 0
			}
			if calls.Load() != wantCalls || dispatches.Load() != wantCalls {
				t.Fatalf("unexpected transport/replay: handlers=%d dispatches=%d want=%d", calls.Load(), dispatches.Load(), wantCalls)
			}
			// Obsolete pod cleanup/fence/reservation assertions are replaced by zero API
			// actions: HTTP mocks prove no helpers/exec, not physical kubelet/PVC cleanup.
			if actions := b.client.(*fake.Clientset).Actions(); len(actions) != 0 {
				t.Fatalf("artifact read created compute/helper metadata: %+v", actions)
			}
		})
	}
}

func TestBotHomeOfflineReadRejectsBeforeAPI(t *testing.T) {
	for _, mode := range []string{"nil", "foreign", "path", "limit", "unsupported"} {
		t.Run(mode, func(t *testing.T) {
			var calls, dispatches atomic.Int32
			b, h := sharedHomeFilesBackendForDomain(t, sandbox.FileServicePublic, func(w http.ResponseWriter, _ *http.Request, _ *bufio.Reader, grant sandbox.FileServiceGrant) {
				calls.Add(1)
				sharedHomeFrame(w, 1, []byte("{\"path\":\"artifact\",\"size_bytes\":8}\nartifact"))
				sharedHomeTerminal(w, grant, sandbox.FileServiceDurable)
			})
			b.botStorage.Client.HTTP = &http.Client{Transport: homeReadbackRoundTripper(func(req *http.Request) (*http.Response, error) {
				dispatches.Add(1)
				return http.DefaultTransport.RoundTrip(req)
			})}
			p := "artifact"
			limit := int64(12)
			switch mode {
			case "nil":
				h = nil
			case "foreign":
				h.Scope.UserID = "other"
			case "path":
				p = "../outside"
			case "limit":
				limit = sandbox.MaxBotHomeArtifactBytes + 1
			case "unsupported":
				b.botStorage = nil // Start with valid service/binding, then remove the capability.
			}
			if data, err := b.ReadBotHomeArtifact(context.Background(), h, p, limit); err == nil || data != nil {
				t.Fatalf("accepted invalid request: %q %v", data, err)
			}
			if calls.Load() != 0 || dispatches.Load() != 0 {
				t.Fatalf("invalid request reached transport: handlers=%d dispatches=%d", calls.Load(), dispatches.Load())
			}
			if actions := b.client.(*fake.Clientset).Actions(); len(actions) != 0 {
				t.Fatalf("invalid request reached Kubernetes API: %+v", actions)
			}
		})
	}
}

// Executes the exact production command, substituting only the mount root.
// Linux procfs and GNU coreutils are supplied by the production base image.
func TestBotHomeOfflineReadFilesystem(t *testing.T) {
	image := os.Getenv("ASTONISH_BOT_HOME_READER_TEST_IMAGE")
	if runtime.GOOS != "linux" && image == "" {
		t.Skip("requires Linux procfs or explicit ASTONISH_BOT_HOME_READER_TEST_IMAGE")
	}
	if image != "" {
		wd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("TMPDIR", wd)
	}
	for _, mode := range []string{"success", "owner", "missing-owner", "symlink", "directory-symlink", "oversized", "directory", "fifo"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			outside := t.TempDir()
			ref := "k8s-home-v1:owner"
			if err := os.Mkdir(filepath.Join(root, "data"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".owner"), []byte(ref+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(root, "data", "artifact")
			if err := os.WriteFile(file, []byte("artifact"), 0600); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "owner":
				os.WriteFile(filepath.Join(root, ".owner"), []byte("foreign\n"), 0600)
			case "missing-owner":
				os.Remove(filepath.Join(root, ".owner"))
			case "symlink":
				os.Remove(file)
				os.Symlink(filepath.Join(root, ".owner"), file)
			case "directory-symlink":
				os.RemoveAll(filepath.Join(root, "data"))
				os.WriteFile(filepath.Join(outside, "artifact"), []byte("foreign"), 0600)
				os.Symlink(outside, filepath.Join(root, "data"))
			case "oversized":
				os.WriteFile(file, []byte(strings.Repeat("x", 30)), 0600)
			case "directory":
				os.Remove(file)
				os.Mkdir(file, 0700)
			case "fifo":
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				if out, err := exec.Command("mkfifo", file).CombinedOutput(); err != nil {
					t.Fatalf("mkfifo: %s %v", out, err)
				}
			}
			script := strings.ReplaceAll(botHomeReadScript, mountBotHome, root)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script, "home-read", ref, "artifact", "12")
			if image != "" {
				cmd = exec.CommandContext(ctx, "docker", "container", "run", "--rm", "--network=none", "--entrypoint=/bin/sh", "--mount=type=bind,src="+root+",dst="+root+",readonly", "--mount=type=bind,src="+outside+",dst="+outside+",readonly", image, "-c", script, "home-read", ref, "artifact", "12")
			}
			out, err := cmd.Output()
			if ctx.Err() != nil {
				t.Fatalf("reader blocked: %v", ctx.Err())
			}
			if mode == "success" {
				if err != nil || string(out) != "artifact" {
					t.Fatalf("%q %v", out, err)
				}
			} else if err == nil || len(out) != 0 {
				t.Fatalf("accepted %s: %q", mode, out)
			}
		})
	}
}
