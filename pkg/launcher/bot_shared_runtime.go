package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"reflect"
	"strings"
	"sync"

	"github.com/SAP/astonish/pkg/agent"
	"github.com/SAP/astonish/pkg/api"
	"github.com/SAP/astonish/pkg/bot"
	"github.com/SAP/astonish/pkg/chatruntime"
	"github.com/SAP/astonish/pkg/common"
	"github.com/SAP/astonish/pkg/config"
	"github.com/SAP/astonish/pkg/credentials"
	"github.com/SAP/astonish/pkg/execution"
	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/store"
	"github.com/SAP/astonish/pkg/store/entstore"
	"github.com/SAP/astonish/pkg/tools"
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

// BotScopedChatConfig resolves the same settings cascade as Chat, reading every
// authorized layer strictly before exposing any configured capability. Bootstrap
// provider configuration and a viewer's personal settings are not fallbacks.
func BotScopedChatConfig(ctx context.Context, scope *BotChatScope) (*config.AppConfig, error) {
	if scope == nil || scope.Services == nil {
		return nil, store.ErrBotUnsupported
	}
	return botKnowledgeSearchConfig(ctx, scope.Services)
}

// newBotScopedChatRuntime is an owner-scope adapter, not an agent recipe. All
// ordinary executables, indexes, children, plans, flows and drills are Chat's.
func newBotScopedChatRuntime(ctx context.Context, cfg *ChatFactoryConfig, in *botChatDependencies) (_ *ChatFactoryResult, err error) {
	b := in.binding
	hooks := ChatRuntimeHooks{Context: botSharedBinding{b}, Dispatch: botSharedDispatch{b}, ModelPreparation: botSharedModelPreparation{b}}
	d := ChatRuntimeDependencies{Config: cfg, LLM: in.llm, Sessions: in.scope.Sessions, SessionID: b.req.Run.SessionID.String(), ContextWindow: in.contextWindow, DrillBudget: b.req.Budget}
	if b.workerOnly {
		hooks.ExcludedTools = []string{"ask_user", "employee_chat"}
		// Children are admitted only after this worker's own delegation manager
		// created their fresh session; never by ID shape or ambient values.
		b.workerChildren = &botWorkerChildren{}
		d.OnChildSession = b.workerChildren.record(b.req.Run.SessionID.String())
	}
	control := b.req.Run.ControlOnly() && !botFactoryInteractive(b.req) && b.req.Mandate == nil
	if control {
		d.Catalog = &ChatCatalog{}
	} else {
		if in.safe.Catalog == nil || in.safe.Catalog.Pool == nil || in.safe.Catalog.Prepared || in.safe.ChatConfig == nil {
			return nil, fmt.Errorf("%w: Bot requires shared scoped Chat resources", store.ErrBotUnsupported)
		}
		local := *cfg
		local.AppConfig = in.safe.ChatConfig
		local.WorkspaceDir = in.safe.WorkspaceDir
		d.Config = &local
		r := *in.safe.Catalog
		r.LLM = in.llm
		d.Resources = &r
		d.UseScopedEngines = true
		endCredentials := observeBotFactoryStage(ctx, BotStageFactoryCredentials)
		redactor := credentials.NewRedactor()
		redactor.HydrateFromStore(in.credentials)
		endCredentials(nil)
		scope := chatruntime.ResourceScopeTeam
		if b.req.Bot.Scope == store.BotScopePersonal {
			scope = chatruntime.ResourceScopePersonal
		}
		var providerFactory tools.LLMFactory
		if factory := in.safe.ProviderFactory; factory != nil {
			providerFactory = func(ctx context.Context, name, modelName string, app *config.AppConfig) (model.LLM, error) {
				if err := b.check(ctx); err != nil {
					return nil, err
				}
				llm, err := factory(provider.WithConfinedProviderSecrets(ctx), name, modelName, app)
				if err != nil {
					return nil, err
				}
				if llm == nil {
					return nil, store.ErrBotUnsupported
				}
				// Search is an auxiliary model call, not an unmetered tool escape.
				return provider.NewBudgetLLM(llm, b.req.Budget, provider.BudgetLLMOptions{MaxOutputTokens: 4096, SupportsOutputLimit: true})
			}
		}
		var selectors chatruntime.SandboxSelectors
		services := in.scope.Services
		if in.safe.SandboxTemplates != nil {
			recipe, err := ResolveBotSandboxRecipe(b.owner, in.safe.SandboxTemplates, b.req.Version.SandboxTemplate)
			if err != nil {
				return nil, err
			}
			selectors = recipe.Selectors()
			// The immutable Bot version selects its recipe, not a viewer/team
			// settings TemplateName. All other scoped settings remain unchanged.
			localServices := *services
			localServices.Settings = botRecipeSettings{SettingsStore: services.Settings, template: recipe.Template}
			services = &localServices
		}
		endInputs := observeBotFactoryStage(ctx, BotStageFactoryInputs)
		inputs, e := chatruntime.Build(ctx, chatruntime.BuildOptions{Templates: selectors, ProviderFactory: providerFactory, Principal: b.req.Principal, Services: services, ResourceScope: scope, AppConfig: local.AppConfig, Pool: r.Pool, LLM: in.llm, Redactor: redactor, FilesystemSkills: r.FilesystemSkills, FallbackPolicy: chatruntime.FallbackForbidden})
		endInputs(e)
		if e != nil {
			return nil, e
		}
		d.Inputs = inputs
		d.Cleanup = func() { _ = inputs.Close() }
		defer func() {
			if err != nil {
				_ = inputs.Close()
			}
		}()
		owner, e := inputs.Bind(b.owner)
		if e != nil {
			return nil, e
		}
		b.owner = withoutGenericBotMemory(credentials.WithRedactor(tools.WithTaskResultStore(store.WithSessionID(owner, d.SessionID), tools.NewTaskResultStore()), redactor))
		if b.req.Mandate != nil && b.research != nil {
			grant := b.req.Mandate.Authorization.Snapshot().PublicResearch
			if grant != nil && grant.Route.Engine == execution.BotSearchPerplexity && providerFactory != nil && local.AppConfig.General.WebSearchTool == "perplexity:perplexity_web_search" {
				guard, e := BotConfiguredResearchTool(ctx, b.req, in.scope, nil, nil, b.research)
				if e != nil {
					return nil, e
				}
				b.sharedResearch = guard.(*botConfiguredResearchTool)
				b.sharedResearch.sharedResearchAdapter = true
				in.safe.PolicyRuntime.Classifier = WithBotMandatedReadClassifier(in.safe.PolicyRuntime.Classifier, []tool.Tool{guard})
			}
		}
		// Shared configured search uses the same freshly resolved provider binding in
		// interactive and autonomous runs. Classification records the effect of an
		// already-authorized dispatch; it does not grant search authority.
		in.safe.PolicyRuntime.Classifier = botScopedSearchClassifier{services: in.scope.Services, config: local.AppConfig, fallback: in.safe.PolicyRuntime.Classifier}
		b.owner = agent.WithBotPolicyRuntime(b.owner, in.safe.PolicyRuntime)
		if !botFactoryInteractive(b.req) || b.workerOnly {
			classifier := botSharedMCPClassifier{owner: b.owner, fallback: in.safe.PolicyRuntime.Classifier, targets: map[string]agent.MCPToolBinding{}}
			for _, group := range agent.RequestMCPGroupsFromContext(b.owner) {
				for _, set := range group.Toolsets {
					proxies, err := set.Tools(nil)
					if err != nil {
						return nil, err
					}
					for _, proxy := range proxies {
						if target, ok := agent.LazyMCPToolBinding(proxy); ok {
							classifier.targets[target.Identity()] = target
						}
					}
				}
			}
			in.safe.PolicyRuntime.Classifier = classifier
			b.owner = agent.WithBotPolicyRuntime(b.owner, in.safe.PolicyRuntime)
		}
		// Bootstrap/channel email is never inherited by a Bot. Build the same
		// scoped transport as Studio, retaining Bot's exact authorization adapter.
		r.EmailTools = nil
		if r.Backend != nil {
			r.EmailTools, e = ScopedChatEmailTools(ScopedChatEmailOptions{Inputs: inputs, Scope: scope, Backend: r.Backend, Client: sandbox.GetPoolClientFromContext(b.owner, r.Pool, d.SessionID), SessionID: d.SessionID})
			if e != nil {
				return nil, e
			}
			if !botFactoryInteractive(b.req) || b.workerOnly {
				r.EmailTools = bindBotScopedEmailTools(r.EmailTools, b.req, in.scope.Services)
				in.safe.PolicyRuntime.Classifier = WithBotEmailClassifier(in.safe.PolicyRuntime.Classifier, r.EmailTools)
				b.owner = agent.WithBotPolicyRuntime(b.owner, in.safe.PolicyRuntime)
			}
		}
		d.Redactor = redactor
		d.Credentials = credentials.NewStoreAdapter(in.credentials)
		memory, e := BotMemoryTools(b.req, in.scope)
		if e != nil {
			return nil, e
		}
		// Missing Bot memory never exposes the owner-wide generic handlers.
		if len(memory) == 0 {
			hooks.ExcludedTools = append(hooks.ExcludedTools, "memory_save", "memory_search", "memory_get", "memory_delete")
		}
		hooks.ScopedTools = append(hooks.ScopedTools, memory...)
		schedules, e := BotScheduleTools(b.req, in.scope)
		if e != nil {
			return nil, e
		}
		hooks.ScopedTools = append(hooks.ScopedTools, schedules...)
		question, e := botWorkflowQuestionTool(b.req, in.scope)
		if e != nil {
			return nil, e
		}
		hooks.ScopedTools = append(hooks.ScopedTools, question)
		work, e := newBotWorkTools(b)
		if e != nil {
			return nil, e
		}
		hooks.AdditionalTools = append(hooks.AdditionalTools, work...)
		skills, e := newBotSkillTools(b, in.scope)
		if e != nil {
			return nil, e
		}
		hooks.AdditionalTools = append(hooks.AdditionalTools, skills...)
		tasks, e := newBotTaskTools(b)
		if e != nil {
			return nil, e
		}
		hooks.AdditionalTools = append(hooks.AdditionalTools, tasks...)
		if b.tasks != nil {
			in.safe.PolicyRuntime.Classifier = WithBotTaskClassifier(in.safe.PolicyRuntime.Classifier, tasks)
			if !botFactoryInteractive(b.req) || b.workerOnly {
				b.owner = agent.WithBotPolicyRuntime(b.owner, in.safe.PolicyRuntime)
			}
		}
		if !botFactoryInteractive(b.req) || b.workerOnly {
			checkpoint, checkpointErr := bot.DecodeApprovalCheckpoint(b.req.Run.Checkpoint, b.req.Run)
			forceCapture := checkpointErr == nil && checkpoint.Format == bot.ApprovalCheckpointFormat
			in.safe.PolicyRuntime.Classifier = botCapturedDrillClassifier{owner: b.owner, fallback: in.safe.PolicyRuntime.Classifier, forceCapture: forceCapture}
			b.owner = agent.WithBotPolicyRuntime(b.owner, in.safe.PolicyRuntime)
		}
		// Only genuine Bot extensions belong here. Ordinary tools in an old daemon
		// bundle are deliberately not substituted into the shared catalog.
		for _, t := range in.safe.Tools {
			if t == nil {
				return nil, store.ErrBotUnsupported
			}
			if t.Name() == "publish_file" {
				hooks.AdditionalTools = append(hooks.AdditionalTools, t)
			}
		}
	}
	// Committed advisory retrieval is a local readonly capability in both the
	// Employee and private execution modes; it requires no execution discovery.
	recall, e := newBotKnowledgeRecallTools(in.scope.KnowledgeRecall, func(c context.Context) error { return b.check(b.bind(c)) })
	if e != nil {
		return nil, e
	}
	hooks.AdditionalTools = append(hooks.AdditionalTools, recall...)
	if len(recall) > 0 {
		in.safe.PolicyRuntime.Classifier = botCommittedRecallClassifier{tool: "bot_knowledge_get", fallback: botCommittedRecallClassifier{tool: "bot_knowledge_search", fallback: in.safe.PolicyRuntime.Classifier}}
		b.owner = agent.WithBotPolicyRuntime(b.owner, in.safe.PolicyRuntime)
	}
	endMemory := observeBotFactoryStage(ctx, BotStageFactoryMemory)
	memory, e := b.currentMemory(ctx)
	endMemory(e)
	if e != nil {
		return nil, e
	}
	endGuidance := observeBotFactoryStage(ctx, BotStageFactoryGuidance)
	workspace, e := b.tasks.guidance(ctx)
	endGuidance(e)
	if e != nil {
		return nil, e
	}
	provenance, e := b.priorRetrievalContext(ctx)
	if e != nil {
		return nil, e
	}
	hooks.Prompt = botSharedPrompt(memory + workspace + provenance)
	if d.Resources != nil && d.Resources.Backend != nil {
		backend := d.Resources.Backend
		b.owner = common.WithCompletedRecordingReader(b.owner, func(call context.Context, filename string) (io.ReadCloser, error) {
			if path.Dir(filename) != "/tmp/astonish-recordings" || path.Clean(filename) != filename || strings.ContainsAny(filename, "\\\x00\r\n") {
				return nil, store.ErrBotInvalid
			}
			bound := b.bind(call)
			if err := b.check(bound); err != nil {
				return nil, err
			}
			return backend.PullFile(bound, b.req.Run.SessionID.String(), filename)
		})
	}
	proposal, e := newBotProposalTool(b)
	if e != nil {
		return nil, e
	}
	if proposal != nil {
		proposal, e = agent.NewBotProposalCaptureTool(proposal)
		if e != nil {

			return nil, e
		}
		hooks.NativeTools = append(hooks.NativeTools, proposal)
	}

	originalArtifactSink := common.GeneratedArtifactSinkFromContext(b.owner)
	if b.workerOnly {
		b.owner = common.WithGeneratedArtifactSink(b.owner, &employeeCorrectionArtifactSink{sink: originalArtifactSink, inspection: newEmployeeArtifactInspection(b, in.scope)})
	}
	b.owner = api.WithEmployeeArtifactCorrectionBinder(b.owner, func(call context.Context, inspected store.BotArtifact) (context.Context, error) {
		inspection := newEmployeeArtifactInspection(b, in.scope)
		record, err := inspection.resolve(call, inspected.ID)
		if err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(record.BotArtifact, inspected) {
			return nil, store.ErrBotForbidden
		}
		sink := originalArtifactSink
		if sink == nil {
			return nil, store.ErrBotUnsupported
		}
		return common.WithGeneratedArtifactSink(call, &employeeCorrectionArtifactSink{sink: sink, inspection: inspection}), nil
	})
	employee := !b.workerOnly && !b.researchOnly && bot.EmployeeChatServiceFromContext(b.owner) != nil
	if employee && !control && !b.req.Run.ControlOnly() && (b.req.Run.TitleConfirmation == nil || b.req.Run.TitleConfirmation.State != store.BotTitleConfirmationNeedsQuestion) {
		artifactInspection := newEmployeeArtifactInspection(b, in.scope)
		artifactTool, err := artifactInspection.tool()
		if err != nil {
			return nil, err
		}
		hooks.NativeTools = append(hooks.NativeTools, artifactTool)
		d.LLM = &employeeArtifactInspectionLLM{LLM: d.LLM, inspection: artifactInspection}
		// The Employee owns IDENTITY.md, its MEMORY.md notes and saved
		// references; this sealed adapter is its only file write path.
		if in.scope != nil && in.scope.Services != nil && in.scope.Services.BotFilesFactory != nil {
			selfTool, err := newBotSelfFilesTool(b, in.scope)
			if err != nil {
				return nil, err
			}
			hooks.NativeTools = append(hooks.NativeTools, selfTool)
		}
	}
	if employee {
		var employeeTools []tool.Tool
		employeeTools = append(employeeTools, hooks.NativeTools...)
		// Schedule inspection is scoped local metadata, not a delegation to a
		// tool-enabled worker. Keep it available during a paused conversation.
		inspection, err := newBotScheduleInspectionTool(b, in.scope)
		if err != nil {
			return nil, err
		}
		employeeTools = append(employeeTools, inspection)
		orchestrate, err := functiontool.New(functiontool.Config{Name: "employee_chat", Description: "Send a request to private tool-enabled Chat. Empty worker_id starts; exact returned worker_id follows up in the same history. Results are private evidence, not owner speech."}, func(ctx tool.Context, request bot.EmployeeChatRequest) (*bot.EmployeeChatResult, error) {
			bound := b.bind(ctx)
			if err := b.check(bound); err != nil {
				return nil, err
			}
			service := bot.EmployeeChatServiceFromContext(bound)
			if service == nil {
				return nil, store.ErrBotUnsupported
			}
			return service.Send(bound, request)
		})
		if err != nil {
			return nil, err
		}
		sealed, err := agent.NewBotEmployeeChatTool(orchestrate, func(ctx tool.Context) (tool.Context, error) {
			if b.workerOnly || b.researchOnly || b.req.Run.ControlOnly() || b.req.Run.TitleConfirmation != nil && b.req.Run.TitleConfirmation.State == store.BotTitleConfirmationNeedsQuestion || ctx.SessionID() != b.req.Run.SessionID.String() {
				return nil, store.ErrBotForbidden
			}
			bound := b.bind(ctx)
			if err := b.check(bound); err != nil {
				return nil, err
			}
			return botBoundToolContext{Context: ctx, owner: bound}, nil
		})
		if err != nil {
			return nil, err
		}
		employeeTools = append(employeeTools, sealed)
		if bot.EmployeeWorkerControlServiceFromContext(b.owner) != nil && !control && (b.req.Run.TitleConfirmation == nil || b.req.Run.TitleConfirmation.State != store.BotTitleConfirmationNeedsQuestion) {
			controls, controlErr := agent.NewBotEmployeeWorkerControlTools(&b.req, func(call tool.Context) (tool.Context, error) {
				if b.workerOnly || b.researchOnly || b.req.Run.ControlOnly() || b.req.Run.TitleConfirmation != nil && b.req.Run.TitleConfirmation.State == store.BotTitleConfirmationNeedsQuestion || call.SessionID() != b.req.Run.SessionID.String() {
					return nil, store.ErrBotForbidden
				}
				bound := b.bind(call)
				if err := b.check(bound); err != nil {
					return nil, err
				}
				return botBoundToolContext{Context: call, owner: bound}, nil
			})
			if controlErr != nil {

				return nil, controlErr
			}
			employeeTools = append(employeeTools, controls...)
		}

		hooks.NativeTools = employeeTools
	}
	hooks.FinalizeToolView = func(_ context.Context, view ChatToolView) (ChatToolView, error) {
		// Capture engine adapters from the full guarded catalog before narrowing.
		for _, t := range directCodeTools(view.Tools, agent.SortedGroups(view.Groups)) {
			shared, ok := t.(*chatRuntimeTool)
			if !ok {
				continue
			}
			switch t.Name() {
			case "web_fetch":
				b.publicFetch, _ = shared.chatRuntimeRunnable.(*sandbox.NodeTool)
			case "perplexity_web_search":
				b.taskSearch = shared.chatRuntimeRunnable
				if b.sharedResearch != nil {
					b.sharedResearch.shared = shared.chatRuntimeRunnable.Run
				}
				b.taskSearchConfig = d.Config.AppConfig
			}
		}
		if b.researchOnly {
			var reads []tool.Tool
			for _, t := range directCodeTools(view.Tools, agent.SortedGroups(view.Groups)) {
				if t.Name() == "perplexity_web_search" || t.Name() == "web_fetch" {
					reads = append(reads, t)
				}
			}
			return ChatToolView{Tools: reads, Direct: true}, nil
		}
		if employee {
			employeeTools := append([]tool.Tool(nil), view.NativeTools...)
			for _, t := range directCodeTools(view.Tools, agent.SortedGroups(view.Groups)) {
				if wrapped, ok := t.(*chatRuntimeTool); ok {
					if _, pinned := wrapped.chatRuntimeRunnable.(*botKnowledgeRecallTool); pinned {
						employeeTools = append(employeeTools, t)
						continue
					}
				}
				switch t.Name() {
				case "ask_user", botWorkReadTool, botWorkUpdateTool, botEvidenceReadTool, botCheckWorkTool:
					employeeTools = append(employeeTools, t)
				}
			}

			// Selected scoped handlers remain guarded; sealed local controls stay native.
			native := view.NativeTools
			return ChatToolView{Tools: employeeTools[len(native):], NativeTools: native, Direct: true}, nil
		}
		if control {
			return ChatToolView{NativeTools: view.NativeTools, Direct: true}, nil
		}
		if b.workerOnly {
			workerTools := directCodeTools(view.Tools, agent.SortedGroups(view.Groups))
			var filtered []tool.Tool
			for _, t := range workerTools {
				if t.Name() != "ask_user" && t.Name() != "employee_chat" {
					filtered = append(filtered, t)
				}
			}
			workerGroups := map[string]*agent.ToolGroup{}
			for name, group := range view.Groups {
				if group.Name == "a2a" {
					copy := *group
					copy.Tools = append([]tool.Tool(nil), group.Tools...)
					workerGroups[name] = &copy
					var rest []tool.Tool
					for _, t := range filtered {
						found := false
						for _, a := range group.Tools {
							if t == a {
								found = true
							}
						}
						if !found {
							rest = append(rest, t)
						}
					}
					filtered = rest
				} else if strings.HasPrefix(group.Name, "mcp:") && len(group.Toolsets) > 0 {
					copy := *group
					copy.Tools = nil
					copy.Toolsets = append([]tool.Toolset(nil), group.Toolsets...)
					workerGroups[name] = &copy
				}
			}
			return ChatToolView{Tools: filtered, Groups: workerGroups, NativeTools: view.NativeTools}, nil
		}
		return view, nil
	}
	hooks.FinalizeChildToolView = func(_ context.Context, view ChatToolView) (ChatToolView, error) {
		return ChatToolView{Tools: botChildWorkTools(view.Tools), Groups: botChildWorkGroups(view.Groups)}, nil
	}
	hooks.FinalizeProviderTools = func(ts []tool.Tool) ([]tool.Tool, error) {
		if employee || control || b.researchOnly || (b.req.Mandate == nil && !botFactoryInteractive(b.req)) {
			return ts, nil
		}
		for i, candidate := range ts {
			name := candidate.Name()
			if name != "search_tools" && name != "describe_tools" {
				continue
			}
			wrapped, e := agent.NewBotDiscoveryTool(candidate, func(call tool.Context) (tool.Context, error) {
				if call == nil || call.SessionID() == "" {
					return nil, store.ErrBotForbidden
				}
				bound := botBoundToolContext{Context: call, owner: b.bind(call)}
				if e := b.check(bound); e != nil {
					return nil, e
				}
				for _, disabled := range store.DisabledToolsFromContext(bound) {
					if disabled == name {
						return nil, store.ErrBotForbidden
					}
				}
				if botFactoryInteractive(b.req) {
					if e := b.req.Authorization.AuthorizeTool(bound, name); e != nil {
						return nil, e
					}
				} else if e := (execution.CapabilityAuthorizer{}).Authorize(b.req.Principal, execution.CapabilityToolExecute); e != nil {
					return nil, e
				}
				return bound, nil
			})
			if e != nil {

				return nil, e
			}
			ts[i] = wrapped
		}

		return ts, nil
	}
	endChat := observeBotFactoryStage(ctx, BotStageFactoryChat)
	wired, e := NewScopedChatRuntime(b.owner, d, hooks)
	endChat(e)
	if e != nil {
		return nil, e
	}
	b.owner = common.WithGeneratedImageObserver(b.owner, wired.ChatAgent.EnqueueGeneratedImage)
	if mgr := wired.ChatAgent.SubAgentManager; mgr != nil {
		mgr.AppName = "astonish"
		mgr.UserID = b.req.Bot.OwnerID.String()
	}
	if !b.workerOnly {
		if e = restoreBotPlan(ctx, wired.ChatAgent, in.scope, d.SessionID, b.req.Bot.OwnerID.String()); e != nil {
			wired.Cleanup()
			return nil, e
		}
	}
	return wired, nil
}

