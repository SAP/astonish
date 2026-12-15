//go:build linux

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// MountSupervisorPublic mounts only a service-owned public subtree. The caller
// is the trusted outer entrypoint, never a workload or a supervisor RPC client.
// No ownership on the backing filesystem is changed.
func MountSupervisorPublic(ctx context.Context, source, target string, uid, gid uint32) error {
	if err := validateSupervisorPublicPaths(source, target, os.Getenv("ASTONISH_SESSION_WORKSPACE"), os.Getenv("ASTONISH_BOT_HOME"), os.Geteuid(), uid, gid); err != nil {
		return err
	}
	// UID 0 in an untrusted user namespace is not outer authority.
	mapping, err := os.ReadFile("/proc/self/uid_map")
	if err != nil || strings.Join(strings.Fields(string(mapping)), " ") != "0 0 4294967295" {
		return errors.New("sandbox: public mount requires outer root user namespace")
	}
	for _, p := range []string{source, target} {
		resolved, e := filepath.EvalSymlinks(p)
		if e != nil || resolved != p {
			return errors.New("sandbox: public mount path missing or symlink alias")
		}
	}
	evidence, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	if err := validateSupervisorPublicSource(source, string(evidence)); err != nil {
		return err
	}
	src, err := unix.Open(source, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(src)
	dst, err := unix.Open(target, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(dst)
	// Legacy mixed-ownership trees are not silently reinterpreted by this map.
	policy := RootIDMapV1
	var fs unix.Statfs_t
	if err := unix.Fstatfs(src, &fs); err != nil {
		return err
	}
	if fs.Type == unix.NFS_SUPER_MAGIC {
		if uid != publicWorkloadID || gid != publicWorkloadID {
			return errHomeForbidden
		}
		if err := validateSupervisorNativeSource(source, string(evidence)); err != nil {
			return err
		}
		policy = NativeWorkloadV1
	}
	copyfd, err := unix.Dup(src)
	if err != nil {
		return err
	}
	sourceRoot := os.NewFile(uintptr(copyfd), source)
	defer sourceRoot.Close()
	public, err := homeOpen(sourceRoot, ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer public.Close()
	if err := validatePublicTree(public, policy, false); err != nil {
		return err
	}
	if policy == NativeWorkloadV1 {
		tree, err := unix.OpenTree(src, "", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_EMPTY_PATH)
		if err != nil {
			return fmt.Errorf("%w: native public open_tree: %v", ErrRunSupervisorUnsupported, err)
		}
		defer unix.Close(tree)
		if err = unix.MountSetattr(tree, "", unix.AT_EMPTY_PATH, &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_NOSUID | unix.MOUNT_ATTR_NODEV}); err != nil {
			return err
		}
		return unix.MoveMount(tree, "", dst, "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH)
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if err := trustedSupervisorPath(executable, false); err != nil {
		return err
	}
	read, write, err := os.Pipe()
	if err != nil {
		return err
	}
	defer write.Close()
	child := exec.CommandContext(ctx, executable, "run-supervisor", "idmap-userns")
	child.Env = []string{}
	child.ExtraFiles = []*os.File{read}
	child.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER, UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: int(uid), Size: 1}}, GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: int(gid), Size: 1}}, Pdeathsig: syscall.SIGKILL}
	if err := child.Start(); err != nil {
		read.Close()
		return fmt.Errorf("%w: public idmap user namespace: %v", ErrRunSupervisorUnsupported, err)
	}
	read.Close()
	defer func() { write.Close(); _ = child.Process.Kill(); _ = child.Wait() }()
	ns, err := os.Open("/proc/" + strconv.Itoa(child.Process.Pid) + "/ns/user")
	if err != nil {
		return err
	}
	defer ns.Close()
	tree, err := unix.OpenTree(src, "", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_EMPTY_PATH)
	if err != nil {
		return fmt.Errorf("%w: public open_tree requires idmap-capable kernel/filesystem: %v", ErrRunSupervisorUnsupported, err)
	}
	defer unix.Close(tree)
	if err := unix.MountSetattr(tree, "", unix.AT_EMPTY_PATH, &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_IDMAP | unix.MOUNT_ATTR_NOSUID | unix.MOUNT_ATTR_NODEV, Userns_fd: uint64(ns.Fd())}); err != nil {
		return fmt.Errorf("%w: public mount_setattr IDMAP unsupported: %v", ErrRunSupervisorUnsupported, err)
	}
	if err := unix.MoveMount(tree, "", dst, "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH); err != nil {
		return fmt.Errorf("sandbox: public move_mount: %w", err)
	}
	return nil
}

// RunSupervisorIDMapUserNS is an inert private re-exec: no workload code, socket,
// token or path inputs. Closing the trusted parent's descriptor ends its lifetime.
func RunSupervisorIDMapUserNS() error {
	if os.Geteuid() != 0 {
		return errors.New("sandbox: invalid idmap namespace helper")
	}
	f := os.NewFile(3, "idmap-lifetime")
	if f == nil {
		return errors.New("sandbox: missing idmap lifetime descriptor")
	}
	defer f.Close()
	_, err := io.Copy(io.Discard, f)
	return err
}

