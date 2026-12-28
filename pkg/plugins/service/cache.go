package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/plugins/pkgarchive"
	"github.com/SAP/astonish/pkg/store"
)

const readyMarker = ".ready"

var digestRe = regexp.MustCompile(`^sha256:([0-9a-f]{64})$`)

// PackageCache is a local content-addressed cache of unpacked plugin
// packages: <Dir>/<hex>/ holds the plugin root, with a .ready marker.
type PackageCache struct {
	Dir string

	sf singleflight.Group
}

// DefaultCache returns the cache under <config dir>/plugins/packages.
func DefaultCache() (*PackageCache, error) {
	dir, err := config.GetConfigDir()
	if err != nil {
		return nil, err
	}
	return &PackageCache{Dir: filepath.Join(dir, "plugins", "packages")}, nil
}

// DigestHex returns the hex part of a "sha256:<hex>" digest.
func DigestHex(digest string) (string, error) {
	m := digestRe.FindStringSubmatch(digest)
	if m == nil {
		return "", fmt.Errorf("invalid package digest %q", digest)
	}
	return m[1], nil
}

// Path returns the cache directory for digest (it may not exist yet).
func (c *PackageCache) Path(digest string) (string, error) {
	h, err := DigestHex(digest)
	if err != nil {
		return "", err
	}
	return filepath.Join(c.Dir, h), nil
}

// Ensure makes sure the package with digest is unpacked locally and returns
// its directory. Concurrent calls for the same digest share one run.
func (c *PackageCache) Ensure(ctx context.Context, cat store.PluginCatalogStore, digest string) (string, error) {
	dir, err := c.Path(digest)
	if err != nil {
		return "", err
	}
	if touchReady(dir) {
		return dir, nil
	}
	v, err, _ := c.sf.Do(digest, func() (any, error) {
		if touchReady(dir) {
			return dir, nil
		}
		if cat == nil {
			return "", errors.New("plugin cache: no catalog store")
		}
		data, err := cat.GetPackage(ctx, digest)
		if err != nil {
			return "", fmt.Errorf("plugin cache: %w", err)
		}
		if got := pkgarchive.Digest(data); got != digest {
			return "", fmt.Errorf("plugin cache: digest mismatch: stored package hashes to %s, want %s", got, digest)
		}
		if err := os.MkdirAll(c.Dir, 0o755); err != nil {
			return "", fmt.Errorf("plugin cache: %w", err)
		}
		tmp, err := os.MkdirTemp(c.Dir, ".tmp-*")
		if err != nil {
			return "", fmt.Errorf("plugin cache: %w", err)
		}
		defer os.RemoveAll(tmp)
		if err := pkgarchive.Unpack(data, tmp); err != nil {
			return "", fmt.Errorf("plugin cache: %w", err)
		}
		if err := os.WriteFile(filepath.Join(tmp, readyMarker), []byte(digest+"\n"), 0o644); err != nil {
			return "", fmt.Errorf("plugin cache: %w", err)
		}
		// A stale, unready directory may be left from an interrupted run.
		_ = os.RemoveAll(dir)
		if err := os.Rename(tmp, dir); err != nil {
			if touchReady(dir) { // another process won the race
				return dir, nil
			}
			return "", fmt.Errorf("plugin cache: %w", err)
		}
		return dir, nil
	})
	if err != nil {
		return "", err
	}
	return v.(string), nil
}

func touchReady(dir string) bool {
	p := filepath.Join(dir, readyMarker)
	if _, err := os.Stat(p); err != nil {
		return false
	}
	now := time.Now()
	_ = os.Chtimes(p, now, now)
	return true
}

// Sweep removes cache entries whose .ready marker was not touched within
// maxAge, plus leftover temp dirs. It returns the number removed.
func (c *PackageCache) Sweep(maxAge time.Duration) (int, error) {
	ents, err := os.ReadDir(c.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	cutoff := time.Now().Add(-maxAge)
	n := 0
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(c.Dir, e.Name())
		var mt time.Time
		if st, err := os.Stat(filepath.Join(dir, readyMarker)); err == nil {
			mt = st.ModTime()
		} else if st, err := os.Stat(dir); err == nil {
			mt = st.ModTime()
		}
		if strings.HasPrefix(e.Name(), ".tmp-") || mt.Before(cutoff) {
			if err := os.RemoveAll(dir); err == nil {
				n++
			}
		}
	}
	return n, nil
}
