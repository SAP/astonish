package store

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"

	"github.com/google/uuid"
)

// FileStorageMetadataKey is server-owned metadata, never model state.
const FileStorageMetadataKey = "file_storage_v1"

type FileStorageAdapter string

const (
	SharedFilesV1 FileStorageAdapter = "shared_files_v1"
	// LegacyChatSandboxV1 is read-only: existing bindings are still accepted,
	// but new bindings are never created with it (unbound Chats now bind to
	// SharedFilesV1). Do not reintroduce its creation.
	LegacyChatSandboxV1 FileStorageAdapter = "legacy_chat_sandbox_v1"
	LegacyLocalChatV1   FileStorageAdapter = "legacy_local_chat_v1"
)

type FileResourceScope string

const (
	FileResourceUser FileResourceScope = "user"
	FileResourceTeam FileResourceScope = "team"
)

// FileStorageBinding identifies storage; it does not grant authorization.
// Generation and ResourceID are canonical UUIDs; owner/organization identifiers
// also support existing tenant slugs and the installation-local namespace.
type FileStorageBinding struct {
	Version           int                `json:"version"`
	Adapter           FileStorageAdapter `json:"adapter"`
	BackendID         string             `json:"backend_id"`
	StorageInstanceID string             `json:"storage_instance_id"`
	OrgID             string             `json:"org_id"`
	ResourceScope     FileResourceScope  `json:"resource_scope"`
	OwnerID           string             `json:"owner_id"`
	ResourceID        string             `json:"resource_id"`
	Generation        string             `json:"generation"`
}

func ValidFileStorageIdentity(s string) bool {
	if s == "" || len(s) > 128 || s == "." || s == ".." {
		return false
	}
	for _, r := range s {
		if r > unicode.MaxASCII || !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func CanonicalFileStorageUUID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id != uuid.Nil && id.String() == s
}

func (b FileStorageBinding) Validate() error {
	if b.Version != 1 {
		return errors.New("unsupported file storage binding version")
	}
	switch b.Adapter {
	case SharedFilesV1, LegacyChatSandboxV1, LegacyLocalChatV1:
	default:
		return errors.New("unsupported file storage adapter")
	}
	if b.ResourceScope != FileResourceUser && b.ResourceScope != FileResourceTeam {
		return errors.New("invalid file resource scope")
	}
	for _, s := range []string{b.BackendID, b.StorageInstanceID, b.OrgID, b.OwnerID} {
		if !ValidFileStorageIdentity(s) {
			return errors.New("invalid file storage identity")
		}
	}
	if !CanonicalFileStorageUUID(b.ResourceID) || !CanonicalFileStorageUUID(b.Generation) {
		return errors.New("invalid file storage resource or generation")
	}
	return nil
}

func (b FileStorageBinding) ValidateOwner(org string, scope FileResourceScope, owner, resource string) error {
	if err := b.Validate(); err != nil {
		return err
	}
	if b.OrgID != org || b.ResourceScope != scope || b.OwnerID != owner || b.ResourceID != resource {
		return errors.New("file storage owner mismatch")
	}
	return nil
}

func (b *FileStorageBinding) Clone() *FileStorageBinding {
	if b == nil {
		return nil
	}
	c := *b
	return &c
}

func DecodeFileStorageBinding(raw json.RawMessage) (*FileStorageBinding, error) {
	if len(raw) == 0 || len(raw) > 4096 {
		return nil, errors.New("invalid file storage binding size")
	}
	var b FileStorageBinding
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	if err := d.Decode(&b); err != nil {
		return nil, err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return nil, errors.New("trailing file storage binding")
	}
	if err := b.Validate(); err != nil {
		return nil, err
	}
	return &b, nil
}

// SessionFileBindingStore is trusted composition, not a public metadata API.
// BindSessionFiles atomically inserts when absent, returns an exact duplicate,
// and rejects a different existing binding without modifying it.
type SessionFileBindingStore interface {
	GetSessionFileBinding(context.Context, string) (*FileStorageBinding, error)
	BindSessionFiles(context.Context, string, FileStorageBinding) (*FileStorageBinding, error)
}
