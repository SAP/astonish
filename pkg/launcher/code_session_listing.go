package launcher

import (
	"context"
	"sort"
	"time"

	"github.com/SAP/astonish/pkg/gitutil"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/tui/backend"
)

// codeSessionListing is a single invocation's immutable discovery snapshot.
// No method here opens transcripts or grants permission to resume a checkout.
type codeSessionListing struct {
	metas   map[string]persistentsession.SessionMeta
	roots   []persistentsession.SessionMeta
	records []gitutil.WorkspaceRecord
}

func (b *localAgentBackend) sessionListingSnapshot(ctx context.Context) (*codeSessionListing, error) {
	index, err := b.fileStore.Index().Load()
	if err != nil {
		return nil, err
	}
	snapshot := &codeSessionListing{metas: index.Sessions}
	users := map[string]bool{b.effectiveUserID(): true}
	if w := b.workspace; w != nil {
		owners, err := w.owners(ctx)
		if err != nil {
			return nil, err
		}
		snapshot.records, err = w.manager.List(ctx, w.project)
		if err != nil {
			return nil, err
		}
		for _, owner := range owners {
			users[owner.UserID] = true
		}
		for _, record := range snapshot.records {
			for _, binding := range record.Sessions {
				if binding.AppName == codeAppName && binding.UserID != "" {
					users[binding.UserID] = true
				}
			}
		}
	}
	seen := make(map[string]bool)
	for _, meta := range snapshot.metas {
		if meta.ParentID == "" && meta.AppName == codeAppName && users[meta.UserID] {
			snapshot.roots = append(snapshot.roots, meta)
			seen[meta.ID] = true
		}
	}
	if b.workspace != nil {
		pending, err := b.pendingDeletionMetas(ctx)
		if err != nil {
			return nil, err
		}
		for _, meta := range pending {
			if !seen[meta.ID] {
				snapshot.roots = append(snapshot.roots, meta)
				seen[meta.ID] = true
			}
		}
	}
	return snapshot, nil
}

// conversationRoots memoizes ancestry for all bindings in linear time. Unknown
// legacy edges and missing/foreign ancestry cannot assert a workspace destination.
func (s *codeSessionListing) conversationRoots() map[string]string {
	roots := make(map[string]string, len(s.metas))
	var resolve func(string) string
	visiting := make(map[string]bool)
	resolve = func(id string) string {
		if root, ok := roots[id]; ok {
			return root
		}
		meta, ok := s.metas[id]
		if !ok || visiting[id] {
			return ""
		}
		visiting[id] = true
		root := id
		if meta.ParentID != "" {
			parent, exists := s.metas[meta.ParentID]
			if !exists || parent.AppName != meta.AppName || parent.UserID != meta.UserID || !parent.DelegationIdentityKnown || !meta.DelegationIdentityKnown {
				root = ""
			} else if persistentsession.MetadataCompactionEdge(parent, meta) {
				root = resolve(parent.ID)
			}
		}
		delete(visiting, id)
		roots[id] = root
		return root
	}
	for id := range s.metas {
		resolve(id)
	}
	return roots
}

// codeSessionRow is one /sessions row with the values its summary formats:
// the effective activity time (latest compaction descendant) and the
// workspace record it is bound to (nil for the current checkout).
type codeSessionRow struct {
	summary backend.SessionSummary
	updated time.Time
	record  *gitutil.WorkspaceRecord
}

func (b *localAgentBackend) metadataSessionSummaries(s *codeSessionListing) []backend.SessionSummary {
	rows := b.metadataSessionRows(s)
	out := make([]backend.SessionSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.summary)
	}
	return out
}

// metadataSessionRows is the /sessions listing in display order (most recent
// first). Astonish Desktop lists sessions from it too, so both show the same
// sessions in the same order.
func (b *localAgentBackend) metadataSessionRows(s *codeSessionListing) []codeSessionRow {
	// Match runtime's most-recent-child choice without its transcript-readability
	// validation; explicit resume performs that validation after picker selection.
	next := make(map[string]persistentsession.SessionMeta)
	for _, child := range s.metas {
		parent, ok := s.metas[child.ParentID]
		if !ok || !persistentsession.MetadataCompactionEdge(parent, child) {
			continue
		}
		old, exists := next[parent.ID]
		if !exists || child.UpdatedAt.After(old.UpdatedAt) || child.UpdatedAt.Equal(old.UpdatedAt) && child.ID < old.ID {
			next[parent.ID] = child
		}
	}
	roots := s.conversationRoots()
	destinations := make(map[string]gitutil.WorkspaceRecord)
	ambiguous := make(map[string]bool)
	for _, record := range s.records {
		for _, binding := range record.Sessions {
			meta, ok := s.metas[binding.SessionID]
			if !ok || binding.AppName != codeAppName || binding.UserID == "" || meta.AppName != binding.AppName || meta.UserID != binding.UserID {
				// A conflicting exact binding must not be hidden by another valid
				// record. Discovery withholds the destination; launch diagnoses it.
				if root := roots[binding.SessionID]; root != "" {
					ambiguous[root] = true
				}
				continue
			}
			root := roots[meta.ID]
			if root == "" {
				continue
			}
			if old, ok := destinations[root]; ok && old.ID != record.ID {
				ambiguous[root] = true
			}
			destinations[root] = record
		}
	}
	type row struct {
		summary backend.SessionSummary
		meta    persistentsession.SessionMeta
		record  *gitutil.WorkspaceRecord
	}
	rows := make([]row, 0, len(s.roots))
	for _, root := range s.roots {
		effective := root.UpdatedAt
		cur := root.ID
		seen := make(map[string]bool)
		for !seen[cur] {
			seen[cur] = true
			child, exists := next[cur]
			if !exists {
				break
			}
			cur = child.ID
		}
		if tip, ok := s.metas[cur]; ok && tip.UpdatedAt.After(effective) {
			effective = tip.UpdatedAt
		}
		title := root.Title
		if title == "" {
			// A session compacted for the first time after it was titled
			// keeps the title on the live session (the chain's tip) while
			// the new archive becomes the root.
			if tip, ok := s.metas[cur]; ok {
				title = tip.Title
			}
		}
		if title == "" {
			title = "(untitled)"
		}
		summary := backend.SessionSummary{ID: root.ID, Title: title, MessageCount: root.MessageCount}
		if !effective.IsZero() {
			summary.UpdatedAt = effective.Format("2006-01-02 15:04")
		}
		var bound *gitutil.WorkspaceRecord
		if w := b.workspace; w != nil {
			summary.ProjectRoot = w.project.OriginalRoot
			summary.WorkspaceMode = backend.WorkspaceCurrent
			if record, ok := destinations[root.ID]; ok && !ambiguous[root.ID] {
				summary.WorkspaceID = record.ID
				summary.WorkspacePath = record.InvocationDir
				summary.WorkspaceMode = backend.WorkspaceIndependent
				summary.WorkspaceRetained = record.State == gitutil.WorkspaceRetained
				summary.WorkspaceActive = w.record != nil && w.record.ID == record.ID && w.lease != nil
				rec := record
				bound = &rec
			}
		}
		root.UpdatedAt = effective
		rows = append(rows, row{summary: summary, meta: root, record: bound})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].meta.UpdatedAt.Equal(rows[j].meta.UpdatedAt) {
			return rows[i].meta.ID < rows[j].meta.ID
		}
		return rows[i].meta.UpdatedAt.After(rows[j].meta.UpdatedAt)
	})
	out := make([]codeSessionRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, codeSessionRow{summary: row.summary, updated: row.meta.UpdatedAt, record: row.record})
	}
	return out
}
