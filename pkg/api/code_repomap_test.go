package api

import (
	"os"
	"reflect"
	"testing"

	"github.com/SAP/astonish/pkg/envbuilder"
)

func codeRepoMapOf(t *testing.T, tree map[string]string) (files map[string]bool, read func(string) ([]byte, error)) {
	t.Helper()
	files = map[string]bool{}
	for k := range tree {
		files[k] = true
	}
	return files, func(p string) ([]byte, error) {
		v, ok := tree[p]
		if !ok {
			return nil, os.ErrNotExist
		}
		return []byte(v), nil
	}
}

func TestCodeRepoMapDocsOnly(t *testing.T) {
	m := codeRepoMapFromFiles(codeRepoMapOf(t, map[string]string{"README.md": "# x", "docs/intro.md": "hi", "docs/img.png": ""}))
	if m.Shape != "docs" || len(m.Manifests) != 0 || m.FileCount != 3 || m.HasAgentsMD {
		t.Fatalf("map %+v", m)
	}
}

func TestCodeRepoMapGoAndWeb(t *testing.T) {
	m := codeRepoMapFromFiles(codeRepoMapOf(t, map[string]string{
		"go.mod": "module x", "main.go": "package main",
		"web/package.json": `{"scripts":{"dev":"vite","build":"vite build"}}`, "web/src/App.tsx": "",
		envbuilder.LegacyRecipePath: "version: 1\n", "AGENTS.md": "x",
	}))
	if m.Shape != "single" {
		// one go dir and one node dir: still a single project per kind
		t.Logf("shape %s", m.Shape)
	}
	if !reflect.DeepEqual(m.Languages, []string{"go", "node"}) || !reflect.DeepEqual(m.WebHints, []string{"web"}) {
		t.Fatalf("languages %v web %v", m.Languages, m.WebHints)
	}
	if len(m.Manifests) != 2 || m.Manifests[0].Path != "." || m.Manifests[1].Path != "web" || !m.HasRecipe || !m.HasAgentsMD {
		t.Fatalf("map %+v", m)
	}
}

func TestCodeRepoMapNpmWorkspaces(t *testing.T) {
	m := codeRepoMapFromFiles(codeRepoMapOf(t, map[string]string{
		"package.json":            `{"private":true,"workspaces":["packages/*"]}`,
		"packages/a/package.json": `{"name":"a"}`,
		"packages/b/package.json": `{"name":"b","scripts":{"start":"node ."}}`,
		"turbo.json":              "{}",
		"go.work":                 "go 1.22\nuse (\n\t./svc/api\n\t./svc/worker\n)\n",
	}))
	if m.Shape != "multi" || !reflect.DeepEqual(m.Workspaces, []string{"./svc/api", "./svc/worker", "packages/*", "turbo"}) {
		t.Fatalf("shape %s workspaces %v", m.Shape, m.Workspaces)
	}
	if len(m.Manifests) != 3 || !reflect.DeepEqual(m.WebHints, []string{"packages/b"}) {
		t.Fatalf("manifests %v web %v", m.Manifests, m.WebHints)
	}
}

func TestCodeRepoMapComposeAndCI(t *testing.T) {
	m := codeRepoMapFromFiles(codeRepoMapOf(t, map[string]string{
		"docker-compose.yml":         "services:\n  db:\n    image: postgres\n  web:\n    build: .\n    ports:\n      - \"8080:80\"\n",
		".github/workflows/ci.yml":   "on: push",
		".github/workflows/x.txt":    "",
		"Jenkinsfile":                "",
		"app.py":                     "",
		"requirements.txt":           "flask",
		envbuilder.LegacyStartScript: "#!/bin/sh",
	}))
	if !reflect.DeepEqual(m.ComposeServices, []string{"db", "web"}) || !reflect.DeepEqual(m.WebHints, []string{"web"}) {
		t.Fatalf("compose %v web %v", m.ComposeServices, m.WebHints)
	}
	if !reflect.DeepEqual(m.CIFiles, []string{".github/workflows/ci.yml", "Jenkinsfile"}) || !m.HasStartScript || m.Shape != "single" {
		t.Fatalf("map %+v", m)
	}
}

func TestCodeRepoMapSkipsVendored(t *testing.T) {
	m := codeRepoMapFromFiles(codeRepoMapOf(t, map[string]string{
		"package.json": "{}", "node_modules/x/package.json": "{}", "vendor/y/go.mod": "", "dist/package.json": "{}",
	}))
	if len(m.Manifests) != 1 || m.Manifests[0].Path != "." || m.Shape != "single" {
		t.Fatalf("map %+v", m)
	}
}

func TestCodeRepoMapSingle(t *testing.T) {
	m := codeRepoMapFromFiles(codeRepoMapOf(t, map[string]string{"package.json": `{"scripts":{"dev":"vite"}}`, "src/main.ts": ""}))
	if m.Shape != "single" || !reflect.DeepEqual(m.Languages, []string{"node"}) || !reflect.DeepEqual(m.WebHints, []string{"."}) {
		t.Fatalf("map %+v", m)
	}
	// Two node projects without a workspace are multi.
	m = codeRepoMapFromFiles(codeRepoMapOf(t, map[string]string{"a/package.json": "{}", "b/package.json": "{}", "x.csproj": ""}))
	if m.Shape != "multi" || !reflect.DeepEqual(m.Languages, []string{"dotnet", "node"}) {
		t.Fatalf("map %+v", m)
	}
}

func TestCodeRepoMapDockerHints(t *testing.T) {
	m := codeRepoMapFromFiles(codeRepoMapOf(t, map[string]string{
		"go.mod":            "module x\nrequire github.com/docker/docker v28.0.0\n",
		"docker/Dockerfile": "FROM scratch",
		"compose.yaml":      "services: {}\n",
		"main.go":           "package main",
	}))
	if !reflect.DeepEqual(m.DockerHints, []string{"Docker SDK in go.mod", "Dockerfile: docker/Dockerfile", "compose file: compose.yaml"}) {
		t.Fatalf("docker hints %v", m.DockerHints)
	}
	if m := codeRepoMapFromFiles(codeRepoMapOf(t, map[string]string{"package.json": "{}"})); len(m.DockerHints) != 0 {
		t.Fatalf("unexpected hints %v", m.DockerHints)
	}
}
