package sandbox

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
)

// FileServiceClient does not retry requests. BeforeCommit must synchronously hold
// its SQL authorization/CAS transaction until commit returns, including terminal
// validation and response closure. Callers must not enter SQL again from Output.
type FileServiceClient struct {
	URL  string
	HTTP *http.Client
}

func (c *FileServiceClient) Do(ctx context.Context, capability string, request json.RawMessage, body io.Reader, output io.Writer, beforeCommit BotHomeWorkspaceCommitBarrier) (FileServiceReceipt, error) {
	var receipt FileServiceReceipt
	// Decode only to pin terminal identity; the server verifies the signature.
	var expected FileServiceGrant
	part, _, _ := strings.Cut(capability, ".")
	grantBytes, _ := base64.RawURLEncoding.DecodeString(part)
	_ = json.Unmarshal(grantBytes, &expected)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var approved atomic.Bool
	pr, pw := io.Pipe()
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(c.URL, "/")+"/v1/operation", pr)
	if err != nil {
		pr.Close()
		pw.Close()
		return receipt, err
	}
	req.Header.Set("Content-Type", "application/vnd.astonish.files-v1")
	// The duplex body reaches EOF only after the terminal frame. An HTTP/1
	// connection must not be reused across that interval: net/http would
	// otherwise read the next request while the handler's body is unfinished.
	req.Close = true
	sent := make(chan error, 1)
	uploadDone := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		// Upload completion is not operation completion: commit control may keep
		// this pipe open. Cancellation must still release net/http's body writer.
		<-ctx.Done()
		pw.CloseWithError(ctx.Err())
		select {
		case <-uploadDone:
			return
		default:
		}
		// Interrupt a source only while it is still being read.
		if closer, ok := body.(io.Closer); ok {
			_ = closer.Close()
		}
	}()
	defer func() { cancel(); <-watchDone; <-uploadDone }()
	go func() {
		defer close(uploadDone)
		e := json.NewEncoder(pw).Encode(FileServiceRequest{Capability: capability, Request: request})
		if e == nil && body != nil {
			_, e = io.Copy(pw, body)
		}
		sent <- e
		// Only authorized mutations need subsequent READY/commit exchanges.
		// Reads must send EOF now, including on small errors/non-200 responses.
		if e != nil || beforeCommit == nil {
			pw.CloseWithError(e)
		}
	}()
	defer pr.Close()
	defer pw.Close()
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		cancel()
		pw.CloseWithError(err)
		<-sent
		return receipt, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		cancel()
		pw.CloseWithError(ErrFileServiceDenied)
		<-sent
		if resp.StatusCode == 409 {
			return receipt, ErrFileServiceReplay
		}
		return receipt, ErrFileServiceDenied
	}
	if e := <-sent; e != nil {
		return receipt, e
	}
	if output == nil {
		output = io.Discard
	}
	var metadata []byte
	metadataDone := expected.Domain != FileServicePublic && expected.Domain != FileServiceContent
	var metadataErr error
	var consume func() error
	consume = func() (result error) {
		defer func() { result = errors.Join(result, metadataErr) }()
		for {
			kind, b, e := readFileServiceFrame(resp.Body)
			if e != nil {
				if e == io.EOF {
					return io.ErrUnexpectedEOF // A stream is successful only after its terminal receipt.
				}
				return e
			}
			switch kind {
			case fileServiceData:
				// Inspect only the first bounded metadata line, never binary body
				// bytes. Preserve its typed error even when the terminal also fails.
				if !metadataDone {
					part, _, complete := bytes.Cut(b, []byte{'\n'})
					if len(metadata)+len(part) > fileServiceMaxFrame {
						metadataDone = true
					} else {
						metadata = append(metadata, part...)
						if complete {
							metadataDone = true
							var value any
							metadataErr = DecodeBotHomeFileLine(metadata, &value)
						}
					}
				}
				if _, e = output.Write(b); e != nil {
					return e
				}
			case fileServiceReady:
				if len(b) != 0 {
					return errors.New("invalid READY")
				}
				if beforeCommit == nil {
					return ErrFileServiceDenied
				}
				if approved.Load() {
					if e = ctx.Err(); e != nil {
						return e
					}
					if _, e = io.WriteString(pw, "commit\n"); e != nil {
						return e
					}
					continue
				}
				var mu sync.Mutex
				closed, calls := false, 0
				var commitErr error
				barrierErr := beforeCommit(func() error {
					mu.Lock()
					defer mu.Unlock()
					calls++
					if closed || calls != 1 {
						return ErrFileServiceDenied
					}
					if e := ctx.Err(); e != nil {
						commitErr = e
						return e
					}
					approved.Store(true)
					if _, commitErr = io.WriteString(pw, "commit\n"); commitErr == nil {
						commitErr = consume()
					}
					return commitErr
				})
				mu.Lock()
				closed = true
				if calls != 1 {
					barrierErr = errors.Join(barrierErr, ErrFileServiceDenied)
				}
				barrierErr = errors.Join(barrierErr, commitErr)
				mu.Unlock()
				return barrierErr
			case fileServiceTerminal:
				if json.Unmarshal(b, &receipt) != nil || receipt.RequestDigest != FileServiceRequestDigest(request) || receipt.OperationID == "" || receipt.OperationID != expected.OperationID {
					return errors.New("invalid terminal receipt")
				}
				if receipt.State != FileServiceDurable {
					if receipt.State == FileServiceUncertain {
						return ErrFileServiceUncertain
					}
					return errors.New("file operation failed")
				}
				// EOF is part of the commit interval, never trust a terminal prefix alone.
				if e = pw.Close(); e != nil {
					return e
				}
				var extra [1]byte
				n, e := resp.Body.Read(extra[:])
				if n != 0 || e != io.EOF {
					return errors.New("terminal not closed")
				}
				return resp.Body.Close()
			default:
				return errors.New("invalid file frame")
			}
		}
	}
	err = consume()
	if err != nil && approved.Load() {
		receipt = FileServiceReceipt{OperationID: expected.OperationID, RequestDigest: FileServiceRequestDigest(request), State: FileServiceUncertain}
		err = errors.Join(ErrFileServiceUncertain, err)
	}
	return receipt, err
}

