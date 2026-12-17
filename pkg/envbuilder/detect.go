package envbuilder

import (
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
)

// Detect deterministically derives a recipe from the workspace root listing.
// files holds workspace-root-relative paths that exist (e.g. "package.json",
// ".astonish/start-services.sh"); readFile reads a workspace-relative file and
// may be nil. The result always has Version 1 and Start StartScript.
func Detect(files map[string]bool, readFile func(string) ([]byte, error)) *Recipe {
	r := &Recipe{Version: RecipeVersion, Start: StartScript}
	read := func(p string) []byte {
		if readFile == nil || !files[p] {
			return nil
		}
		b, err := readFile(p)
		if err != nil {
			return nil
		}
		return b
	}

	// Node.js
	if files["package.json"] {
		switch {
		case files["package-lock.json"]:
			r.Install = append(r.Install, "npm ci")
		case files["pnpm-lock.yaml"]:
			r.Install = append(r.Install, "corepack enable && pnpm install --frozen-lockfile")
		case files["yarn.lock"]:
			r.Install = append(r.Install, "corepack enable && yarn install --frozen-lockfile")
		default:
			r.Install = append(r.Install, "npm install")
		}
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		if b := read("package.json"); b != nil && json.Unmarshal(b, &pkg) == nil {
			if s, ok := pkg.Scripts["build"]; ok && s != "" {
				r.Build = append(r.Build, "npm run build")
			}
		}
	}

	// Python
	switch {
	case files["pyproject.toml"] && files["uv.lock"]:
		r.Install = append(r.Install, "uv sync")
	case files["requirements.txt"]:
		r.Install = append(r.Install, "python3 -m venv .venv && .venv/bin/pip install -r requirements.txt")
	}

	// Go
	if files["go.mod"] {
		if r.Toolchains["go"] == "" {
			r.Packages = append(r.Packages, "golang-go")
		}
		r.Install = append(r.Install, "go mod download")
	}

	// Ready ports from the start script.
	if b := read(StartScript); b != nil {
		for _, p := range parsePorts(string(b)) {
			r.Ready = append(r.Ready, Ready{Port: p, Path: defaultReadyPath, TimeoutSec: defaultReadyTimeout})
		}
	}
	return r
}

// DetectRunnable reports whether a detected recipe has something to run or
// check: ready ports, or install/build commands.
func DetectRunnable(r *Recipe) bool {
	if r == nil {
		return false
	}
	return len(r.Ready) > 0 || len(r.Install) > 0 || len(r.Build) > 0
}

var portPatterns = []*regexp.Regexp{
	regexp.MustCompile(`--port[= ]+(\d{1,5})\b`),
	regexp.MustCompile(`(?:^|\s)-p[= ]*(\d{1,5})\b`),
	regexp.MustCompile(`\bPORT=(\d{1,5})\b`),
	regexp.MustCompile(`http\.server\s+(\d{1,5})\b`),
	regexp.MustCompile(`(?:^|[\s"'=])(?:[A-Za-z0-9.\-]*):(\d{2,5})\b`),
}

// parsePorts extracts distinct, valid TCP ports from a start script, sorted.
func parsePorts(script string) []int {
	seen := map[int]bool{}
	for _, re := range portPatterns {
		for _, m := range re.FindAllStringSubmatch(script, -1) {
			n, err := strconv.Atoi(m[1])
			if err != nil || n < 1 || n > 65535 {
				continue
			}
			seen[n] = true
		}
	}
	out := make([]int, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}
