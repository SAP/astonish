package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigLoadsModelsAndScenarios(t *testing.T) {
	models, judge, err := LoadModels("models.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if judge != "opus-5.5" {
		t.Fatalf("judge = %q", judge)
	}
	for _, name := range []string{"opus-5.5", "deepseek-v4.1-flash", "qwen-3.8-27b"} {
		m, ok := models[name]
		if !ok || m.Provider == "" || m.Model == "" {
			t.Fatalf("model %q missing or incomplete: %+v", name, m)
		}
	}
	if models["deepseek-v4.1-flash"].Provider != "thalamus" || models["opus-5.5"].Provider != "sap_ai_core_sci" || models["qwen-3.8-27b"].Provider != "thalamus" {
		t.Fatalf("unexpected model ids: %+v", models)
	}
	root := "."
	if _, err := os.Stat("fixtures"); err != nil {
		root = "" // fixtures arrive with the scenario runners
	}
	scs, err := LoadScenarios("scenarios", root)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]Scenario{}
	for _, s := range scs {
		ids[s.ID] = s
	}
	for _, id := range []string{"bot-apple-news", "chat-apple-news", "chat-research-report", "code-connect-four"} {
		if _, ok := ids[id]; !ok {
			t.Fatalf("scenario %q missing (have %v)", id, ids)
		}
	}
	for _, want := range []struct {
		id      string
		surface Surface
	}{{"factory-task-tracker", SurfaceFactory}, {"chat-research-app", SurfaceChat}, {"chat-data-pipeline", SurfaceChat}, {"bot-competitor-watch", SurfaceBot}, {"bot-apple-news", SurfaceBot}} {
		s, ok := ids[want.id]
		if !ok || s.Surface != want.surface || len(s.Expect.UsesAny) == 0 || len(s.Hints) == 0 {
			t.Fatalf("scenario %q = %+v", want.id, s)
		}
	}
	if f := ids["factory-task-tracker"]; f.PackID != "software-dev" || f.TimeoutMinutes != 90 || f.HiddenTests != "fixtures/task-tracker-hidden" || len(f.UserReplies) == 0 || len(f.Expect.Avoid) != 2 {
		t.Fatalf("factory scenario = %+v", f)
	}
	if a := ids["chat-research-app"]; a.Expect.Skills[0] != "generative-ui" || len(a.Expect.Avoid) != 3 {
		t.Fatalf("research app scenario = %+v", a)
	}
	if c := ids["bot-competitor-watch"]; c.BotName != "Competitor Watch" || len(c.UserReplies) != 3 {
		t.Fatalf("competitor bot = %+v", c)
	}
	if b := ids["bot-apple-news"]; b.Surface != SurfaceBot || b.BotName != "Apple News" || b.Message != "Apple News" || b.TimeoutMinutes != 30 || len(b.UserReplies) != 1 {
		t.Fatalf("bot scenario = %+v", b)
	}
	if c := ids["code-connect-four"]; c.Surface != SurfaceCode || c.Fixture == "" || c.TimeoutMinutes != 40 {
		t.Fatalf("code scenario = %+v", c)
	}
	if ids["chat-apple-news"].PassScore != 0.7 {
		t.Fatalf("pass score default")
	}
}

func TestConfigExpectValidation(t *testing.T) {
	bad := map[string]string{
		"bad-regex.yaml":    "id: r\nsurface: chat\nmessage: x\nexpect:\n  avoid:\n    - tool: web_fetch\n      args_match: '('\n      label: l\n",
		"bad-prefix.yaml":   "id: p\nsurface: chat\nmessage: x\nexpect:\n  uses_any: [\"tool:web_fetch\"]\n",
		"bad-marker.yaml":   "id: m\nsurface: chat\nmessage: x\nexpect:\n  uses_any: [\"marker:html\"]\n",
		"no-label.yaml":     "id: n\nsurface: chat\nmessage: x\nexpect:\n  avoid:\n    - tool: web_fetch\n",
		"factory-no-hidden": "id: f\nsurface: factory\nmessage: x\n",
	}
	for name, body := range bad {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "s.yaml"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadScenarios(dir, ""); err == nil {
				t.Fatalf("expected an error for %s", name)
			}
		})
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "hid"), 0o750); err != nil {
		t.Fatal(err)
	}
	good := "id: g\nsurface: factory\nmessage: build it\nhidden_tests: hid\npack_id: software-dev\n" +
		"hints: [\"use npm test\"]\nuser_replies: [\"yes\"]\n" +
		"expect:\n  uses_any: [shell_command, \"file:.md\", \"marker:astonish-app\"]\n  skills: [generative-ui]\n" +
		"  avoid:\n    - tool: write_file\n      args_match: '\"/tmp/'\n      label: scratch in /tmp\n    - tool: schedule_job\n      label: generic scheduler\n"
	if err := os.WriteFile(filepath.Join(dir, "g.yaml"), []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	scs, err := LoadScenarios(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	s := scs[0]
	if s.TimeoutMinutes != 90 || s.PackID != "software-dev" || len(s.Hints) != 1 || len(s.UserReplies) != 1 ||
		len(s.Expect.UsesAny) != 3 || len(s.Expect.Avoid) != 2 || s.Expect.Skills[0] != "generative-ui" {
		t.Fatalf("factory scenario = %+v", s)
	}
}

func TestConfigRejectsUnknownSelection(t *testing.T) {
	all := map[string]ModelSpec{"a": {Name: "a", Provider: "p", Model: "m"}, "b": {Name: "b", Provider: "p", Model: "n"}}
	got, err := SelectModels(all, "all")
	if err != nil || len(got) != 2 || got[0].Name != "a" {
		t.Fatalf("all: %v %v", got, err)
	}
	got, err = SelectModels(all, " b ")
	if err != nil || len(got) != 1 || got[0].Name != "b" {
		t.Fatalf("b: %v %v", got, err)
	}
	if _, err := SelectModels(all, "a,zzz"); err == nil || !strings.Contains(err.Error(), "valid: a, b") {
		t.Fatalf("unknown model err = %v", err)
	}
	scs := []Scenario{{ID: "x"}, {ID: "y"}}
	if s, err := SelectScenarios(scs, ""); err != nil || len(s) != 2 {
		t.Fatalf("empty csv: %v %v", s, err)
	}
	if _, err := SelectScenarios(scs, "q"); err == nil || !strings.Contains(err.Error(), "valid: x, y") {
		t.Fatalf("unknown scenario err = %v", err)
	}
}

func TestConfigScenarioValidation(t *testing.T) {
	cases := map[string]string{
		"code-no-fixture.yaml": "id: c\nsurface: code\nmessage: do it\n",
		"bot-no-name.yaml":     "id: b\nsurface: bot\nmessage: do it\n",
		"bad-surface.yaml":     "id: s\nsurface: tui\nmessage: do it\n",
		"bad-check.yaml":       "id: k\nsurface: chat\nmessage: do it\nchecks:\n  - type: nope\n",
		"unknown-field.yaml":   "id: u\nsurface: chat\nmessage: do it\nbogus: 1\n",
		"missing-fixture.yaml": "id: m\nsurface: code\nmessage: do it\nfixture: nofix\nhidden_tests: nohid\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadScenarios(dir, dir); err == nil {
				t.Fatalf("expected an error for %s", name)
			}
		})
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "a.yaml"), []byte("id: d\nsurface: chat\nmessage: hi\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "b.yaml"), []byte("id: d\nsurface: chat\nmessage: hi\n"), 0o600)
	if _, err := LoadScenarios(dir, ""); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate id err = %v", err)
	}
}
