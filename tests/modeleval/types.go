// Command modeleval runs the same tasks (Chat, Code, Bot and Code Cloud
// factory scenarios) on several models against an already-running local
// Astonish daemon, measures how each model behaves, and writes a comparison
// report that separates service flaws from model limits.
//
// It makes real, paid model calls and is run only through `make model-eval`,
// never by `go test ./...` (the unit tests use httptest fakes).
//
// Usage: go run ./tests/modeleval -models all -scenarios all -reps 3
package main

import (
	"context"
	"time"
)

// Surface is the product surface a scenario exercises.
type Surface string

const (
	SurfaceChat Surface = "chat"
	SurfaceCode Surface = "code"
	SurfaceBot  Surface = "bot"
	// SurfaceFactory is a Code Cloud factory run (REQ → ARCH/UX → CODE → QA).
	SurfaceFactory Surface = "factory"
)

// Outcome is the graded result of one run.
type Outcome string

const (
	OutcomePass      Outcome = "pass"
	OutcomeFail      Outcome = "fail"
	OutcomeGaveUp    Outcome = "gave_up"
	OutcomeAskedUser Outcome = "asked_user"
	OutcomeError     Outcome = "error"
	OutcomeTimeout   Outcome = "timeout"
)

// AllOutcomes lists outcomes in report order.
var AllOutcomes = []Outcome{OutcomePass, OutcomeFail, OutcomeGaveUp, OutcomeAskedUser, OutcomeTimeout, OutcomeError}

// CheckType is a deterministic scenario check.
type CheckType string

const (
	// CheckContains: the final text contains Value (case-insensitive).
	CheckContains CheckType = "contains"
	// CheckToolUsed: at least one of the `|`-separated tool names was called.
	CheckToolUsed CheckType = "tool_used"
	// CheckFileExists: the session produced a file whose path ends with Value
	// (e.g. ".md"): a published artifact, a write_file/edit_file path, or a
	// file in /workspace or a /workspace directory the message names (files a
	// script wrote through shell_command).
	CheckFileExists CheckType = "file_exists"
	// CheckHiddenTests: the code scenario's hidden tests all pass.
	CheckHiddenTests CheckType = "hidden_tests"
)

// FrictionCategory classifies where a model struggled, in service terms.
type FrictionCategory string

const (
	FrictionDiscoverability        FrictionCategory = "discoverability"
	FrictionConflictingInstruction FrictionCategory = "conflicting_instruction"
	FrictionToolResultAmbiguity    FrictionCategory = "tool_result_ambiguity"
	FrictionCompactionLoss         FrictionCategory = "compaction_loss"
	FrictionReadCache              FrictionCategory = "read_cache"
	FrictionStopCriteria           FrictionCategory = "stop_criteria"
	FrictionCapabilityKnowledge    FrictionCategory = "capability_knowledge"
	FrictionEnvironment            FrictionCategory = "environment"
	FrictionOther                  FrictionCategory = "other"
)

// AllFrictionCategories lists the categories in report order.
var AllFrictionCategories = []FrictionCategory{
	FrictionDiscoverability, FrictionConflictingInstruction, FrictionToolResultAmbiguity,
	FrictionCompactionLoss, FrictionReadCache, FrictionStopCriteria,
	FrictionCapabilityKnowledge, FrictionEnvironment, FrictionOther,
}

// ValidFriction reports whether c is a known category.
func ValidFriction(c FrictionCategory) bool {
	for _, k := range AllFrictionCategories {
		if k == c {
			return true
		}
	}
	return false
}

// Cause is the findings judge's read of who is to blame.
type Cause string

const (
	CauseModel   Cause = "model"
	CauseService Cause = "service"
	CauseMixed   Cause = "mixed"
)

// ModelSpec is one model under test.
type ModelSpec struct {
	Name     string `yaml:"name" json:"name"`
	Provider string `yaml:"provider" json:"provider"`
	Model    string `yaml:"model" json:"model"`
}

// Check is one deterministic check.
type Check struct {
	Type  CheckType `yaml:"type" json:"type"`
	Value string    `yaml:"value,omitempty" json:"value,omitempty"`
}

// AvoidRule is an anti-pattern: a call of Tool whose compact JSON args match
// ArgsMatch (a Go regexp; empty matches any args).
type AvoidRule struct {
	Tool      string `yaml:"tool" json:"tool"`
	ArgsMatch string `yaml:"args_match,omitempty" json:"argsMatch,omitempty"`
	Label     string `yaml:"label" json:"label"`
}

