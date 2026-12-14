package docker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// sfcArchiveHandler serves signed archive export/restore under the durable
// READY/commit exchange and records the exact restored bytes per binding.
func sfcArchiveHandler(t *testing.T, payload []byte, manifestFor func(sandbox.FileServiceGrant, map[string]any) sandbox.BotHomeArchiveManifest, restored map[store.FileStorageBinding][]byte, mu *sync.Mutex) func(http.ResponseWriter, *bufio.Reader, sandbox.FileServiceGrant, map[string]any) {
	return func(w http.ResponseWriter, reader *bufio.Reader, g sandbox.FileServiceGrant, q map[string]any) {
		if g.Domain != sandbox.FileServiceArchive {
			t.Errorf("archive used non-archive domain %q", g.Domain)
			http.Error(w, "domain", http.StatusForbidden)
			return
		}
		switch g.Operation {
		case "export":
			m := manifestFor(g, q)
			raw, _ := json.Marshal(m)
			sfcFrame(w, 1, append(raw, '\n'))
			sfcFrame(w, 2, nil)
			_ = http.NewResponseController(w).Flush()
			commit, err := reader.ReadString('\n')
			if m.Binding != q["binding"] {
				// The client must reject a foreign manifest; it may abort before or
				// after approving, but no bytes are ever served for it.
				return
			}
			if err != nil || commit != "commit\n" {
				t.Error("export missing durable commit", commit, err)
				return
			}
			sfcFrame(w, 1, payload)
			sfcTerminal(w, g, sandbox.FileServiceDurable)
		case "restore":
			raw, _ := json.Marshal(q["manifest"])
			var m sandbox.BotHomeArchiveManifest
			if json.Unmarshal(raw, &m) != nil || m.Validate() != nil || m.Binding != q["binding"] {
				t.Error("restore manifest not bound to requested scope")
				http.Error(w, "manifest", http.StatusForbidden)
				return
			}
			body := make([]byte, m.SizeBytes())
			if _, err := io.ReadFull(reader, body); err != nil {
				t.Error(err)
				return
			}
			sfcFrame(w, 1, []byte("{\"ready\":true}\n"))
			sfcFrame(w, 2, nil)
			_ = http.NewResponseController(w).Flush()
			if commit, err := reader.ReadString('\n'); err != nil || commit != "commit\n" {
				t.Error("restore missing durable commit", commit, err)
				return
			}
			mu.Lock()
			restored[g.Binding] = body
			mu.Unlock()
			sfcFrame(w, 1, []byte("{\"commit\":true}\n{\"restored\":true}\n"))
			sfcTerminal(w, g, sandbox.FileServiceDurable)
		default:
			t.Errorf("unexpected archive operation %q", g.Operation)
			http.Error(w, "operation", http.StatusForbidden)
		}
	}
}

func sfcArchiveAllow(c context.Context, _ *sandbox.BotHomeBinding, op func(context.Context) error) error {
	return op(c)
}

