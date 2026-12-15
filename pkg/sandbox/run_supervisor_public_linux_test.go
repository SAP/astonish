//go:build linux

package sandbox

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSupervisorPublicPaths(t *testing.T) {
	for _, tc := range []struct {
		source, target, workspace, bot string
		euid                           int
		uid, gid                       uint32
		ok                             bool
	}{
		{"/astonish/session-workspace", "/sandbox/rootfs/workspace", "/workspace", "", 0, 1000, 1000, true},
		{"/mnt/astonish-bot-home", "/sandbox/rootfs/workspace", "", "1", 0, 1000, 1000, true},
		{"/astonish/session-workspace", "/sandbox/rootfs/workspace", "/workspace", "", 1000, 1000, 1000, false},
		{"/astonish/session-workspace", "/sandbox/rootfs/workspace", "/workspace", "", 0, 0, 1000, false},
		{"/astonish/session-workspace", "/sandbox/rootfs/workspace", "/workspace", "", 0, 1000, ^uint32(0), false},
		{"/astonish/session-workspace", "/sandbox/rootfs/../outside", "/../outside", "", 0, 1000, 1000, false},
		{"/astonish/session-workspace", "/sandbox/rootfs/run/astonish-grant", "/run/astonish-grant", "", 0, 1000, 1000, false},
		{"/astonish/session-workspace", "/sandbox/rootfs/proc", "/proc", "", 0, 1000, 1000, false},
		{"/astonish/session-workspace", "/sandbox/rootfs/workspace2", "/workspace", "", 0, 1000, 1000, false},
		{"/astonish/session-workspace", "/sandbox/rootfs", "/", "", 0, 1000, 1000, false},
		{"/mnt/astonish-bot-home", "/sandbox/rootfs/workspace", "", "", 0, 1000, 1000, false},
		{"/mnt/astonish-bot-home", "/sandbox/rootfs/root", "", "1", 0, 1000, 1000, false},
		{"/astonish/shared-files", "/sandbox/rootfs/workspace", "/workspace", "", 0, 1000, 1000, false},
		{"/astonish/session-workspace/private", "/sandbox/rootfs/workspace", "/workspace", "", 0, 1000, 1000, false},
	} {
		err := validateSupervisorPublicPaths(tc.source, tc.target, tc.workspace, tc.bot, tc.euid, tc.uid, tc.gid)
		if (err == nil) != tc.ok {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
}

func TestSupervisorPublicSource(t *testing.T) {
	const source = "/astonish/session-workspace"
	valid := "40 1 8:1 /v1/org/session/generation/public /astonish/session-workspace rw - ext4 /dev/vda rw\n"
	for _, tc := range []struct {
		evidence string
		ok       bool
	}{
		{valid, true},
		{"40 1 8:1 / /astonish/session-workspace rw - ext4 /dev/vda rw\n", false},
		{"40 1 8:1 /v1/org/session/generation/private /astonish/session-workspace rw - ext4 /dev/vda rw\n", false},
		{"40 1 8:1 /public /astonish/session-workspace rw - tmpfs tmpfs rw\n", false},
		{valid + "41 40 0:1 / /astonish/session-workspace/hidden rw - proc proc rw\n", false},
		{valid + valid, false},
		{"", false},
		// Kubernetes subPath bind of an NFS claim: root "/", subtree in source.
		{"4095 4085 0:566 / /astonish/session-workspace rw,relatime - nfs4 10.0.0.1:/share/v1/orgs/o/users/u/sessions/s/g/public rw,vers=4.1\n", true},
		{"4095 4085 0:566 / /astonish/session-workspace rw,relatime - nfs4 10.0.0.1:/share/v1/orgs/o/users/u/sessions/s/g/private rw\n", false},
		{"4095 4085 0:566 / /astonish/session-workspace rw,relatime - nfs4 10.0.0.1:/share rw\n", false},
		{"4095 4085 0:566 / /astonish/session-workspace rw,relatime - nfs4 10.0.0.1:/share/x/../public rw\n", false},
		{"4095 4085 0:566 / /astonish/session-workspace rw - ext4 10.0.0.1:/share/public rw\n", false},
	} {
		if err := validateSupervisorPublicSource(source, tc.evidence); (err == nil) != tc.ok {
			t.Fatalf("%q: %v", tc.evidence, err)
		}
	}
}

func TestSupervisorPublicOwners(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root ownership fixture")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := validateSupervisorPublicOwners(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := validateSupervisorPublicOwners(dir); err == nil {
		t.Fatal("hardlink accepted")
	}
	os.Remove(filepath.Join(dir, "alias"))
	if err := os.Symlink(file, filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := validateSupervisorPublicOwners(dir); err == nil {
		t.Fatal("symlink accepted")
	}
	os.Remove(filepath.Join(dir, "alias"))
	if err := os.Chown(file, 1000, 1000); err != nil {
		t.Fatal(err)
	}
	if err := validateSupervisorPublicOwners(dir); err == nil {
		t.Fatal("legacy mixed ownership accepted")
	}
}

// Opt-in isolated behavior gate: /idmap-fixture must be an empty disposable ext4,
// XFS or btrfs volume, and ASTONISH_SUPERVISOR_BINARY a trusted root-owned CLI.
// An enabled gate never skips unavailable kernel/filesystem support.
func TestSupervisorPublicIDMapLive(t *testing.T) {
	if os.Getenv("ASTONISH_PUBLIC_IDMAP_LIVE") != "1" {
		t.Skip("isolated public idmap gate not requested")
	}
	if os.Getenv("ASTONISH_PUBLIC_IDMAP_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSupervisorPublicIDMapLive$", "-test.v")
		cmd.Env = append(os.Environ(), "ASTONISH_PUBLIC_IDMAP_CHILD=1")
		cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS}
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("isolated namespace: %v\n%s", err, output)
		}
		t.Log(string(output))
		return
	}
	if os.Geteuid() != 0 {
		t.Fatal("requires trusted outer root")
	}
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		t.Fatal(err)
	}
	backing, err := os.MkdirTemp("/idmap-fixture", "idmap-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(backing)
	public := filepath.Join(backing, "public")
	if err := os.Mkdir(public, 0700); err != nil {
		t.Fatal(err)
	}
	exact := []byte("same backing bytes\x00\xff\n")
	if err := os.WriteFile(filepath.Join(public, "exact"), exact, 0600); err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(filepath.Join(public, "exact"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	for _, p := range []string{"/astonish/session-workspace", "/sandbox/rootfs/workspace", "/sandbox/rootfs/alias"} {
		if err := os.MkdirAll(p, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Mount(public, "/astonish/session-workspace", "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount("/astonish/session-workspace", unix.MNT_DETACH)
	binary := os.Getenv("ASTONISH_SUPERVISOR_BINARY")
	if binary == "" {
		t.Fatal("missing trusted CLI")
	}
	run := func(target string) ([]byte, error) {
		cmd := exec.Command(binary, "run-supervisor", "mount-public", "--source=/astonish/session-workspace", "--target="+target, "--uid=1000", "--gid=1000")
		cmd.Env = append(os.Environ(), "ASTONISH_SESSION_WORKSPACE=/workspace")
		return cmd.CombinedOutput()
	}
	if output, err := run("/sandbox/rootfs/run"); err == nil {
		t.Fatalf("authority target accepted: %s", output)
	}
	untrusted := exec.Command(binary, "run-supervisor", "mount-public", "--source=/astonish/session-workspace", "--target=/sandbox/rootfs/workspace")
	untrusted.Env = append(os.Environ(), "ASTONISH_SESSION_WORKSPACE=/workspace")
	untrusted.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1000, Gid: 1000}}
	if output, err := untrusted.CombinedOutput(); err == nil {
		t.Fatalf("workload authority accepted: %s", output)
	}
	if err := os.Symlink("workspace", "/sandbox/rootfs/aliased"); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "run-supervisor", "mount-public", "--source=/astonish/session-workspace", "--target=/sandbox/rootfs/aliased")
	cmd.Env = append(os.Environ(), "ASTONISH_SESSION_WORKSPACE=/aliased")
	if output, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("symlink target accepted: %s", output)
	}
	if output, err := run("/sandbox/rootfs/workspace"); err != nil {
		t.Fatalf("public mount: %v %s", err, output)
	}
	defer unix.Unmount("/sandbox/rootfs/workspace", unix.MNT_DETACH)
	evidence, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	if err := validateAuthorityMounts("/sandbox/rootfs", string(evidence)); err != nil {
		t.Fatalf("worker rejects public mount: %v", err)
	}
	workload := exec.Command("/bin/sh", "-c", "cat /sandbox/rootfs/workspace/exact; printf 'workload-created' > /sandbox/rootfs/workspace/new")
	workload.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1000, Gid: 1000}}
	output, err := workload.CombinedOutput()
	if err != nil || !bytes.Equal(output, exact) {
		t.Fatalf("UID1000 exact bytes: %q %v", output, err)
	}
	for _, name := range []string{"", "exact", "new"} {
		st, err := os.Stat(filepath.Join(public, name))
		if err != nil {
			t.Fatal(err)
		}
		raw := st.Sys().(*syscall.Stat_t)
		if raw.Uid != 0 || raw.Gid != 0 {
			t.Fatalf("backing ownership changed: %s %d:%d", name, raw.Uid, raw.Gid)
		}
		if (name == "" && st.Mode().Perm() != 0700) || (name == "exact" && st.Mode().Perm() != 0600) {
			t.Fatalf("backing mode changed: %s %o", name, st.Mode().Perm())
		}
		mapped, err := os.Stat(filepath.Join("/sandbox/rootfs/workspace", name))
		if err != nil {
			t.Fatal(err)
		}
		view := mapped.Sys().(*syscall.Stat_t)
		if view.Uid != 1000 || view.Gid != 1000 || raw.Ino != view.Ino || raw.Dev != view.Dev {
			t.Fatalf("not same idmapped inode: %s %+v %+v", name, raw, view)
		}
	}
	after := make([]byte, len(exact))
	if _, err := held.ReadAt(after, 0); err != nil || !bytes.Equal(after, exact) {
		t.Fatalf("root held descriptor bytes changed: %q %v", after, err)
	}
	created, err := os.ReadFile(filepath.Join(public, "new"))
	if err != nil || string(created) != "workload-created" {
		t.Fatalf("API/root backing read: %q %v", created, err)
	}
	// The Bot Home takes the same /workspace target as Chat; release the Chat
	// view first so this exercises the Bot source on its own mount point.
	if err := unix.Unmount("/sandbox/rootfs/workspace", unix.MNT_DETACH); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll("/mnt/astonish-bot-home", 0755); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount(public, "/mnt/astonish-bot-home", "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount("/mnt/astonish-bot-home", unix.MNT_DETACH)
	bot := exec.Command(binary, "run-supervisor", "mount-public", "--source=/mnt/astonish-bot-home", "--target=/sandbox/rootfs/workspace", "--uid=1000", "--gid=1000")
	bot.Env = append(os.Environ(), "ASTONISH_BOT_HOME=1")
	if output, err := bot.CombinedOutput(); err != nil {
		t.Fatalf("Bot Home public mount: %v %s", err, output)
	}
	defer unix.Unmount("/sandbox/rootfs/workspace", unix.MNT_DETACH)
	botRead := exec.Command("/bin/cat", "/sandbox/rootfs/workspace/exact")
	botRead.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1000, Gid: 1000}}
	if output, err := botRead.CombinedOutput(); err != nil || !bytes.Equal(output, exact) {
		t.Fatalf("Bot Home exact bytes: %q %v", output, err)
	}
	t.Log("public idmap: Chat and Bot Home exact bytes/inodes; root:root 0700/0600 unchanged; UID1000 create maps backing root; worker canonical mount accepted")
}

