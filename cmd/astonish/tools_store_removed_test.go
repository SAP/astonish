package astonish

import (
	"strings"
	"testing"
)

// TestToolsStoreSubcommandRemoved verifies that the MCP Store CLI
// (`astonish tools store`) has been removed and is reported as unknown.
func TestToolsStoreSubcommandRemoved(t *testing.T) {
	for _, args := range [][]string{{"store"}, {"store", "list"}, {"store", "install"}} {
		err := handleToolsCommand(args)
		if err == nil {
			t.Fatalf("handleToolsCommand(%v) returned nil, want unknown subcommand error", args)
		}
		if !strings.Contains(err.Error(), `unknown tools subcommand "store"`) {
			t.Fatalf("handleToolsCommand(%v) error = %q, want unknown tools subcommand", args, err)
		}
	}
}