// Archive of a session-bound Home goes only to the shared file service with
// the exact target binding. Compute state, recipes and helper containers are
// never consulted, and foreign or forged bindings never reach transport.
func TestArchiveStoppedTargetBinding(t *testing.T) {
	payload := []byte("retained archive bytes")
	digest := sha256.Sum256(payload)
	manifestFor := func(_ sandbox.FileServiceGrant, q map[string]any) sandbox.BotHomeArchiveManifest {
		binding, _ := q["binding"].(string)
		return sandbox.BotHomeArchiveManifest{Version: 1, Binding: binding, Entries: []sandbox.BotHomeArchiveEntry{{Root: sandbox.BotHomeArchiveHome, Path: "exact.txt", Mode: 0600, Size: int64(len(payload)), SHA256: fmt.Sprintf("%x", digest)}}}
	}
	for _, tc := range []string{"valid", "restore-target", "foreign-scope", "foreign-instance", "legacy-volume", "foreign-manifest"} {
		t.Run(tc, func(t *testing.T) {
			var mu sync.Mutex
			restored := map[store.FileStorageBinding][]byte{}
			mf := manifestFor
			if tc == "foreign-manifest" {
				mf = func(g sandbox.FileServiceGrant, q map[string]any) sandbox.BotHomeArchiveManifest {
					m := manifestFor(g, q)
					m.Binding = sandbox.BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}.Key()
					return m
				}
			}
			r := sfcNewResponder(t, sfcArchiveHandler(t, payload, mf, restored, &mu))
			db, log := sfcBackend(t, r)
			scope := sandbox.BotHomeScope{OrgID: "org", TeamID: uuid.NewString(), UserID: uuid.NewString(), BotID: uuid.NewString()}
			session := uuid.NewString()
			source, err := db.botStorage.NewSessionBinding(scope, session, "")
			if err != nil {
				t.Fatal(err)
			}
			// A stopped (or absent) compute session bound to this Home is irrelevant
			// to archive: no recipe is written and the runtime script always fails.
			if err = db.BindBotHomeSession(source, session); err != nil {
				t.Fatal(err)
			}
			h := source
			switch tc {
			case "foreign-scope":
				h = source.Clone()
				h.Scope.UserID = uuid.NewString()
			case "foreign-instance":
				other := &sandbox.BotFileService{Client: &sandbox.FileServiceClient{}, StorageInstanceID: "other-instance", Backend: sandbox.BackendKindDocker}
				if h, err = other.NewSessionBinding(scope, session, ""); err != nil {
					t.Fatal(err)
				}
			case "legacy-volume":
				h = &sandbox.BotHomeBinding{Backend: sandbox.BackendKindDocker, Scope: scope, Ref: botHomeVolume(scope)}
			}
			var out bytes.Buffer
			manifest, err := db.ExportBotHomeArchive(t.Context(), h, &out, sfcArchiveAllow)
			grants := r.recorded()
			switch tc {
			case "foreign-scope", "foreign-instance", "legacy-volume":
				if err == nil || len(grants) != 0 {
					t.Fatalf("invalid binding reached storage: err=%v grants=%d", err, len(grants))
				}
			case "foreign-manifest":
				if err == nil {
					t.Fatal("manifest for another scope accepted")
				}
			default:
				if err != nil || out.String() != string(payload) || manifest.SizeBytes() != int64(len(payload)) {
					t.Fatalf("export: %v %q", err, out.String())
				}
				if len(grants) != 1 || grants[0].Grant.Operation != "export" || grants[0].Grant.Domain != sandbox.FileServiceArchive || grants[0].Grant.Binding != sfcStorage(t, db, source) || grants[0].Request["binding"] != scope.Key() {
					t.Fatalf("export grant not bound to exact source: %+v", grants)
				}
			}
			if tc == "restore-target" {
				target, err := db.CreateBotHomeRestoreTargetFromSourceJournaled(t.Context(), source, func(*sandbox.BotHomeBinding) error { return nil })
				if err != nil {
					t.Fatal(err)
				}
				if err = db.RestoreBotHomeArchive(t.Context(), target, manifest, bytes.NewReader(out.Bytes()), sfcArchiveAllow); err != nil {
					t.Fatal(err)
				}
				src, dst := sfcStorage(t, db, source), sfcStorage(t, db, target)
				if dst == src || dst.ResourceID != src.ResourceID || dst.Generation == src.Generation {
					t.Fatalf("restore target is not a fresh generation of the exact session: %+v %+v", src, dst)
				}
				grants = r.recorded()
				last := grants[len(grants)-1]
				if last.Grant.Operation != "restore" || last.Grant.Binding != dst || !bytes.Equal(restored[dst], payload) || restored[src] != nil {
					t.Fatalf("restore not confined to exact target binding: %+v", last.Grant)
				}
				for _, g := range grants[1:] {
					if g.Grant.Binding == src {
						t.Fatal("restore wrote through source binding")
					}
				}
			}
			if got := sharedHomeTestLog(t, log); got != "" {
				t.Fatalf("archive invoked Docker: %s", got)
			}
		})
	}
}

