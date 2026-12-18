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
	if r.Start != "" {
		t.Errorf("Start must not be defaulted, got %q", r.Start)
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
		LegacyStartScript:   "#!/bin/sh\nnpx vite --host 0.0.0.0 --port 5173\n",
	})
	r := Detect(files, read)
	if r.Version != 1 || r.Start != "" {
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
		LegacyStartScript:  "#!/bin/sh\n.venv/bin/python -m http.server 8000 &\nPORT=9000 .venv/bin/flask run\n",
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

func TestRecipeSmokeAndTestValidate(t *testing.T) {
	r, err := ParseRecipe([]byte(`version: 1
test: "npm test"
smoke:
  - port: 5173
    expect: "<title>App</title>"
  - port: 8080
    path: /healthz
`))
	if err != nil {
		t.Fatalf("ParseRecipe: %v", err)
	}
	if r.Test != "npm test" || len(r.Smoke) != 2 {
		t.Fatalf("parsed = %+v", r)
	}
	if r.Smoke[0].Path != "/" || r.Smoke[1].Path != "/healthz" || r.Smoke[0].Expect != "<title>App</title>" {
		t.Errorf("smoke defaults/fields: %+v", r.Smoke)
	}
	base := *r
	base.Test = "npm run test:ci"
	if base.Hash() == r.Hash() {
		t.Error("hash must include test")
	}
	base = *r
	base.Smoke = []Smoke{{Port: 5173, Path: "/"}}
	if base.Hash() == r.Hash() {
		t.Error("hash must include smoke")
	}

	bad := map[string]string{
		"smoke port zero": "version: 1\nsmoke: [{port: 0}]\n",
		"smoke port high": "version: 1\nsmoke: [{port: 65536}]\n",
		"smoke path":      "version: 1\nsmoke: [{port: 80, path: healthz}]\n",
		"smoke expect":    "version: 1\nsmoke: [{port: 80, expect: \"" + strings.Repeat("x", 201) + "\"}]\n",
	}
	for name, doc := range bad {
		if _, err := ParseRecipe([]byte(doc)); err == nil || !strings.Contains(err.Error(), "smoke[0]") {
			t.Errorf("%s: want smoke validation error, got %v", name, err)
		}
	}
	if _, err := ParseRecipe([]byte("version: 1\nsmoke: [{port: 80, expect: \"" + strings.Repeat("x", 200) + "\"}]\n")); err != nil {
		t.Errorf("200-char expect must be allowed: %v", err)
	}
}

func TestLockHashStable(t *testing.T) {
	reader := func(files map[string]string) func(string) ([]byte, bool) {
		return func(p string) ([]byte, bool) {
			s, ok := files[p]
			return []byte(s), ok
		}
	}
	if h := LockHash(reader(map[string]string{"main.go": "package main"})); h != "" {
		t.Fatalf("no lockfiles: want empty hash, got %q", h)
	}
	a := map[string]string{"go.sum": "x v1\n", "package-lock.json": "{}", "README.md": "ignored"}
	h1 := LockHash(reader(a))
	if h1 == "" || len(h1) != 64 || LockHash(reader(a)) != h1 {
		t.Fatalf("hash not stable: %q", h1)
	}
	a["README.md"] = "changed"
	if LockHash(reader(a)) != h1 {
		t.Error("non-lockfile change must not change the hash")
	}
	a["go.sum"] = "x v2\n"
	if LockHash(reader(a)) == h1 {
		t.Error("lockfile content change must change the hash")
	}
	// The same bytes under a different lockfile name hash differently.
	if LockHash(reader(map[string]string{"yarn.lock": "z"})) == LockHash(reader(map[string]string{"uv.lock": "z"})) {
		t.Error("path must be part of the hash")
	}
	if !DetectRunnable(&Recipe{Install: []string{"npm ci"}}) || DetectRunnable(&Recipe{Version: 1}) || DetectRunnable(nil) {
		t.Error("DetectRunnable")
	}
}

func TestRecipeRequires(t *testing.T) {
	r, err := ParseRecipe([]byte("version: 1\nrequires: [docker]\n"))
	if err != nil || len(r.Requires) != 1 || r.Requires[0] != "docker" {
		t.Fatalf("requires: %+v %v", r, err)
	}
	if _, err := ParseRecipe([]byte("version: 1\nrequires: [gpu]\n")); err == nil {
		t.Fatal("unknown capability accepted")
	}
}

func TestDockerScriptsShape(t *testing.T) {
	r, _ := ParseRecipe([]byte("version: 1\nrequires: [docker]\n"))
	if !r.RequiresDocker() || (&Recipe{Version: 1}).RequiresDocker() {
		t.Fatal("RequiresDocker")
	}
	s := DockerInstallScript()
	for _, want := range []string{
		"command -v dockerd", "download.docker.com", "docker-ce", "docker-compose-plugin", "docker.io",
		"--data-root /var/lib/docker", "--storage-driver=vfs", DockerUpPath, DockerDownPath, "rm -rf /run/docker",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("install script missing %q", want)
		}
	}
	for _, bad := range []string{"-v /var/run/docker.sock", "docker.sock:"} {
		if strings.Contains(s, bad) {
			t.Errorf("install script must not mount a host Docker socket (%q)", bad)
		}
	}
	if got := DockerUpCommand(); !strings.Contains(got, "[ -x "+DockerUpPath+" ]") {
		t.Errorf("DockerUpCommand = %q", got)
	}
}

func TestRecipeDirFor(t *testing.T) {
	if got := RecipeDirFor("/root/workspace"); got != "/root/.astonish/project" {
		t.Fatalf("docker = %q", got)
	}
	if got := RecipeDirFor("/sandbox/workspace"); got != "/sandbox/.astonish/project" {
		t.Fatalf("openshell = %q", got)
	}
}

func TestRecipeHashIgnoresStart(t *testing.T) {
	a, err := ParseRecipe([]byte("version: 1\ninstall: [x]\n"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseRecipe([]byte("version: 1\nstart: .astonish/start-services.sh\ninstall: [x]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Hash() != b.Hash() {
		t.Fatal("hash depends on the deprecated start field")
	}
}
