package entstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func TestBotContentDiskReopenAndScope(t *testing.T) {
	root := t.TempDir()
	scope := store.BotContentScope{OrgID: "org", TeamID: "team", OwnerID: uuid.NewString(), BotID: uuid.New()}
	disk, err := newBotDiskContent(root, scope)
	if err != nil {
		t.Fatal(err)
	}
	body := bytes.Repeat([]byte("retained\x00"), 2<<20)
	barrier := func(f func() error) error { return f() }
	ref, err := disk.Put(t.Context(), store.BotContentDocument, 1, int64(len(body)), bytes.NewReader(body), barrier)
	if err != nil {
		t.Fatal(err)
	}
	if err = disk.Close(); err != nil {
		t.Fatal(err)
	}
	disk, err = newBotDiskContent(root, scope)
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	stream, err := disk.Open(t.Context(), *ref, store.BotFileRange{Offset: 11, Length: 200})
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(stream)
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, body[11:211]) {
		t.Fatal("range changed")
	}
	foreign := *ref
	foreign.Scope.BotID = uuid.New()
	if _, err = disk.Open(t.Context(), foreign, store.BotFileRange{}); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatal("foreign scope", err)
	}
	if err = disk.Remove(t.Context(), *ref, nil); !errors.Is(err, store.ErrBotForbidden) {
		t.Fatal("unguarded deletion", err)
	}
	if err = disk.Remove(t.Context(), *ref, barrier); err != nil {
		t.Fatal(err)
	}
	if _, err = disk.Open(t.Context(), *ref, store.BotFileRange{}); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("deleted object accessible", err)
	}
}

func TestBotContentDiskRejectsUnsafeAndIncomplete(t *testing.T) {
	root := t.TempDir()
	scope := store.BotContentScope{OrgID: "org", TeamID: "team"}
	disk, err := newBotDiskContent(root, scope)
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	barrier := func(f func() error) error { return f() }
	for _, mode := range []string{"short", "denied", "cancelled", "no-commit", "suppressed-error"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			size := int64(3)
			guard := barrier
			switch mode {
			case "short":
				size = 4
			case "denied":
				guard = func(func() error) error { return store.ErrBotForbidden }
			case "cancelled":
				guard = func(f func() error) error { cancel(); return f() }
			case "suppressed-error":
				guard = func(f func() error) error { cancel(); _ = f(); return nil }
			case "no-commit":
				guard = func(func() error) error { return nil }
			}
			if ref, e := disk.Put(ctx, store.BotContentTemplate, 1, size, strings.NewReader("abc"), guard); e == nil || ref != nil {
				t.Fatal("invalid commit accepted")
			}
		})
	}
	entries, err := os.ReadDir(filepath.Join(root, disk.namespace()))
	if err != nil || len(entries) != 0 {
		t.Fatal("failed staging left objects", entries, err)
	}
	ref, err := disk.Put(t.Context(), store.BotContentTemplate, 1, 3, strings.NewReader("abc"), barrier)
	if err != nil {
		t.Fatal(err)
	}
	name, err := diskContentName(*ref)
	if err != nil {
		t.Fatal(err)
	}
	physical := filepath.Join(root, disk.namespace(), name)
	for _, mode := range []string{"corrupt", "hardlink", "symlink", "fifo"} {
		t.Run(mode, func(t *testing.T) {
			if err := os.Remove(physical); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "corrupt":
				err = os.WriteFile(physical, []byte("bad"), 0600)
			case "hardlink":
				source := filepath.Join(t.TempDir(), "source")
				if err = os.WriteFile(source, []byte("abc"), 0600); err == nil {
					err = os.Link(source, physical)
				}
			case "symlink":
				err = os.Symlink("/etc/passwd", physical)
			case "fifo":
				err = unix.Mkfifo(physical, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if s, e := disk.Open(t.Context(), *ref, store.BotFileRange{}); e == nil {
				s.Close()
				t.Fatal("unsafe object accepted")
			}
		})
	}
}

type diskBindFiles struct {
	store.BotFiles
	ref     store.BotContentRef
	body    []byte
	corrupt bool
}

func (f *diskBindFiles) PutContent(_ context.Context, _ store.BotID, _ store.BotContentKind, _ int64, body io.Reader, _ int64, barrier func(func() error) error) (*store.BotContentRef, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	if err = barrier(func() error { f.body = data; return nil }); err != nil {
		return nil, err
	}
	copy := f.ref
	copy.Key = "content-v1/bound"
	return &copy, nil
}
func (f *diskBindFiles) OpenContent(_ context.Context, _ store.BotContentRef, _ store.BotFileRange) (*store.BotFileStream, error) {
	data := f.body
	if f.corrupt {
		data = []byte("corrupt")
	}
	return &store.BotFileStream{ReadCloser: io.NopCloser(bytes.NewReader(data))}, nil
}
func TestBotContentDiskBindChecksDestination(t *testing.T) {
	scope := store.BotContentScope{OrgID: "org", TeamID: "team", OwnerID: uuid.NewString(), BotID: uuid.New()}
	disk, err := newBotDiskContent(t.TempDir(), scope)
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	barrier := func(f func() error) error { return f() }
	ref, err := disk.Put(t.Context(), store.BotContentDocument, 1, 3, strings.NewReader("abc"), barrier)
	if err != nil {
		t.Fatal(err)
	}
	files := &diskBindFiles{ref: *ref}
	bound, err := disk.Bind(t.Context(), *ref, files, barrier)
	if err != nil || bound.Key == ref.Key {
		t.Fatal("bind", bound, err)
	}
	files.corrupt = true
	if _, err = disk.Bind(t.Context(), *ref, files, barrier); !errors.Is(err, store.ErrBotConflict) {
		t.Fatal("corrupt destination accepted", err)
	}
	original, err := disk.Open(t.Context(), *ref, store.BotFileRange{})
	if err != nil {
		t.Fatal("staging removed before SQL selection", err)
	}
	original.Close()
}

