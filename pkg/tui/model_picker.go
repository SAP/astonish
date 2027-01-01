package tui

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/atotto/clipboard"

	"github.com/SAP/astonish/pkg/provider"
	"github.com/SAP/astonish/pkg/provider/xai_oauth"
	"github.com/SAP/astonish/pkg/tui/backend"
	"github.com/SAP/astonish/pkg/tui/events"
)

const autoProviderLabel = "✦ Auto (smart routing)"

// modelPickerState is the /model overlay. It combines provider → model selection
// with inline provider management (add/delete) when ProviderAdminBackend is available.
//
// step values:
//
//	"provider"  – provider list (entry point); also supports add/delete in code mode
//	"model"     – model list for the selected provider
//	"add-type"  – choose provider type to add
//	"add-form"  – fill provider configuration fields
//	"oauth"     – xAI OAuth device-code wait screen
type modelPickerState struct {
	open             bool
	loading          bool
	err              string
	notice           string
	step             string // "provider" | "model" | "add-type" | "add-form" | "oauth"
	providers        []string
	models           []string
	contextWindows   map[string]backend.ModelContextWindow
	items            []string // filtered list currently shown
	filter           string
	cursor           int
	selectedProvider string
	currentProvider  string
	currentModel     string

	// Provider management (code mode only, when ProviderAdminBackend is available).
	instances    []backend.ProviderInstance // loaded instances for provider list
	types        []backend.ProviderTypeInfo // available provider types for add flow
	selectedType backend.ProviderTypeInfo   // type chosen in add-type step
	instanceName string
	fields       []backend.ProviderField
	values       []string // one per field; index 0 is instance name
	fieldCursor  int      // 0 = instance name, then 1..len(fields)

	// Delete confirmation (inline on provider step).
	confirmDelete     bool   // true when showing "Delete X? y/n" prompt
	confirmDeleteName string // name of the provider to delete

	// Auto routing configuration sub-screen state.
	autoStep          string // "" | "strong-provider" | "strong-model" | "medium-provider" | "medium-model" | "weak-provider" | "weak-model"
	autoStrongProv    string
	autoStrongModel   string
	autoMediumProv    string
	autoMediumModel   string
	autoWeakProv      string
	autoWeakModel     string
	autoHighThreshold float64
	autoLowThreshold  float64
	// 0=strong, 1=medium, 2=weak, 3=high threshold, 4=low threshold, 5=blank, 6=confirm
	autoFocusLine int
}

type modelProvidersLoadedMsg struct {
	providers []string
	err       error
}

type modelModelsLoadedMsg struct {
	provider       string
	models         []string
	contextWindows map[string]backend.ModelContextWindow
	err            error
}

type modelPinAppliedMsg struct {
	provider string
	model    string
	effP     string
	effM     string
	err      error
}

// --- Provider management message types (moved from provider_picker.go) ---

type providerInstancesLoadedMsg struct {
	instances []backend.ProviderInstance
	err       error
}

type providerMutatedMsg struct {
	action string // "add" | "remove"
	name   string
	err    error
}

// providerReloadedMsg reports the result of rebuilding the active provider
// client after re-authentication so freshly written tokens take effect.
type providerReloadedMsg struct {
	name string
	err  error
}

type xaiOAuthStartedMsg struct {
	name    string
	fields  map[string]string
	pending backend.XAIOAuthPending
	err     error
}

type copilotOAuthStartedMsg struct {
	name    string
	fields  map[string]string
	pending backend.CopilotOAuthPending
	err     error
}

// --- Backend capability checks (moved from provider_picker.go) ---

// providerAdmin returns the ProviderAdminBackend capability of the active
// backend, or nil when the backend does not support local provider management
// (e.g. platform chat).
func (m model) providerAdmin() backend.ProviderAdminBackend {
	if pa, ok := m.backend.(backend.ProviderAdminBackend); ok {
		return pa
	}
	return nil
}

func (m model) xaiOAuth() backend.XAIOAuthBackend {
	if xo, ok := m.backend.(backend.XAIOAuthBackend); ok {
		return xo
	}
	return nil
}

func (m model) providerReloader() backend.ProviderReloader {
	if pr, ok := m.backend.(backend.ProviderReloader); ok {
		return pr
	}
	return nil
}

func (m model) copilotOAuth() backend.CopilotOAuthBackend {
	if co, ok := m.backend.(backend.CopilotOAuthBackend); ok {
		return co
	}
	return nil
}

func (m model) autoRouting() backend.AutoRoutingBackend {
	if ar, ok := m.backend.(backend.AutoRoutingBackend); ok {
		return ar
	}
	return nil
}

// --- Open ---

func (m model) openModelPicker() (tea.Model, tea.Cmd) {
	if m.tr.Streaming && !m.tr.Awaiting {
		return m, nil
	}
	m.modelPicker = modelPickerState{
		open:            true,
		loading:         true,
		step:            "provider",
		currentProvider: m.info.Provider,
		currentModel:    m.info.Model,
	}
	if pa := m.providerAdmin(); pa != nil {
		m.modelPicker.types = pa.ProviderTypes()
		sort.Slice(m.modelPicker.types, func(i, j int) bool {
			return strings.ToLower(m.modelPicker.types[i].DisplayName) < strings.ToLower(m.modelPicker.types[j].DisplayName)
		})
	}
	m.slash = slashCompletion{}
	m.files = fileCompletion{}
	m.ta.Reset()
	cmds := []tea.Cmd{m.loadModelProvidersCmd()}
	if m.providerAdmin() != nil {
		cmds = append(cmds, m.loadManageInstancesCmd())
	}
	return m, tea.Batch(cmds...)
}

// --- Commands ---

func (m model) loadModelProvidersCmd() tea.Cmd {
	return func() tea.Msg {
		providers, err := m.backend.ListProviders(m.ctx)
		return modelProvidersLoadedMsg{providers: providers, err: err}
	}
}

func (m model) loadModelModelsCmd(provider string) tea.Cmd {
	return func() tea.Msg {
		models, err := m.backend.ListModels(m.ctx, provider)
		var windows map[string]backend.ModelContextWindow
		if metadata, ok := m.backend.(backend.ModelContextBackend); ok && err == nil && len(models) > 0 {
			windows = metadata.ModelContextWindows(m.ctx, provider, models)
		}
		return modelModelsLoadedMsg{provider: provider, models: models, contextWindows: windows, err: err}
	}
}

func (m model) setModelPinCmd(provider, model string) tea.Cmd {
	return func() tea.Msg {
		effP, effM, err := m.backend.SetModelPin(m.ctx, provider, model)
		return modelPinAppliedMsg{
			provider: provider,
			model:    model,
			effP:     effP,
			effM:     effM,
			err:      err,
		}
	}
}

func (m model) loadManageInstancesCmd() tea.Cmd {
	pa := m.providerAdmin()
	return func() tea.Msg {
		if pa == nil {
			return providerInstancesLoadedMsg{err: fmt.Errorf("provider management unavailable")}
		}
		instances, err := pa.ListProviderInstances(m.ctx)
		return providerInstancesLoadedMsg{instances: instances, err: err}
	}
}

