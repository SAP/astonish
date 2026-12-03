package launcher

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/SAP/astonish/pkg/agent"
	persistentsession "github.com/SAP/astonish/pkg/session"
	adksession "google.golang.org/adk/session"
)

// resolveLocalDelegationLineage validates the original attempt and every archive
// against one immutable capture. Only rollback's recorded original edge permits
// a different current parent; neither selector hints nor arbitrary links do.
func (b *localAgentBackend) resolveLocalDelegationLineage(ctx context.Context, child persistentsession.SessionMeta, parent, owner string) (agent.DelegationHandoff, []adksession.Session, []persistentsession.SessionMeta, error) {
	var record agent.DelegationHandoff
	var sessions []adksession.Session
	var metas []persistentsession.SessionMeta
	fail := func() (agent.DelegationHandoff, []adksession.Session, []persistentsession.SessionMeta, error) {
		return record, nil, nil, fmt.Errorf("invalid delegation lineage")
	}
	if !localDelegationOwnerAllowed(child, owner) {
		return fail()
	}
	selected, err := b.sessionSvc.Get(ctx, &adksession.GetRequest{AppName: child.AppName, UserID: child.UserID, SessionID: child.ID})
	if err != nil || selected == nil || selected.Session == nil {
		return fail()
	}
	captured, _ := selected.Session.State().Get(agent.DelegationHandoffStateKey)
	text, ok := captured.(string)
	if !ok || len(text) > agent.DelegationHandoffMaxBytes || json.Unmarshal([]byte(text), &record) != nil || record.BatchID == "" || record.TaskID == "" {
		return fail()
	}
	if b.localDelegationHandoff(selected.Session, record.ParentSessionID, child.ID, child.Title) == "" {
		return fail()
	}
	seen := map[string]bool{}
	cur := child
	for len(metas) < 64 && !seen[cur.ID] {
		seen[cur.ID] = true
		if cur.AppName != child.AppName || cur.UserID != child.UserID {
			return fail()
		}
		resp, err := b.sessionSvc.Get(ctx, &adksession.GetRequest{AppName: cur.AppName, UserID: cur.UserID, SessionID: cur.ID})
		if err != nil || resp == nil || resp.Session == nil || b.localDelegationHandoff(resp.Session, record.ParentSessionID, child.ID, child.Title) == "" {
			return fail()
		}
		capture, _ := resp.Session.State().Get(agent.DelegationHandoffStateKey)
		if capture != captured {
			return fail()
		}
		sessions = append(sessions, resp.Session)
		metas = append(metas, cur)
		if cur.ParentID == parent {
			if record.ParentSessionID != parent && cur.RollbackParentID != record.ParentSessionID {
				return fail()
			}
			return record, sessions, metas, nil
		}
		// Journal retries validate the original edge after it has already moved.
		if cur.RollbackParentID == parent && record.ParentSessionID == parent {
			retained, err := b.fileStore.GetSessionMeta(cur.ParentID)
			if err != nil || retained == nil || retained.AppName != codeAppName || retained.UserID != owner {
				return fail()
			}
			return record, sessions, metas, nil
		}
		next, err := b.fileStore.GetSessionMeta(cur.ParentID)
		if err != nil || next == nil {
			return fail()
		}
		cur = *next
	}
	return fail()
}
