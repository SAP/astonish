//go:build linux

package sandbox

import (
	"errors"
	"io"
	"os"
	"strings"

	"github.com/google/uuid"

	"golang.org/x/sys/unix"
)

// publicOwnershipPolicy is trusted storage metadata, never request authority.
type publicOwnershipPolicy string

const (
	RootIDMapV1      publicOwnershipPolicy = "root-idmap-v1"
	NativeWorkloadV1 publicOwnershipPolicy = "native-workload-v1"
	publicWorkloadID                       = 1000
	// publicOwnershipMarker is the per-generation control file recording the
	// trusted public ownership policy. It is metadata, never a receipt.
	publicOwnershipMarker = "public-ownership-v1"
)

func (p publicOwnershipPolicy) ids() (int, int) {
	if p == NativeWorkloadV1 {
		return publicWorkloadID, publicWorkloadID
	}
	return protectedOwnerIDs()
}
func publicFilesystemPolicy(f *os.File) (publicOwnershipPolicy, error) {
	var s unix.Statfs_t
	if err := unix.Fstatfs(int(f.Fd()), &s); err != nil {
		return "", err
	}
	if s.Type == unix.NFS_SUPER_MAGIC {
		return NativeWorkloadV1, nil
	}
	return RootIDMapV1, nil
}
func checkPublicOwner(f *os.File, p publicOwnershipPolicy, protected bool) error {
	if p != RootIDMapV1 && p != NativeWorkloadV1 {
		return errHomeForbidden
	}
	s, err := homeStat(f, false)
	if err != nil {
		return err
	}
	uid, gid := p.ids()
	kind := s.Mode & unix.S_IFMT
	if int(s.Uid) != uid || int(s.Gid) != gid || (kind != unix.S_IFDIR && (kind != unix.S_IFREG || s.Nlink != 1)) {
		return errHomeForbidden
	}
	if protected && ((kind == unix.S_IFDIR && s.Mode&07777 != 0700) || (kind == unix.S_IFREG && s.Mode&07777 != 0600)) {
		return errHomeForbidden
	}
	return nil
}

// assignNewPublic is called only after an exclusive successful inode creation.
func assignNewPublic(f *os.File, p publicOwnershipPolicy) error {
	if err := checkPublicOwner(f, RootIDMapV1, true); err != nil {
		return err
	}
	if p == NativeWorkloadV1 {
		if err := unix.Fchown(int(f.Fd()), publicWorkloadID, publicWorkloadID); err != nil {
			return err
		}
	}
	return checkPublicOwner(f, p, true)
}
func publicDir(root *os.File, parts []string, create bool, p publicOwnershipPolicy, staging ...*os.File) (*os.File, error) {
	d, err := homeOpen(root, ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	if err = checkPublicOwner(d, p, false); err != nil {
		d.Close()
		return nil, err
	}
	for i, name := range parts {
		fresh := false
		if create {
			if p == NativeWorkloadV1 {
				if len(staging) != 1 {
					d.Close()
					return nil, errHomeForbidden
				}
				err = createNativePublicDir(d, name, staging[0])
			} else {
				err = unix.Mkdirat(int(d.Fd()), name, 0700)
			}
			fresh = err == nil && p != NativeWorkloadV1
			if err != nil && !errors.Is(err, unix.EEXIST) {
				d.Close()
				return nil, err
			}
		}
		next, e := homeOpen(root, strings.Join(parts[:i+1], "/"), unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if e == nil && fresh {
			e = assignNewPublic(next, p)
			if e == nil {
				e = next.Sync()
			}
			if e == nil {
				e = d.Sync()
			}
		}
		d.Close()
		if e == nil {
			e = checkPublicOwner(next, p, false)
		}
		if e != nil {
			if next != nil {
				next.Close()
			}
			return nil, e
		}
		d = next
	}
	return d, nil
}

// createNativePublicDir assigns ownership only while the new inode is in a
// root-owned private directory. Publishing with NOREPLACE never adopts an
// existing public inode, even if the workload replaces a path during creation.
func createNativePublicDir(parent *os.File, name string, staging *os.File) error {
	if staging == nil {
		return errHomeForbidden
	}
	if err := checkPublicOwner(staging, RootIDMapV1, true); err != nil {
		return err
	}
	tmp := ".native-dir-" + uuid.NewString()
	if err := unix.Mkdirat(int(staging.Fd()), tmp, 0700); err != nil {
		return err
	}
	defer unix.Unlinkat(int(staging.Fd()), tmp, unix.AT_REMOVEDIR)
	f, err := homeOpen(staging, tmp, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = assignNewPublic(f, NativeWorkloadV1); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = renameNoReplace(int(staging.Fd()), tmp, int(parent.Fd()), name); err != nil {
		return err
	}
	return errors.Join(parent.Sync(), staging.Sync())
}

// validatePublicTree uses root-relative openat2 for every inode, refusing aliases,
// special files and nested mounts. A finite budget bounds hostile tree traversal.
func validatePublicTree(root *os.File, p publicOwnershipPolicy, protected bool) error {
	budget := 8192
	var walk func(string, int) error
	walk = func(name string, depth int) error {
		budget--
		if budget < 0 || depth > 64 {
			return errHomeForbidden
		}
		f, err := homeOpen(root, name, unix.O_PATH, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		if err = checkPublicOwner(f, p, protected); err != nil {
			return err
		}
		s, err := homeStat(f, false)
		if err != nil {
			return err
		}
		if s.Mode&unix.S_IFMT != unix.S_IFDIR {
			return nil
		}
		// Reopen the pinned, type-validated directory, not its mutable name.
		d, err := homeOpen(f, ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if err != nil {
			return err
		}
		defer d.Close()
		entries, err := d.ReadDir(budget + 1)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if len(entries) > budget {
			return errHomeForbidden
		}
		d.Close()
		f.Close()
		for _, e := range entries {
			child := e.Name()
			if name != "." {
				child = name + "/" + child
			}
			if err = walk(child, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(".", 0)
}
func loadPublicPolicy(control *os.File) (publicOwnershipPolicy, error) {
	f, err := homeOpen(control, publicOwnershipMarker, unix.O_RDONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return RootIDMapV1, nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err = checkPublicOwner(f, RootIDMapV1, true); err != nil {
		return "", err
	}
	raw, err := io.ReadAll(io.LimitReader(f, 64))
	if err != nil {
		return "", err
	}
	p := publicOwnershipPolicy(strings.TrimSuffix(string(raw), "\n"))
	if p != RootIDMapV1 && p != NativeWorkloadV1 {
		return "", errHomeForbidden
	}
	return p, nil
}
func savePublicPolicy(control *os.File, p publicOwnershipPolicy) error {
	f, err := homeOpen(control, publicOwnershipMarker, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = checkPublicOwner(f, RootIDMapV1, true); err != nil {
		return err
	}
	if _, err = io.WriteString(f, string(p)+"\n"); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	return control.Sync()
}
