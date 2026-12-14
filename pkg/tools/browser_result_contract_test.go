package tools

import (
	"errors"
	"io"
	"testing"

	"google.golang.org/adk/agent"
	"google.golang.org/adk/tool/functiontool"
)

// Verify the concrete Go->ADK boundary rather than reconstructing character-key
// maps after serialization. Browser handlers use structs; scalar handlers must
// receive ADK's normal result envelope and errors retain their cause.
func TestBrowserResultSerializationContract(t *testing.T) {
	t.Run("structured browser result", func(t *testing.T) {
		fn, err := functiontool.New(functiontool.Config{Name: "browser_result_fixture"}, safeBrowserFunc(func(agent.ToolContext, struct{}) (BrowserClickResult, error) {
			return BrowserClickResult{Success: true, Description: `Clicked button "Agree"`}, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		out, err := fn.(interface {
			Run(agent.ToolContext, any) (map[string]any, error)
		}).Run(&toolContextStub{}, map[string]any{})
		if err != nil || out["success"] != true || out["description"] != `Clicked button "Agree"` || out["0"] != nil {
			t.Fatalf("malformed structured result: %#v %v", out, err)
		}
	})
	t.Run("string result", func(t *testing.T) {
		fn, err := functiontool.New(functiontool.Config{Name: "browser_string_fixture"}, safeBrowserFunc(func(agent.ToolContext, struct{}) (string, error) { return "Clicked Agree", nil }))
		if err != nil {
			t.Fatal(err)
		}
		out, err := fn.(interface {
			Run(agent.ToolContext, any) (map[string]any, error)
		}).Run(&toolContextStub{}, map[string]any{})
		if err != nil || out["result"] != "Clicked Agree" || out["0"] != nil {
			t.Fatalf("malformed string result: %#v %v", out, err)
		}
	})
	t.Run("EOF error", func(t *testing.T) {
		fn, err := functiontool.New(functiontool.Config{Name: "browser_error_fixture"}, safeBrowserFunc(func(agent.ToolContext, struct{}) (BrowserClickResult, error) { return BrowserClickResult{}, io.EOF }))
		if err != nil {
			t.Fatal(err)
		}
		out, err := fn.(interface {
			Run(agent.ToolContext, any) (map[string]any, error)
		}).Run(&toolContextStub{}, map[string]any{})
		if !errors.Is(err, io.EOF) || out != nil {
			t.Fatalf("error converted to result: %#v %v", out, err)
		}
	})
}
