package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

type modelsFile struct {
	Judge  string      `yaml:"judge"`
	Models []ModelSpec `yaml:"models"`
}

// LoadModels reads models.yaml and returns the models by name and the judge's name.
func LoadModels(path string) (map[string]ModelSpec, string, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- harness config path
	if err != nil {
		return nil, "", fmt.Errorf("read models: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var f modelsFile
	if err := dec.Decode(&f); err != nil {
		return nil, "", fmt.Errorf("parse %s: %w", path, err)
	}
	out := map[string]ModelSpec{}
	for i, m := range f.Models {
		if m.Name == "" || m.Provider == "" || m.Model == "" {
			return nil, "", fmt.Errorf("%s: models[%d] needs name, provider and model", path, i)
		}
		if _, dup := out[m.Name]; dup {
			return nil, "", fmt.Errorf("%s: duplicate model %q", path, m.Name)
		}
		out[m.Name] = m
	}
	if f.Judge == "" {
		return nil, "", fmt.Errorf("%s: judge is required", path)
	}
	if _, ok := out[f.Judge]; !ok {
		return nil, "", fmt.Errorf("%s: judge %q is not a listed model", path, f.Judge)
	}
	return out, f.Judge, nil
}

// defaultTimeout is the safety cap per surface, in minutes.
func defaultTimeout(s Surface) int {
	switch s {
	case SurfaceBot:
		return 20
	case SurfaceCode:
		return 40
	case SurfaceFactory:
		return 90
	default:
		return 10
	}
}

// LoadScenarios reads every *.yaml in dir. root is the harness directory that
// fixture and hidden-test paths are relative to.
func LoadScenarios(dir, root string) ([]Scenario, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	seen := map[string]bool{}
	var out []Scenario
	for _, p := range paths {
		data, err := os.ReadFile(p) // #nosec G304 -- harness scenario files
		if err != nil {
			return nil, err
		}
		dec := yaml.NewDecoder(bytes.NewReader(data))
		dec.KnownFields(true)
		var sc Scenario
		if err := dec.Decode(&sc); err != nil {
			return nil, fmt.Errorf("parse %s: %w", p, err)
		}
		if err := validateScenario(&sc, root); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		if seen[sc.ID] {
			return nil, fmt.Errorf("%s: duplicate scenario id %q", p, sc.ID)
		}
		seen[sc.ID] = true
		out = append(out, sc)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no scenarios in %s", dir)
	}
	return out, nil
}

func validateScenario(sc *Scenario, root string) error {
	if sc.ID == "" {
		return fmt.Errorf("id is required")
	}
	switch sc.Surface {
	case SurfaceChat, SurfaceCode, SurfaceBot, SurfaceFactory:
	default:
		return fmt.Errorf("unknown surface %q (chat, code, bot or factory)", sc.Surface)
	}
	if strings.TrimSpace(sc.Message) == "" {
		return fmt.Errorf("message is required")
	}
	if sc.TimeoutMinutes <= 0 {
		sc.TimeoutMinutes = defaultTimeout(sc.Surface)
	}
	if sc.PassScore <= 0 {
		sc.PassScore = 0.7
	}
	for i, c := range sc.Checks {
		switch c.Type {
		case CheckContains, CheckToolUsed, CheckFileExists:
			if c.Value == "" {
				return fmt.Errorf("checks[%d]: %s needs a value", i, c.Type)
			}
		case CheckHiddenTests:
			if sc.Surface != SurfaceCode && sc.Surface != SurfaceFactory {
				return fmt.Errorf("checks[%d]: hidden_tests only applies to code and factory scenarios", i)
			}
		default:
			return fmt.Errorf("checks[%d]: unknown type %q", i, c.Type)
		}
	}
	if err := validateExpect(sc.Expect); err != nil {
		return err
	}
	switch sc.Surface {
	case SurfaceFactory:
		if sc.HiddenTests == "" {
			return fmt.Errorf("factory scenarios need hidden_tests")
		}
		if root != "" {
			if st, err := os.Stat(filepath.Join(root, sc.HiddenTests)); err != nil || !st.IsDir() {
				return fmt.Errorf("directory %q not found under %s", sc.HiddenTests, root)
			}
		}
	case SurfaceCode:
		if sc.Fixture == "" || sc.HiddenTests == "" {
			return fmt.Errorf("code scenarios need fixture and hidden_tests")
		}
		for _, p := range []string{sc.Fixture, sc.HiddenTests} {
			if root == "" {
				continue
			}
			if st, err := os.Stat(filepath.Join(root, p)); err != nil || !st.IsDir() {
				return fmt.Errorf("directory %q not found under %s", p, root)
			}
		}
	case SurfaceBot:
		if strings.TrimSpace(sc.BotName) == "" {
			return fmt.Errorf("bot scenarios need bot_name")
		}
	}
	return nil
}

// validateExpect checks uses_any prefixes and compiles avoid regexps.
func validateExpect(e Expect) error {
	for i, u := range e.UsesAny {
		u = strings.TrimSpace(u)
		if u == "" {
			return fmt.Errorf("expect.uses_any[%d] is empty", i)
		}
		if prefix, val, ok := strings.Cut(u, ":"); ok {
			switch prefix {
			case "marker":
				if val != markerAstonishApp {
					return fmt.Errorf("expect.uses_any[%d]: unknown marker %q (astonish-app)", i, val)
				}
			case "file":
				if val == "" {
					return fmt.Errorf("expect.uses_any[%d]: file: needs a suffix", i)
				}
			default:
				return fmt.Errorf("expect.uses_any[%d]: unknown prefix %q (marker: or file:)", i, prefix)
			}
		}
	}
	for i, a := range e.Avoid {
		if strings.TrimSpace(a.Tool) == "" || strings.TrimSpace(a.Label) == "" {
			return fmt.Errorf("expect.avoid[%d] needs tool and label", i)
		}
		if _, err := regexp.Compile(a.ArgsMatch); err != nil {
			return fmt.Errorf("expect.avoid[%d]: args_match: %w", i, err)
		}
	}
	return nil
}

func splitCSV(csv string) []string {
	var out []string
	for _, s := range strings.Split(csv, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// SelectModels picks models by csv ("all" or empty: every model, sorted by name).
func SelectModels(all map[string]ModelSpec, csv string) ([]ModelSpec, error) {
	names := make([]string, 0, len(all))
	for n := range all {
		names = append(names, n)
	}
	sort.Strings(names)
	want := splitCSV(csv)
	if len(want) == 0 || (len(want) == 1 && want[0] == "all") {
		want = names
	}
	var out []ModelSpec
	for _, n := range want {
		m, ok := all[n]
		if !ok {
			return nil, fmt.Errorf("unknown model %q (valid: %s)", n, strings.Join(names, ", "))
		}
		out = append(out, m)
	}
	return out, nil
}

// SelectScenarios picks scenarios by csv ("all" or empty: every scenario).
func SelectScenarios(all []Scenario, csv string) ([]Scenario, error) {
	want := splitCSV(csv)
	if len(want) == 0 || (len(want) == 1 && want[0] == "all") {
		return all, nil
	}
	byID := map[string]Scenario{}
	var ids []string
	for _, s := range all {
		byID[s.ID] = s
		ids = append(ids, s.ID)
	}
	var out []Scenario
	for _, id := range want {
		s, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("unknown scenario %q (valid: %s)", id, strings.Join(ids, ", "))
		}
		out = append(out, s)
	}
	return out, nil
}
