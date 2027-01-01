package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gorilla/mux"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/sandbox"
	localsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// SharedSessionFiles is the API-only adapter to the persistent file service.
// No sandbox/backend factory is involved in a file request.
type SharedSessionFiles struct{ Service *sandbox.SessionFileService }

// SessionFileCommitStore is a trusted store seam, not workload-provided input.
// Implementations must lock the persisted binding and current owner/membership
// authority, validate the exact binding, and hold those locks until commit returns
// (including the file service's terminal receipt and transport closure).
// Stores without this capability fail closed for uploads.
type SessionFileCommitStore interface {
	WithSessionFileCommit(context.Context, store.FileStorageBinding, func() error) error
}

type sessionFileCommitKey struct{}
type sessionFileExpectedKey struct{}
type sessionFileCommit struct {
	binding store.FileStorageBinding
	store   SessionFileCommitStore
}

func (s *SharedSessionFiles) NewBinding(_ context.Context, b store.FileStorageBinding) (*store.FileStorageBinding, error) {
	if s == nil || s.Service == nil || s.Service.Client == nil {
		return nil, store.ErrSessionFileUnsupported
	}
	b.Version = 1
	b.Adapter = store.SharedFilesV1
	b.BackendID = string(s.Service.Backend)
	b.StorageInstanceID = s.Service.StorageInstanceID
	if b.Generation == "" {
		b.Generation = uuid.NewSHA1(uuid.NameSpaceOID, []byte(b.StorageInstanceID+"\x00"+b.OrgID+"\x00"+string(b.ResourceScope)+"\x00"+b.OwnerID+"\x00"+b.ResourceID)).String()
	}
	return &b, b.Validate()
}
func (s *SharedSessionFiles) do(ctx context.Context, b store.FileStorageBinding, q map[string]any, body io.Reader, out io.Writer, write bool) error {
	if s == nil || s.Service == nil || s.Service.Client == nil {
		return store.ErrSessionFileUnsupported
	}
	if b.Validate() != nil || b.Adapter != store.SharedFilesV1 || b.StorageInstanceID != s.Service.StorageInstanceID || b.BackendID != string(s.Service.Backend) {
		return store.ErrSessionFileForbidden
	}
	if op := q["op"]; op != "ensure" {
		p, ok := q["path"].(string)
		if !ok || (p != "." || op != "list") && !sessionPublicFilePath(p, false) {
			return store.ErrSessionFileInvalid
		}
	}
	q["binding"] = b.ResourceID
	raw, err := json.Marshal(q)
	if err != nil {
		return err
	}
	token, err := sandbox.SignFileServiceGrant(s.Service.SigningKey, sandbox.FileServiceGrant{Protocol: sandbox.FileServiceProtocol, Audience: s.Service.Audience, Binding: b, Namespace: sandbox.FileServiceSessions, Domain: sandbox.FileServicePublic, Operation: q["op"].(string), OperationID: uuid.NewString(), RequestDigest: sandbox.FileServiceRequestDigest(raw), ExpiresAt: time.Now().Add(time.Minute).Unix()})
	if err != nil {
		return err
	}
	var barrier func(func() error) error
	if write {
		authority, ok := ctx.Value(sessionFileCommitKey{}).(sessionFileCommit)
		if !ok || authority.store == nil || authority.binding != b {
			return store.ErrSessionFileUnsupported
		}
		barrier = func(commit func() error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return authority.store.WithSessionFileCommit(ctx, b, func() error {
				if err := ctx.Err(); err != nil {
					return err
				}
				return commit()
			})
		}
	}
	_, err = s.Service.Client.Do(ctx, token, raw, body, out, barrier)
	return err
}
func (s *SharedSessionFiles) Ensure(c context.Context, b store.FileStorageBinding) error {
	return s.do(c, b, map[string]any{"op": "ensure"}, nil, io.Discard, false)
}
func (s *SharedSessionFiles) json(c context.Context, b store.FileStorageBinding, q map[string]any, body io.Reader, out any, write bool) error {
	var data bytes.Buffer
	if err := s.do(c, b, q, body, &data, write); err != nil {
		return err
	}
	line, _, _ := bytes.Cut(data.Bytes(), []byte{'\n'})
	return sandbox.DecodeSessionFileLine(line, out)
}
func (s *SharedSessionFiles) List(c context.Context, b store.FileStorageBinding, p string) (*store.SessionFilePage, error) {
	if p == "" {
		p = "."
	}
	var v store.SessionFilePage
	err := s.json(c, b, map[string]any{"op": "list", "path": p, "limit": 100}, nil, &v, false)
	return &v, err
}
func (s *SharedSessionFiles) Stat(c context.Context, b store.FileStorageBinding, p string) (*store.SessionFileEntry, error) {
	var v store.SessionFileEntry
	err := s.json(c, b, map[string]any{"op": "stat", "path": p}, nil, &v, false)
	return &v, err
}
func (s *SharedSessionFiles) Open(c context.Context, b store.FileStorageBinding, p string, span store.SessionFileRange) (*store.SessionFileStream, error) {
	if span.Validate() != nil {
		return nil, store.ErrSessionFileInvalid
	}
	ctx, cancel := context.WithCancel(c)
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := s.do(ctx, b, map[string]any{"op": "open", "path": p, "offset": span.Offset, "length": span.Length}, nil, pw, false)
		_ = pw.CloseWithError(err)
		done <- err
	}()
	reader := bufio.NewReaderSize(pr, 64<<10)
	line, err := reader.ReadSlice('\n')
	var entry store.SessionFileEntry
	if err == nil {
		err = sandbox.DecodeSessionFileLine(line, &entry)
	}
	if err != nil {
		cancel()
		_ = pr.Close()
		terminal := <-done
		return nil, errors.Join(err, terminal)
	}
	return &store.SessionFileStream{Entry: entry, ReadCloser: &sessionServiceStream{Reader: reader, pipe: pr, cancel: cancel, done: done}}, nil
}
func (s *SharedSessionFiles) Write(c context.Context, b store.FileStorageBinding, p string, body io.Reader, size int64) (*store.SessionFileEntry, error) {
	if size < 0 || size > 64<<20 || body == nil {
		return nil, store.ErrSessionFileInvalid
	}
	if err := c.Err(); err != nil {
		return nil, err
	}
	q := map[string]any{"op": "write", "path": p, "size": size, "create_only": true}
	if expected, _ := c.Value(sessionFileExpectedKey{}).(string); expected != "" {
		if !validSessionFileDigest(expected) {
			return nil, store.ErrSessionFileInvalid
		}
		delete(q, "create_only")
		q["expected"] = expected
	}
	var v store.SessionFileEntry
	err := s.json(c, b, q, body, &v, true)
	return &v, err
}

