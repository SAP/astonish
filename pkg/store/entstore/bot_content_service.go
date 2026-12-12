package entstore

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// A private staging object owns a typed intake/template/session resource and an
// immutable object generation. Nothing here is mounted into execution.
type botServiceContent struct {
	scope              store.BotContentScope
	client             *sandbox.FileServiceClient
	instance, audience string
	sign               func(sandbox.FileServiceGrant) (string, error)
	authorize          func(context.Context) error
}

func newBotServiceContent(ctx context.Context, scope store.BotContentScope, client *sandbox.FileServiceClient, instance, audience string, sign func(sandbox.FileServiceGrant) (string, error)) (*botServiceContent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if scope.Validate() != nil {
		return nil, store.ErrBotInvalid
	}
	return &botServiceContent{scope: scope, client: client, instance: instance, audience: audience, sign: sign}, nil
}
func (d *botServiceContent) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.authorize != nil {
		return d.authorize(ctx)
	}
	return nil
}
func (d *botServiceContent) do(ctx context.Context, generation string, domain sandbox.FileServiceDomain, q map[string]any, body io.Reader, out io.Writer, barrier func(func() error) error) error {
	org, owner, kind := d.scope.OrgID, d.scope.TeamID, store.FileResourceTeam
	if org == "" {
		org = "local"
		owner = d.scope.OwnerID
		kind = store.FileResourceUser
	} else if d.scope.OwnerID != "" && d.scope.TeamID == personalSchemaName(d.scope.OwnerID) {
		owner = d.scope.OwnerID
		kind = store.FileResourceUser
	}
	namespace := sandbox.FileServiceSessions
	resource := d.scope.BotID.String()
	if d.scope.IntakeID != uuid.Nil {
		namespace = sandbox.FileServiceIntake
		resource = d.scope.IntakeID.String()
	} else if d.scope.BotID == uuid.Nil {
		namespace = sandbox.FileServiceTemplates
		resource = uuid.NewSHA1(uuid.NameSpaceOID, []byte(org+"\x00"+owner+"\x00templates")).String()
	}
	binding := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "private-content", StorageInstanceID: d.instance, OrgID: org, ResourceScope: kind, OwnerID: owner, ResourceID: resource, Generation: generation}
	scope, _ := json.Marshal(d.scope)
	q["binding"] = string(scope)
	raw, err := json.Marshal(q)
	if err != nil {
		return err
	}
	op, _ := q["op"].(string)
	token, err := d.sign(sandbox.FileServiceGrant{Protocol: sandbox.FileServiceProtocol, Audience: d.audience, Binding: binding, Namespace: namespace, Domain: domain, Operation: op, OperationID: uuid.NewString(), RequestDigest: sandbox.FileServiceRequestDigest(raw), ExpiresAt: time.Now().Add(2 * time.Minute).Unix()})
	if err != nil {
		return err
	}
	_, err = d.client.Do(ctx, token, raw, body, out, barrier)
	return err
}

