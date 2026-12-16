package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/launcher"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/google/uuid"
	"google.golang.org/adk/model"
)

type submissionEntry struct {
	at                time.Time
	worker, auxiliary bool
}
type submissionToolReturn struct {
	at     time.Time
	name   string
	worker bool
}
type submissionTrace struct {
	mu      sync.Mutex
	entries []submissionEntry
	returns []submissionToolReturn
	stages  []entstore.BotExecutionTiming
}

func (s *submissionTrace) toolReturn(c context.Context, name string, at time.Time) {
	_, worker := agent.BotPrivateWorkerExecution(c)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.returns = append(s.returns, submissionToolReturn{at, name, worker})
}

func (s *submissionTrace) entry(c context.Context, q *model.LLMRequest) {
	_, worker := agent.BotPrivateWorkerExecution(c)
	aux := q.Config != nil && q.Config.ResponseMIMEType == "application/json"
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = append(s.entries, submissionEntry{time.Now(), worker, aux})
}
func (s *submissionTrace) stage(v entstore.BotExecutionTiming) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stages = append(s.stages, v)
}

// Clip nested stage spans to the actual provider boundary. Container-backed
// content reads are reported separately, never described as zero-latency work.
func (s *submissionTrace) assert(t *testing.T, started time.Time) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var firstOwner, firstWorker time.Time
	for i, e := range s.entries {
		kind := "employee"
		if e.worker {
			kind = "worker"
			if firstWorker.IsZero() {
				firstWorker = e.at
			}
		} else if e.auxiliary {
			kind = "auxiliary"
		} else if firstOwner.IsZero() {
			firstOwner = e.at
		}
		t.Logf("SUBMISSION_ENTRY ordinal=%d purpose=%s elapsed=%s", i+1, kind, e.at.Sub(started))
	}
	// Match actual runnable returns to the next worker provider entry. Employee
	// await/status calls and the deliberate final-release gate are not samples.
	measured := 0
	for _, returned := range s.returns {
		if !returned.worker {
			continue
		}
		var next time.Time
		for _, entry := range s.entries {
			if entry.worker && entry.at.After(returned.at) {
				next = entry.at
				break
			}
		}
		if next.IsZero() {
			continue
		}
		var required []entstore.BotExecutionTiming
		for _, span := range s.stages {
			if !submissionRequiredRead(span.Stage) {
				continue
			}
			if span.StartedAt.Before(returned.at) {
				span.StartedAt = returned.at
			}
			if span.EndedAt.After(next) {
				span.EndedAt = next
			}
			if span.EndedAt.After(span.StartedAt) {
				required = append(required, span)
			}
		}
		readTime := entstore.BotExecutionIntervalUnion(required)
		gap := next.Sub(returned.at)
		measured++
		t.Logf("SUBMISSION_TOOL_RETURN tool=%s purpose=worker returned=%s next-model=%s elapsed=%s required-content-home-union=%s submission-overhead=%s", returned.name, returned.at.Sub(started), next.Sub(started), gap, readTime, gap-readTime)
		if gap-readTime >= time.Second {
			t.Errorf("actual worker tool-return-to-next-model overhead=%s want <1s tool=%s", gap-readTime, returned.name)
		}
	}
	if measured < 2 {
		t.Errorf("actual worker browser tool-return samples=%d want >=2", measured)
	}
	if firstOwner.IsZero() || firstWorker.IsZero() {
		t.Fatal("missing actual owner/worker provider entry")
	}
	var spans []entstore.BotExecutionTiming
	for _, v := range s.stages {
		t.Logf("SUBMISSION_STAGE stage=%s duration=%s started=%s ended=%s", launcher.BotFactoryStageName(v.Stage), v.Duration, v.StartedAt.Sub(started), v.EndedAt.Sub(started))
		if !submissionRequiredRead(v.Stage) {
			continue
		}
		if v.StartedAt.Before(started) {
			v.StartedAt = started
		}
		if v.EndedAt.After(firstOwner) {
			v.EndedAt = firstOwner
		}
		if v.EndedAt.After(v.StartedAt) {
			spans = append(spans, v)
		}
	}
	required := entstore.BotExecutionIntervalUnion(spans)
	overhead := firstOwner.Sub(started) - required
	t.Logf("SUBMISSION_LIVE first-employee=%s first-worker=%s required-container-document-read-union=%s unrelated-pre-request=%s catalog-mcp=160 catalog-a2a=1", firstOwner.Sub(started), firstWorker.Sub(started), required, overhead)
	if overhead >= time.Second {
		t.Errorf("unrelated pre-request overhead=%s want <1s excluding required container Home/content/document reads", overhead)
	}
}

