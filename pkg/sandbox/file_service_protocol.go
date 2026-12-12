package sandbox

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

const FileServiceProtocol = "astonish-files-v1"

type FileServiceDomain string

const (
	FileServicePublic    FileServiceDomain = "public"
	FileServiceContent   FileServiceDomain = "content"
	FileServiceWorkspace FileServiceDomain = "workspace"
	FileServiceArchive   FileServiceDomain = "archive"
	FileServiceReceipts  FileServiceDomain = "receipts"
)

type FileServiceNamespace string

const (
	FileServiceSessions  FileServiceNamespace = "sessions"
	FileServiceIntake    FileServiceNamespace = "intake"
	FileServiceTemplates FileServiceNamespace = "templates"
)

// FileServiceGrant is internal authority, never accepted from a public API caller.
// RequestDigest binds every path, range, body length, publication and CAS field.
type FileServiceGrant struct {
	Protocol      string                   `json:"protocol"`
	Audience      string                   `json:"audience"`
	Binding       store.FileStorageBinding `json:"binding"`
	Namespace     FileServiceNamespace     `json:"namespace"`
	Domain        FileServiceDomain        `json:"domain"`
	Operation     string                   `json:"operation"`
	OperationID   string                   `json:"operation_id"`
	RequestDigest string                   `json:"request_digest"`
	ExpiresAt     int64                    `json:"expires_at"`
}
type FileServiceRequest struct {
	Capability string          `json:"capability"`
	Request    json.RawMessage `json:"request"`
}

var ErrFileServiceUncertain = errors.New("sandbox: file operation uncertain; reconcile exact receipt, do not replay")
var ErrFileServiceNotSubmitted = errors.New("sandbox: exact purge operation not submitted")
var ErrFileServiceDenied = errors.New("sandbox: file service denied")
var ErrFileServiceReplay = errors.New("sandbox: operation already submitted; reconcile receipt")

func FileServiceRequestDigest(request []byte) string {
	h := sha256.Sum256(request)
	return hex.EncodeToString(h[:])
}
func (g FileServiceGrant) validate(now time.Time) error {
	if g.Protocol != FileServiceProtocol || !store.ValidFileStorageIdentity(g.Audience) || g.Binding.Validate() != nil || g.Binding.Adapter != store.SharedFilesV1 || !store.CanonicalFileStorageUUID(g.OperationID) || len(g.RequestDigest) != 64 || g.ExpiresAt <= now.Unix() || g.ExpiresAt > now.Add(5*time.Minute).Unix() {
		return ErrFileServiceDenied
	}
	if _, err := hex.DecodeString(g.RequestDigest); err != nil {
		return ErrFileServiceDenied
	}
	switch g.Namespace {
	case FileServiceSessions, FileServiceIntake, FileServiceTemplates:
	default:
		return ErrFileServiceDenied
	}
	switch g.Domain {
	case FileServicePublic, FileServiceContent, FileServiceWorkspace, FileServiceArchive, FileServiceReceipts:
	default:
		return ErrFileServiceDenied
	}
	return nil
}
func SignFileServiceGrant(key []byte, g FileServiceGrant) (string, error) {
	return SignFileServiceGrantAt(key, g, time.Now())
}