// Reconcile reads the original operation receipt without resubmitting its body.
// Missing/started/approved receipts are uncertainty, never permission to replay.
func (c *FileServiceClient) Reconcile(ctx context.Context, capability string, request json.RawMessage) (FileServiceReceipt, error) {
	return c.reconcile(ctx, capability, request, false)
}

// ProbePurge accepts explicit never-submitted proof only for a canonical purge.
func (c *FileServiceClient) ProbePurge(ctx context.Context, capability string, request json.RawMessage) (FileServiceReceipt, error) {
	return c.reconcile(ctx, capability, request, true)
}

func (c *FileServiceClient) reconcile(ctx context.Context, capability string, request json.RawMessage, probe bool) (FileServiceReceipt, error) {
	var result FileServiceReceipt
	b, _ := json.Marshal(FileServiceRequest{Capability: capability, Request: request})
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(c.URL, "/")+"/v1/operation", bytes.NewReader(append(b, '\n')))
	if err != nil {
		return result, err
	}
	// Same one-operation-per-connection rule as Do: never reuse a duplex
	// file-service connection for a following request.
	req.Close = true
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return result, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return result, ErrFileServiceUncertain
	}
	var expected FileServiceGrant
	part, _, _ := strings.Cut(capability, ".")
	grantBytes, _ := base64.RawURLEncoding.DecodeString(part)
	_ = json.Unmarshal(grantBytes, &expected)
	var query struct {
		OriginalDigest string `json:"original_digest"`
	}
	if json.Unmarshal(request, &query) != nil || expected.Domain != FileServiceReceipts || expected.Operation != "receipt" || expected.RequestDigest != FileServiceRequestDigest(request) {
		return result, ErrFileServiceDenied
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil || len(raw) > 4096 {
		return result, errors.Join(ErrFileServiceUncertain, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if err = decoder.Decode(&result); err != nil {
		return result, errors.Join(ErrFileServiceUncertain, err)
	}
	var trailing any
	if err = decoder.Decode(&trailing); err != io.EOF {
		return result, ErrFileServiceUncertain
	}
	if err = resp.Body.Close(); err != nil {
		return result, errors.Join(ErrFileServiceUncertain, err)
	}
	if result.OperationID == expected.OperationID && result.RequestDigest == query.OriginalDigest && result.State == FileServiceNotSubmitted && probe && validPurgeProbe(expected, request) {
		return result, ErrFileServiceNotSubmitted
	}
	if result.OperationID != expected.OperationID || result.RequestDigest != query.OriginalDigest || result.State != FileServiceDurable {
		return result, ErrFileServiceUncertain
	}
	return result, nil
}
