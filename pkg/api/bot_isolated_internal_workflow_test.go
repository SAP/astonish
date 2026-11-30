package api

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

const isolatedBotWorkflowEnv = "ASTONISH_TEST_ISOLATED_API_BOT_WORKFLOW"

// runIsolatedBotWorkflow must be called before any fixtures or process-global
// mutations. Only the exact selected child executes the unchanged matrix;
// parents can therefore run concurrently without sharing its global state.
func runIsolatedBotWorkflow(t *testing.T) bool {
	t.Helper()
	if os.Getenv(isolatedBotWorkflowEnv) == t.Name() {
		return false
	}
	t.Parallel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	cancel := func() {}
	timeout := time.Duration(0)
	if deadline, ok := t.Deadline(); ok {
		ctx, cancel = context.WithDeadline(ctx, deadline)
		timeout = time.Until(deadline)
		if timeout <= 0 {
			cancel()
			t.Fatal("isolated workflow has no remaining parent deadline")
		}
	}
	defer cancel()
	args := []string{"-test.run=^" + regexp.QuoteMeta(t.Name()) + "$", "-test.v", "-test.timeout=" + timeout.String()}
	if coverage := flag.Lookup("test.gocoverdir"); coverage != nil && coverage.Value.String() != "" {
		args = append(args, "-test.gocoverdir="+coverage.Value.String())
	}
	// Preserve short-mode intent, while executing the selected matrix just once
	// per parent invocation (including go test -count=N).
	if short := flag.Lookup("test.short"); short != nil {
		args = append(args, "-test.short="+short.Value.String())
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Env = append(os.Environ(), isolatedBotWorkflowEnv+"="+t.Name())
	started := time.Now()
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated workflow failed after %s: %v\n%s", time.Since(started), err, output)
	}
	evidence, err := isolatedBotWorkflowEvidence(t.Name(), string(output))
	if err != nil {
		t.Fatalf("isolated workflow returned invalid evidence: %v\n%s", err, output)
	}
	// Child verbose output is not parsed as test events by go test -json.
	// These parent subtests assert the corresponding *observed* successful child
	// result, only after the entire child exited successfully. They never replace
	// or bypass the actual behavior assertions, which all ran in the child.
	// Retain successful child diagnostics too. These remain parent log output,
	// not child-attributed test2json events or marker evidence.
	t.Logf("isolated workflow child output:\n%s", output)
	replayIsolatedBotWorkflowEvidence(t, evidence)
	t.Logf("isolated workflow completed in %s (%d verified child subtests)", time.Since(started).Round(time.Millisecond), evidence.count())
	return true
}

type isolatedWorkflowEvidence struct {
	name     string
	passed   bool
	children []*isolatedWorkflowEvidence
}

var isolatedWorkflowRun = regexp.MustCompile(`^=== RUN   (\S+)$`)
var isolatedWorkflowResult = regexp.MustCompile(`^[ \t]*--- (PASS|FAIL|SKIP): (\S+) \([^\n]*\)$`)

func isolatedBotWorkflowEvidence(target, output string) (*isolatedWorkflowEvidence, error) {
	root := &isolatedWorkflowEvidence{name: target}
	runs := make(map[string]*isolatedWorkflowEvidence)
	for _, line := range strings.Split(output, "\n") {
		if match := isolatedWorkflowRun.FindStringSubmatch(line); match != nil {
			path := match[1]
			if path != target && !strings.HasPrefix(path, target+"/") {
				continue
			}
			if _, exists := runs[path]; exists {
				return nil, fmt.Errorf("duplicate child RUN for %s", path)
			}
			node := root
			if path != target {
				node = &isolatedWorkflowEvidence{name: strings.TrimPrefix(path, target+"/")}
			}
			runs[path] = node
			continue
		}
		match := isolatedWorkflowResult.FindStringSubmatch(line)
		if match == nil || (match[2] != target && !strings.HasPrefix(match[2], target+"/")) {
			continue
		}
		if match[1] != "PASS" {
			return nil, fmt.Errorf("child result %s for %s", match[1], match[2])
		}
		node, exists := runs[match[2]]
		if !exists {
			return nil, fmt.Errorf("child PASS without RUN for %s", match[2])
		}
		if node.passed {
			return nil, fmt.Errorf("duplicate child PASS for %s", match[2])
		}
		if node != root {
			// A slash may be part of a single t.Run name, not a separately
			// executed intermediate subtest. Replay exactly the observed paths;
			// never invent intermediate PASS results.
			root.children = append(root.children, node)
		}
		node.passed = true
	}
	for path, node := range runs {
		if !node.passed {
			return nil, fmt.Errorf("missing child PASS for %s", path)
		}
	}
	if err := root.validate(); err != nil {
		return nil, err
	}
	return root, nil
}

