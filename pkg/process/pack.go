// Package process defines Code Cloud process packs and the pure, pack-driven
// engine that keeps the work-item board of a process run.
//
// Nothing in this package calls a model, and no Go code here names a
// specific role, item kind, track or flag: those are plain string ids
// declared by a pack and validated against it. The engine only knows its
// own vocabulary (item statuses, report statuses, rule types and run
// statuses). The Orchestrator agent in pkg/api acts on a run through tools
// whose every write is checked by the rules in rules.go.
package process

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Pack-declared identifiers. Their valid values come from the pack.
type (
	RoleID  string
	KindID  string
	TrackID string
	FlagID  string
)

// PackSchema is the pack schema version this engine reads.
const PackSchema = 2

// RuleType names one of the engine's generic rule types.
type RuleType string

const (
	RuleRequires        RuleType = "requires"
	RuleOwner           RuleType = "owner"
	RuleBlockedParent   RuleType = "blocked_parent"
	RuleExclusive       RuleType = "exclusive"
	RuleLoopLimit       RuleType = "loop_limit"
	RuleDeliverRequires RuleType = "deliver_requires"
	// RuleInterruptLimit caps how often the Orchestrator may interrupt an
	// item's handoffs (Kind optional; Max, default DefaultMaxInterrupts).
	RuleInterruptLimit RuleType = "interrupt_limit"
)

// DefaultMaxInterrupts is the interrupt_limit cap when a rule sets none.
const DefaultMaxInterrupts = 2

// Delivery is how a finished run is delivered.
type Delivery string

const (
	// DeliveryPR opens or updates a pull request (the default).
	DeliveryPR Delivery = "pr"
	// DeliveryMessage posts the summary (and artifacts) as a message.
	DeliveryMessage Delivery = "message"
	// DeliveryNone ends the run without a delivery artifact.
	DeliveryNone Delivery = "none"
)

// DefaultArtifactsDir is the artifacts folder when a pack sets none.
const DefaultArtifactsDir = "docs"

// RoleMemory is the memory scope of a role.
type RoleMemory string

const (
	// MemorySession keeps the role's memory in its own session (default).
	MemorySession RoleMemory = "session"
	// MemoryShared lets the role read and write the team's shared memory.
	MemoryShared RoleMemory = "shared"
)

// ToolGroup names a group of tools a role may use.
type ToolGroup string

const (
	ToolGroupBrowser ToolGroup = "browser"
	ToolGroupWeb     ToolGroup = "web"
	ToolGroupFiles   ToolGroup = "files"
	ToolGroupShell   ToolGroup = "shell"
	ToolGroupMCP     ToolGroup = "mcp"
	ToolGroupMemory  ToolGroup = "memory"
	ToolGroupCode    ToolGroup = "code"
)

// KnownToolGroups lists every tool group a pack may name.
func KnownToolGroups() []ToolGroup {
	return []ToolGroup{ToolGroupBrowser, ToolGroupWeb, ToolGroupFiles, ToolGroupShell, ToolGroupMCP, ToolGroupMemory, ToolGroupCode}
}

// RoleSpec is one agent of the team.
type RoleSpec struct {
	ID           RoleID `yaml:"id" json:"id"`
	Name         string `yaml:"name" json:"name"`
	Description  string `yaml:"description,omitempty" json:"description,omitempty"`
	Instructions string `yaml:"instructions" json:"instructions"`
	// Provider and Model choose the role's LLM; empty means the default.
	Provider     string   `yaml:"provider,omitempty" json:"provider,omitempty"`
	Model        string   `yaml:"model,omitempty" json:"model,omitempty"`
	Capabilities []string `yaml:"capabilities,omitempty" json:"capabilities,omitempty"`
	OwnsDocs     []string `yaml:"owns_docs,omitempty" json:"ownsDocs,omitempty"`
	// ToolGroups restricts the role's tools. Adapters enforce it through
	// TurnSpec.ToolGroups; empty means the adapter's default tools.
	ToolGroups []string `yaml:"tool_groups,omitempty" json:"toolGroups,omitempty"`
	// Memory is session (default) or shared.
	Memory RoleMemory `yaml:"memory,omitempty" json:"memory,omitempty"`
}