// Detached storage needs no compute recipe, bound session or helper: export
// and restore succeed entirely through the shared file service.
func TestArchiveDetachedWithoutRecipe(t *testing.T) {
	payload := []byte("detached retained bytes")
	digest := sha256.Sum256(payload)
	var mu sync.Mutex
	restored := map[store.FileStorageBinding][]byte{}
	r := sfcNewResponder(t, sfcArchiveHandler(t, payload, func(_ sandbox.FileServiceGrant, q map[string]any) sandbox.BotHomeArchiveManifest {
		binding, _ := q["binding"].(string)
		return sandbox.BotHomeArchiveManifest{Version: 1, Binding: binding, Entries: []sandbox.BotHomeArchiveEntry{{Root: sandbox.BotHomeArchiveHome, Path: "detached.txt", Mode: 0600, Size: int64(len(payload)), SHA256: fmt.Sprintf("%x", digest)}}}
	}, restored, &mu))
	db, log := sfcBackend(t, r)
	scope := sandbox.BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}
	h, err := db.botStorage.NewSessionBinding(scope, uuid.NewString(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, bound := db.botFileSessions.Load(*h); bound {
		t.Fatal("fixture unexpectedly bound compute")
	}
	var out bytes.Buffer
	manifest, err := db.ExportBotHomeArchive(t.Context(), h, &out, sfcArchiveAllow)
	if err != nil || out.String() != string(payload) {
		t.Fatalf("detached export requires compute: %v", err)
	}
	if _, err = db.ExportBotHomeArchive(t.Context(), h, io.Discard, nil); err == nil {
		t.Fatal("missing archive fence accepted")
	}
	target, err := db.CreateBotHomeRestoreTargetFromSourceJournaled(t.Context(), h, func(*sandbox.BotHomeBinding) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err = db.RestoreBotHomeArchive(t.Context(), target, manifest, bytes.NewReader(out.Bytes()), sfcArchiveAllow); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(restored[sfcStorage(t, db, target)], payload) {
		t.Fatal("restored bytes mismatch")
	}
	ops := []string{}
	for _, g := range r.recorded() {
		ops = append(ops, string(g.Grant.Domain)+"/"+g.Grant.Operation)
	}
	if strings.Join(ops, ",") != string(sandbox.FileServiceArchive)+"/export,"+string(sandbox.FileServicePublic)+"/ensure,"+string(sandbox.FileServiceArchive)+"/restore" {
		t.Fatalf("unexpected storage operations: %v", ops)
	}
	if entries, err := os.ReadDir(db.cfg.UppersDir); err != nil || len(entries) != 0 {
		t.Fatalf("detached archive created session state: %v %v", entries, err)
	}
	if got := sharedHomeTestLog(t, log); got != "" {
		t.Fatalf("detached archive invoked Docker: %s", got)
	}
}

func TestArchiveBarrier(t *testing.T) {
	b := &sandbox.BotHomeBinding{Backend: sandbox.BackendKindDocker, Scope: sandbox.BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}}
	b.Ref = botHomeVolume(b.Scope)
	fail := errors.New("denied")
	for _, barrier := range []sandbox.BotHomeArchiveBarrier{nil,
		func(context.Context, *sandbox.BotHomeBinding, func(context.Context) error) error { return nil },
		func(c context.Context, _ *sandbox.BotHomeBinding, op func(context.Context) error) error {
			_ = op(c)
			return nil
		},
		func(c context.Context, _ *sandbox.BotHomeBinding, op func(context.Context) error) error {
			_ = op(c)
			_ = op(c)
			return nil
		},
	} {
		if archiveBarrier(t.Context(), b, barrier, func(context.Context) error { return fail }) == nil {
			t.Fatal("barrier swallowed failure")
		}
	}
}

func TestBotHomeStreamArchiveDockerLive(t *testing.T) {
	if os.Getenv("ASTONISH_TEST_DOCKER") != "1" {
		t.Skip("explicit physical Docker opt-in required")
	}
	image := os.Getenv("ASTONISH_SANDBOX_IMAGE")
	if image == "" {
		t.Fatal("ASTONISH_SANDBOX_IMAGE required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	if _, err := runDocker(ctx, "docker", "image", "inspect", image); err != nil {
		t.Fatal(err)
	}
	db := &DockerBackend{cfg: Config{ContainerRuntimePath: "docker", SandboxImage: image}}
	fresh := func() *sandbox.BotHomeBinding {
		b, e := db.EnsureBotHome(ctx, sandbox.BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()})
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() {
			c, stop := context.WithTimeout(context.Background(), 30*time.Second)
			defer stop()
			if e := db.DeleteBotHome(c, b); e != nil {
				t.Error(e)
			}
		})
		return b
	}
	source, target := fresh(), fresh()
	corruptTarget := fresh()
	// The fixture owns every admission to these unique never-registered homes.
	// No daemon can discover or attach them; this mutex is the test's full writer
	// and attachment barrier, not a production paused-status approximation.
	var mu sync.Mutex
	barrier := func(c context.Context, b *sandbox.BotHomeBinding, op func(context.Context) error) error {
		mu.Lock()
		defer mu.Unlock()
		if !b.Equal(source) && !b.Equal(target) && !b.Equal(corruptTarget) {
			return errors.New("fixture binding denied")
		}
		return op(c)
	}
	body := bytes.Repeat([]byte("streaming-retained-byte-"), 1<<20)
	entry, e := db.WriteBotHomeFile(ctx, source, store.BotFileWrite{Path: "reports/large.bin", SizeBytes: int64(len(body)), Body: bytes.NewReader(body), CreateOnly: true, BeforeCommit: func(op func() error) error { return op() }})
	if e != nil {
		t.Fatal(e)
	}
	ref, e := db.PublishBotArtifactSnapshot(ctx, source, "reports/large.bin", "large.bin", func(op func() error) error { return op() })
	if e != nil {
		t.Fatal(e)
	}
	archive, e := os.Create(filepath.Join(t.TempDir(), "home.stream"))
	if e != nil {
		t.Fatal(e)
	}
	defer archive.Close()
	manifest, e := db.ExportBotHomeArchive(ctx, source, archive, barrier)
	if e != nil {
		t.Fatal(e)
	}
	if manifest.SizeBytes() != 2*int64(len(body)) {
		t.Fatalf("missing ordinary or protected bytes: %+v", manifest)
	}
	if _, e = archive.Seek(0, 0); e != nil {
		t.Fatal(e)
	}
	if e = db.RestoreBotHomeArchive(ctx, target, manifest, archive, barrier); e != nil {
		t.Fatal(e)
	}
	want := fmt.Sprintf("%x", sha256.Sum256(body))
	check := func(stream *store.BotFileStream, e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
		hash := sha256.New()
		n, e := io.Copy(hash, stream)
		closeErr := stream.Close()
		if e != nil || closeErr != nil || n != int64(len(body)) || fmt.Sprintf("%x", hash.Sum(nil)) != want {
			t.Fatalf("restored bytes mismatch n=%d err=%v close=%v", n, e, closeErr)
		}
	}
	check(db.OpenBotHomeFile(ctx, target, "reports/large.bin", store.BotFileRange{}))
	// Mapping belongs to platform recovery, not physical byte extraction. Retain
	// immutable key/revision/digest but bind the verified reference to target scope.
	restored, e := contentRef(target, ref.Kind, ref.Revision, &store.BotFileEntry{Path: ref.Key, SHA256: ref.SHA256, SizeBytes: ref.SizeBytes})
	if e != nil {
		t.Fatal(e)
	}
	check(db.OpenBotContent(ctx, target, *restored, store.BotFileRange{}))
	if s, e := db.OpenBotHomeFile(ctx, target, ref.Key, store.BotFileRange{}); e == nil {
		_ = s.Close()
		t.Fatal("private bytes exposed through Home")
	}
	if _, e = archive.Seek(0, 0); e != nil {
		t.Fatal(e)
	}
	if e = db.RestoreBotHomeArchive(ctx, target, manifest, archive, barrier); e == nil {
		t.Fatal("nonempty target accepted")
	}
	if _, e = db.ExportBotHomeArchive(ctx, source, io.Discard, nil); e == nil {
		t.Fatal("missing fence accepted")
	}
	// A truncated restore fails and its partial target is not exportable.
	if _, e = archive.Seek(0, 0); e != nil {
		t.Fatal(e)
	}
	if e = db.RestoreBotHomeArchive(ctx, corruptTarget, manifest, io.LimitReader(archive, 1024), barrier); e == nil {
		t.Fatal("truncated restore accepted")
	}
	if _, e = db.ExportBotHomeArchive(ctx, corruptTarget, io.Discard, barrier); e == nil {
		t.Fatal("partial restore became exportable")
	}
	// Even stopped unknown attachments block capture; never stop/detach them.
	name := "astonish-archive-test-" + uuid.NewString()
	if _, e = runDocker(ctx, "docker", "container", "create", "--name="+name, "--pull=never", "--network=none", "--mount=type=volume,source="+source.Ref+",target=/fixture,volume-nocopy", image); e != nil {
		t.Fatal(e)
	}
	if _, e = db.ExportBotHomeArchive(ctx, source, io.Discard, barrier); e == nil {
		t.Error("attached source accepted")
	}
	if _, e = runDocker(ctx, "docker", "rm", name); e != nil {
		t.Fatal(e)
	}
	for _, b := range []*sandbox.BotHomeBinding{source, target} {
		raw, e := runDocker(ctx, "docker", "ps", "-aq", "--filter=label="+botHomeScopeLabel+"="+b.Scope.Key(), "--filter=label="+botHomeReaderLabel)
		if e != nil || strings.TrimSpace(string(raw)) != "" {
			t.Fatalf("helper leak %s %v", raw, e)
		}
	}
	t.Logf("physical Docker archive: ordinary=%d protected=%d digest=%s source=%s target=%s", entry.SizeBytes, ref.SizeBytes, want, source.Ref, target.Ref)
}
