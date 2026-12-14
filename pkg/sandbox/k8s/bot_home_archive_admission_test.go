package k8s

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

func signedK8sArchivePayload(t *testing.T, w http.ResponseWriter, reader *bufio.Reader, g sandbox.FileServiceGrant, h *sandbox.BotHomeBinding) sandbox.BotHomeArchiveManifest {
	t.Helper()
	var ref struct {
		Storage store.FileStorageBinding `json:"storage"`
		Scope   sandbox.BotHomeScope     `json:"bot_scope"`
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(h.Ref, "shared-files-v1:"))
	if err != nil || json.Unmarshal(raw, &ref) != nil || ref.Scope != h.Scope || g.Binding != ref.Storage || g.Operation != "export" || g.Domain != sandbox.FileServiceArchive {
		t.Error("archive grant does not match requested owner/binding", err)
		return sandbox.BotHomeArchiveManifest{}
	}
	// The shared fixture verifies the signature and digest against the decoded
	// envelope. Pin that digest to the exact expected decoded export request too.
	request, err := json.Marshal(map[string]any{"op": "export", "binding": h.Scope.Key()})
	if err != nil || g.RequestDigest != sandbox.FileServiceRequestDigest(request) {
		t.Error("archive request binding differs from requested scope", err)
		return sandbox.BotHomeArchiveManifest{}
	}
	digest := sha256.Sum256([]byte("abc"))
	m := sandbox.BotHomeArchiveManifest{Version: 1, Binding: h.Scope.Key(), Entries: []sandbox.BotHomeArchiveEntry{{Root: sandbox.BotHomeArchiveHome, Path: "exact.txt", Size: 3, SHA256: hex.EncodeToString(digest[:]), Mode: 0600}}}
	if err := m.Validate(); err != nil {
		t.Error(err)
		return m
	}
	raw, err = json.Marshal(m)
	if err != nil {
		t.Error(err)
		return m
	}
	sharedHomeFrame(w, 1, append(raw, '\n'))
	sharedHomeFrame(w, 2, nil)
	if err := http.NewResponseController(w).Flush(); err != nil {
		t.Error(err)
		return m
	}
	commit, err := reader.ReadString('\n')
	if err != nil || commit != "commit\n" {
		t.Error("missing exact archive commit", commit, err)
		return m
	}
	sharedHomeFrame(w, 1, []byte("abc"))
	return m
}

func TestK8sArchiveMissingEvidenceNeverProvisions(t *testing.T) {
	for _, mode := range []string{"missing-service", "transport", "missing-admission", "denied-admission", "denied-grant", "foreign-user", "foreign-team", "foreign-org", "foreign-bot"} {
		t.Run(mode, func(t *testing.T) {
			var dispatch atomic.Int32
			b, h := sharedHomeFilesBackendForDomain(t, sandbox.FileServiceArchive, func(w http.ResponseWriter, _ *http.Request, _ *bufio.Reader, _ sandbox.FileServiceGrant) {
				dispatch.Add(1)
				http.Error(w, "denied durable grant", http.StatusForbidden)
			})
			barrier := sandbox.BotHomeArchiveBarrier(archiveAllow)
			var transport atomic.Int32
			switch mode {
			case "missing-service":
				b.botStorage.Client = nil
			case "transport":
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_ = http.NewResponseController(w).EnableFullDuplex()
					if _, err := bufio.NewReader(r.Body).ReadBytes('\n'); err != nil {
						t.Error("controlled transport did not receive envelope", err)
						return
					}
					transport.Add(1)
					http.Error(w, "controlled unavailable transport", http.StatusServiceUnavailable)
				}))
				t.Cleanup(server.Close)
				b.botStorage.Client = &sandbox.FileServiceClient{URL: server.URL}
			case "missing-admission":
				barrier = nil
			case "denied-admission":
				barrier = func(context.Context, *sandbox.BotHomeBinding, func(context.Context) error) error {
					return sandbox.ErrFileServiceDenied
				}
			case "foreign-user":
				h = h.Clone()
				h.Scope.UserID = "foreign-user"
			case "foreign-team":
				h = h.Clone()
				h.Scope.TeamID = "foreign-team"
			case "foreign-org":
				h = h.Clone()
				h.Scope.OrgID = "foreign-org"
			case "foreign-bot":
				h = h.Clone()
				h.Scope.BotID = "foreign-bot"
			}
			var out bytes.Buffer
			m, err := b.ExportBotHomeArchive(t.Context(), h, &out, barrier)
			if err == nil || m != nil || out.Len() != 0 {
				t.Fatalf("missing evidence accepted: manifest=%v bytes=%d err=%v", m, out.Len(), err)
			}
			want := int32(0)
			if mode == "denied-grant" {
				want = 1
			}
			if dispatch.Load() != want {
				t.Fatalf("export dispatch=%d want=%d", dispatch.Load(), want)
			}
			if mode == "transport" && transport.Load() != 1 {
				t.Fatalf("transport attempts=%d", transport.Load())
			}
		})
	}
}

type k8sArchiveObservedOutput struct {
	bytes.Buffer
	payload chan struct{}
}

func (w *k8sArchiveObservedOutput) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	if w.Len() == 3 {
		close(w.payload)
	}
	return n, err
}