func (m model) addProviderCmd(name, typeID string, fields map[string]string) tea.Cmd {
	pa := m.providerAdmin()
	return func() tea.Msg {
		if pa == nil {
			return providerMutatedMsg{action: "add", name: name, err: fmt.Errorf("provider management unavailable")}
		}
		err := pa.AddProvider(m.ctx, name, typeID, fields)
		return providerMutatedMsg{action: "add", name: name, err: err}
	}
}

func (m model) startXAIOAuthCmd(name string, fields map[string]string) tea.Cmd {
	xo := m.xaiOAuth()
	return func() tea.Msg {
		if xo == nil {
			return xaiOAuthStartedMsg{name: name, fields: fields, err: fmt.Errorf("xAI OAuth unavailable")}
		}
		pending, err := xo.StartXAIOAuth(m.ctx, fields["client_id"])
		msg := xaiOAuthStartedMsg{name: name, fields: fields, err: err}
		if pending != nil {
			msg.pending = *pending
		}
		return msg
	}
}

func (m model) waitXAIOAuthCmd(msg xaiOAuthStartedMsg) tea.Cmd {
	xo := m.xaiOAuth()
	pa := m.providerAdmin()
	return func() tea.Msg {
		if xo == nil || pa == nil {
			return providerMutatedMsg{action: "add", name: msg.name, err: fmt.Errorf("xAI OAuth unavailable")}
		}
		tokens, err := xo.WaitXAIOAuth(m.ctx, msg.pending)
		if err != nil {
			return providerMutatedMsg{action: "add", name: msg.name, err: err}
		}
		fields := make(map[string]string, len(msg.fields)+len(tokens))
		for k, v := range msg.fields {
			fields[k] = v
		}
		for k, v := range tokens {
			fields[k] = v
		}
		err = pa.AddProvider(m.ctx, msg.name, "xai_oauth", fields)
		return providerMutatedMsg{action: "add", name: msg.name, err: err}
	}
}

func (m model) startCopilotOAuthCmd(name string, fields map[string]string) tea.Cmd {
	co := m.copilotOAuth()
	return func() tea.Msg {
		if co == nil {
			return copilotOAuthStartedMsg{name: name, fields: fields, err: fmt.Errorf("Copilot OAuth unavailable")}
		}
		pending, err := co.StartCopilotOAuth(m.ctx, fields["client_id"])
		msg := copilotOAuthStartedMsg{name: name, fields: fields, err: err}
		if pending != nil {
			msg.pending = *pending
		}
		return msg
	}
}

func (m model) waitCopilotOAuthCmd(msg copilotOAuthStartedMsg) tea.Cmd {
	co := m.copilotOAuth()
	pa := m.providerAdmin()
	return func() tea.Msg {
		if co == nil || pa == nil {
			return providerMutatedMsg{action: "add", name: msg.name, err: fmt.Errorf("Copilot OAuth unavailable")}
		}
		tokens, err := co.WaitCopilotOAuth(m.ctx, msg.pending)
		if err != nil {
			return providerMutatedMsg{action: "add", name: msg.name, err: err}
		}
		fields := make(map[string]string, len(msg.fields)+len(tokens))
		for k, v := range msg.fields {
			fields[k] = v
		}
		for k, v := range tokens {
			fields[k] = v
		}
		err = pa.AddProvider(m.ctx, msg.name, "copilot_oauth", fields)
		return providerMutatedMsg{action: "add", name: msg.name, err: err}
	}
}

func (m model) removeProviderCmd(name string) tea.Cmd {
	pa := m.providerAdmin()
	return func() tea.Msg {
		if pa == nil {
			return providerMutatedMsg{action: "remove", name: name, err: fmt.Errorf("provider management unavailable")}
		}
		err := pa.RemoveProvider(m.ctx, name)
		return providerMutatedMsg{action: "remove", name: name, err: err}
	}
}

// --- Apply messages ---

// offerReauthFromPicker handles an xAI OAuth "re-authentication required" error
// surfaced while loading providers/models in the /model overlay. When the error
// is ErrReauthRequired and the backend supports the device-code flow, it closes
// the picker and arms the persistent re-auth prompt (identical to the turn-error
// path) so the user can press Enter to re-authenticate. Returns handled=false
// for any other error so the caller renders it normally.
func (m model) offerReauthFromPicker(err error, providerName string) (tea.Model, tea.Cmd, bool) {
	if !errors.Is(err, xai_oauth.ErrReauthRequired) {
		return m, nil, false
	}
	if m.xaiOAuth() == nil {
		// Platform mode: no local device-code flow. Leave the picker to render
		// a static hint via the caller's normal error path.
		return m, nil, false
	}
	if providerName == "" {
		providerName = m.info.Provider
	}
	// Close the overlay and arm the persistent prompt on the main transcript.
	m.modelPicker = modelPickerState{}
	m.reauthProvider = providerName
	m.tr.Apply(events.NewSystem("xAI OAuth session expired. Press Enter to re-authenticate, Esc to dismiss."))
	m.refreshViewport()
	return m, nil, true
}

func (m model) applyModelProvidersLoaded(msg modelProvidersLoadedMsg) (tea.Model, tea.Cmd) {
	if !m.modelPicker.open {
		return m, nil
	}
	m.modelPicker.loading = false
	if msg.err != nil {
		if next, cmd, handled := m.offerReauthFromPicker(msg.err, m.modelPicker.currentProvider); handled {
			return next, cmd
		}
		m.modelPicker.err = "Failed to load providers: " + msg.err.Error()
		return m, nil
	}
	m.modelPicker.err = ""
	m.modelPicker.providers = append([]string(nil), msg.providers...)
	m.modelPicker.rebuildItems()
	// Prefer highlighting the current provider when present.
	for i, p := range m.modelPicker.items {
		if p == m.modelPicker.currentProvider {
			m.modelPicker.cursor = i
			break
		}
	}
	return m, nil
}

func (m model) applyModelModelsLoaded(msg modelModelsLoadedMsg) (tea.Model, tea.Cmd) {
	if !m.modelPicker.open || m.modelPicker.selectedProvider != msg.provider {
		return m, nil
	}
	m.modelPicker.loading = false
	if msg.err != nil {
		// Expired/invalid xAI OAuth token: close the picker and offer to
		// re-authenticate instead of showing a raw 403/bad-credentials error.
		if next, cmd, handled := m.offerReauthFromPicker(msg.err, msg.provider); handled {
			return next, cmd
		}
		m.modelPicker.err = "Failed to load models: " + msg.err.Error()
		m.modelPicker.step = "provider"
		m.modelPicker.rebuildItems()
		return m, nil
	}
	m.modelPicker.err = ""
	m.modelPicker.models = append([]string(nil), msg.models...)
	m.modelPicker.contextWindows = msg.contextWindows
	m.modelPicker.filter = ""
	m.modelPicker.cursor = 0
	m.modelPicker.rebuildItems()
	for i, modelName := range m.modelPicker.items {
		if modelName == m.modelPicker.currentModel {
			m.modelPicker.cursor = i
			break
		}
	}
	return m, nil
}

