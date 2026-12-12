package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// BotFileService is trusted composition for retained Bot storage, never compute.
// References encode storage identity, not authority. Old development references
// are deliberately unsupported and are never adopted, migrated or deleted.
type BotFileService struct {
	Client                              *FileServiceClient
	SigningKey                          []byte
	StorageInstanceID, Audience, Volume string
	Backend                             BackendKind
}

const botSharedRef = "shared-files-v1:"

func (s *BotFileService) NewBinding(scope BotHomeScope, generation string) (*BotHomeBinding, error) {
	return s.NewSessionBinding(scope, scope.BotID, generation)
}

func (s *BotFileService) NewSessionBinding(scope BotHomeScope, homeSessionID, generation string) (*BotHomeBinding, error) {
	if s == nil || s.Client == nil || scope.Validate() != nil {
		return nil, ErrBotHomeUnsupported
	}
	org, owner, kind := scope.OrgID, scope.TeamID, store.FileResourceTeam
	if owner == "" {
		org, owner, kind = "local", scope.UserID, store.FileResourceUser
	}
	if generation == "" {
		generation = uuid.NewSHA1(uuid.NameSpaceOID, []byte(s.StorageInstanceID+"\x00"+scope.Key()+"\x00"+homeSessionID)).String()
	}
	b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: string(s.Backend), StorageInstanceID: s.StorageInstanceID, OrgID: org, ResourceScope: kind, OwnerID: owner, ResourceID: homeSessionID, Generation: generation}
	if err := b.Validate(); err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(struct {
		Storage store.FileStorageBinding `json:"storage"`
		Scope   BotHomeScope             `json:"bot_scope"`
	}{b, scope})
	return &BotHomeBinding{Scope: scope, Backend: s.Backend, Ref: botSharedRef + base64.RawURLEncoding.EncodeToString(raw)}, nil
}

type botSharedBindingRef struct {
	Storage   store.FileStorageBinding `json:"storage"`
	Scope     BotHomeScope             `json:"bot_scope"`
	Ownership store.BotScope           `json:"ownership,omitempty"`
}

// NewOwnedSessionBinding classifies new managed storage by authorized Bot scope,
// not by the presence of an ambient tenant/team locator.
func (s *BotFileService) NewOwnedSessionBinding(scope BotHomeScope, ownership store.BotScope, homeSessionID, generation string) (*BotHomeBinding, error) {
	if s == nil || s.Client == nil || scope.Validate() != nil {
		return nil, ErrBotHomeUnsupported
	}
	org, owner, kind := scope.OrgID, scope.UserID, store.FileResourceUser
	switch ownership {
	case store.BotScopePersonal:
		if org == "" {
			org = "local"
		}
	case store.BotScopeTeam:
		if org == "" || scope.TeamID == "" {
			return nil, ErrFileServiceDenied
		}
		owner, kind = scope.TeamID, store.FileResourceTeam
	default:
		return nil, ErrFileServiceDenied
	}
	if generation == "" {
		generation = uuid.NewSHA1(uuid.NameSpaceOID, []byte(s.StorageInstanceID+"\x00"+scope.Key()+"\x00"+homeSessionID+"\x00"+string(ownership))).String()
	}
	b := store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: string(s.Backend), StorageInstanceID: s.StorageInstanceID, OrgID: org, ResourceScope: kind, OwnerID: owner, ResourceID: homeSessionID, Generation: generation}
	if err := b.Validate(); err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(botSharedBindingRef{Storage: b, Scope: scope, Ownership: ownership})
	return &BotHomeBinding{Scope: scope, Backend: s.Backend, Ref: botSharedRef + base64.RawURLEncoding.EncodeToString(raw)}, nil
}

// InspectBotHomeBindingOwnership checks the canonical reference format, not
// authority or service-instance availability. Unmarked shared and non-shared
// references return marked=false; callers retain their existing validation and
// must compare marked ownership with the authoritative Bot row.
func InspectBotHomeBindingOwnership(h *BotHomeBinding) (ownership store.BotScope, marked bool, err error) {
	if h == nil || h.Validate() != nil {
		return "", false, ErrBotHomeUnsupported
	}
	if !strings.HasPrefix(h.Ref, botSharedRef) {
		return "", false, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(h.Ref, botSharedRef))
	if err != nil {
		return "", false, ErrFileServiceDenied
	}
	var ref botSharedBindingRef
	if json.Unmarshal(raw, &ref) != nil {
		return "", false, ErrFileServiceDenied
	}
	s := &BotFileService{Client: &FileServiceClient{}, Backend: h.Backend, StorageInstanceID: ref.Storage.StorageInstanceID}
	if _, err := s.Binding(h); err != nil {
		return "", false, err
	}
	return ref.Ownership, ref.Ownership != "", nil
}

