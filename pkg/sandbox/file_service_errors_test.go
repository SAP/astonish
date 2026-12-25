package sandbox

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/store"
)

func TestFileServiceTypedErrorWithFailedTerminal(t *testing.T) {
	for _, code := range []BotHomeFileErrorCode{BotHomeFileNotFound, BotHomeFileForbidden, BotHomeFileConflict} {
		t.Run(string(code), func(t *testing.T) {
			raw := json.RawMessage(`{"op":"stat","path":"x"}`)
			g := testFileServiceGrant(raw)
			token, _ := SignFileServiceGrant(bytes.Repeat([]byte("k"), 32), g)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = http.NewResponseController(w).EnableFullDuplex()
				_, _ = bufio.NewReader(r.Body).ReadBytes('\n')
				wire, _ := json.Marshal(map[string]any{"error": BotHomeFileError{Code: code}})
				// The metadata line may straddle transport frames.
				_ = writeFileServiceFrame(w, fileServiceData, wire[:5])
				_ = writeFileServiceFrame(w, fileServiceData, append(wire[5:], '\n'))
				terminal, _ := json.Marshal(FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: FileServiceFailed})
				_ = writeFileServiceFrame(w, fileServiceTerminal, terminal)
			}))
			defer server.Close()
			_, err := (&FileServiceClient{URL: server.URL}).Do(t.Context(), token, raw, nil, io.Discard, nil)
			want := map[BotHomeFileErrorCode]error{BotHomeFileNotFound: store.ErrSessionFileNotFound, BotHomeFileForbidden: store.ErrSessionFileForbidden, BotHomeFileConflict: store.ErrSessionFileConflict}[code]
			if !errors.Is(err, want) || !strings.Contains(err.Error(), "file operation failed") {
				t.Fatalf("lost typed or terminal error: %v", err)
			}
		})
	}
}