// newBotScheduleInspectionTool exposes only the genuine scoped schedule reader.
// It cannot mutate schedules, create workers, or dispatch sandbox tools.
func newBotScheduleInspectionTool(b *botFactoryBinding, scope *BotChatScope) (tool.Tool, error) {
	schedules, err := BotScheduleTools(b.req, scope)
	if err != nil {
		return nil, err
	}
	reader := schedules[0].(botRunnableTool)
	return functiontool.New(functiontool.Config{Name: reader.Name(), Description: reader.Declaration().Description}, func(ctx tool.Context, args tools.ListScheduledJobsArgs) (botScheduleListResult, error) {
		if ctx == nil || b.workerOnly || b.researchOnly || ctx.SessionID() != b.req.Run.SessionID.String() {
			return botScheduleListResult{}, store.ErrBotForbidden
		}
		bound := botBoundToolContext{Context: ctx, owner: b.bind(ctx)}
		if err := b.check(bound); err != nil {
			return botScheduleListResult{}, err
		}
		for _, disabled := range store.DisabledToolsFromContext(bound) {
			if disabled == reader.Name() {
				return botScheduleListResult{}, store.ErrBotForbidden
			}
		}
		if b.req.Mandate != nil {
			if err := b.req.Mandate.Authorization.Authorize(execution.CapabilityToolExecute, reader.Name()); err != nil {
				return botScheduleListResult{}, err
			}
		}
		if botFactoryInteractive(b.req) {
			if err := b.req.Authorization.AuthorizeTool(bound, reader.Name()); err != nil {
				return botScheduleListResult{}, err
			}
		}
		if err := b.req.Budget.ReserveTool(bound, reader.Name()); err != nil {
			return botScheduleListResult{}, err
		}
		// Reuse the repository reader and its exact-call observation attestation;
		// never use the generic scheduler or trust model-provided result JSON.
		repo := scope.Services.Bots
		jobs := scope.Services.Scheduler
		if b.req.Bot.Scope == store.BotScopePersonal {
			repo, jobs = scope.Services.PersonalBots, scope.Services.PersonalScheduler
		}
		return (botScheduleTools{request: b.req, repo: repo, services: scope.Services, scheduler: jobs}).list(bound, args)
	})
}