func validSessionFileDigest(digest string) bool {
	if len(digest) != 64 {
		return false
	}
	for _, ch := range digest {
		if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f') {
			return false
		}
	}
	return true
}

// resolveSessionFileStore authorizes session files exactly like session history:
// only the recorded session owner (or a platform administrator) may reach them,
// for personal and team-scoped bindings alike. A team binding names where bytes
// live; it never grants other team members access. A denied private record never
// falls through, and every authorization failure is indistinguishable from a
// missing session (404) so IDs cannot be probed.
func resolveSessionFileStore(r *http.Request, id string) (store.SessionStore, *store.FileStorageBinding, error) {
	svc := store.FromRequest(r)
	if svc == nil {
		return nil, nil, nil
	}
	p, ok := execution.PrincipalFromContext(r.Context())
	principalOK := ok && p.Validate() == nil
	// Store-level owner validation consumes the admitted scope keys, never
	// ambient middleware values (the same rule the chat handler applies).
	// Without a tenant router those keys would otherwise be missing and every
	// binding read would fail closed.
	if principalOK {
		*r = *r.WithContext(store.WithTeamSlug(store.WithOrgSlug(r.Context(), p.OrgSlug), p.TeamSlug))
	}
	for _, ss := range []store.SessionStore{svc.PersonalSessions, svc.Sessions} {
		if ss == nil {
			continue
		}
		meta, err := ss.GetSessionMeta(r.Context(), id)
		if err != nil {
			return nil, nil, hideSessionFileDenial(err)
		}
		if meta == nil {
			continue
		}
		if !sessionOwnerAllowed(r, meta.UserID) {
			return nil, nil, store.ErrSessionFileNotFound
		}
		// A Bot session's files need the bots scope, and a Code Cloud
		// session's the code scope, from OAuth principals.
		if err := appScopeError(r, meta.AppName); err != nil {
			return nil, nil, err
		}
		bs, ok := ss.(store.SessionFileBindingStore)
		if !ok {
			return ss, nil, nil
		}
		b, err := bs.GetSessionFileBinding(r.Context(), id)
		if err != nil {
			return nil, nil, hideSessionFileDenial(err)
		}
		if b == nil {
			return ss, nil, nil
		}
		if !principalOK {
			return nil, nil, store.ErrSessionFileNotFound
		}
		org := p.OrgSlug
		if org == "" {
			org = "local"
		}
		owner, scope := meta.UserID, store.FileResourceUser
		if ss == svc.Sessions && b.ResourceScope == store.FileResourceTeam {
			owner, scope = p.TeamSlug, store.FileResourceTeam
		}
		if b.ValidateOwner(org, scope, owner, id) != nil {
			return nil, nil, store.ErrSessionFileNotFound
		}
		return ss, b, nil
	}
	return nil, nil, store.ErrSessionFileNotFound
}

