package k8s

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

var _ sandbox.BotHomeFilesBackend = (*K8sBackend)(nil)

func (b *K8sBackend) homeFileJSON(ctx context.Context, h *sandbox.BotHomeBinding, q map[string]any, out any) (err error) {
	return b.botStorage.JSON(ctx, h, sandbox.FileServicePublic, q, nil, out, nil)
}
func (b *K8sBackend) ListBotHomeFiles(ctx context.Context, h *sandbox.BotHomeBinding, path, after string, n int) (*store.BotFilePage, error) {
	if n == 0 {
		n = store.BotFilePageDefault
	}
	if n < 1 || n > store.BotFilePageMax {
		return nil, store.ErrBotInvalid
	}
	var result store.BotFilePage
	if err := b.homeFileJSON(ctx, h, map[string]any{"op": "list", "path": path, "after": after, "limit": n}, &result); err != nil {
		return nil, err
	}
	return &result, nil
}
func (b *K8sBackend) StatBotHomeFile(ctx context.Context, h *sandbox.BotHomeBinding, path string) (*store.BotFileEntry, error) {
	var result store.BotFileEntry
	if err := b.homeFileJSON(ctx, h, map[string]any{"op": "stat", "path": path}, &result); err != nil {
		return nil, err
	}
	return &result, nil
}
func (b *K8sBackend) openHomeFile(ctx context.Context, h *sandbox.BotHomeBinding, q map[string]any, r store.BotFileRange) (*store.BotFileStream, error) {
	return b.botStorage.Open(ctx, h, q, r)
}
func (b *K8sBackend) OpenBotHomeFile(ctx context.Context, h *sandbox.BotHomeBinding, path string, r store.BotFileRange) (*store.BotFileStream, error) {
	return b.openHomeFile(ctx, h, map[string]any{"path": path}, r)
}

func (b *K8sBackend) mutateHomeFile(ctx context.Context, h *sandbox.BotHomeBinding, q map[string]any, body io.Reader, size int64, barrier func(func() error) error, readback ...*[]byte) (entry *store.BotFileEntry, err error) {
	return b.botStorage.Mutate(ctx, h, q, body, size, barrier, readback...)
}
func (b *K8sBackend) WriteBotHomeFile(ctx context.Context, h *sandbox.BotHomeBinding, w store.BotFileWrite) (*store.BotFileEntry, error) {
	if w.SizeBytes < 0 || w.Body == nil || w.CreateOnly == (w.ExpectedSHA256 != "") {
		return nil, store.ErrBotInvalid
	}
	return b.mutateHomeFile(ctx, h, map[string]any{"op": "write", "path": w.Path, "size": w.SizeBytes, "create_only": w.CreateOnly, "expected": w.ExpectedSHA256}, w.Body, w.SizeBytes, w.BeforeCommit)
}

// validContentKey binds semantic metadata to the server-selected immutable name.
func validContentKey(ref store.BotContentRef) bool {
	prefix := fmt.Sprintf("content-v1/%s-%d-", ref.Kind, ref.Revision)
	id := strings.TrimPrefix(ref.Key, prefix)
	parsed, err := uuid.Parse(id)
	return strings.HasPrefix(ref.Key, prefix) && err == nil && strings.ReplaceAll(parsed.String(), "-", "") == id
}
func fileContentScope(h *sandbox.BotHomeBinding) (store.BotContentScope, error) {
	if h == nil {
		return store.BotContentScope{}, store.ErrBotInvalid
	}
	id, err := uuid.Parse(h.Scope.BotID)
	if err != nil {
		return store.BotContentScope{}, store.ErrBotInvalid
	}
	s := store.BotContentScope{OrgID: h.Scope.OrgID, TeamID: h.Scope.TeamID, OwnerID: h.Scope.UserID, BotID: id}
	return s, s.Validate()
}
func contentRef(h *sandbox.BotHomeBinding, k store.BotContentKind, revision int64, e *store.BotFileEntry) (*store.BotContentRef, error) {
	scope, err := fileContentScope(h)
	if err != nil {
		return nil, err
	}
	r := &store.BotContentRef{Format: store.BotContentFormatVersion, Scope: scope, Kind: k, Key: e.Path, SHA256: e.SHA256, SizeBytes: e.SizeBytes, Revision: revision}
	return r, r.Validate()
}
func (b *K8sBackend) PutBotContent(ctx context.Context, h *sandbox.BotHomeBinding, k store.BotContentKind, size int64, body io.Reader, revision int64, barrier func(func() error) error) (*store.BotContentRef, error) {
	if size < 0 || body == nil {
		return nil, store.ErrBotInvalid
	}
	if _, err := contentRef(h, k, revision, &store.BotFileEntry{Path: "content-v1/check", SHA256: strings.Repeat("0", 64)}); err != nil {
		return nil, err
	}
	entry, err := b.mutateHomeFile(ctx, h, map[string]any{"op": "put", "size": size, "kind": k, "revision": revision}, body, size, barrier)
	if err != nil {
		return nil, err
	}
	return contentRef(h, k, revision, entry)
}

