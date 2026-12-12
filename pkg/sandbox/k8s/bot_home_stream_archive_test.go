package k8s

import (
	"bufio"
	"bytes"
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

	"github.com/SAP/astonish/pkg/sandbox"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/remotecommand"
)

func archiveAllow(ctx context.Context, _ *sandbox.BotHomeBinding, op func(context.Context) error) error {
	return op(ctx)
}
func archiveFixture(t *testing.T) (*K8sBackend, *sandbox.BotHomeBinding) {
	t.Helper()
	b, h := homeBackend(t)
	workspaceFake(t, b)
	if err := b.mutateBotHomeFence(t.Context(), h, func(botHomeFenceState, map[string]botHomeReservation) error { return nil }); err != nil {
		t.Fatal(err)
	}
	return b, h
}
func TestK8sArchiveAdmission(t *testing.T) {
	t.Run("configmap-control", func(t *testing.T) {
		var dispatch atomic.Int32
		shared, h := sharedHomeFilesBackendForDomain(t, sandbox.FileServiceArchive, func(w http.ResponseWriter, _ *http.Request, _ *bufio.Reader, _ sandbox.FileServiceGrant) {
			dispatch.Add(1)
			t.Error("ConfigMap control unexpectedly dispatched shared archive")
			http.Error(w, "unexpected archive", http.StatusForbidden)
		})
		// Only this second backend may exercise the existing ConfigMap helper.
		// ConfigMap state is not public shared-service archive/purge authority.
		control, client := newBackendWithFakeClient(t)
		control.botStorage = shared.botStorage
		control.execExecutorFactory = shared.execExecutorFactory
		cs := client.(*fake.Clientset)
		raw, err := json.Marshal(h)
		if err != nil {
			t.Fatal(err)
		}
		if err := cs.Tracker().Add(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: botHomeFenceName(h), Namespace: control.cfg.Namespace}, Data: map[string]string{"binding": string(raw), "state": string(botHomeActive), "reservations": "{}"}}); err != nil {
			t.Fatal(err)
		}
		check := func(state botHomeFenceState, operation string, expected map[string]botHomeReservation) {
			t.Helper()
			cm, err := cs.CoreV1().ConfigMaps(control.cfg.Namespace).Get(t.Context(), botHomeFenceName(h), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			var stored sandbox.BotHomeBinding
			var reservations map[string]botHomeReservation
			if json.Unmarshal([]byte(cm.Data["binding"]), &stored) != nil || !stored.Equal(h) || json.Unmarshal([]byte(cm.Data["reservations"]), &reservations) != nil || !reflect.DeepEqual(reservations, expected) || cm.Data["state"] != string(state) || cm.Data[archiveOperationKey] != operation {
				t.Fatalf("control fence changed: %+v", cm.Data)
			}
			if operation == "" {
				if _, exists := cm.Data[archiveOperationKey]; exists {
					t.Fatal("released operation key retained")
				}
			}
		}
		empty := map[string]botHomeReservation{}
		if err := control.archiveFence(t.Context(), h, "owned", true); err != nil {
			t.Fatal(err)
		}
		check(botHomeArchiving, "owned", empty)
		if _, err := control.reserveBotHome(t.Context(), h, "late-session"); err == nil {
			t.Fatal("archive control admitted writer")
		}
		check(botHomeArchiving, "owned", empty)
		if err := control.archiveFence(t.Context(), h, "other", true); err == nil {
			t.Fatal("archive control admitted competitor")
		}
		check(botHomeArchiving, "owned", empty)
		if err := control.archiveFence(t.Context(), h, "other", false); err == nil {
			t.Fatal("archive control admitted foreign release")
		}
		check(botHomeArchiving, "owned", empty)
		if err := control.archiveFence(t.Context(), h, "owned", false); err != nil {
			t.Fatal(err)
		}
		check(botHomeActive, "", empty)
		token, err := control.reserveBotHome(t.Context(), h, "pending")
		if err != nil || token == "" {
			t.Fatalf("pending reservation: token=%q err=%v", token, err)
		}
		pending := map[string]botHomeReservation{token: {Pod: "pending", Pending: true}}
		check(botHomeActive, "", pending)
		if err := control.archiveFence(t.Context(), h, "archive", true); err == nil {
			t.Fatal("pending attachment ignored")
		}
		check(botHomeActive, "", pending)
		for _, action := range cs.Actions() {
			if action.GetResource().Resource != "configmaps" {
				t.Fatalf("control helper used non-ConfigMap API: %+v", action)
			}
		}
		if dispatch.Load() != 0 {
			t.Fatal("control helper dispatched archive")
		}
		// The displaced DeleteBotHome assertion cannot be inferred from this
		// obsolete control state: public purge is generation-scoped service work.
	})
	t.Run("shared-service-admission", func(t *testing.T) {
		var dispatch atomic.Int32
		var h *sandbox.BotHomeBinding
		b, binding := sharedHomeFilesBackendForDomain(t, sandbox.FileServiceArchive, func(w http.ResponseWriter, _ *http.Request, reader *bufio.Reader, g sandbox.FileServiceGrant) {
			dispatch.Add(1)
			signedK8sArchivePayload(t, w, reader, g, h)
			sharedHomeTerminal(w, g, sandbox.FileServiceDurable)
		})
		h = binding
		// Test-local callback-contract evidence only, not SQL/cluster detachment.
		detached, authorized := false, false
		callbacks := 0
		barrier := func(c context.Context, admitted *sandbox.BotHomeBinding, op func(context.Context) error) error {
			callbacks++
			if !admitted.Equal(h) || !detached || !authorized {
				return sandbox.ErrFileServiceDenied
			}
			return op(c)
		}
		for _, evidence := range []string{"attached", "unauthorized"} {
			if evidence == "unauthorized" {
				detached = true
			}
			var out bytes.Buffer
			m, err := b.ExportBotHomeArchive(t.Context(), h, &out, barrier)
			if !errors.Is(err, sandbox.ErrFileServiceDenied) || errors.Is(err, sandbox.ErrBotHomeUnsupported) || m != nil || out.Len() != 0 || dispatch.Load() != 0 {
				t.Fatalf("%s admission: manifest=%v output=%q dispatch=%d err=%v", evidence, m, out.String(), dispatch.Load(), err)
			}
		}
		if callbacks != 2 {
			t.Fatalf("denied callbacks=%d", callbacks)
		}
		authorized = true
		callbacks = 0
		var out bytes.Buffer
		m, err := b.ExportBotHomeArchive(t.Context(), h, &out, barrier)
		if err != nil || !reflect.DeepEqual(m, k8sArchiveControlExpectedManifest(h)) || m.Validate() != nil || out.String() != "abc" || callbacks != 1 || dispatch.Load() != 1 {
			t.Fatalf("authorized admission: manifest=%v output=%q callbacks=%d dispatch=%d err=%v", m, out.String(), callbacks, dispatch.Load(), err)
		}
	})
}

