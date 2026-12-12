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
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	kt "k8s.io/client-go/testing"
)

var _ interface {
	sandbox.BotHomeFilesBackend
	sandbox.BotHomeStreamArchiveBackend
	CreateBotHomeRestoreTarget(context.Context, sandbox.BotHomeScope) (*sandbox.BotHomeBinding, error)
} = (*K8sBackend)(nil)

func TestK8sRestoreGenerationArchiveAdmission(t *testing.T) {
	b, source, sourceDir := localHomeFilesBackend(t)
	ctx := t.Context()
	transport := &http.Transport{DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	audit := &restoreGenerationArchiveAudit{base: transport}
	client := *b.botStorage.Client
	httpClient := http.Client{}
	if client.HTTP != nil {
		httpClient = *client.HTTP
	}
	httpClient.Transport = audit
	client.HTTP = &httpClient
	b.botStorage.Client = &client
	commit := func(f func() error) error { return f() }
	if _, err := b.WriteBotHomeFile(ctx, source, store.BotFileWrite{Path: "source.txt", Body: strings.NewReader("abc"), SizeBytes: 3, CreateOnly: true, BeforeCommit: commit}); err != nil {
		t.Fatal(err)
	}
	content, err := b.PutBotContent(ctx, source, store.BotContentArtifact, int64(len("private-bytes")), strings.NewReader("private-bytes"), 1, commit)
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	manifest, err := b.ExportBotHomeArchive(ctx, source, &archive, archiveAllow)
	if err != nil || manifest == nil || manifest.Binding != source.Scope.Key() {
		t.Fatalf("real source export: %+v %v", manifest, err)
	}
	// Retain every exported file, including private content metadata, and compare
	// both physical bytes and manifest digests after each rejected invocation.
	files := make(map[string][]byte)
	var expectedArchive bytes.Buffer
	for _, entry := range manifest.Entries {
		root := "public"
		if entry.Root == sandbox.BotHomeArchivePrivate {
			root = "private"
		}
		if entry.Directory {
			continue
		}
		path := filepath.Join(root, entry.Path)
		data, err := os.ReadFile(filepath.Join(sourceDir, path))
		if err != nil || int64(len(data)) != entry.Size || sandbox.FileServiceRequestDigest(data) != entry.SHA256 {
			t.Fatalf("source manifest file %s: %v", path, err)
		}
		files[path] = data
		expectedArchive.Write(data)
	}
	if !bytes.Equal(expectedArchive.Bytes(), archive.Bytes()) || !bytes.Equal(files["public/source.txt"], []byte("abc")) || !bytes.Equal(files[filepath.Join("private", content.Key)], []byte("private-bytes")) || content.SHA256 != sandbox.FileServiceRequestDigest([]byte("private-bytes")) || content.Revision != 1 {
		t.Fatal("export did not retain exact public/private source bytes")
	}
	checkFiles := func(dir string) {
		t.Helper()
		for path, expected := range files {
			actual, err := os.ReadFile(filepath.Join(dir, path))
			if err != nil || !bytes.Equal(actual, expected) {
				t.Fatalf("changed retained file %s: %v", path, err)
			}
		}
	}
	sourceStorage, err := b.botStorage.Binding(source)
	if err != nil {
		t.Fatal(err)
	}
	beforeReserve := len(audit.snapshot(t))
	reserved := 0
	var journaled *sandbox.BotHomeBinding
	target, err := b.CreateBotHomeRestoreTargetFromSourceJournaled(ctx, source, func(h *sandbox.BotHomeBinding) error {
		reserved++
		journaled = h.Clone()
		if len(audit.snapshot(t)) != beforeReserve {
			t.Error("target allocation preceded journal reservation")
		}
		return nil
	})
	if err != nil || reserved != 1 || journaled == nil || !journaled.Equal(target) {
		t.Fatalf("from-source journaled allocation: %v reservations=%d", err, reserved)
	}
	requireOnlyRestoreTargetFenceCreate(t, b, target)
	targetStorage, err := b.botStorage.Binding(target)
	if err != nil {
		t.Fatal(err)
	}
	identity := *targetStorage
	identity.Generation = sourceStorage.Generation
	if identity != *sourceStorage || !store.CanonicalFileStorageUUID(targetStorage.Generation) || targetStorage.Generation == sourceStorage.Generation || target.Scope != source.Scope || target.Backend != source.Backend || target.Ref == source.Ref {
		t.Fatal("restore changed canonical resource identity or reused generation")
	}
	events := audit.snapshot(t)
	if len(events) != beforeReserve+1 || events[beforeReserve].grant.Operation != "ensure" || events[beforeReserve].grant.Binding != *targetStorage {
		t.Fatal("journaled allocation did not ensure exact target once")
	}
	before := len(events)
	if err := b.RestoreBotHomeArchive(ctx, source, manifest, bytes.NewReader(archive.Bytes()), archiveAllow); err == nil || errors.Is(err, sandbox.ErrBotHomeUnsupported) {
		t.Fatalf("populated source freshness not enforced: %v", err)
	}
	checkFiles(sourceDir)
	events = audit.snapshot(t)
	if len(events) != before+1 || events[before].grant.Binding != *sourceStorage || events[before].commits != 0 || events[before].terminal.State == sandbox.FileServiceDurable {
		t.Fatal("source restore committed, succeeded or replayed")
	}
	before = len(events)
	callbacks := 0
	if err := b.RestoreBotHomeArchive(ctx, target, manifest, bytes.NewReader(archive.Bytes()), func(c context.Context, admitted *sandbox.BotHomeBinding, op func(context.Context) error) error {
		callbacks++
		if !admitted.Equal(target) {
			t.Error("archive callback admitted another generation")
		}
		return op(c)
	}); err != nil {
		t.Fatal(err)
	}
	events = audit.snapshot(t)
	if len(events) != before+1 || callbacks != 1 {
		t.Fatal("successful restore replayed or lost admission callback")
	}
	success := events[before]
	expectedRequest, _ := json.Marshal(map[string]any{"op": "restore", "manifest": manifest, "binding": source.Scope.Key()})
	checkDurable := func(event restoreGenerationArchiveEvent, request []byte) {
		t.Helper()
		if event.grant.Binding != *targetStorage || event.grant.Domain != sandbox.FileServiceArchive || event.grant.Namespace != sandbox.FileServiceSessions || !bytes.Equal(event.request, request) || event.grant.RequestDigest != sandbox.FileServiceRequestDigest(request) || event.commits != 1 || event.terminal.State != sandbox.FileServiceDurable || event.terminal.OperationID != event.grant.OperationID || event.terminal.RequestDigest != event.grant.RequestDigest || !event.eof || !event.closed {
			t.Fatalf("lost signed identity/commit/durable closure: %+v", event)
		}
	}
	checkDurable(success, expectedRequest)
	sourcePublic, err := b.botStorage.PublicSubpath(source)
	if err != nil {
		t.Fatal(err)
	}
	sharedRoot := sourceDir
	for range strings.Split(filepath.Dir(sourcePublic), string(filepath.Separator)) {
		sharedRoot = filepath.Dir(sharedRoot)
	}
	targetPublic, err := b.botStorage.PublicSubpath(target)
	if err != nil {
		t.Fatal(err)
	}
	targetDir := filepath.Join(sharedRoot, filepath.Dir(targetPublic))
	if targetDir == sourceDir {
		t.Fatal("restore attached source generation")
	}
	checkFiles(targetDir)
	statePath := filepath.Join(targetDir, "private", ".archive-state")
	state, err := os.ReadFile(statePath)
	if err != nil || string(state) != "restoring\nverified\n" {
		t.Fatalf("restore verification not durable: %q %v", state, err)
	}
	receiptBytes, err := os.ReadFile(filepath.Join(targetDir, "control", success.grant.OperationID))
	var receipt sandbox.FileServiceReceipt
	if err != nil || json.Unmarshal(receiptBytes, &receipt) != nil || receipt != success.terminal {
		t.Fatalf("durable restore receipt differs from terminal: %v", err)
	}
	before = len(events)
	if err := b.RestoreBotHomeArchive(ctx, target, manifest, bytes.NewReader(archive.Bytes()), archiveAllow); err == nil || errors.Is(err, sandbox.ErrBotHomeUnsupported) {
		t.Fatalf("repeated target restore accepted: %v", err)
	}
	checkFiles(targetDir)
	if actual, err := os.ReadFile(statePath); err != nil || !bytes.Equal(actual, state) {
		t.Fatal("rejected restore changed durable private state", err)
	}
	events = audit.snapshot(t)
	if len(events) != before+1 || events[before].grant.OperationID == success.grant.OperationID || events[before].grant.Binding != *targetStorage || events[before].commits != 0 || events[before].terminal.State == sandbox.FileServiceDurable {
		t.Fatal("explicit second restore replayed or committed")
	}
	// Production purge order: close retirement admission, then purge. The
	// retirement is Kubernetes metadata only; it submits no file operation.
	before = len(events)
	if err := b.ReconcileBotHomeSessions(ctx, target, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if len(audit.snapshot(t)) != before {
		t.Fatal("retirement submitted a file operation")
	}
	if err := b.DeleteBotHome(ctx, target); err != nil {
		t.Fatalf("purge: %v events=%+v", err, audit.snapshot(t))
	}
	events = audit.snapshot(t)
	if len(events) != before+2 {
		t.Fatal("fresh purge did not probe then mutate exactly once")
	}
	purgeRequest, _ := json.Marshal(map[string]any{"op": "purge", "binding": target.Scope.Key()})
	purgeDigest := sandbox.FileServiceRequestDigest(purgeRequest)
	probeRequest, _ := json.Marshal(map[string]any{"op": "receipt", "original_digest": purgeDigest, "original_request": json.RawMessage(purgeRequest)})
	purge := events[before+1]
	checkProbe := func(event restoreGenerationArchiveEvent, state string) {
		t.Helper()
		if event.grant.Binding != *targetStorage || event.grant.Domain != sandbox.FileServiceReceipts || event.grant.Namespace != sandbox.FileServiceSessions || event.grant.Operation != "receipt" || event.grant.OperationID != purge.grant.OperationID || !bytes.Equal(event.request, probeRequest) || event.grant.RequestDigest != sandbox.FileServiceRequestDigest(probeRequest) || event.commits != 0 || event.terminal.OperationID != purge.grant.OperationID || event.terminal.RequestDigest != purgeDigest || event.terminal.State != state || !event.eof || !event.closed {
			t.Fatalf("lost exact receipt-only probe identity/closure: %+v", event)
		}
	}
	checkProbe(events[before], sandbox.FileServiceNotSubmitted)
	checkDurable(purge, purgeRequest)
	checkRetained := func() {
		t.Helper()
		for _, root := range []string{"public", "private"} {
			entries, err := os.ReadDir(filepath.Join(targetDir, root))
			if err != nil || len(entries) != 0 {
				t.Fatal("purge retained target payload", root, err)
			}
		}
		checkFiles(sourceDir)
		if info, err := os.Stat(sharedRoot); err != nil || !info.IsDir() {
			t.Fatal("purge deleted shared root", err)
		}
	}
	checkRetained()
	purgeReceiptPath := filepath.Join(targetDir, "control", purge.grant.OperationID)
	purgeReceipt, err := os.ReadFile(purgeReceiptPath)
	if err != nil || json.Unmarshal(purgeReceipt, &receipt) != nil || receipt != purge.terminal {
		t.Fatalf("durable purge receipt differs from terminal: %v", err)
	}
	before = len(events)
	if err := b.DeleteBotHome(ctx, target); err != nil {
		t.Fatalf("purge: %v events=%+v", err, audit.snapshot(t))
	}
	events = audit.snapshot(t)
	if len(events) != before+1 {
		t.Fatal("repeated deletion submitted an additional mutation")
	}
	checkProbe(events[before], sandbox.FileServiceDurable)
	if events[before].terminal != purge.terminal {
		t.Fatal("reconciliation changed durable purge receipt")
	}
	if actual, err := os.ReadFile(purgeReceiptPath); err != nil || !bytes.Equal(actual, purgeReceipt) {
		t.Fatal("repeated deletion rewrote durable purge receipt", err)
	}
	checkRetained()
	// Retirement/purge guards are Kubernetes metadata; the target purge itself
	// never creates compute or helpers.
	for _, a := range b.client.(*fake.Clientset).Actions() {
		if a.GetResource().Resource != "configmaps" && a.GetVerb() != "get" && a.GetVerb() != "list" {
			t.Fatalf("purge created compute/helpers: %v", a)
		}
	}
	b.client.(*fake.Clientset).ClearActions()
}

// Forward original duplex bodies; retain only the bounded first request envelope,
// seven-byte commit control and one response frame, never the full payload stream.
type restoreGenerationArchiveEvent struct {
	grant       sandbox.FileServiceGrant
	request     json.RawMessage
	commits     int
	terminal    sandbox.FileServiceReceipt
	eof, closed bool
}
type restoreGenerationArchiveAudit struct {
	base   http.RoundTripper
	mu     sync.Mutex
	events []*restoreGenerationArchiveEvent
	errors []error
}
type restoreGenerationArchiveBody struct {
	io.ReadCloser
	read  func([]byte, error)
	close func()
}

func (b *restoreGenerationArchiveBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read(p[:n], err)
	return n, err
}
func (b *restoreGenerationArchiveBody) Close() error {
	err := b.ReadCloser.Close()
	if b.close != nil {
		b.close()
	}
	return err
}
func (a *restoreGenerationArchiveAudit) snapshot(t *testing.T) []restoreGenerationArchiveEvent {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.errors) != 0 {
		t.Fatalf("stream audit failed: %v", a.errors)
	}
	result := make([]restoreGenerationArchiveEvent, len(a.events))
	for i, event := range a.events {
		result[i] = *event
	}
	return result
}
func (a *restoreGenerationArchiveAudit) RoundTrip(req *http.Request) (*http.Response, error) {
	event := &restoreGenerationArchiveEvent{}
	var envelope, tail []byte
	var decoded bool
	var remaining int64
	req.Body = &restoreGenerationArchiveBody{ReadCloser: req.Body, read: func(p []byte, _ error) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if !decoded {
			line, rest, complete := bytes.Cut(p, []byte{'\n'})
			if len(envelope)+len(line) > sandbox.MaxBotHomeArchiveManifestBytes+16384 {
				a.errors = append(a.errors, errors.New("request envelope exceeds bound"))
				return
			}
			envelope = append(envelope, line...)
			if !complete {
				return
			}
			decoded = true
			var q sandbox.FileServiceRequest
			if err := json.Unmarshal(envelope, &q); err != nil {
				a.errors = append(a.errors, err)
				return
			}
			part, _, _ := strings.Cut(q.Capability, ".")
			raw, err := base64.RawURLEncoding.DecodeString(part)
			if err == nil {
				err = json.Unmarshal(raw, &event.grant)
			}
			token, signErr := sandbox.SignFileServiceGrant([]byte(strings.Repeat("k", 32)), event.grant)
			if err != nil || signErr != nil || token != q.Capability || event.grant.RequestDigest != sandbox.FileServiceRequestDigest(q.Request) {
				a.errors = append(a.errors, errors.New("invalid signed request identity"))
				return
			}
			event.request = append(json.RawMessage(nil), q.Request...)
			var operation struct {
				Op, Binding string
				Manifest    *sandbox.BotHomeArchiveManifest
			}
			if err := json.Unmarshal(q.Request, &operation); err != nil {
				a.errors = append(a.errors, err)
				return
			}
			if operation.Op != event.grant.Operation {
				a.errors = append(a.errors, errors.New("operation differs from grant"))
			}
			if operation.Manifest != nil {
				for _, entry := range operation.Manifest.Entries {
					if !entry.Directory {
						remaining += entry.Size
					}
				}
			}
			a.events = append(a.events, event)
			p = rest
		}
		if event.grant.Operation != "restore" && event.grant.Operation != "purge" {
			return
		}
		if remaining > 0 {
			n := min(int64(len(p)), remaining)
			remaining -= n
			p = p[n:]
		}
		for _, c := range p {
			tail = append(tail, c)
			if len(tail) == len("commit\n") {
				if string(tail) != "commit\n" {
					a.errors = append(a.errors, errors.New("invalid restore/purge commit control"))
				} else {
					event.commits++
				}
				tail = tail[:0]
			}
		}
	}}
	resp, err := a.base.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	if resp.StatusCode != http.StatusOK {
		return resp, nil
	}
	a.mu.Lock()
	isReceipt := event.grant.Domain == sandbox.FileServiceReceipts
	a.mu.Unlock()
	if isReceipt {
		var raw []byte
		resp.Body = &restoreGenerationArchiveBody{ReadCloser: resp.Body, read: func(p []byte, err error) {
			a.mu.Lock()
			defer a.mu.Unlock()
			if len(raw)+len(p) > 4096 {
				a.errors = append(a.errors, errors.New("receipt JSON exceeds bound"))
				return
			}
			raw = append(raw, p...)
			if err == io.EOF {
				event.eof = true
				var query struct {
					OriginalDigest string `json:"original_digest"`
				}
				if json.Unmarshal(raw, &event.terminal) != nil || json.Unmarshal(event.request, &query) != nil || event.grant.Operation != "receipt" || event.terminal.OperationID != event.grant.OperationID || query.OriginalDigest == "" || event.terminal.RequestDigest != query.OriginalDigest || (event.terminal.State != sandbox.FileServiceNotSubmitted && event.terminal.State != sandbox.FileServiceDurable) {
					a.errors = append(a.errors, errors.New("invalid exact terminal receipt JSON"))
				}
			}
		}, close: func() { a.mu.Lock(); event.closed = true; a.mu.Unlock() }}
		return resp, nil
	}
	var frame []byte
	resp.Body = &restoreGenerationArchiveBody{ReadCloser: resp.Body, read: func(p []byte, err error) {
		a.mu.Lock()
		defer a.mu.Unlock()
		for len(p) > 0 {
			need := 5
			if len(frame) >= 5 {
				n := binary.BigEndian.Uint32(frame[1:5])
				if n > 64<<10 {
					a.errors = append(a.errors, errors.New("response frame exceeds bound"))
					return
				}
				need += int(n)
			}
			n := min(need-len(frame), len(p))
			frame = append(frame, p[:n]...)
			p = p[n:]
			if len(frame) >= 5 && len(frame) == 5+int(binary.BigEndian.Uint32(frame[1:5])) {
				if frame[0] == 3 {
					if err := json.Unmarshal(frame[5:], &event.terminal); err != nil {
						a.errors = append(a.errors, err)
					}
				}
				frame = frame[:0]
			}
		}
		if err == io.EOF {
			event.eof = true
		}
	}, close: func() { a.mu.Lock(); event.closed = true; a.mu.Unlock() }}
	return resp, nil
}

