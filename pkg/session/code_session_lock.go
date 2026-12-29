package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/gofrs/flock"
)

// ErrCodeSessionLocked reports that another Astonish process (the terminal
// `astonish code` or Astonish Desktop) currently holds the session.
var ErrCodeSessionLocked = errors.New("session is open in another Astonish window")

var codeSessionLockID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// CodeSessionLock is an advisory, process-exclusive lock on one Code session.
// flock(2) locks belong to the open file description, so a second lock on the
// same session fails even inside the same process.
type CodeSessionLock struct {
	f *flock.Flock
}

// Close releases the lock. It is safe to call on a nil lock and more than once.
func (l *CodeSessionLock) Close() error {
	if l == nil || l.f == nil {
		return nil
	}
	err := l.f.Unlock()
	if cerr := l.f.Close(); err == nil {
		err = cerr
	}
	return err
}

// CloseAndRemove deletes the lock file while still holding it, then releases
// it. Use only when the session itself was deleted, so no lock file is left
// behind for a session that no longer exists.
func (l *CodeSessionLock) CloseAndRemove() error {
	if l == nil || l.f == nil {
		return nil
	}
	rmErr := os.Remove(l.f.Path())
	if os.IsNotExist(rmErr) {
		rmErr = nil
	}
	if err := l.Close(); err != nil {
		return err
	}
	return rmErr
}

func codeSessionLockPath(baseDir, id string) (string, error) {
	if !codeSessionLockID.MatchString(id) {
		return "", fmt.Errorf("invalid session id %q", id)
	}
	dir := filepath.Join(baseDir, ".locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create session lock dir: %w", err)
	}
	_ = os.Chmod(dir, 0o700)
	return filepath.Join(dir, id+".lock"), nil
}

// LockCodeSession takes the exclusive lock for session id under baseDir
// (<baseDir>/.locks/<id>.lock). It returns ErrCodeSessionLocked when another
// holder has it.
func LockCodeSession(baseDir, id string) (*CodeSessionLock, error) {
	path, err := codeSessionLockPath(baseDir, id)
	if err != nil {
		return nil, err
	}
	f := flock.New(path, flock.SetPermissions(0o600))
	ok, err := f.TryLock()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock session %s: %w", id, err)
	}
	if !ok {
		_ = f.Close()
		return nil, ErrCodeSessionLocked
	}
	return &CodeSessionLock{f: f}, nil
}

// CodeSessionLocked reports whether another holder currently has the lock for
// session id. It never keeps the lock.
func CodeSessionLocked(baseDir, id string) bool {
	if !codeSessionLockID.MatchString(id) {
		return false
	}
	// No lock file means nobody ever locked it; don't create one just to look.
	if _, err := os.Stat(filepath.Join(baseDir, ".locks", id+".lock")); err != nil {
		return false
	}
	l, err := LockCodeSession(baseDir, id)
	if err != nil {
		return errors.Is(err, ErrCodeSessionLocked)
	}
	_ = l.Close()
	return false
}
