package docker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
)

func TestHomeFileTransactionSessionTransport(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		t.Run(fmt.Sprint(scoped), func(t *testing.T) {
			dir := t.TempDir()
			trace := filepath.Join(dir, "trace")
			if err := os.WriteFile(trace, nil, 0600); err != nil {
				t.Fatal(err)
			}
			runtime := filepath.Join(dir, "runtime")
			// Preserve argv boundaries and fail every invocation, including inspections.
			script := fmt.Sprintf("#!/bin/sh\n{ printf 'runtime\\000'; printf '%%s\\000' \"$@\"; } >> %q\nexit 91\n", trace)
			if err := os.WriteFile(runtime, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			c, key := sharedHomeTestConfig()
			db := &DockerBackend{cfg: Config{ContainerRuntimePath: runtime, UppersDir: dir}}
			client := &sandbox.FileServiceClient{HTTP: &http.Client{Timeout: 5 * time.Second}}
			b := sharedHomeTestBinding(t, db, client)
			expectedBinding, err := db.botStorage.Binding(b)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.BindBotHomeSession(b, sharedHomeTestSession); err != nil {
				t.Fatal(err)
			}
			if err := db.writeSessionMetadata(newDockerSessionMetadata(sandbox.SessionSpec{SessionID: sharedHomeTestSession, BotHome: b, TemplateID: "tools", LayerChain: []string{"@base", "tools"}, Image: "test"})); err != nil {
				t.Fatal(err)
			}

			var mu sync.Mutex
			var grants []sandbox.FileServiceGrant
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				deny := func(err error) {
					t.Errorf("file service request rejected: %v", err)
					http.Error(w, "denied", http.StatusForbidden)
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/operation" || r.URL.RawQuery != "" || r.URL.ForceQuery {
					deny(fmt.Errorf("unexpected endpoint: %s %s", r.Method, r.URL))
					return
				}
				reader := bufio.NewReader(http.MaxBytesReader(w, r.Body, 16<<10))
				line, err := reader.ReadBytes('\n')
				if err != nil {
					deny(err)
					return
				}
				var envelope sandbox.FileServiceRequest
				decoder := json.NewDecoder(bytes.NewReader(line))
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(&envelope); err != nil {
					deny(err)
					return
				}
				if err := decoder.Decode(new(any)); err != io.EOF {
					deny(fmt.Errorf("extra envelope data: %v", err))
					return
				}
				if _, err := reader.ReadByte(); err != io.EOF {
					deny(fmt.Errorf("extra request body: %v", err))
					return
				}
				segment, _, ok := strings.Cut(envelope.Capability, ".")
				raw, err := base64.RawURLEncoding.DecodeString(segment)
				if !ok || err != nil {
					deny(fmt.Errorf("invalid capability: %v", err))
					return
				}
				var g sandbox.FileServiceGrant
				if err := json.Unmarshal(raw, &g); err != nil {
					deny(err)
					return
				}
				signed, err := sandbox.SignFileServiceGrant(key, g)
				if err != nil || !hmac.Equal([]byte(signed), []byte(envelope.Capability)) {
					deny(fmt.Errorf("invalid signature: %v", err))
					return
				}
				if g.Protocol != sandbox.FileServiceProtocol || g.Audience != c.Audience || g.Binding != *expectedBinding || g.Namespace != sandbox.FileServiceSessions || g.Domain != sandbox.FileServicePublic || g.Operation != "list" || g.RequestDigest != sandbox.FileServiceRequestDigest(envelope.Request) {
					deny(fmt.Errorf("unexpected grant: %+v", g))
					return
				}
				var q map[string]any
				if err := json.Unmarshal(envelope.Request, &q); err != nil {
					deny(err)
					return
				}
				want := map[string]any{"op": "list", "path": ".", "after": "", "limit": float64(10), "binding": b.Scope.Key()}
				if !reflect.DeepEqual(q, want) {
					deny(fmt.Errorf("unexpected list request: %s", envelope.Request))
					return
				}
				mu.Lock()
				grants = append(grants, g)
				mu.Unlock()
				terminal, err := json.Marshal(sandbox.FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: sandbox.FileServiceDurable})
				if err != nil {
					deny(err)
					return
				}
				writeFrame := func(kind byte, payload []byte) error {
					var header [5]byte
					header[0] = kind
					binary.BigEndian.PutUint32(header[1:], uint32(len(payload)))
					frame := append(header[:], payload...)
					n, err := w.Write(frame)
					if err == nil && n != len(frame) {
						err = io.ErrShortWrite
					}
					return err
				}
				if err := writeFrame(1, []byte("{\"entries\":[]}\n")); err != nil {
					t.Errorf("write data frame: %v", err)
					return
				}
				if err := writeFrame(3, terminal); err != nil {
					t.Errorf("write durable terminal: %v", err)
				}
			}))
			server.Config.ReadTimeout = 5 * time.Second
			server.Config.WriteTimeout = 5 * time.Second
			server.Start()
			t.Cleanup(server.Close)
			client.URL = server.URL

			ctx := context.Context(t.Context())
			end := func() error { return nil }
			if scoped {
				ctx, end = sandbox.WithBotHomeFileOperation(ctx)
			}
			for i := 0; i < 3; i++ {
				page, err := db.ListBotHomeFiles(ctx, b, ".", "", 10)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(page, &store.BotFilePage{Entries: []store.BotFileEntry{}}) {
					t.Fatalf("list %d returned nonempty or nil page: %+v", i, page)
				}
			}
			checkRequests := func() {
				t.Helper()
				mu.Lock()
				defer mu.Unlock()
				if len(grants) != 3 {
					t.Fatalf("list requests = %d, want 3", len(grants))
				}
				ids := make(map[string]bool)
				for _, g := range grants {
					if g.Binding != *expectedBinding || ids[g.OperationID] {
						t.Fatalf("binding changed or operation ID reused: %+v", g)
					}
					ids[g.OperationID] = true
				}
			}
			checkRequests()
			if err := end(); err != nil {
				t.Fatal(err)
			}
			checkRequests()
			raw, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			if len(raw) != 0 {
				t.Fatalf("file operations or end invoked runtime: %q", raw)
			}
		})
	}
}
