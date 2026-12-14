package k8s

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

func TestCompiledWorkspaceUnicodeReceipt(t *testing.T) {
	_, h, _ := warmHomeFilesFixture(t)
	entry := sandbox.BotHomeWorkspaceEntry{Path: "line\u2028break\u2029.txt", Digest: fmt.Sprintf("%x", sha256.Sum256(nil))}
	// Python ensure_ascii=False emits the separator characters literally.
	canonical := fmt.Sprintf(`[{"digest":"%s","executable":false,"path":"%s","size_bytes":0}]`, entry.Digest, entry.Path)
	r := &sandbox.BotHomeWorkspaceReceipt{ReceiptRef: "pub", PublicationID: "pub", TaskPath: "tasks/task", BindingKey: h.Scope.Key(), Entries: []sandbox.BotHomeWorkspaceEntry{entry}, Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(canonical)))}
	if err := validateWorkspaceReceipt(h, r); err != nil {
		t.Fatal(err)
	}
}

func TestCompiledWorkspaceJoinsRequestWriter(t *testing.T) {
	b, _, _ := warmHomeFilesFixture(t)
	b.execExecutorFactory = func(_ *rest.Config, _ string, _ *url.URL) (remoteExecutor, error) {
		return homeReadExecutor(func(_ context.Context, o remotecommand.StreamOptions) error {
			// A broken remote endpoint cannot claim success without consuming input.
			_, err := o.Stdout.Write([]byte("null\n"))
			return err
		}), nil
	}
	if err := b.executeWorkspaceCommand(t.Context(), "fixture", []string{"fixture"}, []byte(`{"op":"write"}`), nil); err == nil {
		t.Fatal("unconsumed request accepted")
	}
}

