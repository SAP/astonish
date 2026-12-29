// Package pkgarchive builds deterministic plugin package archives and safely
// extracts tar.gz streams (used both for packages and GitHub tarballs).
package pkgarchive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// MaxPackageBytes caps the size of a packed archive.
const MaxPackageBytes = 50 << 20

// Limits bounds extraction.
type Limits struct {
	MaxTotalBytes int64
	MaxFileBytes  int64
	MaxFiles      int
	MaxDepth      int
}

// DefaultLimits are the limits used for GitHub tarballs and packages.
var DefaultLimits = Limits{
	MaxTotalBytes: 200 << 20,
	MaxFileBytes:  20 << 20,
	MaxFiles:      20000,
	MaxDepth:      32,
}

func (l Limits) withDefaults() Limits {
	if l.MaxTotalBytes <= 0 {
		l.MaxTotalBytes = DefaultLimits.MaxTotalBytes
	}
	if l.MaxFileBytes <= 0 {
		l.MaxFileBytes = DefaultLimits.MaxFileBytes
	}
	if l.MaxFiles <= 0 {
		l.MaxFiles = DefaultLimits.MaxFiles
	}
	if l.MaxDepth <= 0 {
		l.MaxDepth = DefaultLimits.MaxDepth
	}
	return l
}

// ErrLimit is wrapped by errors caused by exceeding a Limits bound.
var ErrLimit = errors.New("archive limit exceeded")

// ExtractOptions controls Extract.
type ExtractOptions struct {
	Limits Limits
	// StripTopLevel removes the first path component of every entry
	// (GitHub tarballs wrap content in "<repo>-<sha>/").
	StripTopLevel bool
}

// Result describes what Extract skipped.
type Result struct {
	Files   int
	Bytes   int64
	Skipped []string
}

func clampMode(m int64) os.FileMode {
	if m&0o111 != 0 {
		return 0o755
	}
	return 0o644
}

