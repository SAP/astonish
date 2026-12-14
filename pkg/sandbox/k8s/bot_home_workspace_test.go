package k8s

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	corev1 "k8s.io/api/core/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
)

// These are fake API/exec protocol tests, NOT live Kubernetes certification.
func workspaceFake(t *testing.T, b *K8sBackend) *fake.Clientset {
	t.Helper()
	client := b.client.(*fake.Clientset)
	b.restConfig = &rest.Config{Host: "https://fake.invalid"}
	client.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		p := a.(k8stesting.CreateAction).GetObject().(*corev1.Pod)
		expectedImage := BotWorkspaceHelperImage
		if strings.HasPrefix(p.Name, "astn-home-files-") || (len(p.Spec.Containers[0].Command) > 0 && p.Spec.Containers[0].Command[0] == "/bin/sleep") {
			expectedImage = b.cfg.SandboxImage
		}
		if !safeBotWorkspacePod(p, p) || p.Spec.Containers[0].VolumeMounts[0].SubPath == "" || p.Spec.Containers[0].Image != expectedImage {
			t.Fatal("unsafe helper manifest")
		}
		p.UID = types.UID("owned-helper")
		p.Status.Phase = corev1.PodRunning
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: containerName, Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
		return false, nil, nil
	})
	return client
}

func TestRetainedWorkspaceAttachment(t *testing.T) {
	// Shared HTTP fixtures do not certify physical Kubernetes. The obsolete
	// helper reservation/owned-pod assertions become zero API/exec assertions:
	// retained reads must never recreate compute or attach a temporary helper.
	var calls atomic.Int32
	var transportCalls atomic.Int32
	var execCalls atomic.Int32
	var expectedBinding store.FileStorageBinding
	var expectedDigest string
	b, h := sharedHomeFilesBackendForDomain(t, sandbox.FileServiceWorkspace, func(w http.ResponseWriter, _ *http.Request, _ *bufio.Reader, g sandbox.FileServiceGrant) {
		calls.Add(1)
		if g.Binding != expectedBinding || g.Operation != "read" || g.RequestDigest != expectedDigest {
			t.Errorf("wrong retained workspace request: %+v", g)
			return
		}
		raw, _ := json.Marshal([]byte("retained"))
		sharedHomeFrame(w, 1, raw)
		sharedHomeTerminal(w, g, sandbox.FileServiceDurable)
	})
	binding, err := b.botStorage.Binding(h)
	if err != nil {
		t.Fatal(err)
	}
	expectedBinding = *binding
	request, _ := json.Marshal(map[string]any{"op": "read", "path": "tasks/task/state/x", "limit": 20, "binding": h.Scope.Key()})
	expectedDigest = sandbox.FileServiceRequestDigest(request)
	// Binding an absent canonical session is metadata-only and uses the valid
	// shared storage binding; no session or workload is created for file access.
	if err := b.BindBotHomeSession(h, "absent-canonical"); err != nil {
		t.Fatal(err)
	}
	b.botStorage.Client.HTTP = &http.Client{Transport: homeReadbackRoundTripper(func(req *http.Request) (*http.Response, error) {
		transportCalls.Add(1)
		return http.DefaultTransport.RoundTrip(req)
	})}
	b.execExecutorFactory = func(*rest.Config, string, *url.URL) (remoteExecutor, error) {
		execCalls.Add(1)
		return nil, errors.New("unexpected retained workspace exec")
	}
	data, err := b.ReadBotHomeWorkspace(t.Context(), h, "tasks/task/state/x", 20)
	if err != nil || !bytes.Equal(data, []byte("retained")) {
		t.Fatalf("retained read: %q %v", data, err)
	}
	if calls.Load() != 1 || transportCalls.Load() != 1 || execCalls.Load() != 0 {
		t.Fatalf("retained dispatch/replay: handler=%d transport=%d exec=%d", calls.Load(), transportCalls.Load(), execCalls.Load())
	}
	if actions := b.client.(*fake.Clientset).Actions(); len(actions) != 0 {
		t.Fatalf("retained read used API/helper resources or recreated workload: %+v", actions)
	}
}

