package sandbox

import (
	"encoding/json"
	"testing"
)

func TestFileServiceStageInventoryPrivateAdmission(t *testing.T) {
	raw := json.RawMessage(`{"op":"stage_inventory"}`)
	g := testFileServiceGrant(raw)
	g.Operation = "stage_inventory"
	g.Domain = FileServiceContent
	if err := validateFileServiceOperation(g, raw); err == nil {
		t.Fatal("ordinary session inventory allowed")
	}
	g.Binding.BackendID = "private-content"
	if err := validateFileServiceOperation(g, raw); err != nil {
		t.Fatal(err)
	}
	g.Namespace = FileServiceTemplates
	if err := validateFileServiceOperation(g, raw); err == nil {
		t.Fatal("template owner enumeration allowed")
	}
	g.Namespace = FileServiceSessions
	g.Domain = FileServicePublic
	if err := validateFileServiceOperation(g, raw); err == nil {
		t.Fatal("public inventory allowed")
	}
}