func (s *BotFileService) Binding(h *BotHomeBinding) (*store.FileStorageBinding, error) {
	if s == nil || s.Client == nil || h == nil || h.Validate() != nil || h.Backend != s.Backend || !strings.HasPrefix(h.Ref, botSharedRef) {
		return nil, ErrBotHomeUnsupported
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(h.Ref, botSharedRef))
	if err != nil {
		return nil, ErrBotHomeUnsupported
	}
	var ref botSharedBindingRef
	if json.Unmarshal(raw, &ref) != nil || ref.Scope != h.Scope || ref.Storage.Validate() != nil {
		return nil, ErrFileServiceDenied
	}
	b := &ref.Storage
	var expected *BotHomeBinding
	if ref.Ownership == "" {
		expected, err = s.NewSessionBinding(h.Scope, b.ResourceID, b.Generation)
	} else {
		expected, err = s.NewOwnedSessionBinding(h.Scope, ref.Ownership, b.ResourceID, b.Generation)
	}
	if err != nil {
		return nil, err
	}
	if expected.Ref != h.Ref {
		return nil, ErrFileServiceDenied
	}
	return b, nil
}

// NewRestoreBinding preserves the exact canonical source session and owner while
// selecting a fresh generation. Validation is against this service instance.
func (s *BotFileService) NewRestoreBinding(source *BotHomeBinding) (*BotHomeBinding, error) {
	b, err := s.Binding(source)
	if err != nil {
		return nil, err
	}
	ownership, marked, err := InspectBotHomeBindingOwnership(source)
	if err != nil {
		return nil, err
	}
	if marked {
		return s.NewOwnedSessionBinding(source.Scope, ownership, b.ResourceID, uuid.NewString())
	}
	return s.NewSessionBinding(source.Scope, b.ResourceID, uuid.NewString())
}

func (s *BotFileService) PublicSubpath(h *BotHomeBinding) (string, error) {
	b, err := s.Binding(h)
	if err != nil {
		return "", err
	}
	scope := "users"
	if b.ResourceScope == store.FileResourceTeam {
		scope = "teams"
	}
	return strings.Join([]string{"v1", "orgs", b.OrgID, scope, b.OwnerID, "sessions", b.ResourceID, b.Generation, "public"}, "/"), nil
}
func (s *BotFileService) Do(ctx context.Context, h *BotHomeBinding, domain FileServiceDomain, q map[string]any, body io.Reader, out io.Writer, barrier BotHomeWorkspaceCommitBarrier) error {
	b, err := s.Binding(h)
	if err != nil {
		return err
	}
	if err := validateBotFileServiceRequest(domain, q); err != nil {
		return err
	}
	q["binding"] = h.Scope.Key()
	raw, err := json.Marshal(q)
	if err != nil {
		return err
	}
	op, _ := q["op"].(string)
	grant := FileServiceGrant{Protocol: FileServiceProtocol, Audience: s.Audience, Binding: *b, Namespace: FileServiceSessions, Domain: domain, Operation: op, OperationID: uuid.NewString(), RequestDigest: FileServiceRequestDigest(raw), ExpiresAt: time.Now().Add(2 * time.Minute).Unix()}
	if domain == FileServiceArchive && op == "purge" {
		if body != nil || !canonicalPurgeRequest(raw) {
			return ErrFileServiceDenied
		}
		grant.OperationID = purgeOperationID(grant, grant.RequestDigest)
	}
	capability, err := SignFileServiceGrant(s.SigningKey, grant)
	if err != nil {
		return err
	}
	if barrier != nil {
		original := barrier
		barrier = func(commit func() error) error {
			return original(func() error {
				if guard, ok := ctx.Value(workspaceCommitGuardKey{}).(func(context.Context) error); ok {
					if err := guard(ctx); err != nil {
						return err
					}
				}
				return commit()
			})
		}
	}
	if domain == FileServiceArchive && op == "purge" {
		if guard, ok := ctx.Value(workspaceCommitGuardKey{}).(func(context.Context) error); ok {
			if err := guard(ctx); err != nil {
				return err
			}
		}
		query, _ := json.Marshal(map[string]any{"op": "receipt", "original_digest": grant.RequestDigest, "original_request": json.RawMessage(raw)})
		probe := grant
		probe.Domain, probe.Operation, probe.RequestDigest = FileServiceReceipts, "receipt", FileServiceRequestDigest(query)
		probeToken, e := SignFileServiceGrant(s.SigningKey, probe)
		if e != nil {
			return e
		}
		_, e = s.Client.ProbePurge(ctx, probeToken, query)
		if e == nil {
			return nil
		}
		if !errors.Is(e, ErrFileServiceNotSubmitted) {
			return errors.Join(ErrFileServiceUncertain, e)
		}
		_, e = s.Client.Do(ctx, capability, raw, body, out, barrier)
		if e == nil {
			return nil
		}
		// A competing submitter may have won the exclusive durable claim. Never
		// allocate another identity or resubmit; only reconcile the original receipt.
		_, recovered := s.Client.Reconcile(ctx, probeToken, query)
		if recovered == nil {
			return nil
		}
		return errors.Join(ErrFileServiceUncertain, e, recovered)
	}
	_, err = s.Client.Do(ctx, capability, raw, body, out, barrier)
	return err
}