type botSharedPrompt string

func (p botSharedPrompt) AddPrompt(_ context.Context, b *agent.SystemPromptBuilder) error {
	b.BuildOverride = func(clone *agent.SystemPromptBuilder) string {
		plain := *clone
		plain.BuildOverride = nil
		return plain.Build() + string(p)
	}
	return nil
}

type botSharedModelPreparation struct{ b *botFactoryBinding }

func (h botSharedModelPreparation) Begin(ctx context.Context) context.Context {
	if h.b.declarations == nil {
		return h.b.bind(ctx)
	}
	return h.b.declarations.begin(h.b.bind(ctx))
}
func (h botSharedModelPreparation) End() { h.b.declarations.close() }

type botSharedBinding struct{ b *botFactoryBinding }

func (h botSharedBinding) Bind(ctx context.Context) (context.Context, error) {
	bound := h.b.bind(ctx)
	if conversation, ok := ctx.Value(botWorkerConversationKey{}).(botWorkerConversation); ok && conversation.binding == h.b && conversation.id == h.b.conversationID {
		bound = context.WithValue(bound, botWorkerConversationKey{}, conversation)
	}
	// ADK passes the original invocation to declaration processors, not the
	// InstructionProvider's preparation context. Borrow only the active bounded
	// read operation; every SQL/lease/membership check below still runs. Never
	// create a declaration lifetime here: standalone dispatch owns its own reads.
	if reads := h.b.declarations; reads != nil {
		reads.mu.Lock()
		bound = entstore.WithBotContentReadOperationFromContext(bound, reads.owner)
		reads.mu.Unlock()
	}
	if err := h.b.check(bound); err != nil {
		return nil, err
	}
	// The progressive bridge already authorized this exact invocation. Owner
	// rebinding must retain its private one-use token, not ambient caller values.
	return agent.PreserveBotInvocationHandoff(api.PreserveCapturedDrillOccurrence(bound, ctx), ctx), nil
}

