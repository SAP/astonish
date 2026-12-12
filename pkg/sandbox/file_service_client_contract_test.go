package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFileServiceMissingTerminal(t *testing.T) {
	raw := json.RawMessage(`{"op":"open"}`)
	g := testFileServiceGrant(raw)
	token, _ := SignFileServiceGrant(bytes.Repeat([]byte("k"), 32), g)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		_, _ = bufio.NewReader(r.Body).ReadBytes('\n')
		_ = writeFileServiceFrame(w, fileServiceData, []byte("data"))
	}))
	defer server.Close()
	_, err := (&FileServiceClient{URL: server.URL}).Do(t.Context(), token, raw, nil, io.Discard, nil)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("missing terminal: %v", err)
	}
}

func TestFileServiceCommitCallbackContract(t *testing.T) {
	for _, mode := range []string{"missing", "repeated", "swallowed-error"} {
		t.Run(mode, func(t *testing.T) {
			raw := json.RawMessage(`{"op":"write"}`)
			g := testFileServiceGrant(raw)
			token, _ := SignFileServiceGrant(bytes.Repeat([]byte("k"), 32), g)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = http.NewResponseController(w).EnableFullDuplex()
				reader := bufio.NewReader(r.Body)
				_, _ = reader.ReadBytes('\n')
				_ = writeFileServiceFrame(w, fileServiceReady, nil)
				_ = http.NewResponseController(w).Flush()
				if line, err := reader.ReadString('\n'); err != nil || line != "commit\n" {
					return
				}
				if mode == "swallowed-error" {
					return
				}
				receipt, _ := json.Marshal(FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: FileServiceDurable})
				_ = writeFileServiceFrame(w, fileServiceTerminal, receipt)
			}))
			defer server.Close()
			barrier := func(f func() error) error {
				if mode == "missing" {
					return nil
				}
				_ = f()
				if mode == "repeated" {
					_ = f()
				}
				return nil
			}
			_, err := (&FileServiceClient{URL: server.URL}).Do(t.Context(), token, raw, nil, nil, barrier)
			if err == nil {
				t.Fatal("invalid callback accepted")
			}
			if mode != "missing" && !errors.Is(err, ErrFileServiceUncertain) {
				t.Fatalf("unknown effects hidden: %v", err)
			}
		})
	}
}

func TestBotServiceUploadCancellationAndShortSource(t *testing.T) {
	for _, mode := range []string{"blocked", "short"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = http.NewResponseController(w).EnableFullDuplex()
				_, _ = io.Copy(io.Discard, r.Body)
			}))
			defer server.Close()
			raw := json.RawMessage(`{"op":"write","size":2}`)
			g := testFileServiceGrant(raw)
			token, _ := SignFileServiceGrant(bytes.Repeat([]byte("k"), 32), g)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var source io.Reader = strings.NewReader("x")
			reader, writer := io.Pipe()
			defer reader.Close()
			defer writer.Close()
			if mode == "blocked" {
				source = reader
			}
			done := make(chan error, 1)
			go func() {
				_, err := (&FileServiceClient{URL: server.URL}).Do(ctx, token, raw, &botServiceUpload{source: source, remaining: 2}, nil, func(f func() error) error { return f() })
				done <- err
			}()
			if mode == "blocked" {
				if _, err := writer.Write([]byte("x")); err != nil {
					t.Fatal(err)
				}
				cancel()
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("incomplete upload accepted")
				}
			case <-time.After(time.Second):
				cancel()
				_ = reader.Close()
				t.Fatal("incomplete upload failed to join promptly")
			}
		})
	}
}

// Even after the envelope is uploaded, mutation admission must remain cancelable.
func TestFileServiceCancellationAfterUploadJoins(t *testing.T) {
	uploaded := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		reader := bufio.NewReader(r.Body)
		_, _ = reader.ReadBytes('\n')
		close(uploaded)
		_, _ = io.Copy(io.Discard, reader)
	}))
	defer server.Close()
	raw := json.RawMessage(`{"op":"write"}`)
	token, _ := SignFileServiceGrant(bytes.Repeat([]byte("k"), 32), testFileServiceGrant(raw))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := (&FileServiceClient{URL: server.URL}).Do(ctx, token, raw, nil, nil, func(f func() error) error { return f() })
		done <- err
	}()
	<-uploaded
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("uploaded mutation failed to close and join on cancellation")
	}
}
