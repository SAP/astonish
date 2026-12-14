package k8s

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	kt "k8s.io/client-go/testing"
)

func TestBotHomePurgeCapability(t *testing.T) {
	b, _ := newBackendWithFakeClient(t)
	if _, ok := any(b).(sandbox.BotHomeDeleteBackend); !ok {
		t.Fatal("missing retained-data purge capability")
	}
}

func TestBotHomePurgeRetryAndTerminal(t *testing.T) {
	for _, mode := range []string{"success", "lost-terminal", "transport-before-submission", "foreign-receipt", "corrupt-receipt", "claim-without-receipt"} {
		t.Run(mode, func(t *testing.T) {
			b, h, g, s := purgeServiceFixture(t)
			a := installPurgeAudit(b)
			ctx := t.Context()
			if err := b.DeleteBotHome(ctx, h); err == nil {
				t.Fatal("raw purge admitted active ledger")
			}
			if a.submissions.Load() != 0 {
				t.Fatal("active purge")
			}
			if err := b.ReconcileBotHomeSessions(ctx, h, func(context.Context) error { return nil }); err != nil {
				t.Fatal(err)
			}
			if mode == "transport-before-submission" {
				a.failProbe.Store(true)
				if err := b.DeleteBotHome(ctx, h); !errors.Is(err, sandbox.ErrFileServiceUncertain) {
					t.Fatal(err)
				}
				if a.submissions.Load() != 0 {
					t.Fatal("transport failure submitted")
				}
				a.failProbe.Store(false)
			}
			a.dropTerminal.Store(mode == "lost-terminal")
			if err := b.DeleteBotHome(ctx, h); err != nil && !errors.Is(err, sandbox.ErrFileServiceUncertain) {
				t.Fatal(err)
			}
			if a.submissions.Load() != 1 || a.terminals.Load() != 1 {
				t.Fatal("expected single real purge", a.submissions.Load(), a.terminals.Load())
			}
			id, digest := a.identity()
			control := filepath.Join(g, "control")
			path := filepath.Join(control, id)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var receipt sandbox.FileServiceReceipt
			if json.Unmarshal(raw, &receipt) != nil || receipt.OperationID != id || receipt.RequestDigest != digest || receipt.State != sandbox.FileServiceDurable {
				t.Fatal("invalid durable receipt", string(raw))
			}
			if _, err := os.Stat(filepath.Join(control, "claim-"+id)); err != nil {
				t.Fatal(err)
			}
			for _, d := range []string{"public", "private"} {
				entries, err := os.ReadDir(filepath.Join(g, d))
				if err != nil || len(entries) != 0 {
					t.Fatal("payload retained", d, err)
				}
			}
			switch mode {
			case "foreign-receipt":
				receipt.OperationID = uuid.NewString()
				raw, _ = json.Marshal(receipt)
				if err := os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
			case "corrupt-receipt":
				if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "claim-without-receipt":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			other := reconstructPurgeBackend(t, b)
			a.dropTerminal.Store(false)
			before := a.submissions.Load()
			err = other.DeleteBotHome(ctx, h)
			uncertain := mode == "foreign-receipt" || mode == "corrupt-receipt" || mode == "claim-without-receipt"
			if uncertain && !errors.Is(err, sandbox.ErrFileServiceUncertain) || !uncertain && err != nil {
				t.Fatal("restart receipt recovery", err)
			}
			if a.submissions.Load() != before {
				t.Fatal("receipt retry replayed")
			}
			if _, err := other.EnsureBotHome(ctx, h.Scope); err == nil {
				t.Fatal("terminal home resurrected")
			}
			if _, err := other.CreateSession(ctx, sandbox.SessionSpec{SessionID: "closed", BotHome: h}); err == nil {
				t.Fatal("closed compute admitted")
			}
			assertPurgeSibling(t, s)
			assertPurgeNoHelpers(t, b)
			t.Logf("purge=%d terminal=%d probes=%d operation=%s digest=%s no_replay=true", a.submissions.Load(), a.terminals.Load(), a.probes.Load(), id, digest)
		})
	}
}
func TestBotHomePurgeMissingFenceAndReservations(t *testing.T) {
	for _, mode := range []string{"pending", "missing-fence", "cleanup-error", "finalizer", "claim-without-receipt"} {
		t.Run(mode, func(t *testing.T) {
			b, h, g, s := purgeServiceFixture(t)
			a := installPurgeAudit(b)
			ctx := t.Context()
			client := b.client.(*fake.Clientset)
			siblingScope := h.Scope
			siblingScope.BotID = uuid.NewString()
			siblingHome, err := b.EnsureBotHome(ctx, siblingScope)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := b.CreateSession(ctx, sandbox.SessionSpec{SessionID: "sibling", UserID: h.Scope.UserID, BotHome: siblingHome}); err != nil {
				t.Fatal(err)
			}
			siblingPod, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession("sibling"), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			siblingReservations := homeReservations(t, b, siblingHome)
			if mode == "claim-without-receipt" {
				if err := b.ReconcileBotHomeSessions(ctx, h, func(context.Context) error { return nil }); err != nil {
					t.Fatal(err)
				}
				a.failProbe.Store(true)
				_ = b.DeleteBotHome(ctx, h)
				a.failProbe.Store(false)
				id, _ := a.identity()
				if id == "" {
					t.Fatal("missing probe identity")
				}
				if err := os.WriteFile(filepath.Join(g, "control", "claim-"+id), []byte("durable crash claim"), 0600); err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if err := reconstructPurgeBackend(t, b).DeleteBotHome(ctx, h); !errors.Is(err, sandbox.ErrFileServiceUncertain) {
						t.Fatal("crash claim replay", err)
					}
				}
			} else if mode == "pending" {
				if _, err := b.reserveBotHome(ctx, h, "pending-pod"); err != nil {
					t.Fatal(err)
				}
				before := homeReservations(t, b, h)
				if err := b.ReconcileBotHomeSessions(ctx, h, func(context.Context) error { return nil }); err == nil {
					t.Fatal("pending creator retired")
				}
				if !reflect.DeepEqual(before, homeReservations(t, b, h)) {
					t.Fatal("pending reservation lost")
				}
				if err := b.DeleteBotHome(ctx, h); err == nil {
					t.Fatal("raw pending purge")
				}
			} else if mode == "missing-fence" {
				if err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Delete(ctx, botHomeFenceName(h), metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
				if err := b.DeleteBotHome(ctx, h); err == nil {
					t.Fatal("raw missing fence purge")
				}
				if _, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, botHomeFenceName(h), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
					t.Fatal("raw fabricated ledger", err)
				}
				if err := b.ReconcileBotHomeSessions(ctx, h, func(context.Context) error { return nil }); err == nil {
					t.Fatal("missing history retired")
				}
				if err := b.DeleteBotHome(ctx, h); err == nil {
					t.Fatal("missing history purge")
				}
			} else {
				spec := sandbox.SessionSpec{SessionID: "retire", UserID: h.Scope.UserID, BotHome: h}
				if _, err := b.CreateSession(ctx, spec); err != nil {
					t.Fatal(err)
				}
				p, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(spec.SessionID), metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				p.UID = "exact-pod"
				p.ResourceVersion = "9"
				if mode == "finalizer" {
					p.Finalizers = []string{"retain"}
				}
				if _, err := client.CoreV1().Pods(b.cfg.Namespace).Update(ctx, p, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
				meta, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, botHomeSessionName(spec.SessionID), metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				meta.UID = "exact-metadata"
				meta.ResourceVersion = "1"
				if _, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Update(ctx, meta, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
				before := homeReservations(t, b, h)
				blocked := true
				deletes := 0
				client.PrependReactor("delete", "pods", func(kt.Action) (bool, runtime.Object, error) {
					deletes++
					if !blocked {
						return false, nil, nil
					}
					if mode == "finalizer" {
						return true, nil, nil
					}
					return true, nil, errors.New("denied")
				})
				cleanupCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
				defer cancel()
				if err := b.ReconcileBotHomeSessions(cleanupCtx, h, func(context.Context) error { return nil }); err == nil {
					t.Fatal("unproven absence retired")
				} else {
					t.Logf("cleanup refusal: %v", err)
				}
				if deletes != 1 {
					t.Fatal("did not exercise physical delete", deletes)
				}
				if !reflect.DeepEqual(before, homeReservations(t, b, h)) {
					t.Fatal("failed cleanup lost reservation")
				}
				if _, err := client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(ctx, botHomeSessionName(spec.SessionID), metav1.GetOptions{}); err != nil {
					t.Fatal("failed cleanup lost metadata", err)
				}
				if err := b.DeleteBotHome(ctx, h); err == nil {
					t.Fatal("present pod purged")
				}
				if a.submissions.Load() != 0 {
					t.Fatal("failed cleanup purged")
				}
				blocked = false
				if err := reconstructPurgeBackend(t, b).ReconcileBotHomeSessions(ctx, h, func(context.Context) error { return nil }); err != nil {
					t.Fatal("cleanup retry", err)
				}
				if err := b.DeleteBotHome(ctx, h); err != nil {
					t.Fatal(err)
				}
			}
			if mode != "cleanup-error" && mode != "finalizer" {
				if a.submissions.Load() != 0 {
					t.Fatal("unsafe purge submitted")
				}
				for _, d := range []string{"public", "private"} {
					raw, err := os.ReadFile(filepath.Join(g, d, "payload"))
					if err != nil || string(raw) != "target bytes" {
						t.Fatal("unsafe retirement changed payload", err)
					}
				}
			}
			afterSibling, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession("sibling"), metav1.GetOptions{})
			if err != nil || !reflect.DeepEqual(siblingPod, afterSibling) || !reflect.DeepEqual(siblingReservations, homeReservations(t, b, siblingHome)) {
				t.Fatal("sibling compute changed", err)
			}
			assertPurgeSibling(t, s)
			assertPurgeNoHelpers(t, b)
		})
	}
}
func TestBotHomePurgeAdmissionRace(t *testing.T) {
	t.Run("concurrent-purge", func(t *testing.T) {
		b, h, g, s := purgeServiceFixture(t)
		a := installPurgeAudit(b)
		if err := b.ReconcileBotHomeSessions(t.Context(), h, func(context.Context) error { return nil }); err != nil {
			t.Fatal(err)
		}
		other := reconstructPurgeBackend(t, b)
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		start := make(chan struct{})
		for _, backend := range []*K8sBackend{b, other} {
			wg.Go(func() { <-start; errs <- backend.DeleteBotHome(t.Context(), h) })
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil && !errors.Is(err, sandbox.ErrFileServiceUncertain) {
				t.Fatal(err)
			}
		}
		before := a.submissions.Load()
		if err := other.DeleteBotHome(t.Context(), h); err != nil {
			t.Fatal(err)
		}
		if a.submissions.Load() != before || a.terminals.Load() != 1 {
			t.Fatal("replay/multiple commits", before, a.terminals.Load())
		}
		entries, err := os.ReadDir(filepath.Join(g, "control"))
		if err != nil {
			t.Fatal(err)
		}
		claims := 0
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "claim-") {
				claims++
			}
		}
		if claims != 1 {
			t.Fatal("not one durable claim", claims)
		}
		id, digest := a.identity()
		raw, err := os.ReadFile(filepath.Join(g, "control", id))
		if err != nil {
			t.Fatal(err)
		}
		var receipt sandbox.FileServiceReceipt
		if json.Unmarshal(raw, &receipt) != nil || receipt.OperationID != id || receipt.RequestDigest != digest || receipt.State != sandbox.FileServiceDurable {
			t.Fatal("unstable final receipt", string(raw))
		}
		for _, d := range []string{"public", "private"} {
			entries, err := os.ReadDir(filepath.Join(g, d))
			if err != nil || len(entries) != 0 {
				t.Fatal("race payload retained", err)
			}
		}
		assertPurgeSibling(t, s)
		assertPurgeNoHelpers(t, b)
		t.Logf("submissions=%d claims=%d commits=%d stable_operation=%s", before, claims, a.terminals.Load(), id)
	})
	for _, state := range []botHomeFenceState{botHomeDeleting, botHomeDeleted} {
		t.Run(string(state), func(t *testing.T) {
			b, h := canonicalHomeTestBackend(t)
			cm, err := b.client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(t.Context(), botHomeFenceName(h), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			cm.Data["state"] = string(state)
			if _, err := b.client.CoreV1().ConfigMaps(b.cfg.Namespace).Update(t.Context(), cm, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			other := reconstructPurgeBackend(t, b)
			b.client.(*fake.Clientset).ClearActions()
			for _, backend := range []*K8sBackend{b, other} {
				if _, err := backend.CreateSession(t.Context(), sandbox.SessionSpec{SessionID: "closed", BotHome: h}); err == nil {
					t.Fatal("closed admission")
				}
			}
			for _, a := range b.client.(*fake.Clientset).Actions() {
				if a.Matches("create", "pods") {
					t.Fatal("closed pod create")
				}
			}
		})
	}
}

// The real Linux service owns data and receipts. The fake API models retirement
// metadata and compute identity only, not kubelet/PVC deployment evidence.
func purgeServiceFixture(t *testing.T) (*K8sBackend, *sandbox.BotHomeBinding, string, string) {
	t.Helper()
	b, h, g := localHomeFilesBackend(t)
	client := b.client.(*fake.Clientset)
	t.Cleanup(client.ClearActions)
	public, err := b.botStorage.PublicSubpath(h)
	if err != nil {
		t.Fatal(err)
	}
	root := strings.TrimSuffix(filepath.ToSlash(g), "/"+filepath.ToSlash(filepath.Dir(public)))
	sibling, err := b.botStorage.NewRestoreBinding(h)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.botStorage.Ensure(t.Context(), sibling); err != nil {
		t.Fatal(err)
	}
	sp, err := b.botStorage.PublicSubpath(sibling)
	if err != nil {
		t.Fatal(err)
	}
	sg := filepath.Dir(filepath.Join(root, sp))
	for _, d := range []string{"public", "private"} {
		if err := os.WriteFile(filepath.Join(g, d, "payload"), []byte("target bytes"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sg, d, "payload"), []byte("sibling bytes\x00"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return b, h, g, sg
}
func reconstructPurgeBackend(t *testing.T, b *K8sBackend) *K8sBackend {
	t.Helper()
	other := sharedHomeBackend(t, b)
	s := b.botStorage
	client := *s.Client
	other.SetFileService(&client, s.StorageInstanceID, s.Audience, s.Volume, s.SigningKey)
	return other
}
func assertPurgeSibling(t *testing.T, s string) {
	t.Helper()
	for _, d := range []string{"public", "private"} {
		raw, err := os.ReadFile(filepath.Join(s, d, "payload"))
		if err != nil || string(raw) != "sibling bytes\x00" {
			t.Fatal("sibling changed", err)
		}
	}
}
func assertPurgeNoHelpers(t *testing.T, b *K8sBackend) {
	t.Helper()
	for _, a := range b.client.(*fake.Clientset).Actions() {
		if a.GetSubresource() != "" {
			t.Fatal("exec", a)
		}
		if a.Matches("create", "pods") {
			name := a.(kt.CreateAction).GetObject().(*corev1.Pod).Name
			if name != podNameForSession("retire") && name != podNameForSession("sibling") {
				t.Fatal("helper", a)
			}
		}
	}
}

type purgeAudit struct {
	base                           http.RoundTripper
	mu                             sync.Mutex
	id, digest                     string
	submissions, probes, terminals atomic.Int32
	failProbe, dropTerminal        atomic.Bool
}

func installPurgeAudit(b *K8sBackend) *purgeAudit {
	a := &purgeAudit{base: http.DefaultTransport}
	b.botStorage.Client.HTTP = &http.Client{Transport: a}
	return a
}
func (a *purgeAudit) identity() (string, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.id, a.digest
}
func (a *purgeAudit) RoundTrip(r *http.Request) (*http.Response, error) {
	reader := bufio.NewReader(r.Body)
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var q sandbox.FileServiceRequest
	if err := json.Unmarshal(line, &q); err != nil {
		return nil, err
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.Split(q.Capability, ".")[0])
	if err != nil {
		return nil, err
	}
	var grant sandbox.FileServiceGrant
	if err := json.Unmarshal(raw, &grant); err != nil {
		return nil, err
	}
	if grant.Operation == "purge" || grant.Domain == sandbox.FileServiceReceipts {
		digest := grant.RequestDigest
		if grant.Domain == sandbox.FileServiceReceipts {
			var probe struct {
				OriginalDigest string `json:"original_digest"`
			}
			if err := json.Unmarshal(q.Request, &probe); err != nil {
				return nil, err
			}
			digest = probe.OriginalDigest
			a.probes.Add(1)
		}
		a.mu.Lock()
		if a.id != "" && (a.id != grant.OperationID || a.digest != digest) {
			a.mu.Unlock()
			return nil, errors.New("purge identity changed")
		}
		a.id, a.digest = grant.OperationID, digest
		a.mu.Unlock()
		if grant.Domain == sandbox.FileServiceReceipts && a.failProbe.Load() {
			_ = r.Body.Close()
			return nil, errors.New("probe unavailable")
		}
	}
	original := r.Body
	r.Body = &purgeRequestBody{Reader: io.MultiReader(bytes.NewReader(line), reader), Closer: original}
	if grant.Operation == "purge" {
		a.submissions.Add(1)
	}
	response, err := a.base.RoundTrip(r)
	if err == nil && grant.Operation == "purge" && response.StatusCode == http.StatusOK {
		response.Body = &purgeFrameBody{ReadCloser: response.Body, audit: a, drop: a.dropTerminal.Load()}
	}
	return response, err
}

type purgeRequestBody struct {
	io.Reader
	io.Closer
}
type purgeFrameBody struct {
	io.ReadCloser
	audit   *purgeAudit
	drop    bool
	pending []byte
}

func (b *purgeFrameBody) Read(p []byte) (int, error) {
	if len(b.pending) == 0 {
		header := make([]byte, 5)
		if _, err := io.ReadFull(b.ReadCloser, header); err != nil {
			return 0, err
		}
		size := binary.BigEndian.Uint32(header[1:])
		if size > 64<<10 {
			return 0, errors.New("oversized frame")
		}
		payload := make([]byte, size)
		if _, err := io.ReadFull(b.ReadCloser, payload); err != nil {
			return 0, err
		}
		if header[0] == 3 {
			b.audit.terminals.Add(1)
			if b.drop {
				return 0, io.EOF
			}
		}
		b.pending = append(header, payload...)
	}
	n := copy(p, b.pending)
	b.pending = b.pending[n:]
	return n, nil
}

// Opt-in Linux execution of the production script inside an isolated Docker
// container, not evidence of a Kubernetes mount or API lifecycle.
func TestBotHomePurgeFilesystem(t *testing.T) {
	image := os.Getenv("ASTONISH_BOT_HOME_PURGE_TEST_IMAGE")
	if image == "" {
		t.Skip("set ASTONISH_BOT_HOME_PURGE_TEST_IMAGE for Linux filesystem exercise")
	}
	for _, mode := range []string{"success", "owner-mismatch", "missing-owner", "data-link", "resume", "nested-mount"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "nested-mount" && os.Getenv("ASTONISH_BOT_HOME_PURGE_MOUNT_TEST") != "1" {
				t.Skip("requires explicit disposable nested mount-test opt-in")
			}
			setup := `set -eu
mkdir -p /mnt/astonish-bot-home/data/nested /outside
printf 'keep' >/outside/file
printf 'owner\n' >/mnt/astonish-bot-home/.owner
printf 'delete' >/mnt/astonish-bot-home/data/nested/file
ln -s /outside /mnt/astonish-bot-home/data/link
`
			switch mode {
			case "owner-mismatch":
				setup += "printf 'foreign\\n' >/mnt/astonish-bot-home/.owner\n"
			case "missing-owner":
				setup += "rm /mnt/astonish-bot-home/.owner\n"
			case "data-link":
				setup += "rm -r /mnt/astonish-bot-home/data; ln -s /outside /mnt/astonish-bot-home/data\n"
			case "resume":
				setup += "rm -r /mnt/astonish-bot-home/data; printf 'operation\\n' >/mnt/astonish-bot-home/.purging\n"
			case "nested-mount":
				// Docker installs this tmpfs before dropping all container capabilities.
				// No mount syscall, privileged container, host path or socket is needed.
				// First prove ordinary compiled reads work, then demand a forbidden
				// response for crossing the real mount, not an unrelated CLI failure.
				setup += `mountpoint -q /mnt/astonish-bot-home/data/nested
owner="k8s-home-v1:$(printf '%064d' 0)"
printf '%s\n' "$owner" >/mnt/astonish-bot-home/.owner
printf 'allowed' >/mnt/astonish-bot-home/data/good
printf '{"op":"open","path":"good"}\n' >/request
sh -c 'exec 9</mnt/astonish-bot-home; exec /usr/local/bin/astonish-host node --internal-scoped-home-files "$1" public read' home-files "$owner" </request >/response
[ "$(tail -c 7 /response)" = allowed ]
printf '{"op":"open","path":"nested/file"}\n' >/request
if sh -c 'exec 9</mnt/astonish-bot-home; exec /usr/local/bin/astonish-host node --internal-scoped-home-files "$1" public read' home-files "$owner" </request >/response; then exit 92; fi
[ "$(cat /response)" = '{"error":{"code":"forbidden"}}' ]
printf 'owner\n' >/mnt/astonish-bot-home/.owner
`
			}
			setup += "printf '%s' '" + strings.ReplaceAll(botHomePurgeScript, "'", "'\\''") + "' >/purge.sh\n"
			if mode == "success" || mode == "resume" {
				setup += "sh /purge.sh owner operation\nsh /purge.sh owner operation\n[ ! -e /mnt/astonish-bot-home/data ]\n[ -f /mnt/astonish-bot-home/.owner ]\n[ -f /mnt/astonish-bot-home/.purged ]\n"
			} else {
				setup += "if sh /purge.sh owner operation; then exit 91; fi\n"
			}
			setup += "[ \"$(cat /outside/file)\" = keep ]\n"
			if mode == "nested-mount" {
				setup += "mountpoint -q /mnt/astonish-bot-home/data/nested\n[ \"$(cat /mnt/astonish-bot-home/data/nested/file)\" = delete ]\n[ ! -e /mnt/astonish-bot-home/.purged ]\n"
			}
			args := []string{"container", "run", "--rm", "--pull=never", "--network=none", "--cap-drop=ALL", "--security-opt=no-new-privileges"}
			if mode == "nested-mount" {
				args = append(args, "--tmpfs=/mnt/astonish-bot-home/data/nested:rw,nosuid,nodev,noexec,size=1m")
			}
			args = append(args, "--entrypoint=/bin/sh", image, "-c", setup)
			out, err := exec.Command("docker", args...).CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		})
	}
}

func TestBotHomePurgeRequiresPermanentClosure(t *testing.T) {
	for _, mode := range []string{"active", "missing", "pending", "completed", "cleanup", "missing-history", "closed"} {
		t.Run(mode, func(t *testing.T) {
			b, h := canonicalHomeTestBackend(t)
			ctx := context.Background()
			cms := b.client.CoreV1().ConfigMaps(b.cfg.Namespace)
			if mode == "missing" {
				if err := cms.Delete(ctx, botHomeFenceName(h), metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
			} else if mode != "active" {
				cm, err := cms.Get(ctx, botHomeFenceName(h), metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				cm.Data["state"] = string(botHomeDeleting)
				switch mode {
				case "pending":
					cm.Data["reservations"] = `{"creator":{"pod":"absent","pending":true}}`
				case "completed":
					cm.Data["reservations"] = `{"creator":{"pod":"absent","pending":false}}`
				case "cleanup":
					cm.Data["cleanup"] = `{"session":{"pod":"absent","uid":"old"}}`
				case "missing-history":
					cm.Data["retirement_history"] = string(botHomeHistoryMissing)
				}
				if _, err = cms.Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			err := b.guardBotHomePurge(ctx, h)
			if mode == "closed" && err != nil {
				t.Fatal(err)
			}
			if mode != "closed" && err == nil {
				t.Fatal("raw purge admitted without complete retirement evidence")
			}
			if mode == "missing" {
				if _, err := cms.Get(ctx, botHomeFenceName(h), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
					t.Fatal("raw purge fabricated ledger", err)
				}
			}
		})
	}
}