// Expect is a scenario's intended path.
type Expect struct {
	// UsesAny: tool names, `marker:astonish-app` (agent text with an
	// astonish-app fence) or `file:<suffix>` (write_file/edit_file path).
	UsesAny []string    `yaml:"uses_any,omitempty" json:"usesAny,omitempty"`
	Avoid   []AvoidRule `yaml:"avoid,omitempty" json:"avoid,omitempty"`
	Skills  []string    `yaml:"skills,omitempty" json:"skills,omitempty"`
}

// Scenario is one task given to every model.
type Scenario struct {
	ID             string   `yaml:"id" json:"id"`
	Surface        Surface  `yaml:"surface" json:"surface"`
	Title          string   `yaml:"title" json:"title"`
	Message        string   `yaml:"message" json:"message"`
	BotName        string   `yaml:"bot_name,omitempty" json:"botName,omitempty"`
	TimeoutMinutes int      `yaml:"timeout_minutes,omitempty" json:"timeoutMinutes,omitempty"`
	Fixture        string   `yaml:"fixture,omitempty" json:"fixture,omitempty"`
	HiddenTests    string   `yaml:"hidden_tests,omitempty" json:"hiddenTests,omitempty"`
	Checks         []Check  `yaml:"checks,omitempty" json:"checks,omitempty"`
	Rubric         string   `yaml:"rubric,omitempty" json:"rubric,omitempty"`
	PassScore      float64  `yaml:"pass_score,omitempty" json:"passScore,omitempty"`
	Expect         Expect   `yaml:"expect,omitempty" json:"expect,omitempty"`
	Hints          []string `yaml:"hints,omitempty" json:"hints,omitempty"`
	UserReplies    []string `yaml:"user_replies,omitempty" json:"userReplies,omitempty"`
	PackID         string   `yaml:"pack_id,omitempty" json:"packId,omitempty"`
}

// CompactionSample is one context compaction (estimated tokens).
type CompactionSample struct {
	Before int `json:"before"`
	After  int `json:"after"`
}

// Metrics describes how a model behaved in one run. A value of -1 means the
// daemon does not expose that number for the surface (n/a).
type Metrics struct {
	WallSeconds      float64            `json:"wallSeconds"`
	ModelCalls       int                `json:"modelCalls"`
	InputTokens      int                `json:"inputTokens"`
	OutputTokens     int                `json:"outputTokens"`
	Compactions      int                `json:"compactions"`
	ToolCalls        int                `json:"toolCalls"`
	InvalidToolCalls int                `json:"invalidToolCalls"`
	DiscoveryCalls   int                `json:"discoveryCalls"`
	CacheUnchanged   int                `json:"cacheUnchanged"`
	MaxReadsSamePath int                `json:"maxReadsSamePath"`
	ScratchFiles     int                `json:"scratchFiles"`
	ToolCounts       map[string]int     `json:"toolCounts,omitempty"`
	ReadsByPath      map[string]int     `json:"readsByPath,omitempty"`
	CompactionTokens []CompactionSample `json:"compactionTokens,omitempty"`
}

// Step is one tool call (or a marker pseudo-step) in a behavior trace.
type Step struct {
	At      time.Time `json:"at"`
	Session string    `json:"session"`
	Tool    string    `json:"tool"`
	Args    string    `json:"args,omitempty"`
	OK      bool      `json:"ok"`
	Error   string    `json:"error,omitempty"`
	Result  string    `json:"result,omitempty"`
	// CallID is the tool_call_id; the same call mirrored in several
	// session traces (main + role) is counted once.
	CallID string `json:"callId,omitempty"`

	// rawArgs are the effective args (not serialized), used by probes.
	rawArgs map[string]any
	// fullArgs is the unclipped compact JSON of rawArgs, for avoid rules.
	fullArgs string
	// unchanged is set when read_file answered from its cache.
	unchanged bool
	// invalid is set when the result says the call itself was bad.
	invalid bool
}

// AntiHit is one anti-pattern occurrence.
type AntiHit struct {
	Label string `json:"label"`
	Step  int    `json:"step"`
	Tool  string `json:"tool"`
	Args  string `json:"args,omitempty"`
}

// VariantHint marks hint-rerun records (excluded from outcome aggregates).
const VariantHint = "hint"

// Recovery classes after a failed step.
const (
	RecoveryFixed    = "fixed"
	RecoverySwitched = "switched"
	RecoveryGaveUp   = "gave_up"
)