type botWorkerConversationKey struct{}

// botWorkerChildren records child sessions created by one private worker's
// delegation manager, rooted at the physical run session.
type botWorkerChildren struct {
	mu  sync.Mutex
	ids map[string]struct{}
}

func (c *botWorkerChildren) record(root string) func(string, string) {
	return func(parent, child string) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if child == "" || child == root {
			return
		}
		if _, known := c.ids[parent]; parent != root && !known {
			return
		}
		if c.ids == nil {
			c.ids = map[string]struct{}{}
		}
		c.ids[child] = struct{}{}
	}
}

func (c *botWorkerChildren) has(id string) bool {
	if c == nil || id == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.ids[id]
	return ok
}

type botWorkerConversation struct {
	binding *botFactoryBinding
	id      string
}

type botWorkerExecutionContext struct {
	tool.Context
	sessionID    string
	conversation botWorkerConversation
}

func (c botWorkerExecutionContext) SessionID() string { return c.sessionID }
func (c botWorkerExecutionContext) Value(key any) any {
	if key == (botWorkerConversationKey{}) {
		return c.conversation
	}
	return c.Context.Value(key)
}

type botSharedDispatch struct{ b *botFactoryBinding }

// BindPreparedPlan admits only the factory-only saved continuation. The entry
// uses the physical run session, while nested dispatch retains private provenance.
func (h botSharedDispatch) BindPreparedPlan(ctx tool.Context) (tool.Context, error) {
	if !h.b.workerOnly {
		return ctx, nil
	}
	prepared := api.BotPreparedPlanSessionFromContext(ctx)
	if ctx == nil || prepared == nil || prepared.Resume == nil || ctx.SessionID() != h.b.req.Run.SessionID.String() || prepared.Request.Run.ID != h.b.req.Run.ID {
		return nil, store.ErrBotForbidden
	}
	if err := h.b.check(ctx); err != nil {
		return nil, err
	}
	return botWorkerExecutionContext{Context: ctx, sessionID: h.b.req.Run.SessionID.String(), conversation: botWorkerConversation{binding: h.b, id: h.b.conversationID}}, nil
}