func restoreGenerationAuditClient(t *testing.T, b *K8sBackend, before func(sandbox.FileServiceGrant) error, lose bool) *restoreGenerationArchiveAudit {
	t.Helper()
	transport := &http.Transport{DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	audit := &restoreGenerationArchiveAudit{base: transport}
	b.botStorage.Client.HTTP = &http.Client{Transport: restoreGenerationEnsureTransport{audit: audit, before: before, lose: lose}}
	return audit
}

type restoreGenerationEnsureTransport struct {
	audit  *restoreGenerationArchiveAudit
	before func(sandbox.FileServiceGrant) error
	lose   bool
}

func (a restoreGenerationEnsureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(req.Body)
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var envelope sandbox.FileServiceRequest
	if err := json.Unmarshal(line, &envelope); err != nil {
		return nil, err
	}
	part, _, _ := strings.Cut(envelope.Capability, ".")
	raw, err := base64.RawURLEncoding.DecodeString(part)
	var grant sandbox.FileServiceGrant
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &grant); err != nil {
		return nil, err
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	if a.before != nil {
		if err := a.before(grant); err != nil {
			return nil, err
		}
	}
	original := req.Body
	req.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(line), reader), original}
	resp, err := a.audit.RoundTrip(req)
	if err == nil && a.lose && grant.Operation == "ensure" {
		_, drainErr := io.Copy(io.Discard, resp.Body)
		closeErr := resp.Body.Close()
		return nil, errors.Join(errors.New("lost ensure response after durable service execution"), drainErr, closeErr)
	}
	return resp, err
}

