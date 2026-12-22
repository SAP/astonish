{{/*
_validation.tpl — fail-hard invariants checked at template time.

Run once from a top-level template (NOTES.txt includes it) so misconfigured
values are caught before any resource is rendered.

Checks:
  1. All computed namespace names conform to DNS-1123 label rules.
  2. Release.Namespace matches the computed control-plane namespace.
     (Prevents silent split-brain where the chart thinks the control plane
     lives in ns X but `helm -n` put it in ns Y.)
  3. When sandbox.enabled=true, sandbox.storage.storageClassName is set.
  4. sandbox.podSecurity is one of baseline|privileged|restricted.
  5. sandbox.overlay.mode is one of fuse|kernel|auto.
  6. sandbox.backend is one of k8s|openshell|mock (Go-canonical tokens only).
  7. sandbox.requests.cpuMillis ≤ sandbox.limits.cpu * 1000 (when both set).
  8. sandbox.requests.memoryMiB ≤ sandbox.limits.memory (when both set).
*/}}

{{- define "astonish.validate" -}}
{{- if .Values.fileService.enabled -}}
{{- $f := .Values.fileService -}}
{{- if not .Values.sandbox.enabled -}}
{{- fail "fileService.enabled requires sandbox.enabled: without a sandbox, agent tools run as the daemon user and could read the file-service signing key (the daemon refuses to start in this configuration)" -}}
{{- end -}}
{{- if or (not $f.signingKeySecret) (not $f.tlsSecret) (not $f.caSecret) -}}
{{- fail "fileService requires signingKeySecret, tlsSecret and caSecret references" -}}
{{- end -}}
{{- if and $f.namespace (ne $f.namespace (include "astonish.namespace.sandbox" .)) -}}
{{- fail "fileService.namespace must equal sandbox namespace: PVCs cannot cross namespaces" -}}
{{- end -}}
{{- if and (ne $f.storage.accessMode "ReadWriteMany") (not $f.storage.singleNode) -}}
{{- fail "fileService.storage.accessMode must be ReadWriteMany for concurrent compute (fileService.storage.singleNode allows ReadWriteOnce on one-node clusters only)" -}}
{{- end -}}
{{- $claim := default $f.storage.pvcName $f.storage.existingClaim -}}
{{- if or (not $claim) (eq $claim .Values.sandbox.storage.layers.pvcName) (eq $claim .Values.sandbox.storage.uppers.pvcName) -}}
{{- fail "fileService requires one independent PVC" -}}
{{- end -}}
{{- if and (not $f.storage.existingClaim) (not $f.storage.storageClassName) -}}
{{- fail "fileService.storage.storageClassName is required when creating the PVC" -}}
{{- end -}}
{{- if .Values.sandbox.storage.homes.enabled -}}
{{- $old := default .Values.sandbox.storage.homes.pvcName .Values.sandbox.storage.homes.existingClaim -}}
{{- if ne $old $claim -}}{{- fail "homes and fileService claims conflict; use an explicit same-claim alias" -}}{{- end -}}
{{- end -}}
{{- end -}}
{{- $dns1123 := "^[a-z0-9]([-a-z0-9]*[a-z0-9])?$" -}}

{{- /* 1a. Control-plane namespace. */ -}}
{{- $cp := include "astonish.namespace.controlPlane" . -}}
{{- if not (regexMatch $dns1123 $cp) -}}
{{- fail (printf "namespaces.controlPlane %q is not a valid DNS-1123 label (must match %s)" $cp $dns1123) -}}
{{- end -}}

{{- /* 1b. Sandbox namespace (only if enabled). */ -}}
{{- if .Values.sandbox.enabled -}}
{{- $sb := include "astonish.namespace.sandbox" . -}}
{{- if not (regexMatch $dns1123 $sb) -}}
{{- fail (printf "namespaces.sandbox %q is not a valid DNS-1123 label (must match %s)" $sb $dns1123) -}}
{{- end -}}
{{- if eq $sb $cp -}}
{{- fail (printf "namespaces.sandbox (%s) must differ from namespaces.controlPlane (%s)" $sb $cp) -}}
{{- end -}}
{{- end -}}

{{- /* 2. Release.Namespace must match computed control-plane namespace. */ -}}
{{- if ne .Release.Namespace $cp -}}
{{- fail (printf "Release.Namespace %q does not match computed control-plane namespace %q. Re-run with `helm upgrade --install ... -n %s --create-namespace` or set namespaces.controlPlane / namespaces.prefix so the two agree." .Release.Namespace $cp $cp) -}}
{{- end -}}

{{- /* 3. Sandbox storage class must be set. */ -}}
{{- if .Values.sandbox.enabled -}}
{{- if not .Values.sandbox.storage.storageClassName -}}
{{- fail "sandbox.storage.storageClassName is required. Set it to an RWX StorageClass (e.g. nfs-client, cephfs, efs-sc, azurefile-csi, manila-csi)." -}}
{{- end -}}
{{- end -}}

{{- /* 4. PodSecurity profile. */ -}}
{{- if .Values.sandbox.enabled -}}
{{- $ps := .Values.sandbox.podSecurity -}}
{{- if not (has $ps (list "baseline" "privileged" "restricted")) -}}
{{- fail (printf "sandbox.podSecurity must be one of baseline|privileged|restricted (got %q)" $ps) -}}
{{- end -}}
{{- end -}}