// MemoryMode is the role's memory scope (MemorySession when unset).
func (r *RoleSpec) MemoryMode() RoleMemory {
	if r.Memory == "" {
		return MemorySession
	}
	return r.Memory
}

// Has reports whether the role has capability c.
func (r *RoleSpec) Has(c string) bool {
	for _, x := range r.Capabilities {
		if x == c {
			return true
		}
	}
	return false
}

// KindSpec is one kind of work item.
type KindSpec struct {
	ID     KindID `yaml:"id" json:"id"`
	Label  string `yaml:"label" json:"label"`
	Prefix string `yaml:"prefix" json:"prefix"`
	// Owner is the role that works items of this kind. Clarification kinds
	// have no fixed owner: each item names its owner.
	Owner         RoleID `yaml:"owner,omitempty" json:"owner,omitempty"`
	Clarification bool   `yaml:"clarification,omitempty" json:"clarification,omitempty"`
	// AnyOwner marks a work kind whose owner is chosen per item (any role
	// of the pack), for teams whose roles grow over time.
	AnyOwner bool   `yaml:"any_owner,omitempty" json:"anyOwner,omitempty"`
	Produces string `yaml:"produces,omitempty" json:"produces,omitempty"`
	Work     bool   `yaml:"work,omitempty" json:"work,omitempty"`
	Review   bool   `yaml:"review,omitempty" json:"review,omitempty"`
}

// FlagSpec is a request property the classifier detects.
type FlagSpec struct {
	ID          FlagID `yaml:"id" json:"id"`
	Description string `yaml:"description" json:"description"`
}

// TrackSpec is a request class.
type TrackSpec struct {
	ID          TrackID `yaml:"id" json:"id"`
	Description string  `yaml:"description" json:"description"`
}

// RuleSpec is one declarative rule; Type selects which fields apply.
type RuleSpec struct {
	Type RuleType `yaml:"type" json:"type"`
	// requires
	Kind             KindID   `yaml:"kind,omitempty" json:"kind,omitempty"`
	Needs            []KindID `yaml:"needs,omitempty" json:"needs,omitempty"`
	WhenFlag         FlagID   `yaml:"when_flag,omitempty" json:"whenFlag,omitempty"`
	UnlessKind       []KindID `yaml:"unless_kind,omitempty" json:"unlessKind,omitempty"`
	SatisfiedByPrior bool     `yaml:"satisfied_by_prior,omitempty" json:"satisfiedByPrior,omitempty"`
	// exclusive
	Capability string `yaml:"capability,omitempty" json:"capability,omitempty"`
	// loop_limit (Kind is the work kind counted)
	Max int `yaml:"max,omitempty" json:"max,omitempty"`
	// deliver_requires
	AllDone         []KindID `yaml:"all_done,omitempty" json:"allDone,omitempty"`
	ReviewAfterWork bool     `yaml:"review_after_work,omitempty" json:"reviewAfterWork,omitempty"`
	NoBlocked       bool     `yaml:"no_blocked,omitempty" json:"noBlocked,omitempty"`
	AtLeastOne      []KindID `yaml:"at_least_one,omitempty" json:"atLeastOne,omitempty"`

	Reason string `yaml:"reason,omitempty" json:"reason,omitempty"`
}

// Pack is a process definition.
type Pack struct {
	Schema       int         `yaml:"schema" json:"schema"`
	ID           string      `yaml:"id" json:"id"`
	Name         string      `yaml:"name" json:"name"`
	Version      string      `yaml:"version" json:"version"`
	Description  string      `yaml:"description,omitempty" json:"description,omitempty"`
	MaxLoops     int         `yaml:"max_loops,omitempty" json:"maxLoops,omitempty"`
	Roles        []RoleSpec  `yaml:"roles" json:"roles"`
	Kinds        []KindSpec  `yaml:"kinds" json:"kinds"`
	FindingsKind KindID      `yaml:"findings_kind,omitempty" json:"findingsKind,omitempty"`
	BlockedKind  KindID      `yaml:"blocked_kind,omitempty" json:"blockedKind,omitempty"`
	Flags        []FlagSpec  `yaml:"flags,omitempty" json:"flags,omitempty"`
	Tracks       []TrackSpec `yaml:"tracks" json:"tracks"`
	Rules        []RuleSpec  `yaml:"rules" json:"rules"`
	// Gates are the approval gates: results the user approves before the
	// work that depends on them starts.
	Gates    []GateSpec `yaml:"gates,omitempty" json:"gates,omitempty"`
	Playbook string     `yaml:"playbook" json:"playbook"`
	// Delivery is pr (default), message or none.
	Delivery Delivery `yaml:"delivery,omitempty" json:"delivery,omitempty"`
	// ArtifactsDir is the relative folder for role artifacts (default docs).
	ArtifactsDirPath string `yaml:"artifacts_dir,omitempty" json:"artifactsDir,omitempty"`
	// Library records where a team library pack came from and who created
	// and last changed it (Process Studio; set by the server, never from a
	// client).
	Library *LibraryInfo `yaml:"library,omitempty" json:"library,omitempty"`
}

