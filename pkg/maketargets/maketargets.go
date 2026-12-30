// Package maketargets lists the runnable targets of a Makefile. It is shared
// by Code Cloud (targets read inside the sandbox) and the desktop engine
// (targets read on this computer), so both Services tabs list the same ones.
package maketargets

import (
	"bufio"
	"fmt"
	"hash/crc32"
	"regexp"
	"sort"
	"strings"
)

// Target is one Makefile target and its `## description`.
type Target struct {
	Name        string
	Description string
}

var (
	targetLineRE = regexp.MustCompile(`^([A-Za-z0-9_][A-Za-z0-9_.-]*):(\s|$)`)
	helpRE       = regexp.MustCompile(`^([A-Za-z0-9_][A-Za-z0-9_.-]*)\s*:[^=#]*##\s*(.+)$`)
	fileLineRE   = regexp.MustCompile(`^([A-Za-z0-9_][A-Za-z0-9_.-]*)\s*:([^=]|$)`)
	slugRE       = regexp.MustCompile(`[^a-z0-9-]+`)
	// NameRE is the accepted form of a target name in a request.
	NameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
)

// Files are the Makefile names make looks for, in its order.
var Files = []string{"GNUmakefile", "makefile", "Makefile"}

func descriptions(help string) map[string]string {
	desc := map[string]string{}
	for _, line := range strings.Split(help, "\n") {
		if m := helpRE.FindStringSubmatch(strings.TrimRight(line, "\r")); m != nil {
			if _, ok := desc[m[1]]; !ok {
				desc[m[1]] = strings.TrimSpace(m[2])
			}
		}
	}
	return desc
}

// ParseDatabase extracts the runnable targets from `make -pRrq` output
// (the "# Files" section) plus `## description` help lines (any text; only
// rule lines with ## count). Special targets (.PHONY…), pattern rules,
// variables, "# Not a target" entries and file targets (a "." in the name,
// not phony, no recipe) are dropped.
func ParseDatabase(db, help string) []Target {
	desc := descriptions(help)
	type block struct {
		name               string
		phony, recipe, not bool
	}
	var blocks []block
	var cur *block
	inFiles, notTarget := false, false
	flush := func() {
		if cur != nil {
			blocks = append(blocks, *cur)
			cur = nil
		}
	}
	sc := bufio.NewScanner(strings.NewReader(db))
	sc.Buffer(make([]byte, 1<<16), 1<<22)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		switch {
		case strings.HasPrefix(line, "# Files"):
			inFiles = true
			continue
		case strings.HasPrefix(line, "# Finished Make data base"):
			flush()
			inFiles = false
			continue
		}
		if !inFiles {
			continue
		}
		switch {
		case line == "":
			flush()
		case line == "# Not a target:":
			flush()
			notTarget = true
		case cur != nil && strings.Contains(line, "Phony target"):
			cur.phony = true
		case cur != nil && (strings.Contains(line, "commands to execute") || strings.HasPrefix(line, "\t")):
			cur.recipe = true
		case !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "\t"):
			if m := targetLineRE.FindStringSubmatch(line); m != nil {
				flush()
				cur = &block{name: m[1], not: notTarget}
			}
			notTarget = false
		}
	}
	flush()
	seen := map[string]bool{}
	out := []Target{}
	for _, b := range blocks {
		name := b.name
		if b.not || seen[name] || strings.HasPrefix(name, ".") || strings.ContainsAny(name, "/$%") ||
			strings.HasSuffix(name, ".o") || strings.HasSuffix(name, ".mk") ||
			name == "Makefile" || name == "makefile" || name == "GNUmakefile" {
			continue
		}
		if !b.phony && !b.recipe && strings.Contains(name, ".") {
			continue
		}
		seen[name] = true
		out = append(out, Target{Name: name, Description: desc[name]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ParseText lists targets from the Makefile text (no make binary): rule
// lines "name:" that are not variables, special or file targets.
func ParseText(text string) []Target {
	seen := map[string]bool{}
	out := []Target{}
	for _, line := range strings.Split(text, "\n") {
		m := fileLineRE.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil {
			continue
		}
		name := m[1]
		if seen[name] || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".o") || strings.HasSuffix(name, ".mk") {
			continue
		}
		seen[name] = true
		out = append(out, Target{Name: name})
	}
	desc := descriptions(text)
	for i := range out {
		out[i].Description = desc[out[i].Name]
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ServiceName is the managed-service name of a target: "mk-" + slug, with a
// short hash when the slug differs from the target (at most 32 characters).
func ServiceName(target string) string {
	slug := strings.Trim(slugRE.ReplaceAllString(strings.ToLower(target), "-"), "-")
	changed := slug != target
	if len(slug) > 29 {
		changed = true
	}
	if max := 26; changed && len(slug) > max {
		slug = strings.Trim(slug[:max], "-")
	}
	if slug == "" {
		slug, changed = "target", true
	}
	name := "mk-" + slug
	if changed {
		name += fmt.Sprintf("-%02x", crc32.ChecksumIEEE([]byte(target))&0xff)
	}
	return name
}