func TestRetainedWorkspaceAttachmentOutageAndMismatch(t *testing.T) {
	// Pod inspection/fallback and helper ownership checks are obsolete on the
	// shared service path. Exercise transport failure and scoped admission denial
	// instead; neither failure may replay or fall back to API/exec/helper access.
	for _, mode := range []string{"outage", "mismatch"} {
		t.Run(mode, func(t *testing.T) {
			var transportCalls atomic.Int32
			var handlerCalls atomic.Int32
			var execCalls atomic.Int32
			b, h := sharedHomeFilesBackendForDomain(t, sandbox.FileServiceWorkspace, func(http.ResponseWriter, *http.Request, *bufio.Reader, sandbox.FileServiceGrant) {
				handlerCalls.Add(1)
				t.Error("unsafe retained workspace request reached handler")
			})
			if err := b.BindBotHomeSession(h, "canonical"); err != nil {
				t.Fatal(err)
			}
			outage := errors.New("retained workspace HTTP transport outage")
			b.botStorage.Client.HTTP = &http.Client{Transport: homeReadbackRoundTripper(func(*http.Request) (*http.Response, error) {
				transportCalls.Add(1)
				return nil, outage
			})}
			b.execExecutorFactory = func(*rest.Config, string, *url.URL) (remoteExecutor, error) {
				execCalls.Add(1)
				return nil, errors.New("unexpected retained workspace exec")
			}
			wantTransportCalls := int32(1)
			wantErr := outage
			if mode == "mismatch" {
				// Keep the encoded shared identity unchanged but alter the outer
				// scope: admission must reject this foreign binding before HTTP.
				h = h.Clone()
				h.Scope.UserID = "foreign-user"
				wantTransportCalls = 0
				wantErr = sandbox.ErrFileServiceDenied
			}
			data, err := b.ReadBotHomeWorkspace(t.Context(), h, "tasks/task/state/x", 20)
			if data != nil || !errors.Is(err, wantErr) {
				t.Fatalf("accepted %s: data=%q error=%v", mode, data, err)
			}
			if transportCalls.Load() != wantTransportCalls || handlerCalls.Load() != 0 || execCalls.Load() != 0 {
				t.Fatalf("failure dispatched/replayed/fell back: transport=%d want=%d handler=%d exec=%d", transportCalls.Load(), wantTransportCalls, handlerCalls.Load(), execCalls.Load())
			}
			if actions := b.client.(*fake.Clientset).Actions(); len(actions) != 0 {
				t.Fatalf("failure used API/helper fallback: %+v", actions)
			}
		})
	}
}

func TestBotHomeWorkspaceNilBindingFailsClosed(t *testing.T) {
	for _, mode := range []string{"configured", "unconfigured"} {
		t.Run(mode, func(t *testing.T) {
			var transportCalls atomic.Int32
			var handlerCalls atomic.Int32
			b, _ := sharedHomeFilesBackendForDomain(t, sandbox.FileServiceWorkspace, func(http.ResponseWriter, *http.Request, *bufio.Reader, sandbox.FileServiceGrant) {
				handlerCalls.Add(1)
			})
			b.botStorage.Client.HTTP = &http.Client{Transport: homeReadbackRoundTripper(func(req *http.Request) (*http.Response, error) {
				transportCalls.Add(1)
				return http.DefaultTransport.RoundTrip(req)
			})}
			client := b.client.(*fake.Clientset)
			if mode == "unconfigured" {
				b.botStorage = nil
			}
			data, err := b.ReadBotHomeWorkspace(t.Context(), nil, "tasks/task/state/x", 12)
			if !errors.Is(err, sandbox.ErrBotHomeUnsupported) || data != nil {
				t.Fatalf("nil binding: data=%q error=%v", data, err)
			}
			if transportCalls.Load() != 0 || handlerCalls.Load() != 0 || len(client.Actions()) != 0 {
				t.Fatalf("nil binding dispatched: transport=%d handler=%d API=%v", transportCalls.Load(), handlerCalls.Load(), client.Actions())
			}
		})
	}
}