// DeliveryMode is the pack's delivery mode (DeliveryPR when unset).
func (p *Pack) DeliveryMode() Delivery {
	if p.Delivery == "" {
		return DeliveryPR
	}
	return p.Delivery
}

// ArtifactsDir is the pack's artifacts folder (DefaultArtifactsDir when unset).
func (p *Pack) ArtifactsDir() string {
	if p.ArtifactsDirPath == "" {
		return DefaultArtifactsDir
	}
	return p.ArtifactsDirPath
}

// ValidateToolGroups checks every role's tool groups against allowed.
func (p *Pack) ValidateToolGroups(allowed []ToolGroup) error {
	ok := map[ToolGroup]bool{}
	for _, g := range allowed {
		ok[g] = true
	}
	for i, r := range p.Roles {
		for j, g := range r.ToolGroups {
			if !ok[ToolGroup(g)] {
				return packErr(p.ID, fmt.Sprintf("roles[%d].tool_groups[%d]", i, j), "unknown tool group %q", g)
			}
		}
	}
	return nil
}

func validArtifactsDir(dir string) bool {
	if dir == "" || strings.HasPrefix(dir, "/") || strings.Contains(dir, "\\") {
		return false
	}
	for _, part := range strings.Split(dir, "/") {
		if part == ".." {
			return false
		}
	}
	return path.Clean(dir) == dir && dir != "."
}

// DefaultMaxLoops bounds rework loops when the pack does not set max_loops.
const DefaultMaxLoops = 3

var (
	fileNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	idRe       = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	kindIDRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	prefixRe   = regexp.MustCompile(`^[A-Z]{2,6}$`)
)