func (m model) applyModelPinApplied(msg modelPinAppliedMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		if m.modelPicker.open {
			m.modelPicker.loading = false
			m.modelPicker.err = "Failed to set model: " + msg.err.Error()
			return m, nil
		}
		m.tr.Apply(events.NewError("Failed to set model: " + msg.err.Error()))
		m.refreshViewport()
		return m, nil
	}
	if msg.effP != "" {
		m.info.Provider = msg.effP
	}
	if msg.effM != "" {
		m.info.Model = msg.effM
	}
	// Re-read backend.Info so the header context window matches the newly
	// pinned model without requiring a session switch.
	fresh := m.backend.Info()
	m.info.ContextWindow = fresh.ContextWindow
	m.info.ContextWindowFallback = fresh.ContextWindowFallback
	if fresh.Provider != "" && msg.effP == "" {
		m.info.Provider = fresh.Provider
	}
	if fresh.Model != "" && msg.effM == "" {
		m.info.Model = fresh.Model
	}
	m.modelPicker = modelPickerState{}
	label := modelFooterText(m.info.Provider, m.info.Model)
	if msg.provider == "" && msg.model == "" {
		m.tr.Apply(events.NewSystem("Model pin cleared — using cascade default (" + label + ")."))
	} else if _, ok := m.backend.(backend.ModeModelBackend); ok {
		m.tr.Apply(events.NewSystem("Model set to " + label + " for this session (" + modeModelLabel(m.currentModelMode()) + ")."))
	} else {
		m.tr.Apply(events.NewSystem("Model set to " + label + "."))
	}
	m.refreshViewport()
	return m, nil
}

// modelModeAppliedMsg reports the model of the mode just made active.
type modelModeAppliedMsg struct {
	provider, model string
	err             error
}

// currentModelMode maps the TUI mode flags to the session model mode.
func (m model) currentModelMode() backend.ModelMode {
	if m.planMode || m.graphPlanMode {
		return backend.ModelModePlan
	}
	return backend.ModelModeNormal
}

func modeModelLabel(mode backend.ModelMode) string {
	if mode == backend.ModelModePlan {
		return "Plan"
	}
	return "Normal"
}

// applyModeModelCmd switches the backend to the session's model for the
// current mode (nil when the backend keeps one model for all modes).
func (m model) applyModeModelCmd() tea.Cmd {
	mb, ok := m.backend.(backend.ModeModelBackend)
	if !ok {
		return nil
	}
	ctx, mode := m.ctx, m.currentModelMode()
	return func() tea.Msg {
		p, mdl, err := mb.SetModelMode(ctx, mode)
		return modelModeAppliedMsg{provider: p, model: mdl, err: err}
	}
}

func (m model) applyModelModeApplied(msg modelModeAppliedMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.tr.Apply(events.NewSystem("Could not switch to this mode's model: " + msg.err.Error()))
		m.refreshViewport()
		return m, nil
	}
	if msg.provider != "" {
		m.info.Provider = msg.provider
	}
	if msg.model != "" {
		m.info.Model = msg.model
	}
	fresh := m.backend.Info()
	m.info.ContextWindow = fresh.ContextWindow
	m.info.ContextWindowFallback = fresh.ContextWindowFallback
	m.refreshViewport()
	return m, nil
}

func (m model) applyProviderInstancesLoaded(msg providerInstancesLoadedMsg) (tea.Model, tea.Cmd) {
	if !m.modelPicker.open {
		return m, nil
	}
	if msg.err != nil {
		// Non-fatal: instances are supplementary info in the unified overlay.
		m.modelPicker.instances = nil
		return m, nil
	}
	m.modelPicker.instances = append([]backend.ProviderInstance(nil), msg.instances...)
	return m, nil
}

func (m model) applyXAIOAuthStarted(msg xaiOAuthStartedMsg) (tea.Model, tea.Cmd) {
	// Re-authentication path (triggered outside the model picker by the
	// turn-error re-auth prompt): surface the device code inline and continue
	// polling. The picker is not open in this case.
	if m.reauthLaunched && !m.modelPicker.open {
		if msg.err != nil {
			m.reauthLaunched = false
			m.tr.Apply(events.NewError("xAI OAuth re-authentication failed: " + msg.err.Error()))
			m.refreshViewport()
			return m, nil
		}
		m.tr.Apply(events.NewSystem(fmt.Sprintf(
			"Authorize xAI in your browser\nCode: %s\nURL:  %s\nWaiting for approval…",
			msg.pending.UserCode, msg.pending.VerificationURL,
		)))
		m.refreshViewport()
		return m, m.waitXAIOAuthCmd(msg)
	}
	if !m.modelPicker.open {
		return m, nil
	}
	if msg.err != nil {
		m.modelPicker.loading = false
		m.modelPicker.err = "Failed: " + msg.err.Error()
		m.modelPicker.notice = ""
		m.modelPicker.step = "add-form"
		return m, nil
	}
	m.modelPicker.loading = true
	m.modelPicker.err = ""
	m.modelPicker.step = "oauth"
	m.modelPicker.notice = fmt.Sprintf(
		"Authorize in your browser\nCode: %s\nURL:  %s\nWaiting for approval…",
		msg.pending.UserCode, msg.pending.VerificationURL,
	)
	return m, m.waitXAIOAuthCmd(msg)
}

func (m model) applyCopilotOAuthStarted(msg copilotOAuthStartedMsg) (tea.Model, tea.Cmd) {
	if !m.modelPicker.open {
		return m, nil
	}
	if msg.err != nil {
		m.modelPicker.loading = false
		m.modelPicker.err = "Failed: " + msg.err.Error()
		m.modelPicker.notice = ""
		m.modelPicker.step = "add-form"
		return m, nil
	}
	m.modelPicker.loading = true
	m.modelPicker.err = ""
	m.modelPicker.step = "oauth"
	m.modelPicker.notice = fmt.Sprintf(
		"Authorize GitHub Copilot in your browser\nCode: %s\nURL:  %s\nWaiting for approval…",
		msg.pending.UserCode, msg.pending.VerificationURL,
	)
	return m, m.waitCopilotOAuthCmd(msg)
}