func validateSupervisorPublicPaths(source, target, workspace, botHome string, euid int, uid, gid uint32) error {
	if euid != 0 || uid == 0 || gid == 0 || uid == ^uint32(0) || gid == ^uint32(0) {
		return errors.New("sandbox: public mount requires outer root and nonzero mappable workload IDs")
	}
	if !filepath.IsAbs(target) || filepath.Clean(target) != target || strings.ContainsAny(target, "\x00\\\t\n ") {
		return errors.New("sandbox: noncanonical public target")
	}
	switch source {
	case "/astonish/session-workspace":
		if !filepath.IsAbs(workspace) || filepath.Clean(workspace) != workspace || workspace == "/" || target != "/sandbox/rootfs"+workspace {
			return errors.New("sandbox: public target differs from declared workspace")
		}
		first := strings.Split(strings.TrimPrefix(workspace, "/"), "/")[0]
		switch first {
		case "proc", "sys", "dev", "run", "etc", "usr", "bin", "sbin", "lib", "lib64", "sandbox", "astonish", "mnt":
			return errors.New("sandbox: public target overlaps workload authority")
		}
	case "/mnt/astonish-bot-home":
		if botHome != "1" || target != "/sandbox/rootfs"+DefaultSessionWorkspaceMount {
			return errors.New("sandbox: public target differs from declared Bot Home")
		}
	default:
		return errors.New("sandbox: only canonical public sources accepted")
	}
	return nil
}

func validateSupervisorPublicSource(source, evidence string) error {
	found := false
	for _, line := range strings.Split(evidence, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 7 {
			continue
		}
		if fields[4] != source && !insideRoot(source, fields[4]) {
			continue
		}
		if fields[4] != source || found {
			return errors.New("sandbox: public source contains nested or duplicate mounts")
		}
		found = true
		split := strings.Index(line, " - ")
		if split < 0 {
			return errors.New("sandbox: malformed public mount evidence")
		}
		fs := strings.Fields(line[split+3:])
		if len(fs) < 3 {
			return errors.New("sandbox: malformed public mount filesystem")
		}
		root := supervisorMountRoot(fields[3], fs)
		if strings.Contains(root, "\\") || filepath.Clean(root) != root || filepath.Base(root) != "public" {
			return errors.New("sandbox: source is not an exact public subtree mount")
		}
		switch fs[0] {
		case "ext4", "xfs", "btrfs", "nfs", "nfs4":
		default:
			return fmt.Errorf("%w: public filesystem %s is not supported", ErrRunSupervisorUnsupported, fs[0])
		}
	}
	if !found {
		return errors.New("sandbox: canonical public source is not a mounted subtree")
	}
	return nil
}

func validateSupervisorPublicOwners(source string) error {
	root, err := openFileServiceRoot(source)
	if err != nil {
		return err
	}
	defer root.Close()
	return validatePublicTree(root, RootIDMapV1, false)
}

// The native branch is selected from kernel filesystem evidence, never an IDMAP
// error. Only a full versioned resource public root may use native ownership.
func validateSupervisorNativeSource(source, evidence string) error {
	if source != "/astonish/session-workspace" && source != "/mnt/astonish-bot-home" {
		return errHomeForbidden
	}
	if err := validateSupervisorPublicSource(source, evidence); err != nil {
		return err
	}
	for _, line := range strings.Split(evidence, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 7 || fields[4] != source {
			continue
		}
		split := strings.Index(line, " - ")
		if split < 0 {
			return errHomeForbidden
		}
		fs := strings.Fields(line[split+3:])
		if len(fs) < 3 || (fs[0] != "nfs" && fs[0] != "nfs4") {
			return errHomeForbidden
		}
		parts := strings.Split(strings.TrimPrefix(supervisorMountRoot(fields[3], fs), "/"), "/")
		// An NFS mount source carries the server's export prefix before the
		// versioned layout; only the trailing resource public root is ours.
		if len(parts) > 9 {
			parts = parts[len(parts)-9:]
		}
		if len(parts) != 9 || parts[0] != "v1" || parts[1] != "orgs" || (parts[3] != "users" && parts[3] != "teams") || (parts[5] != "sessions" && parts[5] != "bots") || parts[8] != "public" {
			return errHomeForbidden
		}
		for _, i := range []int{2, 4, 6, 7} {
			if parts[i] == "" || parts[i] == "." || parts[i] == ".." {
				return errHomeForbidden
			}
		}
		return nil
	}
	return errHomeForbidden
}

// supervisorMountRoot returns the mounted directory reported by the kernel.
// NFS (including Kubernetes subPath bind mounts of an NFS claim) reports "/"
// as the root and the mounted directory in the source ("server:/export/<path>").
func supervisorMountRoot(root string, fs []string) string {
	if (fs[0] == "nfs" || fs[0] == "nfs4") && root == "/" {
		if i := strings.Index(fs[1], ":"); i >= 0 {
			return fs[1][i+1:]
		}
	}
	return root
}
