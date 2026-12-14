package k8s

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBotHomeHelmOptIn(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Fatal("helm required for manifest rendering", err)
	}
	root := chartDir(t)
	base := []string{"fileService.enabled=true", "fileService.signingKeySecret=files-signing", "fileService.tlsSecret=files-tls", "fileService.caSecret=files-ca", "fileService.storage.storageClassName=shared-rwx"}
	for _, tc := range []struct {
		name                   string
		set                    []string
		enabled, pvc, rejected bool
	}{
		{name: "disabled"},
		{name: "retained", enabled: true, pvc: true},
		{name: "existing", set: []string{"fileService.storage.existingClaim=existing-files"}, enabled: true},
		// The daemon refuses file_service without a sandbox; render-time rejection
		// surfaces that at install time instead of a crash-looping pod.
		{name: "compute-disabled", set: []string{"sandbox.enabled=false"}, enabled: true, rejected: true},
		{name: "aliased", set: []string{"fileService.storage.pvcName=astonish-uppers"}, enabled: true, rejected: true},
		{name: "missing-secrets", set: []string{"fileService.signingKeySecret="}, enabled: true, rejected: true},
		{name: "single-writer", set: []string{"fileService.storage.accessMode=ReadWriteOnce"}, enabled: true, rejected: true},
		{name: "foreign-namespace", set: []string{"fileService.namespace=foreign"}, enabled: true, rejected: true},
		{name: "conflicting-homes", set: []string{"sandbox.storage.homes.enabled=true", "sandbox.storage.homes.pvcName=other-homes"}, enabled: true, rejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"template", "bot-home-test", root, "-n", "astonishdev", "-f", filepath.Join(root, "values-dev-proxmox.yaml")}
			if tc.enabled {
				for _, set := range base {
					args = append(args, "--set", set)
				}
			}
			for _, set := range tc.set {
				args = append(args, "--set", set)
			}
			out, err := exec.Command("helm", args...).CombinedOutput()
			if tc.rejected {
				if err == nil {
					t.Fatal("expected rejected manifest")
				}
				return
			}
			if err != nil {
				t.Fatalf("helm: %v: %s", err, out)
			}
			manifest := string(out)
			if strings.Contains(manifest, "# Source: astonish/templates/deployment-files.yaml") != tc.enabled {
				t.Fatal("shared service opt-in mismatch")
			}
			if strings.Contains(manifest, "file_service:") != tc.enabled {
				t.Fatal("runtime service config opt-in mismatch")
			}
			if !tc.enabled {
				return
			}
			if strings.Contains(manifest, "app.kubernetes.io/component: bot-homes") {
				t.Fatal("legacy helper claim allocated")
			}
			if strings.Contains(manifest, "name: astonish-files\n  namespace:") != tc.pvc {
				t.Fatal("shared PVC allocation mismatch")
			}
			for _, required := range []string{"replicas: 1", "- file-service", "- --root=/files", "automountServiceAccountToken: false", "readOnlyRootFilesystem: true", "allowPrivilegeEscalation: false", "drop: [ALL]", "secretName: files-tls", "name: files-signing", "sizeLimit: 64Mi", "# Source: astonish/templates/service-files.yaml", "# Source: astonish/templates/networkpolicy-files.yaml"} {
				if !strings.Contains(manifest, required) {
					t.Errorf("missing %q", required)
				}
			}
			if tc.pvc && (!strings.Contains(manifest, "helm.sh/resource-policy: keep") || !strings.Contains(manifest, "accessModes: [ReadWriteMany]")) {
				t.Fatal("shared claim not retained/concurrent")
			}
			if tc.name == "existing" && !strings.Contains(manifest, "claimName: existing-files") {
				t.Fatal("existing shared claim not wired")
			}
		})
	}
}
