//go:build linux

package sandbox

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

type fileServiceRoots struct {
	public, private, control, lock, admission *os.File
	policy                                    publicOwnershipPolicy
}

func (r *fileServiceRoots) Close() {
	if r.lock != nil {
		_ = unix.Flock(int(r.lock.Fd()), unix.LOCK_UN)
		_ = r.lock.Close()
	}
	if r.admission != nil {
		_ = unix.Flock(int(r.admission.Fd()), unix.LOCK_UN)
		_ = r.admission.Close()
	}
	for _, f := range []*os.File{r.public, r.private, r.control} {
		if f != nil {
			_ = f.Close()
		}
	}
}
func openFileServiceRoot(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	// Probe the mandatory confinement primitive before listening.
	probe, err := homeOpen(f, ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		f.Close()
		return nil, err
	}
	probe.Close()
	return f, nil
}
func fileServiceResourcePath(g FileServiceGrant) string {
	scope := "users"
	if g.Binding.ResourceScope == store.FileResourceTeam {
		scope = "teams"
	}
	return strings.Join([]string{"v1", "orgs", g.Binding.OrgID, scope, g.Binding.OwnerID, string(g.Namespace), g.Binding.ResourceID, g.Binding.Generation}, "/")
}
func openFileServiceRoots(root *os.File, g FileServiceGrant, create bool) (*fileServiceRoots, error) {
	return openFileServiceRootsWithDetector(root, g, create, publicFilesystemPolicy)
}
func openFileServiceRootsWithDetector(root *os.File, g FileServiceGrant, create bool, detect func(*os.File) (publicOwnershipPolicy, error)) (*fileServiceRoots, error) {
	r := &fileServiceRoots{}
	parts := strings.Split(fileServiceResourcePath(g), "/")
	parent, err := publicDir(root, parts[:len(parts)-1], create, RootIDMapV1)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	fresh := false
	if create {
		err = unix.Mkdirat(int(parent.Fd()), parts[len(parts)-1], 0700)
		fresh = err == nil
		if err != nil && !errors.Is(err, unix.EEXIST) {
			return nil, err
		}
	}
	gen, err := publicDir(root, parts, false, RootIDMapV1)
	if err != nil {
		return nil, err
	}
	defer gen.Close()
	for i := range parts {
		d, e := homeOpen(root, strings.Join(parts[:i+1], "/"), unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if e != nil {
			return nil, e
		}
		e = checkPublicOwner(d, RootIDMapV1, true)
		d.Close()
		if e != nil {
			return nil, e
		}
	}
	if err = checkPublicOwner(gen, RootIDMapV1, true); err != nil {
		return nil, err
	}
	if fresh {
		for _, name := range []string{"private", "control"} {
			if err = unix.Mkdirat(int(gen.Fd()), name, 0700); err != nil {
				break
			}
		}
		if err == nil {
			err = gen.Sync()
		}
	}
	if err == nil {
		r.private, err = publicDir(gen, []string{"private"}, false, RootIDMapV1)
	}
	if err == nil {
		r.control, err = publicDir(gen, []string{"control"}, false, RootIDMapV1)
	}
	if err == nil {
		// Bound control growth before its entry-budget validation: every
		// operation leaves a lock and a receipt, so without retention a
		// long-lived resource eventually exceeds the budget and is denied.
		err = pruneFileServiceControl(r.control, time.Now())
	}
	if err == nil {
		err = validatePublicTree(r.private, RootIDMapV1, true)
	}
	if err == nil {
		// Receipt publication renames temporary control entries. Pin the whole
		// validation interval against that publication, not just each inode;
		// otherwise a valid enumerated stage may vanish before confined lookup.
		err = unix.Flock(int(r.control.Fd()), unix.LOCK_SH)
		if err == nil {
			err = errors.Join(validatePublicTree(r.control, RootIDMapV1, true), unix.Flock(int(r.control.Fd()), unix.LOCK_UN))
		}
	}
	if err == nil {
		r.admission, err = homeOpen(r.control, "resource-lock", unix.O_RDWR|unix.O_CREAT, 0600)
		if err == nil {
			err = checkPublicOwner(r.admission, RootIDMapV1, true)
		}
		if err == nil {
			mode := unix.LOCK_SH
			if fresh || g.Domain == FileServiceArchive {
				mode = unix.LOCK_EX
			}
			err = unix.Flock(int(r.admission.Fd()), mode|unix.LOCK_NB)
			// A receipt query reconciles an operation whose terminal reply was
			// lost; that operation's handler may still hold the exclusive
			// resource lock while it finishes. Read-only receipt lookup waits a
			// bounded interval for it instead of failing as contended.
			for wait := 0; g.Domain == FileServiceReceipts && errors.Is(err, unix.EWOULDBLOCK) && wait < 200; wait++ {
				time.Sleep(50 * time.Millisecond)
				err = unix.Flock(int(r.admission.Fd()), mode|unix.LOCK_NB)
			}
		}
	}
	if err == nil && fresh {
		marker, e := homeOpen(r.control, "provisioning", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
		err = e
		if e == nil {
			err = errors.Join(marker.Sync(), marker.Close(), r.control.Sync())
		}
	}
	if err == nil && fresh {
		r.policy, err = detect(gen)
		if err == nil {
			err = unix.Mkdirat(int(gen.Fd()), "public", 0700)
		}
		if err == nil {
			r.public, err = homeOpen(gen, "public", unix.O_RDONLY|unix.O_DIRECTORY, 0)
		}
		if err == nil {
			err = assignNewPublic(r.public, r.policy)
		}
		if err == nil {
			err = r.public.Sync()
		}
		if err == nil {
			err = gen.Sync()
		}
		if err == nil {
			err = savePublicPolicy(r.control, r.policy)
		}
		if err == nil {
			err = unix.Unlinkat(int(r.control.Fd()), "provisioning", 0)
			if err == nil {
				err = r.control.Sync()
			}
			if err == nil {
				err = parent.Sync()
			}
		}
	} else if err == nil {
		marker, e := homeOpen(r.control, "provisioning", unix.O_RDONLY, 0)
		if marker != nil {
			marker.Close()
		}
		if !errors.Is(e, os.ErrNotExist) {
			err = errHomeForbidden
		} else {
			r.policy, err = loadPublicPolicy(r.control)
		}
		if err == nil {
			r.public, err = homeOpen(gen, "public", unix.O_RDONLY|unix.O_DIRECTORY, 0)
		}
	}
	if err == nil {
		err = validatePublicTree(r.public, r.policy, false)
	}
	if err == nil && g.Domain != FileServiceArchive {
		err = unix.Flock(int(r.admission.Fd()), unix.LOCK_SH|unix.LOCK_NB)
	}
	if err == nil && g.Domain != FileServiceReceipts && g.Operation != "purge" {
		marker, e := homeFile(r.control, "deleted")
		if marker != nil {
			marker.Close()
		}
		if !errors.Is(e, os.ErrNotExist) {
			err = ErrFileServiceDenied
		}
	}
	if err == nil && g.Domain != FileServiceReceipts && g.Operation != "purge" {
		state, e := homeFile(r.private, ".archive-state")
		if e == nil {
			raw, readErr := io.ReadAll(io.LimitReader(state, 64))
			state.Close()
			if readErr != nil || string(raw) != "restoring\nverified\n" {
				err = ErrFileServiceDenied
			}
		} else if !errors.Is(e, os.ErrNotExist) {
			err = e
		}
	}
	if err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

// fileServiceReceiptRetention exceeds the maximum grant lifetime (5 minutes),
// so no capability can still reconcile a pruned terminal receipt.
const fileServiceReceiptRetention = 15 * time.Minute

// pruneFileServiceControl removes only provably idle per-operation state:
// lock files no live operation holds, and terminal (durable/failed) receipts
// older than the retention window. Started/approved/uncertain receipts, purge
// claims, staging files and markers are always kept. Entries are unlinked by
// confined name after a no-follow regular-file check; nothing is followed.
func pruneFileServiceControl(control *os.File, now time.Time) error {
	if err := unix.Flock(int(control.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	defer unix.Flock(int(control.Fd()), unix.LOCK_UN)
	d, err := homeOpen(control, ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer d.Close()
	removed := false
	for scanned := 0; scanned < 1<<16; {
		entries, e := d.ReadDir(256)
		for _, entry := range entries {
			scanned++
			name := entry.Name()
			var st unix.Stat_t
			if unix.Fstatat(int(control.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
				continue
			}
			if id, ok := strings.CutPrefix(name, "lock-"); ok {
				// Purge identities are deterministic and reconciled forever.
				if !store.CanonicalFileStorageUUID(id) || unix.Fstatat(int(control.Fd()), "claim-"+id, &st, unix.AT_SYMLINK_NOFOLLOW) == nil {
					continue
				}
				lock, oe := homeOpen(control, name, unix.O_RDWR, 0)
				if oe != nil {
					continue
				}
				if unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB) == nil {
					if unix.Unlinkat(int(control.Fd()), name, 0) == nil {
						removed = true
					}
					_ = unix.Flock(int(lock.Fd()), unix.LOCK_UN)
				}
				lock.Close()
				continue
			}
			if !store.CanonicalFileStorageUUID(name) || now.Sub(time.Unix(st.Mtim.Sec, st.Mtim.Nsec)) < fileServiceReceiptRetention || unix.Fstatat(int(control.Fd()), "claim-"+name, &unix.Stat_t{}, unix.AT_SYMLINK_NOFOLLOW) == nil {
				continue
			}
			f, oe := homeFile(control, name)
			if oe != nil {
				continue
			}
			raw, re := io.ReadAll(io.LimitReader(f, 4097))
			f.Close()
			var receipt FileServiceReceipt
			if re != nil || len(raw) > 4096 || json.Unmarshal(raw, &receipt) != nil || receipt.OperationID != name {
				continue
			}
			if receipt.State == FileServiceDurable || receipt.State == FileServiceFailed {
				if unix.Unlinkat(int(control.Fd()), name, 0) == nil {
					removed = true
				}
			}
		}
		if e != nil {
			if e == io.EOF {
				break
			}
			return e
		}
	}
	if removed {
		return control.Sync()
	}
	return nil
}

func (r *fileServiceRoots) begin(g FileServiceGrant) error {
	lock, err := homeOpen(r.control, "lock-"+g.OperationID, unix.O_RDWR|unix.O_CREAT, 0600)
	if err != nil {
		return err
	}
	if _, err = homeStat(lock, true); err != nil {
		lock.Close()
		return err
	}
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		return ErrFileServiceReplay
	}
	r.lock = lock
	_, err = r.receipt(g.OperationID)
	if !errors.Is(err, os.ErrNotExist) {
		return ErrFileServiceReplay
	}
	if g.Domain == FileServiceArchive && g.Operation == "purge" {
		// Permanent exclusive claim precedes even the started receipt. A crash in
		// between strands the operation uncertain, never eligible for replay.
		claim, e := homeOpen(r.control, "claim-"+g.OperationID, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
		if e != nil {
			return errors.Join(ErrFileServiceReplay, e)
		}
		e = errors.Join(claim.Sync(), claim.Close(), r.control.Sync())
		if e != nil {
			return e
		}
	}
	return r.save(FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: FileServiceStarted})
}
func (r *fileServiceRoots) receipt(id string) (FileServiceReceipt, error) {
	var result FileServiceReceipt
	f, err := homeFile(r.control, id)
	if err != nil {
		return result, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(raw) > 4096 {
		return result, ErrFileServiceDenied
	}
	err = json.Unmarshal(raw, &result)
	if err == nil && result.OperationID != id {
		err = ErrFileServiceDenied
	}
	return result, err
}
func (r *fileServiceRoots) save(receipt FileServiceReceipt) error {
	// Serialize temporary receipt creation/publication with protected control
	// validation. Resource admission remains shared for independent readers.
	if err := unix.Flock(int(r.control.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	defer unix.Flock(int(r.control.Fd()), unix.LOCK_UN)
	// A receipt is durable before READY and after the engine's full readback/fsync.
	tmp := "receipt-stage-" + uuid.NewString()
	f, err := homeOpen(r.control, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = homeStat(f, true); err == nil {
		err = json.NewEncoder(f).Encode(receipt)
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	if err = unix.Renameat(int(r.control.Fd()), tmp, int(r.control.Fd()), receipt.OperationID); err != nil {
		return err
	}
	return r.control.Sync()
}
func runFileServiceEngine(g FileServiceGrant, r *fileServiceRoots, input io.Reader, output io.Writer) error {
	if g.Operation == "ensure" {
		return json.NewEncoder(output).Encode(map[string]bool{"ready": true})
	}
	switch g.Domain {
	case FileServicePublic, FileServiceContent:
		return runBotHomeFilesWithPolicy(r.public, r.private, input, output, r.policy)
	case FileServiceWorkspace:
		return RunBotHomeWorkspace(r.private, input, output)
	case FileServiceArchive:
		if g.Operation == "purge" {
			in := bufio.NewReader(input)
			if _, err := in.ReadSlice('\n'); err != nil {
				return err
			}
			if err := fileServiceEngineReady(output, nil); err != nil {
				return err
			}
			decision, err := in.ReadSlice('\n')
			if err != nil {
				return err
			}
			if string(decision) != "commit\n" {
				return ErrFileServiceDenied
			}
			marker, err := homeOpen(r.control, "deleted", unix.O_WRONLY|unix.O_CREAT, 0600)
			if err != nil {
				return err
			}
			if _, err := homeStat(marker, true); err != nil {
				marker.Close()
				return err
			}
			err = errors.Join(marker.Sync(), marker.Close(), r.control.Sync())
			if err != nil {
				return err
			}
			for _, root := range []*os.File{r.public, r.private} {
				entries, err := root.ReadDir(-1)
				if err != nil {
					return err
				}
				if len(entries) > 8192 {
					return errors.New("resource directory quota")
				}
				for _, entry := range entries {
					if entry.IsDir() {
						err = workspaceRemoveTree(root, entry.Name())
					} else {
						err = unix.Unlinkat(int(root.Fd()), entry.Name(), 0)
					}
					if err != nil {
						return err
					}
				}
				if err := root.Sync(); err != nil {
					return err
				}
			}
			return nil
		}
		return runBotHomeArchiveWithPolicy(r.public, r.private, input, output, false, r.policy)
	default:
		return ErrFileServiceDenied
	}
}

// Only descriptor-confined ENOENT of both entries is positive absence proof.
func (r *fileServiceRoots) purgeNotSubmitted(g FileServiceGrant) bool {
	if _, err := r.receipt(g.OperationID); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	claim, err := homeFile(r.control, "claim-"+g.OperationID)
	if claim != nil {
		claim.Close()
	}
	return errors.Is(err, os.ErrNotExist)
}

// Typed control prevents arbitrary binary file bytes from becoming READY.
func fileServiceEngineReady(w io.Writer, legacy []byte) error {
	if control, ok := w.(interface{ Ready() error }); ok {
		return control.Ready()
	}
	_, err := w.Write(legacy)
	return err
}

func protectedOwnerIDs() (int, int) {
	if o := protectedOwner.Load(); o != nil {
		return o.UID, o.GID
	}
	return 0, 0
}
