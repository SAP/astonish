package envbuilder

import (
	"strings"
	"testing"
)

func TestParseRecipeValidation(t *testing.T) {
	good := []byte(`version: 1
packages: [curl, libssl-dev]
install: ["npm ci"]
build: ["npm run build"]
ready:
  - port: 5173
env:
  NODE_ENV: production
`)
	r, err := ParseRecipe(good)
	if err != nil {
		t.Fatalf("ParseRecipe: %v", err)
	}
	if r.Start != StartScript {
		t.Errorf("Start default = %q", r.Start)
	}
	if len(r.Ready) != 1 || r.Ready[0].Path != "/" || r.Ready[0].TimeoutSec != 90 {
		t.Errorf("ready defaults not applied: %+v", r.Ready)
	}

	bad := map[string]string{
		"version":      "version: 2\n",
		"missing ver":  "install: [x]\n",
		"port zero":    "version: 1\nready: [{port: 0}]\n",
		"port high":    "version: 1\nready: [{port: 70000}]\n",
		"package name": "version: 1\npackages: [\"curl; rm -rf /\"]\n",
		"package caps": "version: 1\npackages: [Curl]\n",
		"bad yaml":     "version: [\n",
		"bad env key":  "version: 1\nenv: {\"A B\": x}\n",
	}
	for name, doc := range bad {
		if _, err := ParseRecipe([]byte(doc)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestRecipeRejectsSecretEnvKeys(t *testing.T) {
	for _, k := range []string{"GITHUB_TOKEN", "DB_PASSWORD", "OPENAI_API_KEY", "AWS_SECRET_ACCESS_KEY", "SIGNING_KEY", "AUTH_HEADER", "GCP_CREDENTIALS", "PRIVATE_PEM"} {
		_, err := ParseRecipe([]byte("version: 1\nenv:\n  " + k + ": x\n"))
		if err == nil || !strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: expected secret rejection, got %v", k, err)
		}
	}
	if _, err := ParseRecipe([]byte("version: 1\nenv:\n  NODE_ENV: production\n  PORT: \"3000\"\n")); err != nil {
		t.Errorf("non-secret env rejected: %v", err)
	}
}

func TestRecipeHashStable(t *testing.T) {
	a, err := ParseRecipe([]byte("version: 1\nenv: {B: \"2\", A: \"1\"}\ninstall: [npm ci]\nready: [{port: 3000}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseRecipe([]byte("ready:\n  - port: 3000\n    path: /\n    timeout_sec: 90\ninstall:\n  - npm ci\nenv:\n  A: \"1\"\n  B: \"2\"\nversion: 1\nstart: .astonish/start-services.sh\n"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Hash() == "" || a.Hash() != b.Hash() {
		t.Fatalf("hash mismatch: %s vs %s", a.Hash(), b.Hash())
	}
	if first, second := a.Hash(), a.Hash(); first != second {
		t.Fatal("hash not deterministic")
	}
	out, err := a.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseRecipe(out)
	if err != nil {
		t.Fatalf("roundtrip: %v", err)
	}
	if c.Hash() != a.Hash() {
		t.Fatal("roundtrip changed hash")
	}
	b.Install = append(b.Install, "npm run build")
	if b.Hash() == a.Hash() {
		t.Fatal("hash did not change with content")
	}
}

func fileReader(m map[string]string) (map[string]bool, func(string) ([]byte, error)) {
	files := map[string]bool{}
	for k := range m {
		files[k] = true
	}
	return files, func(p string) ([]byte, error) { return []byte(m[p]), nil }
}

func TestDetectNodeVite(t *testing.T) {
	files, read := fileReader(map[string]string{
		"package.json":      `{"scripts":{"dev":"vite","build":"vite build"}}`,
		"package-lock.json": `{}`,
		StartScript:         "#!/bin/sh\nnpx vite --host 0.0.0.0 --port 5173\n",
	})
	r := Detect(files, read)
	if r.Version != 1 || r.Start != StartScript {
		t.Fatalf("bad header: %+v", r)
	}
	if strings.Join(r.Install, "|") != "npm ci" {
		t.Errorf("install = %v", r.Install)
	}
	if strings.Join(r.Build, "|") != "npm run build" {
		t.Errorf("build = %v", r.Build)
	}
	if len(r.Ready) != 1 || r.Ready[0].Port != 5173 {
		t.Errorf("ready = %+v", r.Ready)
	}
	if err := r.Validate(); err != nil {
		t.Errorf("detected recipe invalid: %v", err)
	}

	// Determinism + other node managers.
	if Detect(files, read).Hash() != r.Hash() {
		t.Error("Detect not deterministic")
	}
	f2, rd2 := fileReader(map[string]string{"package.json": `{}`, "pnpm-lock.yaml": ""})
	if got := Detect(f2, rd2).Install; len(got) != 1 || !strings.Contains(got[0], "pnpm install --frozen-lockfile") {
		t.Errorf("pnpm install = %v", got)
	}
	f3, rd3 := fileReader(map[string]string{"package.json": `{}`})
	r3 := Detect(f3, rd3)
	if strings.Join(r3.Install, "|") != "npm install" || len(r3.Build) != 0 || len(r3.Ready) != 0 {
		t.Errorf("plain package.json = %+v", r3)
	}
}

func TestDetectPython(t *testing.T) {
	files, read := fileReader(map[string]string{
		"requirements.txt": "flask\n",
		StartScript:        "#!/bin/sh\n.venv/bin/python -m http.server 8000 &\nPORT=9000 .venv/bin/flask run\n",
	})
	r := Detect(files, read)
	if strings.Join(r.Install, "|") != "python3 -m venv .venv && .venv/bin/pip install -r requirements.txt" {
		t.Errorf("install = %v", r.Install)
	}
	if len(r.Ready) != 2 || r.Ready[0].Port != 8000 || r.Ready[1].Port != 9000 {
		t.Errorf("ready = %+v", r.Ready)
	}
	f2, rd2 := fileReader(map[string]string{"pyproject.toml": "", "uv.lock": ""})
	if got := Detect(f2, rd2).Install; strings.Join(got, "|") != "uv sync" {
		t.Errorf("uv install = %v", got)
	}
	f3, rd3 := fileReader(map[string]string{"go.mod": "module x\n"})
	r3 := Detect(f3, rd3)
	if strings.Join(r3.Install, "|") != "go mod download" || strings.Join(r3.Packages, "|") != "golang-go" {
		t.Errorf("go = %+v", r3)
	}
}
