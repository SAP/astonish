package sandbox

import (
	"context"
	"strings"
	"testing"
)

func TestSessionDataBindScript(t *testing.T) {
	s := SessionDataBindScript("/var/astonish/overlay/session-data", "/sandbox/rootfs/")
	for _, want := range []string{
		"set -e\n",
		"src='/var/astonish/overlay/session-data'\n",
		"dst='/sandbox/rootfs/astonish/session-data'\n",
		`mkdir -p "$src" "$dst"`,
		`grep -qs " $dst " /proc/mounts || mount --bind "$src" "$dst"`,
		"mkdir -p '/sandbox/rootfs/etc/profile.d'",
		"printf 'export ASTONISH_SESSION_DATA=/astonish/session-data\\n' > '/sandbox/rootfs/etc/profile.d/astonish-session-data.sh'",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("script missing %q:\n%s", want, s)
		}
	}
	q := SessionDataBindScript("/a'b", "/r")
	if !strings.Contains(q, `src='/a'\''b'`) {
		t.Fatalf("quoting: %s", q)
	}
}

type sessionDataFake struct{ Backend }

func (sessionDataFake) PrepareSessionData(context.Context, string) error { return nil }

func TestSupportsSessionData(t *testing.T) {
	if _, ok := SupportsSessionData(nil); ok {
		t.Fatal("nil backend supported")
	}
	if _, ok := SupportsSessionData(sessionDataFake{}); !ok {
		t.Fatal("fake with method not supported")
	}
	type plain struct{ Backend }
	if _, ok := SupportsSessionData(plain{}); ok {
		t.Fatal("plain backend supported")
	}
}
