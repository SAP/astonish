package k8s

import (
	"context"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestBotExecutorK8sUIDDeletionWaits(t *testing.T) {
	client := fake.NewClientset()
	b := &K8sBackend{client: client, restConfig: &rest.Config{Host: "https://test"}}
	b.cfg.Namespace = "test"
	bid := uuid.New()
	r := store.BotExecutorReservation{BotID: bid, RunID: uuid.New(), Fence: 1, WorkerID: "worker", Generation: uuid.New(), CanonicalSessionID: "home", Home: store.BotHomeBinding{Backend: "k8s", StorageKey: "home"}, HomeScope: store.BotExecutorHomeScope{BotID: bid.String(), UserID: "user"}}
	i := store.BotExecutorIdentity{Reservation: r, Backend: "k8s", DeploymentLocator: "https://test", Namespace: "test", ResourceName: podNameForSession("home"), ResourceID: "old-uid"}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: i.ResourceName, Namespace: i.Namespace, UID: types.UID(i.ResourceID)}}
	if _, err := client.CoreV1().Pods(i.Namespace).Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	client.PrependReactor("delete", "pods", func(a ktesting.Action) (bool, runtime.Object, error) {
		opts := a.(ktesting.DeleteAction).GetDeleteOptions()
		if opts.Preconditions == nil || opts.Preconditions.UID == nil || string(*opts.Preconditions.UID) != i.ResourceID {
			t.Fatal("UID precondition absent")
		}
		return true, nil, nil // accepted deletion is deliberately NOT physical absence
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := b.RevokeBotRunExecutor(ctx, i); err == nil {
		t.Fatal("accepted async deletion attested")
	}
	if err := b.VerifyBotRunExecutor(context.Background(), store.BotExecutorIdentity{Reservation: r}); err == nil {
		t.Fatal("missing UID accepted")
	}
}

func TestVerifySessionDestroyedRequiresPhysicalAbsence(t *testing.T) {
	client := fake.NewClientset()
	b := &K8sBackend{client: client}
	sid := "exact-run"
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: podNameForSession(sid), Namespace: b.cfg.Namespace}}
	if _, err := client.CoreV1().Pods(b.cfg.Namespace).Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := b.VerifySessionDestroyed(ctx, sid); err == nil {
		t.Fatal("live pod accepted with no registry")
	}
	if err := client.CoreV1().Pods(b.cfg.Namespace).Delete(context.Background(), pod.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.VerifySessionDestroyed(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	if err := (&K8sBackend{}).VerifySessionDestroyed(context.Background(), sid); err == nil {
		t.Fatal("missing backend attested")
	}
}