// ParsePack decodes and validates a pack.
func ParsePack(data []byte) (*Pack, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var p Pack
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("process pack: %w", err)
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

// Role returns the role with id, or nil.
func (p *Pack) Role(id RoleID) *RoleSpec {
	for i := range p.Roles {
		if p.Roles[i].ID == id {
			return &p.Roles[i]
		}
	}
	return nil
}

// Kind returns the kind with id, or nil.
func (p *Pack) Kind(id KindID) *KindSpec {
	for i := range p.Kinds {
		if p.Kinds[i].ID == id {
			return &p.Kinds[i]
		}
	}
	return nil
}

// HasFlag reports whether the pack declares flag id.
func (p *Pack) HasFlag(id FlagID) bool {
	for _, f := range p.Flags {
		if f.ID == id {
			return true
		}
	}
	return false
}

// HasTrack reports whether the pack declares track id.
func (p *Pack) HasTrack(id TrackID) bool {
	for _, t := range p.Tracks {
		if t.ID == id {
			return true
		}
	}
	return false
}

// RoleName is the display name of a role (the raw id when unknown).
func (p *Pack) RoleName(id RoleID) string {
	if r := p.Role(id); r != nil && r.Name != "" {
		return r.Name
	}
	return string(id)
}

// KindLabel is the label of a kind (the raw id when unknown).
func (p *Pack) KindLabel(id KindID) string {
	if k := p.Kind(id); k != nil && k.Label != "" {
		return k.Label
	}
	return string(id)
}

// InterruptMax is the effective cap of an interrupt_limit rule.
func (p *Pack) InterruptMax(r *RuleSpec) int {
	if r.Max > 0 {
		return r.Max
	}
	return DefaultMaxInterrupts
}

// LoopMax is the effective cap of a loop_limit rule.
func (p *Pack) LoopMax(r *RuleSpec) int {
	if r.Max > 0 {
		return r.Max
	}
	if p.MaxLoops > 0 {
		return p.MaxLoops
	}
	return DefaultMaxLoops
}

// DeliverRule returns the pack's deliver_requires rule.
func (p *Pack) DeliverRule() *RuleSpec {
	for i := range p.Rules {
		if p.Rules[i].Type == RuleDeliverRequires {
			return &p.Rules[i]
		}
	}
	return nil
}

func packErr(id, path, format string, a ...any) error {
	msg := fmt.Sprintf(format, a...)
	if path != "" {
		msg = path + ": " + msg
	}
	if id == "" {
		return errors.New("process pack: " + msg)
	}
	return fmt.Errorf("process pack %s: %s", id, msg)
}

// Validate checks the pack's structural rules. Errors name the field path.
func (p *Pack) Validate() error {
	if p.Schema != PackSchema {
		return packErr(p.ID, "schema", "must be %d (got %d)", PackSchema, p.Schema)
	}
	if p.ID == "" {
		return packErr("", "id", "is required")
	}
	if !idRe.MatchString(p.ID) {
		return packErr(p.ID, "id", "must be lowercase letters, digits, - or _")
	}
	if p.Name == "" {
		return packErr(p.ID, "name", "is required")
	}
	if p.Library != nil && len(p.Library.ForkedFrom) > 120 {
		return packErr(p.ID, "library.forked_from", "is longer than 120 characters")
	}
	if p.Version == "" {
		return packErr(p.ID, "version", "is required")
	}
	if p.MaxLoops == 0 {
		p.MaxLoops = DefaultMaxLoops
	}
	if p.MaxLoops < 1 {
		return packErr(p.ID, "max_loops", "must be at least 1")
	}
	if len(p.Roles) == 0 {
		return packErr(p.ID, "roles", "at least one role is required")
	}
	caps := map[string]bool{}
	roles := map[RoleID]bool{}
	for i, r := range p.Roles {
		path := fmt.Sprintf("roles[%d]", i)
		if !idRe.MatchString(string(r.ID)) {
			return packErr(p.ID, path+".id", "invalid role id %q", r.ID)
		}
		if roles[r.ID] {
			return packErr(p.ID, path+".id", "duplicate role %q", r.ID)
		}
		roles[r.ID] = true
		if strings.TrimSpace(r.Name) == "" {
			return packErr(p.ID, path+".name", "is required")
		}
		if strings.TrimSpace(r.Instructions) == "" {
			return packErr(p.ID, path+".instructions", "is required")
		}
		for j, d := range r.OwnsDocs {
			if !fileNameRe.MatchString(d) {
				return packErr(p.ID, fmt.Sprintf("%s.owns_docs[%d]", path, j), "%q is not a bare file name", d)
			}
		}
		for _, c := range r.Capabilities {
			caps[c] = true
		}
		switch r.Memory {
		case "", MemorySession, MemoryShared:
		default:
			return packErr(p.ID, path+".memory", "unknown memory mode %q", r.Memory)
		}
	}
	if err := p.ValidateToolGroups(KnownToolGroups()); err != nil {
		return err
	}
	switch p.Delivery {
	case "", DeliveryPR, DeliveryMessage, DeliveryNone:
	default:
		return packErr(p.ID, "delivery", "unknown mode %q", p.Delivery)
	}
	if p.ArtifactsDirPath != "" && !validArtifactsDir(p.ArtifactsDirPath) {
		return packErr(p.ID, "artifacts_dir", "%q must be a relative path without ..", p.ArtifactsDirPath)
	}
	if len(p.Kinds) == 0 {
		return packErr(p.ID, "kinds", "at least one kind is required")
	}
	kinds := map[KindID]*KindSpec{}
	prefixes := map[string]bool{}
	hasWork := false
	for i := range p.Kinds {
		k := &p.Kinds[i]
		path := fmt.Sprintf("kinds[%d]", i)
		if !kindIDRe.MatchString(string(k.ID)) {
			return packErr(p.ID, path+".id", "invalid kind id %q", k.ID)
		}
		if kinds[k.ID] != nil {
			return packErr(p.ID, path+".id", "duplicate kind %q", k.ID)
		}
		kinds[k.ID] = k
		if strings.TrimSpace(k.Label) == "" {
			return packErr(p.ID, path+".label", "is required")
		}
		if !prefixRe.MatchString(k.Prefix) {
			return packErr(p.ID, path+".prefix", "%q must be 2-6 capital letters", k.Prefix)
		}
		if prefixes[k.Prefix] {
			return packErr(p.ID, path+".prefix", "duplicate prefix %q", k.Prefix)
		}
		prefixes[k.Prefix] = true
		set := 0
		for _, b := range []bool{k.Owner != "", k.Clarification, k.AnyOwner} {
			if b {
				set++
			}
		}
		if set != 1 {
			return packErr(p.ID, path, "exactly one of owner and clarification (or any_owner) must be set")
		}
		if k.Owner != "" && !roles[k.Owner] {
			return packErr(p.ID, path+".owner", "unknown role %q", k.Owner)
		}
		if k.Produces != "" && !fileNameRe.MatchString(k.Produces) {
			return packErr(p.ID, path+".produces", "%q is not a bare file name", k.Produces)
		}
		if k.Work && k.Review {
			return packErr(p.ID, path, "a kind cannot be both work and review")
		}
		if k.Clarification && (k.Work || k.Review) {
			return packErr(p.ID, path, "a clarification kind cannot be work or review")
		}
		hasWork = hasWork || k.Work
	}
	if !hasWork {
		return packErr(p.ID, "kinds", "at least one work kind is required")
	}
	if p.FindingsKind != "" {
		k := kinds[p.FindingsKind]
		if k == nil {
			return packErr(p.ID, "findings_kind", "unknown kind %q", p.FindingsKind)
		}
		if k.Clarification {
			return packErr(p.ID, "findings_kind", "%q is a clarification kind; findings need a kind with an owner", p.FindingsKind)
		}
	}
	if p.BlockedKind != "" {
		k := kinds[p.BlockedKind]
		if k == nil {
			return packErr(p.ID, "blocked_kind", "unknown kind %q", p.BlockedKind)
		}
		if !k.Clarification {
			return packErr(p.ID, "blocked_kind", "%q must be a clarification kind", p.BlockedKind)
		}
	}
	flags := map[FlagID]bool{}
	for i, f := range p.Flags {
		path := fmt.Sprintf("flags[%d]", i)
		if !idRe.MatchString(string(f.ID)) {
			return packErr(p.ID, path+".id", "invalid flag id %q", f.ID)
		}
		if flags[f.ID] {
			return packErr(p.ID, path+".id", "duplicate flag %q", f.ID)
		}
		if strings.TrimSpace(f.Description) == "" {
			return packErr(p.ID, path+".description", "is required")
		}
		flags[f.ID] = true
	}
	if len(p.Tracks) == 0 {
		return packErr(p.ID, "tracks", "at least one track is required")
	}
	tracks := map[TrackID]bool{}
	for i, t := range p.Tracks {
		path := fmt.Sprintf("tracks[%d]", i)
		if !idRe.MatchString(string(t.ID)) {
			return packErr(p.ID, path+".id", "invalid track id %q", t.ID)
		}
		if tracks[t.ID] {
			return packErr(p.ID, path+".id", "duplicate track %q", t.ID)
		}
		if strings.TrimSpace(t.Description) == "" {
			return packErr(p.ID, path+".description", "is required")
		}
		tracks[t.ID] = true
	}
	kindList := func(path string, ids []KindID) error {
		for j, id := range ids {
			if kinds[id] == nil {
				return packErr(p.ID, fmt.Sprintf("%s[%d]", path, j), "unknown kind %q", id)
			}
		}
		return nil
	}
	deliver := 0
	for i := range p.Rules {
		r := &p.Rules[i]
		path := fmt.Sprintf("rules[%d]", i)
		switch r.Type {
		case RuleRequires:
			if kinds[r.Kind] == nil {
				return packErr(p.ID, path+".kind", "unknown kind %q", r.Kind)
			}
			if len(r.Needs) == 0 {
				return packErr(p.ID, path+".needs", "at least one kind is required")
			}
			if err := kindList(path+".needs", r.Needs); err != nil {
				return err
			}
			if err := kindList(path+".unless_kind", r.UnlessKind); err != nil {
				return err
			}
			if r.WhenFlag != "" && !flags[r.WhenFlag] {
				return packErr(p.ID, path+".when_flag", "unknown flag %q", r.WhenFlag)
			}
		case RuleOwner, RuleBlockedParent:
		case RuleExclusive:
			if r.Capability == "" {
				return packErr(p.ID, path+".capability", "is required")
			}
			if !caps[r.Capability] {
				return packErr(p.ID, path+".capability", "no role has capability %q", r.Capability)
			}
		case RuleLoopLimit:
			k := kinds[r.Kind]
			if k == nil {
				return packErr(p.ID, path+".kind", "unknown kind %q", r.Kind)
			}
			if !k.Work {
				return packErr(p.ID, path+".kind", "%q is not a work kind", r.Kind)
			}
			if r.Max < 0 {
				return packErr(p.ID, path+".max", "must not be negative")
			}
		case RuleInterruptLimit:
			if r.Kind != "" && kinds[r.Kind] == nil {
				return packErr(p.ID, path+".kind", "unknown kind %q", r.Kind)
			}
			if r.Max < 0 {
				return packErr(p.ID, path+".max", "must not be negative")
			}
		case RuleDeliverRequires:
			deliver++
			for _, l := range []struct {
				name string
				ids  []KindID
			}{{"all_done", r.AllDone}, {"at_least_one", r.AtLeastOne}} {
				if err := kindList(path+"."+l.name, l.ids); err != nil {
					return err
				}
			}
		default:
			return packErr(p.ID, path+".type", "unknown rule type %q", r.Type)
		}
	}
	if err := p.validateGates(kinds); err != nil {
		return err
	}
	if deliver != 1 {
		return packErr(p.ID, "rules", "exactly one deliver_requires rule is required (got %d)", deliver)
	}
	if strings.TrimSpace(p.Playbook) == "" {
		return packErr(p.ID, "playbook", "is required")
	}
	return nil
}

var approverRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9 _-]{0,39}$`)

func (p *Pack) validateGates(kinds map[KindID]*KindSpec) error {
	ids := map[string]bool{}
	for i := range p.Gates {
		g := &p.Gates[i]
		path := fmt.Sprintf("gates[%d]", i)
		if !idRe.MatchString(g.ID) {
			return packErr(p.ID, path+".id", "invalid gate id %q", g.ID)
		}
		if ids[g.ID] {
			return packErr(p.ID, path+".id", "duplicate gate %q", g.ID)
		}
		ids[g.ID] = true
		k := kinds[g.Kind]
		if k == nil {
			return packErr(p.ID, path+".kind", "unknown kind %q", g.Kind)
		}
		if k.Clarification {
			return packErr(p.ID, path+".kind", "%q is a clarification kind; answers are never gated", g.Kind)
		}
		docs := p.GateDocs(g)
		if len(docs) == 0 {
			return packErr(p.ID, path+".documents", "required when the kind produces nothing")
		}
		for j, d := range docs {
			if !fileNameRe.MatchString(d) {
				return packErr(p.ID, fmt.Sprintf("%s.documents[%d]", path, j), "%q is not a bare file name", d)
			}
		}
		if !g.RiskAtLeast.Valid() {
			return packErr(p.ID, path+".risk_at_least", "must be low, medium or high (got %q)", g.RiskAtLeast)
		}
		for j, b := range g.Blocks {
			bk := kinds[b]
			switch {
			case bk == nil:
				return packErr(p.ID, fmt.Sprintf("%s.blocks[%d]", path, j), "unknown kind %q", b)
			case b == g.Kind:
				return packErr(p.ID, fmt.Sprintf("%s.blocks[%d]", path, j), "a gate cannot block its own kind %q", b)
			case bk.Clarification:
				return packErr(p.ID, fmt.Sprintf("%s.blocks[%d]", path, j), "%q is a clarification kind; answers are never blocked", b)
			}
		}
		if g.Approver != "" && !approverRe.MatchString(g.Approver) {
			return packErr(p.ID, path+".approver", "invalid approver label %q", g.Approver)
		}
	}
	return nil
}

// Digest is a short stable hash of the pack's canonical JSON.
func (p *Pack) Digest() string {
	b, err := json.Marshal(p)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:12]
}

// Clone returns a deep copy of the pack.
func (p *Pack) Clone() *Pack {
	b, err := json.Marshal(p)
	if err != nil {
		c := *p
		return &c
	}
	var c Pack
	_ = json.Unmarshal(b, &c)
	return &c
}

// WithRole returns a validated copy of the pack with spec appended.
func (p *Pack) WithRole(spec RoleSpec) (*Pack, error) {
	if p.Role(spec.ID) != nil {
		return nil, packErr(p.ID, "roles", "duplicate role %q", spec.ID)
	}
	c := p.Clone()
	c.Roles = append(c.Roles, spec)
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// UpdateRole returns a validated copy of the pack with role id changed by fn.
func (p *Pack) UpdateRole(id RoleID, fn func(*RoleSpec)) (*Pack, error) {
	c := p.Clone()
	r := c.Role(id)
	if r == nil {
		return nil, packErr(p.ID, "roles", "unknown role %q", id)
	}
	fn(r)
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// WithoutRole returns a validated copy of the pack without role id. A role
// that owns a kind cannot be removed.
func (p *Pack) WithoutRole(id RoleID) (*Pack, error) {
	if p.Role(id) == nil {
		return nil, packErr(p.ID, "roles", "unknown role %q", id)
	}
	for _, k := range p.Kinds {
		if k.Owner == id {
			return nil, packErr(p.ID, "roles", "role %q owns kind %q", id, k.ID)
		}
	}
	c := p.Clone()
	roles := c.Roles[:0]
	for _, r := range c.Roles {
		if r.ID != id {
			roles = append(roles, r)
		}
	}
	c.Roles = roles
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// RolesTable lists the pack's roles for prompts.
func RolesTable(p *Pack) string {
	var b strings.Builder
	for _, r := range p.Roles {
		fmt.Fprintf(&b, "- `%s` %s", r.ID, r.Name)
		if r.Description != "" {
			fmt.Fprintf(&b, ": %s", strings.TrimSpace(r.Description))
		}
		if len(r.OwnsDocs) > 0 {
			fmt.Fprintf(&b, " (owns %s)", strings.Join(r.OwnsDocs, ", "))
		}
		if len(r.Capabilities) > 0 {
			fmt.Fprintf(&b, " [%s]", strings.Join(r.Capabilities, ", "))
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// KindsTable lists the pack's item kinds for prompts.
func KindsTable(p *Pack) string {
	var b strings.Builder
	for _, k := range p.Kinds {
		fmt.Fprintf(&b, "- `%s` %s (ids %s-n)", k.ID, k.Label, k.Prefix)
		switch {
		case k.Clarification:
			b.WriteString(": a question for a role you choose per item")
		case k.AnyOwner:
			b.WriteString(": for the role you choose per item")
		default:
			fmt.Fprintf(&b, ": owned by `%s`", k.Owner)
		}
		if k.Produces != "" {
			fmt.Fprintf(&b, ", produces %s", k.Produces)
		}
		if k.Work {
			b.WriteString(", changes code")
		}
		if k.Review {
			b.WriteString(", a review")
		}
		b.WriteString("\n")
	}
	if p.FindingsKind != "" {
		fmt.Fprintf(&b, "Review findings become `%s` items.\n", p.FindingsKind)
	}
	if p.BlockedKind != "" {
		fmt.Fprintf(&b, "Questions from a blocked role become `%s` items.\n", p.BlockedKind)
	}
	return strings.TrimRight(b.String(), "\n")
}

// RenderPlaybook substitutes the {{roles}}, {{kinds}} and {{rules}}
// placeholders of the pack's playbook.
func RenderPlaybook(p *Pack) string {
	return strings.TrimSpace(strings.NewReplacer(
		"{{roles}}", RolesTable(p),
		"{{kinds}}", KindsTable(p),
		"{{rules}}", RulesSummary(p),
	).Replace(p.Playbook))
}
