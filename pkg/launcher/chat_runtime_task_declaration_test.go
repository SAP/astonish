package launcher

import (
	"google.golang.org/adk/model"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
	"testing"
)

func TestRuntimeTaskDeclarationClosedRecognition(t *testing.T) {
	local, err := functiontool.New(functiontool.Config{Name: "task"}, func(tool.Context, struct{}) (map[string]any, error) { t.Fatal("handler called"); return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	task := &botTaskTool{botRunnableTool: local.(botRunnableTool)}
	if !pureToolDeclaration(task) {
		t.Fatal("runtime task metadata wrapper rejected")
	}
	wrapped := &chatRuntimeTool{chatRuntimeRunnable: task, binding: &chatRuntimeBinding{}}
	req := &model.LLMRequest{}
	if err := wrapped.ProcessRequest(botFactoryToolContext{base: t.Context()}, req); err != nil {
		t.Fatal(err)
	}
	if req.Tools[task.Name()] != wrapped {
		t.Fatal("executable identity lost")
	}
	var nilTask *botTaskTool
	if pureToolDeclaration(nilTask) {
		t.Fatal("nil task trusted")
	}
	unknown := &declarationUnknownWrapper{botRunnableTool: local.(botRunnableTool)}
	if pureToolDeclaration(&botTaskTool{botRunnableTool: unknown}) {
		t.Fatal("unknown source trusted")
	}
}

type declarationUnknownWrapper struct{ botRunnableTool }