func (m model) applyProviderMutated(msg providerMutatedMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		if m.modelPicker.open {
			m.modelPicker.loading = false
			m.modelPicker.err = "Failed: " + msg.err.Error()
			if m.modelPicker.step == "oauth" {
				// Poll failed; return to the form so the error is editable.
				m.modelPicker.step = "add-form"
				m.modelPicker.notice = ""
			}
			return m, nil
		}
		m.reauthLaunched = false
		m.tr.Apply(events.NewError("Provider update failed: " + msg.err.Error()))
		m.refreshViewport()
		return m, nil
	}
	// Success: system notice and refresh.
	if m.reauthLaunched && !m.modelPicker.open {
		// Re-authentication completed outside the picker. New tokens are now
		// persisted, but the running agent still holds the old in-memory
		// transport with the dead refresh token — rebuild the active provider
		// so the next turn uses the fresh tokens instead of re-prompting.
		m.reauthLaunched = false
		if pr := m.providerReloader(); pr != nil {
			m.tr.Apply(events.NewSystem("Applying re-authenticated xAI OAuth session…"))
			m.refreshViewport()
			return m, m.reloadProviderCmd(msg.name)
		}
		m.tr.Apply(events.NewSystem("xAI OAuth re-authenticated."))
		m.refreshViewport()
		return m, nil
	}
	verb := "added"
	if msg.action == "remove" {
		verb = "removed"
	}
	m.tr.Apply(events.NewSystem(fmt.Sprintf("Provider %q %s.", msg.name, verb)))
	m.refreshViewport()
	if m.modelPicker.open {
		m.modelPicker.step = "provider"
		m.modelPicker.loading = true
		m.modelPicker.err = ""
		m.modelPicker.notice = ""
		m.modelPicker.filter = ""
		m.modelPicker.cursor = 0
		m.modelPicker.selectedType = backend.ProviderTypeInfo{}
		m.modelPicker.fields = nil
		m.modelPicker.values = nil
		m.modelPicker.instanceName = ""
		return m, tea.Batch(m.loadManageInstancesCmd(), m.loadModelProvidersCmd())
	}
	return m, nil
}

// reloadProviderCmd rebuilds the active provider client from the freshly
// persisted config so re-authenticated xAI OAuth tokens take effect in the
// running session. It runs off the Update loop and reports via
// providerReloadedMsg.
func (m model) reloadProviderCmd(name string) tea.Cmd {
	pr := m.providerReloader()
	ctx := m.ctx
	return func() tea.Msg {
		if pr == nil {
			return providerReloadedMsg{name: name, err: fmt.Errorf("provider reload unavailable")}
		}
		err := pr.ReloadActiveProvider(ctx)
		return providerReloadedMsg{name: name, err: err}
	}
}

// applyProviderReloaded reports the outcome of rebuilding the active provider
// after re-authentication. On success the session is ready to use the new
// tokens; on failure the user is told the provider could not be reloaded.
func (m model) applyProviderReloaded(msg providerReloadedMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.tr.Apply(events.NewError("xAI OAuth re-authenticated, but reloading the provider failed: " + msg.err.Error()))
		m.refreshViewport()
		return m, nil
	}
	m.tr.Apply(events.NewSystem("xAI OAuth re-authenticated."))
	m.refreshViewport()
	return m, nil
}

// --- Helpers ---

func (s *modelPickerState) rebuildItems() {
	q := strings.ToLower(strings.TrimSpace(s.filter))
	src := s.providers
	if s.step == "model" {
		src = s.models
	}
	s.items = s.items[:0]
	if s.step == "provider" {
		// Always offer cascade default first when not filtering, or when it matches.
		cascade := "(cascade default)"
		if q == "" || strings.Contains(cascade, q) || strings.HasPrefix("default", q) || strings.HasPrefix("cascade", q) {
			s.items = append(s.items, cascade)
		}
		// Offer Auto routing when at least 2 providers are available.
		if len(s.providers) >= 2 {
			if q == "" || strings.Contains(strings.ToLower(autoProviderLabel), q) {
				s.items = append(s.items, autoProviderLabel)
			}
		}
	}
	for _, item := range src {
		if q == "" || strings.Contains(strings.ToLower(item), q) {
			s.items = append(s.items, item)
		}
	}
	if s.cursor >= len(s.items) {
		s.cursor = len(s.items) - 1
	}
	if s.cursor < 0 {
		s.cursor = 0
	}
}

// instanceTypeForProvider looks up the provider type from loaded instances.
func (s *modelPickerState) instanceTypeForProvider(name string) string {
	for _, inst := range s.instances {
		if inst.Name == name {
			return inst.Type
		}
	}
	return ""
}

// isKnownInstance returns true if name appears in the loaded instances.
func (s *modelPickerState) isKnownInstance(name string) bool {
	for _, inst := range s.instances {
		if inst.Name == name {
			return true
		}
	}
	return false
}

func (m model) submitProviderForm() (tea.Model, tea.Cmd) {
	name := strings.TrimSpace(m.modelPicker.values[0])
	if name == "" {
		m.modelPicker.err = "Instance name is required."
		return m, nil
	}
	fields := make(map[string]string, len(m.modelPicker.fields))
	for i, f := range m.modelPicker.fields {
		fields[f.Key] = strings.TrimSpace(m.modelPicker.values[i+1])
	}
	m.modelPicker.loading = true
	m.modelPicker.err = ""
	if m.modelPicker.selectedType.ID == "xai_oauth" && m.xaiOAuth() != nil {
		m.modelPicker.notice = "Requesting xAI authorization…"
		return m, m.startXAIOAuthCmd(name, fields)
	}
	if m.modelPicker.selectedType.ID == "copilot_oauth" && m.copilotOAuth() != nil {
		m.modelPicker.notice = "Requesting GitHub Copilot authorization…"
		return m, m.startCopilotOAuthCmd(name, fields)
	}
	m.modelPicker.notice = "Saving " + name + "…"
	return m, m.addProviderCmd(name, m.modelPicker.selectedType.ID, fields)
}

func (m model) cancelProviderOAuth() (tea.Model, tea.Cmd) {
	// Return to the form so the user can retry without closing the overlay.
	// The in-flight WaitXAIOAuth cmd may still complete; applyProviderMutated
	// ignores it if the overlay has left the oauth step (or was closed).
	m.modelPicker.step = "add-form"
	m.modelPicker.err = ""
	m.modelPicker.notice = ""
	m.modelPicker.loading = false
	return m, nil
}

// --- Key handling ---

func (m model) handleModelPickerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	// Loading state: only allow esc/ctrl+c to close/cancel.
	if m.modelPicker.loading {
		if key == "esc" || key == "ctrl+c" {
			if m.modelPicker.step == "oauth" {
				return m.cancelProviderOAuth()
			}
			m.modelPicker = modelPickerState{}
			return m, nil
		}
		return m, nil
	}

	// Route by step.
	switch m.modelPicker.step {
	case "provider":
		return m.handleProviderStepKey(msg, key)
	case "model":
		return m.handleModelStepKey(msg, key)
	case "add-type":
		return m.handleAddTypeKey(msg, key)
	case "add-form":
		return m.handleAddFormKey(msg, key)
	case "oauth":
		return m.handleOAuthKey(key)
	case "auto-config":
		return m.handleAutoConfigKey(msg, key)
	}
	return m, nil
}

