package k8s

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"
)

func TestBotHomeFilesRejectForgedContentMetadata(t *testing.T) {
	b, h, _ := localHomeFilesBackend(t)
	ref, err := b.PutBotContent(t.Context(), h, store.BotContentEvidence, 3, strings.NewReader("abc"), 7, func(f func() error) error { return f() })
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"kind", "revision"} {
		t.Run(field, func(t *testing.T) {
			forged := *ref
			if field == "kind" {
				forged.Kind = store.BotContentArtifact
			} else {
				forged.Revision++
			}
			s, err := b.OpenBotContent(t.Context(), h, forged, store.BotFileRange{})
			if err == nil {
				_ = s.Close()
				t.Fatal("forged immutable metadata accepted")
			}
		})
	}
}

func TestBotHomeFilesPrivateProspectiveQuota(t *testing.T) {
	for _, op := range []string{"put", "snapshot"} {
		t.Run(op, func(t *testing.T) {
			b, h, root := localHomeFilesBackend(t)
			private := filepath.Join(root, "private")
			if err := os.MkdirAll(private, 0700); err != nil {
				t.Fatal(err)
			}
			f, err := os.Create(filepath.Join(private, "prior-task-state"))
			if err != nil {
				t.Fatal(err)
			}
			if err = f.Truncate(512 << 20); err != nil {
				t.Fatal(err)
			}
			_ = f.Close()
			called := false
			barrier := func(f func() error) error { called = true; return f() }
			if op == "put" {
				_, err = b.PutBotContent(t.Context(), h, store.BotContentArtifact, 1, strings.NewReader("x"), 1, barrier)
			} else {
				if err = os.WriteFile(filepath.Join(root, "public/report.txt"), []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
				_, err = b.PublishBotArtifactSnapshot(t.Context(), h, "report.txt", "report.txt", barrier)
			}
			if err == nil || called {
				t.Fatalf("prospective private quota bypassed: barrier=%v err=%v", called, err)
			}
		})
	}
}

func TestBotHomeFilesPrivateSharedLock(t *testing.T) {
	b, h, root := localHomeFilesBackend(t)
	private := filepath.Join(root, "private")
	if err := os.MkdirAll(private, 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(private, ".workspace-lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	ready := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		_, err := b.PutBotContent(t.Context(), h, store.BotContentArtifact, 1, strings.NewReader("x"), 1, func(f func() error) error { ready <- struct{}{}; return f() })
		done <- err
	}()
	select {
	case <-ready:
		t.Error("immutable write bypassed Task workspace lock")
	case <-time.After(150 * time.Millisecond):
	}
	_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}

func TestBotHomeFilesCancelBlockedUpload(t *testing.T) {
	b, h, root := localHomeFilesBackend(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	done := make(chan error, 1)
	go func() {
		_, err := b.WriteBotHomeFile(ctx, h, store.BotFileWrite{Path: "upload.bin", SizeBytes: 2, Body: reader, CreateOnly: true, BeforeCommit: func(f func() error) error { return f() }})
		done <- err
	}()
	if _, err := writer.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled upload succeeded")
		}
	case <-time.After(time.Second):
		_ = reader.Close()
		<-done
		t.Fatal("cancelled upload did not interrupt the source reader")
	}
	if _, err := os.Stat(filepath.Join(root, "public/upload.bin")); !os.IsNotExist(err) {
		t.Fatal("cancelled upload published")
	}
}

// The shared HTTP protocol owns cancellation and terminal validation; it never
// creates an operation-owned pod, reservation, or exec transport.
func sharedHomeFilesBackend(t *testing.T, handler func(http.ResponseWriter, *http.Request, *bufio.Reader, sandbox.FileServiceGrant)) (*K8sBackend, *sandbox.BotHomeBinding) {
	t.Helper()
	return sharedHomeFilesBackendForDomain(t, sandbox.FileServicePublic, handler)
}

func sharedHomeFilesBackendForDomain(t *testing.T, domain sandbox.FileServiceDomain, handler func(http.ResponseWriter, *http.Request, *bufio.Reader, sandbox.FileServiceGrant)) (*K8sBackend, *sandbox.BotHomeBinding) {
	t.Helper()
	b, client := newBackendWithFakeClient(t)
	installSignedFileServiceFixture(t, b, domain, handler)
	b.execExecutorFactory = func(*rest.Config, string, *url.URL) (remoteExecutor, error) {
		t.Error("shared files attempted exec")
		return nil, errors.New("unexpected exec")
	}
	t.Cleanup(func() {
		for _, action := range client.(*fake.Clientset).Actions() {
			if action.GetResource().Resource != "configmaps" || (action.GetVerb() != "get" && action.GetVerb() != "create" && action.GetVerb() != "update") {
				t.Errorf("shared files used non-ledger Kubernetes API: %+v", action)
			}
		}
	})
	h, err := b.EnsureBotHome(t.Context(), sandbox.BotHomeScope{OrgID: "org", TeamID: "team", UserID: "user", BotID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	// Provisioning records the durable admission fence; operations under test
	// must remain API-free. Do not count initial Ensure as file-triggered work.
	client.(*fake.Clientset).ClearActions()
	return b, h
}

// installSignedFileServiceFixture configures b with a signed HTTP file-service
// fixture that verifies every grant. Provisioning "ensure" is acknowledged;
// all other operations must match domain and are delegated to handler.
func installSignedFileServiceFixture(t *testing.T, b *K8sBackend, domain sandbox.FileServiceDomain, handler func(http.ResponseWriter, *http.Request, *bufio.Reader, sandbox.FileServiceGrant)) {
	t.Helper()
	key := []byte(strings.Repeat("k", 32))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		reader := bufio.NewReader(r.Body)
		line, err := reader.ReadBytes('\n')
		var envelope sandbox.FileServiceRequest
		if err != nil || json.Unmarshal(line, &envelope) != nil {
			t.Error("invalid envelope", err)
			return
		}
		part, _, _ := strings.Cut(envelope.Capability, ".")
		raw, _ := base64.RawURLEncoding.DecodeString(part)
		var grant sandbox.FileServiceGrant
		if json.Unmarshal(raw, &grant) != nil {
			t.Error("invalid grant")
			return
		}
		signed, err := sandbox.SignFileServiceGrant(key, grant)
		if err != nil || signed != envelope.Capability || grant.RequestDigest != sandbox.FileServiceRequestDigest(envelope.Request) || grant.Binding.BackendID != "k8s" || grant.Namespace != sandbox.FileServiceSessions {
			t.Error("incorrect signed authority", err)
			return
		}
		if grant.Operation == "ensure" {
			if grant.Domain != sandbox.FileServicePublic {
				t.Error("wrong ensure domain")
				return
			}
			sharedHomeTerminal(w, grant, sandbox.FileServiceDurable)
			return
		}
		if grant.Domain != domain {
			t.Error("wrong file domain")
			return
		}
		handler(w, r, reader, grant)
	}))
	t.Cleanup(server.Close)
	b.SetFileService(&sandbox.FileServiceClient{URL: server.URL}, "files-test", "files", "shared-pvc", key)
}