// hideSessionFileDenial maps store authorization failures to not-found so the
// status code does not reveal whether a session ID exists.
func hideSessionFileDenial(err error) error {
	if errors.Is(err, store.ErrSessionFileForbidden) || errors.Is(err, store.ErrSessionFileNotFound) {
		return store.ErrSessionFileNotFound
	}
	return err
}

// admitSessionFiles runs after creation/resumption, before runtime Build. An
// existing binding is never relabeled; an unbound (pre-shared-storage) Chat is
// bound to shared storage for its recorded owner, exactly like a new Chat.
func admitSessionFiles(r *http.Request, ss store.SessionStore, id string, fresh bool) error {
	svc := store.FromRequest(r)
	if svc == nil || svc.SessionFilesFactory == nil {
		return nil
	}
	bs, ok := ss.(store.SessionFileBindingStore)
	if !ok {
		return store.ErrSessionFileUnsupported
	}
	b, err := bs.GetSessionFileBinding(r.Context(), id)
	if err != nil {
		return err
	}
	if b != nil {
		return b.Validate()
	}
	owner := ""
	if !fresh {
		// A resumed Chat created before shared storage has no binding. It gains
		// the same shared workspace as a new Chat on its next message; the
		// backend keeps its retained overlay (OS changes) when that overlay is
		// usable and mounts /workspace over it. Ownership is the recorded owner.
		meta, e := ss.GetSessionMeta(r.Context(), id)
		if e != nil {
			return e
		}
		// Only the recorded owner binds: the binding is permanent and records
		// the caller's org, so an admin acting on another user's Chat (allowed
		// by sessionOwnerAllowed for inspection) must not create it.
		if meta == nil || meta.UserID == "" || meta.UserID != effectiveUserID(r) {
			return store.ErrSessionFileNotFound
		}
		owner = meta.UserID
	}
	p, ok := execution.PrincipalFromContext(r.Context())
	if !ok {
		return store.ErrSessionFileForbidden
	}
	org := p.OrgSlug
	if org == "" {
		org = "local"
	}
	files, err := svc.SessionFilesFactory(r.Context(), svc)
	if err != nil {
		return err
	}
	if files == nil {
		return store.ErrSessionFileUnsupported
	}
	if owner == "" {
		owner = p.Subject
	}
	b, err = files.NewBinding(r.Context(), store.FileStorageBinding{OrgID: org, ResourceScope: store.FileResourceUser, OwnerID: owner, ResourceID: id})
	if err != nil {
		return err
	}
	b, err = bs.BindSessionFiles(r.Context(), id, *b)
	if err != nil {
		return err
	}
	return files.Ensure(r.Context(), *b)
}

// sharedSessionRelativePath maps a requested artifact path onto the shared
// session workspace. Paths under the mount (or already relative) address the
// file service; other absolute paths name disposable compute files that the
// file service does not hold.
func sharedSessionRelativePath(p string) (string, bool) {
	prefix := sandbox.DefaultSessionWorkspaceMount + "/"
	if strings.HasPrefix(p, prefix) {
		return strings.TrimPrefix(p, prefix), true
	}
	if strings.HasPrefix(p, "/") {
		return "", false
	}
	return p, true
}