// Document bootstrap brackets actual parallel container document opens, not the
// aggregate Startup/Factory spans. Those unrelated stages remain charged.
func submissionRequiredRead(stage entstore.BotExecutionStage) bool {
	return stage == entstore.BotStageContentRead || stage == entstore.BotStageHomeSession || stage == launcher.BotStageFactoryDocuments
}

type submissionMetadataReads struct {
	settings, mcpList, mcpGet, a2aList atomic.Int64
	mu                                 sync.Mutex
	stacks                             map[string]int64
}

// Test-only exact aggregation, bounded to 2048 code-only paths. No arguments,
// contexts, settings values or server configuration are retained.
func (s *submissionMetadataReads) record(kind string) {
	var pcs [64]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	var path strings.Builder
	path.WriteString(kind)
	for {
		frame, more := frames.Next()
		fmt.Fprintf(&path, " <- %s:%d", frame.Function, frame.Line)
		if !more {
			break
		}
	}
	key := path.String()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stacks == nil {
		s.stacks = make(map[string]int64)
	}
	if _, exists := s.stacks[key]; !exists && len(s.stacks) >= 2048 {
		key = "overflow"
	}
	s.stacks[key]++
}

func (s *submissionMetadataReads) logStacks(t *testing.T, scope string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	type entry struct {
		path  string
		count int64
	}
	var entries []entry
	for path, count := range s.stacks {
		entries = append(entries, entry{path, count})
	}
	slices.SortFunc(entries, func(a, b entry) int {
		if a.count > b.count {
			return -1
		}
		if a.count < b.count {
			return 1
		}
		return strings.Compare(a.path, b.path)
	})
	t.Logf("SUBMISSION_STACK_SCOPE scope=%s settings=%d mcp-list=%d paths=%d", scope, s.settings.Load(), s.mcpList.Load(), len(entries))
	for _, e := range entries {
		t.Logf("SUBMISSION_STACK scope=%s count=%d path=%s", scope, e.count, e.path)
	}
}

// Reconcile observed fresh reads to synchronous policy resolution, plus direct
// scoped construction/configuration reads. There is no invented read-total cap:
// live authority checks remain fresh at each actual execution boundary.
func (s *submissionMetadataReads) assertNoDeclarationAmplification(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	policy, discovery, direct := map[string]int64{}, map[string]int64{}, map[string]int64{}
	var declarations, observed int64
	for path, count := range s.stacks {
		if path == "overflow" {
			t.Error("metadata path observer overflow; cannot prove zero declaration reads")
			continue
		}
		kind := strings.Fields(path)[0]
		observed += count
		if strings.Contains(path, ".toolPreprocess:") || strings.Contains(path, ".ProcessRequest:") {
			declarations += count
		}
		if strings.Contains(path, ".newProductionBotMandatePolicy.func1:") {
			policy[kind] += count
			if strings.Contains(path, ".DiscoverBotChatToolResources:") {
				discovery[kind] += count
			}
		} else {
			direct[kind] += count
		}
	}
	n := policy["mcp-get"] // One configured MCP server per fresh resolution.
	t.Logf("SUBMISSION_READ_RECONCILIATION declaration-reads=%d policy-resolutions=%d policy=%v discovery=%v direct-scoped-reads=%v observed-total=%d", declarations, n, policy, discovery, direct, observed)
	if declarations != 0 {
		t.Errorf("declaration policy/discovery reads=%d want ZERO", declarations)
	}
	if n == 0 {
		t.Error("missing observed production policy resolutions")
	}
	for kind, perResolution := range map[string]int64{"settings": 3, "mcp-list": 2, "mcp-get": 1, "a2a-list": 2} {
		if policy[kind] != n*perResolution {
			t.Errorf("policy %s=%d want %d across %d fresh resolutions, independent of catalog size", kind, policy[kind], n*perResolution, n)
		}
	}
	for kind, perResolution := range map[string]int64{"settings": 1, "mcp-list": 2, "mcp-get": 1, "a2a-list": 2} {
		if discovery[kind] != n*perResolution {
			t.Errorf("metadata discovery %s=%d want %d: discover exactly once per policy", kind, discovery[kind], n*perResolution)
		}
	}
	if total := s.settings.Load() + s.mcpList.Load() + s.mcpGet.Load() + s.a2aList.Load(); total != observed {
		t.Errorf("unobserved metadata reads: counters=%d paths=%d", total, observed)
	}
}