func sharedHomeFrame(w io.Writer, kind byte, body []byte) {
	var header [5]byte
	header[0] = kind
	binary.BigEndian.PutUint32(header[1:], uint32(len(body)))
	_, _ = w.Write(header[:])
	_, _ = w.Write(body)
}
func sharedHomeTerminal(w io.Writer, grant sandbox.FileServiceGrant, state string) {
	raw, _ := json.Marshal(sandbox.FileServiceReceipt{OperationID: grant.OperationID, RequestDigest: grant.RequestDigest, State: state})
	sharedHomeFrame(w, 3, raw)
}

func TestBotHomeFilesCloseInterruptsPendingJoin(t *testing.T) {
	b, h := sharedHomeFilesBackend(t, func(w http.ResponseWriter, r *http.Request, _ *bufio.Reader, _ sandbox.FileServiceGrant) {
		sharedHomeFrame(w, 1, []byte("{\"path\":\"large.bin\",\"size_bytes\":1}\n"))
		_ = http.NewResponseController(w).Flush()
		_, _ = io.Copy(io.Discard, r.Body)
	})
	stream, err := b.OpenBotHomeFile(t.Context(), h, "large.bin", store.BotFileRange{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- stream.Close() }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Close did not interrupt pending HTTP response")
	}
}

