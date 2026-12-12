package sandbox

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"
)

type FileServiceConfig struct {
	Root              string
	StorageInstanceID string
	Audience          string
	SigningKey        []byte
	// ProtectedOwner is "uid:gid" of the protected hierarchy; empty = 0:0.
	ProtectedOwner string
}
type FileService struct {
	config FileServiceConfig
	root   *os.File
}

func NewFileService(c FileServiceConfig) (*FileService, error) {
	if len(c.SigningKey) < 32 || c.Root == "" || c.StorageInstanceID == "" || c.Audience == "" {
		return nil, ErrFileServiceDenied
	}
	owner, err := ParseFileServiceProtectedOwner(c.ProtectedOwner)
	if err != nil {
		return nil, err
	}
	setProtectedOwner(owner)
	root, err := openFileServiceRoot(c.Root)
	if err != nil {
		return nil, err
	}
	c.SigningKey = bytes.Clone(c.SigningKey)
	return &FileService{config: c, root: root}, nil
}
func (s *FileService) Close() error { return s.root.Close() }
func (s *FileService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" || r.URL.Path != "/v1/operation" {
		http.NotFound(w, r)
		return
	}
	rc := http.NewResponseController(w)
	// One operation per connection on every path, including early denials:
	// a duplex request body may still be unread when the handler returns, so
	// net/http must never keep the connection alive and read a next request
	// concurrently with the unfinished body.
	w.Header().Set("Connection", "close")
	if err := rc.EnableFullDuplex(); err != nil {
		http.Error(w, "full duplex required", http.StatusHTTPVersionNotSupported)
		return
	}
	_ = rc.SetReadDeadline(time.Now().Add(5 * time.Minute))
	_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Minute))
	in := bufio.NewReaderSize(r.Body, fileServiceMaxFrame)
	line, err := fileServiceEnvelope(in)
	if err != nil {
		http.Error(w, "invalid envelope", 400)
		return
	}
	var q FileServiceRequest
	if json.Unmarshal(line, &q) != nil {
		http.Error(w, "invalid envelope", 400)
		return
	}
	g, err := verifyFileServiceGrant(s.config.SigningKey, q.Capability)
	if err != nil || g.Audience != s.config.Audience || g.Binding.StorageInstanceID != s.config.StorageInstanceID || FileServiceRequestDigest(q.Request) != g.RequestDigest {
		http.Error(w, "denied", 403)
		return
	}
	if err = validateFileServiceOperation(g, q.Request); err != nil {
		http.Error(w, "denied", 403)
		return
	}
	roots, err := openFileServiceRoots(s.root, g, g.Operation == "ensure")
	if err != nil {
		slog.Warn("file service resource unavailable", "operation", g.Operation, "domain", g.Domain, "error", err)
		http.Error(w, "resource unavailable", 403)
		return
	}
	defer roots.Close()
	if g.Domain == FileServiceReceipts {
		var query struct {
			OriginalDigest string `json:"original_digest"`
		}
		_ = json.Unmarshal(q.Request, &query)
		receipt, e := roots.receipt(g.OperationID)
		if errors.Is(e, os.ErrNotExist) && validPurgeProbe(g, q.Request) {
			// Platform-specific descriptor probe: ordinary receipt absence stays closed.
			if probe, ok := any(roots).(interface{ purgeNotSubmitted(FileServiceGrant) bool }); ok && probe.purgeNotSubmitted(g) {
				_ = json.NewEncoder(w).Encode(FileServiceReceipt{OperationID: g.OperationID, RequestDigest: query.OriginalDigest, State: FileServiceNotSubmitted})
				return
			}
		}
		if e != nil || receipt.RequestDigest != query.OriginalDigest {
			http.Error(w, "receipt unavailable", 404)
			return
		}
		_ = json.NewEncoder(w).Encode(receipt)
		return
	}
	if err = roots.begin(g); err != nil {
		http.Error(w, "operation already submitted", 409)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.astonish.files-v1")
	// The terminal frame precedes request EOF in the commit exchange. Never
	// let HTTP/1 keep-alive read a following request on this connection.
	w.Header().Set("Connection", "close")
	w.WriteHeader(200)
	_ = rc.Flush()
	out := &fileServiceOutput{w: w, flush: rc.Flush, roots: roots, grant: g}
	if g.Operation == "ensure" {
		err = nil
	} else if g.Operation == "stage_inventory" {
		err = stageInventory(s.root, g, out)
	} else {
		err = runFileServiceEngine(g, roots, io.MultiReader(bytes.NewReader(append(bytes.Clone(q.Request), '\n')), in), out)
	}
	state := FileServiceDurable
	if err != nil {
		state = FileServiceFailed
		if out.approved {
			state = FileServiceUncertain
		}
		// Operators need the cause; capabilities and file bytes are never logged.
		slog.Warn("file service operation failed", "operation", g.Operation, "domain", g.Domain, "approved", out.approved, "error", err)
	}
	receipt := FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: state}
	if e := roots.save(receipt); e != nil {
		slog.Warn("file service receipt not saved", "operation", g.Operation, "domain", g.Domain, "error", errors.Join(err, e))
		receipt.State = FileServiceUncertain
	}
	b, _ := json.Marshal(receipt)
	_ = writeFileServiceFrame(w, fileServiceTerminal, b)
	_ = rc.Flush()
}
func validateFileServiceOperation(g FileServiceGrant, raw []byte) error {
	var q struct {
		Op       string `json:"op"`
		Private  bool   `json:"private"`
		Expected string `json:"expected"`
		Binding  string `json:"binding"`
	}
	if json.Unmarshal(raw, &q) != nil || q.Op != g.Operation {
		return ErrFileServiceDenied
	}
	if g.Namespace != FileServiceSessions && g.Domain != FileServiceContent && g.Domain != FileServiceReceipts && !(g.Domain == FileServiceArchive && q.Op == "purge") {
		return ErrFileServiceDenied
	}
	switch g.Domain {
	case FileServiceReceipts:
		if q.Op == "receipt" {
			return nil
		}
	case FileServicePublic:
		if q.Private {
			return ErrFileServiceDenied
		}
		switch q.Op {
		case "ensure", "list", "stat", "open", "write", "snapshot":
			return nil
		}
	case FileServiceContent:
		switch q.Op {
		case "stage_inventory":
			if g.Binding.BackendID == "private-content" && g.Namespace == FileServiceSessions {
				return nil
			}
		case "ensure", "put", "gc_content", "gc_content_begin":
			return nil
		case "open", "stat":
			if q.Private {
				return nil
			}
		}
	case FileServiceWorkspace:
		if q.Op != workspaceScript && IsCompiledWorkspaceOperation(q.Op) {
			return nil
		}
	case FileServiceArchive:
		if q.Op == "export" || q.Op == "restore" || q.Op == "purge" {
			return nil
		}
	}
	return ErrFileServiceDenied
}