// Exact transport-fixture manifest; this does not claim physical archive evidence.
func k8sArchiveControlExpectedManifest(h *sandbox.BotHomeBinding) *sandbox.BotHomeArchiveManifest {
	return &sandbox.BotHomeArchiveManifest{Version: 1, Binding: h.Scope.Key(), Entries: []sandbox.BotHomeArchiveEntry{{Root: sandbox.BotHomeArchiveHome, Path: "exact.txt", Size: 3, SHA256: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", Mode: 0600}}}
}

func TestK8sArchiveBarrier(t *testing.T) {
	for _, mode := range []string{"missing", "swallow", "repeat", "cancel", "escape", "positive"} {
		t.Run(mode, func(t *testing.T) {
			var dispatch atomic.Int32
			var h *sandbox.BotHomeBinding
			b, binding := sharedHomeFilesBackendForDomain(t, sandbox.FileServiceArchive, func(w http.ResponseWriter, _ *http.Request, reader *bufio.Reader, g sandbox.FileServiceGrant) {
				dispatch.Add(1)
				if mode == "swallow" {
					http.Error(w, "denied archive grant", http.StatusForbidden)
					return
				}
				signedK8sArchivePayload(t, w, reader, g, h)
				sharedHomeTerminal(w, g, sandbox.FileServiceDurable)
			})
			h = binding
			var escaped func(context.Context) error
			var firstErr, secondErr error
			callbacks, attempts := 0, 0
			barrier := func(c context.Context, admitted *sandbox.BotHomeBinding, op func(context.Context) error) error {
				callbacks++
				if !admitted.Equal(h) {
					t.Error("barrier admitted a different binding")
					return sandbox.ErrFileServiceDenied
				}
				switch mode {
				case "missing":
					return nil
				case "swallow":
					attempts++
					firstErr = op(c)
					return nil
				case "repeat":
					attempts++
					firstErr = op(c)
					attempts++
					secondErr = op(c)
					return secondErr
				case "cancel":
					ctx, cancel := context.WithCancel(c)
					cancel()
					attempts++
					firstErr = op(ctx)
					return firstErr
				case "escape":
					escaped = op
					return nil
				case "positive":
					attempts++
					return archiveAllow(c, admitted, op)
				}
				return sandbox.ErrFileServiceDenied
			}
			var out bytes.Buffer
			m, err := b.ExportBotHomeArchive(t.Context(), h, &out, barrier)
			if callbacks != 1 {
				t.Fatalf("callbacks=%d", callbacks)
			}
			if mode == "positive" {
				if err != nil || !reflect.DeepEqual(m, k8sArchiveControlExpectedManifest(h)) || m.Validate() != nil || out.String() != "abc" || attempts != 1 || dispatch.Load() != 1 {
					t.Fatalf("positive export: manifest=%v output=%q attempts=%d dispatch=%d err=%v", m, out.String(), attempts, dispatch.Load(), err)
				}
				return
			}
			if err == nil || m != nil || errors.Is(err, sandbox.ErrBotHomeUnsupported) {
				t.Fatalf("unsafe barrier accepted/unsupported: manifest=%v err=%v", m, err)
			}
			expectedErr := sandbox.ErrFileServiceDenied
			if mode == "cancel" {
				expectedErr = context.Canceled
			}
			if !errors.Is(err, expectedErr) {
				t.Fatalf("expected typed %v, got %v", expectedErr, err)
			}
			wantDispatch, wantAttempts, wantOutput := int32(0), 0, ""
			switch mode {
			case "swallow":
				wantDispatch, wantAttempts = 1, 1
				if !errors.Is(firstErr, sandbox.ErrFileServiceDenied) {
					t.Fatalf("swallowed operation error=%v", firstErr)
				}
			case "repeat":
				wantDispatch, wantAttempts, wantOutput = 1, 2, "abc"
				if firstErr != nil || !errors.Is(secondErr, sandbox.ErrFileServiceDenied) {
					t.Fatalf("repeat first=%v second=%v", firstErr, secondErr)
				}
			case "cancel":
				wantAttempts = 1
				if !errors.Is(firstErr, context.Canceled) {
					t.Fatalf("cancelled operation=%v", firstErr)
				}
			case "escape":
				if dispatch.Load() != 0 || out.Len() != 0 || attempts != 0 {
					t.Fatalf("escaped operation ran before return: dispatch=%d output=%q attempts=%d", dispatch.Load(), out.String(), attempts)
				}
				if escaped == nil {
					t.Fatal("escaped operation not captured")
				}
				attempts++
				wantAttempts = 1
				if err := escaped(t.Context()); !errors.Is(err, sandbox.ErrFileServiceDenied) || errors.Is(err, sandbox.ErrBotHomeUnsupported) {
					t.Fatalf("escaped callback error=%v", err)
				}
			}
			if dispatch.Load() != wantDispatch || attempts != wantAttempts || out.String() != wantOutput {
				t.Fatalf("barrier replay/output: dispatch=%d attempts=%d output=%q", dispatch.Load(), attempts, out.String())
			}
		})
	}
}
func TestK8sArchiveCompiledCLI(t *testing.T) {
	binary := os.Getenv("ASTONISH_BOT_ARCHIVE_TEST_BINARY")
	if runtime.GOOS != "linux" || binary == "" {
		t.Skip("requires explicit Linux compiled root CLI fixture; not Kubernetes evidence")
	}
	for _, mode := range []string{"roundtrip", "generation", "owner", "missing-private", "mount", "truncated", "fence", "race", "uid", "ambiguous", "cleanup"} {
		t.Run(mode, func(t *testing.T) {
			b, h := archiveFixture(t)
			client := workspaceFake(t, b)
			root := t.TempDir()
			for _, dir := range []string{"data", "workspace-private"} {
				if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(root, ".owner"), []byte(h.Ref+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			data := bytes.Repeat([]byte("exact-large-file\x00\xff\n"), 1<<20)
			if err := os.WriteFile(filepath.Join(root, "data", "large.bin"), data, 0600); err != nil {
				t.Fatal(err)
			}
			private := []byte("private retained memory")
			if err := os.WriteFile(filepath.Join(root, "workspace-private", "memory.md"), private, 0600); err != nil {
				t.Fatal(err)
			}
			called := 0
			b.execExecutorFactory = func(_ *rest.Config, _ string, u *url.URL) (remoteExecutor, error) {
				command := u.Query()["command"]
				if len(command) != 3 || command[0] != "/bin/sh" || !strings.Contains(command[2], "/usr/local/bin/astonish-host node --internal-scoped-home-archive") || strings.Contains(command[2], "python") {
					t.Fatalf("unsafe command %v", command)
				}
				called++
				return homeReadExecutor(func(ctx context.Context, o remotecommand.StreamOptions) error {
					cmdline := strings.ReplaceAll(command[2], mountBotHome, root)
					cmdline = strings.ReplaceAll(cmdline, "/usr/local/bin/astonish-host", shellQuote(binary))
					cmd := exec.CommandContext(ctx, "/bin/sh", "-ec", cmdline)
					// Give exec a real descriptor: os/exec otherwise waits forever for
					// its stdin copier when the CLI rejects roots before reading JSON.
					input, writer, err := os.Pipe()
					if err != nil {
						return err
					}
					defer input.Close()
					copied := make(chan struct{})
					go func() {
						defer close(copied)
						_, _ = io.Copy(writer, o.Stdin)
						_ = writer.Close()
					}()
					cmd.Stdin, cmd.Stdout, cmd.Stderr = input, o.Stdout, o.Stderr
					err = cmd.Run()
					_ = writer.Close()
					_ = o.Stdin.(io.Closer).Close()
					<-copied
					return err
				}), nil
			}
			switch mode {
			case "owner":
				if err := os.WriteFile(filepath.Join(root, ".owner"), []byte("foreign\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "missing-private":
				if err := os.RemoveAll(filepath.Join(root, "workspace-private")); err != nil {
					t.Fatal(err)
				}
			case "mount", "uid":
				client.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					name := a.(k8stesting.GetAction).GetName()
					obj, err := client.Tracker().Get(corev1.SchemeGroupVersion.WithResource("pods"), b.cfg.Namespace, name)
					if err != nil {
						return false, nil, nil
					}
					p := obj.(*corev1.Pod).DeepCopy()
					if mode == "mount" {
						p.Spec.Containers[0].VolumeMounts[0].SubPath = "foreign"
					} else {
						p.UID = "foreign"
					}
					return true, p, nil
				})
			case "ambiguous":
				client.PrependReactor("create", "pods", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
					return true, nil, errors.New("ambiguous create")
				})
			case "cleanup":
				client.PrependReactor("delete", "pods", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
					return true, nil, errors.New("delete denied")
				})
			}
			var output bytes.Buffer
			m, err := b.ExportBotHomeArchive(t.Context(), h, &output, archiveAllow)
			if mode == "owner" || mode == "missing-private" || mode == "mount" || mode == "uid" || mode == "ambiguous" || mode == "cleanup" {
				if err == nil || m != nil {
					t.Fatal("invalid export accepted")
				}
				if (mode == "mount" || mode == "uid" || mode == "ambiguous") && called != 0 {
					t.Fatal("invalid target executed")
				}
				if mode == "ambiguous" || mode == "cleanup" {
					cm, e := client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(t.Context(), botHomeFenceName(h), metav1.GetOptions{})
					if e != nil || cm.Data["state"] != string(botHomeArchiving) {
						t.Fatal("lost durable exclusion", e)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(output.Bytes(), append(append([]byte{}, data...), private...)) {
				t.Fatal("archive bytes differ")
			}
			scope := h.Scope
			scope.BotID = "restored"
			var dest *sandbox.BotHomeBinding
			if mode == "generation" {
				dest, err = b.CreateBotHomeRestoreTarget(t.Context(), h.Scope)
			} else {
				dest, err = b.EnsureBotHome(t.Context(), scope)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = b.mutateBotHomeFence(t.Context(), dest, func(botHomeFenceState, map[string]botHomeReservation) error { return nil }); err != nil {
				t.Fatal(err)
			}
			sourceRoot := root
			root = t.TempDir()
			if mode != "generation" {
				if err = os.Mkdir(filepath.Join(root, "data"), 0700); err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(filepath.Join(root, ".owner"), []byte(dest.Ref+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			defer func() {
				got, e := os.ReadFile(filepath.Join(sourceRoot, "data", "large.bin"))
				if e != nil || !bytes.Equal(got, data) {
					t.Error("source data modified", e)
				}
				got, e = os.ReadFile(filepath.Join(sourceRoot, "workspace-private", "memory.md"))
				if e != nil || !bytes.Equal(got, private) {
					t.Error("source private data modified", e)
				}
			}()
			input := output.Bytes()
			if mode == "truncated" {
				input = input[:len(input)-1]
			}
			var reader io.Reader = bytes.NewReader(input)
			if mode == "fence" || mode == "race" {
				reader = &archiveOnceReader{Reader: reader, once: func() {
					if mode == "race" {
						if _, e := b.reserveBotHome(t.Context(), dest, "racing-writer"); e == nil {
							t.Error("racing writer admitted")
						}
						return
					}
					cm, e := client.CoreV1().ConfigMaps(b.cfg.Namespace).Get(t.Context(), botHomeFenceName(dest), metav1.GetOptions{})
					if e != nil {
						t.Fatal(e)
					}
					cm.Data[archiveOperationKey] = "lost"
					if _, e = client.CoreV1().ConfigMaps(b.cfg.Namespace).Update(t.Context(), cm, metav1.UpdateOptions{}); e != nil {
						t.Fatal(e)
					}
				}}
			}
			err = b.RestoreBotHomeArchive(t.Context(), dest, m, reader, archiveAllow)
			if mode == "truncated" || mode == "fence" {
				if err == nil {
					t.Fatal("bad restore accepted")
				}
				state, e := os.ReadFile(filepath.Join(root, "workspace-private", ".archive-state"))
				if e != nil || string(state) != "restoring\n" {
					t.Fatalf("failed target selectable: %q %v", state, e)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(root, "data", "large.bin"))
			if err != nil || !bytes.Equal(got, data) {
				t.Fatal("restore bytes", err)
			}
			var again bytes.Buffer
			restored, err := b.ExportBotHomeArchive(t.Context(), dest, &again, archiveAllow)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(again.Bytes(), output.Bytes()) {
				t.Fatal("roundtrip bytes changed")
			}
			restored.Binding = m.Binding
			a, _ := json.Marshal(restored)
			z, _ := json.Marshal(m)
			if !bytes.Equal(a, z) {
				t.Fatal("roundtrip manifest changed")
			}
			if err = b.RestoreBotHomeArchive(t.Context(), dest, m, bytes.NewReader(input), archiveAllow); err == nil {
				t.Fatal("nonempty target adopted")
			}
			for _, a := range client.Actions() {
				if a.GetVerb() == "create" && a.GetResource().Resource == "pods" {
					p := a.(k8stesting.CreateAction).GetObject().(*corev1.Pod)
					if len(p.Spec.InitContainers) != 0 || !strings.HasPrefix(p.Name, "astn-home-archive-") {
						t.Fatal("started run or provisioned Home")
					}
				}
			}
		})
	}
}

type archiveOnceReader struct {
	io.Reader
	once func()
}

func (r *archiveOnceReader) Read(p []byte) (int, error) {
	if r.once != nil {
		f := r.once
		r.once = nil
		f()
	}
	return r.Reader.Read(p)
}