func (m model) handleProviderStepKey(msg tea.KeyMsg, key string) (tea.Model, tea.Cmd) {
	// Delete confirmation mode: only y/n/esc.
	if m.modelPicker.confirmDelete {
		switch key {
		case "y":
			name := m.modelPicker.confirmDeleteName
			m.modelPicker.confirmDelete = false
			m.modelPicker.confirmDeleteName = ""
			m.modelPicker.loading = true
			m.modelPicker.notice = "Removing " + name + "…"
			return m, m.removeProviderCmd(name)
		case "n", "esc", "ctrl+c":
			m.modelPicker.confirmDelete = false
			m.modelPicker.confirmDeleteName = ""
			return m, nil
		}
		return m, nil
	}

	switch key {
	case "esc", "ctrl+c":
		if m.modelPicker.autoStep != "" {
			m.modelPicker.autoStep = ""
			m.modelPicker.step = "auto-config"
			m.modelPicker.filter = ""
			m.modelPicker.err = ""
			m.modelPicker.rebuildItems()
			return m, nil
		}
		m.modelPicker = modelPickerState{}
		return m, nil
	case "up", "k":
		if m.modelPicker.cursor > 0 {
			m.modelPicker.cursor--
		}
		return m, nil
	case "down", "j":
		if m.modelPicker.cursor < len(m.modelPicker.items)-1 {
			m.modelPicker.cursor++
		}
		return m, nil
	case "backspace", "ctrl+h":
		if m.modelPicker.filter != "" {
			r := []rune(m.modelPicker.filter)
			m.modelPicker.filter = string(r[:len(r)-1])
			m.modelPicker.rebuildItems()
		}
		return m, nil
	case "enter", " ":
		return m.selectModelPickerItem()
	case "a":
		if m.providerAdmin() != nil {
			m.modelPicker.step = "add-type"
			m.modelPicker.cursor = 0
			m.modelPicker.filter = ""
			m.modelPicker.err = ""
			return m, nil
		}
	case "d", "x":
		if m.providerAdmin() != nil && len(m.modelPicker.items) > 0 {
			item := m.modelPicker.items[m.modelPicker.cursor]
			if item != "(cascade default)" && m.modelPicker.isKnownInstance(item) {
				m.modelPicker.confirmDelete = true
				m.modelPicker.confirmDeleteName = item
				return m, nil
			}
		}
	}

	// Accumulate filter from printable runes.
	if msg.Key().Text != "" {
		m.modelPicker.filter += msg.Key().Text
		m.modelPicker.rebuildItems()
		return m, nil
	}
	return m, nil
}

func (m model) handleModelStepKey(msg tea.KeyMsg, key string) (tea.Model, tea.Cmd) {
	switch key {
	case "esc", "ctrl+c":
		if m.modelPicker.autoStep != "" {
			m.modelPicker.autoStep = ""
			m.modelPicker.step = "auto-config"
			m.modelPicker.filter = ""
			m.modelPicker.err = ""
			return m, nil
		}
		m.modelPicker.step = "provider"
		m.modelPicker.filter = ""
		m.modelPicker.selectedProvider = ""
		m.modelPicker.err = ""
		m.modelPicker.rebuildItems()
		return m, nil
	case "up", "k":
		if m.modelPicker.cursor > 0 {
			m.modelPicker.cursor--
		}
		return m, nil
	case "down", "j":
		if m.modelPicker.cursor < len(m.modelPicker.items)-1 {
			m.modelPicker.cursor++
		}
		return m, nil
	case "backspace", "ctrl+h":
		if m.modelPicker.filter != "" {
			r := []rune(m.modelPicker.filter)
			m.modelPicker.filter = string(r[:len(r)-1])
			m.modelPicker.rebuildItems()
		}
		return m, nil
	case "enter", " ":
		return m.selectModelPickerItem()
	}

	// Accumulate filter from printable runes.
	if msg.Key().Text != "" {
		m.modelPicker.filter += msg.Key().Text
		m.modelPicker.rebuildItems()
		return m, nil
	}
	return m, nil
}

func (m model) handleAddTypeKey(_ tea.KeyMsg, key string) (tea.Model, tea.Cmd) {
	switch key {
	case "esc", "ctrl+c":
		m.modelPicker.step = "provider"
		m.modelPicker.err = ""
		m.modelPicker.cursor = 0
		m.modelPicker.rebuildItems()
		return m, nil
	case "up", "k":
		if m.modelPicker.cursor > 0 {
			m.modelPicker.cursor--
		}
	case "down", "j":
		if m.modelPicker.cursor < len(m.modelPicker.types)-1 {
			m.modelPicker.cursor++
		}
	case "enter", " ":
		if len(m.modelPicker.types) == 0 {
			return m, nil
		}
		t := m.modelPicker.types[m.modelPicker.cursor]
		m.modelPicker.selectedType = t
		m.modelPicker.fields = append([]backend.ProviderField(nil), t.Fields...)
		// values[0] is the instance name; the rest map to fields.
		m.modelPicker.values = make([]string, len(t.Fields)+1)
		m.modelPicker.values[0] = t.ID // sensible default instance name
		for i, f := range t.Fields {
			m.modelPicker.values[i+1] = f.Default
		}
		m.modelPicker.instanceName = t.ID
		m.modelPicker.fieldCursor = 0
		m.modelPicker.step = "add-form"
		m.modelPicker.err = ""
	}
	return m, nil
}

func (m model) handleAddFormKey(msg tea.KeyMsg, key string) (tea.Model, tea.Cmd) {
	total := len(m.modelPicker.values) // name + fields
	switch key {
	case "esc", "ctrl+c":
		m.modelPicker.step = "add-type"
		m.modelPicker.err = ""
		return m, nil
	case "ctrl+v", "super+v", "cmd+v":
		// Explicit clipboard paste into the focused field.
		if text, err := clipboard.ReadAll(); err == nil && text != "" {
			clean := strings.TrimSpace(strings.NewReplacer("\r", "", "\n", " ", "\t", " ").Replace(text))
			m.modelPicker.values[m.modelPicker.fieldCursor] += clean
		}
		return m, nil
	case "up":
		if m.modelPicker.fieldCursor > 0 {
			m.modelPicker.fieldCursor--
		}
		return m, nil
	case "down", "tab":
		if m.modelPicker.fieldCursor < total-1 {
			m.modelPicker.fieldCursor++
		}
		return m, nil
	case "enter":
		// Enter on the last field submits; otherwise advance.
		if m.modelPicker.fieldCursor < total-1 {
			m.modelPicker.fieldCursor++
			return m, nil
		}
		return m.submitProviderForm()
	case "backspace", "ctrl+h":
		i := m.modelPicker.fieldCursor
		if v := m.modelPicker.values[i]; v != "" {
			r := []rune(v)
			m.modelPicker.values[i] = string(r[:len(r)-1])
		}
		return m, nil
	}
	// Accept typed runes and pasted text.
	if msg.Key().Text != "" {
		text := msg.Key().Text
		m.modelPicker.values[m.modelPicker.fieldCursor] += text
	}
	return m, nil
}

// handleOverlayPaste routes a paste event into the appropriate open overlay
// text field. Returns (model, cmd, true) when the overlay consumed the paste,
// or (model, nil, false) to let the normal composer paste path handle it.
func (m model) handleOverlayPaste(text string) (tea.Model, tea.Cmd, bool) {
	if !m.modelPicker.open || m.modelPicker.loading {
		return m, nil, false
	}
	// Sanitise: collapse CRLF, strip bare CRs, trim leading/trailing whitespace.
	clean := strings.TrimSpace(strings.NewReplacer("\r\n", " ", "\r", "", "\n", " ", "\t", " ").Replace(text))
	if clean == "" {
		return m, nil, false
	}
	switch m.modelPicker.step {
	case "add-form":
		// Paste into the currently focused form field.
		m.modelPicker.values[m.modelPicker.fieldCursor] += clean
		return m, nil, true
	case "provider", "model":
		// Paste into the search/filter field.
		m.modelPicker.filter += clean
		m.modelPicker.rebuildItems()
		return m, nil, true
	}
	return m, nil, false
}