func restoreGenerationCheckEnsure(t *testing.T, b *K8sBackend, h *sandbox.BotHomeBinding, dir string, event restoreGenerationArchiveEvent) {
	t.Helper()
	binding, err := b.botStorage.Binding(h)
	if err != nil {
		t.Fatal(err)
	}
	request, _ := json.Marshal(map[string]any{"op": "ensure", "binding": h.Scope.Key()})
	if event.grant.Binding != *binding || event.grant.Operation != "ensure" || event.grant.Domain != sandbox.FileServicePublic || event.grant.Namespace != sandbox.FileServiceSessions || !bytes.Equal(event.request, request) || event.grant.RequestDigest != sandbox.FileServiceRequestDigest(request) || !event.eof || !event.closed || event.terminal.State != sandbox.FileServiceDurable || event.terminal.OperationID != event.grant.OperationID || event.terminal.RequestDigest != event.grant.RequestDigest {
		t.Fatalf("ensure lost exact canonical identity/durable closed receipt: %+v", event)
	}
	public, err := b.botStorage.PublicSubpath(h)
	if err != nil || filepath.Base(filepath.Dir(public)) != binding.Generation || filepath.Base(filepath.Dir(filepath.Dir(public))) != binding.ResourceID || filepath.Base(dir) != binding.Generation {
		t.Fatalf("wrong canonical generation directory: %s %v", public, err)
	}
	for _, name := range []string{"public", "private", "control"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			t.Fatalf("missing protected generation directory %s: %v", name, err)
		}
	}
	policy, err := os.ReadFile(filepath.Join(dir, "control/public-ownership-v1"))
	if err != nil || string(policy) != "root-idmap-v1\n" {
		t.Fatalf("wrong native generation ownership metadata: %q %v", policy, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "control", event.grant.OperationID))
	var receipt sandbox.FileServiceReceipt
	if err != nil || json.Unmarshal(raw, &receipt) != nil || !reflect.DeepEqual(receipt, event.terminal) {
		t.Fatalf("lost exact durable on-disk receipt: %s %v", raw, err)
	}
}

