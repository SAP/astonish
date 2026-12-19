package api

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/SAP/astonish/pkg/envbuilder"
	"github.com/SAP/astonish/pkg/store"
)

// Code Cloud repo map: a cheap, static summary of a repository computed on
// the host from a commit bundle at import time. It never runs anything; it
// drives setup-step advice and is given to setup-step agents as context.

const codeRepoMapListCap = 200

// codeManifestKinds maps a manifest basename to its ecosystem.
var codeManifestKinds = map[string]string{
	"package.json":     "node",
	"go.mod":           "go",
	"pyproject.toml":   "python",
	"requirements.txt": "python",
	"Pipfile":          "python",
	"Cargo.toml":       "rust",
	"pom.xml":          "java",
	"build.gradle":     "java",
	"build.gradle.kts": "java",
	"Gemfile":          "ruby",
	"composer.json":    "php",
}

var codeSourceExts = map[string]bool{
	".go": true, ".js": true, ".ts": true, ".tsx": true, ".jsx": true, ".py": true, ".rs": true,
	".java": true, ".kt": true, ".rb": true, ".php": true, ".cs": true, ".c": true, ".cpp": true, ".swift": true,
}

var codeComposeFiles = []string{"docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml"}

// codeVendoredPath reports whether p lies in a dependency or build dir.
func codeVendoredPath(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		switch seg {
		case "node_modules", "vendor", ".git", "dist":
			return true
		}
	}
	return false
}

// codeRepoMapFromFiles summarises the tree described by files; read returns
// a file's content (bounded by the caller).
func codeRepoMapFromFiles(files map[string]bool, read func(string) ([]byte, error)) *store.CodeRepoMap {
	m := &store.CodeRepoMap{FileCount: len(files)}
	readFile := func(p string) []byte {
		if !files[p] || read == nil {
			return nil
		}
		b, err := read(p)
		if err != nil || len(b) > codeBundleFileLimit {
			return nil
		}
		return b
	}
	kinds := map[string]map[string]bool{} // kind -> dirs
	hasSource := false
	var webHints []string
	for f := range files {
		if codeVendoredPath(f) {
			continue
		}
		base := path.Base(f)
		if codeSourceExts[path.Ext(f)] {
			hasSource = true
		}
		kind, ok := codeManifestKinds[base]
		if !ok && strings.HasSuffix(base, ".csproj") {
			kind, ok = "dotnet", true
		}
		if ok {
			dir := path.Dir(f)
			m.Manifests = append(m.Manifests, store.CodeRepoManifest{Path: dir, Kind: kind})
			if kinds[kind] == nil {
				kinds[kind] = map[string]bool{}
			}
			kinds[kind][dir] = true
			if base == "package.json" && codePackageHasWebScript(readFile(f)) {
				webHints = append(webHints, dir)
			}
		}
		switch {
		case strings.HasPrefix(f, ".github/workflows/") && (strings.HasSuffix(f, ".yml") || strings.HasSuffix(f, ".yaml")),
			f == ".gitlab-ci.yml", f == "Jenkinsfile", f == "azure-pipelines.yml":
			m.CIFiles = append(m.CIFiles, f)
		}
	}
	m.DockerHints = codeDockerHints(files, readFile)
	m.Workspaces = codeRepoWorkspaces(files, readFile)
	for _, cf := range codeComposeFiles {
		if raw := readFile(cf); raw != nil {
			svcs, web := codeComposeServices(raw)
			m.ComposeServices = svcs
			webHints = append(webHints, web...)
			break
		}
	}
	m.HasAgentsMD = files["AGENTS.md"]
	// Legacy repo recipe files (imported once into Astonish).
	m.HasRecipe = files[envbuilder.LegacyRecipePath]
	m.HasStartScript = files[envbuilder.LegacyStartScript]
	for k := range kinds {
		m.Languages = append(m.Languages, k)
	}
	m.WebHints = webHints
	switch {
	case len(m.Manifests) == 0 && !hasSource:
		m.Shape = "docs"
	case len(m.Workspaces) == 0 && codeAtMostOneDirPerKind(kinds):
		m.Shape = "single"
	default:
		m.Shape = "multi"
	}
	sort.Slice(m.Manifests, func(i, k int) bool {
		if m.Manifests[i].Path != m.Manifests[k].Path {
			return m.Manifests[i].Path < m.Manifests[k].Path
		}
		return m.Manifests[i].Kind < m.Manifests[k].Kind
	})
	var truncated []string
	if len(m.Manifests) > codeRepoMapListCap {
		m.Manifests = m.Manifests[:codeRepoMapListCap]
		truncated = append(truncated, "manifests")
	}
	for _, l := range []struct {
		name string
		v    *[]string
	}{{"docker hints", &m.DockerHints}, {"workspaces", &m.Workspaces}, {"compose services", &m.ComposeServices}, {"CI files", &m.CIFiles}, {"languages", &m.Languages}, {"web hints", &m.WebHints}} {
		*l.v = codeUniqueSorted(*l.v)
		if len(*l.v) > codeRepoMapListCap {
			*l.v = (*l.v)[:codeRepoMapListCap]
			truncated = append(truncated, l.name)
		}
	}
	if len(truncated) > 0 {
		m.Error = "truncated: " + strings.Join(truncated, ", ")
	}
	return m
}

func codeAtMostOneDirPerKind(kinds map[string]map[string]bool) bool {
	for _, dirs := range kinds {
		if len(dirs) > 1 {
			return false
		}
	}
	return true
}

