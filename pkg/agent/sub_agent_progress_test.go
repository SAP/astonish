package agent

import (
	"context"
	"fmt"
	"iter"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"google.golang.org/genai"
)

// TestSubAgentLongRunningToolIsNotIdle reproduces delegated test runs being
// killed: a tool call that runs far longer than the inactivity window (a
// `go test` that takes minutes) must not trip the watchdog.
func TestSubAgentLongRunningToolIsNotIdle(t *testing.T) {
	mgr := newLivenessTestManager(SubAgentConfig{
		InactivityTimeout: 40 * time.Millisecond,
		HeartbeatInterval: 5 * time.Millisecond,
	})
	slow, err := functiontool.New(functiontool.Config{Name: "run_tests", Description: "long test run"}, func(tc tool.Context, _ map[string]any) (map[string]any, error) {
		select {
		case <-time.After(300 * time.Millisecond): // ~7x the inactivity window
			return map[string]any{"passed": true}, nil
		case <-tc.Done():
			return nil, tc.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	mgr.ToolGroups = map[string]*ToolGroup{"core": {Name: "core", Tools: []tool.Tool{slow}}}
	var calls atomic.Int32
	mgr.LLM = livenessTestLLM{generate: func(ctx context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
		return func(yield func(*model.LLMResponse, error) bool) {
			if calls.Add(1) == 1 {
				yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "t1", Name: "run_tests", Args: map[string]any{}}}}}}, nil)
				return
			}
			yield(&model.LLMResponse{Content: &genai.Content{Parts: []*genai.Part{{Text: "tests passed"}}}, TurnComplete: true}, nil)
		}
	}}
	results := mgr.RunTasks(context.Background(), []SubAgentTask{{Name: "tests", Description: "run the tests", ToolFilter: []string{"run_tests"}}})
	if len(results) != 1 || results[0].Status != "success" || results[0].Attempts != 1 {
		t.Fatalf("result = %#v, want success on the first attempt", results)
	}
	if !strings.Contains(results[0].Result, "tests passed") {
		t.Fatalf("result = %q", results[0].Result)
	}
}

// TestSubAgentProgressCheckStopsLoop: a child that keeps repeating the same
// tool call is stopped by the periodic progress check (no absolute timeout
// exists any more), with the loop as the reason.
func TestSubAgentProgressCheckStopsLoop(t *testing.T) {
	mgr := newLivenessTestManager(SubAgentConfig{
		InactivityTimeout:     time.Second,
		HeartbeatInterval:     5 * time.Millisecond,
		ProgressCheckInterval: 150 * time.Millisecond,
		LoopRepeatThreshold:   5,
	})
	ping, err := functiontool.New(functiontool.Config{Name: "check_status", Description: "status"}, func(tool.Context, map[string]any) (map[string]any, error) {
		return map[string]any{"status": "pending"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	mgr.ToolGroups = map[string]*ToolGroup{"core": {Name: "core", Tools: []tool.Tool{ping}}}
	var calls atomic.Int32
	mgr.LLM = livenessTestLLM{generate: func(ctx context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
		return func(yield func(*model.LLMResponse, error) bool) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Millisecond):
			}
			id := calls.Add(1)
			yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: fmt.Sprint(id), Name: "check_status", Args: map[string]any{"job": "42"}}}}}}, nil)
		}
	}}
	started := time.Now()
	result := mgr.RunTask(context.Background(), SubAgentTask{Name: "poller", Description: "poll", ToolFilter: []string{"check_status"}})
	if time.Since(started) > 3*time.Second {
		t.Fatalf("loop not stopped promptly (%v)", time.Since(started))
	}
	if result.Status != "timeout" || !strings.Contains(result.InactivityReason, "stuck in a loop") || !strings.Contains(result.InactivityReason, "check_status") {
		t.Fatalf("result = %#v, want a loop stop", result)
	}
}

// TestSubAgentHasNoAbsoluteDeadline: a task that keeps making varied progress
// runs past what used to be the absolute timeout.
func TestSubAgentHasNoAbsoluteDeadline(t *testing.T) {
	mgr := newLivenessTestManager(SubAgentConfig{
		InactivityTimeout:     100 * time.Millisecond,
		HeartbeatInterval:     5 * time.Millisecond,
		ProgressCheckInterval: 60 * time.Millisecond,
		LoopRepeatThreshold:   5,
	})
	step, err := functiontool.New(functiontool.Config{Name: "work_step", Description: "step"}, func(_ tool.Context, args map[string]any) (map[string]any, error) {
		return map[string]any{"done": args["n"]}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	mgr.ToolGroups = map[string]*ToolGroup{"core": {Name: "core", Tools: []tool.Tool{step}}}
	var calls atomic.Int32
	mgr.LLM = livenessTestLLM{generate: func(ctx context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
		return func(yield func(*model.LLMResponse, error) bool) {
			time.Sleep(10 * time.Millisecond)
			n := calls.Add(1)
			if n > 40 { // ~400ms of varied work, several progress checks
				yield(&model.LLMResponse{Content: &genai.Content{Parts: []*genai.Part{{Text: "finished"}}}, TurnComplete: true}, nil)
				return
			}
			yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: fmt.Sprint(n), Name: "work_step", Args: map[string]any{"n": n}}}}}}, nil)
		}
	}}
	result := mgr.RunTask(context.Background(), SubAgentTask{Name: "long", Description: "long work", ToolFilter: []string{"work_step"}})
	if result.Status != "success" || !strings.Contains(result.Result, "finished") {
		t.Fatalf("result = %#v, want success", result)
	}
}

