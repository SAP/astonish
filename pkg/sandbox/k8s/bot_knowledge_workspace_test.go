package k8s

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

func knowledgeFixture(h *sandbox.BotHomeBinding) (store.BotKnowledgeExtractionLease, store.BotKnowledgeExtraction) {
	id, botID := uuid.New(), uuid.MustParse(h.Scope.BotID)
	outcome := store.BotKnowledgeOutcome{Status: "succeeded", Answer: "Observed result"}
	input := store.BotKnowledgeExtractionInput{SchemaVersion: 1, Complete: true, OwnerMessage: "Investigate", Outcome: outcome, Source: store.BotKnowledgeExtractionSource{BotID: botID, RunID: uuid.New(), OutcomeDigest: store.BotKnowledgeDigest(outcome), Sequence: 1, Version: 1}}
	decision := store.BotKnowledgeExtractionDecision{SchemaVersion: 1, Kind: store.BotKnowledgeDecisionChanges, Reason: "Retain observations", Proposals: []store.BotKnowledgeProposal{{Kind: store.BotKnowledgeProposalKnowledge, Path: "knowledge/topic.md", Content: "# Observed knowledge — café\n"}, {Kind: store.BotKnowledgeProposalPreference, Path: "preferences/style.md", Content: "# Owner style\n"}}}
	return store.BotKnowledgeExtractionLease{BotID: botID, ExtractionID: id, WorkerID: "knowledge-test", Fence: 1, ExpiresAt: time.Now().Add(4 * time.Minute)}, store.BotKnowledgeExtraction{ID: id, Input: input, State: store.BotKnowledgeExtractionPrepared, Revision: 3, Decision: &decision, DecisionDigest: store.BotKnowledgeDigest(decision)}
}

