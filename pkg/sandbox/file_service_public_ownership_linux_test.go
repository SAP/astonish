//go:build linux

package sandbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func ownershipFixture(t *testing.T, p publicOwnershipPolicy) (*os.File, FileServiceGrant, *fileServiceRoots) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("Linux root fixture required; not native NFS acceptance")
	}
	root, err := openFileServiceRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	g := testFileServiceGrant([]byte(`{"op":"ensure"}`))
	r, err := openFileServiceRootsWithDetector(root, g, true, func(*os.File) (publicOwnershipPolicy, error) { return p, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return root, g, r
}
func assertOwnership(t *testing.T, path string, p publicOwnershipPolicy, protected bool) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err = checkPublicOwner(f, p, protected); err != nil {
		t.Fatalf("ownership %s: %v", path, err)
	}
}
func policyFileCall(t *testing.T, r *fileServiceRoots, q map[string]any, body, decision string) ([]byte, error) {
	t.Helper()
	var in, out bytes.Buffer
	if err := json.NewEncoder(&in).Encode(q); err != nil {
		t.Fatal(err)
	}
	in.WriteString(body)
	in.WriteString(decision)
	err := runBotHomeFilesWithPolicy(r.public, r.private, &in, &out, r.policy)
	return out.Bytes(), err
}
func TestPublicOwnershipPinnedTraversalLinux(t *testing.T) {
	_, _, r := ownershipFixture(t, RootIDMapV1)
	for _, kind := range []string{"fifo", "device"} {
		t.Run(kind, func(t *testing.T) {
			name := filepath.Join("/proc/self/fd", fmt.Sprint(r.public.Fd()), kind)
			if kind == "fifo" {
				if err := unix.Mkfifo(name, 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				// O_RDONLY would attempt device open and return ENXIO, rather than
				// rejecting the statted type before any device-driver operation.
				if err := unix.Mknod(name, unix.S_IFCHR|0600, int(unix.Mkdev(240, 0))); err != nil {
					t.Fatal(err)
				}
			}
			defer os.Remove(name)
			if err := validatePublicTree(r.public, RootIDMapV1, false); !errors.Is(err, errHomeForbidden) {
				t.Fatalf("special type denial: %v", err)
			}
		})
	}
}

func TestPublicOwnershipDescriptorBudgetLinux(t *testing.T) {
	_, _, r := ownershipFixture(t, RootIDMapV1)
	parts := make([]string, 40)
	for i := range parts {
		parts[i] = "dir"
	}
	d, err := publicDir(r.public, parts, true, RootIDMapV1)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	var before unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &before); err != nil {
		t.Fatal(err)
	}
	limited := before
	limited.Cur = 32
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &limited); err != nil {
		t.Fatal(err)
	}
	defer unix.Setrlimit(unix.RLIMIT_NOFILE, &before)
	if err := validatePublicTree(r.public, RootIDMapV1, true); err != nil {
		t.Fatalf("depth traversal exhausted descriptors: %v", err)
	}
}

