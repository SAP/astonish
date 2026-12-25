package k8s

import (
	"context"
	"fmt"

	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/google/uuid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestK8sManagedOuterSupervisorConfiguration(t *testing.T) {
	for _, managed := range []bool{false, true} {
		for _, runtimeClass := range []string{"", "optional-runtime"} {
			t.Run(fmt.Sprintf("managed=%v/class=%s", managed, runtimeClass), func(t *testing.T) {
				b, client := newBackendWithFakeClient(t)
				b.cfg.Privileged = true
				b.cfg.RuntimeClassName = runtimeClass
				ctx := context.Background()
				token := sandbox.ComputeRunToken{Incarnation: sandbox.ComputeIncarnation(uuid.New())}
				if managed {
					ctx = context.WithValue(ctx, computeRunLaunchKey{}, token)
				}
				id := uuid.NewString()
				if _, err := b.createSessionPod(ctx, sandbox.SessionSpec{SessionID: id}, nil); err != nil {
					t.Fatal(err)
				}
				pod, err := client.CoreV1().Pods(b.cfg.Namespace).Get(ctx, podNameForSession(id), metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if (pod.Spec.RuntimeClassName != nil) != (runtimeClass != "") {
					t.Fatal("runtime placement changed")
				}
				c := pod.Spec.Containers[0]
				if c.SecurityContext == nil || c.SecurityContext.Privileged == nil || !*c.SecurityContext.Privileged {
					t.Fatal("trusted outer privilege missing")
				}
				if managed {
					if pod.Spec.AutomountServiceAccountToken == nil || *pod.Spec.AutomountServiceAccountToken {
						t.Fatal("managed serviceaccount authority exposed")
					}
					if pod.Spec.HostUsers == nil || !*pod.Spec.HostUsers || pod.Spec.HostPID || pod.Spec.HostIPC || pod.Spec.HostNetwork {
						t.Fatal("unsafe managed namespaces")
					}
					if c.SecurityContext.RunAsUser == nil || *c.SecurityContext.RunAsUser != 0 {
						t.Fatal("trusted outer root not pinned")
					}
					env := map[string]string{}
					for _, e := range c.Env {
						env[e.Name] = e.Value
					}
					if env[envSupervisorIncarnation] != uuid.UUID(token.Incarnation).String() || env["ASTONISH_RUN_SUPERVISOR_UID"] != "" || env["ASTONISH_RUN_SUPERVISOR_GID"] != "" {
						t.Fatal("immutable supervisor identity missing")
					}
				} else if pod.Spec.AutomountServiceAccountToken != nil || pod.Spec.HostUsers != nil || c.SecurityContext.RunAsUser != nil {
					t.Fatal("legacy configuration changed")
				}
				for _, v := range pod.Spec.Volumes {
					if v.HostPath != nil {
						t.Fatal("host authority mounted")
					}
				}
			})
		}
	}
}

func TestK8sManagedOuterCgroupPreparation(t *testing.T) {
	script := EntrypointScript(EntrypointScriptOptions{})
	for _, guard := range []string{"supervisor requires outer root", "private pod-local cgroup namespace required", "stat -f -c %T /sys/fs/cgroup", "(umask 077; mkdir /sys/fs/cgroup/astonish-runs)", "containment-probe/cgroup.kill", "--cgroup-root=/sys/fs/cgroup/astonish-runs", "supervisor state exists; physical teardown required"} {
		if !strings.Contains(script, guard) {
			t.Fatalf("missing protected outer guard %q", guard)
		}
	}
	for _, forbidden := range []string{"mount -o remount,rw /sys/fs/cgroup", "cgroup.subtree_control", "chmod 777 /sys/fs/cgroup", "mkdir -p /sys/fs/cgroup/astonish-runs"} {
		if strings.Contains(script, forbidden) {
			t.Fatalf("unsafe outer cgroup repair %q", forbidden)
		}
	}
}