type fileServiceOutput struct {
	w        io.Writer
	flush    func() error
	roots    *fileServiceRoots
	grant    FileServiceGrant
	approved bool
}

func (o *fileServiceOutput) Ready() error {
	if err := o.roots.save(FileServiceReceipt{OperationID: o.grant.OperationID, RequestDigest: o.grant.RequestDigest, State: FileServiceApproved}); err != nil {
		return err
	}
	o.approved = true
	if err := writeFileServiceFrame(o.w, fileServiceReady, nil); err != nil {
		return err
	}
	return o.flush()
}

func (o *fileServiceOutput) Write(p []byte) (int, error) {
	for rest := p; len(rest) > 0; {
		n := min(len(rest), fileServiceMaxFrame)
		if err := writeFileServiceFrame(o.w, fileServiceData, rest[:n]); err != nil {
			return 0, err
		}
		rest = rest[n:]
	}
	if err := o.flush(); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Only the bounded JSON metadata envelope is buffered. File/archive bodies remain streaming.
func fileServiceEnvelope(in *bufio.Reader) ([]byte, error) {
	const limit = 32 << 20
	var line []byte
	for {
		part, err := in.ReadSlice('\n')
		if len(part) > limit-len(line) {
			return nil, errors.New("file request envelope quota")
		}
		line = append(line, part...)
		if err == bufio.ErrBufferFull {
			continue
		}
		return line, err
	}
}