func codeUniqueSorted(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func codePackageHasWebScript(raw []byte) bool {
	if raw == nil {
		return false
	}
	var pkg struct {
		Scripts map[string]any `json:"scripts"`
	}
	if json.Unmarshal(raw, &pkg) != nil {
		return false
	}
	for _, s := range []string{"dev", "start", "serve"} {
		if _, ok := pkg.Scripts[s]; ok {
			return true
		}
	}
	return false
}

// codeDockerSDKs are dependency names that mean the code drives Docker.
var codeDockerSDKs = []string{"github.com/docker/docker", "github.com/moby/moby", "\"dockerode\"", "docker==", "docker>=", "\ndocker\n", "testcontainers"}

// codeDockerHints lists why the repository looks like it uses Docker: a
// Dockerfile, a compose file, or a Docker SDK in a root manifest.
func codeDockerHints(files map[string]bool, readFile func(string) []byte) []string {
	var out []string
	for f := range files {
		if codeVendoredPath(f) {
			continue
		}
		base := path.Base(f)
		if base == "Dockerfile" || strings.HasPrefix(base, "Dockerfile.") || strings.HasSuffix(base, ".Dockerfile") {
			out = append(out, "Dockerfile: "+f)
		}
	}
	for _, cf := range codeComposeFiles {
		if files[cf] {
			out = append(out, "compose file: "+cf)
		}
	}
	for _, mf := range []string{"go.mod", "package.json", "requirements.txt", "pyproject.toml"} {
		raw := readFile(mf)
		if raw == nil {
			continue
		}
		text := "\n" + string(raw) + "\n"
		for _, sdk := range codeDockerSDKs {
			if strings.Contains(text, sdk) {
				out = append(out, "Docker SDK in "+mf)
				break
			}
		}
	}
	return out
}

// codeRepoWorkspaces reads workspace markers from root files.
func codeRepoWorkspaces(files map[string]bool, readFile func(string) []byte) []string {
	var out []string
	if raw := readFile("package.json"); raw != nil {
		var pkg struct {
			Workspaces json.RawMessage `json:"workspaces"`
		}
		if json.Unmarshal(raw, &pkg) == nil && len(pkg.Workspaces) > 0 {
			var list []string
			if json.Unmarshal(pkg.Workspaces, &list) != nil {
				var obj struct {
					Packages []string `json:"packages"`
				}
				if json.Unmarshal(pkg.Workspaces, &obj) == nil {
					list = obj.Packages
				}
			}
			out = append(out, list...)
		}
	}
	if raw := readFile("pnpm-workspace.yaml"); raw != nil {
		var ws struct {
			Packages []string `yaml:"packages"`
		}
		if yaml.Unmarshal(raw, &ws) == nil {
			out = append(out, ws.Packages...)
		}
	}
	if raw := readFile("go.work"); raw != nil {
		out = append(out, codeGoWorkUses(string(raw))...)
	}
	if raw := readFile("Cargo.toml"); raw != nil {
		out = append(out, codeCargoMembers(string(raw))...)
	}
	for _, marker := range []string{"nx", "turbo", "lerna"} {
		if files[marker+".json"] {
			out = append(out, marker)
		}
	}
	return out
}

func codeGoWorkUses(s string) []string {
	var out []string
	inBlock := false
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if i := strings.Index(line, "//"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		switch {
		case inBlock && line == ")":
			inBlock = false
		case inBlock && line != "":
			out = append(out, line)
		case line == "use (":
			inBlock = true
		case strings.HasPrefix(line, "use "):
			out = append(out, strings.TrimSpace(strings.TrimPrefix(line, "use ")))
		}
	}
	return out
}

func codeCargoMembers(s string) []string {
	inWS := false
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "[") {
			inWS = t == "[workspace]"
			continue
		}
		if inWS && strings.HasPrefix(t, "members") {
			if i := strings.Index(t, "["); i >= 0 {
				body := t[i+1:]
				if j := strings.Index(body, "]"); j >= 0 {
					body = body[:j]
				}
				var out []string
				for _, part := range strings.Split(body, ",") {
					if p := strings.Trim(strings.TrimSpace(part), `"'`); p != "" {
						out = append(out, p)
					}
				}
				return out
			}
		}
	}
	return nil
}

// codeComposeServices returns the services of a compose file and those
// that publish ports.
func codeComposeServices(raw []byte) (all, withPorts []string) {
	var doc struct {
		Services map[string]map[string]any `yaml:"services"`
	}
	if yaml.Unmarshal(raw, &doc) != nil {
		return nil, nil
	}
	for name, svc := range doc.Services {
		all = append(all, name)
		if _, ok := svc["ports"]; ok {
			withPorts = append(withPorts, name)
		}
	}
	return all, withPorts
}

// codeRepoMapFromBundle computes the repo map of a commit bundle. Errors are
// recorded on the map instead of failing the caller.
func codeRepoMapFromBundle(ctx context.Context, bundlePath, sha string) *store.CodeRepoMap {
	files, read, cleanup, err := codeBundleFilesFn(ctx, bundlePath)
	var m *store.CodeRepoMap
	if err != nil {
		m = &store.CodeRepoMap{Error: fmt.Sprintf("read the repository: %v", err)}
	} else {
		defer cleanup()
		m = codeRepoMapFromFiles(files, read)
	}
	m.ComputedAt = time.Now().UTC()
	m.CommitSHA = sha
	return m
}