// The service-generated content key is prefixed by the exact immutable generation.
func serviceContentKey(ref store.BotContentRef) (string, string, error) {
	parts := strings.SplitN(ref.Key, "/", 3)
	if len(parts) != 3 || parts[0] != "service-staged-v1" || !store.CanonicalFileStorageUUID(parts[1]) || !strings.HasPrefix(parts[2], "content-v1/") {
		return "", "", store.ErrBotUnsupported
	}
	physicalKind := ref.Kind
	if physicalKind == store.BotContentIntake || physicalKind == store.BotContentTemplate {
		physicalKind = store.BotContentDocument
	}
	prefix := fmt.Sprintf("content-v1/%s-%d-", physicalKind, ref.Revision)
	suffix, ok := strings.CutPrefix(parts[2], prefix)
	raw, err := hex.DecodeString(suffix)
	if !ok || err != nil || len(raw) != 16 || suffix != strings.ToLower(suffix) {
		return "", "", store.ErrBotInvalid
	}
	return parts[1], parts[2], nil
}
func (d *botServiceContent) Put(ctx context.Context, kind store.BotContentKind, revision, size int64, body io.Reader, barrier func(func() error) error) (*store.BotContentRef, error) {
	if err := d.check(ctx); err != nil {
		return nil, err
	}
	if body == nil || barrier == nil || size < 0 {
		return nil, store.ErrBotForbidden
	}
	ref := store.BotContentRef{Format: 1, Scope: d.scope, Kind: kind, Revision: revision, SizeBytes: size, Key: "check", SHA256: strings.Repeat("0", 64)}
	if ref.Validate() != nil {
		return nil, store.ErrBotInvalid
	}
	physicalKind := kind
	// The generic immutable engine stores pre-Home documents; logical intake and
	// template kinds remain in the SQL-selected reference, not in public files.
	if kind == store.BotContentIntake || kind == store.BotContentTemplate {
		physicalKind = store.BotContentDocument
	}
	gen := uuid.NewString()
	// A new immutable generation has no roots yet. Initialize only its typed
	// private namespace; do not retry publication after an uncertain submission.
	if err := d.do(ctx, gen, sandbox.FileServiceContent, map[string]any{"op": "ensure"}, nil, io.Discard, nil); err != nil {
		return nil, err
	}
	var data bytes.Buffer
	var entry store.BotFileEntry
	err := d.do(ctx, gen, sandbox.FileServiceContent, map[string]any{"op": "put", "size": size, "kind": physicalKind, "revision": revision}, io.LimitReader(body, size), &data, func(commit func() error) error {
		return botContentCommitGuard(ctx, func(commit func() error) error {
			return barrier(func() error {
				if err := commit(); err != nil {
					return err
				}
				return sandbox.DecodeBotHomeFileLine(data.Bytes(), &entry)
			})
		}, commit)
	})
	if err != nil {
		return nil, err
	}
	ref.Key = "service-staged-v1/" + gen + "/" + entry.Path
	ref.SHA256 = entry.SHA256
	ref.SizeBytes = entry.SizeBytes
	return &ref, ref.Validate()
}
func (d *botServiceContent) Open(ctx context.Context, ref store.BotContentRef, span store.BotFileRange) (*store.BotFileStream, error) {
	if err := d.check(ctx); err != nil {
		return nil, err
	}
	if ref.Scope != d.scope {
		return nil, store.ErrBotForbidden
	}
	if ref.Validate() != nil || span.Validate() != nil {
		return nil, store.ErrBotInvalid
	}
	gen, key, err := serviceContentKey(ref)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := d.do(ctx, gen, sandbox.FileServiceContent, map[string]any{"op": "open", "path": key, "private": true, "sha256": ref.SHA256, "size": ref.SizeBytes, "offset": span.Offset, "length": span.Length}, nil, pw, nil)
		pw.CloseWithError(err)
		done <- err
	}()
	reader := bufio.NewReader(pr)
	line, err := reader.ReadBytes('\n')
	var entry store.BotFileEntry
	if err == nil {
		err = sandbox.DecodeBotHomeFileLine(line, &entry)
	}
	if err != nil {
		cancel()
		pr.Close()
		<-done
		return nil, err
	}
	entry.Path = ref.Key
	return &store.BotFileStream{Entry: entry, ReadCloser: &botPrivateServiceStream{Reader: reader, pipe: pr, cancel: cancel, done: done}}, nil
}

type botPrivateServiceStream struct {
	io.Reader
	pipe   *io.PipeReader
	cancel context.CancelFunc
	done   chan error
	once   sync.Once
	err    error
}

func (s *botPrivateServiceStream) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	if err == io.EOF {
		s.once.Do(func() { s.err = <-s.done; s.cancel(); s.pipe.Close() })
		if s.err != nil {
			return n, s.err
		}
	}
	return n, err
}
func (s *botPrivateServiceStream) Close() error {
	s.once.Do(func() { s.cancel(); s.pipe.Close(); s.err = <-s.done })
	return s.err
}
func (d *botServiceContent) Bind(ctx context.Context, ref store.BotContentRef, files store.BotFiles, barrier func(func() error) error) (*store.BotContentRef, error) {
	if files == nil || ref.Scope.BotID == uuid.Nil || ref.Scope != d.scope || barrier == nil {
		return nil, store.ErrBotForbidden
	}
	stream, err := d.Open(ctx, ref, store.BotFileRange{})
	if err != nil {
		return nil, err
	}
	next, putErr := files.PutContent(ctx, ref.Scope.BotID, ref.Kind, ref.SizeBytes, stream, ref.Revision, barrier)
	if err = errors.Join(putErr, stream.Close()); err != nil {
		return nil, err
	}
	if next == nil || next.Validate() != nil || next.Scope != ref.Scope || next.Kind != ref.Kind || next.Revision != ref.Revision || next.SizeBytes != ref.SizeBytes || next.SHA256 != ref.SHA256 {
		return nil, store.ErrBotConflict
	}
	copied, err := files.OpenContent(ctx, *next, store.BotFileRange{})
	if err != nil {
		return nil, err
	}
	hash := sha256.New()
	n, readErr := io.Copy(hash, copied)
	if err = errors.Join(readErr, copied.Close()); err != nil {
		return nil, err
	}
	if n != ref.SizeBytes || hex.EncodeToString(hash.Sum(nil)) != ref.SHA256 {
		return nil, store.ErrBotConflict
	}
	return next, nil
}
func (d *botServiceContent) Remove(ctx context.Context, ref store.BotContentRef, barrier func(func() error) error) error {
	if err := d.check(ctx); err != nil {
		return err
	}
	if barrier == nil || ref.Scope != d.scope {
		return store.ErrBotForbidden
	}
	if ref.Validate() != nil {
		return store.ErrBotInvalid
	}
	gen, _, err := serviceContentKey(ref)
	if err != nil {
		return err
	}
	return d.do(ctx, gen, sandbox.FileServiceArchive, map[string]any{"op": "purge"}, nil, io.Discard, func(commit func() error) error { return botContentCommitGuard(ctx, barrier, commit) })
}
func (d *botServiceContent) Close() error { return nil }