func TestK8sRestoreGenerationIdentity(t *testing.T) {
	b, source, sourceDir := localHomeFilesBackend(t)
	var journaled *sandbox.BotHomeBinding
	audit := restoreGenerationAuditClient(t, b, func(grant sandbox.FileServiceGrant) error {
		if grant.Operation != "ensure" {
			return errors.New("unexpected allocation operation")
		}
		binding, err := b.botStorage.Binding(source)
		if err != nil {
			return err
		}
		if grant.Binding != *binding {
			if journaled == nil {
				return errors.New("ensure before journal")
			}
			exact, err := b.botStorage.Binding(journaled)
			if err != nil || grant.Binding != *exact {
				return errors.New("ensure differs from journal")
			}
		}
		return nil
	}, false)
	if err := b.botStorage.Ensure(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	bindings := []*sandbox.BotHomeBinding{source}
	for range 2 {
		h, err := b.CreateBotHomeRestoreTargetFromSourceJournaled(t.Context(), source, func(h *sandbox.BotHomeBinding) error { journaled = h.Clone(); return nil })
		if err != nil || !h.Equal(journaled) {
			t.Fatalf("exact journaled target: %v", err)
		}
		requireOnlyRestoreTargetFenceCreate(t, b, h)
		bindings = append(bindings, h)
	}
	sourceBinding, err := b.botStorage.Binding(source)
	if err != nil {
		t.Fatal(err)
	}
	events := audit.snapshot(t)
	if len(events) != 3 {
		t.Fatalf("ensure replayed: %d", len(events))
	}
	seen := map[string]bool{}
	for i, h := range bindings {
		binding, err := b.botStorage.Binding(h)
		if err != nil {
			t.Fatal(err)
		}
		identity := *binding
		identity.Generation = sourceBinding.Generation
		if identity != *sourceBinding || h.Scope != source.Scope || !store.CanonicalFileStorageUUID(binding.Generation) || seen[binding.Generation] {
			t.Fatal("changed resource identity/reused generation")
		}
		seen[binding.Generation] = true
		public, err := b.botStorage.PublicSubpath(h)
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(filepath.Dir(sourceDir), binding.Generation)
		if filepath.Dir(filepath.Dir(public)) != filepath.Dir(filepath.Dir(mustRestorePublic(t, b, source))) {
			t.Fatal("not sibling public directories")
		}
		restoreGenerationCheckEnsure(t, b, h, dir, events[i])
	}
	for _, mode := range []string{"malformed", "scope", "backend", "instance"} {
		t.Run(mode, func(t *testing.T) {
			h := bindings[1].Clone()
			service := *b.botStorage
			switch mode {
			case "malformed":
				h.Ref += "../invalid"
			case "scope":
				h.Scope.UserID += "other"
			case "backend":
				h.Backend = sandbox.BackendKind("docker")
			case "instance":
				service.StorageInstanceID += "other"
			}
			if _, err := service.Binding(h); err == nil {
				t.Fatal("foreign/malformed reference admitted")
			}
			if err := service.Ensure(t.Context(), h); err == nil {
				t.Fatal("foreign generation ensured")
			}
		})
	}
	if len(audit.snapshot(t)) != 3 {
		t.Fatal("invalid binding submitted to service")
	}
}

func mustRestorePublic(t *testing.T, b *K8sBackend, h *sandbox.BotHomeBinding) string {
	t.Helper()
	public, err := b.botStorage.PublicSubpath(h)
	if err != nil {
		t.Fatal(err)
	}
	return public
}

func TestK8sRestoreGenerationJournalFailures(t *testing.T) {
	for _, mode := range []string{"deny", "cancel", "nil", "mutate", "lost-response", "corrupt-generation"} {
		t.Run(mode, func(t *testing.T) {
			b, source, sourceDir := localHomeFilesBackend(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var recorded *sandbox.BotHomeBinding
			submitted := 0
			audit := restoreGenerationAuditClient(t, b, func(grant sandbox.FileServiceGrant) error {
				submitted++
				if recorded == nil {
					return errors.New("ensure before journal")
				}
				binding, err := b.botStorage.Binding(recorded)
				if err != nil || grant.Binding != *binding || grant.Operation != "ensure" {
					return errors.New("ensure changed journaled target")
				}
				return nil
			}, mode == "lost-response")
			callback := func(h *sandbox.BotHomeBinding) error {
				recorded = h.Clone()
				switch mode {
				case "deny":
					return errors.New("journal denied")
				case "cancel":
					cancel()
				case "mutate":
					h.Ref = source.Ref
					h.Scope.UserID = "foreign"
					h.Backend = sandbox.BackendKind("docker")
				case "corrupt-generation":
					binding, err := b.botStorage.Binding(recorded)
					if err != nil {
						return err
					}
					dir := filepath.Join(filepath.Dir(sourceDir), binding.Generation)
					for _, name := range []string{"public", "private", "control"} {
						if err := os.MkdirAll(filepath.Join(dir, name), 0700); err != nil {
							return err
						}
					}
					return os.WriteFile(filepath.Join(dir, "control/public-ownership-v1"), []byte("corrupt\n"), 0600)
				}
				return nil
			}
			if mode == "nil" {
				callback = nil
			}
			h, err := b.CreateBotHomeRestoreTargetFromSourceJournaled(ctx, source, callback)
			events := audit.snapshot(t)
			fenceCreates := 0
			for _, a := range b.client.(*fake.Clientset).Actions() {
				if a.GetVerb() == "create" && a.GetResource().Resource == "configmaps" {
					fenceCreates++
				}
			}
			if (mode == "deny" || mode == "cancel" || mode == "nil") != (fenceCreates == 0) {
				t.Fatalf("fence allocation not exactly after authorized journal: creates=%d", fenceCreates)
			}
			b.client.(*fake.Clientset).ClearActions()
			if mode == "mutate" {
				if err != nil || !h.Equal(recorded) || submitted != 1 || len(events) != 1 {
					t.Fatalf("callback mutation affected exact allocation: %v", err)
				}
			} else if mode != "lost-response" && (err == nil || h != nil) {
				t.Fatalf("failed journal/admission succeeded: %v", err)
			}
			if mode == "deny" || mode == "cancel" || mode == "nil" {
				if submitted != 0 || len(events) != 0 {
					t.Fatal("allocated without authorized journal")
				}
				entries, err := os.ReadDir(filepath.Dir(sourceDir))
				if err != nil || len(entries) != 1 {
					t.Fatalf("failed callback allocated target: %v", err)
				}
				return
			}
			if submitted != 1 || len(events) != 1 || recorded == nil {
				t.Fatal("ensure replayed or lost cleanup target")
			}
			binding, err := b.botStorage.Binding(recorded)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(filepath.Dir(sourceDir), binding.Generation)
			if mode == "corrupt-generation" {
				policy, err := os.ReadFile(filepath.Join(dir, "control/public-ownership-v1"))
				if err != nil || string(policy) != "corrupt\n" || events[0].terminal.State == sandbox.FileServiceDurable {
					t.Fatal("service adopted/repaired corrupt generation")
				}
				if _, err := os.Stat(filepath.Join(dir, "control", events[0].grant.OperationID)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("corrupt admission wrote receipt: %v", err)
				}
			} else {
				restoreGenerationCheckEnsure(t, b, recorded, dir, events[0])
			}
			if _, err := os.Stat(filepath.Join(sourceDir, "public")); err != nil {
				t.Fatal("journal failure changed source", err)
			}
		})
	}
}

func TestK8sRestoreGenerationMountsAndFences(t *testing.T) {
	b, source := canonicalHomeTestBackend(t)
	target, err := b.botStorage.NewRestoreBinding(source)
	if err != nil {
		t.Fatal(err)
	}
	// Mirrors CreateBotHomeRestoreTarget*: the target owns a fresh active fence.
	if err := b.createRestoreTargetFence(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	binding, err := b.botStorage.Binding(target)
	if err != nil {
		t.Fatal(err)
	}
	public := mustRestorePublic(t, b, target)
	pod, err := b.buildPodManifest(sandbox.SessionSpec{SessionID: binding.ResourceID, BotHome: target})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.validatePodBotHome(pod, target); err != nil {
		t.Fatal(err)
	}
	if pod.Spec.AutomountServiceAccountToken == nil || *pod.Spec.AutomountServiceAccountToken {
		t.Fatal("compute receives service account token")
	}
	mounts := 0
	for _, c := range append(pod.Spec.InitContainers, pod.Spec.Containers...) {
		if c.Name == "bot-home-init" {
			t.Fatal("legacy initializer retained")
		}
		for _, m := range c.VolumeMounts {
			if m.Name == volumeBotHome {
				mounts++
				if c.Name != containerName || m.SubPath != public || m.MountPath != mountBotHome {
					t.Fatal("non-public/initializer mount", m)
				}
			}
		}
	}
	if mounts != 1 {
		t.Fatal("not one named public mount")
	}
	for _, mode := range []string{"source", "private", "root", "pvc", "alias", "initializer", "token"} {
		t.Run(mode, func(t *testing.T) {
			wrong := pod.DeepCopy()
			switch mode {
			case "pvc":
				for i := range wrong.Spec.Volumes {
					if wrong.Spec.Volumes[i].Name == volumeBotHome {
						wrong.Spec.Volumes[i].PersistentVolumeClaim.ClaimName += "other"
					}
				}
			case "alias":
				wrong.Spec.Volumes = append(wrong.Spec.Volumes, corev1.Volume{Name: "private-alias", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: b.botStorage.Volume}}})
			case "initializer":
				wrong.Spec.InitContainers = append(wrong.Spec.InitContainers, corev1.Container{Name: "injected", VolumeMounts: []corev1.VolumeMount{{Name: volumeBotHome, MountPath: "/private", SubPath: filepath.Dir(public) + "/private"}}})
			case "token":
				wrong.Spec.AutomountServiceAccountToken = botHomeBool(true)
			default:
				for i := range wrong.Spec.Containers[0].VolumeMounts {
					m := &wrong.Spec.Containers[0].VolumeMounts[i]
					if m.Name != volumeBotHome {
						continue
					}
					switch mode {
					case "source":
						m.SubPath = mustRestorePublic(t, b, source)
					case "private":
						m.SubPath = filepath.Dir(public) + "/private"
					case "root":
						m.SubPath = ""
					}
				}
			}
			if b.validatePodBotHome(wrong, target) == nil {
				t.Fatal("unsafe canonical mount accepted")
			}
		})
	}
	client := b.client.(*fake.Clientset)
	created, err := b.CreateSession(t.Context(), sandbox.SessionSpec{SessionID: binding.ResourceID, BotHome: target})
	if err != nil || created == nil {
		t.Fatalf("actual target create: %v", err)
	}
	cm, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(t.Context(), botHomeSessionName(binding.ResourceID), metav1.GetOptions{})
	if err != nil || cm.Immutable == nil || !*cm.Immutable {
		t.Fatal("session home not immutable", err)
	}
	rebuilt := &K8sBackend{cfg: b.cfg, client: b.client, sessions: b.sessions, botStorage: b.botStorage}
	recovered, err := rebuilt.sessionBotHome(t.Context(), binding.ResourceID, nil, true)
	if err != nil || !recovered.Equal(target) || recovered.Equal(source) {
		t.Fatal("reconstruction lost generation", err)
	}
	if _, err := rebuilt.CreateSession(t.Context(), sandbox.SessionSpec{SessionID: binding.ResourceID, BotHome: target}); err != nil {
		t.Fatal("idempotent target create", err)
	}
	client.ClearActions()
	if _, err := rebuilt.CreateSession(t.Context(), sandbox.SessionSpec{SessionID: binding.ResourceID, BotHome: source}); err == nil {
		t.Fatal("immutable target changed to source")
	}
	for _, a := range client.Actions() {
		if a.GetVerb() == "create" && a.GetResource().Resource == "pods" {
			t.Fatal("conflicting create submitted pod")
		}
	}
	if botHomeFenceName(target) == botHomeFenceName(source) {
		t.Fatal("shared generation fences")
	}
	sourceToken, err := b.reserveBotHome(t.Context(), source, "source-writer")
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []*sandbox.BotHomeBinding{target, source} {
		cm, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(t.Context(), botHomeFenceName(h), metav1.GetOptions{})
		var rs map[string]botHomeReservation
		if err != nil || json.Unmarshal([]byte(cm.Data["reservations"]), &rs) != nil {
			t.Fatal("lost generation fence", err)
		}
		if h.Equal(source) {
			if rs[sourceToken] != (botHomeReservation{Pod: "source-writer", Pending: true}) || len(rs) != 1 {
				t.Fatal("source reservation changed")
			}
		} else {
			for _, r := range rs {
				if r.Pod != podNameForSession(binding.ResourceID) || r.Pending {
					t.Fatal("target reservation changed")
				}
			}
		}
	}
	// Compute admission only: raw DeleteBotHome does not consult these fences.
	// This proves no active-compute purge authorization safety.
	for _, state := range []botHomeFenceState{botHomeDeleting, botHomeDeleted} {
		cm, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(t.Context(), botHomeFenceName(target), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		cm.Data["state"] = string(state)
		if _, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Update(t.Context(), cm, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		client.ClearActions()
		if _, err := rebuilt.CreateSession(t.Context(), sandbox.SessionSpec{SessionID: binding.ResourceID, BotHome: target}); err == nil {
			t.Fatal("deleting/deleted target created compute")
		}
		for _, a := range client.Actions() {
			if a.GetVerb() == "create" && a.GetResource().Resource == "pods" {
				t.Fatal("fenced target submitted pod")
			}
		}
		if _, err := rebuilt.reserveBotHome(t.Context(), source, "source-independent"); err != nil {
			t.Fatal("target fence blocked source", err)
		}
	}
	// Reverse direction: source deletion cannot fence the retained target session.
	targetFence, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(t.Context(), botHomeFenceName(target), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	targetFence.Data["state"] = string(botHomeActive)
	if _, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Update(t.Context(), targetFence, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, state := range []botHomeFenceState{botHomeDeleting, botHomeDeleted} {
		sourceFence, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(t.Context(), botHomeFenceName(source), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		sourceFence.Data["state"] = string(state)
		if _, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Update(t.Context(), sourceFence, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		client.ClearActions()
		if _, err := rebuilt.CreateSession(t.Context(), sandbox.SessionSpec{SessionID: "source-fenced-executor", BotHome: source}); err == nil {
			t.Fatal("deleting/deleted source created compute")
		}
		for _, a := range client.Actions() {
			if a.GetVerb() == "create" && a.GetResource().Resource == "pods" {
				t.Fatal("fenced source submitted pod")
			}
		}
		if _, err := rebuilt.CreateSession(t.Context(), sandbox.SessionSpec{SessionID: binding.ResourceID, BotHome: target}); err != nil {
			t.Fatal("source fence blocked target", err)
		}
	}
}

// requireOnlyRestoreTargetFenceCreate proves restore-target provisioning made
// exactly one Kubernetes call: a no-adopt create of the target's own fence.
func requireOnlyRestoreTargetFenceCreate(t *testing.T, b *K8sBackend, target *sandbox.BotHomeBinding) {
	t.Helper()
	client := b.client.(*fake.Clientset)
	actions := client.Actions()
	if len(actions) != 1 || actions[0].GetVerb() != "create" || actions[0].(kt.CreateAction).GetObject().(*corev1.ConfigMap).Name != botHomeFenceName(target) {
		t.Fatalf("restore target provisioning actions: %v", actions)
	}
	client.ClearActions()
}
