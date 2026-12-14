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
			want := map[BotHomeFileErrorCode]error{BotHomeFileNotFound: store.ErrBotNotFound, BotHomeFileForbidden: store.ErrBotForbidden, BotHomeFileConflict: store.ErrBotConflict}[code]
			if !errors.Is(err, want) || !strings.Contains(err.Error(), "file operation failed") {
				t.Fatalf("lost typed or terminal error: %v", err)
			}
		})
	}
}

func TestBotFileServiceCanonicalRequestPaths(t *testing.T) {
	for _, op := range []string{"list", "stat", "open", "write", "snapshot"} {
		for _, path := range []string{"", "../private", "/etc/passwd", "a//b", "a/./b", "a/../b", "a\\b", "a\x00b", "a\tb"} {
			if !errors.Is(validateBotFileServiceRequest(FileServicePublic, map[string]any{"op": op, "path": path}), store.ErrBotInvalid) {
				t.Fatalf("%s accepted %q", op, path)
			}
		}
		err := validateBotFileServiceRequest(FileServicePublic, map[string]any{"op": op, "path": "."})
		if (op == "list") != (err == nil) {
			t.Fatalf("root alias %s: %v", op, err)
		}
	}
	for _, after := range []string{"../foreign", "a/b", ".", "a//b"} {
		if !errors.Is(validateBotFileServiceRequest(FileServicePublic, map[string]any{"op": "list", "path": ".", "after": after}), store.ErrBotInvalid) {
			t.Fatalf("accepted cursor %q", after)
		}
	}
}
