package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"google.golang.org/adk/session"

	"github.com/SAP/astonish/pkg/process"
	"github.com/SAP/astonish/pkg/sandbox"
	persistentsession "github.com/SAP/astonish/pkg/session"
	"github.com/SAP/astonish/pkg/store"
)

// Process role sessions.
//
// Every role of a run's pack gets one persistent chat session, created on
// first use and kept for the whole Code session. It is a hidden child of the
// session the user opened (the main session): the parent-session state key
// keeps it out of session lists, and its binding has role "agent", which
// project session lists skip. Its tools run in the main session's container
// through a pool alias leased for the duration of each turn.

// codeTurnRole marks a server-started turn. Main is the session the user
// opened; Role is empty for an Orchestrator turn in the main session.
type codeTurnRole struct {
	Main    string
	Role    process.RoleID
	Handoff string
	Attempt int
	// ToolGroups restricts the role turn's tools (empty: unrestricted).
	ToolGroups []string
}

type codeTurnRoleKey struct{}

// codeServerTurnKey marks a turn started by the server (runCodeTurn) rather
// than by a user request. It is never set from client input.
type codeServerTurnKey struct{}

func withCodeServerTurn(ctx context.Context) context.Context {
	return context.WithValue(ctx, codeServerTurnKey{}, true)
}

// codeServerTurnFrom reports whether ctx belongs to a server-started turn.
func codeServerTurnFrom(ctx context.Context) bool {
	v, _ := ctx.Value(codeServerTurnKey{}).(bool)
	return v
}

func withCodeTurnRole(ctx context.Context, tr codeTurnRole) context.Context {
	return context.WithValue(ctx, codeTurnRoleKey{}, tr)
}

// codeTurnRoleFrom returns the server-side turn marker, if any. It is only
// ever set by runCodeTurn on an internal request, never from client input.
func codeTurnRoleFrom(ctx context.Context) (codeTurnRole, bool) {
	tr, ok := ctx.Value(codeTurnRoleKey{}).(codeTurnRole)
	return tr, ok
}

// codeRoleMain reports whether sessionID is an agent (role) session, and
// its main session.
func codeRoleMain(r *http.Request, sessionID string) (string, bool) {
	b := codeBinding(r, sessionID)
	if b == nil || b.Role != store.CodeSessionAgent || b.ParentSessionID == "" {
		return "", false
	}
	return b.ParentSessionID, true
}

// codeToolSessionID is the session whose container and project a turn's
// daemon-side tools act on: the main session for a role turn.
func codeToolSessionID(r *http.Request, sessionID string) string {
	if tr, ok := codeTurnRoleFrom(r.Context()); ok && tr.Role != "" && tr.Main != "" {
		return tr.Main
	}
	return sessionID
}

// errCodeRoleSessionForbidden is the 403 text for browser posts into a role
// session.
const errCodeRoleSessionForbidden = "This is an agent's session; talk to the Orchestrator"

// codeEnsureRoleSession returns the role's session id, creating the hidden
// session (and its binding) when existing is empty or gone.
func codeEnsureRoleSession(r *http.Request, mainID string, role *process.RoleSpec, existing string) (string, error) {
	svc, titles := codeSessionServices(r)
	if svc == nil {
		return "", errCodeSessionStore
	}
	ps := codeProjectStore(r)
	if ps == nil {
		return "", errors.New("role sessions need the team store")
	}
	userID := effectiveUserID(r)
	if existing != "" {
		resp, err := svc.Get(r.Context(), &session.GetRequest{AppName: codeTurnAppName, UserID: userID, SessionID: existing})
		if err == nil && resp != nil && resp.Session != nil {
			if err := ps.BindRoleSession(r.Context(), existing, mainID, userID); err != nil {
				return "", fmt.Errorf("bind %s session: %w", role.Name, err)
			}
			return existing, nil
		}
	}
	resp, err := svc.Create(r.Context(), &session.CreateRequest{
		AppName: codeTurnAppName,
		UserID:  userID,
		State:   map[string]any{persistentsession.StateKeyParentID: mainID},
	})
	if err != nil {
		return "", fmt.Errorf("create %s session: %w", role.Name, err)
	}
	id := resp.Session.ID()
	if err := ps.BindRoleSession(r.Context(), id, mainID, userID); err != nil {
		// Unbound (e.g. the main session was deleted meanwhile): drop the
		// chat session so it cannot be orphaned.
		_ = svc.Delete(context.WithoutCancel(r.Context()), &session.DeleteRequest{AppName: codeTurnAppName, UserID: userID, SessionID: id})
		return "", fmt.Errorf("bind %s session: %w", role.Name, err)
	}
	if titles != nil {
		title := role.Name
		if m := codeSessionTitle(r, mainID); m != "" {
			title += " · " + m
		}
		if err := titles.SetSessionTitle(r.Context(), id, title); err != nil {
			slog.Debug("code role session title", "session", id, "error", err)
		}
	}
	return id, nil
}