func (h botSharedDispatch) Dispatch(ctx tool.Context, t tool.Tool, args any, next func(tool.Context, any) (map[string]any, error)) (result map[string]any, cause error) {
	if h.b.workerOnly && (t.Name() == "ask_user" || t.Name() == "employee_chat") {
		return nil, store.ErrBotForbidden
	}
	if h.b.workerOnly {
		if ctx == nil || h.b.conversationID == "" {
			return nil, store.ErrBotForbidden
		}
		conversation, nested := ctx.Value(botWorkerConversationKey{}).(botWorkerConversation)
		sessionID := h.b.req.Run.SessionID.String()
		if nested {
			if conversation.binding != h.b || conversation.id != h.b.conversationID {
				return nil, store.ErrBotForbidden
			}
			// A delegated child keeps its own fresh session (sandbox alias,
			// history) but only when this worker's manager created it.
			if ctx.SessionID() != sessionID {
				if !h.b.workerChildren.has(ctx.SessionID()) {
					return nil, store.ErrBotForbidden
				}
				sessionID = ctx.SessionID()
			}
		} else if ctx.SessionID() != h.b.conversationID {
			return nil, store.ErrBotForbidden
		}
		// Retain private conversation provenance separately from the physical run
		// session used by scoped engines. Nested plan mirrors and verifiers must
		// redispatch through the same guards, not impersonate a public run call.
		ctx = botWorkerExecutionContext{Context: ctx, sessionID: sessionID, conversation: botWorkerConversation{binding: h.b, id: h.b.conversationID}}
	}
	if c := h.b.req.Run; c.ControlOnly() && !botFactoryInteractive(h.b.req) && h.b.req.Mandate == nil {
		return nil, store.ErrBotForbidden
	}
	if h.b.researchOnly && t.Name() != "web_fetch" && t.Name() != "perplexity_web_search" {
		return nil, store.ErrBotForbidden
	}
	target, ok := t.(botRunnableTool)
	if !ok {
		return nil, store.ErrBotUnsupported
	}
	defer func() {
		if captureErr := h.b.captureSharedTaskSearch(ctx, target, args, result, cause); captureErr != nil {
			cause = errors.Join(cause, captureErr)
		}
	}()
	// ctx has already passed the shared owner binding. Retain its scoped engine
	// capabilities while the existing policy wrapper rebinds invocation lifetime.
	binding := *h.b
	binding.owner = ctx
	if binding.publicFetch != nil && target == binding.publicFetch {
		next = func(c tool.Context, a any) (map[string]any, error) {
			var readExecuted bool
			return binding.publicFetch.RunWithTransport(c, a, func(client sandbox.ToolNodeClient) sandbox.ToolNodeClient {
				return &botPublicFetchClient{ToolNodeClient: client, executed: &readExecuted}
			}, func(values, result map[string]any, err error) {
				recordBuiltinToolObservationWithRead(c, c.SessionID(), target.Name(), values, result, readExecuted && err == nil, a)
			})
		}
	}
	if guard := binding.sharedResearch; guard != nil && target == binding.taskSearch {
		next = func(c tool.Context, args any) (map[string]any, error) {
			raw, err := json.Marshal(args)
			if err != nil {
				return nil, err
			}
			if _, _, err := guard.prepare(c, raw); err != nil {
				return nil, err
			}
			var a botPublicResearchArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return nil, err
			}
			result, err := guard.search(c, a)
			body, _ := json.Marshal(result)
			var values map[string]any
			_ = json.Unmarshal(body, &values)
			return values, err
		}
	}
	if ctx.SessionID() != binding.req.Run.SessionID.String() {
		if len(botChildWorkTools([]tool.Tool{target})) == 0 {
			return nil, store.ErrBotForbidden
		}
	}
	// Validate inside the authorized continuation so progress accounting sees
	// the uncertain write before closing its journal entry. This is Bot policy,
	// not a change to ordinary Chat's NodeTool transport contract.
	if _, builtin := target.(*sandbox.NodeTool); builtin && (target.Name() == "write_file" || target.Name() == "load_file") {
		run := next
		if run == nil {
			run = target.Run
		}
		next = func(c tool.Context, a any) (map[string]any, error) {
			result, err := run(c, a)
			if err == nil && result["error"] == nil {
				if target.Name() == "write_file" {
					err = validateBotSharedWriteReceipt(a, result)
				}
				if err == nil {
					err = registerBotBuiltinOutput(c, target.Name(), a, result)
				}
			}
			return result, err
		}
	}
	if target.Name() == "run_drill" {
		run := next
		if run == nil {
			run = target.Run
		}
		next = func(c tool.Context, a any) (map[string]any, error) {
			snapshot, err := api.CapturedDrillForInvocation(c)
			if err != nil {
				return nil, err
			}
			if snapshot != nil {
				deps := tools.DrillExecutionFromContext(c)
				if deps == nil {
					return nil, store.ErrBotUnsupported
				}
				copy := *deps
				copy.CapturedSuite = snapshot.Suite
				c = chatRuntimeToolContext{Context: c, bound: tools.WithDrillExecutionContext(c, &copy)}
			}
			return run(c, a)
		}
	}
	// Private workers use the exact-action boundary even on interactive runs.
	// The public interactive wrapper uses bare Chat names and cannot consume a
	// qualified MCP/A2A dispatch handoff or prepare its lazy terminal adapter.
	if botFactoryInteractive(binding.req) && !binding.workerOnly {
		return (&interactiveBotTool{botRunnableTool: target, binding: &binding, next: next}).Run(ctx, args)
	}
	identity := target.Name()
	for groupName, group := range agent.RequestMCPGroupsFromContext(ctx) {
		for _, candidate := range group.Tools {
			if shared, ok := candidate.(*chatRuntimeTool); ok && shared.chatRuntimeRunnable == t {
				identity = agent.BotToolIdentity(groupName, target.Name())
			}
		}
	}
	return (&botBoundTool{identity: identity, botRunnableTool: target, binding: &binding, next: next}).Run(ctx, args)
}

