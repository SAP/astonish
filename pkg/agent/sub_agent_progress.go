package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"
)

// childProgressMonitor tracks a delegated child's tool activity for the
// sub-agent watchdog. Running tool calls count as activity (a long test run
// is not idleness), and the periodic progress check looks at the tool calls
// started since the previous check: one identical call repeated
// loopThreshold times or more, with nothing else, is a loop.
type childProgressMonitor struct {
	mu            sync.Mutex
	loopThreshold int
	running       map[string]runningChildTool // call ID -> tool
	window        map[string]int              // call signature -> count since last check
	windowNames   map[string]string           // call signature -> tool name
	windowCalls   int
	anonSeq       int
	reason        string
}

type runningChildTool struct {
	name    string
	started time.Time
}

// childProgressVerdict is the outcome of one periodic progress check.
type childProgressVerdict struct {
	running  int    // tool calls in flight
	calls    int    // tool calls started since the previous check
	distinct int    // distinct call signatures since the previous check
	loop     string // non-empty when the window looks like a loop
}

func newChildProgressMonitor(loopThreshold int) *childProgressMonitor {
	if loopThreshold <= 0 {
		loopThreshold = 15
	}
	return &childProgressMonitor{
		loopThreshold: loopThreshold,
		running:       map[string]runningChildTool{},
		window:        map[string]int{},
		windowNames:   map[string]string{},
	}
}

func childCallSignature(name string, args map[string]any) string {
	raw, err := json.Marshal(args) // map keys are sorted
	if err != nil {
		raw = []byte(fmt.Sprint(args))
	}
	sum := sha256.Sum256(append([]byte(name+"\x00"), raw...))
	return hex.EncodeToString(sum[:8])
}

// start records a tool call that began executing.
func (p *childProgressMonitor) start(callID, name string, args map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if callID == "" {
		p.anonSeq++
		callID = fmt.Sprintf("anon-%d", p.anonSeq)
	}
	p.running[callID] = runningChildTool{name: name, started: time.Now()}
	sig := childCallSignature(name, args)
	p.window[sig]++
	p.windowNames[sig] = name
	p.windowCalls++
}

// finish records that a tool call returned.
func (p *childProgressMonitor) finish(callID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.running, callID)
}

// runningTools returns the number of tool calls in flight.
func (p *childProgressMonitor) runningTools() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.running)
}

// oldestRunning returns the name and elapsed time of the longest-running
// tool call (zero when none is running).
func (p *childProgressMonitor) oldestRunning() (string, time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var oldest runningChildTool
	for _, t := range p.running {
		if oldest.name == "" || t.started.Before(oldest.started) {
			oldest = t
		}
	}
	if oldest.name == "" {
		return "", 0
	}
	return oldest.name, time.Since(oldest.started)
}

// runningTool describes the longest-running tool call ("go test 3m10s"
// style: name and elapsed), or "" when none is running.
func (p *childProgressMonitor) runningTool() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var oldest runningChildTool
	for _, t := range p.running {
		if oldest.name == "" || t.started.Before(oldest.started) {
			oldest = t
		}
	}
	if oldest.name == "" {
		return ""
	}
	return fmt.Sprintf("%s (running %s)", oldest.name, time.Since(oldest.started).Truncate(time.Second))
}

// check evaluates and resets the current window.
func (p *childProgressMonitor) check() childProgressVerdict {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := childProgressVerdict{running: len(p.running), calls: p.windowCalls, distinct: len(p.window)}
	if p.windowCalls >= p.loopThreshold {
		type sigCount struct {
			sig   string
			count int
		}
		counts := make([]sigCount, 0, len(p.window))
		for sig, n := range p.window {
			counts = append(counts, sigCount{sig, n})
		}
		sort.Slice(counts, func(i, j int) bool { return counts[i].count > counts[j].count })
		// A loop: the same call repeated at least loopThreshold times and
		// making up nearly all of the window (no meaningful variety).
		if top := counts[0]; top.count >= p.loopThreshold && top.count*10 >= p.windowCalls*8 {
			v.loop = fmt.Sprintf("stuck in a loop: %s was called %d times with identical arguments since the last progress check", p.windowNames[top.sig], top.count)
		}
	}
	p.window = map[string]int{}
	p.windowNames = map[string]string{}
	p.windowCalls = 0
	return v
}

func (p *childProgressMonitor) setStopReason(reason string) {
	p.mu.Lock()
	p.reason = reason
	p.mu.Unlock()
}

func (p *childProgressMonitor) stopReason() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reason
}