func (m model) handleOAuthKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "esc", "ctrl+c":
		return m.cancelProviderOAuth()
	}
	return m, nil
}

func (m model) selectModelPickerItem() (tea.Model, tea.Cmd) {
	if len(m.modelPicker.items) == 0 {
		return m, nil
	}
	item := m.modelPicker.items[m.modelPicker.cursor]

	// Handle auto sub-flow: provider → model selection for strong/weak.
	if m.modelPicker.autoStep != "" {
		if m.modelPicker.step == "provider" {
			if item == "(cascade default)" || item == autoProviderLabel {
				// Cannot select cascade/auto as a sub-model.
				return m, nil
			}
			// Move to model selection for this provider.
			m.modelPicker.selectedProvider = item
			switch {
			case strings.HasPrefix(m.modelPicker.autoStep, "strong"):
				m.modelPicker.autoStep = "strong-model"
			case strings.HasPrefix(m.modelPicker.autoStep, "medium"):
				m.modelPicker.autoStep = "medium-model"
			default: // weak-provider
				m.modelPicker.autoStep = "weak-model"
			}
			m.modelPicker.step = "model"
			m.modelPicker.loading = true
			m.modelPicker.filter = ""
			m.modelPicker.models = nil
			m.modelPicker.items = nil
			m.modelPicker.cursor = 0
			m.modelPicker.err = ""
			m.modelPicker.notice = "Loading models…"
			return m, m.loadModelModelsCmd(item)
		}
		// Model step in auto sub-flow: store result and return to auto-config.
		switch {
		case strings.HasPrefix(m.modelPicker.autoStep, "strong"):
			m.modelPicker.autoStrongProv = m.modelPicker.selectedProvider
			m.modelPicker.autoStrongModel = item
		case strings.HasPrefix(m.modelPicker.autoStep, "medium"):
			m.modelPicker.autoMediumProv = m.modelPicker.selectedProvider
			m.modelPicker.autoMediumModel = item
		default: // weak
			m.modelPicker.autoWeakProv = m.modelPicker.selectedProvider
			m.modelPicker.autoWeakModel = item
		}
		m.modelPicker.autoStep = ""
		m.modelPicker.step = "auto-config"
		m.modelPicker.filter = ""
		m.modelPicker.err = ""
		return m, nil
	}

	if m.modelPicker.step == "provider" {
		if item == autoProviderLabel {
			m.modelPicker.step = "auto-config"
			m.modelPicker.autoHighThreshold = 0.7
			m.modelPicker.autoLowThreshold = 0.3
			m.modelPicker.autoFocusLine = 0
			if ar := m.autoRouting(); ar != nil {
				if cfg := ar.GetAutoRoutingConfig(); cfg != nil {
					m.modelPicker.autoStrongProv = cfg.StrongProvider
					m.modelPicker.autoStrongModel = cfg.StrongModel
					m.modelPicker.autoMediumProv = cfg.MediumProvider
					m.modelPicker.autoMediumModel = cfg.MediumModel
					m.modelPicker.autoWeakProv = cfg.WeakProvider
					m.modelPicker.autoWeakModel = cfg.WeakModel
					m.modelPicker.autoHighThreshold = cfg.HighThreshold
					if m.modelPicker.autoHighThreshold <= 0 || m.modelPicker.autoHighThreshold >= 1 {
						m.modelPicker.autoHighThreshold = 0.7
					}
					m.modelPicker.autoLowThreshold = cfg.LowThreshold
					if m.modelPicker.autoLowThreshold <= 0 || m.modelPicker.autoLowThreshold >= 1 {
						m.modelPicker.autoLowThreshold = 0.3
					}
				}
			}
			return m, nil
		}
		if item == "(cascade default)" {
			m.modelPicker.loading = true
			m.modelPicker.err = ""
			m.modelPicker.notice = "Clearing pin…"
			return m, m.setModelPinCmd("", "")
		}
		m.modelPicker.selectedProvider = item
		m.modelPicker.step = "model"
		m.modelPicker.loading = true
		m.modelPicker.filter = ""
		m.modelPicker.models = nil
		m.modelPicker.items = nil
		m.modelPicker.cursor = 0
		m.modelPicker.err = ""
		m.modelPicker.notice = "Loading models…"
		return m, m.loadModelModelsCmd(item)
	}
	// Model step
	m.modelPicker.loading = true
	m.modelPicker.err = ""
	m.modelPicker.notice = "Applying model…"
	return m, m.setModelPinCmd(m.modelPicker.selectedProvider, item)
}

// --- Rendering ---

func (m model) renderModelPickerOverlay() string {
	th := m.theme
	w := m.width
	if w < 40 {
		w = 40
	}
	h := m.height - 4
	if h < 8 {
		h = 8
	}

	var body strings.Builder

	switch m.modelPicker.step {
	case "provider":
		m.renderProviderStep(&body, th, h)
	case "model":
		m.renderModelStep(&body, th, h)
	case "add-type":
		m.renderAddTypeStep(&body, th)
	case "add-form":
		m.renderAddFormStep(&body, th)
	case "oauth":
		m.renderOAuthStep(&body, th)
	case "auto-config":
		m.renderAutoConfigStep(&body, th)
	}

	box := th.InputBorderFocus.
		Width(w-2).
		MaxHeight(h).
		Padding(1, 2).
		Render(body.String())
	return m.paintCompletionPopup(box, w-2)
}

func (m model) renderProviderStep(body *strings.Builder, th Theme, h int) {
	title := "Model"
	help := "  ↑↓ move  enter select  type filter  esc close"
	if m.providerAdmin() != nil {
		help = "  ↑↓ move  enter select  filter  a add  d delete  esc close"
	}
	body.WriteString(th.Header.Render(title) + th.Muted.Render(help) + "\n")
	current := modelFooterText(m.modelPicker.currentProvider, m.modelPicker.currentModel)
	body.WriteString(th.Muted.Render("Currently: "+current) + "\n\n")

	if m.modelPicker.loading {
		body.WriteString(th.Muted.Render(first(m.modelPicker.notice, "Loading…")))
	} else if m.modelPicker.err != "" {
		body.WriteString(th.Error.Render(m.modelPicker.err))
	} else if len(m.modelPicker.items) == 0 {
		if m.modelPicker.filter != "" {
			body.WriteString(th.Muted.Render(fmt.Sprintf("No matches for %q", m.modelPicker.filter)))
		} else {
			if m.providerAdmin() != nil {
				body.WriteString(th.Muted.Render("No providers configured. Press 'a' to add one."))
			} else {
				body.WriteString(th.Muted.Render("No providers configured. Add one in Studio Settings."))
			}
		}
	} else {
		if m.modelPicker.filter != "" {
			body.WriteString(th.Muted.Render("Filter: "+m.modelPicker.filter) + "\n\n")
		}
		maxRows := h - 6
		if maxRows < 3 {
			maxRows = 3
		}
		start := 0
		if m.modelPicker.cursor >= maxRows {
			start = m.modelPicker.cursor - maxRows + 1
		}
		end := start + maxRows
		if end > len(m.modelPicker.items) {
			end = len(m.modelPicker.items)
		}
		for i := start; i < end; i++ {
			item := m.modelPicker.items[i]
			mark := "  "
			style := th.Text
			if i == m.modelPicker.cursor {
				mark = "› "
				style = th.Success
			}
			// Mark current selection and annotate type.
			suffix := ""
			if item == m.modelPicker.currentProvider {
				suffix = th.Muted.Render("  (current)")
			}
			if t := m.modelPicker.instanceTypeForProvider(item); t != "" && suffix == "" {
				suffix = th.Muted.Render("  (" + t + ")")
			}
			body.WriteString(style.Render(mark+item) + suffix + "\n")
		}
		if end < len(m.modelPicker.items) {
			body.WriteString(th.Muted.Render(fmt.Sprintf("  … %d more", len(m.modelPicker.items)-end)))
		}
	}

	// Delete confirmation prompt.
	if m.modelPicker.confirmDelete {
		body.WriteString("\n" + th.Error.Render(
			fmt.Sprintf("Delete %q? y confirm  n cancel", m.modelPicker.confirmDeleteName)))
	}
}