// Installed only after the dispatch target is proven to be the local recall
// implementation. It classifies the read; ordinary policy still authorizes it.
type botCommittedRecallClassifier struct {
	tool     string
	fallback agent.BotActionClassifier
}

func (c botCommittedRecallClassifier) DescribeAction(ctx context.Context, name string, args json.RawMessage) (execution.ActionDescriptor, error) {
	if name == c.tool {
		return execution.ActionDescriptor{Tool: name, Arguments: args, Effect: execution.EffectRead, ConstraintsVerified: true}, nil
	}
	if c.fallback != nil {
		return c.fallback.DescribeAction(ctx, name, args)
	}
	return execution.ActionDescriptor{}, store.ErrBotForbidden
}

type botSharedMCPClassifier struct {
	owner    context.Context
	fallback agent.BotActionClassifier
	targets  map[string]agent.MCPToolBinding
}

func (c botSharedMCPClassifier) DescribeAction(ctx context.Context, name string, args json.RawMessage) (execution.ActionDescriptor, error) {
	if target, ok := c.targets[name]; ok {
		// The outer ChatRunner context carries policy, not the scoped resource
		// bindings created by Chat construction. Resolve target metadata from the
		// captured owner scope, never a later viewer, preserving call cancellation.
		if c.owner != nil {
			ctx = botBoundContext{Context: ctx, owner: c.owner}
		}
		return target.DescribeAction(ctx, name, args)
	}
	if c.fallback != nil {
		return c.fallback.DescribeAction(ctx, name, args)
	}
	return execution.ActionDescriptor{}, store.ErrBotForbidden
}