func TestSupervisorNativePublicOwnership(t *testing.T) {
	const source = "/astonish/session-workspace"
	valid := "40 1 0:42 /v1/orgs/org/users/owner/sessions/id/generation/public /astonish/session-workspace rw - nfs4 server:/export rw\n"
	for _, tc := range []struct {
		name, evidence string
		ok             bool
	}{
		{"exact", valid, true},
		{"private", strings.Replace(valid, "/public ", "/private ", 1), false},
		{"arbitrary", strings.Replace(valid, "/v1/orgs/org/users/owner/sessions/id/generation/public", "/public", 1), false},
		{"local", strings.Replace(valid, "nfs4", "ext4", 1), false},
		{"nested", valid + "41 40 0:1 / /astonish/session-workspace/nested rw - tmpfs tmpfs rw\n", false},
		{"duplicate", valid + valid, false},
		{"k8s-subpath", "4095 4085 0:566 / /astonish/session-workspace rw,relatime - nfs4 10.0.0.1:/share_1/v1/orgs/org/users/owner/sessions/id/generation/public rw\n", true},
		{"k8s-subpath-private", "4095 4085 0:566 / /astonish/session-workspace rw,relatime - nfs4 10.0.0.1:/share_1/v1/orgs/org/users/owner/sessions/id/generation/private rw\n", false},
		{"k8s-subpath-short", "4095 4085 0:566 / /astonish/session-workspace rw,relatime - nfs4 10.0.0.1:/share_1/public rw\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateSupervisorNativeSource(source, tc.evidence); (err == nil) != tc.ok {
				t.Fatal(err)
			}
		})
	}
	if err := validateSupervisorNativeSource("/astonish/shared-files", valid); err == nil {
		t.Fatal("shared root accepted")
	}
	for _, kind := range []string{"native", "root", "mixed", "link", "hardlink"} {
		t.Run(kind, func(t *testing.T) {
			_, _, r := ownershipFixture(t, NativeWorkloadV1)
			f, err := homeOpen(r.public, "file", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
			if err != nil {
				t.Fatal(err)
			}
			if kind != "mixed" {
				if err = assignNewPublic(f, NativeWorkloadV1); err != nil {
					t.Fatal(err)
				}
			}
			f.Close()
			switch kind {
			case "root":
				if err = unix.Fchown(int(r.public.Fd()), 0, 0); err != nil {
					t.Fatal(err)
				}
			case "link":
				if err = unix.Symlinkat("../private", int(r.public.Fd()), "alias"); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err = unix.Linkat(int(r.public.Fd()), "file", int(r.public.Fd()), "alias", 0); err != nil {
					t.Fatal(err)
				}
			}
			if err = validatePublicTree(r.public, NativeWorkloadV1, false); (err == nil) != (kind == "native") {
				t.Fatal(kind, err)
			}
		})
	}
	t.Run("nested-descriptor-denial", func(t *testing.T) {
		if os.Getenv("ASTONISH_OWNERSHIP_NESTED_CHILD") != "1" {
			cmd := exec.Command(os.Args[0], "-test.run=^TestSupervisorNativePublicOwnership$/nested-descriptor-denial$", "-test.v")
			cmd.Env = append(os.Environ(), "ASTONISH_OWNERSHIP_NESTED_CHILD=1")
			cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS}
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("mount namespace: %v %s", err, output)
			}
			t.Log(string(output))
			return
		}
		if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "nested"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := unix.Mount("tmpfs", filepath.Join(root, "nested"), "tmpfs", 0, ""); err != nil {
			t.Fatal(err)
		}
		defer unix.Unmount(filepath.Join(root, "nested"), 0)
		f, err := openFileServiceRoot(root)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err = validatePublicTree(f, RootIDMapV1, false); err == nil {
			t.Fatal("nested mount accepted")
		}
	})
}