func (m model) renderModelStep(body *strings.Builder, th Theme, h int) {
	title := "Model · " + m.modelPicker.selectedProvider
	help := "  ↑↓ move  enter pin  type filter  esc back"
	body.WriteString(th.Header.Render(title) + th.Muted.Render(help) + "\n")
	current := modelFooterText(m.modelPicker.currentProvider, m.modelPicker.currentModel)
	body.WriteString(th.Muted.Render("Currently: "+current) + "\n\n")

	if m.modelPicker.loading {
		body.WriteString(th.Muted.Render(first(m.modelPicker.notice, "Loading…")))
	} else if m.modelPicker.err != "" {
		body.WriteString(th.Error.Render(m.modelPicker.err))
	} else if len(m.modelPicker.items) == 0 {
		if m.modelPicker.filter != "" {
			body.WriteString(th.Muted.Render(fmt.Sprintf("No matches for %q", m.modelPicker.filter)))
		} else {
			body.WriteString(th.Muted.Render("No models returned for this provider."))
		}
	} else {
		if m.modelPicker.filter != "" {
			body.WriteString(th.Muted.Render("Filter: "+m.modelPicker.filter) + "\n\n")
		}
		maxRows := h - 6
		if maxRows < 3 {
			maxRows = 3
		}
		start := 0
		if m.modelPicker.cursor >= maxRows {
			start = m.modelPicker.cursor - maxRows + 1
		}
		end := start + maxRows
		if end > len(m.modelPicker.items) {
			end = len(m.modelPicker.items)
		}
		for i := start; i < end; i++ {
			item := m.modelPicker.items[i]
			mark := "  "
			style := th.Text
			if i == m.modelPicker.cursor {
				mark = "› "
				style = th.Success
			}
			suffix := ""
			if item == m.modelPicker.currentModel &&
				m.modelPicker.selectedProvider == m.modelPicker.currentProvider {
				suffix = th.Muted.Render("  (current)")
			}
			// Rendering uses metadata loaded with this provider's model list.
			cw, ok := m.modelPicker.contextWindows[item]
			if !ok || cw.Size <= 0 {
				cw = backend.ModelContextWindow{Size: provider.ResolveFromStaticMap(item)}
				if cw.Size <= 0 {
					cw = backend.ModelContextWindow{Size: provider.DefaultContextWindow, IsFallback: true}
				}
			}
			label := "  " + formatTokenCount(int64(cw.Size))
			if cw.IsFallback {
				label += " (fallback)"
			}
			cwLabel := th.Muted.Render(label)
			body.WriteString(style.Render(mark+item) + cwLabel + suffix + "\n")
		}
		if end < len(m.modelPicker.items) {
			body.WriteString(th.Muted.Render(fmt.Sprintf("  … %d more", len(m.modelPicker.items)-end)))
		}
	}
}

func (m model) renderAddTypeStep(body *strings.Builder, th Theme) {
	body.WriteString(th.Header.Render("Add provider · choose type") +
		th.Muted.Render("  ↑↓ move  enter select  esc back") + "\n\n")
	if m.modelPicker.err != "" {
		body.WriteString(th.Error.Render(m.modelPicker.err) + "\n\n")
	}
	for i, t := range m.modelPicker.types {
		mark, style := "  ", th.Text
		if i == m.modelPicker.cursor {
			mark, style = "› ", th.Success
		}
		body.WriteString(style.Render(mark+t.DisplayName) + th.Muted.Render("  ("+t.ID+")") + "\n")
	}
}

func (m model) renderAddFormStep(body *strings.Builder, th Theme) {
	pp := m.modelPicker
	body.WriteString(th.Header.Render("Add "+pp.selectedType.DisplayName) +
		th.Muted.Render("  ↑↓/tab move  enter next/save  esc back") + "\n\n")
	if pp.err != "" {
		body.WriteString(th.Error.Render(pp.err) + "\n\n")
	}
	// Row 0 is the instance name.
	rows := make([]struct {
		label  string
		value  string
		secret bool
	}, 0, len(pp.fields)+1)
	rows = append(rows, struct {
		label  string
		value  string
		secret bool
	}{"Instance Name", pp.values[0], false})
	for i, f := range pp.fields {
		rows = append(rows, struct {
			label  string
			value  string
			secret bool
		}{f.Label, pp.values[i+1], f.Secret})
	}
	for i, r := range rows {
		mark, style := "  ", th.Text
		if i == pp.fieldCursor {
			mark, style = "› ", th.Success
		}
		shown := r.value
		if r.secret {
			shown = strings.Repeat("•", len([]rune(r.value)))
		}
		if i == pp.fieldCursor {
			shown += "▏"
		}
		body.WriteString(style.Render(mark+r.label+": ") + th.Text.Render(shown) + "\n")
	}
	if pp.loading {
		body.WriteString("\n")
		if pp.notice != "" {
			for _, line := range strings.Split(pp.notice, "\n") {
				body.WriteString(th.Success.Render(line) + "\n")
			}
		} else {
			body.WriteString(th.Muted.Render("Saving…"))
		}
	}
}

func (m model) renderOAuthStep(body *strings.Builder, th Theme) {
	pp := m.modelPicker
	body.WriteString(th.Header.Render("Authorize "+first(pp.selectedType.DisplayName, "xAI (OAuth)")) +
		th.Muted.Render("  esc cancel") + "\n\n")
	if pp.err != "" {
		body.WriteString(th.Error.Render(pp.err) + "\n\n")
	}
	if pp.notice != "" {
		for _, line := range strings.Split(pp.notice, "\n") {
			if line == "" {
				continue
			}
			body.WriteString(th.Success.Render(line) + "\n")
		}
	} else if pp.loading {
		body.WriteString(th.Muted.Render("Waiting for approval…"))
	}
}

