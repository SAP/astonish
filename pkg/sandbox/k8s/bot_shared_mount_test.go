package k8s

import (
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	"strings"
	"testing"
)

func TestBotSharedPublicMount(t *testing.T) {
	b := &K8sBackend{}
	b.SetFileService(&sandbox.FileServiceClient{}, "files-test", "files", "shared-pvc", nil)
	h, err := b.botStorage.NewSessionBinding(sandbox.BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}, uuid.NewString(), "")
	if err != nil {
		t.Fatal(err)
	}
	pod := &corev1.Pod{}
	pod.Annotations = map[string]string{}
	pod.Spec.Containers = []corev1.Container{{Name: containerName}}
	b.applyBotHome(pod, h)
	if len(pod.Spec.InitContainers) != 0 || len(pod.Spec.Containers[0].VolumeMounts) != 1 {
		t.Fatal("protected/init mounts", pod.Spec)
	}
	m := pod.Spec.Containers[0].VolumeMounts[0]
	if !strings.HasSuffix(m.SubPath, "/public") {
		t.Fatal(m)
	}
	if err = b.validatePodBotHome(pod, h); err != nil {
		t.Fatal(err)
	}
	pod.Spec.Containers[0].VolumeMounts[0].SubPath = strings.TrimSuffix(m.SubPath, "/public")
	if err = b.validatePodBotHome(pod, h); err == nil {
		t.Fatal("shared parent mount accepted")
	}
}
