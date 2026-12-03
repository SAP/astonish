package astonish

import (
	"fmt"
	"os"
	"testing"
)

// TestBotCLIProcess is the shared subprocess entry point used by both the
// fast CLI acceptance tests (CI) and the PTY acceptance tests (local, -tags=pty).
// It must NOT be behind the pty build tag: bots_cli_acceptance_test.go runs in
// CI and re-execs the test binary with -test.run=^TestBotCLIProcess$; if this
// entry point were pty-tagged it would be absent in the CI build and the child
// would print "no tests to run" instead of executing the real dispatcher.
func TestBotCLIProcess(t *testing.T) {
	if os.Getenv("ASTONISH_BOT_CLI_CHILD") != "1" {
		return
	}
	for i, a := range os.Args {
		if a == "--" {
			os.Args = append([]string{"astonish"}, os.Args[i+1:]...)
			break
		}
	}
	if err := Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}