// serveSharedSessionTranscriptArtifact reconstructs a file written outside the
// shared workspace from persisted write/edit events. History authorization is
// resolved independently, so team file sharing never widens transcript access.
func serveSharedSessionTranscriptArtifact(w http.ResponseWriter, r *http.Request, id string, download bool) {
	cleanPath, err := validateArtifactPath(r.URL.Query().Get("path"))
	if err != nil {
		respondError(w, http.StatusBadRequest, "invalid path")
		return
	}
	var content string
	found := false
	if svc := store.FromRequest(r); svc != nil {
		if ss := resolveSessionStore(svc, id, r); ss != nil {
			content, found = readAuthorizedSessionArtifact(r, ss, id, cleanPath)
		}
	}
	if !found {
		respondError(w, http.StatusNotFound, "file not found")
		return
	}
	if download {
		serveArtifactDownload(w, filepath.Base(cleanPath), []byte(content))
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, content)
}

// readSharedSessionArtifactBytes returns the bytes of an artifact in a session
// bound to shared session files, using the same sources as
// serveSharedSessionArtifact: the shared workspace for paths under the mount
// and the history-authorized transcript for every other path. Host and compute
// files are never consulted. The caller must have resolved the binding through
// resolveSessionFileStore.
func readSharedSessionArtifactBytes(r *http.Request, id string, b store.FileStorageBinding) ([]byte, error) {
	rawPath := r.URL.Query().Get("path")
	p, inWorkspace := sharedSessionRelativePath(rawPath)
	if !inWorkspace {
		cleanPath, err := validateArtifactPath(rawPath)
		if err != nil {
			return nil, store.ErrSessionFileInvalid
		}
		if svc := store.FromRequest(r); svc != nil {
			if ss := resolveSessionStore(svc, id, r); ss != nil {
				if content, ok := readAuthorizedSessionArtifact(r, ss, id, cleanPath); ok {
					return []byte(content), nil
				}
			}
		}
		return nil, store.ErrSessionFileNotFound
	}
	if !sessionPublicFilePath(p, false) {
		return nil, store.ErrSessionFileInvalid
	}
	svc := store.FromRequest(r)
	if svc == nil || svc.SessionFilesFactory == nil {
		return nil, store.ErrSessionFileUnsupported
	}
	files, err := svc.SessionFilesFactory(r.Context(), svc)
	if err != nil {
		return nil, err
	}
	if files == nil {
		return nil, store.ErrSessionFileUnsupported
	}
	stream, err := files.Open(r.Context(), b, p, store.SessionFileRange{})
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(stream, sandbox.MaxBotHomeArtifactBytes+1))
	closeErr := stream.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if int64(len(data)) > sandbox.MaxBotHomeArtifactBytes {
		return nil, errSharedArtifactTooLarge
	}
	return data, nil
}

// errSharedArtifactTooLarge reports a shared-session file over the artifact
// size cap, so callers can answer 413 instead of a generic invalid request.
var errSharedArtifactTooLarge = fmt.Errorf("%w: file exceeds the artifact size limit", store.ErrSessionFileInvalid)

func serveSharedSessionArtifact(w http.ResponseWriter, r *http.Request, download bool) bool {
	id := r.URL.Query().Get("session")
	if id == "" {
		return false
	}
	_, b, err := resolveSessionFileStore(r, id)
	if err != nil {
		sessionFileError(w, err)
		return true
	}
	if b == nil || b.Adapter != store.SharedFilesV1 {
		return false
	}
	svc := store.FromRequest(r)
	if svc.SessionFilesFactory == nil {
		sessionFileError(w, store.ErrSessionFileUnsupported)
		return true
	}
	files, err := svc.SessionFilesFactory(r.Context(), svc)
	if err != nil || files == nil {
		if err == nil {
			err = store.ErrSessionFileUnsupported
		}
		sessionFileError(w, err)
		return true
	}
	p, inWorkspace := sharedSessionRelativePath(r.URL.Query().Get("path"))
	if !inWorkspace {
		// Outside the shared mount: never consult compute or host files. The
		// only durable source is the history-authorized transcript.
		serveSharedSessionTranscriptArtifact(w, r, id, download)
		return true
	}
	if !sessionPublicFilePath(p, false) {
		sessionFileError(w, store.ErrSessionFileInvalid)
		return true
	}
	stream, err := files.Open(r.Context(), *b, p, store.SessionFileRange{})
	if err != nil {
		sessionFileError(w, err)
		return true
	}
	defer stream.Close()
	sessionFileHeaders(w)
	if download {
		w.Header().Set("Content-Type", "application/octet-stream")
		if strings.EqualFold(filepath.Ext(p), ".pdf") {
			w.Header().Set("Content-Type", "application/pdf")
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(p)))
		if stream.Entry.SizeBytes > 0 {
			w.Header().Set("Content-Length", fmt.Sprint(stream.Entry.SizeBytes))
		}
		if _, err = io.Copy(w, stream); err != nil {
			panic(http.ErrAbortHandler)
		}
	} else {
		data, e := io.ReadAll(io.LimitReader(stream, sandbox.MaxBotHomeArtifactBytes+1))
		if e != nil {
			sessionFileError(w, e)
			return true
		}
		if int64(len(data)) > sandbox.MaxBotHomeArtifactBytes {
			sessionFileError(w, store.ErrSessionFileInvalid)
			return true
		}
		if e = stream.Close(); e != nil {
			sessionFileError(w, e)
			return true
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(data)
	}
	return true
}