type submissionBackend struct {
	*entstore.Store
	reads *submissionMetadataReads
}

func (b *submissionBackend) ForOrg(s string) (store.OrgDataStore, error) {
	o, e := b.Store.ForOrg(s)
	if e != nil {
		return nil, e
	}
	return submissionOrg{o, b.reads}, nil
}

type submissionOrg struct {
	store.OrgDataStore
	reads *submissionMetadataReads
}

func (o submissionOrg) ForTeam(s string) store.TeamDataStore {
	return submissionTeam{o.OrgDataStore.ForTeam(s), o.reads}
}
func (o submissionOrg) OrgMCPServers() store.MCPServerStore {
	return submissionMCP{o.OrgDataStore.OrgMCPServers(), o.reads}
}
func (o submissionOrg) OrgA2AAgents() store.A2AAgentStore {
	return submissionA2A{o.OrgDataStore.OrgA2AAgents(), o.reads}
}

type submissionTeam struct {
	store.TeamDataStore
	reads *submissionMetadataReads
}

func (o submissionTeam) Settings() store.SettingsStore {
	return submissionSettings{o.TeamDataStore.Settings(), o.reads}
}
func (o submissionTeam) MCPServers() store.MCPServerStore {
	return submissionMCP{o.TeamDataStore.MCPServers(), o.reads}
}
func (o submissionTeam) A2AAgents() store.A2AAgentStore {
	return submissionA2A{o.TeamDataStore.A2AAgents(), o.reads}
}

type submissionSettings struct {
	store.SettingsStore
	reads *submissionMetadataReads
}

func (s submissionSettings) Get(c context.Context) (*store.TeamSettings, error) {
	s.reads.settings.Add(1)
	s.reads.record("settings")
	return s.SettingsStore.Get(c)
}

type submissionMCP struct {
	store.MCPServerStore
	reads *submissionMetadataReads
}

func (s submissionMCP) List(c context.Context) ([]store.MCPServer, error) {
	s.reads.mcpList.Add(1)
	s.reads.record("mcp-list")
	return s.MCPServerStore.List(c)
}
func (s submissionMCP) Get(c context.Context, n string) (*store.MCPServer, error) {
	s.reads.mcpGet.Add(1)
	s.reads.record("mcp-get")
	return s.MCPServerStore.Get(c, n)
}

type submissionA2A struct {
	store.A2AAgentStore
	reads *submissionMetadataReads
}

func (s submissionA2A) List(c context.Context) ([]store.A2AAgent, error) {
	s.reads.a2aList.Add(1)
	s.reads.record("a2a-list")
	return s.A2AAgentStore.List(c)
}

// Metadata-only integrations must never start: the unreachable endpoints and
// missing executable deliberately make any accidental discovery fail closed.
func seedSubmissionCatalog(t *testing.T, c context.Context, b *entstore.Store, org string) {
	t.Helper()
	seedSubmissionCatalogSize(t, c, b, org, 160)
}

func seedSubmissionCatalogSize(t *testing.T, c context.Context, b *entstore.Store, org string, toolCount int) {
	t.Helper()
	o, e := b.ForOrg(org)
	if e != nil {
		t.Fatal(e)
	}
	var entries []map[string]any
	for i := 0; i < toolCount; i++ {
		entries = append(entries, map[string]any{"name": fmt.Sprintf("email_thread_action_%03d", i), "description": "Read configured email thread metadata and attachments", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"thread_id": map[string]any{"type": "string"}, "page": map[string]any{"type": "integer"}, "filters": map[string]any{"type": "object", "properties": map[string]any{"sender": map[string]any{"type": "string"}}}}}})
	}
	raw, e := json.Marshal(entries)
	if e != nil {
		t.Fatal(e)
	}
	yes := true
	if e = o.ForTeam("team").MCPServers().Save(c, &store.MCPServer{Name: "submission-email", Transport: "stdio", Command: "/nonexistent/submission-metadata-only", Enabled: &yes, CachedTools: raw}); e != nil {
		t.Fatal(e)
	}
	card := json.RawMessage(`{"name":"Submission remote","url":"http://127.0.0.1:1","preferredTransport":"JSONRPC","protocolVersion":"0.3.0","skills":[{"id":"thread-review","name":"Review thread","description":"Review configured thread","tags":["email"]}]}`)
	if e = o.ForTeam("team").A2AAgents().Save(c, &store.A2AAgent{Name: "submission-remote", URL: "http://127.0.0.1:1", Enabled: &yes, CachedCard: card}); e != nil {
		t.Fatal(e)
	}
}