func (e *isolatedWorkflowEvidence) validate() error {
	if !e.passed {
		return fmt.Errorf("missing child PASS for %s", e.name)
	}
	for _, child := range e.children {
		if err := child.validate(); err != nil {
			return err
		}
	}
	return nil
}

func (e *isolatedWorkflowEvidence) count() int {
	n := 0
	for _, child := range e.children {
		n += 1 + child.count()
	}
	return n
}

func replayIsolatedBotWorkflowEvidence(t *testing.T, evidence *isolatedWorkflowEvidence) {
	t.Helper()
	if !evidence.passed {
		t.Fatalf("child did not pass %s", evidence.name)
	}
	for _, child := range evidence.children {
		t.Run(child.name, func(t *testing.T) {
			replayIsolatedBotWorkflowEvidence(t, child)
		})
	}
}

func TestInternalIsolatedBotWorkflowEvidence(t *testing.T) {
	t.Parallel()
	const target = "TestMatrix"
	for _, tc := range []struct {
		name   string
		output string
		count  int
		valid  bool
	}{
		{"nested", "=== RUN   TestMatrix\n=== RUN   TestMatrix/personal\n=== RUN   TestMatrix/personal/allowed\n    --- PASS: TestMatrix/personal/allowed (0.01s)\n  --- PASS: TestMatrix/personal (0.02s)\n--- PASS: TestMatrix (0.02s)\nPASS\n", 2, true},
		{"root-only", "=== RUN   TestMatrix\n--- PASS: TestMatrix (0.01s)\n", 0, true},
		{"missing-root", "=== RUN   TestMatrix/allowed\n--- PASS: TestMatrix/allowed (0.01s)\n", 0, false},
		{"slash-named-row", "=== RUN   TestMatrix\n=== RUN   TestMatrix/personal/allowed\n--- PASS: TestMatrix/personal/allowed (0.01s)\n--- PASS: TestMatrix (0.01s)\n", 1, true},
		{"failure", "=== RUN   TestMatrix\n=== RUN   TestMatrix/allowed\n--- FAIL: TestMatrix/allowed (0.01s)\n--- PASS: TestMatrix (0.01s)\n", 0, false},
		{"skipped-row", "=== RUN   TestMatrix\n=== RUN   TestMatrix/allowed\n--- SKIP: TestMatrix/allowed (0.01s)\n--- PASS: TestMatrix (0.01s)\n", 0, false},
		{"wrong-target", "=== RUN   TestMatrixOther\n--- PASS: TestMatrixOther (0.01s)\n", 0, false},
		{"no-run", "--- PASS: TestMatrix (0.01s)\n", 0, false},
		{"row-without-run", "=== RUN   TestMatrix\n--- PASS: TestMatrix/allowed (0.01s)\n--- PASS: TestMatrix (0.01s)\n", 0, false},
		{"run-without-pass", "=== RUN   TestMatrix\n=== RUN   TestMatrix/allowed\n--- PASS: TestMatrix (0.01s)\n", 0, false},
		{"duplicate-root-pass", "=== RUN   TestMatrix\n--- PASS: TestMatrix (0.01s)\n--- PASS: TestMatrix (0.01s)\n", 0, false},
		{"duplicate-row-pass", "=== RUN   TestMatrix\n=== RUN   TestMatrix/allowed\n--- PASS: TestMatrix/allowed (0.01s)\n--- PASS: TestMatrix/allowed (0.01s)\n--- PASS: TestMatrix (0.01s)\n", 0, false},
		{"duplicate-root-run", "=== RUN   TestMatrix\n=== RUN   TestMatrix\n--- PASS: TestMatrix (0.01s)\n", 0, false},
		{"duplicate-row-run", "=== RUN   TestMatrix\n=== RUN   TestMatrix/allowed\n=== RUN   TestMatrix/allowed\n--- PASS: TestMatrix/allowed (0.01s)\n--- PASS: TestMatrix (0.01s)\n", 0, false},
		{"indented-run-is-not-event", "    === RUN   TestMatrix\n--- PASS: TestMatrix (0.01s)\n", 0, false},
		{"run-trailing-text-is-not-event", "=== RUN   TestMatrix extra\n--- PASS: TestMatrix (0.01s)\n", 0, false},
		{"root-failure", "=== RUN   TestMatrix\n--- FAIL: TestMatrix (0.01s)\n", 0, false},
		{"root-skip", "=== RUN   TestMatrix\n--- SKIP: TestMatrix (0.01s)\n", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evidence, err := isolatedBotWorkflowEvidence(target, tc.output)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, error=%v", tc.valid, err)
			}
			if err == nil && evidence.count() != tc.count {
				t.Fatalf("child subtest count=%d, want %d", evidence.count(), tc.count)
			}
		})
	}
}
