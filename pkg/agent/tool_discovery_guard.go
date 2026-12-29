package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/SAP/astonish/pkg/common"
	"google.golang.org/genai"
)

const (
	// Discovery is useful only as a short bridge to a concrete capability. A
	// larger budget can resend an increasingly expensive transcript without
	// making progress, as every discovery result is added to model context.
	maxDiscoveryCallsPerTurn   = 12
	maxIdenticalDiscoveryCalls = 3 // first attempt, feedback, then terminal escalation
)

var errToolDiscoveryLoop = errors.New("tool discovery loop detected")

var discoveryToolNames = map[string]struct{}{
	"search_tools":   {},
	"describe_tools": {},
	"skill_lookup":   {},
}

// discoveryBudgetExempt are discovery tools whose distinct calls are real
// work, not a search for a capability: reading a skill and each of its files
// (skill_lookup(name, file)) loads the process an agent must follow, and a
// multi-file skill legitimately takes many reads. They never count toward
// the per-turn budget; repeating an identical call is still stopped.
var discoveryBudgetExempt = map[string]bool{"skill_lookup": true}

type toolDiscoveryGuard struct {
	mu                 sync.Mutex
	historyInitialized bool
	historyBaseline    map[string]int
	attempts           map[string]int
	successful         map[string]bool
	totalAttempts      int
	terminal           error
}

func newToolDiscoveryGuard() *toolDiscoveryGuard {
	return &toolDiscoveryGuard{
		historyBaseline: make(map[string]int),
		attempts:        make(map[string]int),
		successful:      make(map[string]bool),
	}
}

// beforeCall reserves discovery attempts before execution, including parallel
// calls in one model response. It stores fingerprints only, never tool output or
// credentials. Successful skills are not replayed: the model uses prior context.
func (g *toolDiscoveryGuard) beforeCall(name string, args map[string]any) map[string]any {
	original := name
	name, args = effectiveDiscoveryCall(name, args)
	if _, ok := discoveryToolNames[name]; !ok {
		return nil
	}
	fingerprint := discoveryCallFingerprint(name, args)
	transport := name
	if original == executeToolName {
		transport = executeToolName + ":" + name
	}
	attempt := discoveryCallFingerprint(transport, args)
	g.mu.Lock()
	defer g.mu.Unlock()
	if !discoveryBudgetExempt[name] {
		g.totalAttempts++
	}
	g.attempts[attempt]++
	if g.totalAttempts >= maxDiscoveryCallsPerTurn || g.attempts[attempt] >= maxIdenticalDiscoveryCalls {
		g.terminal = fmt.Errorf("%w: discovery feedback was disregarded or the per-turn discovery budget was exhausted", errToolDiscoveryLoop)
	}
	if g.terminal == nil && g.attempts[attempt] == 1 && !g.successful[fingerprint] {
		return nil
	}
	return map[string]any{
		"status":         "blocked_duplicate_discovery",
		"error":          "Discovery already attempted in this turn; do not repeat it. Use the previous result and proceed with a concrete authorized tool or answer. If the previous attempt failed, use a different supported invocation. Further repetition ends this turn.",
		"already_loaded": g.successful[fingerprint],
		"recoverable":    g.terminal == nil,
	}
}

func (g *toolDiscoveryGuard) recordResult(name string, args, output map[string]any, err error) {
	name, args = effectiveDiscoveryCall(name, args)
	if _, ok := discoveryToolNames[name]; !ok || !common.ToolResultSucceeded(output, err) {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.successful[discoveryCallFingerprint(name, args)] = true
}

func (g *toolDiscoveryGuard) validateHistory(contents []*genai.Content) error {
	counts, budgetExemptFingerprints := discoveryHistoryCounts(contents)
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.terminal != nil {
		return g.terminal
	}
	if !g.historyInitialized {
		for fingerprint, count := range counts {
			g.historyBaseline[fingerprint] = count
		}
		g.historyInitialized = true
		return nil
	}

	total := 0
	for fingerprint, count := range counts {
		turnCount := count - g.historyBaseline[fingerprint]
		if turnCount <= 0 {
			continue
		}
		if !budgetExemptFingerprints[fingerprint] {
			total += turnCount
		}
		if turnCount >= maxIdenticalDiscoveryCalls {
			return fmt.Errorf("%w: an identical discovery call occurred %d times in this turn; stop retrying discovery and answer with the capabilities already found", errToolDiscoveryLoop, turnCount)
		}
	}
	if total >= maxDiscoveryCallsPerTurn {
		return fmt.Errorf("%w: reached %d discovery calls in one turn; stop discovering tools and answer with the capabilities already found", errToolDiscoveryLoop, total)
	}
	return nil
}

// discoveryHistoryCounts counts discovery calls by fingerprint, and reports
// which fingerprints are budget-exempt (discoveryBudgetExempt).
func discoveryHistoryCounts(contents []*genai.Content) (map[string]int, map[string]bool) {
	counts := make(map[string]int)
	exempt := make(map[string]bool)
	for _, content := range contents {
		if content == nil {
			continue
		}
		for _, part := range content.Parts {
			if part == nil || part.FunctionCall == nil {
				continue
			}
			originalName := part.FunctionCall.Name
			name, args := effectiveDiscoveryCall(originalName, part.FunctionCall.Args)
			if _, discovery := discoveryToolNames[name]; !discovery {
				continue
			}
			// A failed direct invocation followed by the documented deferred
			// execute_tool bridge is one recovery attempt, not two identical
			// discovery calls. Keep the transport in history fingerprints while
			// still counting both calls toward the overall discovery budget.
			underlying := name
			if originalName == executeToolName {
				name = executeToolName + ":" + name
			}
			fp := discoveryCallFingerprint(name, args)
			counts[fp]++
			if discoveryBudgetExempt[underlying] {
				exempt[fp] = true
			}
		}
	}
	return counts, exempt
}

func effectiveDiscoveryCall(name string, args map[string]any) (string, map[string]any) {
	if name != executeToolName {
		return name, args
	}
	underlying, underlyingArgs, err := common.NormalizeExecuteToolArgs(args)
	if err != nil {
		return name, args
	}
	return underlying, underlyingArgs
}

func discoveryCallFingerprint(name string, args map[string]any) string {
	encoded, err := json.Marshal(args)
	if err != nil {
		encoded = []byte(fmt.Sprintf("%#v", args))
	}
	sum := sha256.Sum256(append([]byte(name+"\x00"), encoded...))
	return hex.EncodeToString(sum[:])
}