func TestPublicDirectoryCreateRequiresProtectedStageLinux(t *testing.T) {
	_, _, r := ownershipFixture(t, NativeWorkloadV1)
	// A mkdir followed by an open under a workload-writable parent cannot
	// establish created-only authority: require service-protected staging.
	if d, err := publicDir(r.public, []string{"unsafe"}, true, NativeWorkloadV1); err == nil {
		d.Close()
		t.Fatal("native creation without protected staging accepted")
	}
	if _, err := os.Stat(filepath.Join("/proc/self/fd", fmt.Sprint(r.public.Fd()), "unsafe")); !os.IsNotExist(err) {
		t.Fatalf("failed creation changed tree: %v", err)
	}
	// NOREPLACE must preserve an existing root-owned directory; it may not
	// become new-inode chown authority merely because staging succeeded.
	if err := unix.Mkdirat(int(r.public.Fd()), "existing", 0700); err != nil {
		t.Fatal(err)
	}
	if d, err := publicDir(r.public, []string{"existing"}, true, NativeWorkloadV1, r.private); err == nil {
		d.Close()
		t.Fatal("foreign existing directory adopted")
	}
	f, err := homeOpen(r.public, "existing", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := checkPublicOwner(f, RootIDMapV1, true); err != nil {
		t.Fatal("existing ownership changed", err)
	}
	entries, err := r.private.ReadDir(-1)
	if err != nil || len(entries) != 0 {
		t.Fatalf("stage leaked: %v %v", entries, err)
	}
}

// TestFileServiceReceiptPublicationWaitsForValidationLinux deterministically
// pauses a validator holding its control-directory lock while a receipt writer
// attempts publication. No timing-dependent directory enumeration is required.
func TestFileServiceReceiptPublicationWaitsForValidationLinux(t *testing.T) {
	root, g, writer := ownershipFixture(t, RootIDMapV1)
	validator, err := openFileServiceRoots(root, g, false)
	if err != nil {
		t.Fatal(err)
	}
	defer validator.Close()
	if err = unix.Flock(int(validator.control.Fd()), unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	defer unix.Flock(int(validator.control.Fd()), unix.LOCK_UN)
	started, finished := make(chan struct{}), make(chan error, 1)
	go func() {
		close(started)
		finished <- writer.save(FileServiceReceipt{OperationID: "paused-validation", RequestDigest: g.RequestDigest, State: FileServiceDurable})
	}()
	<-started
	select {
	case err := <-finished:
		t.Fatalf("receipt publication escaped validation lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err = validatePublicTree(validator.control, RootIDMapV1, true); err != nil {
		t.Error(err)
	}
	if err = unix.Flock(int(validator.control.Fd()), unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("receipt writer did not resume after validation")
	}
	if err = validatePublicTree(validator.control, RootIDMapV1, true); err != nil {
		t.Fatal(err)
	}
}

// TestFileServiceConcurrentReceiptValidationLinux keeps document opens on the
// same ready generation while other opens publish their control receipts.
func TestFileServiceConcurrentReceiptValidationLinux(t *testing.T) {
	root, g, initial := ownershipFixture(t, RootIDMapV1)
	initial.Close()
	const workers, iterations = 8, 80
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for i := 0; i < iterations; i++ {
				grant := g
				grant.OperationID = fmt.Sprintf("concurrent-%d-%d", worker, i)
				r, err := openFileServiceRoots(root, grant, false)
				if err != nil {
					errs <- fmt.Errorf("open worker=%d iteration=%d: %w", worker, i, err)
					return
				}
				err = r.begin(grant)
				if err == nil {
					err = r.save(FileServiceReceipt{OperationID: grant.OperationID, RequestDigest: grant.RequestDigest, State: FileServiceDurable})
				}
				r.Close()
				if err != nil {
					errs <- err
					return
				}
			}
		}(worker)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// Root-squashed exports stamp service-created objects with the anonymous
// identity. A configured protected owner accepts exactly that identity and
// still rejects root, the workload and any other owner.
func TestFileServiceConfiguredProtectedOwnerLinux(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("Linux root fixture required")
	}
	t.Cleanup(func() { setProtectedOwner(FileServiceProtectedOwner{}) })
	dir := t.TempDir()
	mk := func(name string, uid, gid int, mode uint32, isDir bool) *os.File {
		p := filepath.Join(dir, name)
		var err error
		if isDir {
			err = os.Mkdir(p, os.FileMode(mode))
		} else {
			err = os.WriteFile(p, nil, os.FileMode(mode))
		}
		if err == nil {
			err = os.Chmod(p, os.FileMode(mode))
		}
		if err == nil {
			err = os.Chown(p, uid, gid)
		}
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	squashedDir := mk("squashed-dir", 65534, 65534, 0700, true)
	squashedFile := mk("squashed-file", 65534, 65534, 0600, false)
	rootDir := mk("root-dir", 0, 0, 0700, true)
	workload := mk("workload-dir", publicWorkloadID, publicWorkloadID, 0700, true)
	mixed := mk("mixed-dir", 65534, 0, 0700, true)
	wideMode := mk("wide-dir", 65534, 65534, 0755, true)
	owner, err := ParseFileServiceProtectedOwner("65534:65534")
	if err != nil {
		t.Fatal(err)
	}
	setProtectedOwner(owner)
	for _, f := range []*os.File{squashedDir, squashedFile} {
		if err := checkPublicOwner(f, RootIDMapV1, true); err != nil {
			t.Fatalf("configured owner rejected %s: %v", f.Name(), err)
		}
	}
	for _, f := range []*os.File{rootDir, workload, mixed, wideMode} {
		if err := checkPublicOwner(f, RootIDMapV1, true); err == nil {
			t.Fatalf("configured owner accepted %s", f.Name())
		}
	}
	// The public workload policy is unaffected by the protected owner.
	if err := checkPublicOwner(workload, NativeWorkloadV1, true); err != nil {
		t.Fatal(err)
	}
	if err := checkPublicOwner(squashedDir, NativeWorkloadV1, true); err == nil {
		t.Fatal("protected owner accepted as workload")
	}
	setProtectedOwner(FileServiceProtectedOwner{})
	if err := checkPublicOwner(squashedDir, RootIDMapV1, true); err == nil {
		t.Fatal("default owner accepted squashed identity")
	}
	if err := checkPublicOwner(rootDir, RootIDMapV1, true); err != nil {
		t.Fatal(err)
	}
}