func TestBotHomeWorkspaceProtocol(t *testing.T) {
	// These signed HTTP fixtures do not certify physical Kubernetes. The retained
	// mount/uid/image names now check scoped storage identity, not pod inspection;
	// token checks HTTP admission, not a pod's service-account token setting.
	// Old helper reservations/fenced deletions are inapplicable: no helper exists.
	for _, mode := range []string{"success", "oversized", "exec-error", "cancel", "mount", "uid", "token", "image", "cleanup", "ambiguous", "finalizer", "bad-json"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			var expectedBinding store.FileStorageBinding
			var expectedDigest string
			entered := make(chan struct{})
			b, h := sharedHomeFilesBackendForDomain(t, sandbox.FileServiceWorkspace, func(w http.ResponseWriter, r *http.Request, _ *bufio.Reader, g sandbox.FileServiceGrant) {
				calls.Add(1)
				if g.Binding != expectedBinding || g.Operation != "read" || g.RequestDigest != expectedDigest {
					t.Errorf("wrong signed workspace request: %+v", g)
					return
				}
				switch mode {
				case "cancel":
					close(entered)
					// Drain the open request pipe so disconnect/cancellation is
					// observed by net/http even before response headers exist.
					_, _ = io.Copy(io.Discard, r.Body)
					return
				case "token":
					w.WriteHeader(http.StatusForbidden)
					return
				case "oversized":
					var header [5]byte
					header[0] = 1
					binary.BigEndian.PutUint32(header[1:], 65537)
					_, _ = w.Write(header[:])
					return
				case "ambiguous":
					_, _ = w.Write([]byte{1, 0, 0, 0, 8, 'x'})
					return
				case "bad-json":
					sharedHomeFrame(w, 1, []byte("not-json"))
				default:
					raw, _ := json.Marshal([]byte("value"))
					sharedHomeFrame(w, 1, raw)
				}
				if mode == "exec-error" {
					sharedHomeTerminal(w, g, sandbox.FileServiceFailed)
					return
				}
				sharedHomeTerminal(w, g, sandbox.FileServiceDurable)
				if mode == "finalizer" {
					_, _ = w.Write([]byte("x"))
				}
			})
			var err error
			expected, err := b.botStorage.Binding(h)
			if err != nil {
				t.Fatal(err)
			}
			expectedBinding = *expected
			request, _ := json.Marshal(map[string]any{"op": "read", "path": "tasks/task/state/x", "limit": 12, "binding": h.Scope.Key()})
			expectedDigest = sandbox.FileServiceRequestDigest(request)
			closeSentinel := errors.New("workspace response close failed")
			closeInjected := false
			if mode == "cleanup" {
				b.botStorage.Client.HTTP = &http.Client{Transport: homeReadbackRoundTripper(func(req *http.Request) (*http.Response, error) {
					resp, err := http.DefaultTransport.RoundTrip(req)
					if err == nil {
						resp.Body = &homeReadbackCloseFailure{ReadCloser: resp.Body, sentinel: closeSentinel, injected: &closeInjected}
					}
					return resp, err
				})}
			}
			wantCalls := int32(1)
			switch mode {
			case "mount", "uid", "image":
				// Alter valid encoded storage identity without changing the outer
				// Bot scope: service admission must reject before HTTP dispatch.
				var ref struct {
					Storage store.FileStorageBinding `json:"storage"`
					Scope   sandbox.BotHomeScope     `json:"bot_scope"`
				}
				raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(h.Ref, "shared-files-v1:"))
				if err != nil || json.Unmarshal(raw, &ref) != nil {
					t.Fatal("invalid fixture binding", err)
				}
				switch mode {
				case "mount":
					ref.Storage.OwnerID = "foreign-team"
				case "uid":
					ref.Scope.UserID = "foreign-user"
				case "image":
					ref.Storage.StorageInstanceID = "foreign-instance"
				}
				raw, _ = json.Marshal(ref)
				copy := *h
				copy.Ref = "shared-files-v1:" + base64.RawURLEncoding.EncodeToString(raw)
				h = &copy
				wantCalls = 0
			}
			ctx, cancel := context.WithCancel(t.Context())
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
			data, err := b.ReadBotHomeWorkspace(ctx, h, "tasks/task/state/x", 12)
			if mode == "success" {
				if err != nil || !bytes.Equal(data, []byte("value")) {
					t.Fatalf("success: %q %v", data, err)
				}
			} else {
				if err == nil || data != nil {
					t.Fatalf("accepted %s: %q %v", mode, data, err)
				}
				switch mode {
				case "mount", "uid", "image", "token":
					if !errors.Is(err, sandbox.ErrFileServiceDenied) {
						t.Fatal(err)
					}
				case "cancel":
					if !errors.Is(err, context.Canceled) {
						t.Fatal(err)
					}
				case "cleanup":
					if !closeInjected || !errors.Is(err, closeSentinel) {
						t.Fatal("Close fault lost", err)
					}
				case "ambiguous":
					if !errors.Is(err, io.ErrUnexpectedEOF) {
						t.Fatal(err)
					}
				case "bad-json":
					var syntax *json.SyntaxError
					if !errors.As(err, &syntax) {
						t.Fatal(err)
					}
				case "oversized":
					if err.Error() != "file frame exceeds limit" {
						t.Fatal(err)
					}
				case "exec-error":
					if err.Error() != "file operation failed" {
						t.Fatal(err)
					}
				case "finalizer":
					if err.Error() != "terminal not closed" {
						t.Fatal(err)
					}
				}
			}
			if calls.Load() != wantCalls {
				t.Fatalf("dispatch/replay: got %d want %d", calls.Load(), wantCalls)
			}
			if actions := b.client.(*fake.Clientset).Actions(); len(actions) != 0 {
				t.Fatalf("workspace used API/exec/helper reservations: %+v", actions)
			}
		})
	}
}

