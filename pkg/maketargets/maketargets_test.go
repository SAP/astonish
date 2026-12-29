package maketargets

import (
	"strings"
	"testing"
)

// makeDB is a trimmed `make -pRrq` database (GNU make 4) of a Makefile with
// phony build/serve/fail, a help rule, a file target and an included .mk.
const makeDB = `# GNU Make 4.4.1
# Variables

MAKEFILE_LIST :=  Makefile
.SHELLFLAGS := -c

# Files

out.txt: build
#  Implicit rule search has not been done.
#  Modification time never checked.

# Not a target:
::
#  Command-line target.

.PHONY: build serve fail
#  Implicit rule search has not been done.

# Not a target:
.SUFFIXES:

# Not a target:
Makefile:
#  Implicit rule search has been done.

build:
#  Phony target (prerequisite of .PHONY).
#  commands to execute (from ` + "`" + `Makefile', line 6):
	echo built > out.txt

help:
#  commands to execute (from ` + "`" + `Makefile', line 17):
	@true

# Not a target:
.DEFAULT:

include-me.mk:
#  commands to execute (from ` + "`" + `Makefile', line 13):
	true

fail:
#  Phony target (prerequisite of .PHONY).
#  commands to execute (from ` + "`" + `Makefile', line 10):
	exit 3

serve:
#  Phony target (prerequisite of .PHONY).
#  commands to execute (from ` + "`" + `Makefile', line 8):
	python3 -m http.server

%.o: %.c
#  commands to execute (built-in):
	cc -c $<

# files hash-table stats:
# Finished Make data base on Tue Dec 29 2026
`

const help = "build: ## Build it\nserve: ## Serve the page\nhelp: ## Show help\n"

func names(ts []Target) string {
	var out []string
	for _, t := range ts {
		out = append(out, t.Name)
	}
	return strings.Join(out, ",")
}

func TestParseDatabase(t *testing.T) {
	cases := []struct {
		name, db, help, want string
		desc                 map[string]string
	}{
		{"fixture", makeDB, help, "build,fail,help,serve", map[string]string{"build": "Build it", "serve": "Serve the page", "fail": ""}},
		{"empty", "", help, "", nil},
		{"no files section", "build:\n\techo\n", "", "", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ParseDatabase(c.db, c.help)
			if names(got) != c.want {
				t.Fatalf("targets = %q, want %q", names(got), c.want)
			}
			for _, tg := range got {
				if want, ok := c.desc[tg.Name]; ok && tg.Description != want {
					t.Errorf("%s description = %q, want %q", tg.Name, tg.Description, want)
				}
			}
		})
	}
}

func TestParseText(t *testing.T) {
	cases := []struct {
		name, text, want string
		desc             map[string]string
	}{
		{"rules and variables", "VAR := 1\nOTHER = 2\n.PHONY: a\nbuild: ## Build it\n\techo\nserve: build\n\ttrue\nx.o: x.c\n", "build,serve", map[string]string{"build": "Build it", "serve": ""}},
		{"shell is not run", "X := $(shell touch evaluated)\ntest: ## Run tests\n\tgo test\n", "test", map[string]string{"test": "Run tests"}},
		{"duplicates and crlf", "a:\r\n\ttrue\r\na: b\r\nb.mk:\r\n", "a", nil},
		{"empty", "", "", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ParseText(c.text)
			if names(got) != c.want {
				t.Fatalf("targets = %q, want %q", names(got), c.want)
			}
			for _, tg := range got {
				if want, ok := c.desc[tg.Name]; ok && tg.Description != want {
					t.Errorf("%s description = %q, want %q", tg.Name, tg.Description, want)
				}
			}
		})
	}
}

func TestServiceName(t *testing.T) {
	for target, want := range map[string]string{"build": "mk-build", "docker-sandbox-base": "mk-docker-sandbox-base"} {
		if got := ServiceName(target); got != want {
			t.Errorf("ServiceName(%q) = %q, want %q", target, got, want)
		}
	}
	seen := map[string]string{}
	for _, target := range []string{"build", "build-all", "Build_All", "build.all", "docker-sandbox-base", strings.Repeat("x", 60), "_", "-"} {
		n := ServiceName(target)
		if len(n) > 32 || !strings.HasPrefix(n, "mk-") || !NameRE.MatchString(n) {
			t.Fatalf("%q -> %q is not a valid service name", target, n)
		}
		if prev, ok := seen[n]; ok {
			t.Fatalf("%q and %q both map to %q", prev, target, n)
		}
		seen[n] = target
	}
}
