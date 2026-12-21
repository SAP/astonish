package docker

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
)

// captureUpperToHostExcluding streams `tar -cf -` of the overlay upper out of the
// container and extracts it on the host LayersDir (APFS/ext4), hashing the
// tar stream in one pass.
//
// Doing this on the host avoids writing hundreds of thousands of files
// through Colima virtiofs from inside the VM, which is what stalled and
// then killed in-container capture.
func (db *DockerBackend) captureUpperToHostExcluding(ctx context.Context, cname string, copied *atomic.Int64, exclude []string) (*sandbox.TemplateArtifact, error) {
	return db.captureUpper(ctx, cname, copied, exclude)
}

// captureTarArgs builds the in-container tar argv for capturing the
// overlay upper, skipping the given root-relative paths.
func captureTarArgs(cname string, exclude []string) []string {
	args := []string{"exec", cname, "tar", "--numeric-owner", "-C", mountUpper}
	for _, e := range exclude {
		args = append(args, "--exclude=./"+e)
	}
	return append(args, "-cf", "-", ".")
}

func (db *DockerBackend) captureUpper(ctx context.Context, cname string, copied *atomic.Int64, exclude []string) (*sandbox.TemplateArtifact, error) {
	builderID := fmt.Sprintf("%d", time.Now().UnixNano())
	staging := filepath.Join(db.cfg.LayersDir, "__staging-"+builderID)
	rootfs := filepath.Join(staging, "rootfs")
	if err := os.MkdirAll(rootfs, 0o755); err != nil {
		return nil, fmt.Errorf("sandbox/docker: mkdir capture staging: %w", err)
	}
	keepStaging := false
	defer func() {
		if !keepStaging {
			_ = os.RemoveAll(staging)
		}
	}()

	cmd := exec.CommandContext(ctx, db.cfg.ContainerRuntimePath, captureTarArgs(cname, exclude)...) // #nosec G204 -- fixed runtime binary, validated excludes
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("sandbox/docker: start capture tar: %w", err)
	}

	h := sha256.New()
	reader := io.TeeReader(&countingReader{r: stdout, n: copied}, h)
	if err := extractOverlayTar(reader, rootfs); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("sandbox/docker: extract overlay tar: %w", err)
	}
	if err := cmd.Wait(); err != nil {
		return nil, captureLayerError(fmt.Errorf("%w\nstderr: %s", err, strings.TrimSpace(stderr.String())))
	}

	sha := hex.EncodeToString(h.Sum(nil))
	if len(sha) != 64 {
		return nil, fmt.Errorf("sandbox/docker: capture sha %q is not 64 hex chars", sha)
	}
	dest := db.layerDir(sha)
	if st, err := os.Stat(dest); err == nil && st.IsDir() {
		return &sandbox.TemplateArtifact{
			LayerID:    sha,
			SizeBytes:  dirSize(db.layerRootfs(sha)),
			CephFSPath: dest,
			CreatedAt:  time.Now().UTC(),
		}, nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return nil, err
	}
	if err := os.Rename(staging, dest); err != nil {
		return nil, fmt.Errorf("sandbox/docker: install captured layer: %w", err)
	}
	keepStaging = true
	return &sandbox.TemplateArtifact{
		LayerID:    sha,
		SizeBytes:  dirSize(db.layerRootfs(sha)),
		CephFSPath: dest,
		CreatedAt:  time.Now().UTC(),
	}, nil
}

type countingReader struct {
	r io.Reader
	n *atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 && c.n != nil {
		c.n.Add(int64(n))
	}
	return n, err
}

func extractOverlayTar(r io.Reader, dest string) error {
	tr := tar.NewReader(r)
	dest = filepath.Clean(dest)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		target, err := tarSafePath(dest, hdr.Name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			mode := tarDirMode(hdr)
			if err := os.MkdirAll(target, mode); err != nil {
				return err
			}
			// MkdirAll keeps an existing dir's mode; apply the entry's mode
			// (still owner-writable) so the later entry for it is honored.
			if err := os.Chmod(target, mode); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if skipCaseCollidingTarName(target) {
				_, _ = io.CopyN(io.Discard, tr, hdr.Size)
				continue
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, tarFileMode(hdr))
			if err != nil {
				return err
			}
			_, copyErr := io.CopyN(f, tr, hdr.Size)
			closeErr := f.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if skipCaseCollidingTarName(target) {
				continue
			}
			_ = os.Remove(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		case tar.TypeLink:
			linkTarget, err := tarSafePath(dest, hdr.Linkname)
			if err != nil {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Link(linkTarget, target); err != nil {
				// Fall back to a copy if the hard-link target is missing
				// or the host FS rejects links.
				if copyErr := copyFile(linkTarget, target); copyErr != nil {
					continue
				}
			}
		case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
			// Overlay whiteouts and device nodes cannot be created on a
			// macOS bind mount; skipping them is preferable to failing
			// the whole base-layer capture.
			continue
		default:
			continue
		}
	}
}

// skipCaseCollidingTarName drops libwww-perl GET/HEAD/POST from bin
// directories (and any other entry whose basename already exists with
// different case). Host extract onto macOS APFS is case-insensitive, so
// /usr/bin/HEAD overwrites coreutils head and later overlay mounts hide
// /usr/bin/head. The unconditional drop is limited to bin directories:
// elsewhere these are ordinary files (notably .git/HEAD, without which a
// captured git checkout is no longer a repository).
func skipCaseCollidingTarName(target string) bool {
	base := filepath.Base(target)
	switch base {
	case "HEAD", "GET", "POST":
		if parent := filepath.Base(filepath.Dir(target)); parent == "bin" || parent == "sbin" {
			return true
		}
	}
	dir := filepath.Dir(target)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Name() != base && strings.EqualFold(e.Name(), base) {
			return true
		}
	}
	return false
}

func tarFileMode(hdr *tar.Header) os.FileMode {
	mode := os.FileMode(hdr.Mode) & 0o777
	if mode == 0 {
		return 0o644
	}
	return mode
}

// tarDirMode is a directory entry's mode, always owner rwx. Read-only
// directories (the Go module cache is 0555) would otherwise make the host
// extract fail writing their children, and the host user could not remove
// the staging dir or the layer later. Container root ignores the owner bits.
func tarDirMode(hdr *tar.Header) os.FileMode {
	mode := os.FileMode(hdr.Mode) & 0o777
	if mode == 0 {
		mode = 0o755
	}
	return mode | 0o700
}

func tarSafePath(root, name string) (string, error) {
	clean := filepath.Clean("/" + strings.ReplaceAll(name, `\`, "/"))
	rel := strings.TrimPrefix(clean, "/")
	full := filepath.Join(root, rel)
	rootClean := filepath.Clean(root)
	if full != rootClean && !strings.HasPrefix(full, rootClean+string(os.PathSeparator)) {
		return "", fmt.Errorf("tar path escapes destination: %q", name)
	}
	return full, nil
}

func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}