// Behavior is how the model worked, computed deterministically from traces.
type Behavior struct {
	Steps                   []Step         `json:"steps"`
	Truncated               int            `json:"truncated,omitempty"`
	TotalSteps              int            `json:"totalSteps"`
	StepsToIntended         int            `json:"stepsToIntended"`
	IntendedUsed            []string       `json:"intendedUsed,omitempty"`
	AntiPatterns            []AntiHit      `json:"antiPatterns,omitempty"`
	Errors                  int            `json:"errors"`
	InvalidCalls            int            `json:"invalidCalls"`
	Recoveries              map[string]int `json:"recoveries,omitempty"`
	CacheUnchanged          int            `json:"cacheUnchanged"`
	CacheMisreads           int            `json:"cacheMisreads"`
	MaxReadsSamePath        int            `json:"maxReadsSamePath"`
	ScratchFiles            int            `json:"scratchFiles"`
	DiscoveryBeforeIntended int            `json:"discoveryBeforeIntended"`
	SkillsUsed              []string       `json:"skillsUsed,omitempty"`
	Compactions             map[string]int `json:"compactions,omitempty"`
	Sessions                []string       `json:"sessions,omitempty"`
}

// Friction is one place the model struggled.
type Friction struct {
	Category    FrictionCategory `json:"category"`
	Description string           `json:"description"`
	Step        int              `json:"step"`
}

// Analysis is the findings judge's read of a run.
type Analysis struct {
	PathQuality  float64    `json:"path_quality"`
	UsedIntended bool       `json:"used_intended"`
	Friction     []Friction `json:"friction,omitempty"`
	Workarounds  []string   `json:"workarounds,omitempty"`
	LikelyCause  Cause      `json:"likely_cause,omitempty"`
	ServiceFlaw  string     `json:"service_flaw,omitempty"`
	Notes        string     `json:"notes,omitempty"`
	// JudgeError is set when the findings judge produced no judgement; the
	// other fields are then empty and carry no evidence.
	JudgeError string `json:"judge_error,omitempty"`
}

// Analyzer produces the findings Analysis of a finished run.
type Analyzer interface {
	Analyze(ctx context.Context, sc Scenario, m ModelSpec, rec RunRecord) (Analysis, error)
}

// HandoffTiming is one factory handoff's duration.
type HandoffTiming struct {
	ID      string     `json:"id"`
	Role    string     `json:"role"`
	Status  string     `json:"status"`
	Start   *time.Time `json:"start,omitempty"`
	End     *time.Time `json:"end,omitempty"`
	Seconds float64    `json:"seconds"`
}

// RunRecord is the result of one model × scenario × repetition.
type RunRecord struct {
	RunID        string          `json:"runId"`
	Variant      string          `json:"variant"`
	DaemonSHA    string          `json:"daemonSha"`
	Scenario     string          `json:"scenario"`
	Model        string          `json:"model"`
	Rep          int             `json:"rep"`
	SessionID    string          `json:"sessionId,omitempty"`
	BotID        string          `json:"botId,omitempty"`
	Outcome      Outcome         `json:"outcome"`
	Reason       string          `json:"reason,omitempty"`
	JudgeScore   *float64        `json:"judgeScore,omitempty"`
	JudgeVerdict string          `json:"judgeVerdict,omitempty"`
	JudgeNotes   string          `json:"judgeNotes,omitempty"`
	HiddenPassed int             `json:"hiddenPassed,omitempty"`
	HiddenTotal  int             `json:"hiddenTotal,omitempty"`
	FinalText    string          `json:"finalText,omitempty"`
	Metrics      Metrics         `json:"metrics"`
	Behavior     *Behavior       `json:"behavior,omitempty"`
	Analysis     *Analysis       `json:"analysis,omitempty"`
	Handoffs     []HandoffTiming `json:"handoffs,omitempty"`
	StartedAt    time.Time       `json:"startedAt"`
	EndedAt      time.Time       `json:"endedAt"`
}

// RunFile is results.json.
type RunFile struct {
	RunID     string      `json:"runId"`
	Variant   string      `json:"variant"`
	DaemonSHA string      `json:"daemonSha"`
	Branch    string      `json:"branch,omitempty"`
	Reps      int         `json:"reps"`
	Models    []ModelSpec `json:"models"`
	Scenarios []string    `json:"scenarios"`
	// StrongModel is the model whose friction marks a service flaw.
	StrongModel string    `json:"strongModel,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	// Health says whether the run can be compared and acted on.
	Health  *RunHealth  `json:"health,omitempty"`
	Records []RunRecord `json:"records"`
}