func warmCompiledWorkspaceHTTPFixture(t *testing.T, handler func(http.ResponseWriter, *http.Request, *bufio.Reader, sandbox.FileServiceGrant)) (*K8sBackend, *sandbox.BotHomeBinding, *fake.Clientset) {
	t.Helper()
	b, h := sharedHomeFilesBackendForDomain(t, sandbox.FileServiceWorkspace, handler)
	client := b.client.(*fake.Clientset)
	t.Cleanup(client.ClearActions)
	if _, err := b.CreateSession(t.Context(), sandbox.SessionSpec{SessionID: "canonical", BotHome: h, TemplateID: sandbox.BaseTemplateID}); err != nil {
		t.Fatal(err)
	}
	pod, err := client.CoreV1().Pods(b.cfg.Namespace).Get(t.Context(), podNameForSession("canonical"), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pod.UID = "physical-session"
	pod.Status.Phase = corev1.PodRunning
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: containerName, Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
	if _, err = client.CoreV1().Pods(b.cfg.Namespace).Update(t.Context(), pod, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err = b.BindBotHomeSession(h, "canonical"); err != nil {
		t.Fatal(err)
	}
	b.restConfig = &rest.Config{Host: "https://fake.invalid"}
	client.ClearActions()
	return b, h, client
}

func TestCompiledWorkspaceWarmNoHelper(t *testing.T) {
	var b *K8sBackend
	var h *sandbox.BotHomeBinding
	var calls atomic.Int32
	b, h, client := warmCompiledWorkspaceHTTPFixture(t, func(w http.ResponseWriter, _ *http.Request, _ *bufio.Reader, grant sandbox.FileServiceGrant) {
		calls.Add(1)
		raw, err := json.Marshal(map[string]any{"op": "read", "path": "tasks/task/state/x", "limit": int64(100), "binding": h.Scope.Key()})
		if err != nil {
			t.Error(err)
			return
		}
		binding, err := b.botStorage.Binding(h)
		if err != nil {
			t.Error(err)
			return
		}
		if grant.Operation != "read" || grant.RequestDigest != sandbox.FileServiceRequestDigest(raw) || grant.Binding != *binding {
			t.Errorf("incorrect workspace authority: %+v", grant)
			return
		}
		encoded, err := json.Marshal([]byte("value"))
		if err != nil {
			t.Error(err)
			return
		}
		sharedHomeFrame(w, 1, encoded)
		sharedHomeTerminal(w, grant, sandbox.FileServiceDurable)
	})
	data, err := b.ReadBotHomeWorkspace(t.Context(), h, "tasks/task/state/x", 100)
	if err != nil || string(data) != "value" {
		t.Fatalf("%q %v", data, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("workspace dispatches = %d, want 1", calls.Load())
	}
	if len(client.Actions()) != 0 {
		t.Fatalf("warm workspace used Kubernetes API: %+v", client.Actions())
	}
}

// Workspace fixture assertions read the generation's private tree independently
// of the signed service response. These are Linux service, not kubelet/PVC proofs.
func assertWorkspaceDiskBytes(t *testing.T, private, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(private, path))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("disk %s: got %q want %q err=%v", path, got, want, err)
	}
}

func assertWorkspaceDiskAbsent(t *testing.T, private, path string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(private, path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected disk destination %s: %v", path, err)
	}
}

func workspaceMalformedManifestReadback(t *testing.T) {
	for _, mode := range []string{"foreign-receipt", "invalid-snapshot"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			b, h := sharedHomeFilesBackendForDomain(t, sandbox.FileServiceWorkspace, func(w http.ResponseWriter, _ *http.Request, _ *bufio.Reader, grant sandbox.FileServiceGrant) {
				calls.Add(1)
				var value any = sandbox.BotHomeWorkspaceReceipt{BindingKey: "foreign"}
				if mode == "invalid-snapshot" {
					value = sandbox.BotHomeWorkspaceSnapshot{}
				}
				raw, err := json.Marshal(value)
				if err != nil {
					t.Error(err)
					return
				}
				sharedHomeFrame(w, 1, raw)
				sharedHomeTerminal(w, grant, sandbox.FileServiceDurable)
			})
			if mode == "foreign-receipt" {
				if r, err := b.ResolveBotHomeWorkspaceReceipt(t.Context(), h, "pub"); err == nil || r != nil {
					t.Fatalf("accepted foreign receipt: %+v %v", r, err)
				}
			} else {
				if r, err := b.SnapshotBotHomeWorkspace(t.Context(), h, "tasks/task", 1024); err == nil || r != nil {
					t.Fatalf("accepted invalid snapshot: %+v %v", r, err)
				}
			}
			if calls.Load() != 1 {
				t.Fatalf("malformed handler calls = %d", calls.Load())
			}
		})
	}
}