{{- /* 5. Overlay mode. */ -}}
{{- if .Values.sandbox.enabled -}}
{{- $om := .Values.sandbox.overlay.mode -}}
{{- if not (has $om (list "fuse" "kernel" "auto")) -}}
{{- fail (printf "sandbox.overlay.mode must be one of fuse|kernel|auto (got %q)" $om) -}}
{{- end -}}
{{- end -}}

{{- /* 6. Backend token must be the Go-canonical form. */ -}}
{{- if .Values.sandbox.enabled -}}
{{- $sb := .Values.sandbox.backend -}}
{{- if not (has $sb (list "k8s" "openshell" "mock")) -}}
{{- fail (printf "sandbox.backend must be one of k8s|openshell|mock (got %q; incus is removed, use k8s in this chart)" $sb) -}}
{{- end -}}
{{- end -}}

{{- /* 9. OpenShell Bot homes are an independent opt-in, not gateway deployment. */ -}}
{{- $homes := .Values.sandbox.openshell.botHomes -}}
{{- if $homes.enabled -}}
{{- if not (and .Values.sandbox.enabled (eq .Values.sandbox.backend "openshell")) -}}
{{- fail "sandbox.openshell.botHomes.enabled requires sandbox.enabled=true and sandbox.backend=openshell" -}}
{{- end -}}
{{- $ns := include "astonish.namespace.sandbox" . -}}
{{- if or (gt (len $ns) 63) (not (regexMatch $dns1123 $ns)) -}}
{{- fail "OpenShell bot homes require a valid DNS-1123 sandbox namespace (maximum 63 characters)" -}}
{{- end -}}
{{- if and $homes.namespace (ne $homes.namespace $ns) -}}
{{- fail "sandbox.openshell.botHomes.namespace must match namespaces.sandbox: PVCs cannot mount across namespaces" -}}
{{- end -}}
{{- $claim := default $homes.pvcName $homes.existingClaim -}}
{{- $dnsSubdomain := "^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$" -}}
{{- if or (not $claim) (gt (len $claim) 253) (not (regexMatch $dnsSubdomain $claim)) -}}
{{- fail "sandbox.openshell.botHomes requires a valid DNS-1123 PVC name (pvcName or existingClaim)" -}}
{{- end -}}
{{- if has $claim (list "workspace" .Values.sandbox.storage.layers.pvcName .Values.sandbox.storage.uppers.pvcName .Values.sandbox.storage.homes.pvcName .Values.sandbox.storage.homes.existingClaim) -}}
{{- fail "OpenShell bot home claim must be independent of workspace, layers, uppers and Kubernetes homes claims" -}}
{{- end -}}
{{- range .Values.sandbox.openshell.certBundles -}}
{{- if or (eq (default "" .claimName) $claim) (eq .name "astonish-bot-home") -}}
{{- fail "OpenShell bot homes must not collide with cert bundle claims or volume names" -}}
{{- end -}}
{{- end -}}
{{- if not (has $homes.accessMode (list "ReadWriteMany" "ReadWriteOnce")) -}}
{{- fail "sandbox.openshell.botHomes.accessMode must be ReadWriteMany or ReadWriteOnce (single-node placement only)" -}}
{{- end -}}
{{- if not $homes.existingClaim -}}
{{- $sc := default .Values.sandbox.storage.storageClassName $homes.storageClassName -}}
{{- if or (not $sc) (gt (len $sc) 253) (not (regexMatch $dnsSubdomain $sc)) -}}
{{- fail "sandbox.openshell.botHomes.storageClassName must resolve to a valid StorageClass name" -}}
{{- end -}}
{{- if not (regexMatch "^[1-9][0-9]*(Ki|Mi|Gi|Ti|Pi|Ei|k|M|G|T|P|E)?$" (toString $homes.size)) -}}
{{- fail "sandbox.openshell.botHomes.size must be a positive whole storage quantity (e.g. 50Gi)" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- /* 7. Requests CPU ≤ Limits CPU (when both set). */ -}}
{{- if .Values.sandbox.enabled -}}
{{- if and .Values.sandbox.requests .Values.sandbox.limits -}}
{{- $reqCPU := .Values.sandbox.requests.cpuMillis | default 0 | int -}}
{{- $limCPU := .Values.sandbox.limits.cpu | default 0 | int -}}
{{- if and (gt $reqCPU 0) (gt $limCPU 0) -}}
{{- if gt $reqCPU (mul $limCPU 1000) -}}
{{- fail (printf "sandbox.requests.cpuMillis (%d) must not exceed sandbox.limits.cpu (%d) × 1000 = %d" $reqCPU $limCPU (mul $limCPU 1000)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- /* 8. Requests memory ≤ Limits memory (basic check: MiB vs MiB). */ -}}
{{- /* Only enforced when limits.memory looks like a plain integer + Gi/Mi. */ -}}
{{- if .Values.sandbox.enabled -}}
{{- if and .Values.sandbox.requests .Values.sandbox.limits -}}
{{- $reqMem := .Values.sandbox.requests.memoryMiB | default 0 | int -}}
{{- if gt $reqMem 0 -}}
{{- $limMemStr := .Values.sandbox.limits.memory | default "" | toString -}}
{{- if regexMatch "^[0-9]+[Gg][Ii]?[Bb]?$" $limMemStr -}}
{{- $limGi := regexReplaceAll "[^0-9]" $limMemStr "" | int -}}
{{- $limMiB := mul $limGi 1024 -}}
{{- if gt $reqMem (int $limMiB) -}}
{{- fail (printf "sandbox.requests.memoryMiB (%d) must not exceed sandbox.limits.memory (%s ≈ %d MiB)" $reqMem $limMemStr $limMiB) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- end -}}