func TestBotHomeWorkspaceRejectBeforeAPI(t *testing.T) {
	var calls atomic.Int32
	var transportCalls atomic.Int32
	b, h := sharedHomeFilesBackendForDomain(t, sandbox.FileServiceWorkspace, func(http.ResponseWriter, *http.Request, *bufio.Reader, sandbox.FileServiceGrant) { calls.Add(1) })
	b.botStorage.Client.HTTP = &http.Client{Transport: homeReadbackRoundTripper(func(req *http.Request) (*http.Response, error) {
		transportCalls.Add(1)
		return http.DefaultTransport.RoundTrip(req)
	})}
	client := b.client.(*fake.Clientset)
	ctx := t.Context()
	read := func(binding *sandbox.BotHomeBinding, path string, limit int64) error {
		data, err := b.ReadBotHomeWorkspace(ctx, binding, path, limit)
		if data != nil {
			t.Fatalf("unusable read output: %q", data)
		}
		return err
	}
	publication := sandbox.BotHomeWorkspacePublishRequest{PublicationID: "../pub", TaskPath: "tasks/task", Files: []sandbox.BotHomeWorkspaceFile{{Path: "TASK.md"}}}
	publicationError := "invalid workspace publication path"
	if err := publication.Validate(); err != nil {
		publicationError = err.Error() // Preserve request validation when it rejects first.
	}
	tests := []struct {
		name     string
		run      func() error
		want     string
		identity error
	}{
		{"nil-binding", func() error { return read(nil, "x", 12) }, "", sandbox.ErrBotHomeUnsupported},
		{"traversal", func() error { return read(h, "../x", 12) }, "invalid workspace read", nil},
		{"read-limit", func() error { return read(h, "x", sandbox.MaxBotHomeWorkspaceStateBytes+1) }, "invalid workspace read", nil},
		{"immutable-write", func() error {
			return b.WriteBotHomeWorkspace(ctx, h, sandbox.BotHomeWorkspaceFile{Path: "tasks/task/TASK.md"})
		}, "invalid workspace write", nil},
		{"executable-write", func() error {
			return b.WriteBotHomeWorkspace(ctx, h, sandbox.BotHomeWorkspaceFile{Path: "tasks/task/state/x", Executable: true})
		}, "invalid workspace write", nil},
		{"receipt", func() error {
			out, err := b.ResolveBotHomeWorkspaceReceipt(ctx, h, "../receipt")
			if out != nil {
				t.Fatal("unusable receipt output")
			}
			return err
		}, "invalid workspace receipt reference", nil},
		{"list", func() error {
			out, next, err := b.ListBotHomeWorkspace(ctx, h, "tasks/task", "", 101)
			if out != nil || next != "" {
				t.Fatal("unusable list output/continuation")
			}
			return err
		}, "invalid workspace list", nil},
		{"snapshot", func() error {
			out, err := b.SnapshotBotHomeWorkspace(ctx, h, "tasks/task", 0)
			if out != nil {
				t.Fatal("unusable snapshot output")
			}
			return err
		}, "invalid workspace snapshot", nil},
		{"publication", func() error {
			out, err := b.PublishBotHomeWorkspace(ctx, h, publication)
			if out != nil {
				t.Fatal("unusable publication output")
			}
			return err
		}, publicationError, nil},
		{"unavailable-service", func() error {
			b.botStorage = nil // File-service capability unavailable; no executor fallback.
			return read(h, "x", 12)
		}, "", sandbox.ErrBotHomeUnsupported},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run()
			if err == nil || (tc.identity != nil && !errors.Is(err, tc.identity)) || (tc.want != "" && err.Error() != tc.want) {
				t.Fatalf("got %v want %s / %v", err, tc.want, tc.identity)
			}
			if calls.Load() != 0 || transportCalls.Load() != 0 || len(client.Actions()) != 0 {
				t.Fatalf("invalid request dispatched: handler=%d transport=%d API=%+v", calls.Load(), transportCalls.Load(), client.Actions())
			}
		})
	}
}