// This is production mandate preparation (membership, network, scoped config,
// metadata, disable filtering), not the launcher microbenchmark. Repeat calls
// must remain fresh while avoiding reconstruction of all first-party schemas.
func TestBotModelSubmissionMetadataLatency(t *testing.T) {
	platform, owner := setupChannelResolverFixture(t, "submission-latency", "team", "telegram", "submission")
	db := platform.(*entstore.Store)
	orgs, e := db.Organizations().List(t.Context())
	if e != nil || len(orgs) != 1 {
		t.Fatalf("orgs: %v %v", orgs, e)
	}
	org := orgs[0].Slug
	p := execution.Principal{Kind: execution.PrincipalKindUser, Authentication: execution.AuthMethodPlatformJWT, Surface: execution.SurfaceStudio, Subject: owner, OrgSlug: org, TeamSlug: "team", Authenticated: true, Scopes: []string{"chat", "tool:execute"}}
	c, e := execution.WithPrincipal(t.Context(), p)
	if e != nil {
		t.Fatal(e)
	}
	seedSubmissionCatalog(t, c, db, org)
	reads := &submissionMetadataReads{}
	backend := &submissionBackend{db, reads}
	resolve := newProductionBotMandatePolicy(backend, &config.AppConfig{})
	ref := store.BotMandateRef{ID: uuid.New(), BotID: uuid.New(), Revision: 1, OwnerID: owner, OrgSlug: org, TeamSlug: "team"}
	if _, e = resolve(c, ref); e != nil {
		t.Fatal(e)
	} // cold static declarations are separate
	const iterations = 20
	var durations []time.Duration
	for i := 0; i < iterations; i++ {
		start := time.Now()
		policy, e := resolve(c, ref)
		durations = append(durations, time.Since(start))
		if e != nil {
			t.Fatal(e)
		}
		var resources []string
		for _, constraint := range policy.Constraints {
			if constraint.Action == execution.CapabilityToolExecute {
				resources = append(resources, constraint.Resources...)
			}
		}
		if !slices.Contains(resources, "mcp:submission-email/email_thread_action_159") || !slices.Contains(resources, "a2a/a2a_submission_remote_thread_review") {
			t.Fatalf("production catalog missing metadata: %v", resources)
		}
	}
	slices.Sort(durations)
	median := durations[len(durations)/2]
	t.Logf("SUBMISSION_METADATA catalog-mcp=160 catalog-a2a=1 iterations=%d median=%s p95=%s fresh-settings=%d fresh-mcp-list=%d fresh-mcp-get=%d fresh-a2a-list=%d", iterations, median, durations[19], reads.settings.Load(), reads.mcpList.Load(), reads.mcpGet.Load(), reads.a2aList.Load())
	if reads.settings.Load() != (iterations+1)*3 || reads.mcpList.Load() != (iterations+1)*2 || reads.mcpGet.Load() != iterations+1 || reads.a2aList.Load() != (iterations+1)*2 {
		t.Fatal("each resolution must read fresh authority and discover metadata exactly once")
	}
	// Shared CI runners execute many packages in parallel; observed medians
	// there were 12-23ms versus ~2ms locally, all spent in the required fresh
	// scoped reads (settings/MCP/A2A), not schema reconstruction. The bound
	// guards against regressing to full schema rebuilds (hundreds of ms).
	if median >= 50*time.Millisecond {
		t.Fatalf("pre-submission mandate metadata median=%s; want <50ms, without full schema reconstruction", median)
	}
}

func TestSubmissionRequiredReadAttribution(t *testing.T) {
	for _, stage := range []entstore.BotExecutionStage{entstore.BotStageContentRead, entstore.BotStageHomeSession, launcher.BotStageFactoryDocuments} {
		if !submissionRequiredRead(stage) {
			t.Errorf("actual required read %s charged as overhead", launcher.BotFactoryStageName(stage))
		}
	}
	for _, stage := range []entstore.BotExecutionStage{entstore.BotStageStartup, entstore.BotStageFactory, launcher.BotStageFactoryPrepare, launcher.BotStageFactoryChat, entstore.BotStagePreflight} {
		if submissionRequiredRead(stage) {
			t.Errorf("aggregate or guard stage %s wrongly excluded", launcher.BotFactoryStageName(stage))
		}
	}
}
