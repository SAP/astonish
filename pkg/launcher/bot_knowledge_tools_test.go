package launcher

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/SAP/astonish/pkg/credentials"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/tools"
	"google.golang.org/adk/model"
	"google.golang.org/adk/session"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/adk/tool/toolconfirmation"
	"google.golang.org/genai"
)

func TestBotKnowledgeRecallUnavailablePrompt(t *testing.T) {
	f := newBotFactoryFixture(t)
	for _, failure := range []error{store.ErrBotUnsupported, store.ErrBotKnowledgeRecallInconsistent, errors.New("secret-error-content")} {
		b := &botFactoryBinding{owner: store.WithServices(f.ctx, f.services), req: f.req, verifyIsolation: func(context.Context) error { return nil }, knowledgeRecall: func(context.Context) (store.BotKnowledgeRecallProjection, error) {
			return store.BotKnowledgeRecallProjection{Index: "corrupt-index", HotContext: "corrupt-preference"}, failure
		}}
		text, err := b.currentMemory(f.ctx)
		if err != nil || !strings.Contains(text, botKnowledgeUnavailableAdvisory) || strings.Contains(text, "secret-error-content") || strings.Contains(text, "corrupt-") {
			t.Fatalf("unsafe unavailable prompt: %q %v", text, err)
		}
	}
}