// validateBotFileServiceRequest rejects aliases before signing or transport.
// Descriptor confinement and hardlink checks remain mandatory on the server.
func validateBotFileServiceRequest(domain FileServiceDomain, q map[string]any) error {
	if domain != FileServicePublic && domain != FileServiceContent {
		return nil
	}
	op, _ := q["op"].(string)
	switch op {
	case "list", "stat", "open", "write", "snapshot":
		p, ok := q["path"].(string)
		if !ok || (p != "." || op != "list") && !validBotServicePath(p) {
			return store.ErrBotInvalid
		}
		if op == "list" {
			if value, exists := q["after"]; exists {
				after, ok := value.(string)
				if !ok || after != "" && (!validBotServicePath(after) || strings.Contains(after, "/")) {
					return store.ErrBotInvalid
				}
			}
		}
	}
	return nil
}

func validBotServicePath(p string) bool {
	if ValidateBotHomeArtifactPath(p) != nil || len(p) > 4096 {
		return false
	}
	for _, c := range p {
		if c < 32 || c == 127 {
			return false
		}
	}
	parts := strings.Split(p, "/")
	if len(parts) > 64 {
		return false
	}
	for _, part := range parts {
		if len(part) > 255 {
			return false
		}
	}
	return true
}

func (s *BotFileService) JSON(ctx context.Context, h *BotHomeBinding, domain FileServiceDomain, q map[string]any, body io.Reader, out any, barrier BotHomeWorkspaceCommitBarrier) error {
	var data bytes.Buffer
	err := s.Do(ctx, h, domain, q, body, &data, barrier)
	if err != nil {
		return err
	}
	if domain == FileServiceWorkspace {
		if q["op"] == "knowledge-publish" {
			if err = DecodeBotKnowledgeWorkspaceError(data.Bytes()); err != nil {
				return err
			}
		}
		if out == nil {
			var v any
			out = &v
		}
		return json.Unmarshal(data.Bytes(), out)
	}
	line, err := bufio.NewReader(&data).ReadBytes('\n')
	if err != nil {
		return err
	}
	return DecodeBotHomeFileLine(line, out)
}
func (s *BotFileService) Ensure(ctx context.Context, h *BotHomeBinding) error {
	return s.Do(ctx, h, FileServicePublic, map[string]any{"op": "ensure"}, nil, io.Discard, nil)
}
func (s *BotFileService) Open(ctx context.Context, h *BotHomeBinding, q map[string]any, r store.BotFileRange) (*store.BotFileStream, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	q["op"], q["offset"], q["length"] = "open", r.Offset, r.Length
	domain := FileServicePublic
	if q["private"] == true {
		domain = FileServiceContent
	}
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { err := s.Do(ctx, h, domain, q, nil, pw, nil); pw.CloseWithError(err); done <- err }()
	reader := bufio.NewReader(pr)
	line, err := reader.ReadBytes('\n')
	var entry store.BotFileEntry
	if err == nil {
		err = DecodeBotHomeFileLine(line, &entry)
	}
	if err != nil {
		cancel()
		pr.Close()
		<-done
		return nil, err
	}
	return &store.BotFileStream{Entry: entry, ReadCloser: &botServiceStream{Reader: reader, pipe: pr, cancel: cancel, done: done, parent: parent}}, nil
}