var _ sandbox.BotHomeContentReadbackBackend = (*K8sBackend)(nil)

func (b *K8sBackend) PutBotContentReadback(ctx context.Context, h *sandbox.BotHomeBinding, k store.BotContentKind, size int64, body io.Reader, revision int64, barrier func(func() error) error) (*store.BotContentRef, []byte, error) {
	if size < 0 || size > sandbox.BotHomeContentReadbackLimit || body == nil {
		return nil, nil, store.ErrBotInvalid
	}
	if _, err := contentRef(h, k, revision, &store.BotFileEntry{Path: "content-v1/check", SHA256: strings.Repeat("0", 64)}); err != nil {
		return nil, nil, err
	}
	var raw []byte
	entry, err := b.mutateHomeFile(ctx, h, map[string]any{"op": "put", "size": size, "kind": k, "revision": revision, "readback": true}, body, size, barrier, &raw)
	if err != nil {
		return nil, nil, err
	}
	ref, err := contentRef(h, k, revision, entry)
	if err != nil {
		return nil, nil, err
	}
	return ref, raw, nil
}

func (b *K8sBackend) OpenBotContent(ctx context.Context, h *sandbox.BotHomeBinding, ref store.BotContentRef, r store.BotFileRange) (*store.BotFileStream, error) {
	scope, err := fileContentScope(h)
	if err != nil {
		return nil, err
	}
	if ref.Validate() != nil || ref.Scope != scope || !validContentKey(ref) {
		return nil, store.ErrBotForbidden
	}
	return b.openHomeFile(ctx, h, map[string]any{"path": ref.Key, "private": true, "sha256": ref.SHA256, "size": ref.SizeBytes}, r)
}
func (b *K8sBackend) PublishBotArtifactSnapshot(ctx context.Context, h *sandbox.BotHomeBinding, path, name string, barrier func(func() error) error) (*store.BotContentRef, error) {
	if _, err := fileContentScope(h); err != nil {
		return nil, err
	}
	entry, err := b.mutateHomeFile(ctx, h, map[string]any{"op": "snapshot", "path": path}, nil, 0, barrier)
	if err != nil {
		return nil, err
	}
	return contentRef(h, store.BotContentArtifact, 1, entry)
}

var _ sandbox.BotHomeContentGCBackend = (*K8sBackend)(nil)

// CollectBotHomeContentOrphans reclaims old, unreachable immutable objects in
// the private content namespace of an already authorized retained Home. It is a
// storage-maintenance capability, not a general delete: the caller supplies the
// verified reference closure and cutoff, and the compiled helper validates the
// whole namespace before removing anything under the barrier.
func (b *K8sBackend) CollectBotHomeContentOrphans(ctx context.Context, h *sandbox.BotHomeBinding, referenced map[string]struct{}, cutoff time.Time, barrier func(func() error) error) (*sandbox.BotHomeContentGCReport, error) {
	keys, err := sandbox.BotHomeContentGCReferenceKeys(referenced)
	if err != nil {
		return nil, err
	}
	var report sandbox.BotHomeContentGCReport
	err = b.botStorage.JSON(ctx, h, sandbox.FileServiceContent, map[string]any{"op": "gc_content", "private": true, "referenced": keys, "cutoff": cutoff.UTC().Format(time.RFC3339Nano)}, nil, &report, barrier)
	return &report, err
}