func TestBotHomeFilesStreamProtocol(t *testing.T) {
	for _, mode := range []string{"large", "close", "cancel", "terminal", "truncated", "foreign-operation", "foreign-digest", "trailing"} {
		t.Run(mode, func(t *testing.T) {
			b, h := sharedHomeFilesBackend(t, func(w http.ResponseWriter, r *http.Request, _ *bufio.Reader, g sandbox.FileServiceGrant) {
				sharedHomeFrame(w, 1, []byte("{\"path\":\"large.bin\",\"size_bytes\":17825792}\n"))
				_ = http.NewResponseController(w).Flush()
				if mode == "close" || mode == "cancel" {
					_, _ = io.Copy(io.Discard, r.Body)
					return
				}
				if mode == "truncated" {
					return
				}
				block := make([]byte, 64<<10)
				for n := 0; n < 17<<20; n += len(block) {
					sharedHomeFrame(w, 1, block)
				}
				if mode == "terminal" {
					sharedHomeTerminal(w, g, sandbox.FileServiceFailed)
					return
				}
				if mode == "foreign-operation" {
					g.OperationID = uuid.NewString()
				}
				if mode == "foreign-digest" {
					g.RequestDigest = strings.Repeat("0", 64)
				}
				sharedHomeTerminal(w, g, sandbox.FileServiceDurable)
				if mode == "trailing" {
					_, _ = w.Write([]byte("x"))
				}
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stream, err := b.OpenBotHomeFile(ctx, h, "large.bin", store.BotFileRange{})
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			if mode == "close" {
				_ = stream.Close()
				return
			}
			if mode == "cancel" {
				cancel()
				_ = stream.Close()
				return
			}
			n, err := io.Copy(io.Discard, stream)
			if mode == "large" {
				if err != nil || n != 17<<20 {
					t.Fatalf("bytes=%d err=%v", n, err)
				}
			} else if err == nil {
				t.Fatal("invalid terminal accepted")
			}
		})
	}
}

func TestBotHomeFilesWriteProtocol(t *testing.T) {
	for _, mode := range []string{"success", "deny", "missing", "double", "cancel", "terminal", "foreign-operation", "foreign-digest"} {
		t.Run(mode, func(t *testing.T) {
			committed, dispatches, barriers := false, 0, 0
			b, h := sharedHomeFilesBackend(t, func(w http.ResponseWriter, r *http.Request, reader *bufio.Reader, g sandbox.FileServiceGrant) {
				dispatches++
				body := make([]byte, 3)
				if _, err := io.ReadFull(reader, body); err != nil || string(body) != "abc" {
					t.Error("bad upload", err)
					return
				}
				sharedHomeFrame(w, 2, nil)
				_ = http.NewResponseController(w).Flush()
				approval, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				if approval != "commit\n" {
					t.Error("unapproved mutation")
					return
				}
				committed = true
				sharedHomeFrame(w, 1, []byte("{\"path\":\"x.md\",\"size_bytes\":3}\n"))
				if mode == "terminal" {
					return
				}
				if mode == "foreign-operation" {
					g.OperationID = uuid.NewString()
				}
				if mode == "foreign-digest" {
					g.RequestDigest = strings.Repeat("0", 64)
				}
				sharedHomeTerminal(w, g, sandbox.FileServiceDurable)
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			barrier := func(f func() error) error {
				barriers++
				if mode == "missing" {
					return nil
				}
				if mode == "deny" {
					return store.ErrBotForbidden
				}
				if mode == "cancel" {
					cancel()
				}
				if err := f(); err != nil {
					return err
				}
				if mode == "double" {
					return f()
				}
				return nil
			}
			entry, err := b.WriteBotHomeFile(ctx, h, store.BotFileWrite{Path: "x.md", Body: strings.NewReader("abc"), SizeBytes: 3, CreateOnly: true, BeforeCommit: barrier})
			if mode == "success" {
				if err != nil || entry == nil || !committed {
					t.Fatal(entry, err, committed)
				}
			} else if err == nil || entry != nil {
				t.Fatal("mutation accepted", entry, err)
			}
			if mode == "terminal" || strings.HasPrefix(mode, "foreign-") {
				if !errors.Is(err, sandbox.ErrFileServiceUncertain) || !committed {
					t.Fatal("ambiguous commit hidden", err)
				}
			}
			if dispatches != 1 || barriers != 1 {
				t.Fatalf("mutation replayed: dispatches=%d barriers=%d", dispatches, barriers)
			}
			if (mode == "deny" || mode == "cancel" || mode == "missing") && committed {
				t.Fatal("unauthorized commit")
			}
		})
	}
}

// The actual always-running Linux service exercises openat2 confinement over
// signed HTTP. This fixture is not live kubelet/PVC evidence.
type panicLogWriter struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *panicLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if bytes.Contains(p, []byte("panic")) {
		w.buf.Write(p)
	}
	return len(p), nil
}

func (w *panicLogWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func localHomeFilesBackend(t *testing.T) (*K8sBackend, *sandbox.BotHomeBinding, string) {
	t.Helper()
	root := t.TempDir()
	key := []byte(strings.Repeat("k", 32))
	service, err := sandbox.NewFileService(sandbox.FileServiceConfig{Root: root, StorageInstanceID: "files-test", Audience: "files", SigningKey: key})
	if err != nil {
		t.Fatalf("Linux shared-service fixture required: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	server := httptest.NewUnstartedServer(service)
	// Any recovered handler panic (e.g. a concurrent Body.Read on a reused
	// duplex connection) is a protocol defect, never an ignorable log line.
	panics := &panicLogWriter{}
	server.Config.ErrorLog = log.New(panics, "", 0)
	server.Start()
	t.Cleanup(func() {
		server.Close()
		if msg := panics.String(); msg != "" {
			t.Errorf("file service handler panicked: %s", msg)
		}
	})
	b, client := newBackendWithFakeClient(t)
	b.SetFileService(&sandbox.FileServiceClient{URL: server.URL}, "files-test", "files", "shared-pvc", key)
	// Real API servers assign object UIDs; cleanup binds session metadata by UID.
	client.(*fake.Clientset).PrependReactor("create", "configmaps", func(a ktesting.Action) (bool, runtime.Object, error) {
		if cm := a.(ktesting.CreateAction).GetObject().(*corev1.ConfigMap); cm.UID == "" {
			cm.UID = types.UID(uuid.NewString())
		}
		return false, nil, nil
	})
	t.Cleanup(func() {
		if len(client.(*fake.Clientset).Actions()) != 0 {
			t.Error("file service used Kubernetes API")
		}
	})
	h, err := b.EnsureBotHome(t.Context(), sandbox.BotHomeScope{UserID: "user", BotID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	// Provisioning creates durable admission metadata; file operations below
	// remain API-free. Do not count initial Ensure as a file-triggered startup.
	client.(*fake.Clientset).ClearActions()
	public, err := b.botStorage.PublicSubpath(h)
	if err != nil {
		t.Fatal(err)
	}
	return b, h, filepath.Join(root, filepath.Dir(public))
}
func TestBotHomeFilesFilesystem(t *testing.T) {
	b, h, root := localHomeFilesBackend(t)
	ctx := t.Context()
	barrier := func(f func() error) error { return f() }
	payload := bytes.Repeat([]byte("files-first!\x00"), 1500000)
	sum := sha256.Sum256(payload)
	entry, e := b.WriteBotHomeFile(ctx, h, store.BotFileWrite{Path: "outputs/report.bin", Body: bytes.NewReader(payload), SizeBytes: int64(len(payload)), CreateOnly: true, BeforeCommit: barrier})
	if e != nil || entry.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("%+v %v", entry, e)
	}
	page, e := b.ListBotHomeFiles(ctx, h, ".", "", 1)
	if e != nil || len(page.Entries) != 1 || page.Entries[0].Path != "outputs" {
		t.Fatalf("%+v %v", page, e)
	}
	if entries, err := os.ReadDir(filepath.Join(root, "private")); err != nil || len(entries) != 0 {
		t.Fatal("public read modified private storage", err)
	}
	stat, e := b.StatBotHomeFile(ctx, h, "outputs/report.bin")
	if e != nil || stat.SizeBytes != int64(len(payload)) {
		t.Fatalf("%+v %v", stat, e)
	}
	stream, e := b.OpenBotHomeFile(ctx, h, "outputs/report.bin", store.BotFileRange{Offset: 12, Length: 131073})
	if e != nil {
		t.Fatal(e)
	}
	got, e := io.ReadAll(stream)
	if e != nil || !bytes.Equal(got, payload[12:12+131073]) {
		t.Fatalf("range %d %v", len(got), e)
	}
	_ = stream.Close()
	ref, e := b.PublishBotArtifactSnapshot(ctx, h, "outputs/report.bin", "report.bin", barrier)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = b.WriteBotHomeFile(ctx, h, store.BotFileWrite{Path: "outputs/report.bin", Body: strings.NewReader("new"), SizeBytes: 3, ExpectedSHA256: entry.SHA256, BeforeCommit: barrier}); e != nil {
		t.Fatal(e)
	}
	immutable, e := b.OpenBotContent(ctx, h, *ref, store.BotFileRange{})
	if e != nil {
		t.Fatal(e)
	}
	hash := sha256.New()
	n, e := io.Copy(hash, immutable)
	if e != nil || n != int64(len(payload)) || !bytes.Equal(hash.Sum(nil), sum[:]) {
		t.Fatalf("snapshot %d %v", n, e)
	}
	_ = immutable.Close()
	put, e := b.PutBotContent(ctx, h, store.BotContentArtifact, 3, strings.NewReader("abc"), 1, barrier)
	if e != nil {
		t.Fatal(e)
	}
	protected, e := b.OpenBotContent(ctx, h, *put, store.BotFileRange{})
	if e != nil {
		t.Fatal(e)
	}
	got, e = io.ReadAll(protected)
	if e != nil || string(got) != "abc" {
		t.Fatalf("%q %v", got, e)
	}
	_ = protected.Close()
	forged := *put
	forged.Scope.BotID = uuid.New()
	if _, e = b.OpenBotContent(ctx, h, forged, store.BotFileRange{}); e == nil {
		t.Fatal("cross-scope accepted")
	}
	for _, mode := range []string{"stale", "denied", "short"} {
		w := store.BotFileWrite{Path: "outputs/report.bin", Body: strings.NewReader("bad"), SizeBytes: 3, ExpectedSHA256: strings.Repeat("0", 64), BeforeCommit: barrier}
		s := sha256.Sum256([]byte("new"))
		if mode != "stale" {
			w.ExpectedSHA256 = hex.EncodeToString(s[:])
		}
		if mode == "denied" {
			w.BeforeCommit = func(func() error) error { return store.ErrBotForbidden }
		}
		if mode == "short" {
			w.SizeBytes = 5
		}
		writeCtx, cancelWrite := context.WithTimeout(ctx, time.Second)
		_, e = b.WriteBotHomeFile(writeCtx, h, w)
		cancelWrite()
		if e == nil {
			t.Fatal("invalid write accepted", mode)
		}
		data, e := os.ReadFile(filepath.Join(root, "public/outputs/report.bin"))
		if e != nil || string(data) != "new" {
			t.Fatal("prior file altered", mode)
		}
	}
}
func TestBotHomeFilesConfinement(t *testing.T) {
	b, h, root := localHomeFilesBackend(t)
	if e := os.WriteFile(filepath.Join(root, "public/good.txt"), []byte("ok"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(root, filepath.Join(root, "public/link")); e != nil {
		t.Fatal(e)
	}
	if e := os.Link(filepath.Join(root, "public/good.txt"), filepath.Join(root, "public/hard.txt")); e != nil {
		t.Fatal(e)
	}
	if e := syscall.Mkfifo(filepath.Join(root, "public/fifo"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, path := range []string{"../.owner", "/etc/passwd", "link/.owner", "good.txt", "hard.txt", "fifo", ".", "a//b"} {
		if stream, e := b.OpenBotHomeFile(t.Context(), h, path, store.BotFileRange{}); e == nil {
			_ = stream.Close()
			t.Fatal("unsafe path accepted", path)
		}
	}
	page, e := b.ListBotHomeFiles(t.Context(), h, ".", "", 0)
	// Shared storage validates the public tree before serving any operation.
	// A tree containing links or special files is denied, not silently filtered.
	if !errors.Is(e, sandbox.ErrFileServiceDenied) || page != nil {
		t.Fatalf("unsafe tree listing accepted %+v %v", page, e)
	}
}
func TestBotHomeFilesRejectBeforeAPI(t *testing.T) {
	b, h := sharedHomeFilesBackend(t, func(w http.ResponseWriter, _ *http.Request, _ *bufio.Reader, _ sandbox.FileServiceGrant) {
		http.Error(w, "denied", 403)
	})
	tests := []func() error{
		func() error { _, e := b.OpenBotHomeFile(t.Context(), nil, "x", store.BotFileRange{}); return e },
		func() error { _, e := b.OpenBotHomeFile(t.Context(), h, "x", store.BotFileRange{Offset: -1}); return e },
		func() error { _, e := b.ListBotHomeFiles(t.Context(), h, ".", "", 501); return e },
		func() error {
			_, e := b.WriteBotHomeFile(t.Context(), h, store.BotFileWrite{Path: "x", SizeBytes: 0, CreateOnly: true})
			return e
		},
		func() error {
			_, e := b.PutBotContent(t.Context(), h, store.BotContentArtifact, 0, nil, 1, nil)
			return e
		},
		func() error {
			_, e := b.StatBotHomeFile(t.Context(), h, "x")
			if !errors.Is(e, sandbox.ErrFileServiceDenied) {
				t.Fatalf("not unsupported: %v", e)
			}
			return e
		},
	}
	for i, f := range tests {
		if f() == nil {
			t.Fatalf("accepted %d", i)
		}
	}
}
