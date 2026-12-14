package sandbox

import (
	"encoding/json"
	"testing"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestSessionWorkspaceBinding(t *testing.T) {
	b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "installation-test", OrgID: "local-test", ResourceScope: store.FileResourceUser, OwnerID: "user-test", ResourceID: uuid.NewString(), Generation: uuid.NewString()}
	if err := b.ValidateOwner(b.OrgID, b.ResourceScope, b.OwnerID, b.ResourceID); err != nil {
		t.Fatal(err)
	}
	if b.ValidateOwner(b.OrgID, b.ResourceScope, "other", b.ResourceID) == nil {
		t.Fatal("foreign owner accepted")
	}
	for _, bad := range []string{"", "..", "a/b", "a\\b", "user:other", "a\x00b", "ü"} {
		c := b
		c.OwnerID = bad
		if c.Validate() == nil {
			t.Errorf("accepted owner %q", bad)
		}
	}
	for _, adapter := range []store.FileStorageAdapter{store.SharedFilesV1, store.LegacyChatSandboxV1, store.LegacyLocalChatV1} {
		c := b
		c.Adapter = adapter
		raw, _ := json.Marshal(c)
		decoded, err := store.DecodeFileStorageBinding(raw)
		if err != nil || *decoded != c {
			t.Fatalf("adapter roundtrip %s: %v", adapter, err)
		}
	}
	raw, _ := json.Marshal(b)
	for _, bad := range [][]byte{append(append([]byte{}, raw...), []byte(` {}`)...), append(append([]byte{}, raw...), []byte(` garbage`)...), []byte(`null`), []byte(`{"version":1,"extra":true}`)} {
		if _, err := store.DecodeFileStorageBinding(bad); err == nil {
			t.Fatalf("accepted malformed binding %s", bad)
		}
	}
	w := SessionWorkspace{Binding: b, MountPath: "/workspace"}
	if err := w.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mount := range []string{"/", "/workspace/../private", "workspace", "/workspace\x00"} {
		w.MountPath = mount
		if w.Validate() == nil {
			t.Errorf("accepted mount %q", mount)
		}
	}
	if (SessionSpec{}).Workspace != nil {
		t.Fatal("legacy default changed")
	}
	meta := store.SessionMeta{FileStorage: &b}
	public, _ := json.Marshal(meta)
	var fields map[string]any
	_ = json.Unmarshal(public, &fields)
	if _, ok := fields[store.FileStorageMetadataKey]; ok {
		t.Fatal("private binding exposed")
	}
	clone := b.Clone()
	clone.OwnerID = "other"
	if b.OwnerID == clone.OwnerID {
		t.Fatal("binding clone aliases original")
	}
}