func knowledgeBackend(t *testing.T, personal bool) (*K8sBackend, *sandbox.BotHomeBinding, *fake.Clientset) {
	t.Helper()
	b, old := homeBackend(t)
	scope := old.Scope
	scope.BotID = uuid.NewString()
	if personal {
		scope.OrgID, scope.TeamID = "", ""
	}
	h, err := b.EnsureBotHome(t.Context(), scope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.CreateSession(t.Context(), sandbox.SessionSpec{SessionID: "canonical", BotHome: h, TemplateID: sandbox.BaseTemplateID}); err != nil {
		t.Fatal(err)
	}
	client := b.client.(*fake.Clientset)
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

// knowledgeServiceBackend exercises signed HTTP only, without creating or binding compute.
func knowledgeServiceBackend(t *testing.T, handler func(http.ResponseWriter, *http.Request, *bufio.Reader, sandbox.FileServiceGrant)) (*K8sBackend, *sandbox.BotHomeBinding, *fake.Clientset) {
	t.Helper()
	b, h := sharedHomeFilesBackendForDomain(t, sandbox.FileServiceWorkspace, handler)
	return b, h, b.client.(*fake.Clientset)
}

func TestBotKnowledgeRotationOldHelperRefused(t *testing.T) {
	// Retain the historical name: this now rejects an old service protocol,
	// not a physical helper or Kubernetes transport.
	for _, protocol := range []string{"", "old", sandbox.BotKnowledgeRotationProtocol} {
		t.Run(protocol, func(t *testing.T) {
			b, h, _ := knowledgeServiceBackend(t, func(w http.ResponseWriter, _ *http.Request, _ *bufio.Reader, g sandbox.FileServiceGrant) {
				if g.Operation != "knowledge-capabilities" {
					t.Error("wrong handshake")
					return
				}
				raw, _ := json.Marshal(map[string]string{"protocol": protocol})
				sharedHomeFrame(w, 1, raw)
				sharedHomeTerminal(w, g, sandbox.FileServiceDurable)
			})
			err := b.CheckBotKnowledgeRotation(t.Context(), h)
			if protocol == sandbox.BotKnowledgeRotationProtocol && err != nil || protocol != sandbox.BotKnowledgeRotationProtocol && !errors.Is(err, store.ErrBotUnsupported) {
				t.Fatal(protocol, err)
			}
		})
	}
}

func TestBotKnowledgeRotationValidation(t *testing.T) {
	var dispatches atomic.Int32
	_, h, client := knowledgeServiceBackend(t, func(http.ResponseWriter, *http.Request, *bufio.Reader, sandbox.FileServiceGrant) {
		dispatches.Add(1)
		t.Error("validation dispatched HTTP")
	})
	l, r := knowledgeFixture(h)
	p := store.BotKnowledgePublicationPlan{Version: 1, PolicyRevision: 1, Policy: store.DefaultBotKnowledgeRetentionPolicy(), DecisionDigest: r.DecisionDigest, PreTree: []store.BotKnowledgeEntryIdentity{}, Retirements: []store.BotKnowledgePlannedRetirement{}}
	r.PublicationPlan = &p
	r.PublicationPlanDigest = store.BotKnowledgeDigest(p)
	if err := validateKnowledgePublication(h, l, r); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"legacy", "digest", "duplicate", "overlap"} {
		t.Run(mode, func(t *testing.T) {
			bad := r.Clone()
			switch mode {
			case "legacy":
				bad.PublicationPlan.PolicyRevision = 0
			case "digest":
				bad.PublicationPlanDigest = "bad"
			case "duplicate":
				identity := store.BotKnowledgeEntryIdentity{Path: "knowledge/old.md", Digest: (sandbox.BotHomeWorkspaceFile{Data: []byte("old")}).Digest(), ExtractionID: uuid.New(), Revision: 1}
				bad.PublicationPlan.PreTree = []store.BotKnowledgeEntryIdentity{identity, identity}
			case "overlap":
				identity := store.BotKnowledgeEntryIdentity{Path: bad.Decision.Proposals[0].Path, Digest: (sandbox.BotHomeWorkspaceFile{Data: []byte("old")}).Digest(), ExtractionID: uuid.New(), Revision: 1}
				bad.PublicationPlan.PreTree = []store.BotKnowledgeEntryIdentity{identity}
				bad.PublicationPlan.Retirements = []store.BotKnowledgePlannedRetirement{{Identity: identity, Reason: store.BotKnowledgeRotationLowerValue}}
			}
			if mode != "digest" {
				bad.PublicationPlanDigest = store.BotKnowledgeDigest(*bad.PublicationPlan)
			}
			if err := validateKnowledgePublication(h, l, bad); err == nil {
				t.Fatal("malformed plan accepted")
			}
		})
	}
	if dispatches.Load() != 0 || len(client.Actions()) != 0 {
		t.Fatal("validation touched HTTP or Kubernetes")
	}
}

func TestBotKnowledgeValidation(t *testing.T) {
	var dispatches atomic.Int32
	b, h, client := knowledgeServiceBackend(t, func(http.ResponseWriter, *http.Request, *bufio.Reader, sandbox.FileServiceGrant) {
		dispatches.Add(1)
		t.Error("validation dispatched HTTP")
	})
	l, r := knowledgeFixture(h)
	if err := validateKnowledgePublication(h, l, r); err != nil {
		t.Fatal("invalid baseline fixture", err)
	}
	check := func(context.Context) error { return nil }
	if _, err := b.PublishBotKnowledge(t.Context(), h, l, r, check); !errors.Is(err, store.ErrBotUnsupported) {
		t.Fatalf("missing barrier: %v", err)
	}
	ctx := sandbox.WithBotKnowledgeCommitBarrier(t.Context(), func(f func() error) error { return f() })
	if _, err := b.PublishBotKnowledge(ctx, h, l, r, nil); !errors.Is(err, store.ErrBotUnsupported) {
		t.Fatalf("missing check: %v", err)
	}
	for _, state := range []store.BotKnowledgeExtractionState{store.BotKnowledgeExtractionHeld, store.BotKnowledgeExtractionAborted, store.BotKnowledgeExtractionExtracting} {
		bad := r.Clone()
		bad.State = state
		if err := validateKnowledgePublication(h, l, bad); !errors.Is(err, store.ErrBotConflict) {
			t.Fatalf("state %s: %v", state, err)
		}
	}
	for _, mode := range []string{"prior", "digest", "hidden", "utf8", "identity", "backend", "lease"} {
		t.Run(mode, func(t *testing.T) {
			bad, home, lease := r.Clone(), h.Clone(), l
			switch mode {
			case "prior":
				bad.Decision.Proposals[0].ExpectedDigest = strings.Repeat("a", 64)
			case "hidden":
				bad.Decision.Proposals[0].Path = "knowledge/.hidden.md"
			case "utf8":
				bad.Decision.Proposals[0].Content = string([]byte{0xff})
			case "identity":
				home.Scope.BotID = uuid.NewString()
			case "backend":
				home.Backend = sandbox.BackendKindDocker
			case "lease":
				lease.ExpiresAt = time.Now().Add(-time.Second)
			}
			bad.DecisionDigest = store.BotKnowledgeDigest(*bad.Decision)
			if mode == "digest" {
				bad.DecisionDigest = strings.Repeat("a", 64)
			}
			if _, err := b.PublishBotKnowledge(ctx, home, lease, bad, check); !errors.Is(err, store.ErrBotInvalid) {
				t.Fatalf("invalid %s: %v", mode, err)
			}
		})
	}
	if dispatches.Load() != 0 || len(client.Actions()) != 0 {
		t.Fatal("invalid publication touched HTTP or Kubernetes")
	}
}

func TestBotKnowledgeK8sClassification(t *testing.T) {
	for _, code := range []string{sandbox.BotKnowledgeWorkspaceStaleCASCode, "unknown", ""} {
		t.Run(code, func(t *testing.T) {
			b, h, _ := knowledgeServiceBackend(t, func(w http.ResponseWriter, _ *http.Request, _ *bufio.Reader, g sandbox.FileServiceGrant) {
				if g.Operation != "knowledge-publish" {
					t.Error("wrong classification operation")
					return
				}
				raw, _ := json.Marshal(map[string]string{"error_code": code})
				sharedHomeFrame(w, 1, raw)
				sharedHomeTerminal(w, g, sandbox.FileServiceDurable)
			})
			l, r := knowledgeFixture(h)
			ctx := sandbox.WithBotKnowledgeCommitBarrier(t.Context(), func(f func() error) error { return f() })
			_, e := b.PublishBotKnowledge(ctx, h, l, r, func(context.Context) error { return nil })
			if errors.Is(e, store.ErrBotKnowledgeStaleCAS) != (code == sandbox.BotKnowledgeWorkspaceStaleCASCode) || e == nil {
				t.Fatalf("classification %s: %v", code, e)
			}
		})
	}
}

// This wrapper observes the real HTTP response; it does not synthesize framing.
type knowledgeBarrierTransport struct {
	base              http.RoundTripper
	t                 *testing.T
	held, publication *atomic.Bool
	eofs, closes      *atomic.Int32
}

func (tr *knowledgeBarrierTransport) RoundTrip(q *http.Request) (*http.Response, error) {
	response, err := tr.base.RoundTrip(q)
	if err == nil && tr.publication.Load() {
		response.Body = &knowledgeBarrierBody{ReadCloser: response.Body, transport: tr}
	}
	return response, err
}

type knowledgeBarrierBody struct {
	io.ReadCloser
	transport *knowledgeBarrierTransport
	closed    bool
	eof       bool
}

func (b *knowledgeBarrierBody) Read(p []byte) (int, error) {
	if !b.transport.held.Load() {
		b.transport.t.Error("publication barrier released before response/terminal read")
	}
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF && !b.eof {
		b.eof = true
		b.transport.eofs.Add(1)
	}
	return n, err
}

func (b *knowledgeBarrierBody) Close() error {
	if !b.closed {
		b.closed = true
		if !b.transport.held.Load() {
			b.transport.t.Error("publication barrier released before response Close")
		}
		b.transport.closes.Add(1)
	}
	return b.ReadCloser.Close()
}

func TestBotKnowledgeWarmCommitTransport(t *testing.T) {
	var h *sandbox.BotHomeBinding
	var r store.BotKnowledgeExtraction
	var rows []store.BotKnowledgeFileReadback
	var binding *store.FileStorageBinding
	var held, publication atomic.Bool
	var dispatches, commits, eofs, closes atomic.Int32
	finished := make(chan struct{}, 4)
	seen := make(map[string]bool) // accessed only by sequential, joined handlers
	b, home, client := knowledgeServiceBackend(t, func(w http.ResponseWriter, _ *http.Request, in *bufio.Reader, g sandbox.FileServiceGrant) {
		defer func() { finished <- struct{}{} }()
		dispatches.Add(1)
		if seen[g.OperationID] {
			t.Error("operation replayed")
			return
		}
		seen[g.OperationID] = true
		if g.Operation != "knowledge-publish" && g.Operation != "knowledge-verify" {
			t.Error("wrong knowledge operation")
			return
		}
		canonical, err := json.Marshal(map[string]any{"binding": h.Scope.Key(), "op": g.Operation, "record": r})
		if err != nil || g.Binding != *binding || g.Domain != sandbox.FileServiceWorkspace || g.RequestDigest != sandbox.FileServiceRequestDigest(canonical) {
			t.Error("wrong signed knowledge scope/request", err)
			return
		}
		if g.Operation == "knowledge-publish" {
			if !held.Load() {
				t.Error("publish outside repository barrier")
				return
			}
			sharedHomeFrame(w, 2, nil)
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Error(err)
				return
			}
			approval, err := in.ReadString('\n')
			if err != nil {
				if approval != "" {
					t.Error("partial denied commit", approval)
				}
				return // Revocation cancels the body without sending commit.
			}
			if approval != "commit\n" || !held.Load() {
				t.Error("commit denied or barrier released", approval)
				return
			}
			commits.Add(1)
		}
		raw, _ := json.Marshal(rows)
		sharedHomeFrame(w, 1, raw)
		sharedHomeTerminal(w, g, sandbox.FileServiceDurable)
	})
	h = home
	l, record := knowledgeFixture(h)
	r = record
	var err error
	binding, err = b.botStorage.Binding(h)
	if err != nil {
		t.Fatal(err)
	}
	rows = []store.BotKnowledgeFileReadback{{Path: r.Decision.Proposals[0].Path, Digest: strings.Repeat("a", 64)}}
	b.botStorage.Client.HTTP = &http.Client{Transport: &knowledgeBarrierTransport{base: http.DefaultTransport, t: t, held: &held, publication: &publication, eofs: &eofs, closes: &closes}}
	checks := 0
	ctx := sandbox.WithBotKnowledgeCommitBarrier(t.Context(), func(f func() error) error {
		held.Store(true)
		defer held.Store(false)
		return f()
	})
	publication.Store(true)
	got, err := b.PublishBotKnowledge(ctx, h, l, r, func(context.Context) error {
		if !held.Load() {
			return errors.New("barrier not held")
		}
		checks++
		return nil
	})
	<-finished
	publication.Store(false)
	if err != nil || !reflect.DeepEqual(got, rows) || checks != 1 || commits.Load() != 1 || eofs.Load() != 1 || closes.Load() != 1 || held.Load() {
		t.Fatalf("publish %v %+v checks=%d commits=%d EOF=%d Close=%d held=%v", err, got, checks, commits.Load(), eofs.Load(), closes.Load(), held.Load())
	}
	if err = b.VerifyBotKnowledge(t.Context(), h, l, r, rows); err != nil {
		t.Fatal(err)
	}
	<-finished
	if err = b.VerifyBotKnowledge(t.Context(), h, l, r, nil); !errors.Is(err, store.ErrBotConflict) {
		t.Fatalf("readback mismatch %v", err)
	}
	<-finished
	publication.Store(true)
	revoked := errors.New("revoked")
	if _, err = b.PublishBotKnowledge(ctx, h, l, r, func(context.Context) error { return revoked }); !errors.Is(err, revoked) {
		t.Fatalf("denied commit accepted: %v", err)
	}
	<-finished
	publication.Store(false)
	if checks != 1 || commits.Load() != 1 || dispatches.Load() != 4 || eofs.Load() != 1 || closes.Load() != 2 || held.Load() {
		t.Fatalf("revoked commit/replay: checks=%d commits=%d dispatches=%d EOF=%d Close=%d held=%v", checks, commits.Load(), dispatches.Load(), eofs.Load(), closes.Load(), held.Load())
	}
	if len(client.Actions()) != 0 {
		t.Fatalf("knowledge used Kubernetes API: %+v", client.Actions())
	}
}