func (m model) handleAutoConfigKey(msg tea.KeyMsg, key string) (tea.Model, tea.Cmd) {
	_ = msg
	switch key {
	case "esc", "ctrl+c":
		m.modelPicker.step = "provider"
		m.modelPicker.autoStep = ""
		m.modelPicker.filter = ""
		m.modelPicker.rebuildItems()
		return m, nil
	case "up", "k":
		if m.modelPicker.autoFocusLine > 0 {
			m.modelPicker.autoFocusLine--
			// Skip blank separator (line 5).
			if m.modelPicker.autoFocusLine == 5 {
				m.modelPicker.autoFocusLine--
			}
		}
		return m, nil
	case "down", "j":
		if m.modelPicker.autoFocusLine < 6 {
			m.modelPicker.autoFocusLine++
			// Skip blank separator (line 5).
			if m.modelPicker.autoFocusLine == 5 {
				m.modelPicker.autoFocusLine++
			}
		}
		return m, nil
	case "left":
		switch m.modelPicker.autoFocusLine {
		case 3: // High threshold
			m.modelPicker.autoHighThreshold -= 0.05
			if m.modelPicker.autoHighThreshold < 0.05 {
				m.modelPicker.autoHighThreshold = 0.05
			}
		case 4: // Low threshold
			m.modelPicker.autoLowThreshold -= 0.05
			if m.modelPicker.autoLowThreshold < 0.05 {
				m.modelPicker.autoLowThreshold = 0.05
			}
		}
		return m, nil
	case "right":
		switch m.modelPicker.autoFocusLine {
		case 3: // High threshold
			m.modelPicker.autoHighThreshold += 0.05
			if m.modelPicker.autoHighThreshold > 0.95 {
				m.modelPicker.autoHighThreshold = 0.95
			}
		case 4: // Low threshold
			m.modelPicker.autoLowThreshold += 0.05
			if m.modelPicker.autoLowThreshold > 0.95 {
				m.modelPicker.autoLowThreshold = 0.95
			}
		}
		return m, nil
	case "enter", " ":
		switch m.modelPicker.autoFocusLine {
		case 0: // Strong model
			m.modelPicker.autoStep = "strong-provider"
			m.modelPicker.step = "provider"
			m.modelPicker.filter = ""
			m.modelPicker.cursor = 0
			m.modelPicker.rebuildItems()
			return m, nil
		case 1: // Medium model
			m.modelPicker.autoStep = "medium-provider"
			m.modelPicker.step = "provider"
			m.modelPicker.filter = ""
			m.modelPicker.cursor = 0
			m.modelPicker.rebuildItems()
			return m, nil
		case 2: // Weak model
			m.modelPicker.autoStep = "weak-provider"
			m.modelPicker.step = "provider"
			m.modelPicker.filter = ""
			m.modelPicker.cursor = 0
			m.modelPicker.rebuildItems()
			return m, nil
		case 3: // High threshold — handled by left/right, no enter action
		case 4: // Low threshold — handled by left/right, no enter action
		case 5: // blank separator — skip
		case 6: // Confirm
			return m.confirmAutoRouting()
		}
	}
	return m, nil
}

func (m model) confirmAutoRouting() (tea.Model, tea.Cmd) {
	if m.modelPicker.autoStrongProv == "" || m.modelPicker.autoStrongModel == "" {
		m.modelPicker.err = "Strong model is not configured."
		return m, nil
	}
	if m.modelPicker.autoWeakProv == "" || m.modelPicker.autoWeakModel == "" {
		m.modelPicker.err = "Weak model is not configured."
		return m, nil
	}
	// Medium tier is optional, but if any medium field is set, both are required.
	hasMediumAny := m.modelPicker.autoMediumProv != "" || m.modelPicker.autoMediumModel != ""
	if hasMediumAny {
		if m.modelPicker.autoMediumProv == "" || m.modelPicker.autoMediumModel == "" {
			m.modelPicker.err = "Medium model is not fully configured."
			return m, nil
		}
	}
	if m.modelPicker.autoHighThreshold <= m.modelPicker.autoLowThreshold {
		m.modelPicker.err = "High threshold must be greater than low threshold."
		return m, nil
	}
	ar := m.autoRouting()
	if ar == nil {
		m.modelPicker.err = "Auto routing not supported by this backend."
		return m, nil
	}
	m.modelPicker.loading = true
	m.modelPicker.notice = "Configuring auto routing…"
	cfg := backend.AutoRoutingConfig{
		StrongProvider: m.modelPicker.autoStrongProv,
		StrongModel:    m.modelPicker.autoStrongModel,
		MediumProvider: m.modelPicker.autoMediumProv,
		MediumModel:    m.modelPicker.autoMediumModel,
		WeakProvider:   m.modelPicker.autoWeakProv,
		WeakModel:      m.modelPicker.autoWeakModel,
		HighThreshold:  m.modelPicker.autoHighThreshold,
		LowThreshold:   m.modelPicker.autoLowThreshold,
	}
	return m, func() tea.Msg {
		effP, effM, err := ar.SetAutoRouting(m.ctx, cfg)
		return modelPinAppliedMsg{provider: "auto", model: "auto", effP: effP, effM: effM, err: err}
	}
}

func (m model) renderAutoConfigStep(body *strings.Builder, th Theme) {
	body.WriteString(th.Header.Render("✦ Auto Model Routing") +
		th.Muted.Render("  ↑↓ move  enter select  ← → threshold  esc cancel") + "\n\n")

	if m.modelPicker.err != "" {
		body.WriteString(th.Error.Render(m.modelPicker.err) + "\n\n")
	}

	lines := []struct {
		label string
		value string
	}{
		{"Strong (complex tasks)", m.modelPicker.autoStrongProv + " / " + m.modelPicker.autoStrongModel},
		{"Medium (standard tasks)", m.modelPicker.autoMediumProv + " / " + m.modelPicker.autoMediumModel},
		{"Weak (simple tasks)", m.modelPicker.autoWeakProv + " / " + m.modelPicker.autoWeakModel},
		{"High Threshold", fmt.Sprintf("%.2f", m.modelPicker.autoHighThreshold)},
		{"Low Threshold", fmt.Sprintf("%.2f", m.modelPicker.autoLowThreshold)},
		// separator
		{"", ""},
		// confirm
		{"Confirm", ""},
	}

	for i, line := range lines {
		mark, style := "  ", th.Text
		if i == m.modelPicker.autoFocusLine {
			mark, style = "› ", th.Success
		}
		switch i {
		case 0, 1, 2: // model lines
			val := line.value
			if val == " / " {
				val = th.Muted.Render("(not set)")
			} else {
				val = th.Text.Render(val)
			}
			body.WriteString(style.Render(mark+line.label+": ") + val + th.Muted.Render("  [Enter]") + "\n")
		case 3, 4: // threshold lines
			body.WriteString(style.Render(mark+line.label+": "+line.value) + th.Muted.Render("  [← →]") + "\n")
		case 5: // blank separator
			body.WriteString("\n")
		case 6: // confirm
			body.WriteString(style.Render(mark+line.label) + th.Muted.Render("  [Enter]") + "\n")
		}
	}
}
