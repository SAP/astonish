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

	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func testFileServiceGrant(raw []byte) FileServiceGrant {
	var q struct {
		Op string `json:"op"`
	}
	_ = json.Unmarshal(raw, &q)
	return FileServiceGrant{Protocol: FileServiceProtocol, Audience: "test-files", Binding: store.FileStorageBinding{Version: 1, Adapter: store.SharedFilesV1, BackendID: "docker", StorageInstanceID: "test-volume", OrgID: "org", ResourceScope: store.FileResourceUser, OwnerID: "alice", ResourceID: uuid.NewString(), Generation: uuid.NewString()}, Namespace: FileServiceSessions, Domain: FileServicePublic, Operation: q.Op, OperationID: uuid.NewString(), RequestDigest: FileServiceRequestDigest(raw), ExpiresAt: time.Now().Add(time.Minute).Unix()}
}
func TestFileServiceHTTPAcceptance(t *testing.T) {
	key := bytes.Repeat([]byte("k"), 32)
	raw := json.RawMessage(`{"op":"write","path":"hello","size":3,"create_only":true}`)
	g := testFileServiceGrant(raw)
	token, err := SignFileServiceGrant(key, g)
	if err != nil {
		t.Fatal(err)
	}
	held := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).EnableFullDuplex(); err != nil {
			t.Error(err)
			return
		}
		var q FileServiceRequest
		reader := bufio.NewReader(r.Body)
		line, e := reader.ReadBytes('\n')
		if e != nil {
			t.Error(e)
			return
		}
		if json.Unmarshal(line, &q) != nil {
			t.Error("envelope")
			return
		}
		if q.Capability != token || !bytes.Equal(q.Request, raw) {
			t.Error("request identity")
		}
		b := make([]byte, 3)
		if _, e = io.ReadFull(reader, b); e != nil || string(b) != "abc" {
			t.Error("body", e)
		}
		_ = writeFileServiceFrame(w, fileServiceReady, nil)
		_ = http.NewResponseController(w).Flush()
		line, e = reader.ReadBytes('\n')
		if e != nil || string(line) != "commit\n" {
			return
		}
		if !held {
			t.Error("approval outside SQL barrier")
		}
		_ = writeFileServiceFrame(w, fileServiceData, []byte("result"))
		receipt := FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: FileServiceDurable}
		b, _ = json.Marshal(receipt)
		_ = writeFileServiceFrame(w, fileServiceTerminal, b)
	}))
	defer server.Close()
	var out bytes.Buffer
	client := FileServiceClient{URL: server.URL}
	receipt, err := client.Do(t.Context(), token, raw, bytes.NewReader([]byte("abc")), &out, func(commit func() error) error { held = true; defer func() { held = false }(); return commit() })
	if err != nil || held || out.String() != "result" || receipt.State != FileServiceDurable {
		t.Fatal(receipt, err, out.String(), held)
	}
	for _, mutation := range []func(*FileServiceGrant){func(g *FileServiceGrant) { g.ExpiresAt = 0 }, func(g *FileServiceGrant) { g.Binding.OwnerID = "../bob" }, func(g *FileServiceGrant) { g.OperationID = "no" }, func(g *FileServiceGrant) { g.Protocol = "old" }} {
		bad := g
		mutation(&bad)
		if _, err := SignFileServiceGrant(key, bad); err == nil {
			t.Fatal("invalid grant accepted")
		}
	}
	if _, err := verifyFileServiceGrant(key, token+"a"); err == nil {
		t.Fatal("forged signature accepted")
	}
}
func TestFileServiceLostTerminal(t *testing.T) {
	raw := json.RawMessage(`{"op":"write"}`)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		reader := bufio.NewReader(r.Body)
		_, _ = reader.ReadBytes('\n')
		_ = writeFileServiceFrame(w, fileServiceReady, nil)
		_ = http.NewResponseController(w).Flush()
		_, _ = reader.ReadBytes('\n')
	}))
	defer s.Close()
	c := FileServiceClient{URL: s.URL}
	held := false
	g := testFileServiceGrant(raw)
	token, signErr := SignFileServiceGrant(bytes.Repeat([]byte("k"), 32), g)
	if signErr != nil {
		t.Fatal(signErr)
	}
	receipt, err := c.Do(context.Background(), token, raw, nil, nil, func(f func() error) error { held = true; defer func() { held = false }(); return f() })
	if !errors.Is(err, ErrFileServiceUncertain) || held || receipt.OperationID != g.OperationID || receipt.RequestDigest != g.RequestDigest || receipt.State != FileServiceUncertain {
		t.Fatal(err, held, receipt)
	}
}
func TestFileServiceFrameBound(t *testing.T) {
	var b bytes.Buffer
	if writeFileServiceFrame(&b, fileServiceData, make([]byte, fileServiceMaxFrame+1)) == nil {
		t.Fatal("unbounded frame")
	}
	if err := writeFileServiceFrame(&b, fileServiceData, []byte("WORKSPACE_READY\n")); err != nil {
		t.Fatal(err)
	}
	kind, p, err := readFileServiceFrame(&b)
	if err != nil || kind != fileServiceData || string(p) != "WORKSPACE_READY\n" {
		t.Fatal(kind, string(p), err)
	}
}