func TestK8sArchiveCleanupWaitsForAbsence(t *testing.T) {
	for _, terminal := range []string{sandbox.FileServiceDurable, sandbox.FileServiceFailed, "missing", "foreign-operation", "foreign-digest", "trailing"} {
		t.Run(terminal, func(t *testing.T) {
			allowTerminal := make(chan struct{})
			defer close(allowTerminal)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var h *sandbox.BotHomeBinding
			var expected sandbox.BotHomeArchiveManifest
			b, binding := sharedHomeFilesBackendForDomain(t, sandbox.FileServiceArchive, func(w http.ResponseWriter, r *http.Request, reader *bufio.Reader, g sandbox.FileServiceGrant) {
				expected = signedK8sArchivePayload(t, w, reader, g, h)
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Error(err)
					return
				}
				select {
				case <-allowTerminal:
				case <-r.Context().Done():
					return
				}
				switch terminal {
				case "missing":
					return
				case "foreign-operation":
					g.OperationID = "00000000-0000-4000-8000-000000000001"
				case "foreign-digest":
					g.RequestDigest = strings.Repeat("0", 64)
				}
				state := sandbox.FileServiceDurable
				if terminal == sandbox.FileServiceFailed {
					state = sandbox.FileServiceFailed
				}
				sharedHomeTerminal(w, g, state)
				if terminal == "trailing" {
					_, _ = w.Write([]byte("x"))
				}
			})
			h = binding
			var held, joined atomic.Bool
			barrier := func(c context.Context, admitted *sandbox.BotHomeBinding, op func(context.Context) error) error {
				if !reflect.DeepEqual(admitted, h) {
					return sandbox.ErrFileServiceDenied
				}
				held.Store(true)
				defer func() {
					if !joined.Load() {
						t.Error("admission released before operation joined")
					}
					held.Store(false)
				}()
				err := op(c)
				joined.Store(true)
				return err
			}
			out := &k8sArchiveObservedOutput{payload: make(chan struct{})}
			type result struct {
				m   *sandbox.BotHomeArchiveManifest
				err error
			}
			done := make(chan result, 1)
			go func() { m, err := b.ExportBotHomeArchive(ctx, h, out, barrier); done <- result{m, err} }()
			select {
			case <-out.payload:
			case <-ctx.Done():
				t.Fatal("payload not delivered", ctx.Err())
			}
			if !held.Load() || joined.Load() {
				t.Fatal("admission not held while terminal pending")
			}
			select {
			case r := <-done:
				t.Fatalf("returned before terminal: %+v", r)
			case <-time.After(25 * time.Millisecond):
			}
			allowTerminal <- struct{}{}
			var r result
			select {
			case r = <-done:
			case <-ctx.Done():
				t.Fatal("archive failed to join", ctx.Err())
			}
			if held.Load() || !joined.Load() {
				t.Fatal("admission not released after join")
			}
			if out.String() != "abc" {
				t.Fatalf("partial payload=%q", out.String())
			}
			if terminal == sandbox.FileServiceDurable {
				if r.err != nil || !reflect.DeepEqual(r.m, &expected) {
					t.Fatalf("manifest=%+v err=%v", r.m, r.err)
				}
			} else if r.err == nil || r.m != nil {
				t.Fatalf("invalid terminal accepted: manifest=%+v err=%v", r.m, r.err)
			}
		})
	}
}

func TestK8sArchiveReservationWinsCAS(t *testing.T) {
	var dispatch atomic.Int32
	var h *sandbox.BotHomeBinding
	var expected sandbox.BotHomeArchiveManifest
	b, binding := sharedHomeFilesBackendForDomain(t, sandbox.FileServiceArchive, func(w http.ResponseWriter, _ *http.Request, reader *bufio.Reader, g sandbox.FileServiceGrant) {
		dispatch.Add(1)
		expected = signedK8sArchivePayload(t, w, reader, g, h)
		sharedHomeTerminal(w, g, sandbox.FileServiceDurable)
	})
	h = binding
	// Durable caller admission, not a Kubernetes CAS or compute phase, owns
	// exclusion of an outstanding writer and a racing archive owner.
	writer, racingOwner := true, true
	denied := errors.New("durable writer/owner reservation outstanding")
	barrier := func(c context.Context, admitted *sandbox.BotHomeBinding, op func(context.Context) error) error {
		if writer || racingOwner || !reflect.DeepEqual(admitted, h) {
			return denied
		}
		return op(c)
	}
	for _, state := range []string{"writer", "racing-owner"} {
		if state == "racing-owner" {
			writer = false
		}
		var out bytes.Buffer
		m, err := b.ExportBotHomeArchive(t.Context(), h, &out, barrier)
		if !errors.Is(err, denied) || m != nil || out.Len() != 0 || dispatch.Load() != 0 {
			t.Fatalf("reservation bypassed: manifest=%v bytes=%d dispatch=%d err=%v", m, out.Len(), dispatch.Load(), err)
		}
	}
	racingOwner = false
	var out bytes.Buffer
	m, err := b.ExportBotHomeArchive(t.Context(), h, &out, barrier)
	if err != nil || out.String() != "abc" || !reflect.DeepEqual(m, &expected) || dispatch.Load() != 1 {
		t.Fatalf("authorized export: manifest=%v bytes=%q dispatch=%d err=%v", m, out.String(), dispatch.Load(), err)
	}
}

var _ io.Writer = (*k8sArchiveObservedOutput)(nil)
