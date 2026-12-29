package session

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCodeSessionLockLockLockedUnlock(t *testing.T) {
	dir := t.TempDir()
	if CodeSessionLocked(dir, "s1") {
		t.Fatal("fresh session reported locked")
	}
	l, err := LockCodeSession(dir, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if !CodeSessionLocked(dir, "s1") {
		t.Fatal("held session not reported locked")
	}
	if CodeSessionLocked(dir, "s2") {
		t.Fatal("other session reported locked")
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if CodeSessionLocked(dir, "s1") {
		t.Fatal("released session still locked")
	}
	l2, err := LockCodeSession(dir, "s1")
	if err != nil {
		t.Fatalf("relock after release: %v", err)
	}
	_ = l2.Close()
}

func TestCodeSessionLockSecondLockInSameProcessFails(t *testing.T) {
	dir := t.TempDir()
	l, err := LockCodeSession(dir, "abc_DEF-1")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := LockCodeSession(dir, "abc_DEF-1"); !errors.Is(err, ErrCodeSessionLocked) {
		t.Fatalf("second lock err = %v, want ErrCodeSessionLocked", err)
	}
	if ErrCodeSessionLocked.Error() != "session is open in another Astonish window" {
		t.Fatalf("message = %q", ErrCodeSessionLocked.Error())
	}
}

func TestCodeSessionLockInvalidID(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"", "../x", "a/b", "a.b", "a b", string(make([]byte, 129))} {
		if _, err := LockCodeSession(dir, id); err == nil || errors.Is(err, ErrCodeSessionLocked) {
			t.Fatalf("id %q: err = %v, want invalid id", id, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "x.lock")); err == nil {
		t.Fatal("lock created outside .locks")
	}
}

func TestCodeSessionLockFileModes(t *testing.T) {
	dir := t.TempDir()
	l, err := LockCodeSession(dir, "s1")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	st, err := os.Stat(filepath.Join(dir, ".locks"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("lock dir mode %o, want 700", st.Mode().Perm())
	}
	st, err = os.Stat(filepath.Join(dir, ".locks", "s1.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("lock file mode %o, want 600", st.Mode().Perm())
	}
}

func TestCodeSessionLockCloseAndRemove(t *testing.T) {
	dir := t.TempDir()
	l, err := LockCodeSession(dir, "gone")
	if err != nil {
		t.Fatal(err)
	}
	if err := l.CloseAndRemove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".locks", "gone.lock")); !os.IsNotExist(err) {
		t.Fatalf("lock file still present: %v", err)
	}
	if CodeSessionLocked(dir, "gone") {
		t.Fatal("removed lock reported locked")
	}
}