// cleanEntry validates a tar entry name and returns a clean relative slash
// path ("" for the root itself).
func cleanEntry(name string, strip bool) (string, error) {
	name = strings.ReplaceAll(name, `\`, "/")
	if strings.HasPrefix(name, "/") || filepath.IsAbs(name) || (len(name) > 1 && name[1] == ':') {
		return "", fmt.Errorf("absolute path %q", name)
	}
	parts := strings.Split(name, "/")
	for _, p := range parts {
		if p == ".." {
			return "", fmt.Errorf("path traversal in %q", name)
		}
	}
	if strip {
		if len(parts) <= 1 {
			return "", nil
		}
		parts = parts[1:]
	}
	c := path.Clean(strings.Join(parts, "/"))
	if c == "." {
		return "", nil
	}
	return c, nil
}

// Extract reads a gzip-compressed tar stream into dest (created if needed).
// Absolute and ".." entries are rejected (the whole extraction fails);
// symlinks escaping dest, hardlinks and special files are skipped; file modes
// are clamped to 0644/0755. Limits violations fail with ErrLimit.
func Extract(r io.Reader, dest string, opts ExtractOptions) (*Result, error) {
	lim := opts.Limits.withDefaults()
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return nil, fmt.Errorf("create %s: %w", dest, err)
	}
	absDest, err := filepath.Abs(dest)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", dest, err)
	}
	if absDest, err = filepath.EvalSymlinks(absDest); err != nil {
		return nil, fmt.Errorf("resolve %s: %w", dest, err)
	}
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("gunzip: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	res := &Result{}
	type link struct{ rel, target string }
	var links []link
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return res, fmt.Errorf("read tar: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}
		rel, err := cleanEntry(hdr.Name, opts.StripTopLevel)
		if err != nil {
			return res, fmt.Errorf("unsafe tar entry: %w", err)
		}
		if rel == "" {
			continue
		}
		if depth := strings.Count(rel, "/") + 1; depth > lim.MaxDepth {
			return res, fmt.Errorf("%w: %q deeper than %d", ErrLimit, rel, lim.MaxDepth)
		}
		target := filepath.Join(absDest, filepath.FromSlash(rel))
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := safeMkdir(absDest, rel); err != nil {
				return res, err
			}
		case tar.TypeReg, tar.TypeRegA:
			res.Files++
			if res.Files > lim.MaxFiles {
				return res, fmt.Errorf("%w: more than %d files", ErrLimit, lim.MaxFiles)
			}
			if hdr.Size > lim.MaxFileBytes {
				return res, fmt.Errorf("%w: %q is %d bytes (max %d)", ErrLimit, rel, hdr.Size, lim.MaxFileBytes)
			}
			if res.Bytes+hdr.Size > lim.MaxTotalBytes {
				return res, fmt.Errorf("%w: total size exceeds %d bytes", ErrLimit, lim.MaxTotalBytes)
			}
			if err := safeMkdir(absDest, path.Dir(rel)); err != nil {
				return res, err
			}
			n, err := writeFile(target, tr, clampMode(hdr.Mode), lim.MaxFileBytes)
			res.Bytes += n
			if err != nil {
				return res, fmt.Errorf("extract %q: %w", rel, err)
			}
		case tar.TypeSymlink:
			links = append(links, link{rel, hdr.Linkname})
		default:
			res.Skipped = append(res.Skipped, rel)
		}
	}
	// Symlinks are created last so they cannot redirect later file writes.
	for _, l := range links {
		if !symlinkInside(absDest, l.rel, l.target) {
			res.Skipped = append(res.Skipped, l.rel)
			continue
		}
		if err := safeMkdir(absDest, path.Dir(l.rel)); err != nil {
			return res, err
		}
		dst := filepath.Join(absDest, filepath.FromSlash(l.rel))
		if _, err := os.Lstat(dst); err == nil {
			res.Skipped = append(res.Skipped, l.rel)
			continue
		}
		if err := os.Symlink(filepath.FromSlash(l.target), dst); err != nil {
			return res, fmt.Errorf("symlink %q: %w", l.rel, err)
		}
	}
	return res, nil
}

func symlinkInside(root, rel, target string) bool {
	if target == "" || strings.HasPrefix(target, "/") || filepath.IsAbs(target) || strings.Contains(target, `\`) {
		return false
	}
	resolved := path.Clean(path.Join(path.Dir(rel), target))
	return resolved != ".." && !strings.HasPrefix(resolved, "../") && resolved != "."
}

// safeMkdir creates rel under root, refusing to traverse existing symlinks.
func safeMkdir(root, rel string) error {
	if rel == "" || rel == "." {
		return nil
	}
	cur := root
	for _, part := range strings.Split(rel, "/") {
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		switch {
		case err == nil && st.IsDir():
			continue
		case err == nil:
			return fmt.Errorf("unsafe tar entry: %q is not a directory", rel)
		case errors.Is(err, fs.ErrNotExist):
			if err := os.Mkdir(cur, 0o755); err != nil {
				return fmt.Errorf("mkdir %q: %w", rel, err)
			}
		default:
			return fmt.Errorf("stat %q: %w", rel, err)
		}
	}
	return nil
}

func writeFile(target string, r io.Reader, mode os.FileMode, max int64) (int64, error) {
	if st, err := os.Lstat(target); err == nil && !st.Mode().IsRegular() {
		return 0, errors.New("refusing to overwrite non-regular file")
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, io.LimitReader(r, max+1))
	cerr := f.Close()
	if err != nil {
		return n, err
	}
	if n > max {
		return n, fmt.Errorf("%w: file exceeds %d bytes", ErrLimit, max)
	}
	if cerr != nil {
		return n, cerr
	}
	return n, os.Chmod(target, mode)
}

// Pack builds a deterministic tar.gz of dir: entries sorted by path, zero
// mtime/uid/gid, modes clamped to 0644/0755 (dirs 0755). Symlinks are kept
// only when they stay inside dir. It returns the archive and "sha256:<hex>".
func Pack(dir string) ([]byte, string, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, "", fmt.Errorf("pack %s: %w", dir, err)
	}
	type entry struct {
		rel  string
		abs  string
		mode fs.FileMode
	}
	var entries []entry
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entries = append(entries, entry{filepath.ToSlash(rel), p, info.Mode()})
		return nil
	})
	if err != nil {
		return nil, "", fmt.Errorf("pack %s: walk: %w", dir, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })

	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, "", fmt.Errorf("pack: %w", err)
	}
	gz.ModTime = time.Time{}
	tw := tar.NewWriter(gz)
	epoch := time.Unix(0, 0).UTC()
	var total int64
	for _, e := range entries {
		hdr := &tar.Header{Name: e.rel, ModTime: epoch, Format: tar.FormatPAX}
		switch {
		case e.mode.IsDir():
			hdr.Typeflag = tar.TypeDir
			hdr.Name += "/"
			hdr.Mode = 0o755
		case e.mode&fs.ModeSymlink != 0:
			target, err := os.Readlink(e.abs)
			if err != nil {
				return nil, "", fmt.Errorf("pack: readlink %s: %w", e.rel, err)
			}
			target = filepath.ToSlash(target)
			if !symlinkInside(root, e.rel, target) {
				continue
			}
			hdr.Typeflag = tar.TypeSymlink
			hdr.Linkname = target
			hdr.Mode = 0o777
		case e.mode.IsRegular():
			hdr.Typeflag = tar.TypeReg
			hdr.Mode = int64(clampMode(int64(e.mode.Perm())))
			st, err := os.Stat(e.abs)
			if err != nil {
				return nil, "", fmt.Errorf("pack: stat %s: %w", e.rel, err)
			}
			hdr.Size = st.Size()
			total += hdr.Size
			if total > MaxPackageBytes {
				return nil, "", fmt.Errorf("pack: %w: content exceeds %d bytes", ErrLimit, MaxPackageBytes)
			}
		default:
			continue
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, "", fmt.Errorf("pack: header %s: %w", e.rel, err)
		}
		if hdr.Typeflag == tar.TypeReg {
			f, err := os.Open(e.abs)
			if err != nil {
				return nil, "", fmt.Errorf("pack: open %s: %w", e.rel, err)
			}
			_, err = io.CopyN(tw, f, hdr.Size)
			f.Close()
			if err != nil {
				return nil, "", fmt.Errorf("pack: copy %s: %w", e.rel, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, "", fmt.Errorf("pack: close tar: %w", err)
	}
	if err := gz.Close(); err != nil {
		return nil, "", fmt.Errorf("pack: close gzip: %w", err)
	}
	if buf.Len() > MaxPackageBytes {
		return nil, "", fmt.Errorf("pack: %w: archive is %d bytes (max %d)", ErrLimit, buf.Len(), MaxPackageBytes)
	}
	return buf.Bytes(), Digest(buf.Bytes()), nil
}

// Digest returns "sha256:<hex>" of data.
func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Unpack extracts a package produced by Pack into dest with the same
// containment rules as GitHub tarball extraction.
func Unpack(data []byte, dest string) error {
	if len(data) > MaxPackageBytes {
		return fmt.Errorf("unpack: %w: package is %d bytes", ErrLimit, len(data))
	}
	if _, err := Extract(bytes.NewReader(data), dest, ExtractOptions{Limits: DefaultLimits}); err != nil {
		return fmt.Errorf("unpack: %w", err)
	}
	return nil
}