// Linux fixtures exercise the compiled runtime and scoped descriptor opening.
// Non-Linux fixtures retain the legacy interpreter as a compatibility oracle;
// neither path alone certifies a live Kubernetes PVC/kubelet attachment.
func workspaceLocal(t *testing.T, root string, q map[string]any, out any) error {
	t.Helper()
	raw, e := json.Marshal(q)
	if e != nil {
		return e
	}
	if runtime.GOOS == "linux" && sandbox.IsCompiledWorkspaceOperation(q["op"]) {
		mount, err := os.Open(root)
		if err != nil {
			return err
		}
		defer mount.Close()
		mutate := q["op"] == "publish" || q["op"] == "write"
		home, private, err := sandbox.OpenBotHomeFileRoots(mount, strings.Repeat("a", 64), true, mutate)
		if err != nil {
			return err
		}
		defer home.Close()
		defer private.Close()
		var result bytes.Buffer
		err = sandbox.RunBotHomeWorkspace(private, bytes.NewReader(append(append(raw, '\n'), []byte("commit\ncommit\n")...)), &result)
		if err != nil {
			return err
		}
		if out != nil {
			return json.Unmarshal(bytes.ReplaceAll(result.Bytes(), []byte("WORKSPACE_READY\n"), nil), out)
		}
		return nil
	}
	mountinfo := filepath.Join(root, "mountinfo-fixture")
	if e := os.WriteFile(mountinfo, nil, 0600); e != nil {
		return e
	}
	program := strings.ReplaceAll(botWorkspaceProgram, "/proc/self/mountinfo", mountinfo)
	program = strings.Replace(program, "def ready():\n", "def ready():\n return\n", 1)
	cmd := exec.CommandContext(t.Context(), "python3", "-I", "-c", strings.ReplaceAll(program, mountBotHome, root))
	cmd.Stdin = bytes.NewReader(append(raw, '\n'))
	data, e := cmd.Output()
	if e != nil {
		return e
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}
func workspaceFixture(t *testing.T) (string, map[string]any) {
	t.Helper()
	root := t.TempDir()
	if e := os.Mkdir(filepath.Join(root, "data"), 0700); e != nil {
		t.Fatal(e)
	}
	owner := "owner"
	if runtime.GOOS == "linux" {
		owner = strings.Repeat("a", 64)
	}
	if e := os.WriteFile(filepath.Join(root, ".owner"), []byte(owner+"\n"), 0600); e != nil {
		t.Fatal(e)
	}
	return root, map[string]any{"owner": "owner", "binding": "scope"}
}
func TestBotHomeWorkspaceFilesystem(t *testing.T) {
	backend, home, root := localHomeFilesBackend(t)
	binding := home
	q := map[string]any{"binding": binding.Scope.Key()}
	// Keep the original operation sequence, but dispatch exclusively through the
	// public signed service adapters, never the legacy interpreter or fake exec.
	workspaceLocal := func(t *testing.T, _ string, q map[string]any, out any) error {
		t.Helper()
		var result any
		var err error
		switch q["op"] {
		case "publish":
			result, err = backend.PublishBotHomeWorkspace(t.Context(), home, q["request"].(sandbox.BotHomeWorkspacePublishRequest))
		case "snapshot":
			result, err = backend.SnapshotBotHomeWorkspace(t.Context(), home, q["path"].(string), 1024)
		case "resolve":
			result, err = backend.ResolveBotHomeWorkspaceReceipt(t.Context(), home, q["path"].(string))
		case "list":
			entries, next, e := backend.ListBotHomeWorkspace(t.Context(), home, q["path"].(string), q["after"].(string), q["limit"].(int))
			result, err = struct {
				Entries []sandbox.BotHomeWorkspaceEntry
				Next    string
			}{entries, next}, e
		case "write":
			err = backend.WriteBotHomeWorkspace(t.Context(), home, sandbox.BotHomeWorkspaceFile{Path: q["path"].(string), Data: q["data"].([]byte)})
		case "read":
			result, err = backend.ReadBotHomeWorkspace(t.Context(), home, q["path"].(string), 1024)
		default:
			t.Fatalf("unexpected operation: %v", q["op"])
		}
		if err != nil || out == nil {
			return err
		}
		raw, err := json.Marshal(result)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
	request := sandbox.BotHomeWorkspacePublishRequest{TaskPath: "tasks/task", PublicationID: "pub", Files: []sandbox.BotHomeWorkspaceFile{{Path: "TASK.md", Data: []byte("assignment")}, {Path: "scripts/helper.py", Data: []byte("print('ok')"), Executable: true}}}
	q["op"] = "publish"
	q["request"] = request
	var receipt sandbox.BotHomeWorkspaceReceipt
	if e := workspaceLocal(t, root, q, &receipt); e != nil {
		t.Fatal(e)
	}
	if e := validateWorkspaceReceipt(binding, &receipt); e != nil {
		t.Fatal(e)
	}
	originalReceipt, e := json.Marshal(receipt)
	if e != nil {
		t.Fatal(e)
	}
	// Retry reads existing immutable revision, never overwrites it.
	if e := workspaceLocal(t, root, q, &receipt); e != nil {
		t.Fatal(e)
	}
	retryReceipt, e := json.Marshal(receipt)
	if e != nil || !bytes.Equal(originalReceipt, retryReceipt) {
		t.Fatalf("immutable retry changed: %s %v", retryReceipt, e)
	}
	edited := request
	edited.Files = append([]sandbox.BotHomeWorkspaceFile(nil), request.Files...)
	edited.Files[0].Data = []byte("edited")
	q["request"] = edited
	if workspaceLocal(t, root, q, nil) == nil {
		t.Fatal("edited retry accepted")
	}
	assertWorkspaceDiskBytes(t, filepath.Join(root, "private"), "tasks/task/.revisions/pub/TASK.md", []byte("assignment"))
	assertWorkspaceDiskBytes(t, filepath.Join(root, "private"), ".receipts/pub", originalReceipt)
	q["op"] = "snapshot"
	q["path"] = "tasks/task"
	q["limit"] = int64(1024)
	var snap sandbox.BotHomeWorkspaceSnapshot
	if e := workspaceLocal(t, root, q, &snap); e != nil || len(snap.Files) != 2 || string(snap.Files[0].Data) != "assignment" || string(snap.Files[1].Data) != "print('ok')" || !snap.Files[1].Executable {
		t.Fatalf("%v %+v", e, snap)
	}
	q["op"] = "resolve"
	q["path"] = "pub"
	if e := workspaceLocal(t, root, q, &receipt); e != nil {
		t.Fatal(e)
	}
	q["op"] = "list"
	q["path"] = "tasks/task"
	q["limit"] = 1
	q["after"] = ""
	var page struct {
		Entries []sandbox.BotHomeWorkspaceEntry
		Next    string
	}
	if e := workspaceLocal(t, root, q, &page); e != nil || len(page.Entries) != 1 || page.Next != "TASK.md" {
		t.Fatalf("%v %+v", e, page)
	}
	entries, next, err := backend.ListBotHomeWorkspace(t.Context(), home, "tasks/task", page.Next, 1)
	if err != nil || len(entries) != 1 || entries[0].Path != "scripts/helper.py" || !entries[0].Executable || next != "" {
		t.Fatalf("list continuation: %+v %q %v", entries, next, err)
	}
	q["op"] = "write"
	q["path"] = "tasks/task/state/value"
	q["data"] = []byte("state")
	if e := workspaceLocal(t, root, q, nil); e != nil {
		t.Fatal(e)
	}
	q["op"] = "read"
	q["limit"] = 1024
	var data []byte
	if e := workspaceLocal(t, root, q, &data); e != nil || string(data) != "state" {
		t.Fatalf("%q %v", data, e)
	}
	q["path"] = "tasks/task/TASK.md"
	if e := workspaceLocal(t, root, q, &data); e != nil || string(data) != "assignment" {
		t.Fatalf("%q %v", data, e)
	}
	// New revision preserves mutable state; stale CAS cannot select another head.
	q["op"] = "publish"
	request.PublicationID = "pub2"
	request.ExpectedDigest = receipt.Digest
	q["request"] = request
	if e := workspaceLocal(t, root, q, &receipt); e != nil {
		t.Fatal(e)
	}
	secondHead, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	assertWorkspaceDiskBytes(t, filepath.Join(root, "private"), "tasks/task/.head", secondHead)
	request.PublicationID = "pub3"
	request.ExpectedDigest = ""
	q["request"] = request
	if workspaceLocal(t, root, q, nil) == nil {
		t.Fatal("stale CAS accepted")
	}
	assertWorkspaceDiskBytes(t, filepath.Join(root, "private"), "tasks/task/.head", secondHead)
	assertWorkspaceDiskBytes(t, filepath.Join(root, "private"), "tasks/task/state/value", []byte("state"))
	assertWorkspaceDiskAbsent(t, filepath.Join(root, "private"), ".receipts/pub3")
	q["op"] = "read"
	q["path"] = "tasks/task/state/value"
	if e := workspaceLocal(t, root, q, &data); e != nil || string(data) != "state" {
		t.Fatalf("%q %v", data, e)
	}
	// Exercise all public adapters against the same real signed service.
	if _, err := backend.ResolveBotHomeWorkspaceReceipt(t.Context(), home, "pub2"); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.SnapshotBotHomeWorkspace(t.Context(), home, "tasks/task", 1024); err != nil {
		t.Fatal(err)
	}
	if entries, next, err := backend.ListBotHomeWorkspace(t.Context(), home, "tasks/task", "", 1); err != nil || len(entries) != 1 || next != "TASK.md" {
		t.Fatalf("list: %v %q %v", entries, next, err)
	}
	if err := backend.WriteBotHomeWorkspace(t.Context(), home, sandbox.BotHomeWorkspaceFile{Path: "tasks/task/state/adapter", Data: []byte("adapter")}); err != nil {
		t.Fatal(err)
	}
	if data, err := backend.ReadBotHomeWorkspace(t.Context(), home, "tasks/task/state/adapter", 1024); err != nil || string(data) != "adapter" {
		t.Fatalf("read: %q %v", data, err)
	}
	request.PublicationID = "adapterpub"
	request.ExpectedDigest = receipt.Digest
	if _, err := backend.PublishBotHomeWorkspace(t.Context(), home, request); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(root, "private")
	for _, publication := range []string{"pub", "pub2", "adapterpub"} {
		assertWorkspaceDiskBytes(t, private, "tasks/task/.revisions/"+publication+"/TASK.md", []byte("assignment"))
		assertWorkspaceDiskBytes(t, private, "tasks/task/.revisions/"+publication+"/scripts/helper.py", []byte("print('ok')"))
		resolved, err := backend.ResolveBotHomeWorkspaceReceipt(t.Context(), home, publication)
		if err != nil || resolved.PublicationID != publication {
			t.Fatalf("manifest: %+v %v", resolved, err)
		}
		if len(resolved.Entries) != 2 || resolved.Entries[1].Path != "scripts/helper.py" || !resolved.Entries[1].Executable {
			t.Fatalf("executable manifest: %+v", resolved.Entries)
		}
		raw, err := json.Marshal(resolved)
		if err != nil {
			t.Fatal(err)
		}
		assertWorkspaceDiskBytes(t, private, ".receipts/"+publication, raw)
	}
	assertWorkspaceDiskBytes(t, private, "tasks/task/state/value", []byte("state"))
	assertWorkspaceDiskBytes(t, private, "tasks/task/state/adapter", []byte("adapter"))
	assertWorkspaceDiskAbsent(t, private, ".receipts/pub3")
	head, err := os.ReadFile(filepath.Join(private, "tasks/task/.head"))
	if err != nil {
		t.Fatal(err)
	}
	var selected sandbox.BotHomeWorkspaceReceipt
	if err := json.Unmarshal(head, &selected); err != nil || selected.PublicationID != "adapterpub" {
		t.Fatalf("selected head: %+v %v", selected, err)
	}

}
func TestBotHomeWorkspaceFilesystemRejects(t *testing.T) {
	for _, mode := range []string{"owner", "symlink", "ancestor", "hardlink", "tamper", "undeclared", "limit", "private", "quota"} {
		t.Run(mode, func(t *testing.T) {
			root, q := workspaceFixture(t)
			q["op"] = "publish"
			q["request"] = sandbox.BotHomeWorkspacePublishRequest{TaskPath: "tasks/task", PublicationID: "pub", Files: []sandbox.BotHomeWorkspaceFile{{Path: "TASK.md", Data: []byte("assignment")}}}
			if e := workspaceLocal(t, root, q, nil); e != nil {
				t.Fatal(e)
			}
			file := filepath.Join(root, "workspace-private/tasks/task/.revisions/pub/TASK.md")
			must := func(e error) {
				t.Helper()
				if e != nil {
					t.Fatal(e)
				}
			}
			q["op"] = "snapshot"
			q["path"] = "tasks/task"
			q["limit"] = 1024
			switch mode {
			case "owner":
				must(os.WriteFile(filepath.Join(root, ".owner"), []byte("foreign\n"), 0600))
			case "symlink":
				must(os.Remove(file))
				must(os.Symlink(filepath.Join(root, ".owner"), file))
			case "ancestor":
				must(os.Rename(filepath.Join(root, "workspace-private/tasks"), filepath.Join(root, "other")))
				must(os.Symlink(filepath.Join(root, "other"), filepath.Join(root, "workspace-private/tasks")))
			case "hardlink":
				must(os.Link(file, filepath.Join(root, "linked")))
			case "tamper":
				must(os.WriteFile(file, []byte("changed"), 0600))
			case "undeclared":
				must(os.WriteFile(filepath.Join(filepath.Dir(file), "extra"), []byte("extra"), 0600))
			case "limit":
				q["limit"] = 1
			case "private":
				q["op"] = "read"
				q["path"] = "tasks/task/.head"
			case "quota":
				f, e := os.Create(filepath.Join(root, "workspace-private/large"))
				must(e)
				must(f.Truncate(sandbox.MaxBotHomeWorkspaceBytes))
				must(f.Close())
				q["op"] = "write"
				q["path"] = "tasks/task/state/x"
				q["data"] = []byte("x")
			}
			if workspaceLocal(t, root, q, nil) == nil {
				t.Fatalf("accepted %s", mode)
			}
		})
	}
}

func TestBotHomeWorkspaceManifestReadback(t *testing.T) {
	workspaceMalformedManifestReadback(t)
}