// codeSessionTitle returns a session's title ("" when unknown).
func codeSessionTitle(r *http.Request, id string) string {
	if svc := store.FromRequest(r); svc != nil {
		if ss := resolveSessionStore(svc, id, r); ss != nil {
			if meta, err := ss.GetSessionMeta(r.Context(), id); err == nil && meta != nil {
				return meta.Title
			}
		}
		return ""
	}
	if fs := GetChatManager().fileStore(); fs != nil {
		if meta, err := fs.GetSessionMeta(id); err == nil && meta != nil {
			return meta.Title
		}
	}
	return ""
}

// codeBrowserAlias aliases a child's browser session to its owner (tests
// swap it).
var codeBrowserAlias = func(child, owner string) { GetBrowserManager().AliasSession(child, owner) }

// codeAliasRoleSession makes roleID resolve to the main session's sandbox
// client for one turn. The returned release drops only an alias this call
// leased; it never removes the main client.
func codeAliasRoleSession(ctx context.Context, r *http.Request, pool sandbox.ToolNodePool, mainID, roleID string) (func(), error) {
	sctx, err := codeSandboxSelection(ctx, r, mainID)
	if err != nil {
		return nil, err
	}
	client := sandbox.GetPoolClientFromContext(sctx, pool, mainID)
	if client == nil {
		return nil, errors.New("the session sandbox is unavailable")
	}
	return codeLeaseRoleAlias(pool, client, mainID, roleID), nil
}

// codeLeaseRoleAlias is the alias step of codeAliasRoleSession for a main
// client that already exists.
func codeLeaseRoleAlias(pool sandbox.ToolNodePool, client sandbox.ToolNodeClient, mainID, roleID string) func() {
	owner := sandbox.CanonicalSessionID(client, mainID)
	release := func() {}
	if leaser, ok := pool.(sandbox.ChildAliasLeaser); ok {
		// nil: the role already resolves (an earlier alias); borrow it.
		if rel := leaser.LeaseChildAlias(roleID, mainID); rel != nil {
			release = rel
		}
	} else {
		// Legacy pools: a plain alias. Never Remove — it is not alias-only.
		pool.Alias(roleID, mainID)
	}
	codeBrowserAlias(roleID, owner)
	return release
}

// codeDeleteRoleSessions prepares a main session for deletion: its process
// run is cancelled and every turn of it stopped (so the driver cannot open
// a new role session), then the role sessions' chat sessions are deleted.
// Their bindings go with the main binding (UnbindSessionTree). An error
// aborts the delete so it can be retried; nothing is unbound yet. Sandbox
// clients are never removed here (role ids only ever hold aliases).
func codeDeleteRoleSessions(r *http.Request, mainID string) error {
	ps := codeProjectStore(r)
	if ps == nil {
		return nil
	}
	run, _, err := codeUpdateRun(r.Context(), ps, mainID, func(run *process.Run) (bool, error) {
		return run.Cancel(time.Now()) == nil, nil
	})
	if err != nil {
		return fmt.Errorf("cancel the process run: %w", err)
	}
	codeStopRunners(mainID, run)
	codeWaitStopped(mainID, run, 15*time.Second)
	roles, err := ps.ListRoleSessions(r.Context(), mainID)
	if err != nil {
		return fmt.Errorf("list agent sessions: %w", err)
	}
	svc, _ := codeSessionServices(r)
	cm := GetChatManager()
	for _, b := range roles {
		if runner := getChatRunnerRegistry().Get(b.SessionID); runner != nil && !runner.IsDone() {
			runner.Stop()
		}
		cm.cancelStream(b.SessionID)
		cm.ForgetContinuation(r.Context(), codeTurnAppName, b.SessionID)
		cm.forgetConversationState(b.SessionID)
		if svc != nil {
			if err := svc.Delete(r.Context(), &session.DeleteRequest{AppName: codeTurnAppName, UserID: effectiveUserID(r), SessionID: b.SessionID}); err != nil &&
				!strings.Contains(strings.ToLower(err.Error()), "not found") {
				return fmt.Errorf("delete agent session %s: %w", b.SessionID, err)
			}
		}
	}
	return nil
}

// codeTurnOwnerSessionID returns the session that owns the sandbox container
// for a role turn running in its own session, or "" for any other turn.
func codeTurnOwnerSessionID(ctx context.Context, sessionID string) string {
	tr, ok := codeTurnRoleFrom(ctx)
	if !ok || tr.Role == "" || tr.Main == "" || tr.Main == sessionID {
		return ""
	}
	return tr.Main
}