func TestFileServiceReconcileExactIdentity(t *testing.T) {
	raw := json.RawMessage(`{"op":"receipt","original_digest":"` + FileServiceRequestDigest([]byte("original")) + `"}`)
	g := testFileServiceGrant(raw)
	g.Domain = FileServiceReceipts
	token, err := SignFileServiceGrant(bytes.Repeat([]byte("k"), 32), g)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"exact", "foreign-operation", "foreign-digest", "started", "trailing", "oversized"} {
		t.Run(state, func(t *testing.T) {
			r := FileServiceReceipt{OperationID: g.OperationID, RequestDigest: FileServiceRequestDigest([]byte("original")), State: FileServiceDurable}
			if state == "foreign-operation" {
				r.OperationID = uuid.NewString()
			}
			if state == "foreign-digest" {
				r.RequestDigest = FileServiceRequestDigest([]byte("other"))
			}
			if state == "started" {
				r.State = FileServiceStarted
			}
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(r)
				if state == "trailing" {
					_, _ = io.WriteString(w, `{}`)
				}
				if state == "oversized" {
					_, _ = w.Write(bytes.Repeat([]byte(" "), 4097))
				}
			}))
			defer s.Close()
			c := FileServiceClient{URL: s.URL}
			_, e := c.Reconcile(t.Context(), token, raw)
			if state == "exact" && e != nil {
				t.Fatal(e)
			}
			if state != "exact" && !errors.Is(e, ErrFileServiceUncertain) {
				t.Fatal(e)
			}
		})
	}
}
func TestFileServicePrivateNamespace(t *testing.T) {
	g := testFileServiceGrant([]byte(`{"op":"ensure"}`))
	g.Namespace = FileServiceIntake
	if validateFileServiceOperation(g, []byte(`{"op":"ensure"}`)) == nil {
		t.Fatal("public intake allowed")
	}
	g.Domain = FileServiceContent
	if err := validateFileServiceOperation(g, []byte(`{"op":"ensure"}`)); err != nil {
		t.Fatal(err)
	}
	for _, namespace := range []FileServiceNamespace{FileServiceIntake, FileServiceTemplates} {
		g.Namespace, g.Domain, g.Operation = namespace, FileServiceArchive, "purge"
		if err := validateFileServiceOperation(g, []byte(`{"op":"purge"}`)); err != nil {
			t.Fatal("private resource purge denied", err)
		}
		g.Operation = "export"
		if validateFileServiceOperation(g, []byte(`{"op":"export"}`)) == nil {
			t.Fatal("private namespace public archive export allowed")
		}
	}
}

func TestFileServiceEnvelopeBounds(t *testing.T) {
	line := append(bytes.Repeat([]byte(" "), 70000), '\n')
	got, err := fileServiceEnvelope(bufio.NewReaderSize(bytes.NewReader(line), 4096))
	if err != nil || !bytes.Equal(got, line) {
		t.Fatal(len(got), err)
	}
	_, err = fileServiceEnvelope(bufio.NewReader(bytes.NewReader(bytes.Repeat([]byte("x"), (32<<20)+1))))
	if err == nil {
		t.Fatal("unbounded metadata accepted")
	}
}

func TestFileServicePurgeProbeAbsence(t *testing.T) {
	key := bytes.Repeat([]byte("k"), 32)
	original := json.RawMessage(`{"binding":"` + strings.Repeat("a", 64) + `","op":"purge"}`)
	query, _ := json.Marshal(map[string]any{"op": "receipt", "original_request": original, "original_digest": FileServiceRequestDigest(original)})
	g := testFileServiceGrant(query)
	g.Domain, g.Operation = FileServiceReceipts, "receipt"
	g.OperationID = purgeOperationID(g, FileServiceRequestDigest(original))
	for _, state := range []string{FileServiceNotSubmitted, FileServiceStarted, FileServiceApproved, FileServiceFailed, FileServiceUncertain, "unknown"} {
		t.Run(state, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(FileServiceReceipt{OperationID: g.OperationID, RequestDigest: FileServiceRequestDigest(original), State: state})
			}))
			defer server.Close()
			c := &FileServiceClient{URL: server.URL}
			token, err := SignFileServiceGrant(key, g)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = c.Reconcile(t.Context(), token, query); !errors.Is(err, ErrFileServiceUncertain) {
				t.Fatal("ordinary reconcile opened absence", err)
			}
			_, err = c.ProbePurge(t.Context(), token, query)
			if state == FileServiceNotSubmitted {
				if !errors.Is(err, ErrFileServiceNotSubmitted) {
					t.Fatal(err)
				}
				foreign := g
				foreign.OperationID = uuid.NewString()
				token, _ = SignFileServiceGrant(key, foreign)
				if _, err = c.ProbePurge(t.Context(), token, query); !errors.Is(err, ErrFileServiceUncertain) {
					t.Fatal("foreign probe accepted", err)
				}
			} else if !errors.Is(err, ErrFileServiceUncertain) {
				t.Fatal("nonabsence probe opened", err)
			}
		})
	}
}
