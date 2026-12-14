//go:build linux

package sandbox

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
)

type fileServiceHTTPErrorLog struct{ t *testing.T }

func (l fileServiceHTTPErrorLog) Write(p []byte) (int, error) {
	l.t.Errorf("unexpected HTTP server error: %s", p)
	return len(p), nil
}

// A duplex response can finish before the chunked request's EOF. Exercise the
// production client and handler with real HTTP, without a purge audit wrapper.
// Recovered net/http panics must fail this test, not merely print beside PASS.
func TestFileServiceLinuxFullDuplexRequestLifecycle(t *testing.T) {
	key := bytes.Repeat([]byte("k"), 32)
	s, err := NewFileService(FileServiceConfig{Root: t.TempDir(), StorageInstanceID: "test-volume", Audience: "test-files", SigningKey: key})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.Close {
			t.Error("unfinished duplex request allowed HTTP/1 keep-alive reuse")
		}
		s.ServeHTTP(w, r)
	}))
	server.Config.ErrorLog = log.New(fileServiceHTTPErrorLog{t}, "", 0)
	server.Start()
	defer server.Close()
	httpClient := server.Client()
	httpClient.Timeout = 5 * time.Second
	client := FileServiceClient{URL: server.URL, HTTP: httpClient}
	g := testFileServiceGrant([]byte(`{"op":"ensure"}`))
	for range 30 {
		g.OperationID = uuid.NewString()
		token, err := SignFileServiceGrant(key, g)
		if err != nil {
			t.Fatal(err)
		}
		// Keep the request pipe open until terminal, just as an authorized
		// mutation does. An eager drain would deadlock the exchange.
		receipt, err := client.Do(t.Context(), token, json.RawMessage(`{"op":"ensure"}`), nil, io.Discard, func(commit func() error) error { return commit() })
		if err != nil || receipt.OperationID != g.OperationID || receipt.State != FileServiceDurable {
			t.Fatal(receipt, err)
		}
	}
}
