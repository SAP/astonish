package sandbox_test

import (
	"testing"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/tools"
)

// Review follow-up: with the sandbox enabled, every built-in tool that can run
// processes or touch the filesystem must be routed into the session container,
// never executed on the daemon host (where it could read the file-service
// signing key). New effectful tools must be added to the container set.
func TestEffectfulInternalToolsNeverRunOnDaemonHost(t *testing.T) {
	internal, err := tools.GetIsolatedInternalTools()
	if err != nil {
		t.Fatal(err)
	}
	effectful := map[string]bool{
		"read_file": true, "load_file": true, "write_file": true, "edit_file": true,
		"file_tree": true, "grep_search": true, "find_files": true,
		"shell_command": true, "process_read": true, "process_write": true, "process_list": true, "process_kill": true,
		"http_request": true, "web_fetch": true, "read_pdf": true,
	}
	wrapped := sandbox.WrapToolsWithPool(internal, nil)
	seen := map[string]bool{}
	for i, tl := range wrapped {
		name := internal[i].Name()
		if !effectful[name] {
			continue
		}
		seen[name] = true
		if _, ok := tl.(*sandbox.NodeTool); !ok {
			t.Errorf("%s would execute on the daemon host while the sandbox is enabled", name)
		}
	}
	for name := range effectful {
		if !seen[name] {
			t.Logf("%s not in the isolated internal tool set", name)
		}
	}
	if !seen["shell_command"] || !seen["write_file"] {
		t.Fatal("internal tool set missing core effectful tools; test is not exercising routing")
	}
}