type botServiceStream struct {
	io.Reader
	pipe   *io.PipeReader
	cancel context.CancelFunc
	done   chan error
	once   sync.Once
	err    error
	// parent is the caller's context. Its cancellation is a real terminal
	// failure; only the stream's own Close-triggered cancellation is benign.
	parent context.Context
}

func (s *botServiceStream) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	if err == io.EOF {
		s.once.Do(func() { s.err = <-s.done; s.cancel(); s.pipe.Close() })
		if s.err != nil {
			return n, s.err
		}
	}
	return n, err
}
func (s *botServiceStream) Close() error {
	s.once.Do(func() {
		callerErr := s.parent.Err()
		s.cancel()
		s.pipe.Close()
		s.err = <-s.done
		// Closing before EOF is a caller decision (for example a bounded
		// media-type prefix read). The cancellation it causes is not a failure,
		// but a cancelled caller context remains a terminal failure.
		if callerErr != nil {
			s.err = errors.Join(s.err, callerErr)
		} else if errors.Is(s.err, context.Canceled) || errors.Is(s.err, io.ErrClosedPipe) {
			s.err = nil
		}
	})
	return s.err
}
func (s *BotFileService) ReadArtifact(ctx context.Context, h *BotHomeBinding, path string, limit int64) ([]byte, error) {
	if limit < 1 || limit > MaxBotHomeArtifactBytes {
		return nil, store.ErrBotInvalid
	}
	stream, err := s.Open(ctx, h, map[string]any{"path": path}, store.BotFileRange{})
	if err != nil {
		return nil, err
	}
	if stream.Entry.SizeBytes > limit {
		stream.Close()
		return nil, store.ErrBotInvalid
	}
	raw, err := io.ReadAll(stream)
	closeErr := stream.Close()
	if err != nil {
		return nil, errors.Join(err, closeErr)
	}
	return raw, closeErr
}

// botServiceUpload retains the source's cancellation hook while enforcing the
// declared length. A short source must abort HTTP instead of waiting for READY.
type botServiceUpload struct {
	source    io.Reader
	remaining int64
}

