//go:build linux

package sandbox

import (
	"errors"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

// Linux NFS clients reject every renameat2 flag with EINVAL (the kernel NFS
// rename op carries no flags). Shared file-service volumes are commonly RWX
// NFS claims, so atomic replacement primitives fall back to flag-free
// operations with equivalent outcomes. Local filesystems keep renameat2.

// renameNoReplace moves oldName to newName, failing with EEXIST when newName
// exists. Without RENAME_NOREPLACE it checks absence (no-follow) and then
// renames without flags. linkat+unlink is not used: NFS silly-renames an
// unlinked open staging file, which would keep a second link and break the
// single-link invariant. Callers hold the resource lock, so only an
// untrusted workload writer in the public tree can race the check, and the
// effect is the same as an ordinary replacing write of public bytes.
// Protected/immutable trees are never writable by the workload.
func renameNoReplace(olddir int, oldName string, newdir int, newName string) error {
	err := unix.Renameat2(olddir, oldName, newdir, newName, unix.RENAME_NOREPLACE)
	if !errors.Is(err, unix.EINVAL) {
		return err
	}
	var st unix.Stat_t
	if err = unix.Fstatat(olddir, oldName, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if mode := st.Mode & unix.S_IFMT; mode != unix.S_IFREG && mode != unix.S_IFDIR {
		return unix.EINVAL
	}
	var target unix.Stat_t
	if err = unix.Fstatat(newdir, newName, &target, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		return unix.EEXIST
	} else if !errors.Is(err, unix.ENOENT) {
		return err
	}
	return unix.Renameat(olddir, oldName, newdir, newName)
}

// renameExchange atomically swaps two entries in one directory when the
// filesystem supports RENAME_EXCHANGE. Otherwise it performs three plain
// renames (name→hold, stage→name, hold→stage) so the post-state is identical:
// name holds the new tree and stage holds the previous one. A failure restores
// the original placement; a crash between steps leaves the previous tree
// under the hold name, never deleted.
func renameExchange(dir int, stage, name string) error {
	err := unix.Renameat2(dir, stage, dir, name, unix.RENAME_EXCHANGE)
	if !errors.Is(err, unix.EINVAL) {
		return err
	}
	hold := ".exchange-" + uuid.NewString()
	if err = unix.Renameat(dir, name, dir, hold); err != nil {
		return err
	}
	if err = unix.Renameat(dir, stage, dir, name); err != nil {
		return errors.Join(err, unix.Renameat(dir, hold, dir, name))
	}
	return unix.Renameat(dir, hold, dir, stage)
}
