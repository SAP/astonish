package docker

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestExtractOverlayTar_WritesRegularFilesAndSymlinks(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	mustTarDir(t, tw, "a")
	mustTarFile(t, tw, "a/hello.txt", []byte("hi"))
	mustTarSymlink(t, tw, "a/link", "hello.txt")
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	dest := t.TempDir()
	if err := extractOverlayTar(bytes.NewReader(buf.Bytes()), dest); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "a/hello.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hi" {
		t.Fatalf("content = %q", got)
	}
	link, err := os.Readlink(filepath.Join(dest, "a/link"))
	if err != nil {
		t.Fatal(err)
	}
	if link != "hello.txt" {
		t.Fatalf("symlink = %q", link)
	}
}

func TestExtractOverlayTar_SkipsDevicesAndRejectsEscape(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "dev/null", Typeflag: tar.TypeChar, Mode: 0666}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if err := extractOverlayTar(bytes.NewReader(buf.Bytes()), dest); err != nil {
		t.Fatal(err)
	}

	var escape bytes.Buffer
	tw = tar.NewWriter(&escape)
	mustTarFile(t, tw, "../etc/passwd", []byte("nope"))
	_ = tw.Close()
	if err := extractOverlayTar(bytes.NewReader(escape.Bytes()), dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, "etc/passwd")); err != nil {
		t.Fatal("cleaned path should land inside dest")
	}
}

func TestTarSafePath(t *testing.T) {
	root := t.TempDir()
	ok, err := tarSafePath(root, "usr/bin/bash")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "usr", "bin", "bash")
	if ok != want {
		t.Fatalf("path = %q want %q", ok, want)
	}
	cleaned, err := tarSafePath(root, "../outside")
	if err != nil {
		t.Fatal(err)
	}
	if cleaned != filepath.Join(root, "outside") {
		t.Fatalf("cleaned = %q", cleaned)
	}
}

func TestSkipCaseCollidingTarName_DropsLWPHead(t *testing.T) {
	if !skipCaseCollidingTarName("/tmp/usr/bin/HEAD") {
		t.Fatal("HEAD must be skipped so it cannot clobber coreutils head")
	}
	if skipCaseCollidingTarName("/tmp/usr/bin/bash") {
		t.Fatal("bash should not be skipped")
	}
}

func TestSkipCaseCollidingTarName_KeepsGitHead(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "root", "workspace", ".git")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"HEAD", "ORIG_HEAD", "FETCH_HEAD"} {
		if skipCaseCollidingTarName(filepath.Join(dir, name)) {
			t.Fatalf(".git/%s must be kept: a captured checkout needs it", name)
		}
	}
}

func TestExtractOverlayTar_KeepsGitHead(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range map[string]string{
		"root/workspace/.git/HEAD":            "ref: refs/heads/main\n",
		"root/workspace/.git/refs/heads/main": "0123456789abcdef0123456789abcdef01234567\n",
	} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	dest := t.TempDir()
	if err := extractOverlayTar(&buf, dest); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "root/workspace/.git/HEAD"))
	if err != nil || string(got) != "ref: refs/heads/main\n" {
		t.Fatalf(".git/HEAD lost in capture: %q %v", got, err)
	}
}

func TestCountingReader(t *testing.T) {
	var n atomic.Int64
	r := &countingReader{r: bytes.NewReader([]byte("abcd")), n: &n}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "abcd" || n.Load() != 4 {
		t.Fatalf("got %q n=%d", got, n.Load())
	}
}

func mustTarDir(t *testing.T, tw *tar.Writer, name string) {
	t.Helper()
	if err := tw.WriteHeader(&tar.Header{Name: name + "/", Typeflag: tar.TypeDir, Mode: 0755}); err != nil {
		t.Fatal(err)
	}
}

func mustTarFile(t *testing.T, tw *tar.Writer, name string, body []byte) {
	t.Helper()
	if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0644, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
}

func mustTarSymlink(t *testing.T, tw *tar.Writer, name, target string) {
	t.Helper()
	if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: target, Mode: 0777}); err != nil {
		t.Fatal(err)
	}
}

// The Go module cache stores read-only dirs (0555) and files (0444); the host
// extract must still write their children and leave a removable layer.
func TestExtractOverlayTar_ReadOnlyDirs(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, d := range []string{"root/go/pkg/mod/m@v1", "root/go/pkg/mod/m@v1/sub"} {
		if err := tw.WriteHeader(&tar.Header{Name: d + "/", Typeflag: tar.TypeDir, Mode: 0o555}); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"root/go/pkg/mod/m@v1/README.md", "root/go/pkg/mod/m@v1/sub/x.go"} {
		if err := tw.WriteHeader(&tar.Header{Name: f, Typeflag: tar.TypeReg, Mode: 0o444, Size: 2}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte("ok")); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "rootfs")
	if err := extractOverlayTar(bytes.NewReader(buf.Bytes()), dest); err != nil {
		t.Fatalf("extract: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "root/go/pkg/mod/m@v1/sub/x.go")); err != nil || string(got) != "ok" {
		t.Fatalf("x.go = %q, %v", got, err)
	}
	st, err := os.Stat(filepath.Join(dest, "root/go/pkg/mod/m@v1"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o755 {
		t.Fatalf("dir mode = %v, want 0755 (0555 + owner rwx)", st.Mode().Perm())
	}
	if err := os.RemoveAll(dest); err != nil {
		t.Fatalf("layer not removable: %v", err)
	}
}