func TestBotContentDiskRequiresDurableRoot(t *testing.T) {
	scope := store.BotContentScope{OrgID: "org", TeamID: "team"}
	root := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", "relative", filepath.Join(root, "absent"), link} {
		if d, e := newBotDiskContent(path, scope); e == nil {
			d.Close()
			t.Fatal("invalid root accepted", path)
		}
	}
}

func TestBotContentNamespaceDurability(t *testing.T) {
	for _, mode := range []string{"first", "existing", "parent-failure", "child-failure", "rollback"} {
		t.Run(mode, func(t *testing.T) {
			path := t.TempDir()
			d, err := newBotDiskContent(path, store.BotContentScope{OrgID: "org", TeamID: "team"})
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if mode == "existing" {
				if err := d.root.Mkdir(d.namespace(), 0700); err != nil {
					t.Fatal(err)
				}
			}
			parent, err := d.root.Stat(".")
			if err != nil {
				t.Fatal(err)
			}
			var order []string
			injected := errors.New("injected durability failure")
			d.syncFile = func(f *os.File) error {
				info, err := f.Stat()
				if err != nil {
					return err
				}
				kind := "file"
				if os.SameFile(info, parent) {
					kind = "parent"
				} else if info.IsDir() {
					kind = "child"
				}
				order = append(order, kind)
				if mode == kind+"-failure" {
					return injected
				}
				return f.Sync()
			}
			barrier := func(f func() error) error {
				order = append(order, "barrier")
				if err := f(); err != nil {
					return err
				}
				if mode == "rollback" {
					return injected
				}
				return nil
			}
			ref, err := d.Put(t.Context(), store.BotContentTemplate, 1, 3, strings.NewReader("abc"), barrier)
			if mode == "parent-failure" {
				if ref != nil || !errors.Is(err, injected) || strings.Join(order, ",") != "parent" {
					t.Fatalf("parent failure: ref=%+v err=%v order=%v", ref, err, order)
				}
			} else {
				if strings.Join(order, ",") != "parent,file,barrier,child" {
					t.Fatalf("durability ordering: %v", order)
				}
				if mode == "child-failure" || mode == "rollback" {
					if ref != nil || !errors.Is(err, injected) {
						t.Fatalf("failure selected reference: %+v %v", ref, err)
					}
				} else if ref == nil || err != nil {
					t.Fatalf("put: %+v %v", ref, err)
				}
			}
			entries, err := os.ReadDir(filepath.Join(path, d.namespace()))
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if mode == "parent-failure" {
				want = 0
			}
			if len(entries) != want {
				t.Fatalf("objects: %v", entries)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".stage-") {
					t.Fatal("temporary object retained")
				}
			}
		})
	}
}

func TestBotContentNamespaceReadNoCreate(t *testing.T) {
	d, err := newBotDiskContent(t.TempDir(), store.BotContentScope{OrgID: "org", TeamID: "team"})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.syncFile = func(*os.File) error { t.Fatal("read synced parent"); return nil }
	if root, err := d.scopeRoot(false); root != nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read created namespace: %v %v", root, err)
	}
	if _, err := d.root.Lstat(d.namespace()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("namespace exists: %v", err)
	}
}

func TestBotContentNamespaceConcurrentCreation(t *testing.T) {
	path := t.TempDir()
	scope := store.BotContentScope{OrgID: "org", TeamID: "team"}
	first, err := newBotDiskContent(path, scope)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := newBotDiskContent(path, scope)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	entered, release := make(chan struct{}), make(chan struct{})
	first.syncFile = func(f *os.File) error {
		close(entered)
		<-release
		return f.Sync()
	}
	var wg sync.WaitGroup
	wg.Add(1)
	var firstErr error
	go func() {
		defer wg.Done()
		root, err := first.scopeRoot(true)
		firstErr = err
		if root != nil {
			root.Close()
		}
	}()
	<-entered // namespace exists, but its creator has not synced the parent.
	count := 0
	second.syncFile = func(f *os.File) error { count++; return f.Sync() }
	root, secondErr := second.scopeRoot(true)
	if root != nil {
		root.Close()
	}
	close(release)
	wg.Wait()
	if firstErr != nil || secondErr != nil || count != 1 {
		t.Fatalf("concurrent namespace relied on unsynced creator: %v %v syncs=%d", firstErr, secondErr, count)
	}
}
