package docker

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

func TestSharedBotBindingAndSourceRestore(t *testing.T) {
	service := &sandbox.BotFileService{Client: &sandbox.FileServiceClient{}, StorageInstanceID: "files-test", Backend: sandbox.BackendKindDocker}
	db := &DockerBackend{botStorage: service}
	scope := sandbox.BotHomeScope{UserID: uuid.NewString(), BotID: uuid.NewString()}
	session := uuid.NewString()
	source, err := service.NewSessionBinding(scope, session, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.BindBotHomeSession(source, session); err != nil {
		t.Fatal(err)
	}
	foreign := source.Clone()
	foreign.Scope.UserID = uuid.NewString()
	if err = db.BindBotHomeSession(foreign, session); err == nil {
		t.Fatal("foreign scope accepted")
	}
	sentinel := errors.New("journal failed")
	var target *sandbox.BotHomeBinding
	_, err = db.CreateBotHomeRestoreTargetFromSourceJournaled(context.Background(), source, func(h *sandbox.BotHomeBinding) error { target = h; return sentinel })
	if !errors.Is(err, sentinel) || target == nil {
		t.Fatal(target, err)
	}
	a, _ := service.Binding(source)
	b, err := service.Binding(target)
	if err != nil || b.ResourceID != session || b.Generation == a.Generation || target.Ref == source.Ref {
		t.Fatal("restore lost canonical session or reused generation", b, err)
	}
}

func TestBotHomeOwnedSession(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req sandbox.FileServiceRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		part, _, _ := strings.Cut(req.Capability, ".")
		raw, _ := base64.RawURLEncoding.DecodeString(part)
		var grant sandbox.FileServiceGrant
		if err := json.Unmarshal(raw, &grant); err != nil {
			t.Error(err)
			return
		}
		if grant.Operation != "ensure" || grant.Domain != sandbox.FileServicePublic {
			t.Error("unexpected storage operation")
		}
		raw, _ = json.Marshal(sandbox.FileServiceReceipt{OperationID: grant.OperationID, RequestDigest: grant.RequestDigest, State: sandbox.FileServiceDurable})
		var header [5]byte
		header[0] = 3
		binary.BigEndian.PutUint32(header[1:], uint32(len(raw)))
		_, _ = w.Write(header[:])
		_, _ = w.Write(raw)
	}))
	defer server.Close()
	service := &sandbox.BotFileService{Client: &sandbox.FileServiceClient{URL: server.URL}, SigningKey: []byte(strings.Repeat("k", 32)), StorageInstanceID: "files-test", Audience: "files", Backend: sandbox.BackendKindDocker}
	// No Docker runtime configured: any compute/helper allocation would fail.
	db := &DockerBackend{botStorage: service}
	scope := sandbox.BotHomeScope{OrgID: "org", TeamID: "team", UserID: "user", BotID: uuid.NewString()}
	session := uuid.NewString()
	for _, ownership := range []store.BotScope{store.BotScopePersonal, store.BotScopeTeam} {
		expected, err := service.NewOwnedSessionBinding(scope, ownership, session, "")
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			h, err := db.EnsureBotHomeOwnedSession(t.Context(), scope, ownership, session)
			if err != nil || !h.Equal(expected) {
				t.Fatal(h, err)
			}
		}
		sentinel := errors.New("journal failed")
		_, err = db.CreateBotHomeRestoreTargetFromSourceJournaled(t.Context(), expected, func(target *sandbox.BotHomeBinding) error {
			got, marked, err := sandbox.InspectBotHomeBindingOwnership(target)
			if err != nil || !marked || got != ownership {
				t.Fatal(got, marked, err)
			}
			a, _ := service.Binding(expected)
			b, err := service.Binding(target)
			if err != nil || b.Generation == a.Generation {
				t.Fatal(b, err)
			}
			b.Generation = a.Generation
			if *b != *a {
				t.Fatal("source identity changed")
			}
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatal(err)
		}
	}
	for _, ownership := range []store.BotScope{"", "unknown"} {
		if _, err := db.EnsureBotHomeOwnedSession(t.Context(), scope, ownership, session); err == nil {
			t.Fatal("invalid ownership allocated")
		}
	}
	if calls.Load() != 4 {
		t.Fatal("unexpected allocation", calls.Load())
	}
}
