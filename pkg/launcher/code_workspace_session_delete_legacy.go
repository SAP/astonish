package launcher

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/gitutil"
	persistentsession "github.com/SAP/astonish/pkg/session"
	adksession "google.golang.org/adk/session"
)

// Exact validated attempt provenance survives transcript and index removal. It
// is trusted private journal data, not permission to accept arbitrary app edges.
type codeDeletionLegacyDelegation struct {
	ParentID string                          `json:"parent_id"`
	Capture  string                          `json:"capture"`
	Metas    []persistentsession.SessionMeta `json:"sessions"`
}

func deletionMetaIdentityEqual(a, b persistentsession.SessionMeta) bool {
	return a.ID == b.ID && a.AppName == b.AppName && a.UserID == b.UserID && a.ParentID == b.ParentID && a.RollbackParentID == b.RollbackParentID && a.Title == b.Title && a.FleetKey == b.FleetKey && a.WorkspaceDir == b.WorkspaceDir
}

func (b *localAgentBackend) captureDeletionLegacy(ctx context.Context, meta persistentsession.SessionMeta, parent, owner string) (codeDeletionLegacyDelegation, error) {
	fail := func() (codeDeletionLegacyDelegation, error) {
		return codeDeletionLegacyDelegation{}, gitutil.ErrWorkspaceOwnership
	}
	if meta.AppName != "astonish" || !localDelegationOwnerAllowed(meta, owner) {
		return fail()
	}
	resp, err := b.sessionSvc.Get(ctx, &adksession.GetRequest{AppName: meta.AppName, UserID: meta.UserID, SessionID: meta.ID})
	if err != nil || resp == nil || resp.Session == nil {
		return fail()
	}
	capture, _ := resp.Session.State().Get(agent.DelegationHandoffStateKey)
	text, ok := capture.(string)
	var record agent.DelegationHandoff
	if !ok || len(text) > agent.DelegationHandoffMaxBytes || json.Unmarshal([]byte(text), &record) != nil {
		return fail()
	}
	tip, err := b.fileStore.GetSessionMeta(record.ChildSessionID)
	if err != nil || tip == nil {
		return fail()
	}
	_, _, lineage, err := b.resolveLocalDelegationLineage(ctx, *tip, parent, owner)
	if err != nil {
		return fail()
	}
	found := false
	for _, member := range lineage {
		if !codeDeletionComponent.MatchString(member.ID) || member.AppName != "astonish" || member.UserID != meta.UserID || member.FleetKey != "" || member.WorkspaceDir != "" {
			return fail()
		}
		found = found || deletionMetaIdentityEqual(member, meta)
	}
	if !found {
		return fail()
	}
	return codeDeletionLegacyDelegation{ParentID: parent, Capture: text, Metas: lineage}, nil
}

func (b *localAgentBackend) validateDeletionLegacy(ctx context.Context, proof codeDeletionLegacyDelegation, owner string, tree map[string]persistentsession.SessionMeta) error {
	fail := gitutil.ErrWorkspaceOwnership
	if len(proof.Metas) == 0 || len(proof.Metas) > 64 || len(proof.Capture) == 0 || len(proof.Capture) > agent.DelegationHandoffMaxBytes {
		return fail
	}
	var record agent.DelegationHandoff
	dec := json.NewDecoder(strings.NewReader(proof.Capture))
	dec.DisallowUnknownFields()
	if dec.Decode(&record) != nil || dec.Decode(new(any)) != io.EOF || record.Version != agent.DelegationHandoffVersion || record.Attempt < 1 || record.BatchID == "" || record.TaskID == "" {
		return fail
	}
	tip := proof.Metas[0]
	if record.ChildSessionID != tip.ID || record.Name != tip.Title || tip.AppName != "astonish" || !localDelegationOwnerAllowed(tip, owner) {
		return fail
	}
	switch record.Plan.Status {
	case agent.DelegationPlanMatched:
		if record.Plan.Step == nil || record.Plan.Document == nil || record.Plan.Step.Name != record.PlanStep || record.Plan.PlanID == "" {
			return fail
		}
	case agent.DelegationPlanMissing, agent.DelegationPlanStepMissing:
	default:
		return fail
	}
	parent, ok := tree[proof.ParentID]
	if !ok || parent.AppName != codeAppName || parent.UserID != owner {
		return fail
	}
	seen := map[string]bool{}
	for i, meta := range proof.Metas {
		saved, ok := tree[meta.ID]
		if !codeDeletionComponent.MatchString(meta.ID) || !ok || !deletionMetaIdentityEqual(saved, meta) || seen[meta.ID] || meta.AppName != tip.AppName || meta.UserID != tip.UserID || meta.FleetKey != "" || meta.WorkspaceDir != "" {
			return fail
		}
		seen[meta.ID] = true
		if i+1 < len(proof.Metas) {
			if meta.ParentID != proof.Metas[i+1].ID {
				return fail
			}
		} else if meta.ParentID != proof.ParentID || (record.ParentSessionID != proof.ParentID && meta.RollbackParentID != record.ParentSessionID) {
			return fail
		}
		// Transcripts still present must retain the exact immutable capture. Missing
		// transcripts are expected after partial cleanup; saved provenance remains.
		path := filepath.Join(b.fileStore.BaseDir(), meta.AppName, meta.UserID, meta.ID+".jsonl")
		if _, err := os.Stat(path); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		resp, err := b.fileStore.Get(ctx, &adksession.GetRequest{AppName: meta.AppName, UserID: meta.UserID, SessionID: meta.ID})
		if err != nil || resp == nil || resp.Session == nil {
			return fail
		}
		if resp.Session != nil {
			captured, _ := resp.Session.State().Get(agent.DelegationHandoffStateKey)
			if captured != proof.Capture || b.localDelegationHandoff(resp.Session, record.ParentSessionID, tip.ID, tip.Title) == "" {
				return fail
			}
		}
	}
	return nil
}