// SignFileServiceGrantAt validates the grant window against an explicit clock.
// It exists for controlled test endpoints whose clock differs from the caller's
// (for example a listener outside a synctest bubble); production uses
// SignFileServiceGrant.
func SignFileServiceGrantAt(key []byte, g FileServiceGrant, now time.Time) (string, error) {
	if len(key) < 32 || g.validate(now) != nil {
		return "", ErrFileServiceDenied
	}
	b, err := json.Marshal(g)
	if err != nil {
		return "", err
	}
	m := hmac.New(sha256.New, key)
	m.Write(b)
	return base64.RawURLEncoding.EncodeToString(b) + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil)), nil
}
func verifyFileServiceGrant(key []byte, token string) (FileServiceGrant, error) {
	var g FileServiceGrant
	if len(token) > 8192 {
		return g, ErrFileServiceDenied
	}
	var a, b string
	for i, c := range token {
		if c == '.' {
			a, b = token[:i], token[i+1:]
			break
		}
	}
	raw, e := base64.RawURLEncoding.DecodeString(a)
	if e != nil {
		return g, ErrFileServiceDenied
	}
	sig, e := base64.RawURLEncoding.DecodeString(b)
	if e != nil {
		return g, ErrFileServiceDenied
	}
	m := hmac.New(sha256.New, key)
	m.Write(raw)
	if !hmac.Equal(sig, m.Sum(nil)) {
		return g, ErrFileServiceDenied
	}
	if json.Unmarshal(raw, &g) != nil || g.validate(time.Now()) != nil {
		return g, ErrFileServiceDenied
	}
	return g, nil
}

type fileServiceFrame byte

const (
	fileServiceData     fileServiceFrame = 1
	fileServiceReady    fileServiceFrame = 2
	fileServiceTerminal fileServiceFrame = 3
)
const fileServiceMaxFrame = 64 << 10

func writeFileServiceFrame(w io.Writer, kind fileServiceFrame, b []byte) error {
	if len(b) > fileServiceMaxFrame {
		return errors.New("file frame exceeds limit")
	}
	var h [5]byte
	h[0] = byte(kind)
	binary.BigEndian.PutUint32(h[1:], uint32(len(b)))
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	_, err := w.Write(b)
	return err
}
func readFileServiceFrame(r io.Reader) (fileServiceFrame, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > fileServiceMaxFrame {
		return 0, nil, errors.New("file frame exceeds limit")
	}
	b := make([]byte, n)
	_, err := io.ReadFull(r, b)
	return fileServiceFrame(h[0]), b, err
}

type FileServiceReceipt struct {
	OperationID   string `json:"operation_id"`
	RequestDigest string `json:"request_digest"`
	State         string `json:"state"`
}

const (
	FileServiceNotSubmitted = "not_submitted"
	FileServiceStarted      = "started"
	FileServiceApproved     = "approved"
	FileServiceDurable      = "durable"
	FileServiceFailed       = "failed"
	FileServiceUncertain    = "uncertain"
)

// purgeOperationID survives caller/service restart and separates storage generations.
func purgeOperationID(g FileServiceGrant, digest string) string {
	raw, _ := json.Marshal(struct {
		Version   string
		Binding   store.FileStorageBinding
		Namespace FileServiceNamespace
		Digest    string
	}{"purge-v1", g.Binding, g.Namespace, digest})
	return uuid.NewSHA1(uuid.NameSpaceOID, raw).String()
}

func canonicalPurgeRequest(raw []byte) bool {
	var q map[string]any
	if json.Unmarshal(raw, &q) != nil || len(q) != 2 || q["op"] != "purge" {
		return false
	}
	binding, ok := q["binding"].(string)
	if !ok || len(binding) != 64 {
		return false
	}
	if _, err := hex.DecodeString(binding); err != nil {
		return false
	}
	canonical, _ := json.Marshal(q)
	return string(canonical) == string(raw)
}

func validPurgeProbe(g FileServiceGrant, raw []byte) bool {
	var q struct {
		Op              string          `json:"op"`
		OriginalDigest  string          `json:"original_digest"`
		OriginalRequest json.RawMessage `json:"original_request"`
	}
	if json.Unmarshal(raw, &q) != nil || q.Op != "receipt" || g.Domain != FileServiceReceipts || g.Operation != "receipt" || g.Namespace != FileServiceSessions || !canonicalPurgeRequest(q.OriginalRequest) {
		return false
	}
	return q.OriginalDigest == FileServiceRequestDigest(q.OriginalRequest) && g.OperationID == purgeOperationID(g, q.OriginalDigest)
}
