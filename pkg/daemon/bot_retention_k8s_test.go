package daemon

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/sandbox/k8s"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	kt "k8s.io/client-go/testing"
)

// This is a composed SQLite/manager/fake-Kubernetes regression, not live cluster
// or kernel run-join evidence. Release is attested by the exact fixture verifier;
// it must never itself imply physical pod absence or authorize file purge.
func TestBotRetentionK8sReleasedComputeRetirement(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		for _, mode := range []string{"bound", "submitted", "revoking", "released", "delete-error"} {
			t.Run(string(scope)+"/"+mode, func(t *testing.T) {
				ctx := t.Context()
				db, ownerID := setupChannelResolverFixture(t, "retirement", "team", "telegram", "retirement")
				installDaemonPrivateContentFixture(t, db)
				content := testRetainedContentBackend(t, db)
				ods, err := db.ForOrg("retirement")
				if err != nil {
					t.Fatal(err)
				}
				repo := ods.ForUser(ownerID).Bots()
				if scope == store.BotScopeTeam {
					repo = ods.ForTeam("team").Bots()
				}
				teamSlug := "team"
				principal := func(kind execution.PrincipalKind, scopes ...string) context.Context {
					p := execution.Principal{Kind: kind, Authentication: execution.AuthMethodLocalOS, Surface: execution.SurfaceCode, OrgSlug: "retirement", TeamSlug: teamSlug, Authenticated: true, Scopes: scopes}
					if kind == execution.PrincipalKindUser {
						p.Subject = ownerID
					} else {
						p.ClientID = "retirement-worker"
					}
					c, e := execution.WithPrincipal(ctx, p)
					if e != nil {
						t.Fatal(e)
					}
					return c
				}
				owner := principal(execution.PrincipalKindUser)
				cleanup := principal(execution.PrincipalKindService, store.BotCleanupScope)
				local, err := sandbox.NewLocalSessionStore(filepath.Join(t.TempDir(), "registry"))
				if err != nil {
					t.Fatal(err)
				}
				registry := sandbox.NewSessionRegistryFromStore(local)
				client := fake.NewSimpleClientset()
				backend, err := k8s.New(k8s.Config{Sessions: registry, Client: client})
				if err != nil {
					t.Fatal(err)
				}
				var purges, deletes atomic.Int32
				var podName, sessionID string
				key := []byte(strings.Repeat("k", 32))
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					_ = http.NewResponseController(w).EnableFullDuplex()
					reader := bufio.NewReader(req.Body)
					line, e := reader.ReadBytes('\n')
					if e != nil {
						t.Error(e)
						return
					}
					var envelope sandbox.FileServiceRequest
					if e := json.Unmarshal(line, &envelope); e != nil {
						t.Error(e)
						return
					}
					part, _, _ := strings.Cut(envelope.Capability, ".")
					raw, _ := base64.RawURLEncoding.DecodeString(part)
					var grant sandbox.FileServiceGrant
					if e := json.Unmarshal(raw, &grant); e != nil {
						t.Error(e)
						return
					}
					signed, e := sandbox.SignFileServiceGrant(key, grant)
					if e != nil || signed != envelope.Capability {
						t.Error("invalid service capability")
						return
					}
					frame := func(kind byte, body []byte) {
						var header [5]byte
						header[0] = kind
						binary.BigEndian.PutUint32(header[1:], uint32(len(body)))
						_, _ = w.Write(header[:])
						_, _ = w.Write(body)
					}
					if grant.Operation == "receipt" {
						var q struct {
							OriginalDigest string `json:"original_digest"`
						}
						_ = json.Unmarshal(envelope.Request, &q)
						_ = json.NewEncoder(w).Encode(sandbox.FileServiceReceipt{OperationID: grant.OperationID, RequestDigest: q.OriginalDigest, State: sandbox.FileServiceNotSubmitted})
						return
					}
					if grant.Operation == "purge" {
						purges.Add(1)
						if deletes.Load() != 1 {
							t.Error("purge before exact retirement")
						}
						if _, e := client.CoreV1().Pods("astonish-sandboxes").Get(ctx, podName, metav1.GetOptions{}); !apierrors.IsNotFound(e) {
							t.Error("purge before positive pod absence")
						}
						if rec, e := registry.GetSession(sessionID); e != nil || rec != nil {
							t.Error("purge before registry retirement")
						}
						frame(2, nil)
						_ = http.NewResponseController(w).Flush()
						if decision, e := reader.ReadBytes('\n'); e != nil || string(decision) != "commit\n" {
							t.Errorf("purge decision %q: %v", decision, e)
							return
						}
					}
					body, _ := json.Marshal(sandbox.FileServiceReceipt{State: sandbox.FileServiceDurable, OperationID: grant.OperationID, RequestDigest: grant.RequestDigest})
					frame(3, body)
				}))
				defer server.Close()
				backend.SetFileService(&sandbox.FileServiceClient{URL: server.URL}, "retirement-files", "files", "homes", key)
				version := store.DefaultBotVersion()
				version.Charter = "Observe and report"
				bot, err := repo.Create(owner, store.BotCreateRequest{Name: "Retirement", OwnerID: uuid.MustParse(ownerID), Version: version, IdempotencyKey: "retirement"})
				if err != nil {
					t.Fatal(err)
				}
				home, err := backend.EnsureBotHome(ctx, sandbox.BotHomeScope{OrgID: "retirement", TeamID: teamSlug, UserID: ownerID, BotID: bot.ID.String()})
				if err != nil {
					t.Fatal(err)
				}
				binding := store.BotHomeBinding{ID: uuid.New(), BotID: bot.ID, Scope: scope, Backend: "k8s", StorageKey: home.Ref, Revision: 1}
				registration := entstore.BotHomeRegistration{BotID: bot.ID, ExpectedRevision: bot.Revision, Home: binding}
				if err := entstore.RegisterBotHomeBinding(principal(execution.PrincipalKindService, entstore.BotHomeRegistrationScope), repo, registration, func(_ context.Context, got entstore.BotHomeRegistration) error {
					if got != registration {
						return store.ErrBotConflict
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if err := entstore.SelectBotHomeConfiguration(owner, repo, *home, content); err != nil {
					t.Fatal(err)
				}
				bot, err = repo.Get(owner, bot.ID)
				if err != nil {
					t.Fatal(err)
				}
				run, err := repo.RequestRun(owner, store.BotRunRequest{BotID: bot.ID, Version: bot.Version, Trigger: store.TriggerManual, Instructions: "Observe", IdempotencyKey: "run"})
				if err != nil {
					t.Fatal(err)
				}
				worker := execution.WithBotRunIdentity(owner, execution.BotRunIdentity{BotID: bot.ID, RunID: run.ID, Version: bot.Version, ActorID: ownerID, OrgSlug: "retirement", TeamSlug: teamSlug})
				lease, err := repo.ClaimRun(worker, store.BotClaimRequest{BotID: bot.ID, RunID: run.ID, WorkerID: "retirement-worker", ExpiresAt: time.Now().Add(time.Minute)})
				if err != nil {
					t.Fatal(err)
				}
				executors := repo.(store.BotRunExecutorStore)
				reservation, err := executors.ReserveBotRunExecutor(worker, lease, binding)
				if err != nil {
					t.Fatal(err)
				}
				sessionID = reservation.CanonicalSessionID
				sum := sha256.Sum256([]byte(sessionID))
				podName = fmt.Sprintf("astn-sess-%s-%x", sessionID, sum[:6])
				resourceOwner := ownerID
				fileScope := store.FileResourceUser
				if scope == store.BotScopeTeam {
					resourceOwner = "team"
					fileScope = store.FileResourceTeam
				}
				ownership := store.BotExecutorOwnership{BotID: bot.ID, OrgID: "retirement", Scope: scope, OwnerID: resourceOwner, Backend: "k8s", Namespace: "astonish-sandboxes", DeploymentLocator: "controlled", ResourceName: podName, ResourceID: "physical-uid", RecipeDigest: strings.Repeat("a", 64), Incarnation: uuid.New()}
				identity := store.BotExecutorIdentity{Reservation: *reservation, Backend: ownership.Backend, DeploymentLocator: ownership.DeploymentLocator, Namespace: ownership.Namespace, ResourceName: podName, ResourceID: ownership.ResourceID}
				_, err = repo.(interface {
					WithBotRunExecutorOwnershipCommit(context.Context, store.BotExecutorReservation, store.BotExecutorOwnership, func() (*store.BotExecutorIdentity, error)) (*store.BotExecutorIdentity, error)
				}).WithBotRunExecutorOwnershipCommit(worker, *reservation, ownership, func() (*store.BotExecutorIdentity, error) {
					if mode == "submitted" {
						return nil, errors.New("submission uncertainty")
					}
					return &identity, nil
				})
				if mode == "submitted" {
					if err == nil {
						t.Fatal("missing uncertain submission")
					}
				} else if err != nil {
					t.Fatal(err)
				}
				raw, _ := json.Marshal(home)
				immutable, noToken := true, false
				cmName := fmt.Sprintf("astn-home-session-%x", sha256.Sum256([]byte(reservation.CanonicalSessionID)))[:63]
				_, err = client.CoreV1().ConfigMaps("astonish-sandboxes").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: cmName, UID: "meta-uid"}, Immutable: &immutable, Data: map[string]string{"session": reservation.CanonicalSessionID, "binding": string(raw)}}, metav1.CreateOptions{})
				if err != nil {
					t.Fatal(err)
				}
				fs := &sandbox.BotFileService{Client: &sandbox.FileServiceClient{URL: server.URL}, StorageInstanceID: "retirement-files", Audience: "files", Volume: "homes", SigningKey: key, Backend: sandbox.BackendKindK8s}
				public, err := fs.PublicSubpath(home)
				if err != nil {
					t.Fatal(err)
				}
				token := sandbox.ComputeRunToken{Owner: sandbox.ComputeOwner{Kind: sandbox.ComputeOwnerBot, OrgID: "retirement", Scope: fileScope, OwnerID: resourceOwner, ResourceID: bot.ID.String()}, Recipe: sandbox.RecipeDigest(ownership.RecipeDigest), Incarnation: sandbox.ComputeIncarnation(ownership.Incarnation), Epoch: 1, RunID: run.ID}
				tokenRaw, _ := json.Marshal(token)
				pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: podName, UID: "physical-uid", ResourceVersion: "9", Annotations: map[string]string{"astonish.io/bot-home": string(raw), "astonish.io/compute-run-token": string(tokenRaw)}}, Spec: corev1.PodSpec{AutomountServiceAccountToken: &noToken, Volumes: []corev1.Volume{{Name: "bot-home", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "homes"}}}}, Containers: []corev1.Container{{Name: "sandbox", Env: []corev1.EnvVar{{Name: "ASTONISH_BOT_HOME", Value: "1"}, {Name: "HOME", Value: "/root"}}, VolumeMounts: []corev1.VolumeMount{{Name: "bot-home", MountPath: "/mnt/astonish-bot-home", SubPath: public}}}}}}
				if _, err := client.CoreV1().Pods("astonish-sandboxes").Create(ctx, pod, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
				if err := registry.PutSession(&store.SandboxSession{SessionID: reservation.CanonicalSessionID, Backend: "k8s", PodName: podName, CreatedBy: ownerID}); err != nil {
					t.Fatal(err)
				}
				client.PrependReactor("delete", "pods", func(a kt.Action) (bool, runtime.Object, error) {
					deletes.Add(1)
					opts := a.(kt.DeleteAction).GetDeleteOptions()
					if opts.Preconditions == nil || opts.Preconditions.UID == nil || *opts.Preconditions.UID != pod.UID || opts.Preconditions.ResourceVersion == nil || *opts.Preconditions.ResourceVersion != pod.ResourceVersion {
						return true, nil, errors.New("missing exact UID/RV delete")
					}
					if mode == "delete-error" {
						return true, nil, context.Canceled
					}
					return false, nil, nil
				})
				if _, err := repo.(store.BotRunCancellationStore).CancelRun(owner, bot.ID, run.ID); err != nil {
					t.Fatal(err)
				}
				if mode != "bound" && mode != "submitted" {
					if _, err := executors.BeginBotRunExecutorRevocation(cleanup, bot.ID, run.ID, lease.Fence); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "released" || mode == "delete-error" {
					proof := store.BotExecutorReleaseProof{Ownership: ownership, RunID: run.ID, RunFence: lease.Fence, Epoch: 1, Generation: reservation.Generation}
					trusted := store.WithBotExecutorReleaseVerifier(cleanup, func(_ context.Context, got store.BotExecutorReleaseProof) error {
						if got != proof {
							return store.ErrBotConflict
						}
						return nil
					})
					if err := repo.(store.BotRunExecutorReleaseStore).ConfirmBotRunExecutorReleased(trusted, proof); err != nil {
						t.Fatal(err)
					}
				}
				bot, err = repo.Get(owner, bot.ID)
				if err != nil {
					t.Fatal(err)
				}
				deleted, err := repo.(store.BotPermanentDeleteStore).BeginPermanentDelete(owner, store.BotPermanentDeleteRequest{BotID: bot.ID, ActorID: bot.OwnerID, ExpectedRevision: bot.Revision, Confirm: true})
				if err != nil {
					t.Fatal(err)
				}
				var claim store.BotHomeCleanupClaim
				daemon := &BotWorker{config: BotWorkerConfig{Sandbox: backend, WorkerID: "retirement-worker"}}
				manager := daemon.botRetentionManager(repo, *deleted, &claim)
				_, err = manager.AuthorizeDelete(cleanup, deleted.Home)
				released := mode == "released" || mode == "delete-error"
				if !released {
					if !errors.Is(err, store.ErrBotConflict) {
						t.Fatalf("%s cleanup claim: %v", mode, err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if _, err := client.CoreV1().Pods("astonish-sandboxes").Get(ctx, podName, metav1.GetOptions{}); err != nil {
					t.Fatal("SQL claim removed physical pod", err)
				}
				if purges.Load() != 0 || deletes.Load() != 0 {
					t.Fatal("claim had physical effect")
				}
				callbacks := 0
				_, err = executors.WithBotRunExecutorCommit(worker, *reservation, func() (*store.BotExecutorIdentity, error) { callbacks++; return &identity, nil })
				if err == nil || callbacks != 0 {
					t.Fatal("stale admission reached physical callback")
				}
				err = manager.Delete(cleanup, deleted.Home)
				if mode != "released" {
					if err == nil || purges.Load() != 0 {
						t.Fatalf("unsafe retirement: %v purges=%d", err, purges.Load())
					}
					if mode == "delete-error" && deletes.Load() != 1 {
						t.Errorf("released executor did not reach exact retirement attempt: deletes=%d", deletes.Load())
					}
					if !released && deletes.Load() != 0 {
						t.Error("unresolved SQL executor reached retirement")
					}
					if err := repo.(store.BotPermanentDeleteStore).PurgeDeleted(owner, bot.ID, deleted.Revision); !errors.Is(err, store.ErrBotConflict) {
						t.Fatalf("failed retirement became SQL purgeable: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if purges.Load() != 1 || deletes.Load() != 1 {
					t.Fatalf("purges=%d deletes=%d", purges.Load(), deletes.Load())
				}
				verified := store.WithBotCleanupVerifier(cleanup, func(_ context.Context, q store.BotCleanupRequest) error {
					if q != claim.Request {
						return store.ErrBotConflict
					}
					return nil
				})
				if err := repo.(store.BotCleanupStore).ConfirmCleanup(verified, claim.Request); err != nil {
					t.Fatal(err)
				}
				if err := repo.(store.BotPermanentDeleteStore).PurgeDeleted(owner, bot.ID, deleted.Revision); err != nil {
					t.Fatal(err)
				}
				if _, err := repo.Get(owner, bot.ID); !errors.Is(err, store.ErrBotNotFound) {
					t.Fatalf("SQL bot remains: %v", err)
				}
			})
		}
	}
}
