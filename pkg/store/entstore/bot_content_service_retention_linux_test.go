//go:build linux

package entstore

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestBotServiceStagingRetentionIsolation(t *testing.T) {
	root := t.TempDir()
	key := bytes.Repeat([]byte("k"), 32)
	service, err := sandbox.NewFileService(sandbox.FileServiceConfig{Root: root, StorageInstanceID: "test", Audience: "files", SigningKey: key})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	server := httptest.NewServer(service)
	defer server.Close()
	scope := store.BotContentScope{OwnerID: uuid.NewString(), BotID: uuid.New()}
	makeContent := func(scope store.BotContentScope) *botServiceContent {
		d, e := newBotServiceContent(context.Background(), scope, &sandbox.FileServiceClient{URL: server.URL}, "test", "files", func(g sandbox.FileServiceGrant) (string, error) { return sandbox.SignFileServiceGrant(key, g) })
		if e != nil {
			t.Fatal(e)
		}
		return d
	}
	d := makeContent(scope)
	put := func(d *botServiceContent) store.BotContentRef {
		ref, e := d.Put(context.Background(), store.BotContentDocument, 1, 3, strings.NewReader("abc"), func(commit func() error) error { return commit() })
		if e != nil {
			t.Fatal(e)
		}
		return *ref
	}
	reachable, orphan, uncertain := put(d), put(d), put(d)
	siblingScope := scope
	siblingScope.BotID = uuid.New()
	sibling := makeContent(siblingScope)
	siblingRef := put(sibling)
	path := func(ref store.BotContentRef) string {
		gen, key, _ := serviceContentKey(ref)
		return filepath.Join(root, "v1/orgs/local/users", scope.OwnerID, "sessions", ref.Scope.BotID.String(), gen, "private", key)
	}
	old := time.Now().Add(-72 * time.Hour)
	for _, ref := range []store.BotContentRef{reachable, orphan, uncertain, siblingRef} {
		if e := os.Chtimes(path(ref), old, old); e != nil {
			t.Fatal(e)
		}
	}
	gen, _, _ := serviceContentKey(uncertain)
	receipt := sandbox.FileServiceReceipt{OperationID: uuid.NewString(), State: sandbox.FileServiceUncertain, RequestDigest: strings.Repeat("a", 64)}
	raw, _ := json.Marshal(receipt)
	control := filepath.Join(root, "v1/orgs/local/users", scope.OwnerID, "sessions", scope.BotID.String(), gen, "control")
	if e := os.WriteFile(filepath.Join(control, receipt.OperationID), raw, 0600); e != nil {
		t.Fatal(e)
	}
	report, e := d.inspectStagingGC(context.Background(), map[string]struct{}{reachable.Key: {}}, time.Now().Add(-24*time.Hour))
	if e != nil {
		t.Fatal(e)
	}
	if report.Removed != 1 || report.Referenced != 1 || report.InFlight != 1 {
		t.Fatalf("%+v", report)
	}
	if _, e := os.Stat(path(orphan)); !os.IsNotExist(e) {
		t.Fatal("orphan retained", e)
	}
	for _, ref := range []store.BotContentRef{reachable, uncertain, siblingRef} {
		if _, e := os.Stat(path(ref)); e != nil {
			t.Fatal(e)
		}
	}
	if e := d.purgeNamespace(context.Background()); e != nil {
		t.Fatal(e)
	}
	if e := d.purgeNamespace(context.Background()); e != nil {
		t.Fatal("retry", e)
	}
	for _, ref := range []store.BotContentRef{reachable, uncertain} {
		if _, e := os.Stat(path(ref)); !os.IsNotExist(e) {
			t.Fatal("own bytes remain", e)
		}
	}
	if _, e := os.Stat(path(siblingRef)); e != nil {
		t.Fatal("sibling removed", e)
	}
}
