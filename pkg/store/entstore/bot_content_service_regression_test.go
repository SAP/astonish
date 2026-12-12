package entstore

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// Regression for the production denial: put must not precede initialization of
// the exact private generation. The mock also checks the authenticated namespace.
func TestBotServiceContentInitializesExactPrivateGeneration(t *testing.T) {
	key := bytes.Repeat([]byte("k"), 32)
	scope := store.BotContentScope{OrgID: "org", TeamID: "team", OwnerID: uuid.NewString(), IntakeID: uuid.New()}
	var grants []sandbox.FileServiceGrant
	held := false
	frame := func(w io.Writer, kind byte, data []byte) {
		header := make([]byte, 5)
		header[0] = kind
		binary.BigEndian.PutUint32(header[1:], uint32(len(data)))
		_, _ = w.Write(header)
		_, _ = w.Write(data)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		in := bufio.NewReader(r.Body)
		line, _ := in.ReadBytes('\n')
		var request sandbox.FileServiceRequest
		if err := json.Unmarshal(line, &request); err != nil {
			t.Error(err)
			return
		}
		g := grants[len(grants)-1]
		if g.Namespace != sandbox.FileServiceIntake || g.Domain != sandbox.FileServiceContent || g.Binding.ResourceID != scope.IntakeID.String() {
			t.Error("wrong private resource")
		}
		if g.Operation == "ensure" {
			frame(w, 1, []byte("{\"ready\":true}\n"))
		} else {
			if len(grants) != 2 || grants[0].Binding != g.Binding || grants[0].Operation != "ensure" {
				t.Error("put before exact initialization")
			}
			body := make([]byte, 3)
			_, _ = io.ReadFull(in, body)
			frame(w, 2, nil)
			_ = http.NewResponseController(w).Flush()
			decision, _ := in.ReadString('\n')
			if decision != "commit\n" || !held {
				t.Error("unfenced commit")
			}
			frame(w, 1, []byte(`{"path":"content-v1/document-1-0123456789abcdef0123456789abcdef","size_bytes":3,"sha256":"`+strings.Repeat("a", 64)+`"}`+"\n"))
		}
		receipt, _ := json.Marshal(sandbox.FileServiceReceipt{OperationID: g.OperationID, RequestDigest: g.RequestDigest, State: sandbox.FileServiceDurable})
		frame(w, 3, receipt)
	}))
	defer server.Close()
	d, err := newBotServiceContent(context.Background(), scope, &sandbox.FileServiceClient{URL: server.URL}, "instance", "audience", func(g sandbox.FileServiceGrant) (string, error) {
		grants = append(grants, g)
		return sandbox.SignFileServiceGrant(key, g)
	})
	if err != nil {
		t.Fatal(err)
	}
	ref, err := d.Put(context.Background(), store.BotContentIntake, 1, 3, strings.NewReader("abc"), func(commit func() error) error { held = true; defer func() { held = false }(); return commit() })
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = serviceContentKey(*ref); err != nil {
		t.Fatal(err)
	}
	if err = validateBotBackupObject(botBackupObject{Ref: *ref, Codec: botBackupLeaf}); err != nil {
		t.Fatal(err)
	}
	bad := *ref
	bad.Key = strings.Replace(bad.Key, "document-1-", "document-2-", 1)
	if _, _, err = serviceContentKey(bad); err == nil {
		t.Fatal("revision mismatch accepted")
	}
}