// The transport owns receipt validation and EOF. Close cancels and joins it;
// successful EOF is impossible until that validation has completed.
type sessionServiceStream struct {
	io.Reader
	pipe   *io.PipeReader
	cancel context.CancelFunc
	done   chan error
	once   sync.Once
	err    error
}

func (s *sessionServiceStream) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	if err != nil {
		s.once.Do(func() {
			if err != io.EOF {
				s.cancel()
				_ = s.pipe.Close()
			}
			s.err = <-s.done
			s.cancel()
			_ = s.pipe.Close()
		})
		if s.err != nil {
			return n, s.err
		}
	}
	return n, err
}
func (s *sessionServiceStream) Close() error {
	s.once.Do(func() { s.cancel(); _ = s.pipe.Close(); s.err = <-s.done })
	return s.err
}

// StudioSessionFilesHandler only uses authenticated persisted bindings. Missing
// shared storage is an error, never permission to consult compute or host files.
func StudioSessionFilesHandler(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	ss, b, err := resolveSessionFileStore(r, id)
	if err != nil {
		sessionFileError(w, err)
		return
	}
	if b == nil || b.Adapter != store.SharedFilesV1 {
		sessionFileError(w, store.ErrSessionFileUnsupported)
		return
	}
	svc := store.FromRequest(r)
	if svc == nil || svc.SessionFilesFactory == nil {
		sessionFileError(w, store.ErrSessionFileUnsupported)
		return
	}
	files, err := svc.SessionFilesFactory(r.Context(), svc)
	if err != nil {
		sessionFileError(w, err)
		return
	}
	if files == nil {
		sessionFileError(w, store.ErrSessionFileUnsupported)
		return
	}
	p, inWorkspace := sharedSessionRelativePath(r.URL.Query().Get("path"))
	if !inWorkspace {
		sessionFileError(w, store.ErrSessionFileInvalid)
		return
	}
	action := mux.Vars(r)["action"]
	if action == "" {
		action = "list"
	}
	if action == "list" && p == "" {
		p = "."
	}
	if (p != "." || action != "list") && !sessionPublicFilePath(p, false) {
		sessionFileError(w, store.ErrSessionFileInvalid)
		return
	}
	sessionFileHeaders(w)
	switch action {
	case "list":
		v, e := files.List(r.Context(), *b, p)
		if e != nil {
			sessionFileError(w, e)
			return
		}
		respondJSON(w, 200, v)
	case "stat":
		v, e := files.Stat(r.Context(), *b, p)
		if e != nil {
			sessionFileError(w, e)
			return
		}
		respondJSON(w, 200, v)
	case "upload":
		if r.ContentLength < 0 || r.ContentLength > 64<<20 {
			sessionFileError(w, store.ErrSessionFileInvalid)
			return
		}
		// No precondition means create-only. Overwrites require the exact digest
		// returned by stat; wildcard/weak/multiple ETags are intentionally rejected.
		ctx := r.Context()
		if match := r.Header.Get("If-Match"); match != "" {
			if len(match) != 66 || match[0] != '"' || match[65] != '"' || !validSessionFileDigest(match[1:65]) {
				sessionFileError(w, store.ErrSessionFileInvalid)
				return
			}
			ctx = context.WithValue(ctx, sessionFileExpectedKey{}, match[1:65])
		}
		authority, ok := ss.(SessionFileCommitStore)
		if !ok {
			sessionFileError(w, store.ErrSessionFileUnsupported)
			return
		}
		ctx = context.WithValue(ctx, sessionFileCommitKey{}, sessionFileCommit{binding: *b, store: authority})
		v, e := files.Write(ctx, *b, p, r.Body, r.ContentLength)
		if errors.Is(e, store.ErrSessionFileConflict) {
			respondError(w, http.StatusPreconditionFailed, "file precondition failed; refresh stat before retrying")
			return
		}
		if e != nil {
			sessionFileError(w, e)
			return
		}
		respondJSON(w, 200, v)
	case "preview", "download":
		if action == "preview" {
			serveSessionPreview(w, r, files, *b, p)
			return
		}
		serveSessionDownload(w, r, files, *b, p)
	default:
		sessionFileError(w, store.ErrSessionFileInvalid)
	}
}
func serveSessionDownload(w http.ResponseWriter, r *http.Request, files store.SessionFiles, b store.FileStorageBinding, p string) {
	entry, err := files.Stat(r.Context(), b, p)
	if err != nil {
		sessionFileError(w, err)
		return
	}
	span := store.SessionFileRange{}
	if r.Header.Get("Range") != "" {
		selected, _, e := sessionDownloadRange(r.Header.Get("Range"), entry.SizeBytes)
		if e != nil {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", entry.SizeBytes))
			w.WriteHeader(416)
			return
		}
		span = selected
	}
	stream, err := files.Open(r.Context(), b, p, span)
	if err != nil {
		sessionFileError(w, err)
		return
	}
	defer stream.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(p)))
	w.Header().Set("Accept-Ranges", "bytes")
	size := entry.SizeBytes
	if span.Length > 0 {
		size = span.Length
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", span.Offset, span.Offset+size-1, entry.SizeBytes))
	}
	w.Header().Set("Content-Length", fmt.Sprint(size))
	if span.Length > 0 {
		w.WriteHeader(206)
	}
	if _, err = io.Copy(w, stream); err != nil {
		panic(http.ErrAbortHandler)
	}
}
func serveSessionPreview(w http.ResponseWriter, r *http.Request, files store.SessionFiles, b store.FileStorageBinding, p string) {
	entry, err := files.Stat(r.Context(), b, p)
	if err != nil {
		sessionFileError(w, err)
		return
	}
	if entry.Kind != store.SessionFileRegular || sessionFilePreviewKind(p) != store.SessionFilePreviewText {
		http.Error(w, "Download required", 415)
		return
	}
	redactor, err := sessionFilePreviewRedactor(r)
	if err != nil {
		sessionFileError(w, err)
		return
	}
	truncated := entry.SizeBytes > store.SessionFilePreviewMaxBytes
	span := store.SessionFileRange{}
	if truncated {
		span.Length = store.SessionFilePreviewMaxBytes
	}
	stream, err := files.Open(r.Context(), b, p, span)
	if err != nil {
		sessionFileError(w, err)
		return
	}
	defer stream.Close()
	data, err := io.ReadAll(io.LimitReader(stream, store.SessionFilePreviewMaxBytes+1))
	closeErr := stream.Close()
	if err != nil || closeErr != nil {
		sessionFileError(w, errors.Join(err, closeErr))
		return
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		http.Error(w, "Download required", 415)
		return
	}
	respondJSON(w, 200, map[string]any{"content": redactor.Redact(string(data)), "truncated": truncated, "entry": stream.Entry})
}

func admitLegacyLocalSessionFiles(r *http.Request, fs *localsession.FileStore, id string) error {
	b, err := fs.GetSessionFileBinding(r.Context(), id)
	if err != nil || b != nil {
		return err
	}
	meta, err := fs.GetSessionMeta(id)
	if err != nil {
		return err
	}
	if meta == nil || !filepath.IsAbs(meta.WorkspaceDir) || !sessionOwnerAllowed(r, meta.UserID) {
		return store.ErrSessionFileUnsupported
	}
	org := "local"
	if p, ok := execution.PrincipalFromContext(r.Context()); ok && p.OrgSlug != "" {
		org = p.OrgSlug
	}
	legacy := store.FileStorageBinding{Version: 1, Adapter: store.LegacyLocalChatV1, BackendID: "local", StorageInstanceID: "legacy", OrgID: org, ResourceScope: store.FileResourceUser, OwnerID: meta.UserID, ResourceID: id, Generation: uuid.NewSHA1(uuid.NameSpaceOID, []byte("legacy-local\x00"+id)).String()}
	_, err = fs.BindSessionFiles(r.Context(), id, legacy)
	return err
}