func (r *botServiceUpload) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.source.Read(p)
	r.remaining -= int64(n)
	if err == io.EOF && r.remaining != 0 {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

func (r *botServiceUpload) Close() error {
	if closer, ok := r.source.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

func (s *BotFileService) Mutate(ctx context.Context, h *BotHomeBinding, q map[string]any, body io.Reader, size int64, barrier func(func() error) error, readback ...*[]byte) (*store.BotFileEntry, error) {
	if barrier == nil {
		return nil, store.ErrBotForbidden
	}
	domain := FileServicePublic
	if q["op"] == "put" {
		domain = FileServiceContent
	}
	var data bytes.Buffer
	var entry store.BotFileEntry
	wrapped := func(commit func() error) error {
		return barrier(func() error {
			if err := commit(); err != nil {
				return err
			}
			reader := bufio.NewReader(&data)
			line, err := reader.ReadBytes('\n')
			if err != nil {
				return err
			}
			if err = DecodeBotHomeFileLine(line, &entry); err != nil {
				return err
			}
			if len(readback) == 1 {
				raw, err := ReadBotHomeContentReadback(reader, size, entry.SHA256)
				if err != nil {
					return err
				}
				*readback[0] = raw
			}
			return nil
		})
	}
	if body != nil {
		body = &botServiceUpload{source: body, remaining: size}
	}
	if err := s.Do(ctx, h, domain, q, body, &data, wrapped); err != nil {
		return nil, err
	}
	return &entry, nil
}
func (s *BotFileService) Purge(ctx context.Context, h *BotHomeBinding) error {
	return s.Do(ctx, h, FileServiceArchive, map[string]any{"op": "purge"}, nil, io.Discard, func(commit func() error) error { return commit() })
}

// archiveAuthorized holds the caller's durable archive admission for the entire
// stream, including terminal receipt validation. It never creates compute.
func archiveAuthorized(ctx context.Context, h *BotHomeBinding, barrier BotHomeArchiveBarrier, op func(context.Context) error) error {
	if h == nil || h.Validate() != nil || barrier == nil {
		return ErrBotHomeUnsupported
	}
	var mu sync.Mutex
	closed, calls := false, 0
	var operationErr error
	err := barrier(ctx, h.Clone(), func(c context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if closed || calls != 0 {
			return ErrFileServiceDenied
		}
		calls++
		operationErr = op(c)
		return operationErr
	})
	mu.Lock()
	closed = true
	n := calls
	mu.Unlock()
	if n != 1 {
		return errors.Join(err, ErrFileServiceDenied)
	}
	return errors.Join(err, operationErr, ctx.Err())
}

func (s *BotFileService) ExportArchive(ctx context.Context, h *BotHomeBinding, out io.Writer, barrier BotHomeArchiveBarrier) (*BotHomeArchiveManifest, error) {
	if out == nil {
		return nil, ErrFileServiceDenied
	}
	var m BotHomeArchiveManifest
	err := archiveAuthorized(ctx, h, barrier, func(c context.Context) error {
		c, cancel := context.WithCancel(c)
		defer cancel()
		pr, pw := io.Pipe()
		defer pr.Close()
		done := make(chan error, 1)
		go func() {
			e := s.Do(c, h, FileServiceArchive, map[string]any{"op": "export"}, nil, pw, func(commit func() error) error { return commit() })
			pw.CloseWithError(e)
			done <- e
		}()
		reader := bufio.NewReader(pr)
		var line []byte
		for {
			part, more, e := reader.ReadLine()
			if e != nil {
				cancel()
				pr.Close()
				<-done
				return e
			}
			line = append(line, part...)
			if len(line) > MaxBotHomeArchiveManifestBytes {
				cancel()
				pr.Close()
				<-done
				return ErrFileServiceDenied
			}
			if !more {
				break
			}
		}
		e := json.Unmarshal(line, &m)
		if e == nil {
			e = m.Validate()
		}
		if e == nil && m.Binding != h.Scope.Key() {
			e = ErrFileServiceDenied
		}
		if e == nil {
			e = copyServiceArchive(out, reader, &m)
		}
		if e == nil {
			var extra [1]byte
			n, err := reader.Read(extra[:])
			if n != 0 || err != io.EOF {
				e = ErrFileServiceDenied
			}
		}
		if e != nil {
			cancel()
			pr.Close()
		}
		return errors.Join(e, <-done)
	})
	if err != nil {
		return nil, err
	}
	return &m, nil
}
func copyServiceArchive(dst io.Writer, src io.Reader, m *BotHomeArchiveManifest) error {
	for _, entry := range m.Entries {
		if entry.Directory {
			continue
		}
		hash := sha256.New()
		if _, err := io.CopyN(io.MultiWriter(dst, hash), src, entry.Size); err != nil {
			return err
		}
		if hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 {
			return ErrFileServiceDenied
		}
	}
	return nil
}
func (s *BotFileService) RestoreArchive(ctx context.Context, h *BotHomeBinding, m *BotHomeArchiveManifest, in io.Reader, barrier BotHomeArchiveBarrier) error {
	if m == nil || m.Validate() != nil || in == nil {
		return ErrFileServiceDenied
	}
	raw, _ := json.Marshal(m)
	var manifest BotHomeArchiveManifest
	_ = json.Unmarshal(raw, &manifest)
	return archiveAuthorized(ctx, h, barrier, func(c context.Context) error {
		pr, pw := io.Pipe()
		defer pr.Close()
		done := make(chan error, 1)
		go func() {
			e := copyServiceArchive(pw, in, &manifest)
			if e == nil {
				var extra [1]byte
				n, err := in.Read(extra[:])
				if n != 0 || err != io.EOF {
					e = ErrFileServiceDenied
				}
			}
			pw.CloseWithError(e)
			done <- e
		}()
		var response bytes.Buffer
		err := s.Do(c, h, FileServiceArchive, map[string]any{"op": "restore", "manifest": &manifest}, pr, &response, func(commit func() error) error { return commit() })
		pr.CloseWithError(err)
		err = errors.Join(err, <-done)
		if err != nil {
			return err
		}
		dec := json.NewDecoder(&response)
		var ready struct{ Ready bool }
		var staged struct{ Commit bool }
		var restored struct{ Restored bool }
		if dec.Decode(&ready) != nil || !ready.Ready || dec.Decode(&staged) != nil || !staged.Commit || dec.Decode(&restored) != nil || !restored.Restored {
			return ErrFileServiceDenied
		}
		var extra any
		if dec.Decode(&extra) != io.EOF {
			return ErrFileServiceDenied
		}
		return nil
	})
}