func TestChildProgressMonitorLoopRule(t *testing.T) {
	p := newChildProgressMonitor(5)
	for i := 0; i < 6; i++ {
		p.start(fmt.Sprint(i), "read_file", map[string]any{"path": "a.go"})
		p.finish(fmt.Sprint(i))
	}
	if v := p.check(); v.loop == "" || v.calls != 6 || v.distinct != 1 {
		t.Fatalf("identical calls not a loop: %+v", v)
	}
	// Window reset; varied calls are not a loop.
	for i := 0; i < 20; i++ {
		p.start(fmt.Sprint(i), "read_file", map[string]any{"path": fmt.Sprintf("f%d.go", i)})
		p.finish(fmt.Sprint(i))
	}
	if v := p.check(); v.loop != "" {
		t.Fatalf("varied calls flagged as loop: %+v", v)
	}
	// A long-running call is reported and counts as running.
	p.start("long", "shell_command", map[string]any{"command": "go test ./..."})
	if p.runningTools() != 1 || !strings.HasPrefix(p.runningTool(), "shell_command") {
		t.Fatalf("running = %d %q", p.runningTools(), p.runningTool())
	}
}

// TestSubAgentHungToolStopped: a running tool counts as activity, but only up
// to the per-tool time limit; a hung tool stops the task with that reason.
func TestSubAgentHungToolStopped(t *testing.T) {
	mgr := newLivenessTestManager(SubAgentConfig{
		InactivityTimeout: 40 * time.Millisecond,
		HeartbeatInterval: 5 * time.Millisecond,
		ToolTimeout:       120 * time.Millisecond,
	})
	hang, err := functiontool.New(functiontool.Config{Name: "hang", Description: "never returns"}, func(tc tool.Context, _ map[string]any) (map[string]any, error) {
		<-tc.Done()
		return nil, tc.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	mgr.ToolGroups = map[string]*ToolGroup{"core": {Name: "core", Tools: []tool.Tool{hang}}}
	var hangCalls atomic.Int32
	mgr.LLM = livenessTestLLM{generate: func(ctx context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
		return func(yield func(*model.LLMResponse, error) bool) {
			if ctx.Err() != nil {
				yield(nil, ctx.Err())
				return
			}
			if hangCalls.Add(1) > 1 {
				yield(&model.LLMResponse{Content: &genai.Content{Parts: []*genai.Part{{Text: "gave up"}}}, TurnComplete: true}, nil)
				return
			}
			yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "h1", Name: "hang", Args: map[string]any{}}}}}}, nil)
		}
	}}
	started := time.Now()
	result := mgr.RunTask(context.Background(), SubAgentTask{Name: "hung", Description: "hang", ToolFilter: []string{"hang"}})
	if time.Since(started) > 3*time.Second {
		t.Fatalf("hung tool not stopped promptly (%v)", time.Since(started))
	}
	if result.Status != "timeout" || !strings.Contains(result.InactivityReason, "tool time limit") || !strings.Contains(result.InactivityReason, "hang") {
		t.Fatalf("result = %#v, want a tool time limit stop", result)
	}
}

// TestSubAgentMaxTaskDurationCap: a child that keeps varying its calls (no
// loop, never idle) is still stopped by the absolute cap and not retried.
func TestSubAgentMaxTaskDurationCap(t *testing.T) {
	mgr := newLivenessTestManager(SubAgentConfig{
		InactivityTimeout:     time.Second,
		HeartbeatInterval:     5 * time.Millisecond,
		ProgressCheckInterval: time.Hour,
		MaxTaskDuration:       200 * time.Millisecond,
	})
	step, err := functiontool.New(functiontool.Config{Name: "work_step", Description: "step"}, func(_ tool.Context, args map[string]any) (map[string]any, error) {
		return map[string]any{"done": args["n"]}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	mgr.ToolGroups = map[string]*ToolGroup{"core": {Name: "core", Tools: []tool.Tool{step}}}
	var calls atomic.Int32
	mgr.LLM = livenessTestLLM{generate: func(ctx context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
		return func(yield func(*model.LLMResponse, error) bool) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Millisecond):
			}
			n := calls.Add(1)
			yield(&model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: fmt.Sprint(n), Name: "work_step", Args: map[string]any{"n": n}}}}}}, nil)
		}
	}}
	started := time.Now()
	results := mgr.RunTasks(context.Background(), []SubAgentTask{{Name: "endless", Description: "never finishes", ToolFilter: []string{"work_step"}}})
	if time.Since(started) > 5*time.Second {
		t.Fatalf("cap not applied (%v)", time.Since(started))
	}
	if len(results) != 1 || results[0].Status != "timeout" || !strings.Contains(results[0].Error, "maximum task duration") || results[0].Attempts != 1 {
		t.Fatalf("result = %#v, want one attempt stopped by the cap", results)
	}
}

func TestChildProgressMonitorAnonIDsUnique(t *testing.T) {
	p := newChildProgressMonitor(5)
	p.start("", "a", nil)
	p.start("", "b", nil)
	p.finish("anon-1")
	p.start("", "c", nil)
	if n := p.runningTools(); n != 2 {
		t.Fatalf("running = %d, want 2 (anonymous IDs collided)", n)
	}
}

func TestSubAgentToolTimeoutClampedToTaskCap(t *testing.T) {
	m := NewSubAgentManager(SubAgentConfig{MaxTaskDuration: 10 * time.Minute, ToolTimeout: time.Hour})
	if m.Config.ToolTimeout != 10*time.Minute {
		t.Fatalf("tool timeout = %v, want clamped to the task cap", m.Config.ToolTimeout)
	}
}