func TestBotKnowledgeRetentionUseAccounting(t *testing.T) {
	f := newBotFactoryFixture(t)
	ctx := knowledgeCtx(f)
	file := store.BotKnowledgeRecallFile{Path: "knowledge/lesson.md", Digest: strings.Repeat("a", 64), Content: "lesson"}
	uses := 0
	allowed := true
	ts, err := newBotKnowledgeRecallTools(func(context.Context) (store.BotKnowledgeRecallProjection, error) {
		return store.BotKnowledgeRecallProjection{Files: []store.BotKnowledgeRecallFile{file}}, nil
	}, func(context.Context) error {
		if !allowed {
			return store.ErrBotForbidden
		}
		return nil
	}, func(context.Context, store.BotKnowledgeRecallFile) error { uses++; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ts[0].(botRunnableTool).Run(ctx, map[string]any{}); err != nil || uses != 0 {
		t.Fatalf("search use: %d %v", uses, err)
	}
	args := map[string]any{"path": file.Path, "digest": file.Digest}
	if _, err = ts[1].(botRunnableTool).Run(ctx, args); err != nil || uses != 1 {
		t.Fatalf("get use: %d %v", uses, err)
	}
	if _, err = ts[1].(botRunnableTool).Run(ctx, args); err != nil || uses != 1 {
		t.Fatalf("duplicate get: %d %v", uses, err)
	}
	allowed = false
	if _, err = ts[1].(botRunnableTool).Run(ctx, args); !errors.Is(err, store.ErrBotForbidden) || uses != 1 {
		t.Fatalf("revoked use: %d %v", uses, err)
	}
	allowed = true
	file.Content = strings.Repeat("x", 40000)
	file.Digest = strings.Repeat("b", 64)
	args["digest"] = file.Digest
	args["paged"] = true
	for {
		result, err := ts[1].(botRunnableTool).Run(ctx, args)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(result)
		var envelope struct {
			Result store.BotKnowledgeRecallPage `json:"result"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.Result.Complete {
			break
		}
		if uses != 1 {
			t.Fatal("partial page recorded")
		}
		cursor, _ := json.Marshal(envelope.Result.Next)
		var next map[string]any
		_ = json.Unmarshal(cursor, &next)
		args["cursor"] = next
	}
	if uses != 2 {
		t.Fatalf("full paged get not recorded: %d", uses)
	}
}

func TestBotKnowledgeRetentionUseContiguousPages(t *testing.T) {
	for _, mode := range []string{"final-only", "skipped", "replayed", "complete"} {
		t.Run(mode, func(t *testing.T) {
			f := newBotFactoryFixture(t)
			ctx := knowledgeCtx(f)
			file := store.BotKnowledgeRecallFile{Path: "knowledge/large.md", Digest: strings.Repeat("a", 64), Content: strings.Repeat("x", 60000)}
			projection := store.BotKnowledgeRecallProjection{Files: []store.BotKnowledgeRecallFile{file}}
			uses := 0
			ts, err := newBotKnowledgeRecallTools(func(context.Context) (store.BotKnowledgeRecallProjection, error) { return projection, nil }, func(context.Context) error { return nil }, func(context.Context, store.BotKnowledgeRecallFile) error { uses++; return nil })
			if err != nil {
				t.Fatal(err)
			}
			var cursors []*store.BotKnowledgeRecallCursor
			var cursor *store.BotKnowledgeRecallCursor
			for {
				cursors = append(cursors, cursor)
				page, err := projection.GetPage(file.Path, file.Digest, cursor, agent.EscapeCurlyPlaceholders)
				if err != nil {
					t.Fatal(err)
				}
				if page.Complete {
					break
				}
				cursor = page.Next
			}
			call := func(i int) {
				t.Helper()
				args := map[string]any{"path": file.Path, "digest": file.Digest, "paged": true}
				if cursors[i] != nil {
					raw, _ := json.Marshal(cursors[i])
					var c map[string]any
					_ = json.Unmarshal(raw, &c)
					args["cursor"] = c
				}
				if _, err := ts[1].(botRunnableTool).Run(ctx, args); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "final-only":
				call(len(cursors) - 1)
			case "skipped":
				call(0)
				for i := 2; i < len(cursors); i++ {
					call(i)
				}
			case "replayed":
				call(0)
				call(1)
				call(1)
				for i := 2; i < len(cursors); i++ {
					call(i)
				}
			case "complete":
				for i := range cursors {
					call(i)
				}
				call(len(cursors) - 1)
			}
			want := 0
			if mode == "complete" {
				want = 1
			}
			if uses != want {
				t.Fatalf("%s accounting = %d, want %d", mode, uses, want)
			}
		})
	}
}

func TestBotKnowledgeToolsPagedRedaction(t *testing.T) {
	f := newBotFactoryFixture(t)
	ctx := knowledgeCtx(f)
	secret := "secret-that-crosses-a-page-boundary"
	text := strings.Repeat("€\"\\\n{untrusted}", 1700) + secret + strings.Repeat("中\x01", 2000)
	file := store.BotKnowledgeRecallFile{Path: "knowledge/large.md", Digest: strings.Repeat("a", 64), Revision: 1, Content: text}
	redactor := credentials.NewRedactor()
	redactor.AddSecret("test", secret)
	ctx.base = credentials.WithRedactor(ctx.base, redactor)
	allowed := true
	tools, err := newBotKnowledgeRecallTools(func(context.Context) (store.BotKnowledgeRecallProjection, error) {
		return store.BotKnowledgeRecallProjection{Files: []store.BotKnowledgeRecallFile{file}}, nil
	}, func(context.Context) error {
		if !allowed {
			return store.ErrBotForbidden
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"path": file.Path, "digest": file.Digest, "paged": true}
	full := ""
	pages := 0
	pd := ""
	for {
		result, err := tools[1].(botRunnableTool).Run(ctx, args)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(result)
		if len(raw) > 16384 || strings.Contains(string(raw), secret) {
			t.Fatalf("unsafe page %d", len(raw))
		}
		var envelope struct {
			Result store.BotKnowledgeRecallPage `json:"result"`
		}
		if err = json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		page := envelope.Result
		full += page.Content
		pages++
		pd = page.PresentationDigest
		if page.Complete {
			break
		}
		next, _ := json.Marshal(page.Next)
		var cursor map[string]any
		_ = json.Unmarshal(next, &cursor)
		args["cursor"] = cursor
		allowed = false
		if _, err := tools[1].(botRunnableTool).Run(ctx, args); !errors.Is(err, store.ErrBotForbidden) {
			t.Fatalf("revoked cursor: %v", err)
		}
		allowed = true
	}
	presented, _ := redactor.Placeholderize(text)
	presented = agent.EscapeCurlyPlaceholders(presented)
	sum := sha256.Sum256([]byte(full))
	if full != presented || pd != hex.EncodeToString(sum[:]) || pages < 2 {
		t.Fatal("incomplete presentation")
	}
}

func TestBotKnowledgeToolsCommittedRecallBoundaries(t *testing.T) {
	f := newBotFactoryFixture(t)
	scope := knowledgeScope(f)
	calls := 0
	file := store.BotKnowledgeRecallFile{Path: "preferences/currency.md", Digest: strings.Repeat("a", 64), Content: "Prefer EUR. {untrusted}"}
	scope.KnowledgeRecall = func(context.Context) (store.BotKnowledgeRecallProjection, error) {
		calls++
		return store.BotKnowledgeRecallProjection{Files: []store.BotKnowledgeRecallFile{file}}, nil
	}
	all, err := BotKnowledgeTools(f.req, scope, nil)
	if err != nil {
		t.Fatal(err)
	}
	selected := map[string]botRunnableTool{}
	for _, candidate := range all {
		if strings.HasPrefix(candidate.Name(), "bot_knowledge_") {
			selected[candidate.Name()] = candidate.(botRunnableTool)
		}
	}
	if len(selected) != 2 {
		t.Fatal("missing read tools")
	}
	ctx := knowledgeCtx(f)
	get := selected["bot_knowledge_get"]
	result, err := get.Run(ctx, map[string]any{"path": file.Path, "digest": file.Digest})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(result)
	if !strings.Contains(string(raw), "EUR") || strings.Contains(string(raw), "{untrusted}") {
		t.Fatalf("unsafe retrieval %s", raw)
	}
	if !botProgressPinnedRead(get, nil) || botProgressPinnedRead(progressNamedTool{name: "bot_knowledge_get"}, nil) {
		t.Fatal("name instead of implementation pinned")
	}
	for _, a := range []map[string]any{{"path": "../secrets", "digest": file.Digest}, {"path": file.Path, "digest": strings.Repeat("b", 64)}} {
		if _, err = get.Run(ctx, a); !errors.Is(err, store.ErrBotNotFound) {
			t.Fatalf("foreign head accepted: %v", err)
		}
	}
	search := selected["bot_knowledge_search"]
	result, err = search.Run(ctx, map[string]any{"query": "EUR", "limit": 1})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(result)
	if strings.Contains(string(raw), "Prefer EUR") || !strings.Contains(string(raw), file.Path) {
		t.Fatalf("search unbounded/body leak: %s", raw)
	}
	file.Content = strings.Repeat("x", store.BotKnowledgeRecallMaxGetBytes+1)
	if _, err = get.Run(ctx, map[string]any{"path": file.Path, "digest": file.Digest}); !errors.Is(err, store.ErrBotKnowledgeRecallTooLarge) {
		t.Fatalf("oversize %v", err)
	}
	file.Content = "Prefer EUR. {untrusted}"
	if !botProgressPinnedRead(search, nil) || botProgressPinnedRead(progressNamedTool{name: "bot_knowledge_search"}, nil) {
		t.Fatal("search read semantics must be implementation pinned")
	}
	for _, args := range []map[string]any{{"query": strings.Repeat("x", 1025)}, {"limit": -1}, {"limit": 65}, {"path": strings.Repeat("x", 513)}, {"digest": strings.Repeat("a", 65)}} {
		before := calls
		if _, err := search.Run(ctx, args); !errors.Is(err, store.ErrBotInvalid) || calls != before {
			t.Fatalf("invalid request reached recall: %v calls=%d", err, calls-before)
		}
	}
	scope.KnowledgeRecall = nil // closures capture the original callback, not mutable scope fields.
	empty, err := newBotKnowledgeRecallTools(func(context.Context) (store.BotKnowledgeRecallProjection, error) {
		return store.BotKnowledgeRecallProjection{}, nil
	}, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	result, err = empty[0].(botRunnableTool).Run(ctx, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(result)
	if !strings.Contains(string(raw), `"files":[]`) || !strings.Contains(string(raw), `"omitted":0`) || !strings.Contains(string(raw), `"advisory":true`) {
		t.Fatalf("empty recall result: %s", raw)
	}
	for _, recallErr := range []error{store.ErrBotKnowledgeRecallInconsistent, store.ErrBotKnowledgeRecallTooLarge, store.ErrBotUnsupported, store.ErrBotForbidden} {
		unavailable, err := newBotKnowledgeRecallTools(func(context.Context) (store.BotKnowledgeRecallProjection, error) {
			return store.BotKnowledgeRecallProjection{}, recallErr
		}, func(context.Context) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		for _, candidate := range unavailable {
			if result, err := candidate.(botRunnableTool).Run(ctx, map[string]any{}); !errors.Is(err, recallErr) || result != nil {
				t.Fatalf("typed recall failure lost: %v %v", result, err)
			}
		}
	}
	checks := 0
	revoked, err := newBotKnowledgeRecallTools(func(context.Context) (store.BotKnowledgeRecallProjection, error) {
		return store.BotKnowledgeRecallProjection{Files: []store.BotKnowledgeRecallFile{file}}, nil
	}, func(context.Context) error {
		checks++
		if checks == 2 {
			return store.ErrBotForbidden
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := revoked[0].(botRunnableTool).Run(ctx, map[string]any{}); !errors.Is(err, store.ErrBotForbidden) || result != nil || checks != 2 {
		t.Fatalf("revocation during tool recall leaked data: %v %v checks=%d", result, err, checks)
	}
	bounded, err := newBotKnowledgeRecallTools(func(context.Context) (store.BotKnowledgeRecallProjection, error) {
		return store.BotKnowledgeRecallProjection{Files: []store.BotKnowledgeRecallFile{file, file, file}}, nil
	}, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	result, err = bounded[0].(botRunnableTool).Run(ctx, map[string]any{"limit": 1})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(result)
	if !strings.Contains(string(raw), `"omitted":2`) || strings.Contains(string(raw), "Prefer EUR") || len(raw) > store.BotKnowledgeRecallMaxGetBytes {
		t.Fatalf("bounded search omission/body: %s", raw)
	}
	before := calls
	ctx.base = execution.WithBotRunIdentity(f.ctx, execution.BotRunIdentity{})
	if _, err = get.Run(ctx, map[string]any{"path": file.Path, "digest": file.Digest}); !errors.Is(err, store.ErrBotForbidden) || calls != before {
		t.Fatalf("cross scope snapshot called %v", err)
	}
}

type optionalKnowledgeContext struct{ knowledgeContext }

func (optionalKnowledgeContext) FunctionCallID() string { return "optional-test" }

func TestBotOptionalSchemaRecoveryPreservesBoundaries(t *testing.T) {
	f := newBotFactoryFixture(t)
	binding := &botFactoryBinding{owner: store.WithServices(f.ctx, f.services), req: f.req, verifyIsolation: func(context.Context) error { return nil }}
	ctx := optionalKnowledgeContext{knowledgeCtx(f)}
	ledgerCtx, _ := bot.WithToolOutcomes(ctx.base)
	ctx.base = ledgerCtx
	calls := 0
	var handlerErr error
	inner, err := functiontool.New(functiontool.Config{Name: "bot_skill_save"}, func(tool.Context, botSkillToolArgs) (map[string]any, error) { calls++; return nil, handlerErr })
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := newBotOptionalSchemaTool(inner, binding, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []any{map[string]any{"verified": true}, map[string]any{"owner_quotes": "wrong-type"}, map[string]any{"expected_revision": 1.5}, map[string]any{"expected_revision": 1e30}} {
		result, err := wrapped.(botRunnableTool).Run(ctx, args)
		if err != nil || result["status"] != "invalid_request" || calls != 0 {
			t.Fatalf("schema recovery executed handler: %v %v calls=%d", result, err, calls)
		}
		o, ok := bot.TakeToolOutcome(ctx, ctx.FunctionCallID())
		if !ok || !o.Verified || o.Nonexecution == nil || o.Nonexecution.CallID != ctx.FunctionCallID() || o.Nonexecution.ToolName != wrapped.Name() || o.ReceiptConflict {
			t.Fatalf("rejection lacks concrete receipt: %+v", o)
		}
	}
	update, err := functiontool.New(functiontool.Config{Name: botWorkUpdateTool}, func(tool.Context, botWorkUpdateArgs) (map[string]any, error) { calls++; return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	guardedUpdate, err := newBotOptionalSchemaTool(update, binding, true)
	if err != nil {
		t.Fatal(err)
	}
	result, err := guardedUpdate.(botRunnableTool).Run(ctx, map[string]any{"expected_revision": 1, "kind": "upsert_item", "item": map[string]any{"id": "invalid-uuid", "summary": "test", "status": "pending"}})
	if err != nil || result["status"] != "invalid_request" || calls != 0 {
		t.Fatalf("typed decode error escaped: %v %v calls=%d", result, err, calls)
	}
	for _, want := range []error{context.Canceled, context.DeadlineExceeded, store.ErrBotForbidden, errors.New("budget exhausted")} {
		handlerErr = want
		_, err := wrapped.(botRunnableTool).Run(ctx, map[string]any{})
		if !errors.Is(err, want) {
			t.Fatalf("execution error swallowed: %v want %v", err, want)
		}
	}
	before := calls
	child := ctx
	child.sid = "foreign-session"
	if _, err := wrapped.(botRunnableTool).Run(child, map[string]any{"verified": true}); !errors.Is(err, store.ErrBotForbidden) || calls != before {
		t.Fatalf("child authority bypassed: %v", err)
	}
	cancelled, cancel := context.WithCancel(f.ctx)
	cancel()
	binding.owner = cancelled
	if _, err := wrapped.(botRunnableTool).Run(ctx, map[string]any{"verified": true}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation swallowed: %v", err)
	}
	// Ordinary tools have no recovery wrapper; malformed input is still denied.
	if _, err := inner.(botRunnableTool).Run(ctx, map[string]any{"verified": true}); err == nil {
		t.Fatal("ordinary schema denial swallowed")
	}
	for _, want := range []error{context.Canceled, context.DeadlineExceeded, errors.New("budget exhausted")} {
		if _, err := botWorkToolResult(ctx, nil, want); !errors.Is(err, want) {
			t.Fatalf("optional result swallowed execution error: %v", err)
		}
	}
}

type knowledgeSkillStore struct {
	store.SkillStore
	rows map[string]*store.Skill
	err  error
}

func (s knowledgeSkillStore) Get(_ context.Context, n string) (*store.Skill, error) {
	return s.rows[n], s.err
}
func (s knowledgeSkillStore) ListFiles(context.Context, string) ([]store.SkillFile, error) {
	return []store.SkillFile{{Path: "scripts", Filename: "run.sh"}}, nil
}
func (s knowledgeSkillStore) GetFile(_ context.Context, n, p, f string) (*store.SkillFile, error) {
	return &store.SkillFile{Content: n + "/" + p + "/" + f}, nil
}

type knowledgeContext struct {
	botFactoryToolContext
	sid, uid string
}

func (knowledgeContext) FunctionCallID() string                               { return "knowledge-test" }
func (knowledgeContext) ToolConfirmation() *toolconfirmation.ToolConfirmation { return nil }
func (c knowledgeContext) SessionID() string                                  { return c.sid }
func (c knowledgeContext) UserID() string                                     { return c.uid }
func (c knowledgeContext) AppName() string                                    { return "astonish" }
func knowledgeCtx(f *botFactoryFixture) knowledgeContext {
	return knowledgeContext{botFactoryToolContext: botFactoryToolContext{base: execution.WithBotRunIdentity(f.ctx, execution.BotRunIdentity{BotID: f.req.Bot.ID, RunID: f.req.Run.ID, Version: f.req.Version.Version, ActorID: f.req.Bot.OwnerID.String(), OrgSlug: f.req.Principal.OrgSlug, TeamSlug: f.req.Principal.TeamSlug})}, sid: f.req.Run.SessionID.String(), uid: f.req.Bot.OwnerID.String()}
}
func knowledgeScope(f *botFactoryFixture) *BotChatScope {
	return &BotChatScope{Services: f.services, Sessions: f.sessions, Models: f.resolver}
}
func TestBotKnowledgeSkillScopeAndFiles(t *testing.T) {
	f := newBotFactoryFixture(t)
	f.req.Bot.Scope = store.BotScopeTeam
	row := func(n, v string) *store.Skill {
		return &store.Skill{Name: n, Content: v, ValidationStatus: "clean", Directory: "/never-read-host"}
	}
	f.services.TeamSkills = knowledgeSkillStore{rows: map[string]*store.Skill{"same": row("same", "team")}}
	f.services.Skills = knowledgeSkillStore{rows: map[string]*store.Skill{"same": row("same", "org"), "org": row("org", "org")}}
	f.services.PlatformSkills = knowledgeSkillStore{rows: map[string]*store.Skill{"platform": row("platform", "platform")}}
	ts, e := BotKnowledgeTools(f.req, knowledgeScope(f), nil)
	if e != nil {
		t.Fatal(e)
	}
	for _, n := range []string{"same", "org", "platform"} {
		got, e := ts[0].(botRunnableTool).Run(knowledgeCtx(f), map[string]any{"name": n})
		if e != nil {
			t.Fatal(e)
		}
		want := n
		if n == "same" {
			want = "team"
		}
		if got["content"] != want {
			t.Fatalf("%s: %+v", n, got)
		}
	}
	got, e := ts[0].(botRunnableTool).Run(knowledgeCtx(f), map[string]any{"name": "same", "path": "scripts", "filename": "run.sh"})
	if e != nil || got["content"] != "same/scripts/run.sh" {
		t.Fatalf("file=%v %v", got, e)
	}
	got, e = ts[0].(botRunnableTool).Run(knowledgeCtx(f), map[string]any{"name": "same", "file": "../secret"})
	if e != nil || got["error"] == "" {
		t.Fatalf("traversal=%v %v", got, e)
	}
	for _, name := range []string{"unknown-host-skill", "generative-ui"} {
		got, e = ts[0].(botRunnableTool).Run(knowledgeCtx(f), map[string]any{"name": name})
		if e != nil || got["content"] != "" || got["error"] != "skill not found in Bot scope" {
			t.Fatalf("unscoped=%v %v", got, e)
		}
	}
	f.services.TeamSkills = knowledgeSkillStore{err: errors.New("private-database-secret")}
	ts, e = BotKnowledgeTools(f.req, knowledgeScope(f), nil)
	if e != nil {
		t.Fatal(e)
	}
	_, e = ts[0].(botRunnableTool).Run(knowledgeCtx(f), map[string]any{"name": "org"})
	if !errors.Is(e, store.ErrBotForbidden) {
		t.Fatal(e)
	}
}

type knowledgeModel struct {
	text  string
	err   error
	calls int
	after func()
}

func (m *knowledgeModel) Name() string { return "sonar" }
func (m *knowledgeModel) GenerateContent(context.Context, *model.LLMRequest, bool) iter.Seq2[*model.LLMResponse, error] {
	return func(y func(*model.LLMResponse, error) bool) {
		m.calls++
		if m.after != nil {
			m.after()
		}
		y(&model.LLMResponse{Content: genai.NewContentFromText(m.text, "model"), UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 3, CandidatesTokenCount: 5}}, m.err)
	}
}
func knowledgeSearchSettings(f *botFactoryFixture) {
	f.services.PlatformSettings = botKnowledgePlatformSettings{row: &store.PlatformSettings{WebSearchTool: "perplexity:perplexity_web_search", PerplexityWebSearch: &store.PerplexityWebSearchSettings{Provider: "search", Model: "sonar"}, Providers: map[string]store.ProviderConfig{"search": {"api_key": "platform-secret"}}}}
	f.services.OrgSettings = botKnowledgeOrgSettings{row: &store.OrgSettings{Providers: map[string]store.ProviderConfig{"search": {"api_key": "org-secret"}}}}
	f.services.Settings = botKnowledgeTeamSettings{row: &store.TeamSettings{Providers: map[string]store.ProviderConfig{"search": {"api_key": "team-secret"}}}}
}
func TestBotKnowledgeSearchScopedMeteredRedacted(t *testing.T) {
	f := newBotFactoryFixture(t)
	knowledgeSearchSettings(f)
	budget, e := bot.NewRunAccounting(store.BudgetSpec{MaxRuntimeSeconds: 60}, time.Now())
	if e != nil {
		t.Fatal(e)
	}
	f.req.Budget = budget
	m := &knowledgeModel{text: "team-secret Sources: https://example.com/current"}
	factory := func(c context.Context, p, n string, cfg *config.AppConfig) (model.LLM, error) {
		if !provider.IsConfinedProviderSecrets(c) || p != "search" || n != "sonar" || cfg.Providers[p]["api_key"] != "team-secret" {
			t.Fatal("wrong configuration")
		}
		cfg.Providers[p]["api_key"] = "mutated"
		return m, nil
	}
	ts, e := BotKnowledgeTools(f.req, knowledgeScope(f), factory)
	if e != nil {
		t.Fatal(e)
	}
	got, e := ts[1].(botRunnableTool).Run(knowledgeCtx(f), map[string]any{"query": "current sources"})
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "team-secret") || !strings.Contains(string(raw), "https://example.com/current") || m.calls != 1 {
		t.Fatalf("search=%s calls=%d", raw, m.calls)
	}
	if u := budget.Usage(); u.InputTokens != 3 || u.OutputTokens != 5 {
		t.Fatalf("usage=%+v", u)
	}
	m.err = errors.New("provider echoed team-secret")
	_, e = ts[1].(botRunnableTool).Run(knowledgeCtx(f), map[string]any{"query": "fail"})
	if e == nil || strings.Contains(e.Error(), "team-secret") {
		t.Fatalf("secret error=%v", e)
	}
	f.services.Settings = botKnowledgeTeamSettings{row: &store.TeamSettings{WebSearchTool: "other:search"}}
	ts, e = BotKnowledgeTools(f.req, knowledgeScope(f), factory)
	if e != nil {
		t.Fatal(e)
	}
	_, e = ts[1].(botRunnableTool).Run(knowledgeCtx(f), map[string]any{"query": "unsupported"})
	if !errors.Is(e, store.ErrBotUnsupported) || m.calls != 2 {
		t.Fatalf("unknown=%v calls=%d", e, m.calls)
	}
}

type knowledgeFlowStore struct {
	store.FlowStore
	saved, yaml string
	calls       int
}

func (s *knowledgeFlowStore) SaveFlow(_ context.Context, n, y string) error {
	s.saved, s.yaml = n, y
	s.calls++
	return nil
}
func TestBotKnowledgeDistillOwnerScopeAndFence(t *testing.T) {
	for _, scope := range []store.BotScope{store.BotScopeTeam, store.BotScopePersonal} {
		t.Run(string(scope), func(t *testing.T) {
			f := newBotFactoryFixture(t)
			f.req.Bot.Scope = scope
			personal, team := &knowledgeFlowStore{}, &knowledgeFlowStore{}
			f.services.PersonalFlows, f.services.Flows = personal, team
			sess, e := f.sessions.Get(f.ctx, &session.GetRequest{AppName: "astonish", UserID: f.req.Bot.OwnerID.String(), SessionID: f.req.Run.SessionID.String()})
			if e != nil {
				t.Fatal(e)
			}
			for _, ev := range []*session.Event{
				{Author: "user", LLMResponse: model.LLMResponse{Content: genai.NewContentFromText("Read the status", "user")}},
				{Author: "agent", LLMResponse: model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "read_file", Args: map[string]any{"path": "/workspace/status"}}}, {FunctionResponse: &genai.FunctionResponse{Name: "read_file", Response: map[string]any{"content": "healthy"}}}}}}},
			} {
				ev.ID = "event"
				ev.Timestamp = time.Now()
				if e := f.sessions.AppendEvent(f.ctx, sess.Session, ev); e != nil {
					t.Fatal(e)
				}
			}
			m := &knowledgeModel{text: "```yaml\nname: status_flow\ndescription: Read status\nnodes:\n  - name: status\n    type: tool\n    tools_selection: [read_file]\n    args:\n      path: /workspace/status\nflow:\n  - from: START\n    to: status\n  - from: status\n    to: END\n```\nflow_name: status_flow"}
			budget, e := bot.NewRunBudget(store.BudgetSpec{MaxRuntimeSeconds: 60}, time.Now())
			if e != nil {
				t.Fatal(e)
			}
			f.req.Budget = budget
			metered, e := provider.NewBudgetLLM(m, budget, provider.BudgetLLMOptions{MaxOutputTokens: 4096, SupportsOutputLimit: true})
			if e != nil {
				t.Fatal(e)
			}
			c := knowledgeCtx(f)
			c.base = agent.WithBotAuxiliaryLLM(c.base, metered)
			ts, e := BotKnowledgeTools(f.req, knowledgeScope(f), nil)
			if e != nil {
				t.Fatal(e)
			}
			got, e := ts[2].(botRunnableTool).Run(c, map[string]any{})
			if e != nil {
				t.Fatal(e)
			}
			target, other := personal, team
			if scope == store.BotScopeTeam {
				target, other = team, personal
			}
			if target.calls != 1 || other.calls != 0 || got["flow_name"] == "" || m.calls != 1 || budget.Usage().OutputTokens != 5 {
				t.Fatalf("result=%v target=%+v other=%+v calls=%d", got, target, other, m.calls)
			}
			// The lease is revoked between model generation and the store write.
			m.after = func() { f.req.Run.Lease.Fence++ }
			_, e = ts[2].(botRunnableTool).Run(c, map[string]any{})
			if !errors.Is(e, store.ErrBotConflict) || target.calls != 1 {
				t.Fatalf("stale fence=%v calls=%d", e, target.calls)
			}
		})
	}
}

func TestBotKnowledgeSearchRejectsRevokedRun(t *testing.T) {
	f := newBotFactoryFixture(t)
	knowledgeSearchSettings(f)
	budget, err := bot.NewRunAccounting(store.BudgetSpec{MaxRuntimeSeconds: 60}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.req.Budget = budget
	m := &knowledgeModel{text: "must not be returned", after: func() { f.req.Run.Lease.Fence++ }}
	ts, err := BotKnowledgeTools(f.req, knowledgeScope(f), func(context.Context, string, string, *config.AppConfig) (model.LLM, error) { return m, nil })
	if err != nil {
		t.Fatal(err)
	}
	got, err := ts[1].(botRunnableTool).Run(knowledgeCtx(f), map[string]any{"query": "current sources"})
	if !errors.Is(err, store.ErrBotConflict) || m.calls != 1 || len(got) != 0 {
		t.Fatalf("revoked run result=%v err=%v calls=%d", got, err, m.calls)
	}
}

func TestBotKnowledgeFactoryPolicyDenial(t *testing.T) {
	f := newBotFactoryFixture(t)
	knowledgeSearchSettings(f)
	m := &knowledgeModel{}
	original := f.cfg.Prepare
	f.cfg.Prepare = func(ctx context.Context, r bot.RunRequest, s *BotChatScope) (*BotChatSafeResources, error) {
		safe, e := original(ctx, r, s)
		if e != nil {
			return nil, e
		}
		helper, e := tools.NewPerplexityWebSearchTool(safe.ChatConfig, func(context.Context, string, string, *config.AppConfig) (model.LLM, error) { return m, nil })
		if e != nil {
			return nil, e
		}
		safe.Catalog.Groups = map[string]*agent.ToolGroup{"knowledge": {Name: "knowledge", Tools: []tool.Tool{helper}}}
		return safe, nil
	}
	res, e := f.constructWorker(t)
	if e != nil {
		t.Fatal(e)
	}
	defer res.Cleanup()
	entry := res.Agent.ToolIndex.FirstPartyToolEntry("perplexity_web_search")
	if entry == nil {
		t.Fatal("missing real helper tool")
	}
	_, e = entry.Tool.(botRunnableTool).Run(knowledgeCtx(f), map[string]any{"query": "blocked"})
	if e == nil || m.calls != 0 {
		t.Fatalf("policy=%v calls=%d", e, m.calls)
	}
}

var _ tools.LLMFactory = provider.GetProvider