func workspaceGuardedPublication(t *testing.T) {
	for _, mode := range []string{"deny", "close-read", "close-resolve", "close-snapshot", "close-write", "close-publish"} {
		t.Run(mode, func(t *testing.T) {
			b, h, root := localHomeFilesBackend(t)
			private := filepath.Join(root, "private")
			q := sandbox.BotHomeWorkspacePublishRequest{TaskPath: "tasks/task", PublicationID: "pub", Files: []sandbox.BotHomeWorkspaceFile{{Path: "TASK.md", Data: []byte("assignment")}}}
			receipt, err := b.PublishBotHomeWorkspace(t.Context(), h, q)
			if err != nil {
				t.Fatal(err)
			}
			if err := b.WriteBotHomeWorkspace(t.Context(), h, sandbox.BotHomeWorkspaceFile{Path: "tasks/task/state/prior", Data: []byte("prior")}); err != nil {
				t.Fatal(err)
			}
			oldHead, err := os.ReadFile(filepath.Join(private, "tasks/task/.head"))
			if err != nil {
				t.Fatal(err)
			}
			sentinel := errors.New("workspace lease revoked")
			guardCalls := 0
			if mode == "deny" {
				ctx := sandbox.WithBotHomeWorkspaceCommitGuard(t.Context(), func(context.Context) error { guardCalls++; return sentinel })
				err := b.WriteBotHomeWorkspace(ctx, h, sandbox.BotHomeWorkspaceFile{Path: "tasks/task/state/value", Data: []byte("late")})
				if !errors.Is(err, sentinel) || guardCalls != 1 {
					t.Fatalf("late commit accepted: %v guard=%d", err, guardCalls)
				}
				assertWorkspaceDiskAbsent(t, private, "tasks/task/state/value")
				assertWorkspaceDiskBytes(t, private, "tasks/task/state/prior", []byte("prior"))
				assertWorkspaceDiskBytes(t, private, "tasks/task/.head", oldHead)
				assertWorkspaceDiskBytes(t, private, "tasks/task/.revisions/pub/TASK.md", []byte("assignment"))
				return
			}
			closeSentinel := errors.New("workspace HTTP response close failed")
			injected := false
			var dispatches atomic.Int32
			b.botStorage.Client.HTTP = &http.Client{Transport: homeReadbackRoundTripper(func(req *http.Request) (*http.Response, error) {
				dispatches.Add(1)
				resp, err := http.DefaultTransport.RoundTrip(req)
				if err != nil {
					return nil, err
				}
				resp.Body = &homeReadbackCloseFailure{ReadCloser: resp.Body, sentinel: closeSentinel, injected: &injected}
				return resp, nil
			})}
			ctx := sandbox.WithBotHomeWorkspaceCommitGuard(t.Context(), func(context.Context) error { guardCalls++; return nil })
			switch mode {
			case "close-read":
				var data []byte
				data, err = b.ReadBotHomeWorkspace(ctx, h, "tasks/task/TASK.md", 1024)
				if data != nil {
					t.Fatalf("unusable read returned %q", data)
				}
			case "close-resolve":
				var r *sandbox.BotHomeWorkspaceReceipt
				r, err = b.ResolveBotHomeWorkspaceReceipt(ctx, h, "pub")
				if r != nil {
					t.Fatalf("unusable receipt: %+v", r)
				}
			case "close-snapshot":
				var r *sandbox.BotHomeWorkspaceSnapshot
				r, err = b.SnapshotBotHomeWorkspace(ctx, h, "tasks/task", 1024)
				if r != nil {
					t.Fatalf("unusable snapshot: %+v", r)
				}
			case "close-write":
				err = b.WriteBotHomeWorkspace(ctx, h, sandbox.BotHomeWorkspaceFile{Path: "tasks/task/state/value", Data: []byte("committed")})
			case "close-publish":
				q.PublicationID, q.ExpectedDigest = "pub2", receipt.Digest
				var r *sandbox.BotHomeWorkspaceReceipt
				r, err = b.PublishBotHomeWorkspace(ctx, h, q)
				if r != nil {
					t.Fatalf("unusable publication: %+v", r)
				}
			}
			if !injected || !errors.Is(err, closeSentinel) || dispatches.Load() != 1 {
				t.Fatalf("close failure not preserved / replay: injected=%v dispatches=%d err=%v", injected, dispatches.Load(), err)
			}
			if mode == "close-write" || mode == "close-publish" {
				if !errors.Is(err, sandbox.ErrFileServiceUncertain) || guardCalls != 1 {
					t.Fatalf("post-approval uncertainty lost: guard=%d err=%v", guardCalls, err)
				}
				if mode == "close-write" {
					assertWorkspaceDiskBytes(t, private, "tasks/task/state/value", []byte("committed"))
				} else {
					assertWorkspaceDiskBytes(t, private, "tasks/task/.revisions/pub2/TASK.md", []byte("assignment"))
				}
			} else if guardCalls != 0 {
				t.Fatalf("read invoked commit guard: %d", guardCalls)
			}
			assertWorkspaceDiskBytes(t, private, "tasks/task/state/prior", []byte("prior"))
			assertWorkspaceDiskBytes(t, private, "tasks/task/.revisions/pub/TASK.md", []byte("assignment"))
		})
	}
}