// Actual compiled Linux CLI, with only Kubernetes transport and mount location
// substituted. This is not physical Kubernetes/CSI/SPDY evidence.
func TestBotKnowledgeCompiledFilesystem(t *testing.T) {
	binary := os.Getenv("ASTONISH_BOT_FILES_TEST_BINARY")
	if runtime.GOOS != "linux" || !filepath.IsAbs(binary) {
		t.Skip("requires Linux and ASTONISH_BOT_FILES_TEST_BINARY")
	}
	for _, personal := range []bool{false, true} {
		t.Run(map[bool]string{false: "team", true: "personal"}[personal], func(t *testing.T) {
			b, h, client := knowledgeBackend(t, personal)
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "data"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".owner"), []byte(h.Ref+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			b.execExecutorFactory = func(_ *rest.Config, _ string, u *url.URL) (remoteExecutor, error) {
				args := append([]string(nil), u.Query()["command"]...)
				if len(args) != 3 || !strings.Contains(args[2], "--internal-scoped-home-workspace") || !strings.Contains(args[2], h.Ref) {
					t.Fatal("wrong dispatch")
				}
				args[2] = strings.ReplaceAll(args[2], mountBotHomeScope, root)
				args[2] = strings.ReplaceAll(args[2], "/usr/local/bin/astonish-host", binary)
				return homeReadExecutor(func(ctx context.Context, o remotecommand.StreamOptions) error {
					cmd := exec.CommandContext(ctx, args[0], args[1:]...)
					cmd.Env = append(os.Environ(), "ASTONISH_POD_UID=physical-session", "PATH=/nonexistent")
					input, writer, err := os.Pipe()
					if err != nil {
						return err
					}
					defer input.Close()
					cmd.Stdin, cmd.Stdout, cmd.Stderr = input, o.Stdout, o.Stderr
					copied := make(chan struct{})
					go func() { _, _ = io.Copy(writer, o.Stdin); _ = writer.Close(); close(copied) }()
					err = cmd.Run()
					_ = o.Stdin.(io.ReadCloser).Close()
					_ = writer.Close()
					<-copied
					return err
				}), nil
			}
			// Missing private roots fail closed and reads must not provision them.
			if _, err := b.SnapshotBotKnowledge(t.Context(), h); err == nil {
				t.Fatal("missing root accepted")
			}
			if _, err := os.Stat(filepath.Join(root, "workspace-private")); !os.IsNotExist(err) {
				t.Fatal("read provisioned root")
			}
			l, r := knowledgeFixture(h)
			held, checks := false, 0
			ctx := sandbox.WithBotKnowledgeCommitBarrier(t.Context(), func(f func() error) error { held = true; defer func() { held = false }(); return f() })
			check := func(context.Context) error {
				if !held {
					return errors.New("barrier not held")
				}
				checks++
				return nil
			}
			rows, err := b.PublishBotKnowledge(ctx, h, l, r, check)
			if err != nil {
				t.Fatal(err)
			}
			if err = b.VerifyBotKnowledge(t.Context(), h, l, r, rows); err != nil {
				t.Fatal(err)
			}
			snapshot, err := b.SnapshotBotKnowledge(t.Context(), h)
			if err != nil || len(snapshot) != 2 || snapshot[0].Summary != r.Decision.Proposals[0].Content {
				t.Fatalf("snapshot %+v %v", snapshot, err)
			}
			retry, err := b.PublishBotKnowledge(ctx, h, l, r, check)
			if err != nil || !reflect.DeepEqual(rows, retry) {
				t.Fatalf("exact retry %+v %v", retry, err)
			}
			staleL, stale := knowledgeFixture(h)
			if _, err = b.PublishBotKnowledge(ctx, h, staleL, stale, check); err == nil {
				t.Fatal("stale CAS accepted")
			}
			updateL, update := knowledgeFixture(h)
			update.Input.PriorFiles = snapshot
			for i := range update.Decision.Proposals {
				update.Decision.Proposals[i].ExpectedDigest = snapshot[i].Digest
				update.Decision.Proposals[i].Content += "Updated\n"
			}
			update.DecisionDigest = store.BotKnowledgeDigest(*update.Decision)
			if _, err = b.PublishBotKnowledge(ctx, h, updateL, update, func(context.Context) error { return errors.New("revoked") }); err == nil {
				t.Fatal("denied batch accepted")
			}
			after, err := b.SnapshotBotKnowledge(t.Context(), h)
			if err != nil || !reflect.DeepEqual(snapshot, after) {
				t.Fatalf("denial changed files %+v %v", after, err)
			}
			if _, err = b.PublishBotKnowledge(ctx, h, updateL, update, check); err != nil {
				t.Fatal(err)
			}
			if checks < 2 {
				t.Fatal("missing fresh commit checks")
			}
			if err = os.WriteFile(filepath.Join(root, ".owner"), []byte("foreign\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = b.SnapshotBotKnowledge(t.Context(), h); err == nil {
				t.Fatal("foreign owner accepted")
			}
			for _, a := range client.Actions() {
				if a.GetVerb() != "get" {
					t.Fatalf("warm mutation %s %s", a.GetVerb(), a.GetResource().Resource)
				}
			}
		})
	}
}
