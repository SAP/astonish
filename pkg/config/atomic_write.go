package config

import (
	"os"
	"path/filepath"
)

// WriteFileAtomic writes data to path so readers only ever see the old or
// the new contents: it writes a temporary file in the same folder, syncs it,
// sets perm and renames it over path. The temporary file is removed on error.
//
// Like os.WriteFile it writes through symbolic links (a config.yaml linked
// from a dotfiles repository stays a link, and the target is replaced), and a
// link whose target folder does not exist is an error.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) (err error) {
	path, err = writeTarget(path)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Chmod(perm); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// writeTarget follows symbolic links at path (up to 40, like the kernel) and
// returns the file that should be replaced.
func writeTarget(path string) (string, error) {
	for i := 0; i < 40; i++ {
		fi, err := os.Lstat(path)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			return path, nil
		}
		dest, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(dest) {
			dest = filepath.Join(filepath.Dir(path), dest)
		}
		path = dest
	}
	return "", &os.PathError{Op: "write", Path: path, Err: os.ErrInvalid}
}
