//go:build linux

package sandbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

// A long-lived resource accumulates one lock and one receipt per operation.
// Pruning keeps it under the control entry budget without touching anything
// that is live, unsettled, recent, or part of a purge.
func TestFileServiceControlPruneRetainsUnsettledState(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, receipt *FileServiceReceipt, age time.Duration) {
		t.Helper()
		path := filepath.Join(dir, name)
		var raw []byte
		if receipt != nil {
			raw, _ = json.Marshal(receipt)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	old, recent := time.Hour, time.Minute
	ids := map[string]string{}
	for _, k := range []string{"oldDurable", "oldFailed", "oldStarted", "oldUncertain", "recentDurable", "purge", "idleLock", "heldLock"} {
		ids[k] = uuid.NewString()
	}
	write(ids["oldDurable"], &FileServiceReceipt{OperationID: ids["oldDurable"], State: FileServiceDurable}, old)
	write(ids["oldFailed"], &FileServiceReceipt{OperationID: ids["oldFailed"], State: FileServiceFailed}, old)
	write(ids["oldStarted"], &FileServiceReceipt{OperationID: ids["oldStarted"], State: FileServiceStarted}, old)
	write(ids["oldUncertain"], &FileServiceReceipt{OperationID: ids["oldUncertain"], State: FileServiceUncertain}, old)
	write(ids["recentDurable"], &FileServiceReceipt{OperationID: ids["recentDurable"], State: FileServiceDurable}, recent)
	write(ids["purge"], &FileServiceReceipt{OperationID: ids["purge"], State: FileServiceDurable}, old)
	write("claim-"+ids["purge"], nil, old)
	write("lock-"+ids["purge"], nil, old)
	write("lock-"+ids["idleLock"], nil, old)
	write("lock-"+ids["heldLock"], nil, old)
	write("resource-lock", nil, old)
	write("deleted", nil, old)
	held, err := os.OpenFile(filepath.Join(dir, "lock-"+ids["heldLock"]), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := unix.Flock(int(held.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	control, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	if err := pruneFileServiceControl(control, time.Now()); err != nil {
		t.Fatal(err)
	}
	exists := func(name string) bool { _, err := os.Lstat(filepath.Join(dir, name)); return err == nil }
	for _, gone := range []string{ids["oldDurable"], ids["oldFailed"], "lock-" + ids["idleLock"]} {
		if exists(gone) {
			t.Fatalf("idle settled entry %s retained", gone)
		}
	}
	for _, kept := range []string{ids["oldStarted"], ids["oldUncertain"], ids["recentDurable"], ids["purge"], "claim-" + ids["purge"], "lock-" + ids["purge"], "lock-" + ids["heldLock"], "resource-lock", "deleted"} {
		if !exists(kept) {
			t.Fatalf("unsettled, live or protected entry %s pruned", kept)
		}
	}
}