// Ordinary sandbox file writes no longer have the confined Bot adapter's
// compare-and-swap guarantees. Never inherit its name-only write grant.
type botSharedFileClassifier struct{ fallback agent.BotActionClassifier }

func (c botSharedFileClassifier) DescribeAction(ctx context.Context, name string, args json.RawMessage) (execution.ActionDescriptor, error) {
	switch name {
	case "write_file", "edit_file":
		return execution.ActionDescriptor{Tool: name, Arguments: args, Effect: execution.EffectUnknown}, nil
	case "read_file", "find_files", "file_tree", "web_fetch":
		return execution.ActionDescriptor{Tool: name, Arguments: args, Effect: execution.EffectRead, ConstraintsVerified: true}, nil
	case "publish_file":
		return execution.ActionDescriptor{Tool: name, Arguments: args, Effect: execution.EffectReversibleWrite, ConstraintsVerified: true}, nil
	}
	if c.fallback != nil {
		return c.fallback.DescribeAction(ctx, name, args)
	}
	return BotCatalogueClassifier{}.DescribeAction(ctx, name, args)
}

// validateBotSharedWriteReceipt is called only for the pinned built-in node
// after dispatch. A write may already have happened: failure must not synthesize
// an unchanged receipt or retry the transport.
func validateBotSharedWriteReceipt(args any, result map[string]any) error {
	invalid := fmt.Errorf("%w: built-in write receipt missing or invalid; effect is uncertain", store.ErrBotConflict)
	raw, err := json.Marshal(args)
	if err != nil {
		return invalid
	}
	var values map[string]any
	if json.Unmarshal(raw, &values) != nil {
		return invalid
	}
	values, err = common.NormalizeFileToolArguments("write_file", values)
	if err != nil {
		return invalid
	}
	if _, _, verified := tools.VerifiedBuiltinFileReceipt("write_file", values, result); !verified {
		return invalid
	}
	return nil
}

func recordBotSharedNodeObservation(ctx tool.Context, t tool.Tool, args any, result map[string]any, err error) {
	if _, ok := t.(*sandbox.NodeTool); !ok {
		return
	}
	raw, e := json.Marshal(args)
	if e != nil {
		return
	}
	var values map[string]any
	if json.Unmarshal(raw, &values) != nil {
		return
	}
	values, e = common.NormalizeFileToolArguments(t.Name(), values)
	if e != nil {
		return
	}
	if err != nil {
		result = map[string]any{"error": err.Error()}
	}
	recordBuiltinToolObservation(ctx, ctx.SessionID(), t.Name(), values, result)
}

type botSharedNext struct {
	botRunnableTool
	next func(tool.Context, any) (map[string]any, error)
}

func (t botSharedNext) Run(c tool.Context, a any) (map[string]any, error) { return t.next(c, a) }
func botDispatchTarget(t botRunnableTool, next func(tool.Context, any) (map[string]any, error)) botRunnableTool {
	if next == nil {
		return t
	}
	return botSharedNext{t, next}
}
